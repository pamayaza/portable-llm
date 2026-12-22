package browser

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// CheckProfile looks for signs that the browser profile in dir has been signed
// in to an account or has sync turned on. A profile in a pack must hold the
// chat list and nothing else: an account would copy the person's passwords,
// history and extensions onto the stick. It reads only the browser's own
// settings files and never returns their values, only which setting was found.
// A missing folder or file is fine: it is a profile that was never used.
func CheckProfile(dir string) error {
	if reason := accountInLocalState(filepath.Join(dir, "Local State")); reason != "" {
		return fmt.Errorf("%s", reason)
	}
	prefs, _ := filepath.Glob(filepath.Join(dir, "*", "Preferences"))
	for _, p := range prefs {
		if reason := accountInPreferences(p); reason != "" {
			return fmt.Errorf("%s", reason)
		}
	}
	return nil
}

func readJSON(path string) map[string]any {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// get walks nested JSON objects by key.
func get(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[k]
	}
	return cur
}

func nonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

func accountInLocalState(path string) string {
	m := readJSON(path)
	if m == nil {
		return ""
	}
	cache, _ := get(m, "profile", "info_cache").(map[string]any)
	for _, v := range cache {
		entry, _ := v.(map[string]any)
		if nonEmptyString(entry["user_name"]) || nonEmptyString(entry["gaia_id"]) {
			return "the browser's list of profiles (Local State) names a signed-in account"
		}
	}
	return ""
}

func accountInPreferences(path string) string {
	m := readJSON(path)
	if m == nil {
		return ""
	}
	if list, ok := m["account_info"].([]any); ok && len(list) > 0 {
		return "the profile (" + filepath.Base(filepath.Dir(path)) + "/Preferences) holds a signed-in account"
	}
	if b, _ := get(m, "sync", "has_been_enabled").(bool); b {
		return "the profile (" + filepath.Base(filepath.Dir(path)) + "/Preferences) has had sync turned on"
	}
	if nonEmptyString(get(m, "google", "services", "account_id")) {
		return "the profile (" + filepath.Base(filepath.Dir(path)) + "/Preferences) holds a signed-in Google account"
	}
	return ""
}
