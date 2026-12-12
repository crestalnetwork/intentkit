package wallets

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// privyClient calls the Privy server wallet API. Requests on wallets carry
// a privy-authorization-signature made with the configured P-256
// authorization keys, which are members of each wallet's owner key quorum.
type privyClient struct {
	appID, appSecret, baseURL string
	keys                      []*ecdsa.PrivateKey
	http                      *http.Client
}

// newPrivyClient parses the comma-separated authorization keys
// ("wallet-auth:" + base64 PKCS#8). Unusable keys are skipped with a
// warning, as in Python; key material is never logged.
func newPrivyClient(appID, appSecret, baseURL, rawKeys string, hc *http.Client, log *zap.Logger) *privyClient {
	c := &privyClient{appID: appID, appSecret: appSecret, baseURL: strings.TrimRight(baseURL, "/"), http: hc}
	for _, raw := range strings.Split(cleanSecret(rawKeys), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		key, err := parsePrivyAuthKey(raw)
		if err != nil {
			log.Warn("privy authorization key ignored", zap.Error(err))
			continue
		}
		c.keys = append(c.keys, key)
	}
	return c
}

func parsePrivyAuthKey(raw string) (*ecdsa.PrivateKey, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(raw, "wallet-auth:")))
	if err != nil {
		return nil, fmt.Errorf("not base64")
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("not a PKCS#8 key")
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, fmt.Errorf("not a P-256 key")
	}
	return ec, nil
}

// publicKeys returns the authorization public keys (base64 SPKI DER), the
// form key quorums take.
func (c *privyClient) publicKeys() []string {
	out := make([]string, 0, len(c.keys))
	for _, k := range c.keys {
		der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err == nil {
			out = append(out, base64.StdEncoding.EncodeToString(der))
		}
	}
	return out
}

// authSignature signs a POST request the way Privy verifies it: ECDSA
// P-256 over the canonical JSON of {version, method, url, body, headers}.
// It returns "" without keys.
func (c *privyClient) authSignature(u string, body any) (string, error) {
	if len(c.keys) == 0 {
		return "", nil
	}
	payload, err := canonicalJSON(map[string]any{
		"version": 1,
		"method":  "POST",
		"url":     u,
		"body":    body,
		"headers": map[string]string{"privy-app-id": c.appID},
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	sigs := make([]string, 0, len(c.keys))
	for _, k := range c.keys {
		sig, err := ecdsa.SignASN1(rand.Reader, k, digest[:])
		if err != nil {
			return "", err
		}
		sigs = append(sigs, base64.StdEncoding.EncodeToString(sig))
	}
	return strings.Join(sigs, ","), nil
}

// post sends a JSON POST with basic auth; signed requests also carry the
// authorization signature.
func (c *privyClient) post(ctx context.Context, u string, body map[string]any, signed bool, timeout time.Duration, out any) error {
	headers := map[string]string{
		"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(c.appID+":"+c.appSecret)),
		"privy-app-id":  c.appID,
	}
	if signed {
		sig, err := c.authSignature(u, body)
		if err != nil {
			return err
		}
		if sig != "" {
			headers["privy-authorization-signature"] = sig
		}
	}
	raw, err := tool.Do(ctx, c.http, tool.Request{Method: http.MethodPost, URL: u, Body: body,
		Headers: headers, Timeout: timeout, MaxBytes: 1 << 20})
	if err != nil {
		var he *tool.HTTPError
		if errors.As(err, &he) {
			return xerr.New(http.StatusBadGateway, "PrivyAPIError", fmt.Sprintf("Privy API error (HTTP %d): %s", he.Status, he.Body))
		}
		return xerr.Newf(http.StatusBadGateway, "PrivyAPIError", "Privy request failed: %v", err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return xerr.Newf(http.StatusBadGateway, "PrivyAPIError", "Privy response: %v", err)
	}
	return nil
}

// createKeyQuorum creates a key quorum and returns its id.
func (c *privyClient) createKeyQuorum(ctx context.Context, userIDs, publicKeys []string, threshold int, name string) (string, error) {
	body := map[string]any{}
	if len(userIDs) > 0 {
		body["user_ids"] = userIDs
	}
	if len(publicKeys) > 0 {
		body["public_keys"] = publicKeys
	}
	if threshold > 0 {
		body["authorization_threshold"] = threshold
	}
	if name != "" {
		body["display_name"] = name
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.post(ctx, c.baseURL+"/key_quorums", body, false, 30*time.Second, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", xerr.New(http.StatusBadGateway, "PrivyAPIError", "Privy returned no key quorum id.")
	}
	return out.ID, nil
}

// privyWalletInfo is a created Privy wallet.
type privyWalletInfo struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

// createWallet creates an Ethereum server wallet owned by a key quorum.
func (c *privyClient) createWallet(ctx context.Context, ownerKeyQuorumID string) (privyWalletInfo, error) {
	body := map[string]any{"chain_type": "ethereum"}
	if ownerKeyQuorumID != "" {
		body["owner_id"] = ownerKeyQuorumID
	}
	var out privyWalletInfo
	if err := c.post(ctx, c.baseURL+"/wallets", body, true, 30*time.Second, &out); err != nil {
		return out, err
	}
	if out.ID == "" || !common.IsHexAddress(out.Address) {
		return out, xerr.New(http.StatusBadGateway, "PrivyAPIError", "Privy returned an incomplete wallet.")
	}
	out.Address = common.HexToAddress(out.Address).Hex()
	return out, nil
}

// rpc calls a wallet RPC method; out receives the "data" object.
func (c *privyClient) rpc(ctx context.Context, walletID string, body map[string]any, timeout time.Duration, out any) error {
	u := c.baseURL + "/wallets/" + url.PathEscape(walletID) + "/rpc"
	var resp struct {
		Data json.RawMessage `json:"data"`
	}
	if err := c.post(ctx, u, body, true, timeout, &resp); err != nil {
		return err
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return xerr.Newf(http.StatusBadGateway, "PrivyAPIError", "Privy response: %v", err)
	}
	return nil
}

func (c *privyClient) signature(ctx context.Context, walletID string, body map[string]any) ([]byte, error) {
	var out struct {
		Signature string `json:"signature"`
	}
	if err := c.rpc(ctx, walletID, body, 30*time.Second, &out); err != nil {
		return nil, err
	}
	return decodeSignature(out.Signature)
}

// personalSign signs an EIP-191 message (UTF-8 text, else hex bytes).
func (c *privyClient) personalSign(ctx context.Context, walletID string, msg []byte) ([]byte, error) {
	params := map[string]any{"message": string(msg), "encoding": "utf-8"}
	if !utf8.Valid(msg) {
		params = map[string]any{"message": hexutil.Encode(msg), "encoding": "hex"}
	}
	return c.signature(ctx, walletID, map[string]any{"method": "personal_sign", "params": params})
}

// signHash signs a raw hash with no prefix (secp256k1_sign).
func (c *privyClient) signHash(ctx context.Context, walletID string, h common.Hash) ([]byte, error) {
	return c.signature(ctx, walletID, map[string]any{
		"method": "secp256k1_sign", "params": map[string]any{"hash": h.Hex()},
	})
}

// signTypedData signs EIP-712 data (eth_signTypedData_v4).
func (c *privyClient) signTypedData(ctx context.Context, walletID string, data apitypes.TypedData) ([]byte, error) {
	return c.signature(ctx, walletID, map[string]any{
		"method": "eth_signTypedData_v4", "params": map[string]any{"typed_data": privyTypedData(data)},
	})
}

// privyTypedData renders typed data in Privy's shape: snake_case
// primary_type and a numeric chainId.
func privyTypedData(data apitypes.TypedData) map[string]any {
	d := data.Domain
	domain := map[string]any{}
	if d.Name != "" {
		domain["name"] = d.Name
	}
	if d.Version != "" {
		domain["version"] = d.Version
	}
	if d.ChainId != nil {
		domain["chainId"] = json.Number((*big.Int)(d.ChainId).String())
	}
	if d.VerifyingContract != "" {
		domain["verifyingContract"] = d.VerifyingContract
	}
	if d.Salt != "" {
		domain["salt"] = d.Salt
	}
	return map[string]any{
		"domain":       domain,
		"types":        data.Types,
		"message":      data.Message,
		"primary_type": data.PrimaryType,
	}
}

// sendTransaction sends a transaction from the wallet; Privy fills nonce,
// gas and fees.
func (c *privyClient) sendTransaction(ctx context.Context, walletID string, chainID int64, tx TxRequest) (common.Hash, error) {
	var out struct {
		Hash string `json:"hash"`
	}
	err := c.rpc(ctx, walletID, map[string]any{
		"method": "eth_sendTransaction",
		"caip2":  fmt.Sprintf("eip155:%d", chainID),
		"params": map[string]any{"transaction": map[string]any{
			"to": tx.To.Hex(), "value": hexutil.EncodeBig(tx.value()), "data": hexutil.Encode(tx.Data),
		}},
	}, 60*time.Second, &out)
	if err != nil {
		return common.Hash{}, err
	}
	b, err := hexutil.Decode(out.Hash)
	if err != nil || len(b) != common.HashLength {
		return common.Hash{}, xerr.New(http.StatusBadGateway, "PrivyAPIError", "Privy returned no transaction hash.")
	}
	return common.BytesToHash(b), nil
}

// canonicalJSON serializes v per RFC 8785 as the Python canonicalize_json
// does: sorted keys, no whitespace, minimal string escaping. Numbers keep
// their literal form.
func canonicalJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writeCanonical(&buf, x)
	return buf.Bytes(), nil
}

func writeCanonical(buf *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(x.String())
	case string:
		writeCanonicalString(buf, x)
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCanonical(buf, e)
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCanonicalString(buf, k)
			buf.WriteByte(':')
			writeCanonical(buf, x[k])
		}
		buf.WriteByte('}')
	}
}

func writeCanonicalString(buf *bytes.Buffer, s string) {
	const hexDigits = "0123456789abcdef"
	buf.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			if r < 0x20 {
				buf.WriteString(`\u00`)
				buf.WriteByte(hexDigits[r>>4])
				buf.WriteByte(hexDigits[r&0xf])
			} else {
				buf.WriteRune(r)
			}
		}
	}
	buf.WriteByte('"')
}

// privyPayload is the wallet_data of privy and safe wallets (the Python
// shapes; safe wallets add the Safe and its deployment).
type privyPayload struct {
	PrivyWalletID      string `json:"privy_wallet_id"`
	PrivyWalletAddress string `json:"privy_wallet_address"`
	SmartWalletAddress string `json:"smart_wallet_address,omitempty"`
	OwnerKeyQuorumID   string `json:"owner_key_quorum_id,omitempty"`
	NetworkID          string `json:"network_id,omitempty"`
	Provider           string `json:"provider,omitempty"`
	Status             string `json:"status,omitempty"`
	ChainID            int64  `json:"chain_id,omitempty"`
	SaltNonce          uint64 `json:"salt_nonce,omitempty"`
	// DeploymentInfo is written as safeDeployment and never read back, so
	// rows written by other versions always decode.
	DeploymentInfo any `json:"deployment_info,omitempty"`
}

func (m *Manager) privyPayload(w *models.TeamWallet) (privyPayload, error) {
	if m.privy == nil {
		return privyPayload{}, errPrivyNotConfigured
	}
	var p privyPayload
	ok, err := w.DecodeWalletData(&p)
	if err != nil {
		return p, invalidData(w)
	}
	if !ok || p.PrivyWalletID == "" || !common.IsHexAddress(p.PrivyWalletAddress) {
		return p, notInitialized("PrivyWallet", w)
	}
	return p, nil
}

// privyWallet is a Privy server wallet (an EOA) used directly.
type privyWallet struct {
	base
	walletID string
}

func (m *Manager) openPrivy(b base, w *models.TeamWallet) (Wallet, error) {
	p, err := m.privyPayload(w)
	if err != nil {
		return nil, err
	}
	b.addr = common.HexToAddress(p.PrivyWalletAddress)
	return &privyWallet{base: b, walletID: p.PrivyWalletID}, nil
}

func (w *privyWallet) SendTransaction(ctx context.Context, tx TxRequest) (common.Hash, error) {
	return w.m.privy.sendTransaction(ctx, w.walletID, w.net.ChainID, tx)
}

func (w *privyWallet) SignHash(ctx context.Context, h common.Hash) ([]byte, error) {
	return w.m.privy.signHash(ctx, w.walletID, h)
}

func (w *privyWallet) SignMessage(ctx context.Context, msg []byte) ([]byte, error) {
	return w.m.privy.personalSign(ctx, w.walletID, msg)
}

func (w *privyWallet) SignTypedData(ctx context.Context, data apitypes.TypedData) ([]byte, error) {
	return w.m.privy.signTypedData(ctx, w.walletID, withDomainType(data))
}
