package i18n

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

//go:embed locales/*.yaml
var localeFS embed.FS

var (
	mu       sync.RWMutex
	catalogs map[string]map[string]string
	current  = "en"
)

func init() {
	catalogs = make(map[string]map[string]string)
	entries, err := localeFS.ReadDir("locales")
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
				continue
			}
			lang := strings.TrimSuffix(filepath.Base(e.Name()), ".yaml")
			raw, rerr := localeFS.ReadFile("locales/" + e.Name())
			if rerr != nil {
				continue
			}
			m := make(map[string]string)
			if uerr := yaml.Unmarshal(raw, &m); uerr == nil {
				catalogs[lang] = m
			}
		}
	}
	current = DetectDefault()
}

// Normalize maps locale strings like "zh_CN.UTF-8" or "en-US" to short language codes ("zh", "en").
func Normalize(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "c" || s == "posix" || strings.HasPrefix(s, "c.") {
		return "en"
	}
	if i := strings.IndexAny(s, "._-@"); i >= 0 {
		s = s[:i]
	}
	mu.RLock()
	_, ok := catalogs[s]
	mu.RUnlock()
	if ok {
		return s
	}
	return "en"
}

// IsMinimalTerminal reports whether the environment looks like a minimal/no-CJK-font console
// (e.g., LANG=C, POSIX, TERM=linux, TERM=dumb).
func IsMinimalTerminal() bool {
	if os.Getenv("FLEET_ASCII") == "1" || strings.EqualFold(os.Getenv("FLEET_ASCII"), "true") {
		return true
	}
	termEnv := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
	if termEnv == "dumb" || termEnv == "linux" {
		return true
	}
	loc := firstNonEmpty(os.Getenv("LC_ALL"), os.Getenv("LC_CTYPE"), os.Getenv("LANG"))
	if loc == "" {
		return false
	}
	lower := strings.ToLower(loc)
	if lower == "c" || lower == "posix" {
		return true
	}
	return !strings.Contains(lower, "utf-8") && !strings.Contains(lower, "utf8")
}

// DetectDefault determines the default language from environment variables.
func DetectDefault() string {
	if env := strings.TrimSpace(os.Getenv("FLEET_LANG")); env != "" {
		return Normalize(env)
	}
	// Minimal consoles (e.g. Linux kernel TTY / LANG=C) lack CJK fonts -> default to English.
	if IsMinimalTerminal() {
		return "en"
	}
	loc := firstNonEmpty(os.Getenv("LC_ALL"), os.Getenv("LC_MESSAGES"), os.Getenv("LANG"))
	return Normalize(loc)
}

// Set switches the active language (e.g. "zh", "en"). Returns false if unsupported.
func Set(lang string) bool {
	norm := strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(norm, "._-@"); i >= 0 {
		norm = norm[:i]
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := catalogs[norm]; !ok {
		return false
	}
	current = norm
	return true
}

// Current returns the active language code.
func Current() string {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

// Available returns all bundled language codes sorted alphabetically.
func Available() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(catalogs))
	for k := range catalogs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// T looks up a message key in the active language, falling back to English ("en"),
// and formats it with args when provided.
func T(key string, args ...any) string {
	mu.RLock()
	lang := current
	msg, ok := catalogs[lang][key]
	if !ok {
		msg, ok = catalogs["en"][key]
	}
	mu.RUnlock()
	if !ok {
		msg = key
	}
	if len(args) > 0 {
		return fmt.Sprintf(msg, args...)
	}
	return msg
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
