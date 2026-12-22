package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// progressInterval is the minimum time between two progress lines.
const progressInterval = 500 * time.Millisecond

// progress prints plain-text progress lines, at most one per interval. The
// first and the final update are always printed.
type progress struct {
	mu    sync.Mutex
	w     io.Writer
	label string
	every time.Duration
	now   func() time.Time
	last  time.Time
	done  bool
}

func newProgress(w io.Writer, label string) *progress {
	return &progress{w: w, label: label, every: progressInterval, now: time.Now}
}

// update reports done bytes out of total (total <= 0 means unknown).
func (p *progress) update(done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return
	}
	final := total > 0 && done >= total
	t := p.now()
	if !final && !p.last.IsZero() && t.Sub(p.last) < p.every {
		return
	}
	p.last = t
	p.done = final
	if total > 0 {
		fmt.Fprintf(p.w, "%s: %s of %s (%d%%)\n", p.label, humanSize(done), humanSize(total), done*100/total)
	} else {
		fmt.Fprintf(p.w, "%s: %s\n", p.label, humanSize(done))
	}
}

// watchDirSize prints the total size of the files in dir every interval until
// the returned function is called. It is used for downloads that expose no
// progress callback.
func watchDirSize(w io.Writer, label, dir string) (stop func()) {
	quit := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(progressInterval)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				if n := dirSize(dir); n > 0 {
					fmt.Fprintf(w, "%s: %s received\n", label, humanSize(n))
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(quit)
			<-finished
		})
	}
}

func dirSize(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, e.Name())); err == nil {
			n += info.Size()
		}
	}
	return n
}

// humanSize formats a byte count with binary units.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

// shortHash returns the first 12 characters of a hex digest.
func shortHash(sum string) string {
	if len(sum) > 12 {
		return sum[:12]
	}
	return sum
}
