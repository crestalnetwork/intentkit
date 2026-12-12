package channels

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// SplitText splits text into parts of at most limit UTF-16 code units,
// breaking after a newline or space when one is in the second half.
func SplitText(text string, limit int) []string {
	if UTF16Len(text) <= limit {
		return []string{text}
	}
	var parts []string
	for text != "" {
		n, used := 0, 0
		for n < len(text) {
			r, size := utf8.DecodeRuneInString(text[n:])
			if used+units(r) > limit {
				break
			}
			used += units(r)
			n += size
		}
		if n < len(text) {
			if i := strings.LastIndexByte(text[:n], '\n'); i >= n/2 {
				n = i + 1
			} else if i := strings.LastIndexByte(text[:n], ' '); i >= n/2 {
				n = i + 1
			}
		}
		parts = append(parts, text[:n])
		text = text[n:]
	}
	return parts
}

// UTF16Len is the length of s in UTF-16 code units (how Telegram counts;
// never below the rune count other platforms use).
func UTF16Len(s string) int {
	n := 0
	for _, r := range s {
		n += units(r)
	}
	return n
}

// units is a rune's length in UTF-16 code units (invalid runes count one).
func units(r rune) int {
	return max(utf16.RuneLen(r), 1)
}
