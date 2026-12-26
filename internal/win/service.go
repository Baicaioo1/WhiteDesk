//go:build windows

package win

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	ServiceName       = "WhiteDeskSvc"
	LegacyServiceName = "LanDeskSvc"
)

var (
	pStartServiceCtrlDispatcherW   = advapi32.NewProc("StartServiceCtrlDispatcherW")
	pRegisterServiceCtrlHandlerExW = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	pSetServiceStatus              = advapi32.NewProc("SetServiceStatus")
	pOpenSCManagerW                = advapi32.NewProc("OpenSCManagerW")
	pCreateServiceW                = advapi32.NewProc("CreateServiceW")
	pOpenServiceW                  = advapi32.NewProc("OpenServiceW")
	pChangeServiceConfigW          = advapi32.NewProc("ChangeServiceConfigW")
	pStartServiceW                 = advapi32.NewProc("StartServiceW")
	pControlService                = advapi32.NewProc("ControlService")
	pDeleteService                 = advapi32.NewProc("DeleteService")
	pQueryServiceStatus            = advapi32.NewProc("QueryServiceStatus")
	pCloseServiceHandle            = advapi32.NewProc("CloseServiceHandle")

	pRegCreateKeyExW = advapi32.NewProc("RegCreateKeyExW")
	pRegOpenKeyExW   = advapi32.NewProc("RegOpenKeyExW")
	pRegSetValueExW  = advapi32.NewProc("RegSetValueExW")
	pRegQueryValueEx = advapi32.NewProc("RegQueryValueExW")
	pRegDeleteValueW = advapi32.NewProc("RegDeleteValueW")
	pRegCloseKey     = advapi32.NewProc("RegCloseKey")

	pCreateMutexW = kernel32.NewProc("CreateMutexW")
	pFindWindowW  = user32.NewProc("FindWindowW")

	pOpenProcessToken     = advapi32.NewProc("OpenProcessToken")
	pDuplicateTokenEx     = advapi32.NewProc("DuplicateTokenEx")
	pSetTokenInformation  = advapi32.NewProc("SetTokenInformation")
	pCreateProcessAsUserW = advapi32.NewProc("CreateProcessAsUserW")
	pWaitForSingleObject  = kernel32.NewProc("WaitForSingleObject")
	pTerminateProcess     = kernel32.NewProc("TerminateProcess")
)

const (
	serviceWin32OwnProcess = 0x00000010

	serviceStopped   = 0x00000001
	serviceStartPend = 0x00000002
	serviceStopPend  = 0x00000003
	serviceRunning   = 0x00000004

	serviceAcceptStop          = 0x00000001
	serviceAcceptShutdown      = 0x00000004
	serviceAcceptSessionChange = 0x00000080

	serviceControlStop          = 0x00000001
	serviceControlInterrogate   = 0x00000004
	serviceControlShutdown      = 0x00000005
	serviceControlSessionChange = 0x0000000E

	scManagerConnect   = 0x0001
	scManagerAllAccess = 0xF003F
	serviceQueryStat   = 0x0004
	serviceAllAccess   = 0xF01FF
	serviceAutoStart   = 0x00000002
	serviceErrorNormal = 0x00000001

	hkeyCurrentUser  = uintptr(0x80000001)
	hkeyLocalMachine = uintptr(0x80000002)
	keyRead          = 0x20019
	keySetValue      = 0x0002
	keyWrite         = 0x20006
	regSZ            = 1
	errAlreadyExists = syscall.Errno(183)

	tokenAllAccess = 0x000F01FF
	maximumAllowed = 0x02000000
	secImpersonate = 2
	tokenPrimary   = 1
	tokenSessionId = 12
	tokenUIAccess  = 26
	createNoWindow = 0x08000000
)

type serviceTableEntry struct {
	Name *uint16
	Proc uintptr
}

type serviceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

var (
	svcStatusHandle uintptr
	svcStopCh       chan struct{}
	svcSessCh       chan struct{}
	svcRunFn        func(stop <-chan struct{}, sessChanged <-chan struct{})

	svcHandlerProc = syscall.NewCallback(func(control, eventType, eventData, context uintptr) uintptr {
		switch uint32(control) {
		case serviceControlStop, serviceControlShutdown:
			reportSvcStatus(serviceStopPend, 0, 3000)
			select {
			case <-svcStopCh:
			default:
				close(svcStopCh)
			}
			return 0
		case serviceControlSessionChange:
			select {
			case svcSessCh <- struct{}{}:
			default:
			}
			return 0
		case serviceControlInterrogate:
			return 0
		}
		return 120 // ERROR_CALL_NOT_IMPLEMENTED
	})

	svcMainProc = syscall.NewCallback(func(argc uintptr, argv uintptr) uintptr {
		name := UTF16(ServiceName)
		h, _, _ := pRegisterServiceCtrlHandlerExW.Call(uintptr(unsafe.Pointer(name)), svcHandlerProc, 0)
		runtime.KeepAlive(name)
		if h == 0 {
			return 0
		}
		svcStatusHandle = h
		reportSvcStatus(serviceStartPend, 0, 3000)
		reportSvcStatus(serviceRunning, serviceAcceptStop|serviceAcceptShutdown|serviceAcceptSessionChange, 0)
		if svcRunFn != nil {
			svcRunFn(svcStopCh, svcSessCh)
		}
		reportSvcStatus(serviceStopped, 0, 0)
		return 0
	})
)

func reportSvcStatus(state, accepted, waitHint uint32) {
	if svcStatusHandle == 0 {
		return
	}
	st := serviceStatus{
		ServiceType:      serviceWin32OwnProcess,
		CurrentState:     state,
		ControlsAccepted: accepted,
		WaitHint:         waitHint,
	}
	pSetServiceStatus.Call(svcStatusHandle, uintptr(unsafe.Pointer(&st)))
	runtime.KeepAlive(st)
}

// RunWindowsService connects to the Windows Service Control Manager (Session 0)
// and executes fn until SCM stops or shuts down the service.
func RunWindowsService(fn func(stop <-chan struct{}, sessChanged <-chan struct{})) error {
	svcStopCh = make(chan struct{})
	svcSessCh = make(chan struct{}, 1)
	svcRunFn = fn

	name := UTF16(ServiceName)
	table := [2]serviceTableEntry{
		{Name: name, Proc: svcMainProc},
		{Name: nil, Proc: 0},
	}
	r, _, err := pStartServiceCtrlDispatcherW.Call(uintptr(unsafe.Pointer(&table[0])))
	runtime.KeepAlive(table)
	runtime.KeepAlive(name)
	if r == 0 {
		return err
	}
	return nil
}

// QueryServiceState inspects WhiteDeskSvc directly via Win32 SCM (zero subprocesses).
func QueryServiceState() (installed, running bool) {
	return queryNamedService(ServiceName)
}

// HasLegacyService reports whether the old LanDeskSvc service is still present
// so WhiteDesk can automatically migrate and clean it up.
func HasLegacyService() bool {
	inst, _ := queryNamedService(LegacyServiceName)
	return inst
}

func queryNamedService(svcName string) (installed, running bool) {
	if pOpenSCManagerW.Find() != nil {
		return false, false
	}
	scm, _, _ := pOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return false, false
	}
	defer pCloseServiceHandle.Call(scm)

	name := UTF16(svcName)
	svc, _, _ := pOpenServiceW.Call(scm, uintptr(unsafe.Pointer(name)), serviceQueryStat)
	runtime.KeepAlive(name)
	if svc == 0 {
		return false, false
	}
	defer pCloseServiceHandle.Call(svc)

	var st serviceStatus
	r, _, _ := pQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st)))
	runtime.KeepAlive(st)
	if r == 0 {
		return true, false
	}
	return true, st.CurrentState == serviceRunning || st.CurrentState == serviceStartPend
}

// SpawnSystemProcessInSession launches exePath with cmdArgs inside the active
// physical console session as NT AUTHORITY\SYSTEM with UIAccess enabled, so it
// can capture DXGI/GDI and inject input across UAC, Lock Screen, and Login Screen.
func SpawnSystemProcessInSession(sessionID uint32, exePath, cmdArgs string) (syscall.Handle, error) {
	proc, _, _ := pGetCurrentProcess.Call()
	var hTok syscall.Handle
	if r, _, err := pOpenProcessToken.Call(proc, tokenAllAccess, uintptr(unsafe.Pointer(&hTok))); r == 0 {
		return 0, fmt.Errorf("OpenProcessToken: %v", err)
	}
	defer syscall.CloseHandle(hTok)

	var hPrimary syscall.Handle
	if r, _, err := pDuplicateTokenEx.Call(uintptr(hTok), maximumAllowed, 0, secImpersonate, tokenPrimary, uintptr(unsafe.Pointer(&hPrimary))); r == 0 {
		return 0, fmt.Errorf("DuplicateTokenEx: %v", err)
	}
	defer syscall.CloseHandle(hPrimary)

	sid := sessionID
	if r, _, err := pSetTokenInformation.Call(uintptr(hPrimary), tokenSessionId, uintptr(unsafe.Pointer(&sid)), 4); r == 0 {
		return 0, fmt.Errorf("SetTokenInformation(SessionId=%d): %v", sid, err)
	}
	// Best-effort UIAccess=1 bypasses UIPI on all windows in the console session.
	uiAcc := uint32(1)
	pSetTokenInformation.Call(uintptr(hPrimary), tokenUIAccess, uintptr(unsafe.Pointer(&uiAcc)), 4)

	desk := UTF16(`winsta0\default`)
	var si syscall.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desk
	si.Flags = 1 // STARTF_USESHOWWINDOW
	si.ShowWindow = 0

	fullCmd := fmt.Sprintf(`"%s" %s`, exePath, cmdArgs)
	cmdU16, err := syscall.UTF16FromString(fullCmd)
	if err != nil {
		return 0, err
	}
	appU16 := UTF16(exePath)

	var pi syscall.ProcessInformation
	r, _, callErr := pCreateProcessAsUserW.Call(
		uintptr(hPrimary),
		uintptr(unsafe.Pointer(appU16)),
		uintptr(unsafe.Pointer(&cmdU16[0])),
		0, 0, 0,
		createNoWindow,
		0, 0,
		uintptr(unsafe.Pointer(&si)),
		uintptr(unsafe.Pointer(&pi)),
	)
	runtime.KeepAlive(appU16)
	runtime.KeepAlive(cmdU16)
	runtime.KeepAlive(desk)
	runtime.KeepAlive(si)
	if r == 0 {
		return 0, fmt.Errorf("CreateProcessAsUserW: %v", callErr)
	}
	if pi.Thread != 0 {
		syscall.CloseHandle(pi.Thread)
	}
	if pi.Process == 0 {
		return 0, errors.New("empty process handle")
	}
	return pi.Process, nil
}

// WaitProcessExit waits up to timeoutMs for proc to exit; returns true if exited.
func WaitProcessExit(proc syscall.Handle, timeoutMs uint32) bool {
	if proc == 0 {
		return true
	}
	r, _, _ := pWaitForSingleObject.Call(uintptr(proc), uintptr(timeoutMs))
	return r == 0 // WAIT_OBJECT_0
}

// TerminateAndClose terminates a child process handle and closes it.
func TerminateAndClose(proc *syscall.Handle) {
	if *proc == 0 {
		return
	}
	if !WaitProcessExit(*proc, 0) {
		pTerminateProcess.Call(uintptr(*proc), 0)
		WaitProcessExit(*proc, 1500)
	}
	syscall.CloseHandle(*proc)
	*proc = 0
}

// InstallOrUpdateService registers LanDeskSvc as an automatic LocalSystem boot
// service pointing to binCmd (e.g. `"C:\ProgramData\LanDesk\landesk.exe" --service`)
// and starts it immediately. Requires Administrator privileges.
func InstallOrUpdateService(binCmd, displayName string) error {
	scm, _, err := pOpenSCManagerW.Call(0, 0, scManagerAllAccess)
	if scm == 0 {
		return fmt.Errorf("OpenSCManager: %v", err)
	}
	defer pCloseServiceHandle.Call(scm)

	sName := UTF16(ServiceName)
	dName := UTF16(displayName)
	bPath := UTF16(binCmd)

	svc, _, _ := pOpenServiceW.Call(scm, uintptr(unsafe.Pointer(sName)), serviceAllAccess)
	if svc != 0 {
		// Stop old service instance cleanly before updating binary/restarting.
		var st serviceStatus
		pControlService.Call(svc, serviceControlStop, uintptr(unsafe.Pointer(&st)))
		for i := 0; i < 25; i++ {
			if r, _, _ := pQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st))); r == 0 || st.CurrentState == serviceStopped {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		r, _, cerr := pChangeServiceConfigW.Call(
			svc,
			serviceWin32OwnProcess,
			serviceAutoStart,
			serviceErrorNormal,
			uintptr(unsafe.Pointer(bPath)),
			0, 0, 0, 0, 0,
			uintptr(unsafe.Pointer(dName)),
		)
		if r == 0 {
			pCloseServiceHandle.Call(svc)
			return fmt.Errorf("ChangeServiceConfig: %v", cerr)
		}
	} else {
		var cerr error
		svc, _, cerr = pCreateServiceW.Call(
			scm,
			uintptr(unsafe.Pointer(sName)),
			uintptr(unsafe.Pointer(dName)),
			serviceAllAccess,
			serviceWin32OwnProcess,
			serviceAutoStart,
			serviceErrorNormal,
			uintptr(unsafe.Pointer(bPath)),
			0, 0, 0,
			0, // NULL -> LocalSystem (NT AUTHORITY\SYSTEM)
			0,
		)
		if svc == 0 {
			return fmt.Errorf("CreateService: %v", cerr)
		}
	}
	defer pCloseServiceHandle.Call(svc)
	runtime.KeepAlive(sName)
	runtime.KeepAlive(dName)
	runtime.KeepAlive(bPath)

	r, _, serr := pStartServiceW.Call(svc, 0, 0)
	if r == 0 && serr != syscall.Errno(1056 /*ERROR_SERVICE_ALREADY_RUNNING*/) {
		return fmt.Errorf("StartService: %v", serr)
	}
	return nil
}

// StopServiceOnly stops LanDeskSvc if running without deleting its registration.
func StopServiceOnly() error {
	scm, _, err := pOpenSCManagerW.Call(0, 0, scManagerAllAccess)
	if scm == 0 {
		return err
	}
	defer pCloseServiceHandle.Call(scm)
	sName := UTF16(ServiceName)
	svc, _, err := pOpenServiceW.Call(scm, uintptr(unsafe.Pointer(sName)), serviceAllAccess)
	runtime.KeepAlive(sName)
	if svc == 0 {
		return nil
	}
	defer pCloseServiceHandle.Call(svc)
	var st serviceStatus
	pControlService.Call(svc, serviceControlStop, uintptr(unsafe.Pointer(&st)))
	for i := 0; i < 25; i++ {
		if r, _, _ := pQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st))); r == 0 || st.CurrentState == serviceStopped {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// UninstallService stops and deletes WhiteDeskSvc from SCM.
func UninstallService() error {
	return uninstallNamedService(ServiceName)
}

// UninstallLegacyService stops and deletes any old LanDeskSvc service so port
// 7890 is freed cleanly when upgrading to WhiteDesk.
func UninstallLegacyService() error {
	return uninstallNamedService(LegacyServiceName)
}

func uninstallNamedService(svcName string) error {
	scm, _, err := pOpenSCManagerW.Call(0, 0, scManagerAllAccess)
	if scm == 0 {
		return err
	}
	defer pCloseServiceHandle.Call(scm)
	sName := UTF16(svcName)
	svc, _, _ := pOpenServiceW.Call(scm, uintptr(unsafe.Pointer(sName)), serviceAllAccess)
	runtime.KeepAlive(sName)
	if svc == 0 {
		return nil
	}
	defer pCloseServiceHandle.Call(svc)
	var st serviceStatus
	pControlService.Call(svc, serviceControlStop, uintptr(unsafe.Pointer(&st)))
	for i := 0; i < 20; i++ {
		if r, _, _ := pQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st))); r == 0 || st.CurrentState == serviceStopped {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	pDeleteService.Call(svc)
	return nil
}

// SetRunRegistry writes or deletes a Startup Run value directly via Win32 Registry API.
func SetRunRegistry(localMachine bool, valueName, command string) error {
	root := hkeyCurrentUser
	if localMachine {
		root = hkeyLocalMachine
	}
	sub := UTF16(`Software\Microsoft\Windows\CurrentVersion\Run`)
	val := UTF16(valueName)
	var hKey uintptr
	if command == "" {
		r, _, _ := pRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(sub)), 0, keySetValue, uintptr(unsafe.Pointer(&hKey)))
		runtime.KeepAlive(sub)
		if r != 0 {
			return nil
		}
		defer pRegCloseKey.Call(hKey)
		pRegDeleteValueW.Call(hKey, uintptr(unsafe.Pointer(val)))
		runtime.KeepAlive(val)
		return nil
	}
	r, _, _ := pRegCreateKeyExW.Call(root, uintptr(unsafe.Pointer(sub)), 0, 0, 0, keyWrite, 0, uintptr(unsafe.Pointer(&hKey)), 0)
	runtime.KeepAlive(sub)
	if r != 0 {
		return fmt.Errorf("RegCreateKeyExW failed: %d", r)
	}
	defer pRegCloseKey.Call(hKey)
	u16, err := syscall.UTF16FromString(command)
	if err != nil {
		return err
	}
	r2, _, _ := pRegSetValueExW.Call(hKey, uintptr(unsafe.Pointer(val)), 0, regSZ, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)*2))
	runtime.KeepAlive(val)
	runtime.KeepAlive(u16)
	if r2 != 0 {
		return fmt.Errorf("RegSetValueExW failed: %d", r2)
	}
	return nil
}

// HasRunRegistry reports whether valueName exists under HKCU or HKLM Run.
func HasRunRegistry(valueName string) bool {
	sub := UTF16(`Software\Microsoft\Windows\CurrentVersion\Run`)
	val := UTF16(valueName)
	defer runtime.KeepAlive(sub)
	defer runtime.KeepAlive(val)
	for _, root := range []uintptr{hkeyCurrentUser, hkeyLocalMachine} {
		var hKey uintptr
		if r, _, _ := pRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(sub)), 0, keyRead, uintptr(unsafe.Pointer(&hKey))); r == 0 {
			var size uint32
			r2, _, _ := pRegQueryValueEx.Call(hKey, uintptr(unsafe.Pointer(val)), 0, 0, 0, uintptr(unsafe.Pointer(&size)))
			pRegCloseKey.Call(hKey)
			if r2 == 0 && size > 2 {
				return true
			}
		}
	}
	return false
}

// AcquireSingleInstance creates a named session mutex; returns false if another
// UI instance is already running in this user session.
func AcquireSingleInstance(mutexName string) (uintptr, bool) {
	nm := UTF16(mutexName)
	h, _, err := pCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(nm)))
	runtime.KeepAlive(nm)
	if h == 0 {
		return 0, true
	}
	if err == errAlreadyExists {
		syscall.CloseHandle(syscall.Handle(h))
		return 0, false
	}
	return h, true
}

// FindWindowByClass finds an existing top-level window by Win32 class name.
func FindWindowByClass(className string) uintptr {
	cls := UTF16(className)
	h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	runtime.KeepAlive(cls)
	return h
}

// SpawnActiveUserPipeProcess launches `exePath cmdArgs` inside the active
// logged-in console user's primary token (via WTSQueryUserToken) with
// anonymous Stdin/Stdout pipes. This gives a SYSTEM service 100% native access
// to the logged-in user's Windows 10/11 clipboard compartment.
func SpawnActiveUserPipeProcess(exePath, cmdArgs string) (proc syscall.Handle, stdinW *os.File, stdoutR *os.File, sid uint32, err error) {
	sid = ActiveConsoleSessionID()
	if sid == 0xFFFFFFFF || pWTSQueryUserToken.Find() != nil {
		return 0, nil, nil, sid, errors.New("no active console session")
	}
	var userTok syscall.Handle
	if r, _, e := pWTSQueryUserToken.Call(uintptr(sid), uintptr(unsafe.Pointer(&userTok))); r == 0 || userTok == 0 {
		return 0, nil, nil, sid, fmt.Errorf("WTSQueryUserToken: %v", e)
	}
	defer syscall.CloseHandle(userTok)

	var hPrimary syscall.Handle
	if r, _, e := pDuplicateTokenEx.Call(uintptr(userTok), maximumAllowed, 0, secImpersonate, tokenPrimary, uintptr(unsafe.Pointer(&hPrimary))); r == 0 {
		return 0, nil, nil, sid, fmt.Errorf("DuplicateTokenEx(user): %v", e)
	}
	defer syscall.CloseHandle(hPrimary)

	sa := syscall.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(sa))

	var inR, inW, outR, outW syscall.Handle
	if err := syscall.CreatePipe(&inR, &inW, &sa, 0); err != nil {
		return 0, nil, nil, sid, err
	}
	if err := syscall.CreatePipe(&outR, &outW, &sa, 0); err != nil {
		syscall.CloseHandle(inR)
		syscall.CloseHandle(inW)
		return 0, nil, nil, sid, err
	}
	// Parent ends must NOT be inherited by the child process.
	_ = syscall.SetHandleInformation(inW, syscall.HANDLE_FLAG_INHERIT, 0)
	_ = syscall.SetHandleInformation(outR, syscall.HANDLE_FLAG_INHERIT, 0)

	desk := UTF16(`winsta0\default`)
	var si syscall.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desk
	si.Flags = syscall.STARTF_USESHOWWINDOW | syscall.STARTF_USESTDHANDLES
	si.ShowWindow = 0
	si.StdInput = inR
	si.StdOutput = outW
	if nul, err := syscall.Open("NUL", syscall.O_WRONLY, 0); err == nil {
		defer syscall.CloseHandle(nul)
		si.StdErr = nul
	} else {
		si.StdErr = 0
	}

	fullCmd := fmt.Sprintf(`"%s" %s`, exePath, cmdArgs)
	cmdU16, err := syscall.UTF16FromString(fullCmd)
	if err != nil {
		syscall.CloseHandle(inR)
		syscall.CloseHandle(inW)
		syscall.CloseHandle(outR)
		syscall.CloseHandle(outW)
		return 0, nil, nil, sid, err
	}
	appU16 := UTF16(exePath)

	var pi syscall.ProcessInformation
	r, _, callErr := pCreateProcessAsUserW.Call(
		uintptr(hPrimary),
		uintptr(unsafe.Pointer(appU16)),
		uintptr(unsafe.Pointer(&cmdU16[0])),
		0, 0,
		1, // bInheritHandles = TRUE for anonymous stdio pipes
		createNoWindow,
		0, 0,
		uintptr(unsafe.Pointer(&si)),
		uintptr(unsafe.Pointer(&pi)),
	)
	runtime.KeepAlive(appU16)
	runtime.KeepAlive(cmdU16)
	runtime.KeepAlive(desk)
	runtime.KeepAlive(si)

	// Always close child pipe ends in parent immediately.
	syscall.CloseHandle(inR)
	syscall.CloseHandle(outW)

	if r == 0 {
		syscall.CloseHandle(inW)
		syscall.CloseHandle(outR)
		return 0, nil, nil, sid, fmt.Errorf("CreateProcessAsUserW(clip): %v", callErr)
	}
	if pi.Thread != 0 {
		syscall.CloseHandle(pi.Thread)
	}
	return pi.Process, os.NewFile(uintptr(inW), "clip-in"), os.NewFile(uintptr(outR), "clip-out"), sid, nil
}
