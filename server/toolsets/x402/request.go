package x402

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// Request limits.
const (
	defaultTimeout = 30 * time.Second
	maxTimeout     = 5 * time.Minute
	// maxContentLength caps the response content shown to the model.
	maxContentLength = 1000
	// maxBodyRead caps the body read for a v1 402 challenge.
	maxBodyRead = 1 << 20
)

// queryValue is a query parameter value. The model may send it as a JSON
// string, number or boolean.
type queryValue string

func (v *queryValue) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*v = queryValue(s)
		return nil
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		return err
	}
	switch x := x.(type) {
	case nil:
		*v = ""
	case bool:
		*v = queryValue(strconv.FormatBool(x))
	case float64:
		*v = queryValue(string(bytes.TrimSpace(b)))
	default:
		return fmt.Errorf("query parameter must be a string, number or boolean, got %s", b)
	}
	return nil
}

// httpArgs are the request arguments shared by the x402 tools, and the
// input of x402_check_price.
type httpArgs struct {
	Method  string                `json:"method" description:"HTTP method (GET or POST)."`
	URL     string                `json:"url" description:"Absolute URL (must include scheme and host)."`
	Headers map[string]string     `json:"headers,omitempty" description:"Optional request headers."`
	Params  map[string]queryValue `json:"params,omitempty" description:"Optional query parameters."`
	Data    any                   `json:"data,omitempty" description:"Optional body (dict as JSON, str as raw). POST only."`
	Timeout float64               `json:"timeout,omitempty" description:"Timeout in seconds."`
}

// timeout is the per-request timeout: Python's default 30 seconds, capped.
func (a httpArgs) timeout() time.Duration {
	if a.Timeout <= 0 {
		return defaultTimeout
	}
	return min(time.Duration(a.Timeout*float64(time.Second)), maxTimeout)
}

// method is the normalized HTTP method.
func (a httpArgs) method() string { return strings.ToUpper(strings.TrimSpace(a.Method)) }

// newRequest validates the arguments and builds the request. extra headers
// (the idempotency key) are added after the caller's.
func (a httpArgs) newRequest(ctx context.Context, extra map[string]string) (*http.Request, error) {
	method := a.method()
	if method != http.MethodGet && method != http.MethodPost {
		return nil, fmt.Errorf("unsupported HTTP method '%s'. Only GET and POST are allowed", a.Method)
	}
	u, err := url.Parse(strings.TrimSpace(a.URL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("URL must include scheme and host (absolute URL)")
	}
	if len(a.Params) > 0 {
		q := u.Query()
		for k, v := range a.Params {
			q.Add(k, string(v))
		}
		u.RawQuery = q.Encode()
	}
	var body io.Reader
	contentType := ""
	if a.Data != nil {
		if method != http.MethodPost {
			return nil, errors.New("request body is only supported for POST requests")
		}
		if s, ok := a.Data.(string); ok {
			body = strings.NewReader(s)
		} else {
			b, err := json.Marshal(a.Data)
			if err != nil {
				return nil, fmt.Errorf("encode request body: %w", err)
			}
			body, contentType = bytes.NewReader(b), "application/json"
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for k, v := range a.Headers {
		req.Header.Set(k, v)
	}
	if contentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	return req, nil
}

// requestError renders a failed request for the model.
func (a httpArgs) requestError(err error) error {
	if isTimeout(err) {
		return fmt.Errorf("request to %s timed out after %s", a.URL, a.timeout())
	}
	return fmt.Errorf("failed to connect to %s - %w", a.URL, unwrapURL(err))
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}

// unwrapURL drops the "Get \"url\": " prefix of client errors.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// readBody reads up to limit bytes of a response body.
func readBody(resp *http.Response, limit int64) (string, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return string(b), err
}

// truncate cuts content to maxContentLength bytes on a rune boundary.
func truncate(s string) string {
	if len(s) <= maxContentLength {
		return s
	}
	return tool.Truncate(s, maxContentLength) + " [truncated]"
}

// statusText renders a status code with its reason phrase.
func statusText(code int) string {
	if phrase := http.StatusText(code); phrase != "" {
		return fmt.Sprintf("%d %s", code, phrase)
	}
	switch code / 100 {
	case 1:
		return fmt.Sprintf("%d Informational", code)
	case 2:
		return fmt.Sprintf("%d Success", code)
	case 3:
		return fmt.Sprintf("%d Redirect", code)
	case 4:
		return fmt.Sprintf("%d Client Error", code)
	case 5:
		return fmt.Sprintf("%d Server Error", code)
	}
	return strconv.Itoa(code)
}

// headerBytes decodes a base64 header value (x402 headers carry JSON);
// nil when it does not decode.
func headerBytes(v string) []byte {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	// Padding is optional.
	b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(v, "="))
	if err != nil {
		return nil
	}
	return b
}

// decodeHeaderJSON decodes a base64 JSON object header value.
func decodeHeaderJSON(v string) map[string]any {
	b := headerBytes(v)
	if b == nil {
		return nil
	}
	// Numbers stay exact: amounts are base units beyond float64 precision.
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil {
		return nil
	}
	return m
}

// paymentResponse decodes the settlement header of a paid response (v2
// PAYMENT-RESPONSE or v1 X-PAYMENT-RESPONSE).
func paymentResponse(h http.Header) map[string]any {
	for _, k := range []string{"Payment-Response", "X-Payment-Response"} {
		if v := h.Get(k); v != "" {
			return decodeHeaderJSON(v)
		}
	}
	return nil
}

// formatResponse renders a response for the model: status, the settlement
// chain and transaction when paid, and the truncated content.
func formatResponse(status int, settled map[string]any, body string) string {
	lines := []string{"Status: " + statusText(status)}
	if network := str(settled["network"]); network != "" {
		lines = append(lines, "Chain: "+network)
	}
	if tx := firstStr(settled, "transaction", "txHash"); tx != "" {
		lines = append(lines, "TxHash: "+tx)
	}
	lines = append(lines, "Content: "+truncate(body))
	return strings.Join(lines, "\n")
}

// str renders a JSON scalar as a string ("" for nil and non-scalars).
func str(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

// firstStr returns the first non-empty string value among keys.
func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := str(m[k]); s != "" {
			return s
		}
	}
	return ""
}
