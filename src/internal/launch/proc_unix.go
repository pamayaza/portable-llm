//go:build !windows && !linux

package launch

import (
	"os"
	"os/exec"
	"syscall"
)

// startBound starts cmd and returns the channel that gets the result of
// cmd.Wait. Nothing ties the process to this program here: only Windows (see
// proc_windows.go) and Linux (see proc_linux.go) do so, and macOS has no
// equivalent.
func startBound(cmd *exec.Cmd) (<-chan error, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	return waited, nil
}

// terminateProcess asks the process to stop politely with SIGTERM.
func terminateProcess(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}
