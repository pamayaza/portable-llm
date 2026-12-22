//go:build !windows && !linux && !darwin

package hw

// totalRAM is not implemented on this platform; 0 means unknown.
func totalRAM() uint64 { return 0 }
