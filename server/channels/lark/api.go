package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// app is the one ISV (store) app all tenants install. Its token chain
// starts from the app_ticket Lark pushes to the event webhook about hourly:
// app_ticket → app_access_token → a tenant_access_token per tenant. Lark
// delivers the ticket to one instance, so the chain lives in the shared
// cache for every instance to use.
type app struct {
	id, secret, base string
	http             *http.Client
	cache            *channels.Cache
	flight           singleflight.Group
}

// apiError is a call the open platform refused.
type apiError struct {
	Path string
	Code int
	Msg  string
}

func (e *apiError) Error() string { return fmt.Sprintf("lark %s: code=%d %s", e.Path, e.Code, e.Msg) }

// tokenInvalid reports a refusal over a missing or stale access token.
func (e *apiError) tokenInvalid() bool {
	switch e.Code {
	case 99991661, 99991663, 99991664, 99991671:
		return true
	}
	return false
}

// codeBadTicket: the app_ticket was rejected (Lark rotated it).
const codeBadTicket = 10012

const callTimeout = 30 * time.Second

func (a *app) key(name string) string { return "lark:" + a.id + ":" + name }

// saveTicket stores the app_ticket Lark pushed (valid 12 hours).
func (a *app) saveTicket(ctx context.Context, ticket string) {
	a.cache.Set(ctx, a.key("ticket"), ticket, 12*time.Hour)
}

func (a *app) hasTicket(ctx context.Context) bool { return a.cache.Get(ctx, a.key("ticket")) != "" }

// errNoTicket: Lark has not pushed an app_ticket yet (a resend was asked).
var errNoTicket = errors.New("lark app_ticket not received yet; asked Lark to resend it")

// resendTicket asks Lark to push a fresh app_ticket to the webhook.
func (a *app) resendTicket(ctx context.Context) error {
	return a.post(ctx, "/open-apis/auth/v3/app_ticket/resend", "", map[string]string{"app_id": a.id, "app_secret": a.secret}, nil)
}

// token returns the cached token name, fetching it (once per instance at
// a time) when missing; fetch returns the token and its lifetime. The
// fetch outlives a canceled caller, who shares it with others.
func (a *app) token(ctx context.Context, name string, fetch func(ctx context.Context) (string, int, error)) (string, error) {
	if t := a.cache.Get(ctx, a.key(name)); t != "" {
		return t, nil
	}
	v, err, _ := a.flight.Do(name, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
		defer cancel()
		t, expire, err := fetch(ctx)
		if err != nil {
			return "", err
		}
		// Refresh five minutes before it expires.
		a.cache.Set(ctx, a.key(name), t, max(time.Duration(expire)*time.Second-5*time.Minute, time.Minute))
		return t, nil
	})
	return v.(string), err
}

// askTicket asks Lark for a fresh app_ticket, at most once a minute
// across instances.
func (a *app) askTicket(ctx context.Context) error {
	if !a.cache.Once(ctx, a.key("resend"), time.Minute) {
		return nil
	}
	return a.resendTicket(ctx)
}

// noTicket is errNoTicket after asking for one.
func (a *app) noTicket(ctx context.Context) error {
	if err := a.askTicket(ctx); err != nil {
		return fmt.Errorf("%w (resend: %v)", errNoTicket, err)
	}
	return errNoTicket
}

// appToken returns the app_access_token.
func (a *app) appToken(ctx context.Context) (string, error) {
	return a.token(ctx, "app_token", func(ctx context.Context) (string, int, error) {
		ticket := a.cache.Get(ctx, a.key("ticket"))
		if ticket == "" {
			return "", 0, a.noTicket(ctx)
		}
		var out struct {
			AppAccessToken string `json:"app_access_token"`
			Expire         int    `json:"expire"`
		}
		err := a.post(ctx, "/open-apis/auth/v3/app_access_token", "",
			map[string]string{"app_id": a.id, "app_secret": a.secret, "app_ticket": ticket}, &out)
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == codeBadTicket {
			a.cache.Del(ctx, a.key("ticket"))
			return "", 0, a.noTicket(ctx)
		}
		return out.AppAccessToken, out.Expire, err
	})
}

// tenantToken returns a tenant's tenant_access_token.
func (a *app) tenantToken(ctx context.Context, tenant string) (string, error) {
	return a.token(ctx, "tenant:"+tenant, func(ctx context.Context) (string, int, error) {
		appToken, err := a.appToken(ctx)
		if err != nil {
			return "", 0, err
		}
		var out struct {
			TenantAccessToken string `json:"tenant_access_token"`
			Expire            int    `json:"expire"`
		}
		err = a.post(ctx, "/open-apis/auth/v3/tenant_access_token", "",
			map[string]string{"app_access_token": appToken, "tenant_key": tenant}, &out)
		var ae *apiError
		if errors.As(err, &ae) && ae.tokenInvalid() {
			a.cache.Del(ctx, a.key("app_token"))
		}
		return out.TenantAccessToken, out.Expire, err
	})
}

// request is one open platform round trip.
type request struct {
	method, path, token, contentType string
	body                             []byte
	timeout                          time.Duration
	limit                            int64
}

// raw performs r and returns the response body, refusing a JSON error
// reply (code non-zero) as an *apiError. Downloads answer the file itself.
func (a *app) raw(ctx context.Context, r request) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.method, a.base+r.path, bytes.NewReader(r.body))
	if err != nil {
		return nil, err
	}
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lark %s: %w", r.path, tool.RedactURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > r.limit {
		return nil, fmt.Errorf("lark %s: reply larger than %d MB", r.path, r.limit>>20)
	}
	data, err := channels.ReadLimited(resp.Body, resp.ContentLength, r.limit)
	if err != nil {
		return nil, fmt.Errorf("lark %s: %w", r.path, err)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || resp.StatusCode != http.StatusOK {
		var head struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if json.Unmarshal(data, &head) == nil && head.Code != 0 {
			return nil, &apiError{Path: r.path, Code: head.Code, Msg: head.Msg}
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("lark %s: HTTP %d", r.path, resp.StatusCode)
		}
	}
	return data, nil
}

// call performs r and decodes the reply into out (nil to ignore it): the
// token endpoints answer at the top level, the others under data.
func (a *app) call(ctx context.Context, r request, out any) error {
	data, err := a.raw(ctx, r)
	if err != nil || out == nil {
		return err
	}
	var head struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return fmt.Errorf("lark %s: decode reply: %w", r.path, err)
	}
	if len(head.Data) > 0 && string(head.Data) != "null" {
		data = head.Data
	}
	return json.Unmarshal(data, out)
}

// post sends a JSON call with the bearer token (none for the token
// endpoints).
func (a *app) post(ctx context.Context, path, token string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return a.call(ctx, request{method: http.MethodPost, path: path, token: token,
		contentType: "application/json; charset=utf-8", body: b, timeout: callTimeout, limit: 8 << 20}, out)
}

// asTenant makes calls as the tenant, refreshing its token once when Lark
// reports it stale.
func (a *app) asTenant(ctx context.Context, tenant string, call func(token string) error) error {
	for attempt := 0; ; attempt++ {
		token, err := a.tenantToken(ctx, tenant)
		if err != nil {
			return err
		}
		err = call(token)
		var ae *apiError
		if attempt == 1 || !errors.As(err, &ae) || !ae.tokenInvalid() {
			return err
		}
		a.cache.Del(ctx, a.key("tenant:"+tenant))
	}
}

// send posts a message of msgType to a chat; content is the type's JSON.
func (a *app) send(ctx context.Context, tenant, chatID, msgType string, content any) error {
	c, err := json.Marshal(content)
	if err != nil {
		return err
	}
	return a.asTenant(ctx, tenant, func(token string) error {
		return a.post(ctx, "/open-apis/im/v1/messages?receive_id_type=chat_id", token,
			map[string]string{"receive_id": chatID, "msg_type": msgType, "content": string(c)}, nil)
	})
}

// upload is a multipart upload of an image or a file read from r, built
// once (the only copy of the file) and reused if the token is refreshed.
// It returns the key field of the reply.
func (a *app) upload(ctx context.Context, tenant, path string, fields map[string]string, fileField, fileName string, r io.Reader, keyField string) (string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			return "", err
		}
	}
	fw, err := w.CreateFormFile(fileField, fileName)
	if err != nil {
		return "", err
	}
	if n, err := io.Copy(fw, io.LimitReader(r, channels.MaxMedia+1)); err != nil {
		return "", err
	} else if n > channels.MaxMedia {
		return "", fmt.Errorf("file larger than %d MB", channels.MaxMedia>>20)
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	var out map[string]string
	err = a.asTenant(ctx, tenant, func(token string) error {
		return a.call(ctx, request{method: http.MethodPost, path: path, token: token, contentType: w.FormDataContentType(),
			body: buf.Bytes(), timeout: channels.MediaTimeout, limit: 1 << 20}, &out)
	})
	if err != nil {
		return "", err
	}
	if out[keyField] == "" {
		return "", fmt.Errorf("lark %s: no %s", path, keyField)
	}
	return out[keyField], nil
}

func (a *app) uploadImage(ctx context.Context, tenant string, r io.Reader) (string, error) {
	return a.upload(ctx, tenant, "/open-apis/im/v1/images", map[string]string{"image_type": "message"},
		"image", "image", r, "image_key")
}

// uploadFile uploads a file of fileType (stream, or mp4 for inline video).
func (a *app) uploadFile(ctx context.Context, tenant, fileType, name string, r io.Reader) (string, error) {
	return a.upload(ctx, tenant, "/open-apis/im/v1/files", map[string]string{"file_type": fileType, "file_name": name},
		"file", name, r, "file_key")
}

// resource downloads a file a user sent (kind image or file; voice and
// video are files).
func (a *app) resource(ctx context.Context, tenant, messageID, key, kind string) ([]byte, error) {
	var data []byte
	err := a.asTenant(ctx, tenant, func(token string) error {
		var err error
		data, err = a.raw(ctx, request{method: http.MethodGet, token: token, timeout: channels.MediaTimeout, limit: channels.MaxMedia,
			path: "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/resources/" + url.PathEscape(key) + "?type=" + kind})
		return err
	})
	return data, err
}

// exchangeCode turns an install's OAuth code into the installing tenant.
func (a *app) exchangeCode(ctx context.Context, code string) (string, error) {
	token, err := a.appToken(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		TenantKey string `json:"tenant_key"`
	}
	if err := a.post(ctx, "/open-apis/authen/v1/access_token", token,
		map[string]string{"grant_type": "authorization_code", "code": code}, &out); err != nil {
		return "", err
	}
	if out.TenantKey == "" {
		return "", errors.New("lark code exchange returned no tenant_key")
	}
	return out.TenantKey, nil
}
