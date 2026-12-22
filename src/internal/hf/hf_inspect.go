package hf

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
	"strings"
	"time"
)

const (
	// maxInspectBody caps one metadata response. A tree listing of a large
	// repository is a few hundred KiB, so 8 MiB is generous.
	maxInspectBody = 8 << 20
	// inspectTimeout is the client timeout for the small metadata calls when
	// Options.Client is nil.
	inspectTimeout = 30 * time.Second
	// maxTreePages bounds how many pages of a paginated tree listing are read.
	maxTreePages = 50
)

// ErrNoGGUF is returned by Inspect when the repository has no .gguf file.
var ErrNoGGUF = errors.New("hf: this repository has no GGUF files; this tool only packs GGUF models")

var (
	// splitName matches the file names llama.cpp gives to the parts of a split
	// model, such as model-00001-of-00003.gguf.
	splitName = regexp.MustCompile(`(?i)-\d{5}-of-\d{5}\.gguf$`)
	// nextLink extracts the target of a Link header entry with rel="next".
	nextLink = regexp.MustCompile(`<([^>]*)>\s*;[^,]*\brel="?next"?`)
)

// RepoFile is one GGUF file listed in a repository.
type RepoFile struct {
	// Path is the file path inside the repository. It may contain '/'.
	Path string
	// Size is the exact size in bytes.
	Size int64
	// SHA256 is the lowercase hex SHA-256 announced by the server, or "" when
	// the server did not announce a valid one.
	SHA256 string
	// Split is true for one part of a multi-file model (name-00001-of-00003.gguf).
	Split bool
}

// Repo describes a Hugging Face model repository.
type Repo struct {
	// ID is the repository id, "user/repo".
	ID string
	// License is the license identifier from the model card, or "" when unknown.
	License string
	// Gated is true when the model needs its license accepted on the model page.
	Gated bool
	// Private is true for a private repository.
	Private bool
	// Files lists the GGUF files, sorted by path.
	Files []RepoFile
}

// reservedNamespaces are the first path parts Hugging Face uses for pages that
// are not models (compared in lower case).
var reservedNamespaces = map[string]bool{
	"datasets": true, "spaces": true, "models": true, "docs": true, "blog": true, "papers": true,
	"collections": true, "organizations": true, "settings": true, "login": true, "join": true,
	"api": true, "tasks": true, "learn": true, "posts": true, "pricing": true, "enterprise": true, "chat": true,
}

// ParseRef extracts the repository id and, when the link names one, the file
// from what a person pasted. It accepts "user/repo", "https://huggingface.co/user/repo",
// the same followed by "/tree/<revision>", and file links of the form
// "/blob/<revision>/<file>" or "/resolve/<revision>/<file>" (the file may
// contain '/'). Surrounding spaces, a trailing slash, a query string and a
// fragment are ignored. A revision named in a link is not returned: pass it in
// Options.Revision. Anything else is rejected with a message saying why.
func ParseRef(s string) (repo, file string, err error) {
	bad := func(why string) error {
		return fmt.Errorf("hf: cannot use %q as a Hugging Face model: %s", s, why)
	}
	raw := strings.TrimSpace(s)
	if raw == "" {
		return "", "", bad("it is empty; paste the model page link or write it as user/repo")
	}
	if err := checkRefChars(raw); err != nil {
		return "", "", bad(err.Error())
	}

	path := raw
	isLink := strings.Contains(raw, "://")
	if isLink {
		u, perr := url.Parse(raw)
		if perr != nil {
			return "", "", bad("it is not a valid link")
		}
		host := strings.ToLower(u.Hostname())
		if u.Scheme != "https" || u.User != nil || u.Port() != "" || (host != "huggingface.co" && host != "www.huggingface.co") {
			return "", "", bad("only https://huggingface.co links are supported")
		}
		path = strings.TrimPrefix(u.Path, "/")
		// Percent-escapes may hide characters the first check refused.
		if err := checkRefChars(path); err != nil {
			return "", "", bad(err.Error())
		}
	}
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		return "", "", bad("the link does not name a model; open the model page and copy its link")
	}

	parts := strings.Split(path, "/")
	for _, p := range parts {
		switch p {
		case "":
			return "", "", bad("it has an empty part between slashes")
		case ".", "..":
			return "", "", bad("'.' and '..' path parts are not allowed")
		}
	}
	if len(parts) < 2 {
		return "", "", bad("use the form user/repo, for example unsloth/Qwen3-0.6B-GGUF")
	}
	repo = parts[0] + "/" + parts[1]
	if !repoPattern.MatchString(repo) {
		return "", "", bad("the repository must look like user/repo and use only letters, digits, '.', '_' and '-'; only model pages are supported")
	}
	// Hugging Face keeps these names for its own sections, so "datasets/a" is a
	// dataset page and can never be a model.
	if reservedNamespaces[strings.ToLower(parts[0])] {
		return "", "", bad("this is a " + parts[0] + " page, not a model; only model pages are supported: open the model page and copy its link")
	}
	rest := parts[2:]
	if len(rest) == 0 {
		return repo, "", nil
	}
	if !isLink {
		return "", "", bad("use exactly user/repo, or paste the link of the model page")
	}

	switch rest[0] {
	case "tree":
		if len(rest) != 2 || !validRevisionPart(rest[1]) {
			return "", "", bad("a /tree/ link must name just a branch, tag or commit, like .../tree/main; paste the model page or a file link instead")
		}
		return repo, "", nil
	case "blob", "resolve":
		if len(rest) < 3 || !validRevisionPart(rest[1]) {
			return "", "", bad("a file link must look like .../" + rest[0] + "/main/model.gguf")
		}
		file = strings.Join(rest[2:], "/")
		if err := validateFile(file); err != nil {
			return "", "", bad("the file path in the link is not valid")
		}
		return repo, file, nil
	}
	return "", "", bad("this kind of link is not supported; paste the model page link, a /tree/ link or a file link")
}

// checkRefChars rejects backslashes, control characters and blanks inside a
// pasted reference.
func checkRefChars(v string) error {
	if strings.ContainsRune(v, '\\') {
		return errors.New("backslashes are not allowed, use '/'")
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return errors.New("control characters are not allowed")
		}
	}
	return nil
}

// validRevisionPart reports whether one link segment is a usable revision name.
func validRevisionPart(rev string) bool {
	return revisionPattern.MatchString(rev) && !strings.Contains(rev, "..")
}

// Inspect lists the GGUF files of a repository, with their exact size and
// SHA-256, plus its license and whether it is gated or private, without
// downloading any model data. opts.Repo is required; opts.File, ExpectedSHA256
// and Progress are ignored. The token rules are the same as for Download.
func Inspect(ctx context.Context, opts Options) (Repo, error) {
	o, err := opts.normalized(false)
	if err != nil {
		return Repo{}, err
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: inspectTimeout}
	}

	var info struct {
		ID       string          `json:"id"`
		Private  bool            `json:"private"`
		Gated    json.RawMessage `json:"gated"`
		Tags     []string        `json:"tags"`
		CardData struct {
			License json.RawMessage `json:"license"`
		} `json:"cardData"`
	}
	modelURL := o.apiURL(o.Repo)
	if _, err := o.fetchJSON(ctx, modelURL, "hf: repository not found (HTTP 404): check the name on "+o.BaseURL+"/"+o.Repo, &info); err != nil {
		return Repo{}, err
	}

	repo := Repo{ID: o.Repo, Private: info.Private, Gated: isGated(info.Gated), License: licenseOf(info.CardData.License, info.Tags)}
	if repoPattern.MatchString(info.ID) {
		repo.ID = info.ID
	}

	files, err := o.listGGUF(ctx)
	if err != nil {
		return Repo{}, err
	}
	if len(files) == 0 {
		return Repo{}, ErrNoGGUF
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	repo.Files = files
	return repo, nil
}

// apiURL builds BaseURL/api/models/<repo> followed by the escaped extra
// segments.
func (o Options) apiURL(repo string, extra ...string) string {
	var b strings.Builder
	b.WriteString(o.BaseURL)
	b.WriteString("/api/models")
	for _, seg := range strings.Split(repo, "/") {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(seg))
	}
	for _, seg := range extra {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(seg))
	}
	return b.String()
}

// treeEntry is one element of the tree listing.
type treeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		OID  string `json:"oid"`
		Size int64  `json:"size"`
	} `json:"lfs"`
}

// listGGUF reads the whole recursive tree and keeps the GGUF files.
func (o Options) listGGUF(ctx context.Context) ([]RepoFile, error) {
	notFound := fmt.Sprintf("hf: revision %q not found in %s (HTTP 404): check the branch, tag or commit name", o.Revision, o.Repo)
	next := o.apiURL(o.Repo, "tree", o.Revision) + "?recursive=true"
	var files []RepoFile
	for page := 0; page < maxTreePages; page++ {
		var entries []treeEntry
		hdr, err := o.fetchJSON(ctx, next, notFound, &entries)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if f, ok := e.repoFile(); ok {
				files = append(files, f)
			}
		}
		link := nextPage(hdr)
		if link == "" {
			return files, nil
		}
		if next, err = o.sameHost(next, link); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("hf: the file list of %s is longer than %d pages, which is not a normal model repository", o.Repo, maxTreePages)
}

// repoFile converts a tree entry, reporting false for anything that is not a
// usable GGUF file.
func (e treeEntry) repoFile() (RepoFile, bool) {
	if e.Type != "file" || !strings.HasSuffix(strings.ToLower(e.Path), ".gguf") || validateFile(e.Path) != nil {
		return RepoFile{}, false
	}
	f := RepoFile{Path: e.Path, Size: e.Size, Split: splitName.MatchString(e.Path)}
	if e.LFS != nil {
		if sha256Pattern.MatchString(e.LFS.OID) {
			f.SHA256 = e.LFS.OID
		}
		if e.LFS.Size > 0 {
			f.Size = e.LFS.Size
		}
	}
	if f.Size < 0 {
		f.Size = 0
	}
	return f, true
}

// nextPage returns the target of the Link header's rel="next" entry, or "".
func nextPage(h http.Header) string {
	for _, v := range h.Values("Link") {
		if m := nextLink.FindStringSubmatch(v); m != nil {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

// sameHost resolves link against current and refuses to follow it off the
// host named by BaseURL, so a pagination link can never carry the token away.
func (o Options) sameHost(current, link string) (string, error) {
	base, err := url.Parse(current)
	if err != nil {
		return "", fmt.Errorf("hf: cannot follow the next page of the file list: %w", err)
	}
	next, err := base.Parse(link)
	if err != nil || next.Scheme != base.Scheme || next.Host != base.Host {
		return "", errors.New("hf: the server sent a next-page link to another host; refusing to follow it")
	}
	return next.String(), nil
}

// fetchJSON GETs rawURL and decodes the JSON answer into v. notFound is the
// message used for HTTP 404. The response headers are returned for pagination.
func (o Options) fetchJSON(ctx context.Context, rawURL, notFound string, v any) (http.Header, error) {
	resp, err := o.get(ctx, rawURL, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, o.inspectError(resp.Response, notFound)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxInspectBody+1))
	if err != nil {
		return nil, o.redactErr(fmt.Errorf("hf: cannot read the answer from the server: %w", err))
	}
	if len(data) > maxInspectBody {
		return nil, fmt.Errorf("hf: the answer from the server is larger than %d MiB, which is not normal; refusing to read it", maxInspectBody>>20)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return nil, errors.New("hf: the server answered with something that is not the expected JSON; check that the address is a real Hugging Face host and try again")
	}
	return resp.Header, nil
}

// inspectError turns an unexpected status into an actionable error.
func (o Options) inspectError(resp *http.Response, notFound string) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		err := o.httpError(resp).(*statusError)
		err.msg += ". Hugging Face also answers this way when the repository name is wrong, so check the spelling too"
		return err
	case http.StatusNotFound:
		return &statusError{status: resp.StatusCode, msg: notFound}
	}
	return o.httpError(resp)
}

// isGated reports whether the "gated" JSON value means gated: it is false for
// a missing, null or false value and true for "auto", "manual" or anything else.
func isGated(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false":
		return false
	}
	return true
}

// licenseOf returns the card's license, else the first "license:" tag.
func licenseOf(raw json.RawMessage, tags []string) string {
	var one string
	if json.Unmarshal(raw, &one) == nil && strings.TrimSpace(one) != "" {
		return strings.TrimSpace(one)
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 && strings.TrimSpace(many[0]) != "" {
		return strings.TrimSpace(many[0])
	}
	for _, t := range tags {
		if v, ok := strings.CutPrefix(t, "license:"); ok && v != "" {
			return v
		}
	}
	return ""
}
