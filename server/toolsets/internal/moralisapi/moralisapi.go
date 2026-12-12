// Package moralisapi is the Moralis API client shared by the moralis,
// portfolio and token toolsets.
package moralisapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// Upstream base URLs; variables so tests can point them at a fake.
var (
	// BaseURL is the EVM Web3 Data API.
	BaseURL = "https://deep-index.moralis.io/api/v2.2"
	// SolanaURL is the Solana gateway.
	SolanaURL = "https://solana-gateway.moralis.io"
)

// Available reports whether a Moralis API key is configured.
func Available(env *tool.Env) bool {
	return env.Config.Tools.Moralis != ""
}

// apiError is a non-2xx Moralis response, rendered like the Python tools
// did. It unwraps to *tool.HTTPError for status checks.
type apiError struct {
	*tool.HTTPError
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Moralis API error: %d - %s", e.Status, e.Body)
}

func (e *apiError) Unwrap() error { return e.HTTPError }

// Path joins path segments, escaping each; model-supplied addresses go
// into URL paths.
func Path(segments ...string) string {
	var b strings.Builder
	for _, s := range segments {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(s))
	}
	return b.String()
}

// Get calls an EVM endpoint (path relative to BaseURL) and decodes the JSON
// response into out.
func Get(ctx context.Context, path string, q Query, out any) error {
	return doJSON(ctx, tool.Request{URL: BaseURL + path, Query: url.Values(q)}, out)
}

// GetSolana calls a Solana gateway endpoint and decodes the JSON response
// into out.
func GetSolana(ctx context.Context, path string, out any) error {
	return doJSON(ctx, tool.Request{URL: SolanaURL + path}, out)
}

// PostSolana posts body as JSON to a Solana gateway endpoint and decodes
// the JSON response into out.
func PostSolana(ctx context.Context, path string, body, out any) error {
	return doJSON(ctx, tool.Request{Method: http.MethodPost, URL: SolanaURL + path, Body: body}, out)
}

// Raw calls an EVM endpoint and returns its JSON response as the tool
// result, unchanged apart from whitespace.
func Raw(ctx context.Context, path string, q Query) (tool.Result, error) {
	env := tool.ScopeFrom(ctx).Env
	body, err := tool.Do(ctx, env.HTTP, authorized(env, tool.Request{URL: BaseURL + path, Query: url.Values(q)}))
	if err != nil {
		return tool.Result{}, wrap(err)
	}
	var buf bytes.Buffer
	buf.Grow(len(body))
	if err := json.Compact(&buf, body); err != nil {
		return tool.Result{}, errors.New("the Moralis API returned an invalid JSON payload")
	}
	return tool.Text(buf.String()), nil
}

func doJSON(ctx context.Context, req tool.Request, out any) error {
	env := tool.ScopeFrom(ctx).Env
	return wrap(tool.DoJSONWith(ctx, env.HTTP, authorized(env, req), out))
}

func authorized(env *tool.Env, req tool.Request) tool.Request {
	if req.Headers == nil {
		req.Headers = map[string]string{}
	}
	req.Headers["X-API-Key"] = env.Config.Tools.Moralis
	return req
}

func wrap(err error) error {
	if he, ok := errors.AsType[*tool.HTTPError](err); ok {
		return &apiError{HTTPError: he}
	}
	return err
}

// Query builds Moralis query strings the way the Python tools did:
// booleans render as "true"/"false" and lists repeat the key.
type Query url.Values

// Set sets key to v (string, int, int64, float64, bool or []string).
func (q Query) Set(key string, v any) Query {
	switch x := v.(type) {
	case string:
		q[key] = []string{x}
	case int:
		q[key] = []string{strconv.Itoa(x)}
	case int64:
		q[key] = []string{strconv.FormatInt(x, 10)}
	case float64:
		q[key] = []string{strconv.FormatFloat(x, 'f', -1, 64)}
	case bool:
		q[key] = []string{strconv.FormatBool(x)}
	case []string:
		q[key] = x
	default:
		panic(fmt.Sprintf("moralisapi: unsupported query value %T", v))
	}
	return q
}

// Opt sets key only when v is given: a non-zero value, or a non-nil
// pointer (whose value is sent even when zero). Empty lists are skipped.
func (q Query) Opt(key string, v any) Query {
	rv := reflect.ValueOf(v)
	switch {
	case rv.Kind() == reflect.Pointer && !rv.IsNil():
		return q.Set(key, rv.Elem().Interface())
	case rv.IsZero(), rv.Kind() == reflect.Slice && rv.Len() == 0:
		return q
	}
	return q.Set(key, v)
}

// Or returns *p, or def when p is nil (an omitted optional argument).
func Or[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// Number decodes a JSON number, a numeric string or null; Moralis mixes
// them across endpoints. Unparsable values decode as zero.
type Number float64

// UnmarshalJSON implements json.Unmarshaler.
func (n *Number) UnmarshalJSON(b []byte) error {
	f, _ := strconv.ParseFloat(unquote(b), 64)
	*n = Number(f)
	return nil
}

// Int decodes an integer that may arrive as a JSON number or string
// (e.g. lamports). Unparsable values decode as zero.
type Int int64

// UnmarshalJSON implements json.Unmarshaler.
func (n *Int) UnmarshalJSON(b []byte) error {
	s := unquote(b)
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		f, _ := strconv.ParseFloat(s, 64)
		v = int64(f)
	}
	*n = Int(v)
	return nil
}

func unquote(b []byte) string {
	return strings.Trim(strings.TrimSpace(string(b)), `"`)
}
