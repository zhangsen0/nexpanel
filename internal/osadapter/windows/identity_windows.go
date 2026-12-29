//go:build windows

package windows

import (
	"errors"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

type windowsVersion struct {
	major   uint32
	minor   uint32
	build   string
	product string
	display string
}

const currentVersionKey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`

// readWindowsVersion reads the version from the registry. This works without
// manifest shims (unlike GetVersionEx) and without WMI.
func readWindowsVersion() windowsVersion {
	var v windowsVersion
	if d, ok := readRegistryDWORD(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "CurrentMajorVersionNumber"); ok {
		v.major = d
	}
	if d, ok := readRegistryDWORD(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "CurrentMinorVersionNumber"); ok {
		v.minor = d
	}
	v.build = readRegistryString(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "CurrentBuildNumber")
	if v.build == "" {
		v.build = readRegistryString(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "CurrentBuild")
	}
	v.product = readRegistryString(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "ProductName")
	v.display = readRegistryString(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "DisplayVersion")
	if v.display == "" {
		v.display = readRegistryString(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "ReleaseId")
	}
	if v.major == 0 {
		current := readRegistryString(syscall.HKEY_LOCAL_MACHINE, currentVersionKey, "CurrentVersion")
		if major, minor, ok := parseDotVersion(current); ok {
			v.major, v.minor = major, minor
		}
	}
	return v
}

func parseDotVersion(s string) (uint32, uint32, bool) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.ParseUint(parts[0], 10, 32)
	minor, err2 := strconv.ParseUint(parts[1], 10, 32)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return uint32(major), uint32(minor), true
}

func openRegistryKey(root syscall.Handle, path string) (syscall.Handle, error) {
	sub, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var key syscall.Handle
	err = syscall.RegOpenKeyEx(root, sub, 0, syscall.KEY_READ|syscall.KEY_WOW64_64KEY, &key)
	if err != nil {
		return 0, err
	}
	return key, nil
}

func readRegistryString(root syscall.Handle, path, name string) string {
	key, err := openRegistryKey(root, path)
	if err != nil {
		return ""
	}
	defer syscall.RegCloseKey(key)
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 512)
	for attempt := 0; attempt < 3; attempt++ {
		var typ uint32
		size := uint32(len(buf) * 2)
		err = syscall.RegQueryValueEx(key, namePtr, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			if typ != syscall.REG_SZ && typ != 2 { // REG_EXPAND_SZ
				return ""
			}
			n := int(size / 2)
			if n > len(buf) {
				n = len(buf)
			}
			for n > 0 && buf[n-1] == 0 {
				n--
			}
			return syscall.UTF16ToString(buf[:n])
		}
		if errors.Is(err, syscall.ERROR_MORE_DATA) || errors.Is(err, syscall.ERROR_INSUFFICIENT_BUFFER) {
			if size == 0 {
				return ""
			}
			buf = make([]uint16, int(size/2)+1)
			continue
		}
		return ""
	}
	return ""
}

func readRegistryDWORD(root syscall.Handle, path, name string) (uint32, bool) {
	key, err := openRegistryKey(root, path)
	if err != nil {
		return 0, false
	}
	defer syscall.RegCloseKey(key)
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, false
	}
	var val uint32
	var typ uint32
	size := uint32(unsafe.Sizeof(val))
	err = syscall.RegQueryValueEx(key, namePtr, nil, &typ, (*byte)(unsafe.Pointer(&val)), &size)
	if err != nil || (typ != syscall.REG_DWORD && typ != syscall.REG_DWORD_LITTLE_ENDIAN) {
		return 0, false
	}
	return val, true
}
