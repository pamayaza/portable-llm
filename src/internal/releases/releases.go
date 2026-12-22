package releases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the GitHub API host used when Options.BaseURL is empty.
	DefaultBaseURL = "https://api.github.com"
	// DefaultRepo is the repository used when Options.Repo is empty.
	DefaultRepo = "ggml-org/llama.cpp"
	// DefaultCount is how many releases List asks for when Options.Count is not set.
	DefaultCount = 30
	// MaxCount is the largest number of releases List asks for.
	MaxCount = 30

	// clientTimeout is the timeout of the HTTP client List creates itself.
	clientTimeout = 30 * time.Second
	// maxRedirects mirrors the net/http default.
	maxRedirects = 10
)

// maxBodyBytes caps the size of the GitHub answer. It is a variable so tests
// can lower it.
var maxBodyBytes int64 = 16 << 20 // 16 MiB

// now is the clock used to word rate-limit messages. Tests replace it.
var now = time.Now

var (
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Asset is one downloadable file of a release.
type Asset struct {
	// Name is the file name, for example "llama-b12842-bin-win-cpu-x64.zip".
	Name string
	// Size is the size in bytes.
	Size int64
	// URL is the download address.
	URL string
	// SHA256 is the lowercase hexadecimal SHA-256 that GitHub publishes for the
	// file, or "" when GitHub gives none.
	SHA256 string
}

// Release is one llama.cpp release.
type Release struct {
	// Tag is the release tag, for example "b12842".
	Tag string
	// Published is when GitHub published the release (zero when unknown).
	Published time.Time
	// Prerelease is true for the b-series releases, which GitHub flags as
	// pre-releases.
	Prerelease bool
	// Assets are the files attached to the release.
	Assets []Asset
}

// Options says which releases List asks GitHub for.
type Options struct {
	// BaseURL is the GitHub API host. Default "https://api.github.com".
	BaseURL string
	// Repo is the repository, "owner/name". Default "ggml-org/llama.cpp".
	Repo string
	// Client is the HTTP client to use. Default: a client with a 30 second
	// timeout.
	Client *http.Client
	// Count is how many releases to ask for. Default 30, at most 30.
	Count int
}

// wireRelease and wireAsset are the parts of the GitHub JSON that List reads.
type wireRelease struct {
	Tag         string      `json:"tag_name"`
	Draft       bool        `json:"draft"`
	Prerelease  bool        `json:"prerelease"`
	PublishedAt string      `json:"published_at"`
	Assets      []wireAsset `json:"assets"`
}

type wireAsset struct {
	Name   string        `json:"name"`
	Size   int64         `json:"size"`
	URL    string        `json:"browser_download_url"`
	Digest lenientString `json:"digest"`
}

// lenientString reads a JSON string and quietly turns anything else (null, a
// number) into "", so an odd digest field never makes the whole list fail.
type lenientString string

func (s *lenientString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = lenientString(v)
	}
	return nil
}

// List asks GitHub for the most recent releases, newest first. Draft releases
// are skipped. The b-series of llama.cpp is flagged as pre-release, so this
// uses the list endpoint rather than the "latest" one. No access token is ever
// sent: the public API is enough for a few requests an hour.
func List(ctx context.Context, o Options) ([]Release, error) {
	endpoint, err := o.endpoint()
	if err != nil {
		return nil, err
	}
	client := o.Client
	if client == nil {
		client = &http.Client{
			Timeout: clientTimeout,
			CheckRedirect: func(next *http.Request, via []*http.Request) error {
				if len(via) >= maxRedirects {
					return errors.New("too many redirects")
				}
				if via[0].URL.Scheme == "https" && next.URL.Scheme != "https" {
					return errors.New("refusing a redirect from https to plain http")
				}
				return nil
			},
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("preparing the request for the list of llama.cpp releases: %w", err)
	}
	req.Header.Set("User-Agent", "portable-llm")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("asking GitHub for the list of llama.cpp releases failed: %w; check your internet connection and try again", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading the list of llama.cpp releases from GitHub was interrupted: %w; try again", err)
	}
	if int64(len(body)) > maxBodyBytes {
		return nil, fmt.Errorf("GitHub answered with more than %d bytes, which is not a normal list of releases; try again later", maxBodyBytes)
	}

	var wire []wireRelease
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, errors.New("GitHub answered with something that is not a list of releases; try again later, and report it if it keeps happening")
	}
	return convert(wire), nil
}

// endpoint validates the options and builds the request address.
func (o Options) endpoint() (string, error) {
	base := o.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid GitHub address %q: it must look like https://api.github.com", base)
	}
	repo := o.Repo
	if repo == "" {
		repo = DefaultRepo
	}
	if !repoPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return "", fmt.Errorf("invalid repository %q: use the form owner/name, for example %s", repo, DefaultRepo)
	}
	count := o.Count
	switch {
	case count <= 0:
		count = DefaultCount
	case count > MaxCount:
		count = MaxCount
	}
	owner, name, _ := strings.Cut(repo, "/")
	return base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) +
		"/releases?per_page=" + strconv.Itoa(count), nil
}

// statusError words an unexpected HTTP status for a beginner. GitHub answers
// 403 or 429 when the hourly allowance for anonymous requests is used up.
func statusError(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests:
		return fmt.Errorf("GitHub is limiting how many requests this computer can make (HTTP %d). This is a temporary GitHub limit, not a problem with your setup; %s",
			resp.StatusCode, retryAdvice(resp.Header, now()))
	case http.StatusNotFound:
		return errors.New("GitHub answered \"404 Not Found\": the repository or its releases were not found; check the repository name")
	}
	return fmt.Errorf("GitHub answered %q instead of 200 OK; this is usually temporary, try again in a few minutes", resp.Status)
}

// retryAdvice says when to try again, from X-RateLimit-Reset (a Unix time in
// seconds) or Retry-After (a number of seconds) when GitHub sends them.
func retryAdvice(h http.Header, at time.Time) string {
	if v, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64); err == nil && v > 0 {
		return "try again " + humanWait(time.Unix(v, 0).Sub(at))
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(h.Get("Retry-After")), 10, 64); err == nil && v > 0 {
		return "try again " + humanWait(time.Duration(v)*time.Second)
	}
	return "try again in a few minutes"
}

// humanWait words a wait as "in about N minutes" or "in about N hours",
// rounded up and never below one minute.
func humanWait(d time.Duration) string {
	mins := int((d + time.Minute - 1) / time.Minute)
	if mins < 1 {
		mins = 1
	}
	if mins < 60 {
		return "in about " + plural(mins, "minute")
	}
	return "in about " + plural((mins+59)/60, "hour")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// convert turns the GitHub JSON into releases: drafts and releases without a
// tag are dropped, assets without a name or a usable address are dropped, and
// the rest is sorted newest first.
func convert(wire []wireRelease) []Release {
	out := make([]Release, 0, len(wire))
	for _, w := range wire {
		if w.Draft || w.Tag == "" {
			continue
		}
		r := Release{Tag: w.Tag, Prerelease: w.Prerelease}
		if t, err := time.Parse(time.RFC3339, w.PublishedAt); err == nil {
			r.Published = t
		}
		for _, a := range w.Assets {
			if a.Name == "" || !validURL(a.URL) {
				continue
			}
			size := a.Size
			if size < 0 {
				size = 0
			}
			r.Assets = append(r.Assets, Asset{Name: a.Name, Size: size, URL: a.URL, SHA256: parseDigest(string(a.Digest))})
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Published.After(out[j].Published) })
	return out
}

// validURL accepts only absolute http and https addresses.
func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// parseDigest returns the lowercase hex of a "sha256:<64 hex>" digest, or ""
// for an empty value, another algorithm or any other format. An unexpected
// digest is ignored, not an error: the file then simply counts as unverified.
func parseDigest(s string) string {
	algo, hexa, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || !strings.EqualFold(algo, "sha256") {
		return ""
	}
	hexa = strings.ToLower(hexa)
	if !digestPattern.MatchString(hexa) {
		return ""
	}
	return hexa
}

// Recommend picks the release to suggest by default: the newest one that is at
// least 24 hours old and offers windows-amd64-cpu. A brand-new build may still
// be missing files or hide a regression, so a day-old one is preferred. When no
// release is that old, the newest that offers windows-amd64-cpu is returned.
// The boolean is false when no release offers it.
func Recommend(rs []Release, now time.Time) (Release, bool) {
	sorted := append([]Release(nil), rs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Published.After(sorted[j].Published) })
	var fallback *Release
	for i := range sorted {
		r := &sorted[i]
		if !offers(*r, "windows-amd64-cpu") {
			continue
		}
		if !r.Published.IsZero() && now.Sub(r.Published) >= 24*time.Hour {
			return *r, true
		}
		if fallback == nil {
			fallback = r
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return Release{}, false
}

// offers reports whether the release has a target with the given ID.
func offers(r Release, id string) bool {
	for _, t := range Targets(r) {
		if t.ID == id {
			return true
		}
	}
	return false
}
