package textutil

import "testing"

func TestShortenAndCut(t *testing.T) {
	if got := Shorten("  hello   world  ", 20); got != "hello world" {
		t.Fatalf("Shorten = %q", got)
	}
	if got := Shorten("这是一个很长很长的标题文本", 6); got != "这是一..." {
		t.Fatalf("Shorten CJK = %q", got)
	}
	if got, cut := Cut("ab中", 3); got != "ab" || !cut {
		t.Fatalf("Cut = %q %v", got, cut)
	}
	if got, cut := Cut("abc", 5); got != "abc" || cut {
		t.Fatalf("Cut = %q %v", got, cut)
	}
}

func TestFrontMatterUsesWholeDelimiterLine(t *testing.T) {
	meta, body, err := SplitFrontMatter("---\r\nname: A\r\n---suffix\r\n---\r\nhello\r\n")
	if err != nil || meta != "name: A\n---suffix" || body != "hello" {
		t.Fatalf("split = %q, %q, %v", meta, body, err)
	}
	if _, _, err := SplitFrontMatter("---\nname: X\n---suffix"); err == nil {
		t.Fatal("accepted an unterminated header")
	}
}
