package hw

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/sysarch"
)

const runTimeout = 15 * time.Second

// DefaultProbes returns probes backed by the real system.
func DefaultProbes() Probes {
	return Probes{
		GOOS:       runtime.GOOS,
		GOARCH:     sysarch.Native(),
		Run:        runCommand,
		FileExists: fileExists,
		TotalRAM:   totalRAM,
		Getenv:     os.Getenv,
	}
}

// runCommand runs name with args and returns its standard output. Standard
// error is discarded so it can never end up mixed into parsed output.
func runCommand(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// parseMemInfo reads MemTotal (in kB) from the contents of /proc/meminfo.
func parseMemInfo(s string) uint64 {
	for _, line := range strings.Split(s, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || kb > (^uint64(0))>>10 {
			return 0
		}
		return kb << 10
	}
	return 0
}

// parseSysctlMemsize parses the output of "sysctl -n hw.memsize".
func parseSysctlMemsize(s string) uint64 {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}
