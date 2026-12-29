//go:build linux

package linux

import (
	"context"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// pseudoFilesystems are virtual filesystems that do not represent storage
// capacity. They are excluded from Disks and aggregate disk metrics.
var pseudoFilesystems = map[string]bool{
	"autofs": true, "binfmt_misc": true, "bpf": true, "cgroup": true,
	"cgroup2": true, "configfs": true, "debugfs": true, "devpts": true,
	"devtmpfs": true, "efivarfs": true, "fusectl": true, "hugetlbfs": true,
	"mqueue": true, "nsfs": true, "overlay": false, "proc": true,
	"pstore": true, "ramfs": true, "rpc_pipefs": true, "securityfs": true,
	"selinuxfs": true, "sysfs": true, "tmpfs": true, "tracefs": true,
	"platform": true,
}

// Disks parses /proc/mounts, keeps physical filesystems and deduplicates by
// device, reporting statfs usage for each.
func (a *Adapter) Disks(ctx context.Context) ([]contract.DiskInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapDisks, err)
	}
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapDisks, "read /proc/mounts")
	}
	defer f.Close()
	seen := map[string]bool{}
	seenMount := map[string]bool{}
	var out []contract.DiskInfo
	buf := make([]byte, 64*1024)
	var pending string
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			pending += string(buf[:n])
			lines := strings.Split(pending, "\n")
			pending = lines[len(lines)-1]
			for _, line := range lines[:len(lines)-1] {
				if d, ok := parseMountLine(line, seen, seenMount); ok {
					out = append(out, d)
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	if pending != "" {
		if d, ok := parseMountLine(pending, seen, seenMount); ok {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MountPoint < out[j].MountPoint })
	return out, nil
}

func parseMountLine(line string, seen, seenMount map[string]bool) (contract.DiskInfo, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return contract.DiskInfo{}, false
	}
	device := unescapeMount(fields[0])
	mountPoint := unescapeMount(fields[1])
	fsType := fields[2]
	if pseudoFilesystems[fsType] {
		return contract.DiskInfo{}, false
	}
	if seen[device] || seenMount[mountPoint] {
		return contract.DiskInfo{}, false
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(mountPoint, &st); err != nil {
		return contract.DiskInfo{}, false
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	available := st.Bavail * bsize
	if total == 0 {
		return contract.DiskInfo{}, false
	}
	used := total - free
	if available > total {
		available = total
	}
	pct := 0.0
	if used+available > 0 {
		pct = float64(used) / float64(used+available) * 100
	}
	seen[device] = true
	seenMount[mountPoint] = true
	return contract.DiskInfo{
		Device:     device,
		MountPoint: mountPoint,
		Filesystem: fsType,
		Total:      total,
		Used:       used,
		Available:  available,
		UsedPct:    pct,
	}, true
}

// unescapeMount decodes the octal escapes used in /proc/mounts (for example
// "\040" for a space).
func unescapeMount(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
