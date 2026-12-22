//go:build windows

package launch

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

// terminateProcess asks the process to stop. Windows has no SIGTERM for
// console programs, so the process is killed straight away.
func terminateProcess(p *os.Process) error {
	return p.Kill()
}

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x2000
	processSetQuota                   = 0x0100
	processTerminate                  = 0x0001
)

// The structures below mirror JOBOBJECT_EXTENDED_LIMIT_INFORMATION and the
// types it contains (the standard library does not define them).
type ioCounters struct {
	ReadOperationCount, WriteOperationCount, OtherOperationCount uint64
	ReadTransferCount, WriteTransferCount, OtherTransferCount    uint64
}

type basicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type extendedLimitInformation struct {
	BasicLimitInformation basicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW   = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJob  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJob = kernel32.NewProc("AssignProcessToJobObject")
	killJobOnce            sync.Once
	killJob                syscall.Handle
	killJobErr             error
)

// bindToLauncher puts the process in a job object that Windows closes when
// this program ends, however it ends (even if it is killed). The job kills its
// processes when it closes, so a llama-server can never outlive the launcher
// and keep the USB stick busy. The job handle is deliberately never closed
// while the program runs. Failure is not fatal: the server then simply behaves
// as it did before, and Stop still works.
func bindToLauncher(p *os.Process) {
	if p == nil {
		return
	}
	killJobOnce.Do(func() {
		h, _, err := procCreateJobObjectW.Call(0, 0)
		if h == 0 {
			killJobErr = err
			return
		}
		var info extendedLimitInformation
		info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
		r, _, err := procSetInformationJob.Call(h, jobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
		if r == 0 {
			killJobErr = err
			_ = syscall.CloseHandle(syscall.Handle(h))
			return
		}
		killJob = syscall.Handle(h)
	})
	if killJob == 0 || killJobErr != nil {
		return
	}
	proc, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(p.Pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(proc)
	_, _, _ = procAssignProcessToJob.Call(uintptr(killJob), uintptr(proc))
}

// startBound starts cmd, binds it to this program (see bindToLauncher) and
// returns the channel that gets the result of cmd.Wait.
func startBound(cmd *exec.Cmd) (<-chan error, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	bindToLauncher(cmd.Process)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	return waited, nil
}
