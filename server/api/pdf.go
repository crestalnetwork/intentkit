package api

import (
	"bytes"
	"mime"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/labstack/echo/v5"
	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/goregular"
)

// The container includes a CJK font. Standalone binaries also work without it.
var postFont = sync.OnceValue(func() []byte {
	b, err := os.ReadFile("/usr/local/share/fonts/post.ttf")
	if err != nil {
		return goregular.TTF
	}
	return b
})

// Render plain text without following links or fetching untrusted resources.
func renderPDF(p *content.Post) ([]byte, error) {
	var doc gopdf.GoPdf
	doc.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	if err := doc.AddTTFFontData("post", postFont()); err != nil {
		return nil, err
	}
	doc.AddPage()
	y := 55.0
	lines := strings.Split(p.Title+"\\n\\n"+p.Markdown, "\\n")
	for i, line := range lines {
		size := 11
		line = strings.TrimRight(line, "\\r")
		if i == 0 || strings.HasPrefix(line, "#") {
			size = 16
			line = strings.TrimLeft(line, "# ")
		}
		if err := doc.SetFont("post", "", size); err != nil {
			return nil, err
		}
		if line == "" {
			y += 10
			continue
		}
		rows, err := doc.SplitTextWithWordWrap(strings.ReplaceAll(line, "\\t", "    "), 490)
		if err != nil {
			return nil, err
		}
		for _, text := range rows {
			if y > 790 {
				doc.AddPage()
				y = 55
			}
			doc.SetXY(50, y)
			if err := doc.Text(text); err != nil {
				return nil, err
			}
			y += float64(size) + 6
		}
	}
	var buf bytes.Buffer
	if err := doc.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Server) postPDF(c *echo.Context, p *content.Post, filename string) error {
	data, err := renderPDF(p)
	if err != nil {
		return err
	}
	if filename == "" {
		filename = "post.pdf"
	}
	c.Response().Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	return c.Blob(http.StatusOK, "application/pdf", data)
}
