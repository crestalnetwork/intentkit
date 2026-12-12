package api

import (
	"bytes"
	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestMultiPagePDF(t *testing.T) {
	p := &content.Post{}
	p.Title = "Report"
	p.Markdown = strings.Repeat("## Results\nSome text\n", 100)
	b, err := renderPDF(p)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(b, []byte("%PDF-")))
	require.Greater(t, bytes.Count(b, []byte("/Type /Page")), 2)
}
