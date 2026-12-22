package wizard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/pack"
	"github.com/pamayaza/portable-llm/src/internal/releases"
	"github.com/pamayaza/portable-llm/src/internal/vcruntime"
)

// startBuild posts a build request and returns the job id.
func (h *harness) startBuild(req planRequest) string {
	h.t.Helper()
	var out struct {
		Job string `json:"job"`
	}
	if code, msg := h.post("/api/build", req, &out); code != http.StatusOK {
		h.t.Fatalf("POST /api/build: %d %s", code, msg)
	}
	if out.Job == "" {
		h.t.Fatal("the build has no job id")
	}
	return out.Job
}

func (h *harness) job(id string) jobView {
	h.t.Helper()
	var v jobView
	if code := h.get("/api/job?id="+id, &v); code != http.StatusOK {
		h.t.Fatalf("GET /api/job: %d", code)
	}
	return v
}

// waitJob waits until the job is no longer running.
func (h *harness) waitJob(id string) jobView {
	h.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		v := h.job(id)
		if v.State != stateRunning {
			return v
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("the build did not finish: %+v", v)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *harness) cancelJob(id string) {
	h.t.Helper()
	var out map[string]bool
	if code, msg := h.post("/api/cancel", cancelRequest{Job: id}, &out); code != 200 || !out["ok"] {
		h.t.Fatalf("POST /api/cancel: %d %s", code, msg)
	}
}

func (h *harness) packPath() string { return filepath.Join(h.stick, "pack") }

func (h *harness) manifest() *manifest.Manifest {
	h.t.Helper()
	m, err := manifest.Load(h.packPath())
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func stepIndex(v jobView, prefix string) int {
	for i, s := range v.Steps {
		if strings.HasPrefix(s.Title, prefix) {
			return i
		}
	}
	return -1
}

func stepStates(v jobView) []string {
	out := make([]string, len(v.Steps))
	for i, s := range v.Steps {
		out[i] = s.State
	}
	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitChan(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func TestBuildEndToEnd(t *testing.T) {
	t.Setenv("HF_TOKEN", fakeHFToken)
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "amd64"})
	h.putLauncher(system{"linux", "amd64"})
	local := localModel(t, filepath.Join(h.base, "mine"), "local-q4.gguf", 100<<10)

	req := h.request()
	req.Targets = []string{"windows-amd64-cpu", "linux-amd64-cpu"}
	req.Models = []modelRequest{
		{Kind: "hf", Repo: "acme/tiny-gguf", File: modelFile, ID: "tiny"},
		{Kind: "file", Path: local},
	}
	req.VCRuntime = true

	id := h.startBuild(req)
	v := h.waitJob(id)
	if v.State != stateDone || v.Error != "" || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	for i, s := range v.Steps {
		if s.State != "done" {
			t.Errorf("step %d %q is %s", i, s.Title, s.State)
		}
	}
	if len(v.Log) == 0 || !containsAny(v.Log, "Done.") {
		t.Errorf("log = %q", v.Log)
	}

	// The manifest.
	m := h.manifest()
	model := h.w.repos["acme/tiny-gguf"].files[modelFile]
	tiny, ok := m.FindModel("tiny")
	if !ok || tiny.SHA256 != model.sha || tiny.Size != int64(len(model.data)) || tiny.Source != "hf:acme/tiny-gguf/"+modelFile || tiny.Path != "models/"+modelFile {
		t.Errorf("tiny = %+v", tiny)
	}
	if tiny.LicenseFile != "licenses/tiny-LICENSE" || !exists(filepath.Join(h.packPath(), "licenses", "tiny-LICENSE")) {
		t.Errorf("the model license was not saved: %+v", tiny)
	}
	if lm, ok := m.FindModel("local-q4"); !ok || lm.Source != "local" || lm.LicenseFile != "" || lm.Size != 100<<10 {
		t.Errorf("local model = %+v", lm)
	}
	got, _ := os.ReadFile(filepath.Join(h.packPath(), "models", modelFile))
	if !bytes.Equal(got, model.data) {
		t.Error("the downloaded model differs from the original")
	}
	for _, c := range []struct{ os, arch, path string }{
		{"windows", "amd64", "bin/windows/cpu"},
		{"linux", "amd64", "bin/linux/cpu/llama-" + testTag},
	} {
		rt, ok := m.FindRuntime(c.os, c.arch, "cpu")
		if !ok || rt.Path != c.path || rt.Version != testTag || rt.LicenseFile == "" {
			t.Errorf("runtime %s/%s = %+v (found %v)", c.os, c.arch, rt, ok)
		}
	}
	// A link in the tar.gz became a regular copy.
	if fi, err := os.Lstat(filepath.Join(h.packPath(), "bin", "linux", "cpu", "llama-"+testTag, "libggml.so.1")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("libggml.so.1: %v %v", fi, err)
	}

	// The Visual C++ files and the launchers.
	for _, name := range []string{"vcruntime140.dll", "vcruntime140_1.dll", "msvcp140.dll"} {
		if !exists(filepath.Join(h.packPath(), "bin", "windows", "cpu", name)) {
			t.Errorf("%s was not copied", name)
		}
	}
	if !exists(filepath.Join(h.packPath(), "licenses", "vcruntime-NOTICE.txt")) {
		t.Error("the Visual C++ notice is missing")
	}
	for name, want := range map[string]string{"llm-run.exe": "launcher for windows-amd64", "llm-run": "launcher for linux-amd64"} {
		b, err := os.ReadFile(filepath.Join(h.packPath(), name))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q (%v), want %q", name, b, err, want)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(h.packPath(), "llm-run")); fi == nil || fi.Mode().Perm()&0o111 == 0 {
			t.Error("the copied launcher is not executable")
		}
	}

	// Nothing is left over: no data folder, no stray files.
	if exists(filepath.Join(h.packPath(), "data")) {
		t.Errorf("the data folder is still there: %v", dirNames(t, filepath.Join(h.packPath(), "data")))
	}
	if got, want := dirNames(t, h.packPath()), []string{"bin", "licenses", "llm-run", "llm-run.exe", "models", "mods", "pack.json", "skills"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("pack folder = %v, want %v", got, want)
	}
	if leftovers := partFiles(filepath.Join(h.packPath(), "models")); len(leftovers) != 0 {
		t.Errorf("part files in models: %v", leftovers)
	}

	// The pack passes the same check as llm-pack verify.
	if problems, err := verifyPack(context.Background(), h.packPath(), m, func(int64) {}); err != nil || len(problems) != 0 {
		t.Errorf("verify: %v %v", problems, err)
	}

	// The result.
	res := v.Result
	if res.PackPath != h.packPath() {
		t.Errorf("packPath = %q", res.PackPath)
	}
	summary := strings.Join(res.Summary, "\n")
	for _, want := range []string{"Pack folder: " + h.packPath(), "Model tiny: ", "license file saved", "Model local-q4: ", "NO license file",
		"Runtime windows/amd64/cpu: llama.cpp " + testTag, "Total size: ", "llm-run.exe (windows, amd64)", "llm-run (linux, amd64)"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
	for _, want := range []string{"Read the license of every model", "not code-signed", "Test the stick on another PC",
		`"apache-2.0"`, "Visual C++ runtime files in the pack belong to Microsoft", "local-q4"} {
		if !containsAny(res.Warnings, want) {
			t.Errorf("the warnings lack %q: %q", want, res.Warnings)
		}
	}
	if !h.app.isOwned(h.packPath()) {
		t.Error("the session does not remember the pack it created")
	}

	// The token was sent to Hugging Face and is nowhere in what the page sees.
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), fakeHFToken) {
		t.Error("the access token is in the job")
	}
	if got := h.w.rangeHeaders(); len(got) != 1 || got[0] != "" {
		t.Errorf("model requests = %q, want one full download", got)
	}
	// The first build is over, so another can start at once.
	if h.app.running != nil {
		t.Error("the finished build still holds the slot")
	}
}

func TestBuildRefusedWhenThePlanHasErrors(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()
	req.Models = nil
	req.Targets = nil
	code, msg := h.post("/api/build", req, nil)
	if code != http.StatusBadRequest || !strings.Contains(msg, "The build cannot start") || !strings.Contains(msg, "and 1 more") {
		t.Errorf("status %d: %s", code, msg)
	}
	if exists(h.packPath()) || len(h.app.jobs) != 0 {
		t.Error("a refused build created something")
	}
	// A request with a bad body is refused before the plan.
	if code, _, _ := h.do(reqSpec{method: http.MethodPost, path: "/api/build", body: `{"dest":1}`, contentType: "application/json"}); code != http.StatusBadRequest {
		t.Errorf("a bad body: status %d", code)
	}
}

func TestUnknownJob(t *testing.T) {
	h := newHarness(t, nil)
	if code, _, _ := h.do(reqSpec{path: "/api/job?id=nope"}); code != http.StatusNotFound {
		t.Errorf("GET unknown job: %d", code)
	}
	if code, _ := h.post("/api/cancel", cancelRequest{Job: "nope"}, nil); code != http.StatusNotFound {
		t.Errorf("cancel unknown job: %d", code)
	}
}

func TestCancelThenResume(t *testing.T) {
	w := newWorld(t)
	w.arm()
	h := newHarnessWorld(t, w, nil)
	h.loadReleases()
	req := h.request()

	id := h.startBuild(req)
	waitChan(t, w.startedCh(), "the model download to start")

	// A second build is refused while one runs.
	code, msg := h.post("/api/build", req, nil)
	if code != http.StatusConflict || !strings.Contains(msg, "already running") {
		t.Errorf("second build: status %d: %s", code, msg)
	}

	// The step shows its progress, then the person cancels.
	var modelStep int
	waitFor(t, "download progress", func() bool {
		v := h.job(id)
		modelStep = stepIndex(v, "Download the model")
		return v.State == stateRunning && v.Steps[modelStep].Done > 0
	})
	v := h.job(id)
	if s := v.Steps[modelStep]; s.State != "running" || s.Total != int64(len(w.repos["acme/tiny-gguf"].files[modelFile].data)) || s.Done >= s.Total {
		t.Errorf("model step while running = %+v", s)
	}
	h.cancelJob(id)
	v = h.waitJob(id)
	if v.State != stateCancelled || v.Result != nil || !strings.Contains(v.Error, "cancelled") || !strings.Contains(v.Error, "run the wizard again") {
		t.Fatalf("job = %+v", v)
	}
	if got := stepStates(v); strings.Join(got, ",") != "done,done,failed,waiting,waiting" {
		t.Errorf("step states = %v", got)
	}
	if v.Steps[modelStep].Detail != "Cancelled" {
		t.Errorf("detail = %q", v.Steps[modelStep].Detail)
	}

	// The pack is consistent: the runtime is registered, no model is half-registered.
	m := h.manifest()
	if _, ok := m.FindRuntime("windows", "amd64", "cpu"); !ok || len(m.Models) != 0 {
		t.Errorf("manifest after the cancel = %+v", m)
	}
	if leftovers := partFiles(filepath.Join(h.packPath(), "models")); len(leftovers) != 0 || len(dirNames(t, filepath.Join(h.packPath(), "models"))) != 0 {
		t.Errorf("models folder is not empty: %v", dirNames(t, filepath.Join(h.packPath(), "models")))
	}
	// The partial download is kept for the next run; the archive is not.
	tmp := filepath.Join(h.packPath(), "data", "tmp")
	entries := dirNames(t, tmp)
	if len(entries) != 1 || !strings.HasPrefix(entries[0], "hf-") {
		t.Fatalf("data/tmp = %v, want the one download folder", entries)
	}
	part := filepath.Join(tmp, entries[0], modelFile+".part")
	fi, err := os.Stat(part)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("the partial download is gone: %v", err)
	}
	partSize := fi.Size()
	if exists(filepath.Join(tmp, entries[0], "LICENSE")) {
		t.Error("the small license copy was kept")
	}

	// Run it again with the same choices: the download resumes, the runtime is not fetched again.
	w.stall.Store(false)
	id2 := h.startBuild(req)
	v = h.waitJob(id2)
	if v.State != stateDone {
		t.Fatalf("second job = %+v", v)
	}
	ranges := w.rangeHeaders()
	if last := ranges[len(ranges)-1]; last != "bytes="+itoa(partSize)+"-" {
		t.Errorf("the resumed request asked for %q, want bytes=%d-", last, partSize)
	}
	if n := w.downloadCount("llama-" + testTag + "-bin-win-cpu-x64.zip"); n != 1 {
		t.Errorf("the runtime archive was downloaded %d times", n)
	}
	if v.Steps[1].Detail != "Already in the pack" || !strings.Contains(v.Steps[1].Title, "already in the pack") {
		t.Errorf("runtime step = %+v", v.Steps[1])
	}
	m = h.manifest()
	model := w.repos["acme/tiny-gguf"].files[modelFile]
	if md, ok := m.FindModel("tiny-q4"); !ok || md.SHA256 != model.sha {
		t.Errorf("resumed model = %+v", md)
	}
	if exists(filepath.Join(h.packPath(), "data")) {
		t.Error("the data folder is still there after the second build")
	}
	if problems, err := verifyPack(context.Background(), h.packPath(), m, func(int64) {}); err != nil || len(problems) != 0 {
		t.Errorf("verify: %v %v", problems, err)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestRestartedSessionNeedsReuse(t *testing.T) {
	w := newWorld(t)
	h1 := newHarnessWorld(t, w, nil)
	h1.loadReleases()
	req := h1.request()
	if v := h1.waitJob(h1.startBuild(req)); v.State != stateDone {
		t.Fatalf("first build = %+v", v)
	}

	// A new session (a restarted wizard) does not know the pack.
	h2 := newHarnessWorld(t, w, nil)
	h2.stick = h1.stick
	h2.loadReleases()
	req.Dest = h2.stick
	if p := h2.plan(req); !containsAny(p.Errors, "did not create") {
		t.Fatalf("errors = %v", p.Errors)
	}
	if code, msg := h2.post("/api/build", req, nil); code != http.StatusBadRequest || !strings.Contains(msg, "did not create") {
		t.Errorf("build without reuse: %d %s", code, msg)
	}

	req.Reuse = true
	p := h2.plan(req)
	if len(p.Errors) != 0 || p.DownloadBytes != 0 {
		t.Fatalf("plan with reuse: errors %v download %d", p.Errors, p.DownloadBytes)
	}
	before := len(w.rangeHeaders())
	v := h2.waitJob(h2.startBuild(req))
	if v.State != stateDone {
		t.Fatalf("build with reuse = %+v", v)
	}
	if n := w.downloadCount("llama-" + testTag + "-bin-win-cpu-x64.zip"); n != 1 || len(w.rangeHeaders()) != before {
		t.Errorf("an item that is already in the pack was downloaded again (archive %d times)", n)
	}
	if m := h2.manifest(); len(m.Models) != 1 || len(m.Runtimes) != 1 {
		t.Errorf("manifest = %+v", m)
	}
	if exists(filepath.Join(h2.packPath(), "data")) {
		t.Error("the data folder is still there")
	}

	// Adding a second model to the existing pack works too.
	req.Models = append(req.Models, modelRequest{Kind: "hf", Repo: "acme/gated-gguf", File: "g-q4.gguf"})
	t.Setenv("HF_TOKEN", fakeHFToken)
	if v = h2.waitJob(h2.startBuild(req)); v.State != stateDone {
		t.Fatalf("adding a model = %+v", v)
	}
	if m := h2.manifest(); len(m.Models) != 2 {
		t.Errorf("models = %+v", m.Models)
	}
}

func TestBuildFailureNamesTheStepAndKeepsWhatIsDone(t *testing.T) {
	w := newWorld(t)
	w.failModel = true
	h := newHarnessWorld(t, w, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "amd64"})
	v := h.waitJob(h.startBuild(h.request()))
	if v.State != stateFailed || v.Result != nil {
		t.Fatalf("job = %+v", v)
	}
	for _, want := range []string{"Download the model acme/tiny-gguf/" + modelFile, "failed", "safe in " + h.packPath(), "run the wizard again", "same choices", "resumes"} {
		if !strings.Contains(v.Error, want) {
			t.Errorf("the error lacks %q: %s", want, v.Error)
		}
	}
	if got := stepStates(v); strings.Join(got, ",") != "done,done,failed,waiting,waiting" {
		t.Errorf("step states = %v", got)
	}
	if v.Steps[2].Detail == "" || !containsAny(v.Log, "Failed:") {
		t.Errorf("the failure is not shown: %+v / %q", v.Steps[2], v.Log)
	}
	// What was registered before stays valid.
	m := h.manifest()
	if _, ok := m.FindRuntime("windows", "amd64", "cpu"); !ok || len(m.Models) != 0 {
		t.Errorf("manifest = %+v", m)
	}
	if exists(filepath.Join(h.packPath(), "data")) {
		t.Errorf("temporary files are left: %v", dirNames(t, filepath.Join(h.packPath(), "data", "tmp")))
	}
	// The next build can start.
	w.mu.Lock()
	w.failModel = false
	w.mu.Unlock()
	if v = h.waitJob(h.startBuild(h.request())); v.State != stateDone {
		t.Errorf("the build after a failure = %+v", v)
	}
}

func TestBuildRefusesAnArchiveThatDoesNotMatchItsDigest(t *testing.T) {
	w := newWorld(t)
	name := "llama-" + testTag + "-bin-win-cpu-x64.zip"
	a := w.assets[name]
	a.badDigest = true
	w.assets[name] = a
	h := newHarnessWorld(t, w, nil)
	h.loadReleases()
	v := h.waitJob(h.startBuild(h.request()))
	if v.State != stateFailed || !strings.Contains(v.Error, "SHA-256 mismatch") || !strings.Contains(v.Error, "Download and add the runtime") {
		t.Fatalf("job = %+v", v)
	}
	if m := h.manifest(); len(m.Runtimes) != 0 || len(m.Models) != 0 {
		t.Errorf("manifest = %+v", m)
	}
	if exists(filepath.Join(h.packPath(), "data")) || exists(filepath.Join(h.packPath(), "bin", "windows")) {
		t.Error("a rejected archive left files in the pack")
	}
}

func TestLicenseFallbackForAnArchiveWithoutOne(t *testing.T) {
	w := newWorld(t)
	h := newHarnessWorld(t, w, nil)
	h.loadReleases()
	req := h.request()
	req.Targets = []string{"windows-amd64-cpu"}
	v := h.waitJob(h.startBuild(req))
	if v.State != stateDone {
		t.Fatalf("job = %+v", v)
	}
	got, err := os.ReadFile(filepath.Join(h.packPath(), "licenses", "llama.cpp-LICENSE.txt"))
	if err != nil || string(got) != w.licenseText {
		t.Errorf("license = %q (%v)", got, err)
	}
	if !containsAny(v.Result.Warnings, "LICENSE of release "+testTag+" was downloaded") {
		t.Errorf("warnings = %q", v.Result.Warnings)
	}
	if w.licenseGET != 1 {
		t.Errorf("the license was fetched %d times", w.licenseGET)
	}

	// An archive that has its own license does not trigger the download.
	h2 := newHarnessWorld(t, w, nil)
	h2.loadReleases()
	req = h2.request()
	req.Targets = []string{"linux-amd64-cpu"}
	if v = h2.waitJob(h2.startBuild(req)); v.State != stateDone {
		t.Fatalf("linux job = %+v", v)
	}
	if w.licenseGET != 1 {
		t.Errorf("the license was fetched for an archive that has one (%d)", w.licenseGET)
	}
	if got, _ := os.ReadFile(filepath.Join(h2.packPath(), "licenses", "llama.cpp-LICENSE.txt")); string(got) != "linux tar license\n" {
		t.Errorf("license = %q", got)
	}
	if containsAny(v.Result.Warnings, "was downloaded from GitHub") {
		t.Errorf("warnings = %q", v.Result.Warnings)
	}

	// When the license cannot be fetched either, the step fails with advice.
	h3 := newHarnessWorld(t, w, func(o *Options) { o.LicenseBase = w.srv.URL + "/nowhere/" })
	h3.loadReleases()
	req = h3.request()
	req.Targets = []string{"windows-amd64-cpu"}
	v = h3.waitJob(h3.startBuild(req))
	if v.State != stateFailed || !strings.Contains(v.Error, "fetching the llama.cpp license") || !strings.Contains(v.Error, "by hand") {
		t.Errorf("job = %+v", v)
	}
	if m := h3.manifest(); len(m.Runtimes) != 0 {
		t.Errorf("a runtime without a license was registered: %+v", m.Runtimes)
	}
}

func TestMissingLauncherIsOnlyAWarning(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	v := h.waitJob(h.startBuild(h.request()))
	if v.State != stateDone {
		t.Fatalf("job = %+v", v)
	}
	if !containsAny(v.Result.Warnings, "llm-run program for windows") || !containsAny(v.Result.Summary, "none was copied") {
		t.Errorf("result = %+v", v.Result)
	}
	if exists(filepath.Join(h.packPath(), "llm-run.exe")) {
		t.Error("a launcher appeared from nowhere")
	}
}

func TestBuildCopiesLocalModelWithProgress(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	local := localModel(t, filepath.Join(h.base, "mine"), "mine-q4.gguf", 3<<20)
	req := h.request()
	req.Targets = []string{"linux-amd64-cpu"}
	req.Models = []modelRequest{{Kind: "file", Path: local, ID: "mine"}}
	v := h.waitJob(h.startBuild(req))
	if v.State != stateDone {
		t.Fatalf("job = %+v", v)
	}
	i := stepIndex(v, "Copy the model")
	if v.Steps[i].Done != 3<<20 || v.Steps[i].Total != 3<<20 {
		t.Errorf("copy step = %+v", v.Steps[i])
	}
	if !exists(local) {
		t.Error("the source model was removed")
	}
	if md, ok := h.manifest().FindModel("mine"); !ok || md.Size != 3<<20 {
		t.Errorf("model = %+v", md)
	}
}

func TestShutdownCancelsABuildAndKeepsTheResumablePart(t *testing.T) {
	w := newWorld(t)
	w.arm()
	dest := t.TempDir()
	rw := startRun(t, func(o *Options) {
		o.Releases.BaseURL = w.srv.URL
		o.HF.BaseURL = w.srv.URL
		o.LicenseBase = w.srv.URL + "/raw/"
		o.SystemRoot = filepath.Join(dest, "somewhere-else")
	})
	call := func(method, path string, body any) (int, []byte) {
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, rw.base+strings.TrimPrefix(path, "/"), rd)
		req.Header.Set(tokenHeader, rw.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}
	if code, body := call("GET", "/api/releases", nil); code != 200 {
		t.Fatalf("releases: %d %s", code, body)
	}
	req := planRequest{
		Dest: dest, Tag: testTag, Targets: []string{"windows-amd64-cpu"},
		Models: []modelRequest{{Kind: "hf", Repo: "acme/tiny-gguf", File: modelFile}},
	}
	code, body := call("POST", "/api/build", req)
	if code != 200 {
		t.Fatalf("build: %d %s", code, body)
	}
	waitChan(t, w.startedCh(), "the model download to start")
	waitFor(t, "a partial file", func() bool {
		m, _ := filepath.Glob(filepath.Join(dest, "pack", "data", "tmp", "hf-*", modelFile+".part"))
		if len(m) != 1 {
			return false
		}
		fi, err := os.Stat(m[0])
		return err == nil && fi.Size() > 0
	})

	if err := rw.stop(t); err != nil {
		t.Errorf("Run = %v", err)
	}
	// The archive's temporary folder is gone; the resumable download stays.
	entries := dirNames(t, filepath.Join(dest, "pack", "data", "tmp"))
	if len(entries) != 1 || !strings.HasPrefix(entries[0], "hf-") {
		t.Errorf("data/tmp = %v", entries)
	}
	if m := func() *manifest.Manifest {
		m, err := manifest.Load(filepath.Join(dest, "pack"))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}(); len(m.Models) != 0 {
		t.Errorf("a model was registered by a cancelled build: %+v", m.Models)
	}
}

func TestAddModelCtxCancelLeavesNothing(t *testing.T) {
	root := t.TempDir()
	if err := pack.Init(root); err != nil {
		t.Fatal(err)
	}
	src := localModel(t, t.TempDir(), "big.gguf", 3<<20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	_, err := addModelCtx(ctx, pack.AddModelOptions{Root: root, Source: src, Progress: func(done, total int64) {
		calls++
		cancel() // the next chunk is refused
	}})
	if !errors.Is(err, context.Canceled) || calls == 0 {
		t.Fatalf("err = %v after %d progress calls", err, calls)
	}
	if names := dirNames(t, filepath.Join(root, "models")); len(names) != 0 {
		t.Errorf("models = %v", names)
	}
	if m, err := manifest.Load(root); err != nil || len(m.Models) != 0 {
		t.Errorf("manifest = %+v (%v)", m, err)
	}
	if !exists(src) {
		t.Error("the source model was removed")
	}
	// A context that is already cancelled does not start.
	if _, err := addModelCtx(ctx, pack.AddModelOptions{Root: root, Source: src}); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled context: %v", err)
	}
}

func TestVerifyPackFindsProblems(t *testing.T) {
	root := t.TempDir()
	if err := pack.Init(root); err != nil {
		t.Fatal(err)
	}
	src := localModel(t, t.TempDir(), "m.gguf", 5000)
	if _, err := pack.AddModel(pack.AddModelOptions{Root: root, Source: src, ID: "m"}); err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Load(root)
	if problems, err := verifyPack(context.Background(), root, m, func(int64) {}); err != nil || len(problems) != 0 {
		t.Fatalf("a good pack: %v %v", problems, err)
	}

	// Same size, other content.
	modelPath := filepath.Join(root, "models", "m.gguf")
	if err := os.WriteFile(modelPath, bytes.Repeat([]byte{9}, 5000), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Models[0].LicenseFile = "licenses/missing.txt"
	m.Runtimes = []manifest.Runtime{{OS: "linux", Arch: "amd64", Backend: "cpu", Path: "bin/linux/cpu", LicenseFile: "licenses/none.txt"}}
	problems, err := verifyPack(context.Background(), root, m, func(int64) {})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{"corrupted", "license file licenses/missing.txt is missing", "llama-server was not found", "license file licenses/none.txt is missing"} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems lack %q:\n%s", want, joined)
		}
	}
	// A truncated file and a missing file.
	if err := os.WriteFile(modelPath, []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problems, _ = verifyPack(context.Background(), root, m, func(int64) {}); !containsAny(problems, "but pack.json says 5000") {
		t.Errorf("problems = %v", problems)
	}
	os.Remove(modelPath)
	if problems, _ = verifyPack(context.Background(), root, m, func(int64) {}); !containsAny(problems, "missing or unreadable") {
		t.Errorf("problems = %v", problems)
	}
	// A cancelled check is an error, not a verdict.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := verifyPack(ctx, root, m, func(int64) {}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestThrottle(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	cur := t0
	var got [][2]int64
	th := &throttle{every: time.Hour, now: func() time.Time { return cur }, emit: func(d, tot int64) { got = append(got, [2]int64{d, tot}) }}
	check := func(want ...[2]int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("emitted %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("emitted %v, want %v", got, want)
			}
		}
	}
	th.update(1, 10)
	check([2]int64{1, 10}) // the first update is always sent
	th.update(2, 10)
	cur = t0.Add(30 * time.Minute)
	th.update(3, 10)
	check([2]int64{1, 10}) // less than an interval later: held back
	cur = t0.Add(2 * time.Hour)
	th.update(4, 10)
	check([2]int64{1, 10}, [2]int64{4, 10})
	th.update(5, 10)
	th.stop() // the last value is not lost
	check([2]int64{1, 10}, [2]int64{4, 10}, [2]int64{5, 10})
	th.update(6, 10)
	th.stop()
	check([2]int64{1, 10}, [2]int64{4, 10}, [2]int64{5, 10})

	// With the real clock the held value is sent when the interval ends.
	var mu sync.Mutex
	var seen []int64
	real := newThrottle(func(d, _ int64) { mu.Lock(); seen = append(seen, d); mu.Unlock() })
	real.every = 40 * time.Millisecond
	real.update(1, 100)
	real.update(2, 100)
	waitFor(t, "the held value", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 2 && seen[1] == 2
	})
	real.stop()
}

func TestJobViewShapeAndLogBounds(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	j := &job{id: "x", cancelFn: cancel, state: stateRunning, log: []string{}, steps: []stepView{{Title: "one", State: "waiting", Total: 5}}}
	b, _ := json.Marshal(j.snapshot())
	for _, want := range []string{`"state":"running"`, `"log":[]`, `"result":null`, `"error":""`, `"steps":[{"title":"one","state":"waiting","done":0,"total":5,"detail":""}]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the view lacks %s: %s", want, b)
		}
	}
	for i := 0; i < maxLogLines+50; i++ {
		j.logf("line %d", i)
	}
	j.logf("%s", strings.Repeat("x", 1000))
	v := j.snapshot()
	if len(v.Log) != maxLogLines || len(v.Log[len(v.Log)-1]) > maxLogLine+3 || v.Log[0] != "line 51" {
		t.Errorf("log has %d lines, first %q", len(v.Log), v.Log[0])
	}
	// A snapshot is a copy.
	v.Steps[0].Title = "changed"
	if j.snapshot().Steps[0].Title != "one" {
		t.Error("the snapshot shares memory with the job")
	}
	j.progress(0, 3, -1)
	if s := j.snapshot().Steps[0]; s.Done != 3 || s.Total != 5 {
		t.Errorf("an unknown total changed the planned one: %+v", s)
	}
	j.setStep(0, "done", "")
	if s := j.snapshot().Steps[0]; s.Done != 5 {
		t.Errorf("a finished step is not full: %+v", s)
	}
}

func TestPackTempRemovesOnlyItsOwn(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "data", "tmp", "someone-elses"), 0o755); err != nil {
		t.Fatal(err)
	}
	pt := newPackTemp(root)
	mine, err := pt.sub("rt-mine")
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := pt.sub("hf-kept")
	if err := os.WriteFile(filepath.Join(kept, "m.gguf.part"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "LICENSE"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	pt.finish(false)
	if exists(mine) {
		t.Error("the archive folder survived a failure")
	}
	if !exists(filepath.Join(kept, "m.gguf.part")) || exists(filepath.Join(kept, "LICENSE")) {
		t.Error("a failure must keep the partial download and drop the license copy")
	}
	if !exists(filepath.Join(root, "data", "tmp", "someone-elses")) {
		t.Error("a folder the build did not create was removed")
	}
	pt.finish(true)
	if exists(kept) {
		t.Error("success must remove the download folder")
	}
	if !exists(filepath.Join(root, "data", "tmp", "someone-elses")) {
		t.Error("success removed a folder the build did not create")
	}
}

// A system whose llm-run program cannot be found is a warning, not a failure.
func TestBuildWarnsWhenALauncherIsMissing(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "amd64"}) // none for macOS
	req := h.request()
	req.Targets = []string{"windows-amd64-cpu", "macos-arm64-cpu"}
	v := h.waitJob(h.startBuild(req))
	if v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	if !containsAny(v.Result.Warnings, "llm-run program for macos") {
		t.Errorf("warnings = %q", v.Result.Warnings)
	}
	if _, ok := h.manifest().FindRuntime("macos", "arm64", "cpu"); !ok {
		t.Error("the macOS runtime is not in the pack")
	}
	if got, want := dirNames(t, h.packPath()), []string{"bin", "licenses", "llm-run.exe", "models", "mods", "pack.json", "skills"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("pack folder = %v, want %v", got, want)
	}
}

// A CUDA runtime added by a build is recognised by a later plan of the same
// session, while another CUDA version of the same slot is not mistaken for it.
func TestBuildRemembersTheCudaVersionItAdded(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()
	req.Targets = []string{"windows-amd64-cuda-12.4"}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("job = %+v", v)
	}
	req.Reuse = true
	if p := h.plan(req); !containsStep(p, cudaSkipTitle("12.4")) {
		t.Errorf("the CUDA 12.4 runtime this session added was not recognised: %+v", p.Steps)
	}
	req.Targets = []string{"windows-amd64-cuda-13.1"}
	if p := h.plan(req); containsStep(p, cudaSkipTitle("13.1")) {
		t.Errorf("CUDA 13.1 was taken for the installed 12.4: %+v", p.Steps)
	}
}

// Visual C++ files built for another processor type are not copied for a
// target, and the rest of the build goes on; files that match are copied.
func TestBuildVCRuntimeArchitecture(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "arm64"})
	req := h.request()
	req.Targets = []string{"windows-arm64-cpu"}
	req.VCRuntime = true
	if p := h.plan(req); len(p.Errors) != 0 {
		t.Skipf("the test release has no windows arm64 build: %v", p.Errors)
	}
	v := h.waitJob(h.startBuild(req)) // the fake PC holds x64 files
	if v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	dir := filepath.Join(h.packPath(), "bin", "windows-arm64", "cpu")
	for _, name := range []string{"vcruntime140.dll", "vcruntime140_1.dll", "msvcp140.dll"} {
		if exists(filepath.Join(dir, name)) {
			t.Errorf("%s (x64) was copied into an arm64 runtime", name)
		}
	}
	if !containsAny(v.Result.Warnings, "not built for windows/arm64") {
		t.Errorf("warnings = %q", v.Result.Warnings)
	}

	// With arm64 files: vcruntime140.dll and msvcp140.dll only.
	h2 := newHarness(t, nil)
	h2.loadReleases()
	h2.putLauncher(system{"windows", "arm64"})
	h2.app.o.VCRuntimeFrom = h2.makeVCDirFor("arm-dlls", 0xAA64)
	req.Dest = h2.stick
	v = h2.waitJob(h2.startBuild(req))
	if v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	dir = filepath.Join(h2.packPath(), "bin", "windows-arm64", "cpu")
	if !exists(filepath.Join(dir, "vcruntime140.dll")) || !exists(filepath.Join(dir, "msvcp140.dll")) || exists(filepath.Join(dir, "vcruntime140_1.dll")) {
		t.Errorf("arm64 runtime folder = %v", dirNames(t, dir))
	}
}

// A pack that holds a runtime of each processor type (built by hand, the
// wizard itself refuses to plan that) gets the Visual C++ files only for the
// runtime they fit; the other one is skipped with a warning and no error.
func TestAddVCRuntimeMixedTargets(t *testing.T) {
	h := newHarness(t, nil)
	root := h.packPath()
	m := manifest.New()
	m.Runtimes = []manifest.Runtime{
		{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/amd64-cpu"},
		{OS: "windows", Arch: "arm64", Backend: "cpu", Path: "bin/windows/arm64-cpu"},
	}
	for _, rt := range m.Runtimes {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rt.Path)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := manifest.Save(root, m); err != nil {
		t.Fatal(err)
	}
	p := &buildPlan{packPath: root}
	for _, arch := range []string{"arm64", "amd64"} { // the wrong one comes first
		p.targets = append(p.targets, plannedTarget{t: releases.Target{OS: "windows", Arch: arch, Backend: "cpu"}})
	}
	j := &job{id: "x", state: stateRunning, log: []string{}, steps: []stepView{{Title: "vc"}}}
	r := &runner{a: h.app, j: j, p: p}
	if err := r.addVCRuntime(0); err != nil { // the fake PC holds x64 files
		t.Fatalf("addVCRuntime = %v", err)
	}
	amd := filepath.Join(root, "bin", "windows", "amd64-cpu")
	arm := filepath.Join(root, "bin", "windows", "arm64-cpu")
	for _, name := range []string{"vcruntime140.dll", "vcruntime140_1.dll", "msvcp140.dll"} {
		if !exists(filepath.Join(amd, name)) {
			t.Errorf("%s was not copied into the amd64 runtime", name)
		}
	}
	if names := dirNames(t, arm); len(names) != 0 {
		t.Errorf("the arm64 runtime holds %v", names)
	}
	if !containsAny(r.warnings, "not built for windows/arm64") {
		t.Errorf("warnings = %q", r.warnings)
	}

	// A real problem (a missing file) is still an error.
	if err := os.Remove(filepath.Join(h.app.o.VCRuntimeFrom, "msvcp140.dll")); err != nil {
		t.Fatal(err)
	}
	if err := r.addVCRuntime(0); err == nil || errors.Is(err, vcruntime.ErrWrongArch) {
		t.Errorf("missing file: err = %v", err)
	}
}

// The macOS launcher is written to the pack as llm-run-macos, so it can sit
// next to the Linux llm-run; the program is still found under dist/darwin-*/llm-run.
func TestBuildCopiesMacLauncherAsLlmRunMacos(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	mac := system{"macos", "arm64"}
	src := h.putLauncher(mac)
	if filepath.Base(src) != "llm-run" || filepath.Base(filepath.Dir(src)) != "darwin-arm64" {
		t.Fatalf("the macOS launcher is built at %s", src)
	}
	if got, ok := h.app.findLauncher(mac); !ok || got != src {
		t.Errorf("findLauncher = %q, %v, want %q", got, ok, src)
	}
	h.putLauncher(system{"linux", "amd64"})
	req := h.request()
	req.Targets = []string{"linux-amd64-cpu", "macos-arm64-cpu"}
	v := h.waitJob(h.startBuild(req))
	if v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	for name, want := range map[string]string{"llm-run": "launcher for linux-amd64", "llm-run-macos": "launcher for darwin-arm64"} {
		b, err := os.ReadFile(filepath.Join(h.packPath(), name))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q (%v), want %q", name, b, err, want)
		}
	}
	if got, want := dirNames(t, h.packPath()), []string{"bin", "licenses", "llm-run", "llm-run-macos", "models", "mods", "pack.json", "skills"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("pack folder = %v, want %v", got, want)
	}
	if summary := strings.Join(v.Result.Summary, "\n"); !strings.Contains(summary, "llm-run-macos (macos, arm64)") {
		t.Errorf("the summary lacks the macOS launcher:\n%s", summary)
	}
}
