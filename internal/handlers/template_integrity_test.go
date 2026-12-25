package handlers

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// hasInvalidVFlagHyphen catches regex character classes like
// [\s-] or [A-Z0-9-] that throw SyntaxError: Invalid character class under
// HTML5's ES2024 /v flag in Chromium.
func hasInvalidVFlagHyphen(pattern string) bool {
	reCharClass := regexp.MustCompile(`\[([^\]]*)\]`)
	for _, m := range reCharClass.FindAllStringSubmatch(pattern, -1) {
		cls := m[1]
		for i := 0; i < len(cls); i++ {
			if cls[i] == '\\' {
				i++
				continue
			}
			if cls[i] != '-' {
				continue
			}
			// Trailing literal hyphen (e.g. [A-Z0-9-]) or right after a class escape (e.g. [\s-]).
			if i == 0 || i == len(cls)-1 {
				return true
			}
			if i >= 2 && cls[i-2] == '\\' && strings.ContainsRune("sSdDwW", rune(cls[i-1])) {
				return true
			}
		}
	}
	return false
}

// TestTemplates_NoFindReplaceCorruption guards against a prior bulk replacement
// of the bare word "input" with Tailwind input classes inside scripts, copy,
// and comments (which caused SyntaxError: Unexpected token '-' on auth/ewaybill
// pages and broke the filter bar's "input" event listener).
func TestTemplates_NoFindReplaceCorruption(t *testing.T) {
	reScriptBlock := regexp.MustCompile(`(?is)<script[^>]*>(.*?)</script>`)
	reClassAttr := regexp.MustCompile(`class="[^"]*"`)
	rePatternAttr := regexp.MustCompile(`pattern="([^"]*)"`)
	rePatternDict := regexp.MustCompile(`"Pattern"\s+(?:\x60([^\x60]*)\x60|"([^"]*)")`)
	const needle = "w-full rounded-lg border border-border-subtle"
	root := filepath.Join("..", "templates")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		content := string(raw)
		for _, m := range reScriptBlock.FindAllStringSubmatch(content, -1) {
			if strings.Contains(m[1], needle) {
				t.Errorf("%s: script block contains corrupted Tailwind class text %q", path, needle)
			}
		}
		stripped := reClassAttr.ReplaceAllString(content, "")
		if strings.Contains(stripped, needle) {
			t.Errorf("%s: non-class text contains corrupted Tailwind class text %q", path, needle)
		}
		if strings.Contains(content, `href="/live-map"`) {
			t.Errorf("%s: dead link href=\"/live-map\" (should be /tracking)", path)
		}
		for _, m := range rePatternAttr.FindAllStringSubmatch(content, -1) {
			if hasInvalidVFlagHyphen(m[1]) {
				t.Errorf("%s: pattern=%q has unescaped hyphen invalid under HTML5 /v regex flag", path, m[1])
			}
		}
		for _, m := range rePatternDict.FindAllStringSubmatch(content, -1) {
			pat := m[1]
			if pat == "" {
				pat = m[2]
			}
			if hasInvalidVFlagHyphen(pat) {
				t.Errorf("%s: Pattern=%q has unescaped hyphen invalid under HTML5 /v regex flag", path, pat)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk templates: %v", err)
	}
}
