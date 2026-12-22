package launch

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"testing"
)

// TestMain lets the test binary act as a fake llama-server: when
// PLLM_FAKE_SERVER=1 the process serves HTTP instead of running tests. The
// tests copy the test binary into a synthetic pack as llama-server(.exe).
//
// Environment knobs for the fake:
//
//	PLLM_FAKE_DELAY_MS  /health answers 503 until this many ms have passed
//	PLLM_FAKE_EXIT      exit at once with this code, after printing to stderr
func TestMain(m *testing.M) {
	if os.Getenv("PLLM_FAKE_SERVER") == "1" {
		runFakeServer()
		return
	}
	os.Exit(m.Run())
}

func fakeArg(name string) string {
	for i, a := range os.Args {
		if a == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

func runFakeServer() {
	if code := os.Getenv("PLLM_FAKE_EXIT"); code != "" {
		fmt.Fprintln(os.Stderr, "fake llama-server: error: simulated crash while loading the model")
		n, _ := strconv.Atoi(code)
		os.Exit(n)
	}
	delay, _ := strconv.Atoi(os.Getenv("PLLM_FAKE_DELAY_MS"))
	start := time.Now()

	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		os.Exit(0)
	}()

	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if time.Since(start) < time.Duration(delay)*time.Millisecond {
			w.WriteHeader(http.StatusServiceUnavailable)
			writeJSON(w, map[string]string{"status": "loading model"})
			return
		}
		writeJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		env := map[string]string{}
		for _, kv := range os.Environ() {
			name := envName(kv)
			env[name] = kv[len(name)+1:]
		}
		writeJSON(w, env)
	})
	mux.HandleFunc("/args", func(w http.ResponseWriter, r *http.Request) {
		cwd, _ := os.Getwd()
		writeJSON(w, map[string]any{"args": os.Args, "cwd": cwd})
	})
	mux.HandleFunc("/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "bye"})
		go func() {
			time.Sleep(50 * time.Millisecond)
			os.Exit(7)
		}()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"path": r.URL.Path})
	})

	addr := net.JoinHostPort(fakeArg("--host"), fakeArg("--port"))
	fmt.Println("fake llama-server: listening on", addr)
	fmt.Fprintln(os.Stderr, "fake llama-server: stderr line")
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, "fake llama-server: listen failed:", err)
		os.Exit(2)
	}
}
