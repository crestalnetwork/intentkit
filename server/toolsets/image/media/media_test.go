package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

type fakeStorage struct{ key, mime string }

func (f *fakeStorage) Put(_ context.Context, key string, _ []byte, mime string) (string, error) {
	f.key, f.mime = key, mime
	return "https://cdn.test/" + key, nil
}

func (f *fakeStorage) IsOwnURL(string) bool     { return false }
func (f *fakeStorage) Relative(u string) string { return u }

func gifBytes(t *testing.T) []byte {
	img := image.NewPaletted(image.Rect(0, 0, 3, 2), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	require.NoError(t, gif.Encode(&buf, img, nil))
	return buf.Bytes()
}

func response(body []byte, contentLength int64) *http.Response {
	return &http.Response{Body: io.NopCloser(bytes.NewReader(body)), ContentLength: contentLength}
}

func TestReadBody(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 100)
	got, err := ReadBody(response(body, 100), 100)
	require.NoError(t, err)
	assert.Equal(t, body, got)

	got, err = ReadBody(response(body, -1), 100)
	require.NoError(t, err)
	assert.Equal(t, body, got, "unknown length")

	_, err = ReadBody(response(body, 100), 99)
	assert.ErrorContains(t, err, "body larger than 99 bytes", "declared length over the cap")
	_, err = ReadBody(response(body, -1), 99)
	assert.ErrorContains(t, err, "body larger than", "real length over the cap")
	_, err = ReadBody(response(body, 10), 99)
	assert.ErrorContains(t, err, "body larger than", "understated length")
}

func TestFetchAndProbeImage(t *testing.T) {
	g := gifBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.gif":
			w.Header().Set("Content-Length", strconv.Itoa(len(g)))
			_, _ = w.Write(g)
		case "/page":
			_, _ = w.Write([]byte("<html>hi</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ctx, c := context.Background(), srv.Client()

	data, mime, err := FetchImage(ctx, c, srv.URL+"/a.gif", 1<<20, time.Second)
	require.NoError(t, err)
	assert.Equal(t, g, data)
	assert.Equal(t, "image/gif", mime)

	_, _, err = FetchImage(ctx, c, srv.URL+"/a.gif", 10, time.Second)
	assert.ErrorContains(t, err, "body larger than")
	_, _, err = FetchImage(ctx, c, srv.URL+"/missing", 1<<20, time.Second)
	assert.ErrorContains(t, err, "Status 404")

	require.NoError(t, ProbeImage(ctx, c, srv.URL+"/a.gif", time.Second))
	assert.ErrorContains(t, ProbeImage(ctx, c, srv.URL+"/page", time.Second), "did not return a recognizable image format")
	assert.ErrorContains(t, ProbeImage(ctx, c, srv.URL+"/missing", time.Second), "Status 404")
}

func TestImageTypeAndPNG(t *testing.T) {
	g := gifBytes(t)
	mime, ext, ok := ImageType(g)
	assert.Equal(t, []any{"image/gif", "gif", true}, []any{mime, ext, ok})

	converted, err := ToPNG(g)
	require.NoError(t, err)
	mime, ext, ok = ImageType(converted)
	assert.Equal(t, []any{"image/png", "png", true}, []any{mime, ext, ok})
	cfg, _, err := image.DecodeConfig(bytes.NewReader(converted))
	require.NoError(t, err)
	assert.Equal(t, [2]int{3, 2}, [2]int{cfg.Width, cfg.Height})

	_, _, ok = ImageType([]byte("plain text"))
	assert.False(t, ok)
	_, err = ToPNG([]byte("plain text"))
	assert.Error(t, err)
	_, ext, _ = ImageType([]byte("\xff\xd8\xff\xe0 jpeg"))
	assert.Equal(t, "jpg", ext)
}

func TestEncoding(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3, 1000, 5000} {
		data := bytes.Repeat([]byte{0xfb, 0x01, 0x7f}, n)[:n]
		want := base64.StdEncoding.EncodeToString(data)
		assert.Equal(t, want, Base64(data))
		assert.Equal(t, "data:image/png;base64,"+want, DataURL("image/png", data))
	}
}

func TestStore(t *testing.T) {
	env := tooltest.Env(t)
	ctx := tooltest.Context(env)
	assert.ErrorIs(t, RequireStorage(ctx), ErrNoStorage)
	_, _, err := Store(ctx, "image/x", []byte("d"), "image/png", "png", models.AttachmentImage)
	assert.ErrorIs(t, err, ErrNoStorage)

	st := &fakeStorage{}
	env.Storage = st
	require.NoError(t, RequireStorage(ctx))
	url, att, err := Store(ctx, "image/x", []byte("d"), "image/png", "png", models.AttachmentImage)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(st.key, "agent1/image/x/"), st.key)
	assert.True(t, strings.HasSuffix(st.key, ".png"), st.key)
	assert.Equal(t, "image/png", st.mime)
	assert.Equal(t, models.AttachmentImage, att.Type)
	assert.Equal(t, url, *att.URL)
}

func TestOpenRouterHeaders(t *testing.T) {
	h := OpenRouterHeaders("k")
	assert.Equal(t, "Bearer k", h["Authorization"])
	assert.Equal(t, "IntentKit", h["X-OpenRouter-Title"])
	h["Authorization"] = "changed"
	assert.Equal(t, "Bearer k", OpenRouterHeaders("k")["Authorization"], "each call gets its own map")
}
