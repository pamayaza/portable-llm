//go:build !windows

package sysarch

import "runtime"

func native() string { return runtime.GOARCH }
