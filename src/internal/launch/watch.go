package launch

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// LostMessage is what the user sees when the pack can no longer be read, for
// example because the USB stick was pulled out.
const LostMessage = "The USB stick or pack folder is no longer readable. " +
	"The model has been stopped. Plug the stick back in and start llm-run again."

const (
	// DefaultWatchInterval is how often the pack is checked.
	DefaultWatchInterval = 2 * time.Second
	// lostAfter is how many failed checks in a row mean the pack is gone.
	lostAfter = 2
)

// WatchOptions tunes Watch. The zero value is what programs use.
type WatchOptions struct {
	// Interval between two checks; DefaultWatchInterval when zero.
	Interval time.Duration
	// Read does one check of the pack folder; ReadPack when nil.
	Read func(packRoot string) error
	// ReadTimeout is how long one check waits for its read before the read is
	// reported as pending; DefaultReadTimeout when zero.
	ReadTimeout time.Duration
	// StuckTimeout is how long one read may stay unanswered before the pack
	// counts as lost; DefaultStuckTimeout when zero.
	StuckTimeout time.Duration
}

// DefaultReadTimeout is how long one check waits for its read. A slow stick
// can make one read take seconds while the model loads, so a read that is
// still running is only pending, not a failure.
const DefaultReadTimeout = 1500 * time.Millisecond

// DefaultStuckTimeout is how long one read may go without any answer before
// the pack counts as lost (a pulled stick can leave a read blocked for good).
const DefaultStuckTimeout = 15 * time.Second

// readState is the result of one check.
type readState int

const (
	readOK      readState = iota // the read answered without error
	readFailed                   // the read answered with an error
	readPending                  // a read is still running; neither success nor failure
	readStuck                    // a read has had no answer for the stuck limit
)

type inflight struct {
	res   chan error
	start time.Time
}

// checker runs one read at a time. A read that does not answer in time keeps
// running in its own goroutine and is pending; no new read starts until it
// ends, so blocked reads never pile up. Only one goroutine may call check.
type checker struct {
	read  func(string) error
	limit time.Duration
	stuck time.Duration
	cur   *inflight
}

func newChecker(opts WatchOptions) *checker {
	read := opts.Read
	if read == nil {
		read = ReadPack
	}
	limit := opts.ReadTimeout
	if limit <= 0 {
		limit = DefaultReadTimeout
	}
	stuck := opts.StuckTimeout
	if stuck <= 0 {
		stuck = DefaultStuckTimeout
	}
	return &checker{read: read, limit: limit, stuck: stuck}
}

func (c *checker) check(packRoot string) readState {
	wait := time.Duration(0)
	if c.cur == nil {
		cur := &inflight{res: make(chan error, 1), start: time.Now()}
		c.cur = cur
		read := c.read
		go func() { cur.res <- read(packRoot) }()
		wait = min(c.limit, c.stuck) // never wait past the stuck limit
	}
	cur := c.cur
	var err error
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case err = <-cur.res:
		case <-t.C:
			return c.unanswered(cur)
		}
	} else {
		select {
		case err = <-cur.res:
		default:
			return c.unanswered(cur)
		}
	}
	c.cur = nil
	if err != nil {
		return readFailed
	}
	return readOK
}

func (c *checker) unanswered(cur *inflight) readState {
	if time.Since(cur.start) >= c.stuck {
		return readStuck
	}
	return readPending
}

// PackUnreadable tells whether the pack is gone. It is for the moment
// llama-server dies on its own: the cause may be a pulled stick (for example a
// bus error) that the watcher has not yet noticed. It returns false as soon as
// one read works and true after two failed reads in a row. A read that has not
// answered yet is unknown: it is awaited until it answers or has been stuck for
// the stuck limit, and then the pack counts as gone. So the call can take up to
// the stuck limit when the stick does not answer at all.
func PackUnreadable(packRoot string, opts WatchOptions) bool {
	interval := opts.Interval
	if interval <= 0 {
		interval = DefaultWatchInterval
	}
	chk := newChecker(opts)
	for fails := 0; ; {
		switch chk.check(packRoot) {
		case readOK:
			return false
		case readPending:
			time.Sleep(interval / 2)
			continue
		case readStuck:
			return true
		}
		fails++
		if fails >= lostAfter {
			return true
		}
		time.Sleep(interval / 2)
	}
}

// ReadPack really reads a few bytes of pack.json from the device. On Linux the
// cached pages of the file are dropped first, otherwise the read would be
// served from memory even with the stick gone.
func ReadPack(packRoot string) error {
	f, err := os.Open(filepath.Join(packRoot, manifest.FileName))
	if err != nil {
		return err
	}
	defer f.Close()
	dropCache(f)
	buf := make([]byte, 16)
	n, err := io.ReadFull(f, buf)
	if n > 0 {
		return nil
	}
	if err == nil || err == io.EOF || err == io.ErrUnexpectedEOF {
		return fmt.Errorf("%s is empty", manifest.FileName)
	}
	return err
}

// Watch checks the pack about every two seconds. After two failed checks in a
// row it calls onLost once, from its own goroutine, and stops. The returned
// function stops the watcher early; it is safe to call more than once and from
// onLost. After it returns, onLost is not called any more unless the call was
// already under way. Cancelling ctx also stops the watcher.
func Watch(ctx context.Context, packRoot string, opts WatchOptions, onLost func()) (stop func()) {
	interval := opts.Interval
	if interval <= 0 {
		interval = DefaultWatchInterval
	}
	chk := newChecker(opts)
	done := make(chan struct{})
	var once sync.Once
	stop = func() { once.Do(func() { close(done) }) }

	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		fails := 0
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
			}
			switch chk.check(packRoot) {
			case readOK:
				fails = 0
				continue
			case readPending:
				continue
			case readFailed:
				fails++
				if fails < lostAfter {
					continue
				}
			}
			select {
			case <-done:
			case <-ctx.Done():
			default:
				stop()
				onLost()
			}
			return
		}
	}()
	return stop
}
