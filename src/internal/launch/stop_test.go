package launch

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A process that never gets reaped (stuck in uninterruptible I/O on a pulled
// stick) must not make Stop wait for ever: Stop gives up after killWait and
// says so.
func TestStopGivesUpOnAProcessThatNeverGoesAway(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the sleep program")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	oldGrace, oldKill := stopGrace, killWait
	stopGrace, killWait = 20*time.Millisecond, 100*time.Millisecond
	defer func() { stopGrace, killWait = oldGrace, oldKill }()

	// done is never closed: the server looks like a process nobody can reap.
	s := &Server{cmd: cmd, done: make(chan struct{})}
	start := time.Now()
	err := s.Stop()
	if err == nil {
		t.Fatal("Stop reported success for a process that is not gone")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("Stop took %v; it must give up after killWait", took)
	}
}

// When start-up fails and the killed process still cannot be reaped, the error
// must say that it is still running.
func TestStartFailureSaysWhenTheProcessIsStillRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the sleep program")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	oldKill := killWait
	killWait = 100 * time.Millisecond
	defer func() { killWait = oldKill }()

	s := &Server{cmd: cmd, done: make(chan struct{}), URL: "http://127.0.0.1:1", LogPath: filepath.Join(t.TempDir(), "none.log")}
	err := s.waitHealthy(context.Background(), 50*time.Millisecond, 0)
	if err == nil {
		t.Fatal("waitHealthy succeeded against a server that never answers")
	}
	if !strings.Contains(err.Error(), "is still running") {
		t.Fatalf("the error does not say the process is still running: %v", err)
	}
}

// Where terminating the process is already a kill (Windows), Stop must not wait
// for the grace period before it starts counting killWait.
func TestStopDoesNotWaitTheGraceWhenTerminateKills(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the sleep program")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	oldGrace, oldKill, oldTK := stopGrace, killWait, terminateKills
	stopGrace, killWait, terminateKills = 2*time.Second, 100*time.Millisecond, true
	defer func() { stopGrace, killWait, terminateKills = oldGrace, oldKill, oldTK }()

	s := &Server{cmd: cmd, done: make(chan struct{})}
	start := time.Now()
	if err := s.Stop(); err == nil {
		t.Fatal("Stop reported success for a process that is not gone")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Stop took %v: it waited for the grace period although the process was already killed", took)
	}
}
