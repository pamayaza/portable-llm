// llm-wizard opens a page in the browser where a person creates a portable-llm
// USB stick step by step: choose the drive, the runtimes and the models, then
// build. The work is done by the wizard package; this file only reads the
// command line and wires Ctrl+C.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/pamayaza/portable-llm/src/internal/hf"
	"github.com/pamayaza/portable-llm/src/internal/releases"
	"github.com/pamayaza/portable-llm/src/internal/wizard"
)

// Exit codes.
const (
	exitOK          = 0
	exitError       = 1
	exitUsage       = 2
	exitInterrupted = 130
)

const (
	minPort = 1024
	maxPort = 65535
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is runContext with Ctrl+C (and SIGTERM) wired to the context.
func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, give the next one its default effect, so that a
	// second Ctrl+C quits a shutdown that is taking long.
	go func() {
		<-ctx.Done()
		stop()
	}()
	return runContext(ctx, args, stdout, stderr)
}

// config holds the parsed command line.
type config struct {
	noBrowser bool
	port      int
	// The three addresses below exist for tests: they replace GitHub, Hugging
	// Face and the host of the raw llama.cpp license text.
	githubAPI string
	hfBase    string
	rawBase   string
}

// flagError wraps an error the flag package has already printed.
type flagError struct{ error }

func parseArgs(args []string, stderr io.Writer) (config, error) {
	var c config
	flags := flag.NewFlagSet("llm-wizard", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, `Usage: llm-wizard [options]

Opens a page in your browser where you create a portable-llm USB stick step by
step: choose the drive, the llama.cpp runtimes and the models, then build. The
wizard needs an internet connection to build and writes only inside the folder you
choose. The one exception is the optional "Format a drive" button (Windows
only): it erases a removable drive that you pick and confirm by typing its
letter, and Windows asks for administrator permission.

Options:
  --no-browser   do not open a browser; print the address instead
  --port <n>     port for the wizard page (1024-65535); default: a free port
  --help         show this text

For tests only (each address must be a plain http:// address on this computer,
such as http://127.0.0.1:8080, so the Hugging Face token can never be sent to
another computer):
  --github-api <url>  use this server instead of https://api.github.com
  --hf-base <url>     use this server instead of https://huggingface.co
  --raw-base <url>    use this address instead of
                      https://raw.githubusercontent.com/ggml-org/llama.cpp/
                      for the license of a llama.cpp release
`)
	}
	flags.BoolVar(&c.noBrowser, "no-browser", false, "do not open a browser")
	flags.IntVar(&c.port, "port", 0, "port")
	flags.StringVar(&c.githubAPI, "github-api", "", "GitHub API address (tests only)")
	flags.StringVar(&c.hfBase, "hf-base", "", "Hugging Face address (tests only)")
	flags.StringVar(&c.rawBase, "raw-base", "", "raw license address (tests only)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, err
		}
		return c, flagError{err}
	}
	if flags.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q (options start with --)", flags.Arg(0))
	}
	if c.port != 0 && (c.port < minPort || c.port > maxPort) {
		return c, fmt.Errorf("--port %d is out of range: use a number from %d to %d, or leave it out for a free port", c.port, minPort, maxPort)
	}
	for _, f := range []struct{ name, value string }{
		{"--github-api", c.githubAPI}, {"--hf-base", c.hfBase}, {"--raw-base", c.rawBase},
	} {
		if err := checkLocalURL(f.name, f.value); err != nil {
			return c, err
		}
	}
	return c, nil
}

// checkLocalURL accepts an empty value or a plain http address on this computer.
// The test addresses replace the real services, and the Hugging Face token is
// sent to --hf-base, so they may only ever point at the loopback interface.
func checkLocalURL(name, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s %q is not usable: write it like http://127.0.0.1:8080", name, raw)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); !(ip != nil && ip.IsLoopback()) && !strings.EqualFold(host, "localhost") {
		return fmt.Errorf("%s %q is not on this computer: only http://127.0.0.1 and http://localhost addresses are accepted, because this option exists for tests", name, raw)
	}
	return nil
}

// runContext runs llm-wizard and returns the process exit code.
func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, err := parseArgs(args, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		var fe flagError
		if !errors.As(err, &fe) { // the flag package has already printed its own errors
			fmt.Fprintf(stderr, "llm-wizard: %v\n", err)
		}
		fmt.Fprintln(stderr, "Run llm-wizard --help for the list of options.")
		return exitUsage
	}

	opts := wizard.Options{
		Port: cfg.port,
		Log:  stdout,
		HF:   hf.Options{BaseURL: cfg.hfBase},
		// The wizard reads the token from HF_TOKEN itself; it is never an option.
		Releases:    releases.Options{BaseURL: cfg.githubAPI},
		LicenseBase: cfg.rawBase,
	}
	if cfg.noBrowser {
		opts.OpenBrowser = func(string) error { return nil }
	}

	fmt.Fprintln(stdout, "llm-wizard: create a portable-llm USB stick step by step, in your browser.")
	fmt.Fprintln(stdout, "Press Ctrl+C to stop.")
	if err := wizard.Run(ctx, opts); err != nil {
		fmt.Fprintf(stderr, "llm-wizard: %v\n", err)
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "Interrupted.")
			return exitInterrupted
		}
		return exitError
	}
	fmt.Fprintln(stdout, "Stopped.")
	return exitOK
}
