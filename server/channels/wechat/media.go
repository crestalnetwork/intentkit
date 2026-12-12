package wechat

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/channels"
)

// cdnBase is WeChat's media CDN.
const cdnBase = "https://novac2c.cdn.weixin.qq.com/c2c"

// downloadURL is the CDN URL of inbound media: iLink sends the encrypted
// query parameter alone, to be wrapped as the CDN expects.
func (s *Service) downloadURL(m cdnMedia) string {
	if m.EncryptQueryParam == "" {
		return m.URL
	}
	base := m.URL
	if base == "" {
		base = s.cdn + "/download"
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + url.Values{"encrypted_query_param": {m.EncryptQueryParam}}.Encode()
}

// fetchMedia downloads and decrypts an inbound media item. An image may
// arrive unencrypted (it sniffs as an image); everything else must decrypt,
// AES with valid PKCS7 padding being the integrity check (voice and files
// do not sniff reliably).
func (s *Service) fetchMedia(ctx context.Context, mi mediaItem, image bool) ([]byte, string, error) {
	m := mi.Media
	if mi.AESKeyHex != "" {
		m.AESKey = mi.AESKeyHex
	}
	if m.URL == "" {
		m.URL = mi.URL
	}
	u := s.downloadURL(m)
	if u == "" {
		return nil, "", errors.New("media has no download URL")
	}
	data, err := channels.Download(ctx, s.env.Guarded, u)
	if err != nil {
		return nil, "", err
	}
	if mt := http.DetectContentType(data); image && strings.HasPrefix(mt, "image/") {
		return data, mt, nil
	}
	if m.AESKey == "" {
		return nil, "", errors.New("encrypted media without a key")
	}
	key, err := decodeKey(m.AESKey)
	if err != nil {
		return nil, "", err
	}
	if data, err = ecbDecrypt(key, data); err != nil {
		return nil, "", err
	}
	mt := http.DetectContentType(data)
	if image && !strings.HasPrefix(mt, "image/") {
		return nil, "", fmt.Errorf("decrypted image is %s", mt)
	}
	return data, mt, nil
}

// decodeKey reads an AES key as base64 of its hex (what we send),
// base64 of the raw bytes, or plain hex.
func decodeKey(encoded string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(encoded); err == nil {
		if len(b) == 32 {
			if k, err := hex.DecodeString(string(b)); err == nil {
				return k, nil
			}
		}
		if len(b) == 16 {
			return b, nil
		}
	}
	if k, err := hex.DecodeString(encoded); err == nil && len(k) == 16 {
		return k, nil
	}
	return nil, fmt.Errorf("unrecognized AES key format (length %d)", len(encoded))
}

// ecbEncrypt is AES-128-ECB with PKCS7 padding, the CDN's scheme. It
// encrypts in place: data is consumed.
func ecbEncrypt(key, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	n := aes.BlockSize - len(data)%aes.BlockSize
	out := append(data, bytes.Repeat([]byte{byte(n)}, n)...)
	for i := 0; i < len(out); i += aes.BlockSize {
		block.Encrypt(out[i:i+aes.BlockSize], out[i:i+aes.BlockSize])
	}
	return out, nil
}

// ecbDecrypt reverses ecbEncrypt, in place.
func ecbDecrypt(key, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ciphertext length %d is not a multiple of the block size", len(data))
	}
	for i := 0; i < len(data); i += aes.BlockSize {
		block.Decrypt(data[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
	}
	n := int(data[len(data)-1])
	if n < 1 || n > aes.BlockSize {
		return nil, errors.New("invalid PKCS7 padding")
	}
	for _, b := range data[len(data)-n:] {
		if int(b) != n {
			return nil, errors.New("invalid PKCS7 padding")
		}
	}
	return data[:len(data)-n], nil
}

// upload encrypts data with a fresh key and stores it on the CDN for the
// user, returning the reference sendmessage takes and the ciphertext size.
// It encrypts in place: data is consumed.
func (s *Service) upload(ctx context.Context, c *client, data []byte, mediaType int, to string) (cdnMedia, int, error) {
	var key, fileKey [16]byte
	_, _ = rand.Read(key[:])
	_, _ = rand.Read(fileKey[:])
	keyHex, fileKeyHex := hex.EncodeToString(key[:]), hex.EncodeToString(fileKey[:])
	sum, size := md5.Sum(data), len(data)
	enc, err := ecbEncrypt(key[:], data)
	if err != nil {
		return cdnMedia{}, 0, err
	}
	param, err := c.uploadURL(ctx, map[string]any{
		"filekey": fileKeyHex, "media_type": mediaType, "to_user_id": to, "rawsize": size,
		"rawfilemd5": hex.EncodeToString(sum[:]), "filesize": len(enc), "no_need_thumb": true, "aeskey": keyHex,
	})
	if err != nil {
		return cdnMedia{}, 0, err
	}
	u := s.cdn + "/upload?" + url.Values{"encrypted_query_param": {param}, "filekey": {fileKeyHex}}.Encode()
	var dl string
	// The file key is random per upload, so a retried POST is safe.
	for attempt := 0; ; attempt++ {
		dl, err = s.putCDN(ctx, u, enc)
		var ce *cdnError
		if err == nil || attempt == 2 || ctx.Err() != nil || (errors.As(err, &ce) && !ce.retryable()) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(500<<attempt) * time.Millisecond):
		}
	}
	if err != nil {
		return cdnMedia{}, 0, err
	}
	// sendmessage takes the key as base64 of its hex.
	return cdnMedia{EncryptQueryParam: dl, AESKey: base64.StdEncoding.EncodeToString([]byte(keyHex)), EncryptType: 1}, len(enc), nil
}

// cdnError is an upload the CDN refused.
type cdnError struct{ status int }

func (e *cdnError) Error() string { return fmt.Sprintf("WeChat CDN upload: HTTP %d", e.status) }

func (e *cdnError) retryable() bool {
	return e.status >= 500 || e.status == http.StatusTooManyRequests
}

// putCDN posts the ciphertext and returns the download parameter (a
// header, or the body).
func (s *Service) putCDN(ctx context.Context, u string, body []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, channels.MediaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.env.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("WeChat CDN upload: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", &cdnError{status: resp.StatusCode}
	}
	if p := resp.Header.Get("X-Encrypted-Param"); p != "" {
		return p, nil
	}
	var out struct {
		EncryptQueryParam string `json:"encrypt_query_param"`
	}
	if json.Unmarshal(data, &out) == nil && out.EncryptQueryParam != "" {
		return out.EncryptQueryParam, nil
	}
	return "", errors.New("WeChat CDN upload: no download parameter")
}
