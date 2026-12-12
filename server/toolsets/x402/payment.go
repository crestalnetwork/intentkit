package x402

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	x402 "github.com/x402-foundation/x402/go/v2"
	x402http "github.com/x402-foundation/x402/go/v2/http"
	"github.com/x402-foundation/x402/go/v2/mechanisms/evm"
	exactclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	exactv1client "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/v1/client"
	evmv1 "github.com/x402-foundation/x402/go/v2/mechanisms/evm/v1"
	"github.com/x402-foundation/x402/go/v2/types"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

// signer adapts a team wallet to the x402 EVM signer. Payments are signed
// by the signer EOA: for Safe wallets that is the Privy owner, which the
// Safe prefunds (see payment.prefund).
type signer struct{ w wallets.Wallet }

func (s signer) Address() string { return s.w.SignerAddress().Hex() }

func (s signer) SignTypedData(ctx context.Context, domain evm.TypedDataDomain, fields map[string][]evm.TypedDataField,
	primaryType string, message map[string]any,
) ([]byte, error) {
	td := apitypes.TypedData{
		Types:       make(apitypes.Types, len(fields)),
		PrimaryType: primaryType,
		Domain: apitypes.TypedDataDomain{Name: domain.Name, Version: domain.Version,
			VerifyingContract: domain.VerifyingContract},
		Message: jsonSafe(message).(map[string]any),
	}
	if domain.ChainID != nil {
		td.Domain.ChainId = (*math.HexOrDecimal256)(domain.ChainID)
	}
	for name, fs := range fields {
		ts := make([]apitypes.Type, len(fs))
		for i, f := range fs {
			ts[i] = apitypes.Type{Name: f.Name, Type: f.Type}
		}
		td.Types[name] = ts
	}
	return s.w.SignTypedData(ctx, td)
}

// jsonSafe converts typed-data message values to the JSON forms every
// signer accepts (Privy signs the message as JSON): integers as decimal
// strings, bytes as 0x hex.
func jsonSafe(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = jsonSafe(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = jsonSafe(x)
		}
		return out
	case *big.Int:
		return v.String()
	case []byte:
		return hexutil.Encode(v)
	case [32]byte:
		return hexutil.Encode(v[:])
	case common.Hash:
		return v.Hex()
	case common.Address:
		return v.Hex()
	case int:
		return fmt.Sprint(v)
	case int64:
		return fmt.Sprint(v)
	case uint64:
		return fmt.Sprint(v)
	}
	return v
}

// payment is the state of one paid request: the tool call, the wallet and
// what the payment hooks observed.
type payment struct {
	toolName string
	args     httpArgs
	maxValue *int64 // nil: uncapped (x402_http_request)
	w        wallets.Wallet
	log      *zap.Logger

	// Set by the hooks.
	selected    x402.PaymentRequirementsView
	description string
	// overMax is the cheapest offer the max_value policy rejected.
	overMax *big.Int
}

// client wraps base with x402 payment handling for this payment. Spend
// controls are off: the SDK's defaults ($1 per payment, its own asset
// allowlist) would override max_value, the cap the agent chose; without a
// max_value (x402_http_request) payments stay uncapped by design.
func (p *payment) client(base *http.Client) *http.Client {
	c := x402.Newx402Client(x402.WithSpendControlsDisabled())
	s := signer{p.w}
	c.Register("eip155:*", exactclient.NewExactEvmScheme(s, nil))
	v1 := exactv1client.NewExactEvmSchemeV1(s)
	for _, n := range evmv1.Networks {
		c.RegisterV1(x402.Network(n), v1)
	}
	if p.maxValue != nil {
		c.RegisterPolicy(p.maxPolicy)
	}
	c.OnBeforePaymentCreation(p.beforePayment)
	c.OnAfterPaymentCreation(p.afterPayment)
	return x402http.WrapHTTPClientWithPayment(base, x402http.Newx402HTTPClient(c))
}

// maxPolicy keeps the offers whose amount is within max_value.
func (p *payment) maxPolicy(reqs []x402.PaymentRequirementsView) []x402.PaymentRequirementsView {
	maxValue := big.NewInt(*p.maxValue)
	var kept []x402.PaymentRequirementsView
	for _, r := range reqs {
		amount, ok := new(big.Int).SetString(r.GetAmount(), 10)
		if ok && amount.Cmp(maxValue) <= 0 {
			kept = append(kept, r)
		} else if ok && (p.overMax == nil || amount.Cmp(p.overMax) < 0) {
			p.overMax = amount
		}
	}
	return kept
}

// prefundError marks a failure to move funds from a Safe to its signer.
type prefundError struct{ err error }

func (e *prefundError) Error() string { return e.err.Error() }
func (e *prefundError) Unwrap() error { return e.err }

func (p *payment) beforePayment(hc x402.PaymentCreationContext) (*x402.BeforePaymentCreationHookResult, error) {
	p.selected = hc.SelectedRequirements
	if r, ok := hc.SelectedRequirements.(types.PaymentRequirementsV1); ok {
		p.description = r.Description
	}
	// A wallet whose funds sit apart from its signer (a Safe) must fund
	// the signer first: payments are signed authorizations.
	if p.w.Address() != p.w.SignerAddress() {
		if err := p.prefund(hc.Ctx, hc.SelectedRequirements); err != nil {
			return nil, &prefundError{err}
		}
	}
	return nil, nil
}

func (p *payment) afterPayment(pc x402.PaymentCreatedContext) error {
	if pl, ok := pc.Payload.(types.PaymentPayload); ok && pl.Resource != nil && pl.Resource.Description != "" {
		p.description = pl.Resource.Description
	}
	return nil
}

// prefund tops up the Safe owner (the payment signer) from the Safe with
// what the selected offer costs beyond the owner's balance. The transfer
// goes through the Safe's spending limit when one is configured.
func (p *payment) prefund(ctx context.Context, req x402.PaymentRequirementsView) error {
	amount, ok := new(big.Int).SetString(req.GetAmount(), 10)
	if !ok {
		return fmt.Errorf("payment amount must be a valid integer, got %q", req.GetAmount())
	}
	if amount.Sign() <= 0 {
		return nil
	}
	if !common.IsHexAddress(req.GetAsset()) {
		return errors.New("payment requirement missing asset address")
	}
	// Funds only move on the wallet's own network; an offer on another
	// chain is paid (or refused) from the owner's balance there.
	if id, ok := chainID(req.GetNetwork()); ok && id != p.w.Network().ChainID {
		return nil
	}
	token, owner := common.HexToAddress(req.GetAsset()), p.w.SignerAddress()
	bal, err := wallets.ERC20Balance(ctx, p.w.Client(), token, owner)
	if err != nil {
		return err
	}
	if bal.Cmp(amount) >= 0 {
		return nil
	}
	missing := new(big.Int).Sub(amount, bal)
	p.log.Info("funding Safe owner for x402 payment",
		zap.Stringer("required", amount), zap.Stringer("balance", bal), zap.Stringer("transfer", missing))
	h, err := wallets.ERC20Transfer(ctx, p.w, token, owner, missing)
	if err != nil {
		return err
	}
	_, err = p.w.WaitForReceipt(ctx, h)
	return err
}

// chainID returns the chain of an x402 network id: CAIP-2 ("eip155:8453")
// or a v1 name ("base").
func chainID(network string) (int64, bool) {
	if id, err := evm.GetEvmChainId(network); err == nil && id.IsInt64() {
		return id.Int64(), true
	}
	if id, ok := evmv1.NetworkChainIDs[network]; ok {
		return id.Int64(), true
	}
	return 0, false
}

// normalizeNetwork maps CAIP-2 ids of known chains to IntentKit network ids
// ("eip155:8453" -> "base-mainnet"); others are returned as given.
func normalizeNetwork(network string) string {
	key := strings.ToLower(strings.TrimSpace(network))
	if key == "eip155:43114" {
		return "avalanche-mainnet"
	}
	if strings.HasPrefix(key, "eip155:") {
		if id, ok := chainID(key); ok {
			if n, ok := wallets.NetworkByChainID(id); ok {
				return n.ID
			}
		}
	}
	return network
}

// timeoutTransport bounds each round trip (not the whole paid exchange,
// which also signs and may prefund) by a timeout, like the per-operation
// timeouts of the Python client.
type timeoutTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (t timeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), t.timeout)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// cancelBody releases the round trip's timeout when the body is closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// paymentError renders a failed paid request for the model.
func (p *payment) paymentError(err error) error {
	var pe *prefundError
	if errors.As(err, &pe) {
		return p.prefundMessage(pe.err)
	}
	var xe *x402.PaymentError
	if errors.As(err, &xe) && p.selected == nil && p.overMax != nil {
		return fmt.Errorf("payment amount %s exceeds max_value %d", p.overMax, *p.maxValue)
	}
	if isTimeout(err) {
		return p.args.requestError(err)
	}
	return fmt.Errorf("x402 request to %s failed: %w", p.args.URL, unwrapURL(err))
}

// prefundMessage renders a Safe prefund failure. A relayer out of gas is
// logged at error level for the operators (Python sent a Slack alert).
func (p *payment) prefundMessage(err error) error {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "insufficient funds for gas"):
		p.log.Error("x402 paymaster gas shortage: Safe wallet prefund failed", zap.String("tool", p.toolName),
			zap.String("method", p.args.Method), zap.String("url", p.args.URL), zap.Error(err))
		return errors.New("safe wallet prefund is temporarily unavailable. Please try again later")
	case strings.Contains(msg, "not confirmed yet"):
		return errors.New("safe wallet prefund transaction was not confirmed before timeout. " +
			"The funding transaction may still be pending on-chain; please check the wallet status and try again")
	}
	return fmt.Errorf("safe wallet prefund failed: %w", err)
}
