//go:build windows

package diskformat

import "syscall"

// createNoWindow is the Windows process flag that gives a console program no
// console window of its own.
const createNoWindow = 0x08000000

// hideWindow makes the PowerShell that formats start without any window: the
// wizard has its own console, and the person should see nothing but the
// Windows administrator prompt.
func hideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
