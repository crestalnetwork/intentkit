package vectorindex

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// separators are tried in order, as in LangChain's
// RecursiveCharacterTextSplitter: paragraphs, lines, words, characters.
var separators = []string{"\n\n", "\n", " ", ""}

// split cuts text into chunks of at most size characters (runes), with
// overlap characters shared between neighbors. It follows LangChain's
// RecursiveCharacterTextSplitter (keep_separator, strip_whitespace), so
// chunks match what the Python implementation produced. Callers validate
// overlap < size; out-of-range values fall back to no overlap.
func split(text string, size, overlap int) []string {
	size = max(size, 1)
	if overlap < 0 || overlap >= size {
		overlap = 0
	}
	return splitRecursive(text, separators, size, overlap)
}

func splitRecursive(text string, seps []string, size, overlap int) []string {
	// The list ends with "", so a separator is always found.
	i := slices.IndexFunc(seps, func(s string) bool { return s == "" || strings.Contains(text, s) })
	sep, next := seps[i], seps[i+1:]
	if sep == "" {
		// Character-level merging of single runes is plain windowing.
		return windows(text, size, overlap)
	}
	var out, good []string
	for _, s := range splitKeep(text, sep) {
		if utf8.RuneCountInString(s) < size {
			good = append(good, s)
			continue
		}
		if len(good) > 0 {
			out = append(out, merge(good, size, overlap)...)
			good = good[:0]
		}
		out = append(out, splitRecursive(s, next, size, overlap)...)
	}
	if len(good) > 0 {
		out = append(out, merge(good, size, overlap)...)
	}
	return out
}

// splitKeep splits on sep, keeping the separator at the start of each
// following piece; empty pieces are dropped. Pieces are substrings of text.
func splitKeep(text, sep string) []string {
	var out []string
	prev := 0
	for pos := 0; ; {
		i := strings.Index(text[pos:], sep)
		if i < 0 {
			break
		}
		cut := pos + i
		if cut > prev {
			out = append(out, text[prev:cut])
		}
		prev, pos = cut, cut+len(sep)
	}
	if prev < len(text) {
		out = append(out, text[prev:])
	}
	return out
}

// merge joins small pieces into chunks up to size, carrying up to overlap
// characters of the previous chunk into the next.
func merge(pieces []string, size, overlap int) []string {
	var docs []string
	var cur []string
	var lens []int
	total := 0
	for _, d := range pieces {
		n := utf8.RuneCountInString(d)
		if total+n > size && len(cur) > 0 {
			if doc := strings.TrimSpace(strings.Join(cur, "")); doc != "" {
				docs = append(docs, doc)
			}
			for total > overlap || (total+n > size && total > 0) {
				total -= lens[0]
				cur, lens = cur[1:], lens[1:]
			}
		}
		cur = append(cur, d)
		lens = append(lens, n)
		total += n
	}
	if doc := strings.TrimSpace(strings.Join(cur, "")); doc != "" {
		docs = append(docs, doc)
	}
	return docs
}

// windows cuts text without separators into size-rune windows stepping by
// size-overlap.
func windows(text string, size, overlap int) []string {
	var out []string
	for start := 0; ; start = advance(text, start, size-overlap) {
		end := advance(text, start, size)
		if doc := strings.TrimSpace(text[start:end]); doc != "" {
			out = append(out, doc)
		}
		if end == len(text) {
			return out
		}
	}
}

// advance returns the byte offset n runes after offset i (capped at the
// end of s).
func advance(s string, i, n int) int {
	for ; n > 0 && i < len(s); n-- {
		_, w := utf8.DecodeRuneInString(s[i:])
		i += w
	}
	return i
}
