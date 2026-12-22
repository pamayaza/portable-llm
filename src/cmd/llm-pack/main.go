// llm-pack builds a portable-llm pack: a folder holding models and the llama.cpp runtime.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
)

// Exit codes.
const (
	exitOK      = 0
	exitFailure = 1 // the command ran but failed, or verify found problems
	exitUsage   = 2 // unknown subcommand, bad or missing flags
)

const usageText = `llm-pack builds and checks portable-llm packs.

Usage:
  llm-pack init <packdir>
  llm-pack add-model <packdir> --file <path.gguf> [--id ID] [--license <path>]
  llm-pack add-hf <packdir> --repo user/repo --file <file.gguf> [--revision main]
                  [--id ID] [--sha256 HEX]
  llm-pack add-runtime <packdir> (--archive <path> | --url <https://...>)
                  --backend cpu|cuda|vulkan [--os windows] [--arch amd64]
                  [--version bXXXX] [--extra-archive <path>]...
                  [--license <path>] [--sha256 HEX]
  llm-pack add-vcruntime <packdir> [--backend cpu] [--arch amd64]
                  [--from <folder>]
  llm-pack list <packdir>
  llm-pack verify <packdir>
  llm-pack help

Notes:
  add-hf reads an optional Hugging Face access token from the HF_TOKEN
  environment variable only; there is no command-line flag for it.
  add-hf downloads into the pack's data/tmp folder and then moves the file into
  models/, so it needs no second copy of the model on the drive.
  add-runtime reads the llama.cpp release as a .zip (Windows) or a .tar.gz
  (Linux and macOS); the format is detected from the file itself, whatever its
  name. --zip and --extra-zip still work as other names of --archive and
  --extra-archive. add-runtime defaults to --os windows --arch amd64. Packs for
  Linux or macOS are built by passing --os linux|macos and --arch amd64|arm64
  together with the matching llama.cpp release archive.
  An archive with no LICENSE file needs --license, except when it is downloaded
  with --url from a llama.cpp release on github.com/ggml-org/llama.cpp: then
  the LICENSE of that release is downloaded and used for you.
  add-vcruntime copies the Microsoft Visual C++ runtime DLLs (x64: vcruntime140.dll,
  vcruntime140_1.dll, msvcp140.dll; arm64: only vcruntime140.dll and
  msvcp140.dll) next to llama-server.exe of a Windows pack,
  from this PC's Windows system folder or from --from. Run add-runtime for
  windows first. The files must be for the processor type of the runtime;
  arm64 runtimes need only vcruntime140.dll and msvcp140.dll. The files keep
  Microsoft's own license terms.
  Ctrl-C stops downloads, copies and checks cleanly; a second Ctrl-C quits at
  once. An interrupted add-hf download is kept so running it again resumes it.
  verify exits with code 1 when anything is wrong.
  Usage errors exit with code 2.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	// NotifyContext swallows Ctrl-C. After the first one, say so and restore
	// the default handler (stop) so a second Ctrl-C quits immediately, even
	// during a phase that cannot be interrupted cleanly.
	go func() {
		<-ctx.Done()
		fmt.Fprintln(os.Stderr, "interrupt received: stopping, please wait (press Ctrl-C again to quit immediately)")
		stop()
	}()
	os.Exit(runContext(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one llm-pack command line (without the program name) and
// returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	return runContext(context.Background(), args, stdout, stderr)
}

func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "help", "--help", "-h", "-help":
		fmt.Fprint(stdout, usageText)
		return exitOK
	case "init":
		err = cmdInit(rest, stdout)
	case "add-model":
		err = cmdAddModel(ctx, rest, stdout, stderr)
	case "add-hf":
		err = cmdAddHF(ctx, rest, stdout, stderr)
	case "add-runtime":
		err = cmdAddRuntime(ctx, rest, stdout, stderr)
	case "add-vcruntime":
		err = cmdAddVCRuntime(ctx, rest, stdout)
	case "list":
		err = cmdList(rest, stdout)
	case "verify":
		err = cmdVerify(ctx, rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n\n%s", cmd, usageText)
		return exitUsage
	}
	return report(err, stdout, stderr)
}

// usageError marks a mistake in the command line.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return &usageError{fmt.Sprintf(format, a...)} }

// problemsError is returned by verify: the problems are already listed.
type problemsError struct{ count int }

func (e *problemsError) Error() string { return fmt.Sprintf("%d problem(s) found", e.count) }

func report(err error, stdout, stderr io.Writer) int {
	var ue *usageError
	var pe *problemsError
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, usageText)
		return exitOK
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "error: %s\n\n%s", ue.msg, usageText)
		return exitUsage
	case errors.As(err, &pe):
		return exitFailure
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "error: cancelled")
		return exitFailure
	default:
		fmt.Fprintf(stderr, "error: %v\n", err)
		return exitFailure
	}
}

// parseFlags parses flags and positional arguments in any order. It returns
// the positional arguments. A flag that does not exist (including any
// attempt to pass a token) is a usage error.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, flagError(err, args)
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// flagError rewrites flag package errors. The error text only ever names the
// flag, never its value, so a secret typed by mistake is not echoed back.
func flagError(err error, args []string) error {
	msg := err.Error()
	if strings.Contains(strings.ToLower(msg), "token") {
		return usagef("tokens are not accepted on the command line: set the HF_TOKEN environment variable instead")
	}
	return usagef("%s", msg)
}

// packDirArg checks that exactly one positional argument (the pack folder) was given.
func packDirArg(cmd string, pos []string) (string, error) {
	switch len(pos) {
	case 0:
		return "", usagef("%s needs the pack folder, for example: llm-pack %s ./mypack", cmd, cmd)
	case 1:
		return pos[0], nil
	default:
		return "", usagef("%s takes one pack folder, got %d arguments: %s", cmd, len(pos), strings.Join(pos, " "))
	}
}
