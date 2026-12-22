package hf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	// DefaultBaseURL is the Hugging Face web host used when Options.BaseURL is empty.
	DefaultBaseURL = "https://huggingface.co"
	// DefaultRevision is the branch used when Options.Revision is empty.
	DefaultRevision = "main"

	// maxLicenseSize caps the size of a downloaded license text.
	maxLicenseSize = 1 << 20
	// maxRedirects mirrors the net/http default.
	maxRedirects = 10
	// copyBufferSize is the size of the buffer used while streaming a file.
	copyBufferSize = 256 << 10
)

// ErrNoLicense is returned by FetchLicense when the repository has no
// LICENSE, LICENSE.md or LICENSE.txt file at its root.
var ErrNoLicense = errors.New("hf: the repository has no LICENSE, LICENSE.md or LICENSE.txt file at its root")

var (
	repoPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	revisionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// contentRange parses "bytes 100-199/200" and "bytes */200".
	contentRange = regexp.MustCompile(`^bytes (?:(\d+)-(\d+)|\*)/(\d+|\*)$`)
)

// Options describes one file to fetch from a Hugging Face repository.
type Options struct {
	// BaseURL is the Hugging Face host. Default "https://huggingface.co".
	BaseURL string
	// Repo is the repository id, "user/repo".
	Repo string
	// File is the path of the file inside the repository. It may contain '/'.
	File string
	// Revision is the branch, tag or commit. Default "main".
	Revision string
	// Token is an optional access token. It is only ever sent in an
	// "Authorization: Bearer" header to the host named by BaseURL and is
	// never written to errors or files.
	Token string
	// ExpectedSHA256 is the optional expected lowercase hex SHA-256 of the file.
	// When empty, the X-Linked-ETag response header is used if present.
	ExpectedSHA256 string
	// ExpectedSize is the optional size in bytes of the file, as announced by
	// the repository listing. When it is above zero the download never writes
	// more than that many bytes and a response that ends with a different size
	// is rejected, so a wrong or hostile server cannot fill the disk.
	ExpectedSize int64
	// Client is the HTTP client to use. Default: an http.Client without an
	// overall Timeout (model files are large).
	Client *http.Client
	// Progress, when not nil, is called as bytes arrive. total is the size of
	// the whole file, or -1 when the server did not announce it.
	Progress func(done, total int64)
}

// TokenFromEnv returns the Hugging Face token from the HF_TOKEN environment
// variable, or "" when it is not set. It is the only place the token is read.
func TokenFromEnv() string {
	return os.Getenv("HF_TOKEN")
}

// statusError is an unexpected HTTP status. FetchLicense uses it to tell a
// missing file (404) apart from other failures.
type statusError struct {
	status int
	msg    string
}

func (e *statusError) Error() string { return e.msg }

// normalized returns a copy of o with defaults applied and every field validated.
func (o Options) normalized(needFile bool) (Options, error) {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	u, err := url.Parse(o.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return o, fmt.Errorf("hf: invalid base URL %q: it must look like https://huggingface.co", o.BaseURL)
	}
	if o.Revision == "" {
		o.Revision = DefaultRevision
	}
	if !repoPattern.MatchString(o.Repo) || strings.Contains(o.Repo, "..") {
		return o, fmt.Errorf("hf: invalid repository %q: use the form user/repo, for example TheBloke/Llama-2-7B-GGUF", o.Repo)
	}
	if !revisionPattern.MatchString(o.Revision) || strings.Contains(o.Revision, "..") || strings.Contains(o.Revision, "//") || strings.HasSuffix(o.Revision, "/") {
		return o, fmt.Errorf("hf: invalid revision %q: use a branch, tag or commit name such as main", o.Revision)
	}
	if needFile {
		if err := validateFile(o.File); err != nil {
			return o, err
		}
	}
	if o.ExpectedSHA256 != "" {
		o.ExpectedSHA256 = strings.ToLower(o.ExpectedSHA256)
		if !sha256Pattern.MatchString(o.ExpectedSHA256) {
			return o, errors.New("hf: invalid expected SHA-256: it must be 64 hexadecimal characters")
		}
	}
	return o, nil
}

// validateFile rejects file paths that could escape the repository or are malformed.
func validateFile(file string) error {
	bad := func(why string) error {
		return fmt.Errorf("hf: invalid file path %q: %s", file, why)
	}
	if file == "" {
		return bad("it is empty")
	}
	if strings.ContainsRune(file, '\\') {
		return bad("backslashes are not allowed, use '/'")
	}
	if strings.HasPrefix(file, "/") {
		return bad("it must not start with '/'")
	}
	for _, r := range file {
		if r < 0x20 || r == 0x7f {
			return bad("control characters are not allowed")
		}
	}
	for _, seg := range strings.Split(file, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return bad("empty, '.' and '..' path segments are not allowed")
		}
	}
	return nil
}

// fileURL builds BaseURL/Repo/resolve/Revision/File with every segment escaped.
func (o Options) fileURL(file string) string {
	var b strings.Builder
	b.WriteString(o.BaseURL)
	for _, part := range []string{o.Repo, "resolve", o.Revision, file} {
		for _, seg := range strings.Split(part, "/") {
			b.WriteByte('/')
			b.WriteString(url.PathEscape(seg))
		}
	}
	return b.String()
}

// redact removes the token from s as a last line of defence.
func (o Options) redact(s string) string {
	if o.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, o.Token, "[redacted]")
}

// redactErr returns err with the token removed from its text, keeping the
// error chain intact so errors.Is keeps working.
func (o Options) redactErr(err error) error {
	if err == nil || o.Token == "" || !strings.Contains(err.Error(), o.Token) {
		return err
	}
	return &redactedError{msg: o.redact(err.Error()), err: err}
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// response bundles an HTTP response with the X-Linked-ETag seen on the way.
type response struct {
	*http.Response
	linkedETag string // lowercase hex digest, or "" if absent or malformed
}

// get performs a GET for rawURL with the token and optional Range header.
// The token is dropped on any redirect that leaves the original scheme and
// host:port, and X-Linked-ETag is captured from redirect responses (Hugging
// Face sends it on the redirect to its CDN, not on the final response).
func (o Options) get(ctx context.Context, rawURL string, rangeFrom int64) (*response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, o.redactErr(fmt.Errorf("hf: cannot build request: %w", err))
	}
	if o.Token != "" {
		req.Header.Set("Authorization", "Bearer "+o.Token)
	}
	if rangeFrom > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(rangeFrom, 10)+"-")
	}
	req.Header.Set("User-Agent", "portable-llm")

	client := &http.Client{}
	if o.Client != nil {
		c := *o.Client
		client = &c
	}
	userCheck := client.CheckRedirect
	origin := req.URL
	linked := ""
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.Response != nil && linked == "" {
			linked = parseLinkedETag(next.Response.Header)
		}
		if next.URL.Scheme != origin.Scheme || next.URL.Host != origin.Host {
			next.Header.Del("Authorization")
		}
		if userCheck != nil {
			return userCheck(next, via)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, o.redactErr(fmt.Errorf("hf: request failed: %w", err))
	}
	if v := parseLinkedETag(resp.Header); v != "" {
		linked = v
	}
	return &response{Response: resp, linkedETag: linked}, nil
}

// parseLinkedETag returns the digest in X-Linked-ETag when it is 64 lowercase hex.
func parseLinkedETag(h http.Header) string {
	v := strings.Trim(strings.TrimSpace(h.Get("X-Linked-ETag")), `"`)
	if sha256Pattern.MatchString(v) {
		return v
	}
	return ""
}

// httpError turns an unexpected status into an actionable error.
func (o Options) httpError(resp *http.Response) error {
	page := o.BaseURL + "/" + o.Repo
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		msg := fmt.Sprintf("hf: access denied (HTTP %d). This model may require you to accept its license on the model page first: %s", resp.StatusCode, page)
		if o.Token == "" {
			msg += ". If you already accepted it, set the HF_TOKEN environment variable to your Hugging Face access token and try again"
		} else {
			msg += ". A token was sent but it was rejected or does not have access to this model; check that it is valid and that your account accepted the license"
		}
		return &statusError{status: resp.StatusCode, msg: msg}
	case http.StatusNotFound:
		return &statusError{status: resp.StatusCode, msg: fmt.Sprintf("hf: file or repository not found (HTTP 404): check the repository name and file path on %s", page)}
	default:
		return &statusError{status: resp.StatusCode, msg: fmt.Sprintf("hf: unexpected response from the server: %s", resp.Status)}
	}
}

// Download fetches one file into destPath and returns its SHA-256 (lowercase
// hex) and size.
//
// The data goes to destPath+".part" first. An existing .part is resumed with
// a Range request. The file is renamed to destPath only after its hash has
// been checked against opts.ExpectedSHA256 or, when that is empty, the
// X-Linked-ETag header. A cancelled context leaves the .part in place so a
// later call can resume.
func Download(ctx context.Context, opts Options, destPath string) (sha256hex string, size int64, err error) {
	o, err := opts.normalized(true)
	if err != nil {
		return "", 0, err
	}
	if destPath == "" {
		return "", 0, errors.New("hf: destination path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return "", 0, fmt.Errorf("hf: cannot create the destination folder: %w", err)
	}
	part := destPath + ".part"

	allowResume := true
	for attempt := 0; attempt < 2; attempt++ {
		sum, n, restart, err := o.attempt(ctx, destPath, part, allowResume)
		if err != nil {
			return "", 0, err
		}
		if !restart {
			return sum, n, nil
		}
		// The partial file cannot be trusted: start over from byte zero.
		if err := os.Remove(part); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", 0, fmt.Errorf("hf: cannot remove the unusable partial download %s: %w", part, err)
		}
		allowResume = false
	}
	return "", 0, errors.New("hf: the server keeps answering inconsistently to resume requests; delete the .part file and try again")
}

// attempt makes one request. restart is true when the existing .part must be
// discarded and the download retried without a Range header.
func (o Options) attempt(ctx context.Context, destPath, part string, allowResume bool) (sum string, size int64, restart bool, err error) {
	var offset int64
	if allowResume {
		info, statErr := os.Lstat(part)
		switch {
		case statErr == nil && info.Mode().IsRegular():
			offset = info.Size()
		case statErr == nil:
			return "", 0, false, fmt.Errorf("hf: %s exists but is not a regular file; remove it and try again", part)
		case !errors.Is(statErr, os.ErrNotExist):
			return "", 0, false, fmt.Errorf("hf: cannot inspect %s: %w", part, statErr)
		}
	} else {
		offset = 0
	}
	if o.ExpectedSize > 0 && offset > o.ExpectedSize {
		return "", 0, true, nil // the .part is already larger than the file can be
	}

	resp, err := o.get(ctx, o.fileURL(o.File), offset)
	if err != nil {
		return "", 0, false, err
	}
	defer resp.Body.Close()

	expected := o.ExpectedSHA256
	if expected == "" {
		expected = resp.linkedETag
	}

	h := sha256.New()
	var total int64
	flags := os.O_WRONLY | os.O_CREATE

	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, _, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if offset == 0 || !ok || start != offset {
			return "", 0, true, nil
		}
		if err := hashFileInto(ctx, h, part); err != nil {
			return "", 0, false, err
		}
		flags |= os.O_APPEND
		total = offset + resp.ContentLength
		if resp.ContentLength < 0 {
			total = -1
		}
	case http.StatusOK:
		offset = 0
		flags |= os.O_TRUNC
		total = resp.ContentLength
	case http.StatusRequestedRangeNotSatisfiable:
		if offset == 0 {
			return "", 0, false, o.httpError(resp.Response)
		}
		return o.finishComplete(ctx, destPath, part, offset, resp, expected)
	default:
		return "", 0, false, o.httpError(resp.Response)
	}

	if o.ExpectedSize > 0 && total > o.ExpectedSize {
		return "", 0, false, o.oversizeError(part, total, false)
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", 0, false, fmt.Errorf("hf: cannot write %s: %w", part, err)
	}
	written := offset
	report := func() {
		if o.Progress != nil {
			o.Progress(written, total)
		}
	}
	report()

	buf := make([]byte, copyBufferSize)
	var copyErr error
	oversize := false
	for {
		if cerr := ctx.Err(); cerr != nil {
			copyErr = cerr
			break
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if o.ExpectedSize > 0 && written+int64(n) > o.ExpectedSize {
				oversize = true
				break
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				copyErr = fmt.Errorf("hf: cannot write %s (is the disk full?): %w", part, werr)
				break
			}
			h.Write(buf[:n])
			written += int64(n)
			report()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			copyErr = rerr
			break
		}
	}
	if cerr := f.Close(); cerr != nil && copyErr == nil {
		copyErr = fmt.Errorf("hf: cannot finish writing %s: %w", part, cerr)
	}
	if oversize {
		return "", 0, false, o.oversizeError(part, written, true)
	}
	if copyErr != nil {
		if ctx.Err() != nil {
			return "", 0, false, fmt.Errorf("hf: download cancelled, the partial file was kept so it can resume: %w", ctx.Err())
		}
		return "", 0, false, o.redactErr(fmt.Errorf("hf: download interrupted after %d bytes, run it again to resume: %w", written, copyErr))
	}
	if total >= 0 && written != total {
		return "", 0, false, fmt.Errorf("hf: download interrupted after %d of %d bytes, run it again to resume: %w", written, total, io.ErrUnexpectedEOF)
	}
	if o.ExpectedSize > 0 && written != o.ExpectedSize {
		if total < 0 {
			return "", 0, false, fmt.Errorf("hf: download interrupted after %d of %d bytes, run it again to resume: %w", written, o.ExpectedSize, io.ErrUnexpectedEOF)
		}
		_ = os.Remove(part)
		return "", 0, false, fmt.Errorf("hf: the server sent %d bytes but the repository listing announced %d for %s; the file may have changed, so the partial file was deleted: inspect the repository again", written, o.ExpectedSize, o.File)
	}

	sum = hex.EncodeToString(h.Sum(nil))
	return o.verifyAndPublish(destPath, part, sum, expected, written)
}

// finishComplete handles a 416 answer: the .part may already be the whole file.
func (o Options) finishComplete(ctx context.Context, destPath, part string, offset int64, resp *response, expected string) (string, int64, bool, error) {
	_, _, total, _ := parseContentRange(resp.Header.Get("Content-Range"))
	h := sha256.New()
	if err := hashFileInto(ctx, h, part); err != nil {
		return "", 0, false, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	switch {
	case expected != "" && sum == expected && (o.ExpectedSize <= 0 || offset == o.ExpectedSize):
		return o.verifyAndPublish(destPath, part, sum, expected, offset)
	case expected == "" && total == offset && (o.ExpectedSize <= 0 || offset == o.ExpectedSize):
		return o.verifyAndPublish(destPath, part, sum, expected, offset)
	}
	return "", 0, true, nil
}

// oversizeError deletes the .part of a download that would exceed the announced
// size. A longer file cannot become right by resuming, so nothing is kept.
func (o Options) oversizeError(part string, got int64, atLeast bool) error {
	_ = os.Remove(part)
	more := fmt.Sprintf("%d bytes", got)
	if atLeast {
		more = fmt.Sprintf("more than %d bytes", o.ExpectedSize)
	}
	return fmt.Errorf("hf: the server is sending %s for %s but the repository listing announced %d; the download was stopped and the partial file deleted: inspect the repository again", more, o.File, o.ExpectedSize)
}

// verifyAndPublish checks the hash and atomically moves the .part into place.
func (o Options) verifyAndPublish(destPath, part, sum, expected string, size int64) (string, int64, bool, error) {
	if expected != "" && sum != expected {
		_ = os.Remove(part)
		return "", 0, false, fmt.Errorf("hf: the downloaded file is corrupt or was changed: expected SHA-256 %s but got %s; the partial file was deleted, please download again", expected, sum)
	}
	if err := os.Rename(part, destPath); err != nil {
		return "", 0, false, fmt.Errorf("hf: cannot move the finished download to %s: %w", destPath, err)
	}
	return sum, size, false, nil
}

// parseContentRange parses a Content-Range header. total is -1 when unknown.
func parseContentRange(v string) (start, end, total int64, ok bool) {
	m := contentRange.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return 0, 0, -1, false
	}
	start, end = -1, -1
	if m[1] != "" {
		var e1, e2 error
		start, e1 = strconv.ParseInt(m[1], 10, 64)
		end, e2 = strconv.ParseInt(m[2], 10, 64)
		if e1 != nil || e2 != nil {
			return 0, 0, -1, false
		}
	}
	total = -1
	if m[3] != "*" {
		t, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil {
			return 0, 0, -1, false
		}
		total = t
	}
	return start, end, total, true
}

// hashFileInto streams the file at path into h.
func hashFileInto(ctx context.Context, h hash.Hash, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("hf: cannot read the partial download %s: %w", path, err)
	}
	defer f.Close()
	buf := make([]byte, copyBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := f.Read(buf)
		h.Write(buf[:n])
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("hf: cannot read the partial download %s: %w", path, rerr)
		}
	}
}

// FetchLicense downloads the repository's license text into destPath. It
// tries LICENSE, LICENSE.md and LICENSE.txt at the repository root, in that
// order, and returns ErrNoLicense when none exists. opts.File is ignored.
func FetchLicense(ctx context.Context, opts Options, destPath string) error {
	o, err := opts.normalized(false)
	if err != nil {
		return err
	}
	if destPath == "" {
		return errors.New("hf: destination path is empty")
	}
	var firstErr error
	for _, name := range []string{"LICENSE", "LICENSE.md", "LICENSE.txt"} {
		err := o.fetchSmall(ctx, name, destPath)
		if err == nil {
			return nil
		}
		var se *statusError
		if errors.As(err, &se) && se.status == http.StatusNotFound {
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return ErrNoLicense
}

// fetchSmall downloads a small text file to destPath through a temporary file.
func (o Options) fetchSmall(ctx context.Context, file, destPath string) error {
	resp, err := o.get(ctx, o.fileURL(file), 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return o.httpError(resp.Response)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxLicenseSize+1))
	if err != nil {
		return o.redactErr(fmt.Errorf("hf: cannot read %s: %w", file, err))
	}
	if len(data) > maxLicenseSize {
		return fmt.Errorf("hf: %s is larger than %d bytes, which is not a normal license text", file, maxLicenseSize)
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return fmt.Errorf("hf: cannot create the destination folder: %w", err)
	}
	tmp := destPath + ".part"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("hf: cannot write %s: %w", destPath, err)
	}
	if err := os.Rename(tmp, destPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("hf: cannot move the license to %s: %w", destPath, err)
	}
	return nil
}
