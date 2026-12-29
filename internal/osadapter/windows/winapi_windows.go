//go:build windows

package windows

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"unsafe"
)

// Win32 declarations. The adapter intentionally uses the standard library
// syscall package plus a handful of additional DLL entry points instead of
// adding a third-party dependency.

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modAdvapi32 = syscall.NewLazyDLL("advapi32.dll")
	modIphlpapi = syscall.NewLazyDLL("iphlpapi.dll")
	modPsapi    = syscall.NewLazyDLL("psapi.dll")
	modNtdll    = syscall.NewLazyDLL("ntdll.dll")

	procGetSystemTimes             = modKernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx       = modKernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64             = modKernel32.NewProc("GetTickCount64")
	procGetLogicalDriveStringsW    = modKernel32.NewProc("GetLogicalDriveStringsW")
	procGetDriveTypeW              = modKernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceExW        = modKernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumeInformationW      = modKernel32.NewProc("GetVolumeInformationW")
	procQueryFullProcessImageNameW = modKernel32.NewProc("QueryFullProcessImageNameW")
	procGetProcessMemoryInfo       = modPsapi.NewProc("GetProcessMemoryInfo")
	procGetIfTable                 = modIphlpapi.NewProc("GetIfTable")
	procGetIpForwardTable2         = modIphlpapi.NewProc("GetIpForwardTable2")
	procFreeMibTable               = modIphlpapi.NewProc("FreeMibTable")
	procGetAdaptersAddresses       = modIphlpapi.NewProc("GetAdaptersAddresses")
	procNtQueryInformationProcess  = modNtdll.NewProc("NtQueryInformationProcess")
)

const (
	afUnspec = 0

	gaaFlagSkipAnycast      = 0x0002
	gaaFlagSkipMulticast    = 0x0004
	gaaFlagIncludePrefix    = 0x0010
	gaaFlagIncludeGateways  = 0x0080
	processCommandLineClass = 60

	statusInfoLengthMismatch = 0xC0000004
	statusBufferOverflow     = 0x80000005
	statusBufferTooSmall     = 0xC0000023
)

func errnoOf(r1 uintptr, e1 error) error {
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	if e1 != nil {
		if errno, ok := e1.(syscall.Errno); ok && errno == 0 {
			return syscall.EINVAL
		}
		return e1
	}
	return syscall.EINVAL
}

func nativeError(err error) any {
	if err == nil {
		return nil
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return int(errno)
	}
	return "win32_error"
}

func filetimeToUint64(ft syscall.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func uint64ToTime(v uint64) (sec int64, nsec int64) {
	// FILETIME is 100ns intervals since 1601-01-01.
	const unixEpoch = 116444736000000000
	if v < unixEpoch {
		return 0, 0
	}
	ns := int64(v-unixEpoch) * 100
	return ns / 1e9, ns % 1e9
}

func getSystemTimes() (systemTimes, error) {
	var idle, kernel, user syscall.Filetime
	r1, _, e1 := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r1 == 0 {
		return systemTimes{}, errnoOf(r1, e1)
	}
	return systemTimes{
		Idle:   filetimeToUint64(idle),
		Kernel: filetimeToUint64(kernel),
		User:   filetimeToUint64(user),
	}, nil
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func globalMemoryStatusEx() (memoryStatusEx, error) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r1, _, e1 := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	if r1 == 0 {
		return memoryStatusEx{}, errnoOf(r1, e1)
	}
	return m, nil
}

func getTickCount64() uint64 {
	r1, _, _ := procGetTickCount64.Call()
	return uint64(r1)
}

func getLogicalDriveStrings() ([]string, error) {
	buf := make([]uint16, 256)
	n, _, e1 := procGetLogicalDriveStringsW.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 {
		return nil, errnoOf(uintptr(n), e1)
	}
	if int(n) > len(buf) {
		buf = make([]uint16, int(n)+1)
		n2, _, e2 := procGetLogicalDriveStringsW.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
		if n2 == 0 {
			return nil, errnoOf(uintptr(n2), e2)
		}
		n = n2
	}
	if int(n) > len(buf) {
		n = uintptr(len(buf))
	}
	return splitUTF16Multi(buf[:n]), nil
}

func splitUTF16Multi(buf []uint16) []string {
	out := make([]string, 0, 8)
	start := 0
	for i := 0; i < len(buf); i++ {
		if buf[i] != 0 {
			continue
		}
		if i > start {
			out = append(out, syscall.UTF16ToString(buf[start:i]))
		}
		start = i + 1
	}
	if start < len(buf) {
		if s := syscall.UTF16ToString(buf[start:]); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func getDriveType(root string) uint32 {
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return 0
	}
	r1, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(p)))
	return uint32(r1)
}

func getDiskFreeSpaceEx(root string) (available, total, free uint64, err error) {
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return 0, 0, 0, err
	}
	r1, _, e1 := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&available)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&free)),
	)
	if r1 == 0 {
		return 0, 0, 0, errnoOf(r1, e1)
	}
	return available, total, free, nil
}

func getVolumeInformation(root string) (string, error) {
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 261)
	volumeName := make([]uint16, 261)
	var serial, maxComponent, flags uint32
	r1, _, e1 := procGetVolumeInformationW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&volumeName[0])),
		uintptr(len(volumeName)),
		uintptr(unsafe.Pointer(&serial)),
		uintptr(unsafe.Pointer(&maxComponent)),
		uintptr(unsafe.Pointer(&flags)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if r1 == 0 {
		return "", errnoOf(r1, e1)
	}
	return syscall.UTF16ToString(buf), nil
}

func getIfTable() ([]byte, error) {
	var size uint32
	r1, _, _ := procGetIfTable.Call(0, uintptr(unsafe.Pointer(&size)), 0)
	if r1 != 0 && syscall.Errno(r1) != syscall.ERROR_INSUFFICIENT_BUFFER && syscall.Errno(r1) != syscall.ERROR_MORE_DATA {
		return nil, syscall.Errno(r1)
	}
	if size == 0 || size > 16<<20 {
		return nil, errors.New("invalid interface table size")
	}
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]byte, size)
		requested := size
		r1, _, e1 := procGetIfTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0)
		if r1 == 0 {
			if size > uint32(len(buf)) {
				size = requested
				continue
			}
			return buf[:size], nil
		}
		if syscall.Errno(r1) == syscall.ERROR_INSUFFICIENT_BUFFER && size > 0 && size <= 16<<20 {
			continue
		}
		return nil, errnoOf(r1, e1)
	}
	return nil, errors.New("interface table changed during enumeration")
}

func getIpForwardTable2() ([]byte, error) {
	if int(unsafe.Sizeof(mibIPForwardRow2{})) != ipForwardRowSize {
		return nil, errors.New("unexpected MIB_IPFORWARD_ROW2 layout")
	}
	if int(unsafe.Offsetof(mibIPForwardTable2{}.Rows)) != ipForwardTableHdr {
		return nil, errors.New("unexpected MIB_IPFORWARD_TABLE2 layout")
	}
	var table uintptr
	r1, _, e1 := procGetIpForwardTable2.Call(uintptr(afUnspec), uintptr(unsafe.Pointer(&table)))
	if r1 != 0 {
		return nil, errnoOf(r1, e1)
	}
	if table == 0 {
		return nil, errors.New("empty route table")
	}
	defer procFreeMibTable.Call(table)
	num := *(*uint32)(pointerFromUintptr(table))
	if num > 1<<20 {
		return nil, errors.New("route table too large")
	}
	size := ipForwardTableHdr + int(num)*ipForwardRowSize
	if size > 64<<20 {
		return nil, errors.New("route table too large")
	}
	out := make([]byte, size)
	src := unsafe.Slice((*byte)(pointerFromUintptr(table)), size)
	copy(out, src)
	return out, nil
}

// pointerFromUintptr reinterprets a pointer-sized integer returned by a Win32
// API as a Go pointer. It is isolated here so the rest of the file stays free
// of uintptr-to-unsafe.Pointer conversions.
func pointerFromUintptr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

func getAdaptersAddresses(family, flags uint32) ([]byte, error) {
	size := uint32(15000)
	for attempt := 0; attempt < 5; attempt++ {
		buf := make([]byte, size)
		r1, _, _ := procGetAdaptersAddresses.Call(
			uintptr(family),
			uintptr(flags),
			0,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
		)
		if r1 == 0 {
			return buf, nil
		}
		if syscall.Errno(r1) == syscall.ERROR_BUFFER_OVERFLOW {
			if size == 0 || size > 16<<20 {
				return nil, errors.New("adapter table too large")
			}
			continue
		}
		return nil, syscall.Errno(r1)
	}
	return nil, errors.New("GetAdaptersAddresses failed after resize")
}

func currentProcessElevated() bool {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer token.Close()
	var elevated uint32
	var returned uint32
	err = syscall.GetTokenInformation(
		token,
		syscall.TokenElevation,
		(*byte)(unsafe.Pointer(&elevated)),
		uint32(unsafe.Sizeof(elevated)),
		&returned,
	)
	if err != nil {
		return false
	}
	return elevated != 0
}

type socketAddress struct {
	Sockaddr       *syscall.RawSockaddrAny
	SockaddrLength int32
}

type ipAdapterUnicastAddress struct {
	Length             uint32
	Flags              uint32
	Next               *ipAdapterUnicastAddress
	Address            socketAddress
	PrefixOrigin       int32
	SuffixOrigin       int32
	DadState           int32
	ValidLifetime      uint32
	PreferredLifetime  uint32
	LeaseLifetime      uint32
	OnLinkPrefixLength uint8
}

type ipAdapterDnsServerAddress struct {
	Length   uint32
	Reserved uint32
	Next     *ipAdapterDnsServerAddress
	Address  socketAddress
}

type ipAdapterGatewayAddress struct {
	Length   uint32
	Reserved uint32
	Next     *ipAdapterGatewayAddress
	Address  socketAddress
}

type ipAdapterAddresses struct {
	Length                 uint32
	IfIndex                uint32
	Next                   *ipAdapterAddresses
	AdapterName            *byte
	FirstUnicastAddress    *ipAdapterUnicastAddress
	FirstAnycastAddress    uintptr
	FirstMulticastAddress  uintptr
	FirstDnsServerAddress  *ipAdapterDnsServerAddress
	DnsSuffix              *uint16
	Description            *uint16
	FriendlyName           *uint16
	PhysicalAddress        [8]byte
	PhysicalAddressLength  uint32
	Flags                  uint32
	Mtu                    uint32
	IfType                 uint32
	OperStatus             uint32
	Ipv6IfIndex            uint32
	ZoneIndices            [16]uint32
	FirstPrefix            uintptr
	TransmitLinkSpeed      uint64
	ReceiveLinkSpeed       uint64
	FirstWinsServerAddress uintptr
	FirstGatewayAddress    *ipAdapterGatewayAddress
}

// utf16PtrToString decodes a NUL-terminated UTF-16 string. Unlike the x/sys
// helper it is bounded so a malformed pointer/string cannot loop forever.
func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	n := 0
	for n < 32768 {
		if *(*uint16)(unsafe.Add(unsafe.Pointer(p), uintptr(n)*2)) == 0 {
			break
		}
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

func sockaddrIP(sa *syscall.RawSockaddrAny, length int32) (net.IP, bool) {
	if sa == nil || length < 2 {
		return nil, false
	}
	n := int(length)
	if n > int(unsafe.Sizeof(*sa)) {
		n = int(unsafe.Sizeof(*sa))
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(sa)), n)
	return parseSockaddr(b)
}

func queryProcessImagePath(h syscall.Handle) string {
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r1, _, _ := procQueryFullProcessImageNameW.Call(
		uintptr(h),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r1 == 0 || size == 0 || int(size) > len(buf) {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

// queryProcessCommandLine uses NtQueryInformationProcess with
// ProcessCommandLineInformation (class 60, Windows 8.1+). Failure simply means
// the caller falls back to the executable path.
func queryProcessCommandLine(h syscall.Handle) string {
	size := 4096
	for attempt := 0; attempt < 4; attempt++ {
		buf := make([]byte, size)
		var returned uint32
		status, _, _ := procNtQueryInformationProcess.Call(
			uintptr(h),
			uintptr(processCommandLineClass),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&returned)),
		)
		s := uint32(status)
		if s == 0 {
			if len(buf) < int(unsafe.Sizeof(unicodeString{})) {
				return ""
			}
			us := (*unicodeString)(unsafe.Pointer(&buf[0]))
			if us.Length == 0 || us.Length == 0xFFFF || us.Length%2 != 0 || us.Buffer == 0 {
				return ""
			}
			base := uintptr(unsafe.Pointer(&buf[0]))
			if us.Buffer < base || us.Buffer+uintptr(us.Length) > base+uintptr(len(buf)) {
				return ""
			}
			off := int(us.Buffer - base)
			n := int(us.Length / 2)
			ptr := unsafe.Add(unsafe.Pointer(&buf[0]), off)
			return syscall.UTF16ToString(unsafe.Slice((*uint16)(ptr), n))
		}
		if s == statusInfoLengthMismatch || s == statusBufferOverflow || s == statusBufferTooSmall {
			newSize := int(returned)
			if newSize <= size {
				newSize = size * 2
			}
			if newSize > 1<<20 {
				return ""
			}
			size = newSize
			continue
		}
		return ""
	}
	return ""
}

type unicodeString struct {
	Length        uint16
	MaximumLength uint16
	Buffer        uintptr
}

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func getProcessMemoryInfo(h syscall.Handle) uint64 {
	var pmc processMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, _ := procGetProcessMemoryInfo.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&pmc)),
		uintptr(pmc.CB),
	)
	if r1 == 0 {
		return 0
	}
	return uint64(pmc.WorkingSetSize)
}

func formatWinVersion(major, minor uint32, build string) string {
	if major == 0 {
		if build == "" {
			return "unknown"
		}
		return "0.0." + build
	}
	if build == "" {
		return fmt.Sprintf("%d.%d", major, minor)
	}
	return fmt.Sprintf("%d.%d.%s", major, minor, build)
}
