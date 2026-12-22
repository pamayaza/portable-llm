package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer that is safe to use from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestHelp(t *testing.T) {
	for _, flagName := range []string{"--help", "-h"} {
		var stdout, stderr bytes.Buffer
		if code := runContext(context.Background(), []string{flagName}, &stdout, &stderr); code != exitOK {
			t.Fatalf("%s: exit code %d, want %d", flagName, code, exitOK)
		}
		for _, want := range []string{"--no-browser", "--port", "Format a drive", "For tests only", "--github-api", "--hf-base", "--raw-base"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("%s: the usage text does not mention %q:\n%s", flagName, want, stderr.String())
			}
		}
	}
}

func TestUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--bogus"}, "flag provided but not defined"},
		{"extra argument", []string{"pack"}, `unexpected argument "pack"`},
		{"port too small", []string{"--port", "80"}, "--port 80 is out of range"},
		{"port too large", []string{"--port", "70000"}, "--port 70000 is out of range"},
		{"port not a number", []string{"--port", "abc"}, "invalid value"},
		{"github https", []string{"--github-api", "https://api.github.com"}, "is not usable"},
		{"github remote", []string{"--github-api", "http://example.org"}, "not on this computer"},
		{"hf remote", []string{"--hf-base", "http://192.0.2.7:80"}, "not on this computer"},
		{"hf with credentials", []string{"--hf-base", "http://user:pw@127.0.0.1:80"}, "is not usable"},
		{"raw not a url", []string{"--raw-base", "raw"}, "is not usable"},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		code := runContext(context.Background(), c.args, &stdout, &stderr)
		if code != exitUsage {
			t.Errorf("%s: exit code %d, want %d (stderr: %s)", c.name, code, exitUsage, stderr.String())
		}
		if !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%s: stderr does not contain %q:\n%s", c.name, c.want, stderr.String())
		}
		if !strings.Contains(stderr.String(), "llm-wizard --help") {
			t.Errorf("%s: stderr does not point to --help:\n%s", c.name, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("%s: a usage error must print nothing on stdout, got %q", c.name, stdout.String())
		}
	}
}

func TestParseArgsAcceptsLocalAddresses(t *testing.T) {
	cfg, err := parseArgs([]string{
		"--no-browser", "--port", "5555",
		"--github-api", "http://127.0.0.1:1234",
		"--hf-base", "http://localhost:2345/",
		"--raw-base", "http://[::1]:3456/raw/",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.noBrowser || cfg.port != 5555 || cfg.githubAPI != "http://127.0.0.1:1234" ||
		cfg.hfBase != "http://localhost:2345/" || cfg.rawBase != "http://[::1]:3456/raw/" {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

// TestRunPrintsAddressAndStopsOnCancel starts the real wizard on a free port,
// checks the first lines it prints and that the page answers, then cancels the
// context the way Ctrl+C does.
func TestRunPrintsAddressAndStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout syncBuffer
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runContext(ctx, []string{"--no-browser", "--port", "0"}, &stdout, &stderr) }()

	urlRe := regexp.MustCompile(`http://127\.0\.0\.1:\d+/#k=[A-Za-z0-9_-]{16,}`)
	var addr string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if addr = urlRe.FindString(stdout.String()); addr != "" {
			break
		}
	}
	if addr == "" {
		t.Fatalf("no wizard address was printed; stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	out := stdout.String()
	if !strings.HasPrefix(out, "llm-wizard:") || !strings.Contains(out, "Press Ctrl+C to stop.") {
		t.Errorf("the first lines do not say what the program is and how to stop it:\n%s", out)
	}
	if strings.Index(out, "Press Ctrl+C") > strings.Index(out, addr) {
		t.Errorf("the stop hint must come before the address line:\n%s", out)
	}

	resp, err := http.Get(addr[:strings.Index(addr, "#")])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(string(body)), "<html") {
		t.Fatalf("the wizard page was not served: status %d", resp.StatusCode)
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("exit code %d after Ctrl+C, want %d; stderr:\n%s", code, exitOK, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("llm-wizard did not stop after the context was cancelled")
	}
	if !strings.Contains(stdout.String(), "Stopped.") {
		t.Errorf("no final 'Stopped.' line:\n%s", stdout.String())
	}
}

func TestRunFailsWhenPortIsBusy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var first syncBuffer
	done := make(chan int, 1)
	go func() { done <- runContext(ctx, []string{"--no-browser"}, &first, io.Discard) }()
	portRe := regexp.MustCompile(`http://127\.0\.0\.1:(\d+)/`)
	var port string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if m := portRe.FindStringSubmatch(first.String()); m != nil {
			port = m[1]
			break
		}
	}
	if port == "" {
		t.Fatalf("the first wizard did not start; stdout:\n%s", first.String())
	}

	var stderr bytes.Buffer
	if code := runContext(context.Background(), []string{"--no-browser", "--port", port}, io.Discard, &stderr); code != exitError {
		t.Errorf("exit code %d on a busy port, want %d", code, exitError)
	}
	if !strings.Contains(stderr.String(), "cannot listen") {
		t.Errorf("the error does not say the port is busy:\n%s", stderr.String())
	}
	cancel()
	<-done
}
