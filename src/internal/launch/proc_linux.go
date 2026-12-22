//go:build linux

package launch

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// startBound starts cmd so that the kernel kills it when this program ends,
// however it ends (even if it is killed), and returns the channel that gets the
// result of cmd.Wait.
//
// Linux sends the parent-death signal when the thread that created the process
// ends, not the whole program. So one goroutine starts the process and waits
// for it while locked to its thread, which keeps that thread alive for as long
// as the process runs.
func startBound(cmd *exec.Cmd) (<-chan error, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	started := make(chan error, 1)
	waited := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		started <- err
		if err == nil {
			waited <- cmd.Wait()
		}
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return waited, nil
}

// terminateProcess asks the process to stop politely with SIGTERM.
func terminateProcess(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}
