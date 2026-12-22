package wizard

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/hf"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/pack"
	"github.com/pamayaza/portable-llm/src/internal/releases"
	llmruntime "github.com/pamayaza/portable-llm/src/internal/runtime"
	"github.com/pamayaza/portable-llm/src/internal/vcruntime"
)

// progressEvery is the shortest time between two progress updates of a step.
// It is a variable so tests can lower it.
var progressEvery = 250 * time.Millisecond

const (
	stateRunning   = "running"
	stateDone      = "done"
	stateFailed    = "failed"
	stateCancelled = "cancelled"

	// maxLogLines and maxLogLine bound the log a job keeps.
	maxLogLines = 500
	maxLogLine  = 300

	// maxLicenseBytes caps the llama.cpp license text fetched automatically.
	maxLicenseBytes = 1 << 20
)

// stepView is one step of a job as the page sees it.
type stepView struct {
	Title  string `json:"title"`
	State  string `json:"state"` // waiting, running, done or failed
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	Detail string `json:"detail"`
}

// jobResult is what a finished build reports.
type jobResult struct {
	PackPath string   `json:"packPath"`
	Summary  []string `json:"summary"`
	Warnings []string `json:"warnings"`
}

// jobView is the answer of GET /api/job.
type jobView struct {
	State  string     `json:"state"`
	Steps  []stepView `json:"steps"`
	Log    []string   `json:"log"`
	Result *jobResult `json:"result"`
	Error  string     `json:"error"`
}

// job is one build.
type job struct {
	id       string
	cancelFn context.CancelFunc

	mu     sync.Mutex
	state  string
	steps  []stepView
	log    []string
	result *jobResult
	errMsg string
}

func (j *job) cancel() { j.cancelFn() }

// snapshot returns a copy of the job that is safe to encode.
func (j *job) snapshot() jobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return jobView{
		State:  j.state,
		Steps:  append([]stepView{}, j.steps...),
		Log:    append([]string{}, j.log...),
		Result: j.result,
		Error:  j.errMsg,
	}
}

func (j *job) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if len(line) > maxLogLine {
		line = line[:maxLogLine] + "..."
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.log = append(j.log, line)
	if len(j.log) > maxLogLines {
		j.log = j.log[len(j.log)-maxLogLines:]
	}
}

func (j *job) setStep(i int, state, detail string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := &j.steps[i]
	s.State = state
	if detail != "" || state == "running" {
		s.Detail = detail
	}
	if state == "done" && s.Total > 0 && s.Done < s.Total {
		s.Done = s.Total
	}
}

func (j *job) detail(i int, detail string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.steps[i].Detail = detail
}

// progress records the bytes done of a step; a total below zero means unknown
// and keeps the planned one.
func (j *job) progress(i int, done, total int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := &j.steps[i]
	s.Done = done
	if total >= 0 {
		s.Total = total
	}
}

// finish records how the job ended.
func (j *job) finish(state, errMsg string, res *jobResult) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state, j.errMsg, j.result = state, errMsg, res
}

// job returns the job with this id, or nil.
func (a *app) job(id string) *job {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.jobs[id]
}

// startJob starts the build of a valid plan in the background. Only one build
// runs at a time.
func (a *app) startJob(p *buildPlan) (*job, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("cannot create an id for the build: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running != nil {
		return nil, errors.New("A build is already running. Wait for it to finish, or cancel it first.")
	}
	if a.formatting {
		return nil, errors.New("A drive is being formatted. Wait for it to finish before building.")
	}
	if a.ctx.Err() != nil {
		return nil, errors.New("The wizard is shutting down.")
	}
	ctx, cancel := context.WithCancel(a.ctx)
	j := &job{id: hex.EncodeToString(raw[:]), cancelFn: cancel, state: stateRunning, log: []string{}}
	for _, s := range p.steps {
		j.steps = append(j.steps, stepView{Title: s.title, State: "waiting", Total: s.bytes})
	}
	a.jobs[j.id] = j
	a.running = j
	a.jobsDone.Add(1)
	a.activeJobs.Add(1)

	r := &runner{a: a, j: j, p: p, ctx: ctx}
	go func() {
		defer a.jobsDone.Done()
		defer a.activeJobs.Add(-1)
		defer cancel()
		state, msg, res := r.run()
		// Free the slot before the end is visible, so a page that sees the end
		// can start the next build at once.
		a.mu.Lock()
		a.running = nil
		a.mu.Unlock()
		j.finish(state, msg, res)
	}()
	return j, nil
}

// throttle passes progress to emit at most once per interval. The latest value
// that arrived in between is sent when the interval ends, so a stalled
// download still shows its last position.
type throttle struct {
	every time.Duration
	now   func() time.Time
	emit  func(done, total int64)

	mu          sync.Mutex
	last        time.Time
	pending     bool
	done, total int64
	timer       *time.Timer
	closed      bool
}

func newThrottle(emit func(done, total int64)) *throttle {
	return &throttle{every: progressEvery, now: time.Now, emit: emit}
}

func (t *throttle) update(done, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.done, t.total = done, total
	n := t.now()
	if t.last.IsZero() || n.Sub(t.last) >= t.every {
		t.sendLocked(n)
		return
	}
	t.pending = true
	if t.timer == nil {
		t.timer = time.AfterFunc(t.every-n.Sub(t.last), t.fire)
	}
}

func (t *throttle) sendLocked(at time.Time) {
	t.last = at
	t.pending = false
	t.emit(t.done, t.total)
}

// fire sends the pending value when the interval is over.
func (t *throttle) fire() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timer = nil
	if t.closed || !t.pending {
		return
	}
	t.sendLocked(t.now())
}

// stop sends the pending value, if any, and ignores later updates.
func (t *throttle) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	if t.pending {
		t.pending = false
		t.emit(t.done, t.total)
	}
}

// packTemp is the temporary area of a build, <pack>/data/tmp. It lies on the
// drive of the pack, so a finished download is renamed into models/ instead of
// copied. It removes only what the build created.
type packTemp struct {
	dataDir, tmpDir string
	subs            []string
}

func newPackTemp(packDir string) *packTemp {
	return &packTemp{dataDir: filepath.Join(packDir, "data"), tmpDir: filepath.Join(packDir, "data", "tmp")}
}

// sub returns the private folder name inside data/tmp, creating it.
func (t *packTemp) sub(name string) (string, error) {
	dir := filepath.Join(t.tmpDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("cannot create the temporary folder %s (is the drive read-only or full?): %w", dir, err)
	}
	for _, have := range t.subs {
		if have == dir {
			return dir, nil
		}
	}
	t.subs = append(t.subs, dir)
	return dir, nil
}

// finish removes the temporary folders of the build and then data/tmp and
// data/ when they are empty. After a failure or a cancel a folder that holds
// the partial download of a model is kept, so the next run resumes it.
func (t *packTemp) finish(success bool) {
	for _, dir := range t.subs {
		if !success && hasPartFile(dir) {
			os.Remove(filepath.Join(dir, "LICENSE"))
			os.Remove(filepath.Join(dir, "LICENSE.part"))
			continue
		}
		os.RemoveAll(dir)
	}
	os.Remove(t.tmpDir) // only succeeds when empty
	os.Remove(t.dataDir)
}

func hasPartFile(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".part") {
			return true
		}
	}
	return false
}

var hfNameInvalidRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// hfWorkName names the folder a model is downloaded into. It depends only on
// the repository, revision and file, so a later run finds the ".part" file of
// an interrupted download and resumes it.
func hfWorkName(repo, revision, file string) string {
	clean := hfNameInvalidRe.ReplaceAllString(repo+"-"+file, "-")
	if len(clean) > 80 {
		clean = clean[:80]
	}
	sum := sha256.Sum256([]byte(repo + "|" + revision + "|" + file))
	return "hf-" + clean + "-" + hex.EncodeToString(sum[:4])
}

// runner executes the steps of one plan.
type runner struct {
	a   *app
	j   *job
	p   *buildPlan
	ctx context.Context
	tmp *packTemp

	warnings  []string // what the person should read, besides the plan's warnings
	launchers []string // the llm-run files copied into the pack
}

func (r *runner) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	for _, w := range r.warnings {
		if w == msg {
			return
		}
	}
	r.warnings = append(r.warnings, msg)
}

// run executes every step and returns how the job ended.
func (r *runner) run() (state, errMsg string, res *jobResult) {
	success := false
	defer func() {
		if r.tmp != nil {
			r.tmp.finish(success)
		}
	}()
	packPath := r.p.packPath
	for i, s := range r.p.steps {
		if r.ctx.Err() != nil {
			return stateCancelled, r.cancelledMessage(), nil
		}
		r.j.setStep(i, "running", "")
		r.j.logf("%s...", s.title)
		err := r.exec(i, s)
		switch {
		case err == nil:
			r.j.setStep(i, "done", "")
		case r.ctx.Err() != nil:
			r.j.setStep(i, "failed", "Cancelled")
			r.j.logf("Cancelled.")
			return stateCancelled, r.cancelledMessage(), nil
		default:
			msg := r.a.say(err)
			r.j.setStep(i, "failed", msg)
			r.j.logf("Failed: %s", msg)
			return stateFailed, fmt.Sprintf("The step %q failed: %s. Everything that finished before it is safe in %s. To continue, run the wizard again with the same choices (choose to add to the existing pack if the wizard was restarted): finished downloads are kept and a partly downloaded model resumes where it stopped.",
				s.title, strings.TrimRight(msg, ". "), packPath), nil
		}
	}
	success = true
	r.j.logf("Done.")
	return stateDone, "", r.result()
}

func (r *runner) cancelledMessage() string {
	return fmt.Sprintf("The build was cancelled. Everything that finished before is safe in %s. To continue, run the wizard again with the same choices (choose to add to the existing pack if the wizard was restarted): a partly downloaded model resumes where it stopped.", r.p.packPath)
}

func (r *runner) exec(i int, s stepSpec) error {
	switch s.kind {
	case stepInit:
		return r.initPack()
	case stepRuntime:
		return r.addRuntime(i, r.p.targets[s.idx])
	case stepVCRuntime:
		return r.addVCRuntime(i)
	case stepModel:
		return r.addModel(i, r.p.models[s.idx])
	case stepLaunchers:
		return r.copyLaunchers(i)
	case stepVerify:
		return r.verify(i)
	}
	return fmt.Errorf("internal error: unknown step kind %d", s.kind)
}

// initPack creates the pack folder and pack.json, or reuses the existing pack.
func (r *runner) initPack() error {
	root := r.p.packPath
	existed := false
	if fi, err := os.Lstat(filepath.Join(root, manifest.FileName)); err == nil && fi.Mode().IsRegular() {
		existed = true
	}
	if err := pack.Init(root); err != nil {
		return err
	}
	if !existed {
		r.a.markOwned(root)
	}
	removeLeftovers(root, time.Now())
	r.tmp = newPackTemp(root)
	return nil
}

// addRuntime downloads the archives of a target and adds the runtime to the pack.
func (r *runner) addRuntime(i int, pt plannedTarget) error {
	t := pt.t
	if pt.skip {
		r.j.detail(i, "Already in the pack")
		return nil
	}
	work, err := r.tmp.sub("rt-" + hfNameInvalidRe.ReplaceAllString(t.ID, "-"))
	if err != nil {
		return err
	}
	// An earlier run may have left files here; this folder is only ever used by the wizard.
	if err := os.RemoveAll(work); err != nil {
		return fmt.Errorf("cannot clear the temporary folder %s: %w", work, err)
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return fmt.Errorf("cannot create the temporary folder %s: %w", work, err)
	}
	defer os.RemoveAll(work)

	assets := append([]releases.Asset{t.Archive}, t.Extra...)
	var total int64
	for _, as := range assets {
		total += as.Size
	}
	paths := make([]string, 0, len(assets))
	stop := r.watchDir(i, work, total)
	for k, as := range assets {
		name := "archive"
		if k > 0 {
			name = "extra-" + strconv.Itoa(k)
		}
		dest := filepath.Join(work, name)
		r.j.logf("Downloading %s", as.Name)
		if err := llmruntime.FetchArchive(r.ctx, as.URL, dest, as.SHA256); err != nil {
			stop()
			return err
		}
		paths = append(paths, dest)
	}
	stop()
	r.j.progress(i, total, total)
	if err := r.ctx.Err(); err != nil {
		return err
	}

	r.j.logf("Adding the runtime to the pack")
	opts := llmruntime.AddOptions{
		Root: r.p.packPath, ArchivePath: paths[0], ExtraArchives: paths[1:],
		OS: t.OS, Arch: t.Arch, Backend: t.Backend, Version: r.p.tag,
		Context: r.ctx,
	}
	_, err = llmruntime.Add(opts)
	if err != nil && strings.Contains(err.Error(), "contains no LICENSE file") {
		// A llama.cpp release has its LICENSE at a known address.
		licURL := r.a.o.LicenseBase + url.PathEscape(r.p.tag) + "/LICENSE"
		licPath := filepath.Join(work, "llama.cpp-LICENSE")
		if ferr := fetchLlamaLicense(r.ctx, licURL, licPath); ferr != nil {
			return fmt.Errorf("the archive contains no LICENSE file, and fetching the llama.cpp license from %s failed (%w): download the LICENSE of llama.cpp yourself and add it to the pack by hand", licURL, ferr)
		}
		r.warn("The llama.cpp archive for %q had no license file, so the LICENSE of release %s was downloaded from GitHub instead.", t.Label, r.p.tag)
		opts.LicenseFile = licPath
		if err := r.ctx.Err(); err != nil {
			return err
		}
		_, err = llmruntime.Add(opts)
	}
	if err == nil {
		r.a.markInstalled(r.p.packPath, t, r.p.tag)
	}
	return err
}

// fetchLlamaLicense downloads the license text at licURL into dest. It accepts
// at most 1 MiB and refuses an answer that is empty or contains NUL bytes,
// because a license is plain text.
func fetchLlamaLicense(ctx context.Context, licURL, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, licURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "portable-llm")
	client := &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			if via[0].URL.Scheme == "https" && next.URL.Scheme != "https" {
				return errors.New("refusing a redirect from https to plain http")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("the request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %q instead of 200 OK", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxLicenseBytes+1))
	if err != nil {
		return fmt.Errorf("reading the answer failed: %w", err)
	}
	switch {
	case len(data) > maxLicenseBytes:
		return fmt.Errorf("the answer is larger than %d bytes, which is not a normal license text", maxLicenseBytes)
	case len(data) == 0:
		return errors.New("the answer is empty")
	case bytes.IndexByte(data, 0) >= 0:
		return errors.New("the answer is not a text file")
	}
	return os.WriteFile(dest, data, 0o644)
}

// watchDir reports the size of the files in dir as the progress of step i,
// every progress interval, until the returned function is called. It serves
// downloads that expose no progress callback.
func (r *runner) watchDir(i int, dir string, total int64) (stop func()) {
	quit := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(progressEvery)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				r.j.progress(i, dirSize(dir), total)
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

// dirSize returns the total size of the files directly in dir.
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
		if info, err := e.Info(); err == nil {
			n += info.Size()
		}
	}
	return n
}

// addVCRuntime copies the Visual C++ runtime files next to every Windows runtime.
func (r *runner) addVCRuntime(i int) error {
	copied := 0
	for _, pt := range r.p.targets {
		t := pt.t
		if t.OS != "windows" {
			continue
		}
		// Check every file before copying anything for this target; files built
		// for another processor type skip the target, any other problem stops.
		if err := vcruntime.CheckSource(r.a.o.VCRuntimeFrom, r.a.o.VCRuntimeSystemDir, t.Arch); err != nil {
			if errors.Is(err, vcruntime.ErrWrongArch) {
				r.warn("The Visual C++ runtime files found are not built for windows/%s, so they were not copied for the windows/%s/%s runtime (it may not start on a PC without them).", t.Arch, t.Arch, t.Backend)
				r.j.logf("Visual C++ runtime for windows/%s/%s skipped: %v", t.Arch, t.Backend, err)
				continue
			}
			return err
		}
		res, err := vcruntime.Add(vcruntime.Options{
			Root: r.p.packPath, Backend: t.Backend, Arch: t.Arch,
			From: r.a.o.VCRuntimeFrom, SystemDir: r.a.o.VCRuntimeSystemDir,
		})
		if err != nil {
			return err
		}
		copied += len(res.Copied) + len(res.Kept)
		r.j.logf("Visual C++ runtime for windows/%s/%s: copied %d, kept %d", t.Arch, t.Backend, len(res.Copied), len(res.Kept))
	}
	r.j.detail(i, fmt.Sprintf("%d files in place", copied))
	if copied == 0 {
		return nil
	}
	r.warn("The Visual C++ runtime files in the pack belong to Microsoft and keep Microsoft's own license terms (see %s). Check that they may be redistributed before you share the stick.", vcruntime.NoticeDest)
	return nil
}

// addModel downloads or copies one model into the pack.
func (r *runner) addModel(i int, pm plannedModel) error {
	if pm.skip {
		// Id and size do not prove that a local file is the one in the pack.
		if pm.kind == "file" {
			sum, err := hashFile(r.ctx, pm.path, func(int64) {})
			if err != nil {
				return err
			}
			if !strings.EqualFold(sum, pm.packSHA) {
				return fmt.Errorf("the pack already holds a model with the id %q and the same size but different content: give the new file another id", pm.id)
			}
		}
		r.j.detail(i, "Already in the pack")
		return nil
	}
	if pm.kind == "file" {
		return r.addLocalModel(i, pm)
	}
	return r.addHFModel(i, pm)
}

func (r *runner) addLocalModel(i int, pm plannedModel) error {
	th := newThrottle(func(done, total int64) { r.j.progress(i, done, total) })
	defer th.stop()
	m, err := addModelCtx(r.ctx, pack.AddModelOptions{
		Root: r.p.packPath, Source: pm.path, ID: pm.id, Progress: th.update,
	})
	if err != nil {
		return err
	}
	th.stop()
	r.j.progress(i, m.Size, m.Size)
	r.warn("Model %q was added without a license file. Read its license and add it to the pack before you share the stick.", m.ID)
	return nil
}

func (r *runner) addHFModel(i int, pm plannedModel) error {
	opts := r.a.hfOptions(pm.repo, pm.file)
	opts.ExpectedSHA256 = pm.sha
	opts.ExpectedSize = pm.size
	rev := opts.Revision
	if rev == "" {
		rev = hf.DefaultRevision
	}
	work, err := r.tmp.sub(hfWorkName(pm.repo, rev, pm.file))
	if err != nil {
		return err
	}

	// The license is small: fetch it first so a bad repository or token fails fast.
	licensePath := filepath.Join(work, "LICENSE")
	os.Remove(licensePath) // never reuse a license left by an earlier run
	haveLicense := true
	if lerr := hf.FetchLicense(r.ctx, opts, licensePath); lerr != nil {
		if !errors.Is(lerr, hf.ErrNoLicense) {
			return fmt.Errorf("fetching the license of %s: %w", pm.repo, lerr)
		}
		haveLicense = false
	}

	dest := filepath.Join(work, pm.name)
	th := newThrottle(func(done, total int64) { r.j.progress(i, done, total) })
	opts.Progress = th.update
	sum, _, err := hf.Download(r.ctx, opts, dest)
	th.stop()
	if err != nil {
		return err
	}

	// The download lies inside the pack, so AddModel renames it into models/
	// instead of copying it.
	addOpts := pack.AddModelOptions{
		Root: r.p.packPath, Source: dest, ID: pm.id, Move: true, KnownSHA256: sum,
		Origin: "hf:" + pm.repo + "/" + pm.file,
	}
	if haveLicense {
		addOpts.LicenseFile = licensePath
	}
	cp := newThrottle(func(done, total int64) { r.j.progress(i, done, total) })
	defer cp.stop()
	addOpts.Progress = cp.update
	m, err := addModelCtx(r.ctx, addOpts)
	if err != nil {
		keepFinishedDownload(dest)
		return err
	}
	cp.stop()
	r.j.progress(i, m.Size, m.Size)

	os.RemoveAll(work) // the model is registered: nothing in the work folder is needed any more
	if !haveLicense {
		r.warn("%s has no LICENSE, LICENSE.md or LICENSE.txt at its root, so the model %q was added WITHOUT a license file. Read the model page and add the license to the pack before you share the stick.", pm.repo, m.ID)
	}
	return nil
}

// addModelCtx runs pack.AddModel with ctx, so that cancelling it stops the
// copy between chunks and once more right before the model is registered.
// pack.AddModel cleans up after a cancel exactly as after any other failure.
func addModelCtx(ctx context.Context, opts pack.AddModelOptions) (manifest.Model, error) {
	opts.Context = ctx
	return pack.AddModel(opts)
}

// partFiles returns the names of the ".part" files in dir.
func partFiles(dir string) map[string]bool {
	out := map[string]bool{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".part") {
			out[e.Name()] = true
		}
	}
	return out
}

// keepFinishedDownload turns a finished download that could not be added to the
// pack back into a ".part" file. The next run then asks the server for the
// bytes after the end of the file, finds nothing is missing, checks the hash
// and goes on without downloading the model again.
func keepFinishedDownload(dest string) {
	if fi, err := os.Lstat(dest); err == nil && fi.Mode().IsRegular() {
		os.Rename(dest, dest+".part")
	}
}

// copyLaunchers copies the llm-run program of every chosen system next to
// pack.json. A program that cannot be found is a warning, never a failure.
func (r *runner) copyLaunchers(i int) error {
	pickers := multiSystems(r.p.systems)
	for _, sel := range pickers {
		// Move a single-processor program out of the way before the selector takes its name.
		if err := installSelector(r.p.packPath, sel); err != nil {
			return fmt.Errorf("writing the %s selector script: %w", sel.script, err)
		}
		r.launchers = append(r.launchers, sel.script+" (selector script for "+sel.os+": start it with sh "+sel.script+")")
		r.j.logf("Wrote %s, the %s selector script", sel.script, sel.os)
	}
	for _, lf := range launcherFiles(r.p.systems) {
		s := lf.sys
		src, found := r.a.findLauncher(s)
		if !found {
			r.warn("The llm-run program for %s (%s) was not found, so it is not in the pack. Copy it next to pack.json by hand as %s.", s.os, s.arch, lf.name)
			continue
		}
		dest := filepath.Join(r.p.packPath, lf.name)
		if err := copyExecutable(src, dest); err != nil {
			return fmt.Errorf("copying %s: %w", lf.name, err)
		}
		r.launchers = append(r.launchers, lf.name+" ("+s.os+", "+s.arch+")")
		r.j.logf("Copied %s for %s/%s", lf.name, s.os, s.arch)
	}
	total := len(r.p.systems) + len(pickers) // each selector script counts as a program
	r.j.detail(i, fmt.Sprintf("%d of %d programs copied", len(r.launchers), total))
	return nil
}

// copyExecutable copies the program at src to dest through a temporary file.
func copyExecutable(src, dest string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".llm-run-*.tmp")
	if err != nil {
		return fmt.Errorf("cannot create a file in %s (is the drive read-only or full?): %w", filepath.Dir(dest), err)
	}
	name := tmp.Name()
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if _, err = io.Copy(tmp, in); err != nil {
		return fmt.Errorf("cannot write %s (is the drive full?): %w", name, err)
	}
	if err = tmp.Chmod(0o755); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, dest)
}

// verify checks the finished pack the way llm-pack verify does: every model is
// hashed again, every runtime has its program, every license file is there.
func (r *runner) verify(i int) error {
	m, err := manifest.Load(r.p.packPath)
	if err != nil {
		return fmt.Errorf("the finished pack cannot be read: %w", err)
	}
	var total int64
	for _, md := range m.Models {
		total += md.Size
	}
	r.j.progress(i, 0, total)
	th := newThrottle(func(done, total int64) { r.j.progress(i, done, total) })
	defer th.stop()
	problems, err := verifyPack(r.ctx, r.p.packPath, m, func(done int64) { th.update(done, total) })
	th.stop()
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("the finished pack did not pass the check: %s", strings.Join(problems, "; "))
	}
	r.j.progress(i, total, total)
	return nil
}

// verifyPack returns the problems found in the pack; an error means the check
// itself was interrupted. progress receives the bytes hashed so far.
func verifyPack(ctx context.Context, dir string, m *manifest.Manifest, progress func(done int64)) ([]string, error) {
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	var hashed int64
	for _, md := range m.Models {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := filepath.Join(dir, filepath.FromSlash(md.Path))
		info, err := os.Stat(p)
		switch {
		case err != nil:
			add("model %q: file %s is missing or unreadable (%v)", md.ID, md.Path, errText(err))
		case !info.Mode().IsRegular():
			add("model %q: %s is not a regular file", md.ID, md.Path)
		case info.Size() != md.Size:
			add("model %q: %s is %d bytes but pack.json says %d", md.ID, md.Path, info.Size(), md.Size)
		default:
			sum, herr := hashFile(ctx, p, func(n int64) { progress(hashed + n) })
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if herr != nil {
				add("model %q: cannot read %s (%v)", md.ID, md.Path, errText(herr))
			} else if sum != md.SHA256 {
				add("model %q: %s is corrupted (its SHA-256 differs from pack.json)", md.ID, md.Path)
			}
		}
		hashed += md.Size
		if md.LicenseFile != "" && !regularFile(filepath.Join(dir, filepath.FromSlash(md.LicenseFile))) {
			add("model %q: license file %s is missing", md.ID, md.LicenseFile)
		}
	}
	for _, rt := range m.Runtimes {
		name := rt.OS + "/" + rt.Arch + "/" + rt.Backend
		if !runtimeThere(dir, rt) {
			server := "llama-server"
			if rt.OS == "windows" {
				server += ".exe"
			}
			add("runtime %s: %s was not found in %s", name, server, rt.Path)
		}
		if rt.LicenseFile != "" && !regularFile(filepath.Join(dir, filepath.FromSlash(rt.LicenseFile))) {
			add("runtime %s: license file %s is missing", name, rt.LicenseFile)
		}
	}
	return problems, nil
}

func regularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// hashFile returns the SHA-256 of the file at p, reporting the bytes read.
func hashFile(ctx context.Context, p string, progress func(n int64)) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		k, rerr := f.Read(buf)
		if k > 0 {
			h.Write(buf[:k])
			n += int64(k)
			progress(n)
		}
		if rerr == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if rerr != nil {
			return "", rerr
		}
	}
}

// result describes the finished pack.
func (r *runner) result() *jobResult {
	res := &jobResult{PackPath: r.p.packPath, Summary: []string{}, Warnings: []string{}}
	res.Summary = append(res.Summary, "Pack folder: "+r.p.packPath)
	if m, err := manifest.Load(r.p.packPath); err == nil {
		for _, md := range m.Models {
			lic := "license file saved"
			if md.LicenseFile == "" {
				lic = "NO license file"
			}
			res.Summary = append(res.Summary, fmt.Sprintf("Model %s: %s, %s", md.ID, humanSize(md.Size), lic))
		}
		for _, rt := range m.Runtimes {
			ver := rt.Version
			if ver == "" {
				ver = "unknown release"
			}
			res.Summary = append(res.Summary, fmt.Sprintf("Runtime %s/%s/%s: llama.cpp %s", rt.OS, rt.Arch, rt.Backend, ver))
		}
	}
	res.Summary = append(res.Summary, "Total size: "+humanSize(treeSize(r.p.packPath)))
	if len(r.launchers) > 0 {
		res.Summary = append(res.Summary, "Launcher next to pack.json: "+strings.Join(r.launchers, ", "))
	} else {
		res.Summary = append(res.Summary, "Launcher: none was copied; copy the llm-run program next to pack.json by hand")
	}

	seen := map[string]bool{}
	add := func(w string) {
		if !seen[w] {
			seen[w] = true
			res.Warnings = append(res.Warnings, w)
		}
	}
	add("Read the license of every model and of llama.cpp (they are in the licenses folder of the pack) before you share the stick.")
	add("The programs on the stick are not code-signed, so Windows SmartScreen or your antivirus may warn about them the first time you run them.")
	add("Test the stick on another PC before you rely on it.")
	for _, w := range r.p.resp.Warnings {
		add(w)
	}
	for _, w := range r.warnings {
		add(r.a.scrub(w))
	}
	return res
}

// treeSize returns the total size of the regular files under root.
func treeSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// leftoverAge is how old a leftover of an earlier run must be before it is
// removed. Anything newer may belong to a copy that is still running.
const leftoverAge = 10 * time.Minute

// The names pack.AddModel gives its temporary files: os.CreateTemp turns the
// "*" of "<final name>.*.part" into digits. A model's final name ends in
// ".gguf"; a license's is "<model id>-<license file name>".
var (
	modelPartRe   = regexp.MustCompile(`(?i:\.gguf)\.[0-9]+\.part$`)
	licensePartRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*-.+\.[0-9]+\.part$`)
)

// removeLeftovers deletes what a killed run of the wizard left inside the pack
// folder: the ".part" files that pack.AddModel writes in models/ and licenses/,
// and the ".runtime-add-*" folders that the runtime extraction makes in data/.
// It is conservative: it looks only in those three folders (and only when each
// is a real folder, not a link), touches only regular files and folders with
// those names, never follows a link, and skips whatever changed in the last
// leftoverAge. A ".runtime-add-*" folder that holds "old" is never removed: it
// may be the only copy of a previous runtime (see runtime.Add). The ".part"
// files of Hugging Face downloads in data/tmp are not touched: the next run
// resumes them.
//
// Whether another process has a file open cannot be asked portably. Windows
// refuses to delete a file that Go holds open; Linux and macOS do not, so there
// the age is the only guard. A second program that has not written to its copy
// for leftoverAge (while it re-reads a large model to verify it) can lose it,
// and its add then fails. It returns the paths it removed.
func removeLeftovers(packDir string, now time.Time) []string {
	var removed []string
	old := func(fi os.FileInfo) bool { return now.Sub(fi.ModTime()) >= leftoverAge }
	realDir := func(p string) bool {
		fi, err := os.Lstat(p)
		return err == nil && fi.IsDir() && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
	}
	for sub, name := range map[string]*regexp.Regexp{"models": modelPartRe, "licenses": licensePartRe} {
		dir := filepath.Join(packDir, sub)
		if !realDir(dir) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !name.MatchString(e.Name()) {
				continue
			}
			p := filepath.Join(dir, e.Name())
			fi, err := os.Lstat(p)
			if err != nil || !fi.Mode().IsRegular() || !old(fi) {
				continue
			}
			if os.Remove(p) == nil {
				removed = append(removed, p)
			}
		}
	}
	dataDir := filepath.Join(packDir, "data")
	if !realDir(dataDir) {
		return removed
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return removed
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".runtime-add-") {
			continue
		}
		p := filepath.Join(dataDir, e.Name())
		if !realDir(p) || !treeIsOld(p, now) {
			continue
		}
		// Anything but "does not exist" keeps the folder.
		if _, err := os.Lstat(filepath.Join(p, "old")); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if os.RemoveAll(p) == nil {
			removed = append(removed, p)
		}
	}
	return removed
}

// treeIsOld reports whether nothing under dir (the folder itself included)
// changed in the last leftoverAge. Links are not followed.
func treeIsOld(dir string, now time.Time) bool {
	ok := true
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return filepath.SkipAll
		}
		fi, err := d.Info()
		if err != nil || now.Sub(fi.ModTime()) < leftoverAge {
			ok = false
			return filepath.SkipAll
		}
		return nil
	})
	return ok
}
