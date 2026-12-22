package wizard

import (
	"context"
	"testing"
	"time"
)

// waitJobs(0) is a plain check: it must say true when nothing runs and false
// while a build is still running, every time, not only when the scheduler is
// kind.
func TestWaitJobsZeroIsADeterministicCheck(t *testing.T) {
	a := newApp(context.Background(), Options{}, 0)
	for range 200 {
		if !a.waitJobs(0) {
			t.Fatal("waitJobs(0) said a build is running, but none is")
		}
	}

	a.jobsDone.Add(1)
	a.activeJobs.Add(1)
	for range 200 {
		if a.waitJobs(0) {
			t.Fatal("waitJobs(0) said everything finished while a build runs")
		}
	}
	if a.waitJobs(20 * time.Millisecond) {
		t.Fatal("waitJobs gave up waiting but reported success")
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		a.activeJobs.Add(-1)
		a.jobsDone.Done()
	}()
	if !a.waitJobs(5 * time.Second) {
		t.Fatal("waitJobs did not notice that the build finished")
	}
	if !a.waitJobs(0) {
		t.Fatal("waitJobs(0) still says a build is running after it finished")
	}
}

// A build that startJob is still counting (it holds mu) must not be missed by
// waitJobs(0): the check waits for startJob and then sees the build.
func TestWaitJobsZeroWaitsForABuildBeingStarted(t *testing.T) {
	a := newApp(context.Background(), Options{}, 0)
	a.mu.Lock() // startJob is in the middle of its work
	res := make(chan bool, 1)
	go func() { res <- a.waitJobs(0) }()
	select {
	case v := <-res:
		a.mu.Unlock()
		t.Fatalf("waitJobs(0) answered %v while a build was being started", v)
	case <-time.After(100 * time.Millisecond):
	}
	a.jobsDone.Add(1) // startJob counts the build and leaves
	a.activeJobs.Add(1)
	a.mu.Unlock()
	if v := <-res; v {
		t.Fatal("waitJobs(0) said everything finished, but a build was just started")
	}
	a.activeJobs.Add(-1)
	a.jobsDone.Done()
}
