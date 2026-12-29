//go:build linux

package linux

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	minCPUSampleInterval = time.Second
	userHZ               = 100 // Linux USER_HZ; stable across supported arches
)

type cpuSample struct {
	idle  uint64
	total uint64
	at    time.Time
	pct   float64
}

// Metrics returns host metrics. CPU usage is computed from a cached
// /proc/stat delta: the first call reports 0 and samples are refreshed at
// most once per second. Disk usage is the aggregate of physical mounts.
func (a *Adapter) Metrics(ctx context.Context) (contract.Metrics, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.Metrics{}, a.ctxError(contract.CapMetrics, err)
	}
	now := time.Now().UTC()
	m := contract.Metrics{
		Timestamp: now,
		CPUCount:  cpuCount(),
	}

	// CPU percent with a cached previous sample.
	if idle, total, ok := readCPUSample("/proc/stat"); ok {
		a.cpuMu.Lock()
		if !a.hasCPUP {
			a.cpuPrev = cpuSample{idle: idle, total: total, at: now}
			a.hasCPUP = true
			a.cpuPct = 0
		} else if now.Sub(a.cpuPrev.at) >= minCPUSampleInterval {
			dTotal := total - a.cpuPrev.total
			dIdle := idle - a.cpuPrev.idle
			if total >= a.cpuPrev.total && idle >= a.cpuPrev.idle && dTotal > 0 {
				if dIdle > dTotal {
					dIdle = dTotal
				}
				a.cpuPct = float64(dTotal-dIdle) / float64(dTotal) * 100
			}
			a.cpuPrev = cpuSample{idle: idle, total: total, at: now}
		}
		m.CPUPercent = a.cpuPct
		a.cpuMu.Unlock()
	}

	// Load average.
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 3 {
			m.Load1, _ = strconv.ParseFloat(fields[0], 64)
			m.Load5, _ = strconv.ParseFloat(fields[1], 64)
			m.Load15, _ = strconv.ParseFloat(fields[2], 64)
		}
	}

	// Uptime.
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) > 0 {
			if secs, err := strconv.ParseFloat(fields[0], 64); err == nil && secs > 0 {
				m.UptimeSeconds = uint64(secs)
			}
		}
	}

	// Memory.
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		mem := parseMeminfo(string(data))
		m.MemTotal = mem["MemTotal"]
		m.MemAvailable = mem["MemAvailable"]
		if m.MemAvailable == 0 {
			m.MemAvailable = mem["MemFree"] + mem["Buffers"] + mem["Cached"] + mem["SReclaimable"]
		}
		if m.MemAvailable > m.MemTotal {
			m.MemAvailable = m.MemTotal
		}
		m.MemUsed = m.MemTotal - m.MemAvailable
		if m.MemTotal > 0 {
			m.MemPercent = float64(m.MemUsed) / float64(m.MemTotal) * 100
		}
		m.SwapTotal = mem["SwapTotal"]
		swapFree := mem["SwapFree"]
		if swapFree > m.SwapTotal {
			swapFree = m.SwapTotal
		}
		m.SwapUsed = m.SwapTotal - swapFree
	}

	// Aggregate disk usage over physical mounts.
	if disks, e := a.Disks(ctx); e == nil {
		for _, d := range disks {
			m.DiskTotal += d.Total
			m.DiskUsed += d.Used
		}
		if m.DiskTotal > 0 {
			m.DiskPercent = float64(m.DiskUsed) / float64(m.DiskTotal) * 100
		}
	}

	// Network counters.
	m.NetRxBytes, m.NetTxBytes = readNetDevTotals("/proc/net/dev")

	// Process count.
	m.ProcessCount = countProcesses("/proc")

	return m, nil
}

func cpuCount() int {
	// runtime.NumCPU honors affinity, which is what a panel should report.
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return 1
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "processor") {
			n++
		}
	}
	if n == 0 {
		return 1
	}
	return n
}

func readCPUSample(path string) (idle, total uint64, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	// user nice system idle iowait irq softirq steal
	var vals [8]uint64
	for i := 0; i < len(vals) && i+1 < len(fields); i++ {
		vals[i] = parseUint(fields[i+1])
	}
	idle = vals[3] + vals[4]
	total = vals[0] + vals[1] + vals[2] + vals[3] + vals[4] + vals[5] + vals[6] + vals[7]
	return idle, total, total > 0
}

func parseMeminfo(data string) map[string]uint64 {
	out := map[string]uint64{}
	for _, line := range strings.Split(data, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fields) > 1 && strings.EqualFold(fields[1], "kB") {
			val *= 1024
		}
		out[strings.TrimSpace(key)] = val
	}
	return out
}

func readNetDevTotals(path string) (rx, tx uint64) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	for i, line := range strings.Split(string(data), "\n") {
		if i < 2 {
			continue
		}
		_, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		rx += parseUint(fields[0])
		tx += parseUint(fields[8])
	}
	return rx, tx
}

func countProcesses(procRoot string) int {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() && isNumeric(e.Name()) {
			n++
		}
	}
	return n
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ProcessList parses /proc/[0-9]/stat, status and cmdline. CPU percent is the
// lifetime average (process CPU time divided by elapsed uptime).
func (a *Adapter) ProcessList(ctx context.Context, filter contract.ProcessFilter) ([]contract.ProcessInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapProcessList, err)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapProcessList, "read /proc")
	}
	now := time.Now()
	bootTime := now
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if secs, err := strconv.ParseFloat(fields[0], 64); err == nil {
				bootTime = now.Add(-time.Duration(secs * float64(time.Second)))
			}
		}
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	pageSize := uint64(os.Getpagesize())
	out := make([]contract.ProcessInfo, 0, 64)
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, a.ctxError(contract.CapProcessList, err)
		}
		if !e.IsDir() || !isNumeric(e.Name()) {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		info, ok := readProcess(pid, pageSize, bootTime)
		if !ok {
			continue
		}
		if query != "" {
			if !strings.Contains(strings.ToLower(info.Name), query) &&
				!strings.Contains(strings.ToLower(info.Command), query) &&
				!strings.Contains(strings.ToLower(info.User), query) {
				continue
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func readProcess(pid int, pageSize uint64, bootTime time.Time) (contract.ProcessInfo, bool) {
	procDir := fmt.Sprintf("/proc/%d", pid)
	statData, err := os.ReadFile(procDir + "/stat")
	if err != nil {
		return contract.ProcessInfo{}, false
	}
	line := strings.TrimSpace(string(statData))
	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx < open {
		return contract.ProcessInfo{}, false
	}
	name := line[open+1 : closeIdx]
	rest := strings.Fields(line[closeIdx+1:])
	if len(rest) < 22 {
		return contract.ProcessInfo{}, false
	}
	state := rest[0]
	ppid, _ := strconv.Atoi(rest[1])
	utime := parseUint(rest[11])
	stime := parseUint(rest[12])
	startTicks := parseUint(rest[19])
	rssPages := parseUint(rest[21])

	info := contract.ProcessInfo{
		PID:       pid,
		PPID:      ppid,
		Name:      name,
		State:     state,
		MemoryRSS: rssPages * pageSize,
		Command:   name,
	}
	if cmd, err := os.ReadFile(procDir + "/cmdline"); err == nil {
		cmdline := strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
		if cmdline != "" {
			info.Command = cmdline
		}
	}
	if status, err := os.ReadFile(procDir + "/status"); err == nil {
		for _, l := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(l, "Uid:") {
				if fields := strings.Fields(l); len(fields) > 1 {
					if uid, err := strconv.ParseUint(fields[1], 10, 32); err == nil {
						info.User = lookupUser(uint32(uid))
					}
				}
				break
			}
		}
	}
	elapsed := time.Since(bootTime).Seconds()
	if elapsed > 0 {
		info.CPUPercent = float64(utime+stime) / userHZ / elapsed * 100
	}
	if bootTime.Unix() > 0 {
		started := bootTime.Add(time.Duration(float64(startTicks) / userHZ * float64(time.Second)))
		info.StartedAt = started.UTC().Format(time.RFC3339)
	}
	return info, true
}

func lookupUser(uid uint32) string {
	if u, err := lookupUserByID(uid); err == nil && u != "" {
		return u
	}
	return strconv.FormatUint(uint64(uid), 10)
}

// lookupUserByID is a variable so tests could stub it if needed.
var lookupUserByID = func(uid uint32) (string, error) {
	// Read /etc/passwd directly to avoid os/user's CGO/nss dependencies.
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", err
	}
	target := strconv.FormatUint(uint64(uid), 10)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) >= 3 && fields[2] == target {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("uid not found")
}

var processSignals = map[string]syscall.Signal{
	"TERM": syscall.SIGTERM,
	"KILL": syscall.SIGKILL,
	"HUP":  syscall.SIGHUP,
	"INT":  syscall.SIGINT,
	"USR1": syscall.SIGUSR1,
	"USR2": syscall.SIGUSR2,
}

// ProcessSignal sends one of the allowlisted signals to a process.
func (a *Adapter) ProcessSignal(ctx context.Context, pid int, signal string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapProcessSignal, err)
	}
	if pid <= 0 {
		e := errs.Invalid("invalid pid %d", pid)
		e.Platform = platformName
		return e
	}
	sig, ok := processSignals[strings.ToUpper(strings.TrimSpace(signal))]
	if !ok {
		e := errs.Invalid("signal must be one of TERM, KILL, HUP, INT, USR1, USR2")
		e.Platform = platformName
		return e
	}
	if err := syscall.Kill(pid, sig); err != nil {
		switch err {
		case syscall.ESRCH:
			e := errs.New(errs.NotFound, fmt.Sprintf("process %d not found", pid))
			e.Platform = platformName
			e.NativeCode = int(syscall.ESRCH)
			return e
		case syscall.EPERM:
			e := errs.New(errs.PermissionDenied, fmt.Sprintf("permission denied signalling process %d", pid))
			e.Platform = platformName
			e.NativeCode = int(syscall.EPERM)
			return e
		default:
			code := any("kill_error")
			if errno, ok := err.(syscall.Errno); ok {
				code = int(errno)
			}
			return contract.Failed(platformName, contract.CapProcessSignal, code)
		}
	}
	return nil
}
