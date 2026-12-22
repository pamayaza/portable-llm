package selector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/hw"
	"github.com/pamayaza/portable-llm/src/internal/launch"
)

// llama-server dies (as with a bus error on a pulled stick) while the pack is
// unreadable: Run must return exactly the lost message, not "stopped
// unexpectedly".
func TestRunServerDeathWithUnreadablePackReportsLoss(t *testing.T) {
	root, _ := fakePack(t)
	var gone atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	urls := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			PackRoot:      root,
			Probes:        hw.Probes{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
			Start:         fakeStart,
			OpenBrowser:   func(u string) error { urls <- u; return nil },
			WatchInterval: 200 * time.Millisecond,
			WatchRead: func(string) error {
				if gone.Load() {
					return errors.New("gone")
				}
				return nil
			},
		})
	}()
	pageURL := <-urls
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Post(pageURL+"api/start", "application/json",
		strings.NewReader(`{"model":"tiny","backend":"cpu"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil || out["url"] == "" {
		t.Fatalf("start: status %d: %s", resp.StatusCode, b)
	}
	gone.Store(true)
	_, _ = httpGet(t, strings.TrimRight(out["url"], "/")+"/quit")
	select {
	case err := <-done:
		if err == nil || err.Error() != launch.LostMessage {
			t.Fatalf("Run returned %v, want exactly the lost message", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return")
	}
}
