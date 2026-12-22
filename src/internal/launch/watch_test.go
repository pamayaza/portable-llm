package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

func fastOpts(read func(string) error) WatchOptions {
	return WatchOptions{Interval: 5 * time.Millisecond, Read: read}
}

func TestWatchOneFailureIsIgnored(t *testing.T) {
	var calls, fired atomic.Int32
	read := func(string) error {
		if calls.Add(1) == 2 {
			return errors.New("blip")
		}
		return nil
	}
	stop := Watch(context.Background(), "x", fastOpts(read), func() { fired.Add(1) })
	defer stop()
	time.Sleep(150 * time.Millisecond)
	if calls.Load() < 5 {
		t.Fatalf("only %d checks ran", calls.Load())
	}
	if fired.Load() != 0 {
		t.Fatal("one failed check must not fire")
	}
}

func TestWatchTwoFailuresFireOnce(t *testing.T) {
	var fired atomic.Int32
	ch := make(chan struct{}, 4)
	read := func(string) error { return errors.New("gone") }
	stop := Watch(context.Background(), "x", fastOpts(read), func() { fired.Add(1); ch <- struct{}{} })
	defer stop()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not fire")
	}
	time.Sleep(100 * time.Millisecond)
	if fired.Load() != 1 {
		t.Fatalf("fired %d times, want 1", fired.Load())
	}
}

func TestWatchStopPreventsFiring(t *testing.T) {
	var fired atomic.Int32
	read := func(string) error { return errors.New("gone") }
	opts := WatchOptions{Interval: 100 * time.Millisecond, Read: read}
	stop := Watch(context.Background(), "x", opts, func() { fired.Add(1) })
	stop()
	stop() // twice is fine
	time.Sleep(400 * time.Millisecond)
	if fired.Load() != 0 {
		t.Fatal("fired after stop")
	}
}

func TestWatchMissingPackFolder(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")
	ch := make(chan struct{}, 1)
	stop := Watch(context.Background(), missing, WatchOptions{Interval: 5 * time.Millisecond}, func() { ch <- struct{}{} })
	defer stop()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not notice the missing folder")
	}
}

func TestWatchReadPack(t *testing.T) {
	dir := t.TempDir()
	if err := ReadPack(dir); err == nil {
		t.Fatal("ReadPack succeeded without pack.json")
	}
	p := filepath.Join(dir, manifest.FileName)
	if err := os.WriteFile(p, []byte(`{"version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ReadPack(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := ReadPack(dir); err == nil {
		t.Fatal("ReadPack succeeded after pack.json was removed")
	}
}

func TestPinExecutableRuns(t *testing.T) {
	// Best effort: the result may be an error (locked-memory limit) but the call
	// must return and never panic.
	_ = PinExecutable()
}

func TestWatchBlockedReadPastStuckLimitFiresOnce(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls, fired atomic.Int32
	read := func(string) error {
		calls.Add(1)
		<-release
		return nil
	}
	ch := make(chan struct{}, 4)
	opts := WatchOptions{Interval: 5 * time.Millisecond, Read: read,
		ReadTimeout: 10 * time.Millisecond, StuckTimeout: 80 * time.Millisecond}
	stop := Watch(context.Background(), "x", opts, func() { fired.Add(1); ch <- struct{}{} })
	defer stop()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("a read stuck past the limit did not count as lost")
	}
	time.Sleep(100 * time.Millisecond)
	if fired.Load() != 1 {
		t.Fatalf("fired %d times, want 1", fired.Load())
	}
	if calls.Load() != 1 {
		t.Fatalf("%d reads started; a blocked read must not be followed by new ones", calls.Load())
	}
}

func TestWatchSlowReadThatAnswersIsNeverLost(t *testing.T) {
	var calls, fired atomic.Int32
	read := func(string) error {
		calls.Add(1)
		time.Sleep(60 * time.Millisecond) // slower than ReadTimeout, faster than StuckTimeout
		return nil
	}
	opts := WatchOptions{Interval: 5 * time.Millisecond, Read: read,
		ReadTimeout: 10 * time.Millisecond, StuckTimeout: 2 * time.Second}
	stop := Watch(context.Background(), "x", opts, func() { fired.Add(1) })
	defer stop()
	time.Sleep(500 * time.Millisecond)
	if calls.Load() < 3 {
		t.Fatalf("only %d reads ran", calls.Load())
	}
	if fired.Load() != 0 {
		t.Fatal("a slow read that answers must not fire")
	}
}

func TestWatchPendingThenErrorIsOneFailure(t *testing.T) {
	var calls, fired atomic.Int32
	read := func(string) error {
		n := calls.Add(1)
		if n == 1 {
			time.Sleep(40 * time.Millisecond)
			return errors.New("late error")
		}
		return nil
	}
	opts := WatchOptions{Interval: 5 * time.Millisecond, Read: read,
		ReadTimeout: 10 * time.Millisecond, StuckTimeout: 2 * time.Second}
	stop := Watch(context.Background(), "x", opts, func() { fired.Add(1) })
	defer stop()
	time.Sleep(400 * time.Millisecond)
	if calls.Load() < 3 {
		t.Fatalf("only %d reads ran", calls.Load())
	}
	if fired.Load() != 0 {
		t.Fatal("a pending read followed by one error must not fire")
	}
}

func TestPackUnreadable(t *testing.T) {
	bad := WatchOptions{Interval: 10 * time.Millisecond, Read: func(string) error { return errors.New("gone") }}
	if !PackUnreadable("x", bad) {
		t.Fatal("unreadable pack reported as readable")
	}
	good := WatchOptions{Interval: 10 * time.Millisecond, Read: func(string) error { return nil }}
	if PackUnreadable("x", good) {
		t.Fatal("readable pack reported as unreadable")
	}
	block := make(chan struct{})
	defer close(block)
	// A slow read that answers in the end is not a lost pack.
	slow := WatchOptions{Interval: 10 * time.Millisecond, ReadTimeout: 10 * time.Millisecond,
		StuckTimeout: 5 * time.Second, Read: func(string) error { time.Sleep(60 * time.Millisecond); return nil }}
	if PackUnreadable("x", slow) {
		t.Fatal("a slow read that answers must not be unreadable")
	}
	// A read that never answers is a lost pack once the stuck limit has passed,
	// with the real ordering of the limits (stuck longer than the read timeout).
	stuck := WatchOptions{Interval: 10 * time.Millisecond, ReadTimeout: 10 * time.Millisecond,
		StuckTimeout: 100 * time.Millisecond, Read: func(string) error { <-block; return nil }}
	start := time.Now()
	if !PackUnreadable("x", stuck) {
		t.Fatal("a read stuck past the limit not reported as unreadable")
	}
	if took := time.Since(start); took < 100*time.Millisecond || took > 3*time.Second {
		t.Fatalf("took %v; it must wait for the stuck limit and no longer", took)
	}
	if DefaultStuckTimeout <= DefaultReadTimeout {
		t.Fatal("the stuck limit must be longer than the read timeout, or a pending read can never be stuck")
	}
}

// A read timeout longer than the stuck limit (set by hand) must not stretch the
// wait: the first check ends at the stuck limit.
func TestPackUnreadableWaitIsBoundedByTheStuckLimit(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	opts := WatchOptions{Interval: 10 * time.Millisecond, ReadTimeout: 5 * time.Second,
		StuckTimeout: 100 * time.Millisecond, Read: func(string) error { <-block; return nil }}
	start := time.Now()
	if !PackUnreadable("x", opts) {
		t.Fatal("a read stuck past the limit not reported as unreadable")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %v; the stuck limit was 100ms", took)
	}
}
