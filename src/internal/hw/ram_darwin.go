//go:build darwin

package hw

func totalRAM() uint64 {
	out, err := runCommand("sysctl", "-n", "hw.memsize")
	if err != nil {
		return 0
	}
	return parseSysctlMemsize(out)
}
