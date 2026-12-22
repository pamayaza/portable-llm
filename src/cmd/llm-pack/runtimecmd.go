package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	llmruntime "github.com/pamayaza/portable-llm/src/internal/runtime"
	"github.com/pamayaza/portable-llm/src/internal/vcruntime"
)

var (
	// llamaReleasesBase is where llama.cpp release archives live. Only a --url
	// that starts with it may trigger the automatic license download. Tests
	// point it at a local server.
	llamaReleasesBase = "https://github.com/ggml-org/llama.cpp/releases/download/"

	// llamaRawBase is where the LICENSE of a llama.cpp release is read from:
	// <llamaRawBase><tag>/LICENSE. Tests point it at a local server.
	llamaRawBase = "https://raw.githubusercontent.com/ggml-org/llama.cpp/"
)

// maxLlamaLicenseBytes caps the license text downloaded automatically.
const maxLlamaLicenseBytes = 1 << 20 // 1 MiB

var releaseTagRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// llamaReleaseTag returns the release tag of an address of the form
// <llamaReleasesBase><tag>/<file>, and false for any other address.
func llamaReleaseTag(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil {
		return "", false
	}
	full := u.Scheme + "://" + u.Host + u.Path // no query string
	if !strings.HasPrefix(full, llamaReleasesBase) {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(full, llamaReleasesBase), "/")
	if len(parts) != 2 || parts[1] == "" || !releaseTagRe.MatchString(parts[0]) {
		return "", false
	}
	return parts[0], true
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxLlamaLicenseBytes+1))
	if err != nil {
		return fmt.Errorf("reading the answer failed: %w", err)
	}
	switch {
	case len(data) > maxLlamaLicenseBytes:
		return fmt.Errorf("the answer is larger than %d bytes, which is not a normal license text", maxLlamaLicenseBytes)
	case len(data) == 0:
		return errors.New("the answer is empty")
	case bytes.IndexByte(data, 0) >= 0:
		return errors.New("the answer is not a text file")
	}
	return os.WriteFile(dest, data, 0o644)
}

// noLicenseMarker is part of the message llmruntime.Add returns when the
// archive holds no LICENSE file and no license was given.
const noLicenseMarker = "contains no LICENSE file"

func isNoLicenseError(err error) bool {
	return err != nil && strings.Contains(err.Error(), noLicenseMarker)
}

func cmdAddRuntime(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("add-runtime", flag.ContinueOnError)
	archiveFlag := set.String("archive", "", "path of the llama.cpp release archive (.zip or .tar.gz)")
	zipFlag := set.String("zip", "", "same as --archive")
	rawURL := set.String("url", "", "https address of the llama.cpp release archive (instead of --archive)")
	backend := set.String("backend", "", "cpu, cuda or vulkan")
	osName := set.String("os", "windows", "windows, linux or macos")
	arch := set.String("arch", "amd64", "amd64 or arm64")
	version := set.String("version", "", "llama.cpp release, for example b12839")
	license := set.String("license", "", "license text to use when the archive has none")
	sha := set.String("sha256", "", "expected SHA-256 of the archive")
	var extra stringList
	set.Var(&extra, "extra-archive", "extra archive extracted into the same folder (repeatable)")
	set.Var(&extra, "extra-zip", "same as --extra-archive")
	pos, err := parseFlags(set, args)
	if err != nil {
		return err
	}
	dir, err := packDirArg("add-runtime", pos)
	if err != nil {
		return err
	}
	archivePath := *archiveFlag
	if archivePath == "" {
		archivePath = *zipFlag
	} else if *zipFlag != "" && *zipFlag != archivePath {
		return usagef("add-runtime takes --archive or --zip (they mean the same thing), not both with different paths")
	}
	switch {
	case archivePath == "" && *rawURL == "":
		return usagef("add-runtime needs --archive <path> (a .zip or .tar.gz) or --url <https://...>")
	case archivePath != "" && *rawURL != "":
		return usagef("add-runtime takes --archive or --url, not both")
	case *backend == "":
		return usagef("add-runtime needs --backend cpu|cuda|vulkan")
	case !oneOf(*backend, validBackends):
		return usagef("--backend %q must be cpu, cuda or vulkan", *backend)
	case !oneOf(*osName, validOS):
		return usagef("--os %q must be windows, linux or macos", *osName)
	case !oneOf(*arch, validArch):
		return usagef("--arch %q must be amd64 or arm64", *arch)
	}

	opts := llmruntime.AddOptions{
		Root:          dir,
		ArchivePath:   archivePath,
		ExtraArchives: extra,
		OS:            *osName,
		Arch:          *arch,
		Backend:       *backend,
		Version:       *version,
		LicenseFile:   *license,
		Context:       ctx,
	}

	work := ""
	if *rawURL != "" {
		if err := requirePack(dir); err != nil {
			return err
		}
		w, cleanup, err := tempWorkDir(dir, ".rt-download-")
		if err != nil {
			return err
		}
		defer cleanup()
		work = w
		shown := *rawURL
		if u, perr := url.Parse(*rawURL); perr == nil {
			shown = u.Scheme + "://" + u.Host + u.Path // no query string, no user info
		}
		fmt.Fprintf(stderr, "downloading %s\n", shown)
		stop := watchDirSize(stderr, "downloading", work)
		dest := filepath.Join(work, "llama.cpp-archive") // the format is detected from the content
		ferr := llmruntime.FetchArchive(ctx, *rawURL, dest, *sha)
		stop()
		if ferr != nil {
			return ferr
		}
		opts.ArchivePath = dest
	} else {
		opts.ExpectedSHA256 = *sha
	}

	// Add honours ctx itself and leaves the pack untouched when it is cancelled;
	// look at it here too so that nothing starts once it is already done.
	if err := ctx.Err(); err != nil {
		return err
	}
	rt, err := llmruntime.Add(opts)
	if isNoLicenseError(err) && opts.LicenseFile == "" {
		// A llama.cpp release from GitHub has its LICENSE at a known address,
		// so it can be fetched. For any other archive the user must say.
		if tag, ok := llamaReleaseTag(*rawURL); ok {
			licURL := llamaRawBase + tag + "/LICENSE"
			licPath := filepath.Join(work, "llama.cpp-LICENSE")
			if ferr := fetchLlamaLicense(ctx, licURL, licPath); ferr != nil {
				return fmt.Errorf("the archive contains no LICENSE file, and fetching the llama.cpp license from %s failed (%w): download LICENSE yourself and pass it with --license <path>", licURL, ferr)
			}
			fmt.Fprintf(stderr, "the archive has no license file: using the LICENSE of llama.cpp release %s, downloaded from %s\n", tag, licURL)
			opts.LicenseFile = licPath
			if err := ctx.Err(); err != nil {
				return err
			}
			rt, err = llmruntime.Add(opts)
		}
	}
	if isNoLicenseError(err) {
		return errors.New("the archive contains no LICENSE file: pass the llama.cpp license text with --license <path> (copy LICENSE from https://github.com/ggml-org/llama.cpp), because a pack that redistributes llama.cpp must carry its license")
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "added runtime %s/%s/%s in %s", rt.OS, rt.Arch, rt.Backend, rt.Path)
	if rt.Version != "" {
		fmt.Fprintf(stdout, " (version %s)", rt.Version)
	}
	fmt.Fprintln(stdout)
	return nil
}

func cmdAddVCRuntime(ctx context.Context, args []string, stdout io.Writer) error {
	set := flag.NewFlagSet("add-vcruntime", flag.ContinueOnError)
	backend := set.String("backend", "cpu", "cpu, cuda or vulkan")
	arch := set.String("arch", "amd64", "amd64 or arm64")
	from := set.String("from", "", "folder holding the Visual C++ DLLs built for --arch (default: the Windows system folder of this PC, which only works when it has the same processor type)")
	pos, err := parseFlags(set, args)
	if err != nil {
		return err
	}
	dir, err := packDirArg("add-vcruntime", pos)
	if err != nil {
		return err
	}
	switch {
	case !oneOf(*backend, validBackends):
		return usagef("--backend %q must be cpu, cuda or vulkan", *backend)
	case !oneOf(*arch, validArch):
		return usagef("--arch %q must be amd64 or arm64", *arch)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	res, err := vcruntime.Add(vcruntime.Options{Root: dir, Backend: *backend, Arch: *arch, From: *from})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Visual C++ runtime for windows/%s/%s, folder %s\n", *arch, *backend, res.Folder)
	if len(res.Copied) > 0 {
		fmt.Fprintf(stdout, "  copied: %s\n", strings.Join(res.Copied, ", "))
	}
	if len(res.Kept) > 0 {
		fmt.Fprintf(stdout, "  kept (already there, identical): %s\n", strings.Join(res.Kept, ", "))
	}
	fmt.Fprintf(stdout, "These files belong to Microsoft and keep Microsoft's own license terms (see %s); check that they may be redistributed before you share the pack.\n", vcruntime.NoticeDest)
	return nil
}
