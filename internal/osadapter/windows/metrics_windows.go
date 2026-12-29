//go:build windows

package windows

import (
	"context"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// Metrics reads CPU, memory, disk and network counters from Win32 APIs.
// Windows has no Unix load average, so Load1/Load5/Load15 are always zero.
func (a *Adapter) Metrics(ctx context.Context) (contract.Metrics, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.Metrics{}, ctxError(contract.CapMetrics, err)
	}
	var m contract.Metrics
	m.Timestamp = time.Now().UTC()
	m.CPUCount = runtime.NumCPU()
	m.UptimeSeconds = getTickCount64() / 1000

	times, err := getSystemTimes()
	if err != nil {
		return contract.Metrics{}, contract.Failed(platformName, contract.CapMetrics, nativeError(err))
	}
	a.cpuMu.Lock()
	if a.hasCPU {
		if pct, ok := calculateCPUPercent(a.cpuPrev, times); ok {
			m.CPUPercent = pct
		}
	}
	a.cpuPrev = times
	a.hasCPU = true
	a.cpuMu.Unlock()

	mem, err := globalMemoryStatusEx()
	if err != nil {
		return contract.Metrics{}, contract.Failed(platformName, contract.CapMetrics, nativeError(err))
	}
	m.MemTotal = mem.TotalPhys
	m.MemAvailable = mem.AvailPhys
	if mem.TotalPhys >= mem.AvailPhys {
		m.MemUsed = mem.TotalPhys - mem.AvailPhys
	}
	if mem.TotalPhys > 0 {
		m.MemPercent = float64(m.MemUsed) / float64(mem.TotalPhys) * 100
	}
	if mem.TotalPageFile > mem.TotalPhys {
		m.SwapTotal = mem.TotalPageFile - mem.TotalPhys
		if mem.TotalPageFile > mem.AvailPageFile {
			commitUsed := mem.TotalPageFile - mem.AvailPageFile
			if commitUsed > m.MemUsed {
				m.SwapUsed = commitUsed - m.MemUsed
				if m.SwapUsed > m.SwapTotal {
					m.SwapUsed = m.SwapTotal
				}
			}
		}
	}

	disks, e := a.disks()
	if e != nil {
		return contract.Metrics{}, e
	}
	for _, d := range disks {
		m.DiskTotal += d.Total
		m.DiskUsed += d.Used
	}
	if m.DiskTotal > 0 {
		m.DiskPercent = float64(m.DiskUsed) / float64(m.DiskTotal) * 100
	}

	raw, err := getIfTable()
	if err != nil {
		return contract.Metrics{}, contract.Failed(platformName, contract.CapMetrics, nativeError(err))
	}
	for _, row := range parseIfTable(raw) {
		m.NetRxBytes += uint64(row.InOctets)
		m.NetTxBytes += uint64(row.OutOctets)
	}
	processCount, err := countProcesses()
	if err != nil {
		return contract.Metrics{}, contract.Failed(platformName, contract.CapMetrics, nativeError(err))
	}
	m.ProcessCount = processCount
	return m, nil
}

// Disks lists fixed and removable logical drives with capacity and free space.
func (a *Adapter) Disks(ctx context.Context) ([]contract.DiskInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapDisks, err)
	}
	return a.disks()
}

func (a *Adapter) disks() ([]contract.DiskInfo, *errs.Error) {
	roots, err := getLogicalDriveStrings()
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapDisks, nativeError(err))
	}
	out := make([]contract.DiskInfo, 0, len(roots))
	for _, root := range roots {
		if root == "" {
			continue
		}
		// DRIVE_REMOVABLE=2, DRIVE_FIXED=3. Network and optical drives are not
		// part of the host's storage capacity.
		switch getDriveType(root) {
		case 2, 3:
		default:
			continue
		}
		available, total, free, err := getDiskFreeSpaceEx(root)
		if err != nil || total == 0 {
			// Empty removable drives and not-ready media are skipped.
			continue
		}
		fs, _ := getVolumeInformation(root)
		if fs == "" {
			fs = "unknown"
		}
		used := total - free
		if used > total {
			used = total
		}
		var pct float64
		if total > 0 {
			pct = float64(used) / float64(total) * 100
		}
		out = append(out, contract.DiskInfo{
			Device:     strings.TrimSuffix(root, `\`),
			MountPoint: root,
			Filesystem: fs,
			Total:      total,
			Used:       used,
			Available:  available,
			UsedPct:    pct,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MountPoint < out[j].MountPoint })
	return out, nil
}
