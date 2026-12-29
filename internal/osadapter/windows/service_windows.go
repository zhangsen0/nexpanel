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

var (
	procOpenSCManagerW        = modAdvapi32.NewProc("OpenSCManagerW")
	procOpenServiceW          = modAdvapi32.NewProc("OpenServiceW")
	procCloseServiceHandle    = modAdvapi32.NewProc("CloseServiceHandle")
	procEnumServicesStatusExW = modAdvapi32.NewProc("EnumServicesStatusExW")
	procQueryServiceConfigW   = modAdvapi32.NewProc("QueryServiceConfigW")
	procQueryServiceConfig2W  = modAdvapi32.NewProc("QueryServiceConfig2W")
	procStartServiceW         = modAdvapi32.NewProc("StartServiceW")
	procControlService        = modAdvapi32.NewProc("ControlService")
	procQueryServiceStatusEx  = modAdvapi32.NewProc("QueryServiceStatusEx")
)

const (
	scManagerConnect          = 0x0001
	scManagerEnumerateService = 0x0004
	serviceWin32              = 0x00000030
	serviceStateAll           = 0x00000003
	scEnumProcessInfo         = 0
	serviceQueryConfig        = 0x0001
	serviceChangeConfig       = 0x0002
	serviceQueryStatus        = 0x0004
	serviceStart              = 0x0010
	serviceStop               = 0x0020
	serviceControlStop        = 1
	serviceControlParamChange = 6
	scStatusProcessInfo       = 0
	serviceConfigDescription  = 1

	serviceStopped = 1
	serviceRunning = 4

	errorServiceAlreadyRunning   = 1056
	errorServiceDisabled         = 1058
	errorServiceDoesNotExist     = 1060
	errorServiceNotActive        = 1062
	errorInvalidServiceControl   = 1052
	errorServiceCannotAcceptCtrl = 1061
)

type serviceStatusProcess struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
	ProcessId               uint32
	ServiceFlags            uint32
}

type enumServiceStatusProcess struct {
	ServiceName *uint16
	DisplayName *uint16
	Status      serviceStatusProcess
}

type queryServiceConfig struct {
	ServiceType      uint32
	StartType        uint32
	ErrorControl     uint32
	BinaryPathName   *uint16
	LoadOrderGroup   *uint16
	TagId            uint32
	Dependencies     *uint16
	ServiceStartName *uint16
	DisplayName      *uint16
}

var serviceActions = map[string]bool{
	"start": true, "stop": true, "restart": true, "reload": true,
}

func errnoIs(err error, code syscall.Errno) bool {
	var e syscall.Errno
	return errors.As(err, &e) && e == code
}

func scmError(capability string, err error) *errs.Error {
	switch {
	case errors.Is(err, syscall.ERROR_ACCESS_DENIED):
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		return e
	case errnoIs(err, errorServiceDoesNotExist):
		e := errs.New(errs.NotFound, "service not found")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, capability, nativeError(err))
}

func openSCManager(access uint32) (syscall.Handle, error) {
	var h syscall.Handle
	r1, _, e1 := procOpenSCManagerW.Call(0, 0, uintptr(access))
	if r1 == 0 {
		return 0, errnoOf(0, e1)
	}
	h = syscall.Handle(r1)
	return h, nil
}

func openService(scm syscall.Handle, name string, access uint32) (syscall.Handle, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	r1, _, e1 := procOpenServiceW.Call(uintptr(scm), uintptr(unsafe.Pointer(namePtr)), uintptr(access))
	if r1 == 0 {
		return 0, errnoOf(0, e1)
	}
	return syscall.Handle(r1), nil
}

func closeServiceHandle(h syscall.Handle) {
	if h != 0 {
		procCloseServiceHandle.Call(uintptr(h))
	}
}

func queryServiceConfigInfo(scm syscall.Handle, name string) (startType uint32, description string, ok bool) {
	h, err := openService(scm, name, serviceQueryConfig)
	if err != nil {
		return 0, "", false
	}
	defer closeServiceHandle(h)

	buf := make([]byte, 8*1024)
	var needed uint32
	r1, _, _ := procQueryServiceConfigW.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&needed)),
	)
	if r1 == 0 {
		if needed == 0 || needed > 1<<20 {
			return 0, "", false
		}
		buf = make([]byte, needed)
		r1, _, _ = procQueryServiceConfigW.Call(
			uintptr(h),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&needed)),
		)
		if r1 == 0 {
			return 0, "", false
		}
	}
	if len(buf) >= int(unsafe.Sizeof(queryServiceConfig{})) {
		cfg := (*queryServiceConfig)(unsafe.Pointer(&buf[0]))
		startType = cfg.StartType
	}
	descBuf := make([]byte, 4*1024)
	var descNeeded uint32
	r1, _, _ = procQueryServiceConfig2W.Call(
		uintptr(h),
		serviceConfigDescription,
		uintptr(unsafe.Pointer(&descBuf[0])),
		uintptr(len(descBuf)),
		uintptr(unsafe.Pointer(&descNeeded)),
	)
	if r1 != 0 && len(descBuf) >= int(unsafe.Sizeof(uintptr(0))) {
		descPtr := *(**uint16)(unsafe.Pointer(&descBuf[0]))
		if descPtr != nil {
			description = utf16PtrToString(descPtr)
		}
	}
	return startType, description, true
}

// ServiceList enumerates Win32 services through the Service Control Manager.
// Output is locale independent.
func (a *Adapter) ServiceList(ctx context.Context) ([]contract.ServiceInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapServiceList, err)
	}
	scm, err := openSCManager(scManagerConnect | scManagerEnumerateService)
	if err != nil {
		return nil, scmError(contract.CapServiceList, err)
	}
	defer closeServiceHandle(scm)

	var resume, needed, returned uint32
	var buf []byte
	out := make([]contract.ServiceInfo, 0, 128)
	for iter := 0; iter < 128; iter++ {
		if err := ctx.Err(); err != nil {
			return nil, ctxError(contract.CapServiceList, err)
		}
		var ptr uintptr
		if len(buf) > 0 {
			ptr = uintptr(unsafe.Pointer(&buf[0]))
		}
		r1, _, e1 := procEnumServicesStatusExW.Call(
			uintptr(scm),
			scEnumProcessInfo,
			serviceWin32,
			serviceStateAll,
			ptr,
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&needed)),
			uintptr(unsafe.Pointer(&returned)),
			uintptr(unsafe.Pointer(&resume)),
			0,
		)
		success := r1 != 0
		if !success {
			err := errnoOf(0, e1)
			if !errnoIs(err, syscall.ERROR_MORE_DATA) {
				return nil, scmError(contract.CapServiceList, err)
			}
		}
		if returned > 0 && len(buf) > 0 {
			entries := unsafe.Slice((*enumServiceStatusProcess)(unsafe.Pointer(&buf[0])), int(returned))
			if len(entries) > 0 && int(returned)*int(unsafe.Sizeof(enumServiceStatusProcess{})) <= len(buf) {
				for i := range entries {
					entry := &entries[i]
					name := utf16PtrToString(entry.ServiceName)
					if name == "" || !serviceNamePattern.MatchString(name) {
						continue
					}
					display := utf16PtrToString(entry.DisplayName)
					if display == "" {
						display = name
					}
					startType, description, ok := queryServiceConfigInfo(scm, name)
					enabled := true
					if ok {
						enabled = startType != 4 // SERVICE_DISABLED
					}
					out = append(out, contract.ServiceInfo{
						Name:        name,
						DisplayName: display,
						State:       serviceStateName(entry.Status.CurrentState),
						Enabled:     enabled,
						Manager:     "sc",
						Description: description,
					})
				}
			}
			// The buffer may contain pointers into itself; keep it alive.
			_ = buf
		}
		if success {
			break
		}
		if needed == 0 || needed > 32<<20 {
			break
		}
		buf = make([]byte, needed)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func queryServiceState(h syscall.Handle) (uint32, error) {
	var status serviceStatusProcess
	var needed uint32
	r1, _, e1 := procQueryServiceStatusEx.Call(
		uintptr(h),
		scStatusProcessInfo,
		uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Sizeof(status)),
		uintptr(unsafe.Pointer(&needed)),
	)
	if r1 == 0 {
		return 0, errnoOf(0, e1)
	}
	return status.CurrentState, nil
}

func (a *Adapter) waitServiceState(ctx context.Context, h syscall.Handle, capability, action string, target uint32) *errs.Error {
	deadline := time.Now().Add(a.commandTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	for {
		state, err := queryServiceState(h)
		if err != nil {
			return scmError(capability, err)
		}
		if state == target {
			return nil
		}
		if action == "start" && state == serviceStopped {
			return contract.Failed(platformName, capability, "service stopped during start")
		}
		if time.Now().After(deadline) {
			e := errs.New(errs.TaskTimeout, "service did not reach the requested state in time")
			e.Platform = platformName
			e.Retryable = true
			return e
		}
		select {
		case <-ctx.Done():
			return ctxError(capability, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Adapter) startService(ctx context.Context, h syscall.Handle, capability string) *errs.Error {
	state, err := queryServiceState(h)
	if err != nil {
		return scmError(capability, err)
	}
	if state == serviceRunning {
		return nil
	}
	r1, _, e1 := procStartServiceW.Call(uintptr(h), 0, 0)
	if r1 == 0 {
		err = errnoOf(0, e1)
		if !errnoIs(err, errorServiceAlreadyRunning) {
			return scmError(capability, err)
		}
	}
	return a.waitServiceState(ctx, h, capability, "start", serviceRunning)
}

func (a *Adapter) stopService(ctx context.Context, h syscall.Handle, capability string) *errs.Error {
	state, err := queryServiceState(h)
	if err != nil {
		return scmError(capability, err)
	}
	if state == serviceStopped {
		return nil
	}
	if state != 3 { // SERVICE_STOP_PENDING
		var status serviceStatusProcess
		r1, _, e1 := procControlService.Call(uintptr(h), serviceControlStop, uintptr(unsafe.Pointer(&status)))
		if r1 == 0 {
			err = errnoOf(0, e1)
			if !errnoIs(err, errorServiceNotActive) {
				return scmError(capability, err)
			}
		}
	}
	return a.waitServiceState(ctx, h, capability, "stop", serviceStopped)
}

// ServiceControl starts, stops, restarts or reloads (parameter change) one
// allowlisted service by name. Names are validated before reaching the SCM.
func (a *Adapter) ServiceControl(ctx context.Context, name, action string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapServiceControl, err)
	}
	action = strings.ToLower(strings.TrimSpace(action))
	if !serviceActions[action] {
		return invalidArg("service action must be one of start, stop, restart, reload")
	}
	if !serviceNamePattern.MatchString(name) {
		return invalidArg("invalid service name")
	}
	if e := a.requireAdmin(contract.CapServiceControl); e != nil {
		return e
	}
	scm, err := openSCManager(scManagerConnect)
	if err != nil {
		return scmError(contract.CapServiceControl, err)
	}
	defer closeServiceHandle(scm)

	access := uint32(serviceQueryStatus)
	switch action {
	case "start":
		access |= serviceStart
	case "stop":
		access |= serviceStop
	case "restart":
		access |= serviceStart | serviceStop
	case "reload":
		access |= serviceQueryConfig | serviceStop
	}
	h, err := openService(scm, name, access)
	if err != nil {
		return scmError(contract.CapServiceControl, err)
	}
	defer closeServiceHandle(h)

	switch action {
	case "start":
		return a.startService(ctx, h, contract.CapServiceControl)
	case "stop":
		return a.stopService(ctx, h, contract.CapServiceControl)
	case "restart":
		if e := a.stopService(ctx, h, contract.CapServiceControl); e != nil {
			return e
		}
		return a.startService(ctx, h, contract.CapServiceControl)
	case "reload":
		state, err := queryServiceState(h)
		if err != nil {
			return scmError(contract.CapServiceControl, err)
		}
		if state != serviceRunning {
			e := errs.New(errs.Conflict, "service must be running to reload")
			e.Platform = platformName
			return e
		}
		var status serviceStatusProcess
		r1, _, e1 := procControlService.Call(uintptr(h), serviceControlParamChange, uintptr(unsafe.Pointer(&status)))
		if r1 == 0 {
			err = errnoOf(0, e1)
			if errnoIs(err, errorInvalidServiceControl) || errnoIs(err, errorServiceCannotAcceptCtrl) {
				return contract.Unsupported(platformName, contract.CapServiceControl,
					"service does not accept reload (SERVICE_CONTROL_PARAMCHANGE)")
			}
			if errnoIs(err, errorServiceDisabled) {
				e := errs.New(errs.Conflict, "service is disabled")
				e.Platform = platformName
				return e
			}
			return scmError(contract.CapServiceControl, err)
		}
		return nil
	}
	return nil
}
