package api

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/content"
)

func TestPostLines(t *testing.T) {
	p := &content.Post{}
	p.Title = "Developer"
	p.Markdown = "## Chapter\r\nOpen\tFile\nFolder C:\\new\\test\rFinal letter"
	require.Equal(t, []string{
		"Developer", "", "## Chapter", "Open    File", "Folder C:\\new\\test", "Final letter",
	}, postLines(p))
}

func TestMultiPagePDF(t *testing.T) {
	p := &content.Post{}
	p.Title = "Report"
	p.Markdown = strings.Repeat("## Results\nSome text\n", 100)
	b, err := renderPDF(p)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(b, []byte("%PDF-")))
	require.Greater(t, bytes.Count(b, []byte("/Type /Page")), 2)
}
