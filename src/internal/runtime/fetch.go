package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// MaxDownloadBytes caps the size FetchArchive accepts. It is a variable so tests
// can lower it.
var MaxDownloadBytes int64 = 4 << 30 // 4 GiB

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// normalizeSHA lowercases and checks a hex SHA-256. An empty value is allowed
// and means "no check".
func normalizeSHA(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s != "" && !sha256Re.MatchString(s) {
		return "", errors.New("the expected SHA-256 must be 64 hexadecimal characters")
	}
	return s, nil
}

// redactURL keeps only scheme, host and path so that query strings or user
// info (which may carry tokens) never end up in error messages.
func redactURL(u *url.URL) string {
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// FetchArchive downloads a release archive (.zip or .tar.gz) from url to
// destPath over plain http(s), without resuming. The bytes are saved as they
// are; the format is detected later by Add.
// If expectedSHA256 is not empty the download is verified against it, and on a
// mismatch nothing is left at destPath. The file is written to a temporary
// name next to destPath and renamed only once it is complete and verified.
func FetchArchive(ctx context.Context, rawURL, destPath, expectedSHA256 string) (err error) {
	u, perr := url.Parse(rawURL)
	if perr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("the download address must be a valid http:// or https:// URL")
	}
	shown := redactURL(u)
	if destPath == "" {
		return errors.New("the destination path for the download is empty")
	}
	want, err := normalizeSHA(expectedSHA256)
	if err != nil {
		return err
	}

	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("preparing the download of %s: %w", shown, err)
	}
	req.Header.Set("User-Agent", "portable-llm")
	client := &http.Client{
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
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("downloading %s was cancelled: %w", shown, cerr)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("downloading %s failed: %w; check your internet connection and the address", shown, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s failed: the server answered %q instead of 200 OK; check the address", shown, resp.Status)
	}
	if resp.ContentLength > MaxDownloadBytes {
		return fmt.Errorf("downloading %s refused: the file is larger than the %d byte limit", shown, MaxDownloadBytes)
	}

	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating the download folder: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".download-*.part")
	if err != nil {
		return fmt.Errorf("creating a temporary download file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(ctxReader{ctx, resp.Body}, MaxDownloadBytes+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("downloading %s was cancelled: %w", shown, cerr)
		}
		return fmt.Errorf("downloading %s was interrupted: %w; try again", shown, err)
	}
	if n > MaxDownloadBytes {
		return fmt.Errorf("downloading %s refused: the file is larger than the %d byte limit", shown, MaxDownloadBytes)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("writing the downloaded file: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); want != "" && got != want {
		return fmt.Errorf("SHA-256 mismatch for the download of %s: expected %s but received %s; the file is corrupt or not the one you expected, download it again", shown, want, got)
	}
	if err = moveWithRetry(tmpName, destPath); err != nil {
		return fmt.Errorf("saving the downloaded file to %s: %w", destPath, err)
	}
	return nil
}
