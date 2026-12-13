package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/textutil"
	"github.com/redis/go-redis/v9"
)

// maxResponseBytes caps a JSON response read by a tool.
const maxResponseBytes = 10 << 20

// HTTPError is a non-2xx response from an upstream API.
type HTTPError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("upstream returned HTTP %d: %s", e.Status, e.Body)
}

// ToolErrorCode identifies the upstream status without exporting response bodies.
func (e *HTTPError) ToolErrorCode() string { return fmt.Sprintf("http_%d", e.Status) }

// retryAfter parses delay-seconds and HTTP dates. Only the caller knows
// whether repeating the operation is safe.
func retryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(raw); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

// Request describes an outbound API call.
type Request struct {
	Method  string
	URL     string
	Query   url.Values
	Headers map[string]string
	// Body is JSON-encoded when not nil.
	Body any
	// Timeout overrides the default 30 seconds.
	Timeout time.Duration
	// MaxBytes overrides the 10 MB response cap.
	MaxBytes int64
}

// DoJSON performs req with the shared client of the call's scope and
// decodes a JSON response into out (skipped when out is nil). Non-2xx
// responses return *HTTPError with a truncated body.
func DoJSON(ctx context.Context, req Request, out any) error {
	s := ScopeFrom(ctx)
	return DoJSONWith(ctx, s.Env.HTTP, req, out)
}

// DoJSONWith is DoJSON with an explicit client (e.g. Env.Guarded for
// user-supplied URLs).
func DoJSONWith(ctx context.Context, client *http.Client, req Request, out any) error {
	body, err := Do(ctx, client, req)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode upstream response: %w", err)
	}
	return nil
}

// Do performs req and returns the response body of a 2xx response.
func Do(ctx context.Context, client *http.Client, req Request) ([]byte, error) {
	timeout := req.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	u := req.URL
	if len(req.Query) > 0 {
		sep := "?"
		if bytes.ContainsRune([]byte(u), '?') {
			sep = "&"
		}
		u += sep + req.Query.Encode()
	}
	var body io.Reader
	if req.Body != nil {
		b, err := json.Marshal(req.Body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if req.Body != nil {
		hreq.Header.Set("Content-Type", "application/json")
	}
	hreq.Header.Set("Accept", "application/json")
	for k, v := range req.Headers {
		hreq.Header.Set(k, v)
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return nil, RedactURL(err)
	}
	defer func() { _ = resp.Body.Close() }()
	limit := req.MaxBytes
	if limit <= 0 {
		limit = maxResponseBytes
	}
	failed := resp.StatusCode < 200 || resp.StatusCode > 299
	if failed {
		// An oversized error page must not hide the status or Retry-After.
		limit = min(limit, 500)
	}
	// Sized from the declared length, a large body is not regrown and
	// copied while it is read.
	buf := bytes.NewBuffer(make([]byte, 0, min(max(resp.ContentLength, 0), limit)+bytes.MinRead))
	if _, err := buf.ReadFrom(io.LimitReader(resp.Body, limit+1)); err != nil {
		return nil, RedactURL(err)
	}
	data := buf.Bytes()
	if failed {
		return nil, &HTTPError{
			Status:     resp.StatusCode,
			Body:       Truncate(string(data), int(limit)),
			RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("upstream response is larger than %d bytes", limit)
	}
	return data, nil
}

// RedactURL drops the query string from transport errors: API keys and
// signatures often travel there and errors reach the model and the logs.
func RedactURL(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	if u, perr := url.Parse(ue.URL); perr == nil && u.RawQuery != "" {
		u.RawQuery = "REDACTED"
		return &url.Error{Op: ue.Op, URL: u.String(), Err: ue.Err}
	}
	return err
}

// Truncate cuts s to at most n bytes on a rune boundary, adding "...".
func Truncate(s string, n int) string {
	if cut, ok := textutil.Cut(s, n); ok {
		return cut + "..."
	}
	return s
}

// ErrRateLimited is returned when a tool call exceeds its rate limit.
type ErrRateLimited struct {
	Limit  int
	Window time.Duration
}

func (e ErrRateLimited) Error() string {
	return fmt.Sprintf("rate limit exceeded: at most %d calls per %s, please try again later", e.Limit, e.Window)
}

// RateLimit enforces a fixed-window limit shared by all instances. key
// should name the tool and, for per-user limits, the user (see UserKey).
// Without Redis the limit is not enforced.
func RateLimit(ctx context.Context, key string, limit int, window time.Duration) error {
	s := ScopeFrom(ctx)
	if s.Env.Redis == nil {
		return nil
	}
	return rateLimit(ctx, s.Env.Redis, key, limit, window)
}

func rateLimit(ctx context.Context, rdb *redis.Client, key string, limit int, window time.Duration) error {
	bucket := time.Now().UnixNano() / int64(window)
	k := fmt.Sprintf("intentkit:ratelimit:%s:%d", key, bucket)
	pipe := rdb.TxPipeline()
	incr := pipe.Incr(ctx, k)
	pipe.Expire(ctx, k, window)
	if _, err := pipe.Exec(ctx); err != nil {
		// Fail open: a Redis hiccup must not break tools.
		return nil
	}
	if incr.Val() > int64(limit) {
		return ErrRateLimited{Limit: limit, Window: window}
	}
	return nil
}

// UserKey scopes a rate-limit key to the calling user (or agent when the
// run has no user).
func UserKey(ctx context.Context, name string) string {
	s := ScopeFrom(ctx)
	who := s.UserID
	if who == "" {
		who = s.Agent.ID
	}
	return name + ":" + who
}
