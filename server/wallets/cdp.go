package wallets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"time"

	cdpauth "github.com/coinbase/cdp-sdk/go/auth"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// cdpBaseURL is the CDP platform API. The official Go SDK's generated
// client spans tens of thousands of lines for hundreds of operations; the
// wallet layer needs three, so it calls them directly and borrows only the
// SDK's auth package for the request JWTs.
const cdpBaseURL = "https://api.cdp.coinbase.com/platform"

// cdpClient calls the CDP server wallet (v2 EVM accounts) API.
type cdpClient struct {
	keyID, keySecret, walletSecret string
	baseURL                        string
	http                           *http.Client
}

// post sends an account request. Besides the API key JWT it carries the
// wallet auth JWT, which signs a hash of the body.
func (c *cdpClient) post(ctx context.Context, path string, body map[string]any, out any) error {
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return err
	}
	token, err := cdpauth.GenerateJWT(cdpauth.JwtOptions{
		KeyID: c.keyID, KeySecret: c.keySecret,
		RequestMethod: http.MethodPost, RequestHost: u.Host, RequestPath: u.Path,
	})
	if err != nil {
		return xerr.New(http.StatusInternalServerError, "CdpNotConfigured", "CDP API key is invalid.")
	}
	if c.walletSecret == "" {
		return xerr.New(http.StatusInternalServerError, "CdpNotConfigured", "CDP wallet secret is not configured.")
	}
	walletToken, err := cdpauth.GenerateWalletJWT(cdpauth.WalletJwtOptions{
		WalletSecret: c.walletSecret, RequestMethod: http.MethodPost,
		RequestHost: u.Host, RequestPath: u.Path, RequestData: body,
	})
	if err != nil {
		return xerr.New(http.StatusInternalServerError, "CdpNotConfigured", "CDP wallet secret is invalid.")
	}
	raw, err := tool.Do(ctx, c.http, tool.Request{
		Method: http.MethodPost, URL: u.String(), Body: body, Timeout: 60 * time.Second, MaxBytes: 1 << 20,
		Headers: map[string]string{"Authorization": "Bearer " + token, "X-Wallet-Auth": walletToken},
	})
	if err != nil {
		var he *tool.HTTPError
		if errors.As(err, &he) {
			var e struct {
				ErrorMessage string `json:"errorMessage"`
			}
			msg := he.Body
			if json.Unmarshal([]byte(he.Body), &e) == nil && e.ErrorMessage != "" {
				msg = e.ErrorMessage
			}
			return xerr.New(http.StatusBadGateway, "CdpAPIError", fmt.Sprintf("CDP API error (HTTP %d): %s", he.Status, msg))
		}
		return xerr.Newf(http.StatusBadGateway, "CdpAPIError", "CDP request failed: %v", err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return xerr.Newf(http.StatusBadGateway, "CdpAPIError", "CDP response: %v", err)
	}
	return nil
}

// createAccount creates a server account named name.
func (c *cdpClient) createAccount(ctx context.Context, name string) (common.Address, error) {
	var out struct {
		Address string `json:"address"`
	}
	if err := c.post(ctx, "/v2/evm/accounts", map[string]any{"name": name}, &out); err != nil {
		return common.Address{}, err
	}
	if !common.IsHexAddress(out.Address) {
		return common.Address{}, xerr.New(http.StatusBadGateway, "CdpAPIError", "CDP returned no account address.")
	}
	return common.HexToAddress(out.Address), nil
}

// sendTransaction signs and broadcasts an unsigned EIP-1559 transaction;
// CDP fills in the nonce, gas and fees left at zero.
func (c *cdpClient) sendTransaction(ctx context.Context, from common.Address, network string, unsigned []byte) (common.Hash, error) {
	var out struct {
		TransactionHash string `json:"transactionHash"`
	}
	body := map[string]any{"transaction": hexutil.Encode(unsigned), "network": network}
	if err := c.post(ctx, "/v2/evm/accounts/"+from.Hex()+"/send/transaction", body, &out); err != nil {
		return common.Hash{}, err
	}
	b, err := hexutil.Decode(out.TransactionHash)
	if err != nil || len(b) != common.HashLength {
		return common.Hash{}, xerr.New(http.StatusBadGateway, "CdpAPIError", "CDP returned no transaction hash.")
	}
	return common.BytesToHash(b), nil
}

// signHash signs a raw hash with the account.
func (c *cdpClient) signHash(ctx context.Context, from common.Address, h common.Hash) ([]byte, error) {
	var out struct {
		Signature string `json:"signature"`
	}
	if err := c.post(ctx, "/v2/evm/accounts/"+from.Hex()+"/sign", map[string]any{"hash": h.Hex()}, &out); err != nil {
		return nil, err
	}
	return decodeSignature(out.Signature)
}

// unsignedCDPTx serializes the transaction CDP signs: type 2 with only
// chain, recipient, value and data set (as the Python SDK's
// TransactionRequestEIP1559).
func unsignedCDPTx(chainID int64, tx TxRequest) ([]byte, error) {
	to := tx.To
	return types.NewTx(&types.DynamicFeeTx{
		ChainID: big.NewInt(chainID), To: &to, Value: tx.value(), Data: tx.Data, Gas: tx.Gas,
	}).MarshalBinary()
}

// cdpWallet is a CDP server account.
type cdpWallet struct {
	base
}

func (m *Manager) openCDP(b base, w *models.TeamWallet) (Wallet, error) {
	if m.cdp == nil {
		return nil, errCDPNotConfigured
	}
	if !common.IsHexAddress(w.Address()) {
		return nil, xerr.New(http.StatusBadRequest, "CdpWalletNotInitialized", fmt.Sprintf("CDP wallet %s has no address.", w.ID))
	}
	b.addr = common.HexToAddress(w.Address())
	return &cdpWallet{base: b}, nil
}

func (w *cdpWallet) SendTransaction(ctx context.Context, tx TxRequest) (common.Hash, error) {
	if w.net.CDPName == "" {
		return common.Hash{}, xerr.New(http.StatusBadRequest, "BadNetworkID",
			fmt.Sprintf("Network %s is not supported by CDP.", w.net.ID))
	}
	raw, err := unsignedCDPTx(w.net.ChainID, tx)
	if err != nil {
		return common.Hash{}, err
	}
	return w.m.cdp.sendTransaction(ctx, w.addr, w.net.CDPName, raw)
}

func (w *cdpWallet) SignHash(ctx context.Context, h common.Hash) ([]byte, error) {
	return w.m.cdp.signHash(ctx, w.addr, h)
}

// SignMessage and SignTypedData hash locally and sign the hash, as the
// Python SDK's local account does for typed data; for messages this gives
// the same signature as CDP's message endpoint for any byte string.

func (w *cdpWallet) SignMessage(ctx context.Context, msg []byte) ([]byte, error) {
	return signMessageHash(ctx, w, msg)
}

func (w *cdpWallet) SignTypedData(ctx context.Context, data apitypes.TypedData) ([]byte, error) {
	return signTypedDataHash(ctx, w, data)
}
