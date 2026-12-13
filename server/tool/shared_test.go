package tool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPErrorCodeOmitsResponse(t *testing.T) {
	err := &HTTPError{Status: http.StatusUnprocessableEntity, Body: "private response"}
	assert.Equal(t, "http_422", err.ToolErrorCode())
}

func TestMapSchemaUsesAdditionalProperties(t *testing.T) {
	type in struct {
		Stamps map[string]int `json:"stamps" description:"per coin"`
		Nested struct {
			Tags map[string]string `json:"tags"`
		} `json:"nested"`
	}
	tl := New(Spec{Name: "maps", Description: "d"}, func(context.Context, in) (Result, error) { return Result{}, nil })
	p := tl.Info().Parameters
	stamps := p["stamps"].(map[string]any)
	assert.NotContains(t, stamps, "properties")
	assert.Equal(t, "integer", stamps["additionalProperties"].(map[string]any)["type"])
	tags := p["nested"].(map[string]any)["properties"].(map[string]any)["tags"].(map[string]any)
	assert.Contains(t, tags, "additionalProperties")
}

func TestDoRedactsQueryAndCapsBody(t *testing.T) {
	_, err := Do(context.Background(), http.DefaultClient, Request{URL: "http://127.0.0.1:1/x?auth_token=secret"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", 100)))
	}))
	defer srv.Close()
	_, err = Do(context.Background(), http.DefaultClient, Request{URL: srv.URL, MaxBytes: 50})
	assert.ErrorContains(t, err, "larger than 50 bytes")
	body, err := Do(context.Background(), http.DefaultClient, Request{URL: srv.URL, MaxBytes: 100})
	require.NoError(t, err)
	assert.Len(t, body, 100)
}

func TestSpecAvailableHidesTool(t *testing.T) {
	env := &Env{}
	on := New(Spec{Name: "on", Description: "d"}, func(context.Context, NoInput) (Result, error) { return Result{}, nil })
	off := New(Spec{Name: "off", Description: "d", Available: func(*Env) bool { return false }},
		func(context.Context, NoInput) (Result, error) { return Result{}, nil })
	s := &Scope{Env: env, IsOwnTeam: true}
	assert.True(t, s.Allowed(on))
	assert.False(t, s.Allowed(off))
}
