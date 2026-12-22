package launch

import (
	"path/filepath"
	"sort"
	"strings"
)

// isolatedVars maps each environment variable that IsolatedEnv replaces
// (upper-case name) to the folder inside dataDir it must point to.
func isolatedVars(dataDir string) map[string]string {
	tmp := filepath.Join(dataDir, "tmp")
	home := filepath.Join(dataDir, "home")
	cache := filepath.Join(dataDir, "cache")
	config := filepath.Join(dataDir, "config")
	hf := filepath.Join(cache, "huggingface")
	return map[string]string{
		"TEMP":            tmp,
		"TMP":             tmp,
		"TMPDIR":          tmp,
		"HOME":            home,
		"USERPROFILE":     home,
		"APPDATA":         config,
		"LOCALAPPDATA":    cache,
		"XDG_CACHE_HOME":  cache,
		"XDG_CONFIG_HOME": config,
		"XDG_DATA_HOME":   home,
		"LLAMA_CACHE":     filepath.Join(cache, "llama"),
		"HF_HOME":         hf,
		"HF_HUB_CACHE":    filepath.Join(hf, "hub"),
	}
}

// IsolatedEnv returns a copy of base ("KEY=VALUE" entries) in which every
// temp, home, config and cache variable points inside dataDir, so that
// llama-server never writes outside the pack. The variables TEMP, TMP, TMPDIR,
// HOME, USERPROFILE, APPDATA, LOCALAPPDATA, XDG_CACHE_HOME, XDG_CONFIG_HOME,
// XDG_DATA_HOME, LLAMA_CACHE, HF_HOME and HF_HUB_CACHE are replaced, never
// duplicated; names are compared case-insensitively because Windows treats
// them that way. All other variables (PATH, SystemRoot, ...) are kept as they
// are. The result is sorted, so it is deterministic.
func IsolatedEnv(base []string, dataDir string) []string {
	repl := isolatedVars(dataDir)
	out := make([]string, 0, len(base)+len(repl))
	for _, kv := range base {
		if _, replaced := repl[strings.ToUpper(envName(kv))]; replaced {
			continue
		}
		out = append(out, kv)
	}
	for name, value := range repl {
		out = append(out, name+"="+value)
	}
	sort.Strings(out)
	return out
}

// envName returns the variable name of a "KEY=VALUE" entry. A leading '='
// belongs to the name: Windows keeps hidden entries such as "=C:=C:\dir".
func envName(kv string) string {
	if kv == "" {
		return ""
	}
	if i := strings.IndexByte(kv[1:], '='); i >= 0 {
		return kv[:i+1]
	}
	return kv
}

// withoutVars returns env without the named variables (case-insensitive).
func withoutVars(env []string, names ...string) []string {
	drop := make(map[string]bool, len(names))
	for _, n := range names {
		drop[strings.ToUpper(n)] = true
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if drop[strings.ToUpper(envName(kv))] {
			continue
		}
		out = append(out, kv)
	}
	return out
}
