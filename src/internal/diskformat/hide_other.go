//go:build !windows

package diskformat

import "syscall"

// hideWindow has nothing to do outside Windows.
func hideWindow() *syscall.SysProcAttr { return nil }
