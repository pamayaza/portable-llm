// llm-run launches a portable-llm pack from where it lives, for example a USB stick.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/browser"
	"github.com/pamayaza/portable-llm/src/internal/hw"
	"github.com/pamayaza/portable-llm/src/internal/launch"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/selector"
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
	minCtx  = 256
	// maxThreads and maxGPULayers only catch typos; llama-server copes with
	// larger values by itself.
	maxThreads   = 1024
	maxGPULayers = 1000

	// skillsTools are the only llama-server tools --skills turns on. They only
	// read; exec_shell_command, write_file and edit_file are never enabled.
	skillsTools = "read_file,file_glob_search,grep_search"

	// behaviorRules is the system message the chat window of llama-server
	// starts every new chat with while the file tools are on. Without it a small
	// model that is told "The tool execution was denied" tends to try again with
	// other parameters instead of accepting the answer. Programs that call the
	// API directly do not get it.
	behaviorRules = `Tool rules. If a tool call returns "The tool execution was denied", the person refused it on purpose: ` +
		`do not try that tool again, do not try another tool for the same purpose, and do not guess why. ` +
		`Say in one or two sentences that you could not do it because they declined, and ask what they want instead. ` +
		`Never state what a file or folder contains unless a tool really returned it. ` +
		`Answer in the language the person writes in.`
)

// watchInterval is how often the pack is checked; zero means the default.
// Tests shorten it.
var watchInterval time.Duration

// watchRead replaces the real check of the pack when not nil. Tests set it.
var watchRead func(packRoot string) error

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
	pack      string
	noBrowser bool
	// systemBrowser is accepted for older command lines: opening the default
	// browser is now what happens without stickBrowser.
	systemBrowser bool
	// stickBrowser opens a Chromium-based browser (not Edge) with a profile
	// inside the pack, so the chat list travels with the stick.
	stickBrowser bool
	// skills turns on the read-only llama-server tools.
	skills  bool
	list    bool
	model   string
	backend string
	// arch is the --arch value ("amd64" or "arm64"); empty uses the processor
	// of this PC.
	arch string
	port int
	ctx  int

	threads   int // 0: llama-server's default
	gpuLayers int
	// gpuLayersSet tells --gpu-layers 0 (CPU only) from the option left out.
	gpuLayersSet bool
}

// flagError wraps an error the flag package has already printed.
type flagError struct{ error }

// direct reports whether the selector page is skipped.
func (c config) direct() bool { return c.model != "" || c.backend != "" }

func parseArgs(args []string, stderr io.Writer) (config, error) {
	var c config
	flags := flag.NewFlagSet("llm-run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintf(stderr, `Usage: llm-run [options]

Starts a local language model from this pack. Without --model or --backend it
opens a page in your browser where you choose the model, backend and port.

Options:
  --pack <dir>      pack folder (default: the folder holding this program)
  --no-browser      do not open a browser; print the address instead
  --system-browser  open your default browser (this is the default); the chat
                    list stays on that PC
  --stick-browser   keep the chat list on the stick: open Chrome, Brave or
                    Chromium (never Edge) with a profile inside the pack
                    (data/browser). Do not sign in to any account in that
                    window, and delete data/browser if you did. The chats are
                    stored there unencrypted
  --list            print the models and backends of the pack and exit
  --model <id>      start this model directly, without the selector page
  --backend <name>  backend to use (cuda, vulkan or cpu); default: recommended
  --arch <name>     runtime architecture: amd64 (Intel or AMD) or arm64 (ARM);
                    default: the processor of this PC. Only useful with a pack
                    that holds both; an ARM PC can also run the amd64 runtime
  --port <n>        port for the model server (1024-65535); default: %d when
                    it is free (the browser keeps the chat list per port),
                    otherwise a free port
  --ctx <n>         context size in tokens (how much text the model can see at
                    once); default: 8192. Bigger values need more memory.
  --threads <n>     CPU threads for generation (1-%d); default: chosen by the
                    model server
  --gpu-layers <n>  model layers to place on the graphics card (0-%d; 0 means
                    none); default: chosen from the hardware. Lower it if the
                    card runs out of memory. Ignored by the cpu backend.
  --skills          let the model read files with llama-server's experimental
                    read-only tools (%s). They can read
                    any file your user can read, not only the pack. Put
                    instructions for the model in the skills folder of the pack
`, launch.PreferredPort, maxThreads, maxGPULayers, skillsTools)
	}
	flags.StringVar(&c.pack, "pack", "", "pack folder")
	flags.BoolVar(&c.noBrowser, "no-browser", false, "do not open a browser")
	flags.BoolVar(&c.systemBrowser, "system-browser", false, "open the default browser")
	flags.BoolVar(&c.stickBrowser, "stick-browser", false, "browser profile on the stick")
	flags.BoolVar(&c.skills, "skills", false, "read-only file tools")
	flags.BoolVar(&c.list, "list", false, "list models and backends")
	flags.StringVar(&c.model, "model", "", "model id")
	flags.StringVar(&c.backend, "backend", "", "backend")
	archFlag := flags.String("arch", "", "runtime architecture")
	flags.IntVar(&c.port, "port", 0, "port")
	flags.IntVar(&c.ctx, "ctx", 0, "context size")
	flags.IntVar(&c.threads, "threads", 0, "CPU threads")
	flags.IntVar(&c.gpuLayers, "gpu-layers", 0, "layers on the GPU")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, err
		}
		return c, flagError{err}
	}
	if flags.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q (options start with --)", flags.Arg(0))
	}
	if c.systemBrowser && c.stickBrowser {
		return c, errors.New("--system-browser and --stick-browser cannot be combined: the first keeps the chat list on this PC, the second on the stick")
	}
	arch, err := parseArch(*archFlag)
	if err != nil {
		return c, err
	}
	c.arch = arch
	c.gpuLayersSet = flagGiven(flags, "gpu-layers")
	if flagGiven(flags, "threads") && (c.threads < 1 || c.threads > maxThreads) {
		return c, fmt.Errorf("--threads %d is out of range: use a number from 1 to %d, or leave it out for the default", c.threads, maxThreads)
	}
	if c.gpuLayersSet && (c.gpuLayers < 0 || c.gpuLayers > maxGPULayers) {
		return c, fmt.Errorf("--gpu-layers %d is out of range: use a number from 0 to %d (0 keeps the model off the graphics card), or leave it out to choose automatically", c.gpuLayers, maxGPULayers)
	}
	if c.port != 0 && (c.port < minPort || c.port > maxPort) {
		return c, fmt.Errorf("--port %d is out of range: use a number from %d to %d, or leave it out for a free port", c.port, minPort, maxPort)
	}
	if c.ctx != 0 && c.ctx < minCtx {
		return c, fmt.Errorf("--ctx %d is too small: use %d or more, or leave it out for the default", c.ctx, minCtx)
	}
	if c.list && (c.direct() || c.port != 0 || c.ctx != 0 || c.threads != 0 || c.gpuLayersSet || c.skills) {
		return c, errors.New("--list cannot be combined with --model, --backend, --port, --ctx, --threads, --gpu-layers or --skills")
	}
	if c.port != 0 && !c.direct() {
		return c, errors.New("--port needs --model or --backend; in the selector page you choose the port yourself")
	}
	if (flagGiven(flags, "threads") || c.gpuLayersSet) && !c.direct() {
		return c, errors.New("--threads and --gpu-layers need --model or --backend; the selector page uses the automatic settings")
	}
	return c, nil
}

// flagGiven reports whether the named option was on the command line.
func flagGiven(flags *flag.FlagSet, name string) bool {
	found := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

// gpuLayersFor returns the layer count for the server: the --gpu-layers value
// when given, otherwise the automatic choice.
func gpuLayersFor(cfg config, auto int) int {
	if cfg.gpuLayersSet {
		return cfg.gpuLayers
	}
	return auto
}

// packRoot returns the pack folder: the --pack value, or the folder that
// holds the running executable.
func packRoot(override string) (string, error) {
	if override != "" {
		return filepath.Abs(override)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot find where llm-run is located: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Dir(exe), nil
}

// runContext runs llm-run and returns the process exit code.
func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, err := parseArgs(args, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		var fe flagError
		if !errors.As(err, &fe) { // the flag package has already printed its own errors
			fmt.Fprintf(stderr, "llm-run: %v\n", err)
		}
		fmt.Fprintln(stderr, "Run llm-run --help for the list of options.")
		return exitUsage
	}

	root, err := packRoot(cfg.pack)
	if err != nil {
		fmt.Fprintf(stderr, "llm-run: %v\n", err)
		return exitError
	}
	m, err := manifest.Load(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "llm-run: %s was not found in %s.\n"+
				"Keep llm-run in the pack folder, next to %s, or point to the pack with --pack <folder>.\n",
				manifest.FileName, root, manifest.FileName)
		} else {
			fmt.Fprintf(stderr, "llm-run: cannot load the pack at %s: %v\n", root, err)
		}
		return exitError
	}

	if !cfg.list {
		// Best effort: failure never stops the program.
		_ = launch.PinExecutable()
	}

	probes := hw.DefaultProbes()
	if cfg.arch != "" {
		if err := checkForcedArch(manifestOSName(probes.GOOS), probes.GOARCH, cfg.arch); err != nil {
			fmt.Fprintf(stderr, "llm-run: %v\n", err)
			return exitUsage
		}
		probes.GOARCH = cfg.arch
	}
	switch {
	case cfg.list:
		return list(stdout, root, m, hw.Detect(probes), cfg.arch != "")
	case cfg.direct():
		return direct(ctx, cfg, root, m, hw.Detect(probes), stdout, stderr)
	}
	sys := hw.Detect(probes)
	if note := archNotice(m, sys.OS, sys.Arch, cfg.arch != ""); note != "" {
		fmt.Fprintln(stdout, note)
	}
	return interactive(ctx, cfg, root, probes, stdout, stderr)
}

func interactive(ctx context.Context, cfg config, root string, probes hw.Probes, stdout, stderr io.Writer) int {
	opts := selector.Options{
		PackRoot: root, Probes: probes, Log: stdout, CtxSize: cfg.ctx,
		PreferredPort: launch.PreferredPort,
		ExtraArgs:     serverExtraArgs(cfg),
	}
	if !cfg.skills {
		// The page offers the tools as a box, off until the user ticks it.
		opts.FileToolsArgs = fileToolsArgs()
	}
	// A start with the tools may fail on a runtime too old for --tools.
	opts.Start = func(ctx context.Context, o launch.Options) (*launch.Server, error) {
		if cfg.skills {
			o.WorkDir = root
		}
		srv, err := launch.Start(ctx, o)
		return srv, skillsError(err)
	}
	if cfg.noBrowser {
		opts.OpenBrowser = func(string) error { return nil }
	} else {
		opts.OpenBrowser = browserOpener(cfg, root, stdout)
	}
	if cfg.skills {
		announceSkills(stdout, root)
	}
	if err := selector.Run(ctx, opts); err != nil {
		fmt.Fprintf(stderr, "llm-run: %v\n", err)
		return exitError
	}
	fmt.Fprintln(stdout, "Stopped.")
	return exitOK
}

func direct(ctx context.Context, cfg config, root string, m *manifest.Manifest, info hw.Info, stdout, stderr io.Writer) int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(stderr, "llm-run: "+format+"\n", args...)
		return exitError
	}

	var md manifest.Model
	switch {
	case cfg.model != "":
		var ok bool
		if md, ok = m.FindModel(cfg.model); !ok {
			return fail("model %q is not in this pack; available models: %s (see llm-run --list)", cfg.model, modelIDs(m))
		}
	case len(m.Models) == 1:
		md = m.Models[0]
	default:
		return fail("choose a model with --model <id>; available models: %s", modelIDs(m))
	}

	backends := selector.Backends(m, info.OS, info.Arch)
	if len(backends) == 0 {
		return fail("this pack has no runtime for %s/%s; add one with llm-pack", info.OS, info.Arch)
	}
	backend := cfg.backend
	if backend == "" {
		choice := hw.Choose(info, backends, md.Size)
		backend = choice.Backend
		fmt.Fprintf(stdout, "Backend: %s. %s\n", backend, choice.Reason)
	} else if !contains(backends, backend) {
		return fail("backend %q is not in this pack for %s/%s; available backends: %s",
			backend, info.OS, info.Arch, strings.Join(backends, ", "))
	}

	// The watcher runs from before the start, so pulling the stick while the
	// model loads is covered too. When it fires it also cancels the start.
	startCtx, cancelStart := context.WithCancel(ctx)
	defer cancelStart()
	watchOpts := launch.WatchOptions{Interval: watchInterval, Read: watchRead}
	lost := make(chan struct{})
	stopWatch := launch.Watch(ctx, root, watchOpts, func() {
		close(lost)
		cancelStart()
	})
	defer stopWatch()
	// reportLost prints the one message of a lost pack (the same text the page
	// mode prints) and stops the server, if there is one.
	reportLost := func(srv *launch.Server) int {
		fmt.Fprintf(stderr, "llm-run: %s\n", launch.LostMessage)
		if srv != nil {
			if err := srv.Stop(); err != nil {
				fmt.Fprintf(stdout, "Could not stop llama-server: %v\n", err)
			}
		}
		return exitError
	}
	isLost := func() bool {
		select {
		case <-lost:
			return true
		default:
			return false
		}
	}

	if cfg.skills {
		announceSkills(stdout, root)
	}
	if note := archNotice(m, info.OS, info.Arch, cfg.arch != ""); note != "" {
		fmt.Fprintln(stdout, note)
	}
	fmt.Fprintf(stdout, "Starting %s with %s. Loading the model can take a few minutes...\n", md.ID, backend)
	startOpts := launch.Options{
		PackRoot:      root,
		ModelID:       md.ID,
		Backend:       backend,
		OS:            info.OS,
		Arch:          info.Arch,
		Port:          cfg.port,
		PreferredPort: launch.PreferredPort,
		ExtraArgs:     serverExtraArgs(cfg),
		CtxSize:       cfg.ctx,
		GPULayers:     gpuLayersFor(cfg, hw.Choose(info, []string{backend}, md.Size).GPULayers),
		GPULayersSet:  cfg.gpuLayersSet,
		Threads:       cfg.threads,
		// A big model on a slow USB stick can take a while to load.
		HealthTimeout: 10 * time.Minute,
	}
	if cfg.skills {
		startOpts.WorkDir = root
	}
	srv, err := launch.Start(startCtx, startOpts)
	err = skillsErrorIf(cfg.skills, err)
	if err != nil {
		if isLost() {
			// Start has already killed the process it began.
			return reportLost(nil)
		}
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "Interrupted.")
			return exitInterrupted
		}
		if launch.PackUnreadable(root, watchOpts) {
			return reportLost(nil)
		}
		return fail("%v%s", err, archHint(m, info.OS, hw.DefaultProbes().GOARCH, info.Arch))
	}

	chat := strings.TrimRight(srv.URL, "/") + "/"
	fmt.Fprintf(stdout, "Ready: %s\nPress Ctrl+C to stop.\n", chat)
	if srv.PortFallback {
		fmt.Fprintf(stdout, "Port %d was busy, so port %d is used. Conversations saved in earlier runs belong to port %d and are not listed here.\n",
			launch.PreferredPort, srv.Port, launch.PreferredPort)
	}
	if !cfg.noBrowser {
		if err := browserOpener(cfg, root, stdout)(chat); err != nil {
			fmt.Fprintf(stdout, "Could not open a browser (%v). Open %s yourself.\n", err, chat)
		}
	}

	exited := make(chan error, 1)
	go func() { exited <- srv.Wait() }()
	select {
	case <-lost:
		return reportLost(srv)
	case <-ctx.Done():
		if isLost() {
			return reportLost(srv)
		}
		if err := srv.Stop(); err != nil {
			return fail("%v", err)
		}
		fmt.Fprintln(stdout, "Stopped.")
		return exitOK
	case err := <-exited:
		// A pulled stick can kill llama-server (bus error) before the watcher
		// has seen two failed checks: report that, not a crash.
		if isLost() || launch.PackUnreadable(root, watchOpts) {
			return reportLost(srv)
		}
		if err != nil {
			return fail("llama-server stopped unexpectedly: %v (log: %s)", err, srv.LogPath)
		}
		return fail("llama-server stopped unexpectedly (log: %s)", srv.LogPath)
	}
}

// serverExtraArgs returns the llama-server arguments that come from the
// command line of llm-run: nothing, or the read-only tools for --skills.
func serverExtraArgs(cfg config) []string {
	if cfg.skills {
		return fileToolsArgs()
	}
	return nil
}

// fileToolsArgs are the llama-server arguments that let the model read files:
// the three read-only tools and the behavior rules for the chat window.
func fileToolsArgs() []string {
	rules, err := json.Marshal(map[string]string{"systemMessage": behaviorRules})
	if err != nil { // a map of two strings cannot fail to encode
		panic(err)
	}
	return []string{"--tools", skillsTools, "--webui-config", string(rules)}
}

// skillsDir is the folder of the pack with the instructions for the model.
func skillsDir(root string) string { return filepath.Join(root, "skills") }

// announceSkills tells the user what --skills turns on and where the skills
// live.
func announceSkills(w io.Writer, root string) {
	dir := skillsDir(root)
	fmt.Fprintf(w, "--skills: the model can use llama-server's experimental tools %s.\n", strings.ReplaceAll(skillsTools, ",", ", "))
	fmt.Fprintln(w, "They read files on this PC with your permissions, not only the ones in the pack. The chat window asks before the model uses one (Allow once, Always allow or Deny), but a program that calls the server directly is not asked. Use them only with models you trust.")
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		fmt.Fprintf(w, "This pack has no skills folder yet. Create %s and put one .md file per skill in it.\n", dir)
	} else {
		fmt.Fprintf(w, "Skills folder: %s\n", dir)
	}
	fmt.Fprintf(w, "To use a skill, tell the model in the chat, for example: Read the file %s and follow it.\n",
		filepath.Join(dir, "<name>.md"))
}

// skillsErrorIf adds the --skills hint to a failed start when --skills is on.
func skillsErrorIf(on bool, err error) error {
	if !on {
		return err
	}
	return skillsError(err)
}

// skillsError says what to try when llama-server does not start with --skills
// because the runtime is too old to know the --tools option. Any other failure
// (a missing library, a busy port) is returned unchanged: the hint would only
// mislead.
func skillsError(err error) error {
	if err == nil || !(strings.Contains(err.Error(), "--tools") || strings.Contains(err.Error(), "--webui-config")) {
		return err
	}
	return fmt.Errorf("%w\n--skills passes --tools to llama-server, which only newer llama.cpp releases understand. "+
		"If the message above says the option is not valid, add a newer runtime to the pack with llm-pack, or start llm-run without --skills", err)
}

// browserOpener returns the function that opens a page: the default browser
// unless --stick-browser is given, which asks for a Chromium-based browser
// with a profile inside the pack. Nothing is written to the stick by default.
func browserOpener(cfg config, root string, stdout io.Writer) func(string) error {
	if !cfg.stickBrowser {
		return selector.DefaultOpenBrowser
	}
	dir, err := launch.BrowserProfileDir(root)
	if err != nil {
		fmt.Fprintf(stdout, "Cannot prepare the browser profile in the pack (%v), so the page opens in your default browser. "+
			"Its chat list stays on this PC and does not travel with the USB stick.\n", err)
		return selector.DefaultOpenBrowser
	}
	return (&browser.Opener{ProfileDir: dir, Log: stdout}).Open
}

func list(stdout io.Writer, root string, m *manifest.Manifest, info hw.Info, forced bool) int {
	fmt.Fprintf(stdout, "Pack: %s\n", root)
	fmt.Fprintf(stdout, "This system: %s/%s, memory %s", info.OS, info.Arch, humanSize(info.RAMBytes))
	for _, g := range info.GPUs {
		fmt.Fprintf(stdout, ", GPU %s (%s)", g.Name, humanSize(g.VRAMBytes))
	}
	fmt.Fprintln(stdout)

	if note := archNotice(m, info.OS, info.Arch, forced); note != "" {
		fmt.Fprintln(stdout, note)
	}
	backends := selector.Backends(m, info.OS, info.Arch)
	fmt.Fprintln(stdout, "\nModels:")
	if len(m.Models) == 0 {
		fmt.Fprintln(stdout, "  (none)")
	}
	for _, md := range m.Models {
		line := fmt.Sprintf("  %s  %s", md.ID, humanSize(uint64(md.Size)))
		if c := hw.Choose(info, backends, md.Size); len(backends) > 0 {
			line += "  recommended backend: " + c.Backend
		}
		fmt.Fprintln(stdout, line)
	}

	fmt.Fprintf(stdout, "\nBackends for %s/%s:\n", info.OS, m.ArchFor(info.OS, info.Arch))
	if len(backends) == 0 {
		fmt.Fprintln(stdout, "  (none)")
	}
	for _, b := range backends {
		fmt.Fprintf(stdout, "  %s\n", b)
	}
	if len(m.Models) > 0 && len(backends) > 0 {
		fmt.Fprintf(stdout, "\n%s\n", hw.Choose(info, backends, m.Models[0].Size).Reason)
	}
	return exitOK
}

func modelIDs(m *manifest.Manifest) string {
	ids := make([]string, 0, len(m.Models))
	for _, md := range m.Models {
		ids = append(ids, md.ID)
	}
	if len(ids) == 0 {
		return "(none)"
	}
	return strings.Join(ids, ", ")
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func humanSize(n uint64) string {
	if n == 0 {
		return "unknown"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}
