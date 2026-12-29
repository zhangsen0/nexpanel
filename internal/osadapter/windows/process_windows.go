//go:build windows

package windows

import (
	"context"
	"errors"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	processQueryLimitedInformation = 0x1000
	processQueryInformation        = 0x0400
	processVMRead                  = 0x0010
	processTerminate               = 0x0001
)

func countProcesses() (int, error) {
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, err
	}
	defer syscall.CloseHandle(snapshot)
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := syscall.Process32First(snapshot, &entry); err != nil {
		if err == syscall.ERROR_NO_MORE_FILES {
			return 0, nil
		}
		return 0, err
	}
	count := 1
	for {
		if err := syscall.Process32Next(snapshot, &entry); err != nil {
			break
		}
		count++
	}
	return count, nil
}

// ProcessList enumerates processes with the Toolhelp snapshot API and enriches
// each row with CPU time, working set, owner and command line where the
// caller has access. All values are best-effort: protected processes simply
// report zeros/empty fields.
func (a *Adapter) ProcessList(ctx context.Context, filter contract.ProcessFilter) ([]contract.ProcessInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapProcessList, err)
	}
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapProcessList, nativeError(err))
	}
	defer syscall.CloseHandle(snapshot)

	query := strings.ToLower(strings.TrimSpace(filter.Query))
	now := time.Now()
	out := make([]contract.ProcessInfo, 0, 96)
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := syscall.Process32First(snapshot, &entry); err != nil {
		if err == syscall.ERROR_NO_MORE_FILES {
			return out, nil
		}
		return nil, contract.Failed(platformName, contract.CapProcessList, nativeError(err))
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, ctxError(contract.CapProcessList, err)
		}
		info := processInfoFromEntry(&entry, now)
		if query == "" ||
			strings.Contains(strings.ToLower(info.Name), query) ||
			strings.Contains(strings.ToLower(info.User), query) ||
			strings.Contains(strings.ToLower(info.Command), query) {
			out = append(out, info)
		}
		if err := syscall.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func processInfoFromEntry(entry *syscall.ProcessEntry32, now time.Time) contract.ProcessInfo {
	pid := int(entry.ProcessID)
	info := contract.ProcessInfo{
		PID:     pid,
		PPID:    int(entry.ParentProcessID),
		Name:    syscall.UTF16ToString(entry.ExeFile[:]),
		State:   "running",
		Command: syscall.UTF16ToString(entry.ExeFile[:]),
	}
	if pid <= 0 {
		return info
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation|processVMRead, false, uint32(pid))
	if err != nil {
		h, err = syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	}
	if err != nil {
		// Protected or exited process: keep the Toolhelp identity.
		return info
	}
	defer syscall.CloseHandle(h)

	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		created := filetimeToTime(creation)
		if !created.IsZero() {
			info.StartedAt = created.UTC().Format(time.RFC3339)
			elapsed := now.Sub(created).Seconds()
			if elapsed > 0 {
				cpuSeconds := float64(filetimeToUint64(kernel)+filetimeToUint64(user)) / 1e7
				info.CPUPercent = cpuSeconds / elapsed * 100
			}
		}
	}
	info.MemoryRSS = getProcessMemoryInfo(h)
	info.User = processUser(h)
	if cmd := queryProcessCommandLine(h); cmd != "" {
		info.Command = cmd
	} else if path := queryProcessImagePath(h); path != "" {
		info.Command = path
	}
	return info
}

func filetimeToTime(ft syscall.Filetime) time.Time {
	v := filetimeToUint64(ft)
	const unixEpoch = 116444736000000000
	if v < unixEpoch {
		return time.Time{}
	}
	sec, nsec := uint64ToTime(v)
	return time.Unix(sec, nsec).UTC()
}

func processUser(h syscall.Handle) string {
	var token syscall.Token
	if err := syscall.OpenProcessToken(h, syscall.TOKEN_QUERY, &token); err != nil {
		return ""
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return ""
	}
	nameBuf := make([]uint16, 256)
	domainBuf := make([]uint16, 256)
	nameLen := uint32(len(nameBuf))
	domainLen := uint32(len(domainBuf))
	var use uint32
	if err := syscall.LookupAccountSid(nil, user.User.Sid, &nameBuf[0], &nameLen, &domainBuf[0], &domainLen, &use); err != nil {
		return ""
	}
	return syscall.UTF16ToString(nameBuf[:nameLen])
}

// ProcessSignal terminates a process for KILL and TERM. Windows has no
// portable graceful termination signal, so both map to TerminateProcess.
// Every other signal is reported UNSUPPORTED rather than pretending.
func (a *Adapter) ProcessSignal(ctx context.Context, pid int, signal string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapProcessSignal, err)
	}
	if pid <= 0 {
		return invalidArg("invalid pid")
	}
	name := strings.ToUpper(strings.TrimSpace(signal))
	name = strings.TrimPrefix(name, "SIG")
	if name == "" {
		return invalidArg("signal is required")
	}
	if name != "KILL" && name != "TERM" {
		return contract.Unsupported(platformName, contract.CapProcessSignal,
			"signal "+name+" is not supported on windows; only KILL and TERM are implemented")
	}
	if pid <= 4 {
		e := errs.New(errs.PermissionDenied, "refusing to signal a protected system process")
		e.Platform = platformName
		return e
	}
	h, err := syscall.OpenProcess(processTerminate, false, uint32(pid))
	if err != nil {
		return processSignalErr(err)
	}
	defer syscall.CloseHandle(h)
	if err := syscall.TerminateProcess(h, 1); err != nil {
		return processSignalErr(err)
	}
	return nil
}

func processSignalErr(err error) *errs.Error {
	switch {
	case errors.Is(err, syscall.ERROR_ACCESS_DENIED):
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		return e
	case errnoIs(err, 87):
		e := errs.New(errs.NotFound, "process not found")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, contract.CapProcessSignal, nativeError(err))
}
