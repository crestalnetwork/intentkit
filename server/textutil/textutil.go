// Package textutil holds dependency-free string helpers shared across
// packages (including ones the tool package depends on).
package textutil

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// Shorten collapses whitespace and cuts s to n runes, ending with "...".
func Shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:max(n-3, 0)]) + "..."
}

// Cut returns s cut to at most n bytes on a rune boundary, and whether it
// was cut.
func Cut(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}

// SplitFrontMatter splits a Markdown document into its YAML front matter
// (without the --- fences) and the trimmed body. Windows line endings are
// normalized first.
func SplitFrontMatter(doc string) (meta, body string, err error) {
	rest, ok := strings.CutPrefix(strings.ReplaceAll(doc, "\r\n", "\n"), "---\n")
	if !ok {
		return "", "", errors.New("missing front matter")
	}
	meta, body, ok = strings.Cut(rest+"\n", "\n---\n")
	if !ok {
		return "", "", errors.New("unterminated front matter")
	}
	return meta, strings.TrimSpace(body), nil
}
