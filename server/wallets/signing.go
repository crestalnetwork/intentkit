package wallets

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"
)

// MessageHash returns the EIP-191 personal message hash of msg.
func MessageHash(msg []byte) common.Hash { return common.BytesToHash(accounts.TextHash(msg)) }

// TypedDataHash returns the EIP-712 signing hash of data. A missing
// EIP712Domain type is derived from the domain fields that are set.
func TypedDataHash(data apitypes.TypedData) (common.Hash, error) {
	h, _, err := apitypes.TypedDataAndHash(withDomainType(data))
	if err != nil {
		return common.Hash{}, fmt.Errorf("typed data: %w", err)
	}
	return common.BytesToHash(h), nil
}

// withDomainType returns data with an EIP712Domain type, leaving the
// caller's maps untouched.
func withDomainType(data apitypes.TypedData) apitypes.TypedData {
	if _, ok := data.Types["EIP712Domain"]; ok {
		return data
	}
	d := data.Domain
	var fields []apitypes.Type
	if d.Name != "" {
		fields = append(fields, apitypes.Type{Name: "name", Type: "string"})
	}
	if d.Version != "" {
		fields = append(fields, apitypes.Type{Name: "version", Type: "string"})
	}
	if d.ChainId != nil {
		fields = append(fields, apitypes.Type{Name: "chainId", Type: "uint256"})
	}
	if d.VerifyingContract != "" {
		fields = append(fields, apitypes.Type{Name: "verifyingContract", Type: "address"})
	}
	if d.Salt != "" {
		fields = append(fields, apitypes.Type{Name: "salt", Type: "bytes32"})
	}
	types := make(apitypes.Types, len(data.Types)+1)
	for k, v := range data.Types {
		types[k] = v
	}
	types["EIP712Domain"] = fields
	data.Types = types
	return data
}

// signLocal signs hash with a local key; v is 27 or 28.
func signLocal(key *ecdsa.PrivateKey, h common.Hash) ([]byte, error) {
	sig, err := crypto.Sign(h[:], key)
	if err != nil {
		return nil, err
	}
	sig[64] += 27
	return sig, nil
}

// decodeSignature parses a hex signature from a signing API and normalizes
// v to 27/28 (some signers return 0/1; Safe and ecrecover want 27/28).
func decodeSignature(s string) ([]byte, error) {
	sig, err := hexutil.Decode(s)
	if err != nil {
		return nil, fmt.Errorf("invalid signature from signer: %w", err)
	}
	if len(sig) != 65 {
		return nil, fmt.Errorf("invalid signature from signer (%d bytes)", len(sig))
	}
	if sig[64] < 27 {
		sig[64] += 27
	}
	return sig, nil
}

// parsePrivateKey parses a hex secp256k1 key with or without 0x.
func parsePrivateKey(s string) (*ecdsa.PrivateKey, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0x"), "0X")
	return crypto.HexToECDSA(s)
}

// cleanSecret strips whitespace and surrounding quotes from a secret read
// from the environment. config.normalize does this only for the keys it
// lists, which do not include the wallet ones.
func cleanSecret(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == s[len(s)-1] && (s[0] == '"' || s[0] == '\'') {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

// sendLocal builds, signs and broadcasts a transaction from a local key.
// Gas and fees are looked up concurrently, before the nonce lock is taken,
// so the lock is held only for signing and broadcasting.
func (m *Manager) sendLocal(ctx context.Context, n *Network, c Client, key *ecdsa.PrivateKey, req TxRequest) (common.Hash, error) {
	from := crypto.PubkeyToAddress(key.PublicKey)
	value := req.value()
	gas, estErr := req.Gas, error(nil)
	estimated := make(chan struct{})
	if gas == 0 {
		go func() {
			defer close(estimated)
			to := req.To
			gas, estErr = c.EstimateGas(ctx, ethereum.CallMsg{From: from, To: &to, Value: value, Data: req.Data})
			if estErr == nil && gas > 21000 {
				// Contract calls: estimates can fall short (63/64 rule, refunds).
				gas = gas * 6 / 5
			}
		}()
	} else {
		close(estimated)
	}
	fees, err := suggestFees(ctx, c)
	<-estimated
	if estErr != nil {
		if isRevert(estErr) {
			return common.Hash{}, xerr.Join(http.StatusBadRequest, "TransactionFailed",
				"transaction would revert: "+estErr.Error(), ErrReverted, estErr)
		}
		return common.Hash{}, xerr.Join(http.StatusBadRequest, "TransactionFailed", "gas estimation failed: "+estErr.Error(), estErr)
	}
	if err != nil {
		return common.Hash{}, err
	}
	signer := types.LatestSignerForChainID(n.ChainIDBig())
	var hash common.Hash
	err = m.nonce.send(ctx, n.ID, from, c, func(nonce uint64) error {
		tx, err := types.SignTx(fees.tx(n.ChainIDBig(), nonce, req.To, value, gas, req.Data), signer, key)
		if err != nil {
			return err
		}
		if err := c.SendTransaction(ctx, tx); err != nil {
			return err
		}
		hash = tx.Hash()
		return nil
	})
	if err != nil {
		if _, ok := xerr.As(err); ok {
			return common.Hash{}, err
		}
		return common.Hash{}, xerr.Join(http.StatusBadGateway, "TransactionFailed", "failed to send transaction: "+err.Error(), err)
	}
	return hash, nil
}

// isRevert reports an execution revert: JSON-RPC error code 3, or the
// message nodes use when they omit the code.
func isRevert(err error) bool {
	var re rpc.Error
	if errors.As(err, &re) && re.ErrorCode() == 3 {
		return true
	}
	return strings.Contains(err.Error(), "execution reverted")
}

// fees is either an EIP-1559 fee pair or a legacy gas price.
type fees struct {
	tip, feeCap, gasPrice *big.Int
}

// suggestFees prices a transaction: EIP-1559 with a max fee of twice the
// base fee plus the suggested tip, or the legacy gas price on chains
// without a base fee.
func suggestFees(ctx context.Context, c Client) (fees, error) {
	head, err := c.HeaderByNumber(ctx, nil)
	if err != nil {
		return fees{}, fmt.Errorf("latest block: %w", err)
	}
	if head.BaseFee != nil {
		tip, err := c.SuggestGasTipCap(ctx)
		if err != nil {
			// The Python client's fallback: 10% of the base fee.
			tip = new(big.Int).Div(head.BaseFee, big.NewInt(10))
		}
		feeCap := new(big.Int).Add(new(big.Int).Mul(head.BaseFee, big.NewInt(2)), tip)
		return fees{tip: tip, feeCap: feeCap}, nil
	}
	price, err := c.SuggestGasPrice(ctx)
	if err != nil {
		return fees{}, fmt.Errorf("gas price: %w", err)
	}
	return fees{gasPrice: price}, nil
}

func (f fees) tx(chainID *big.Int, nonce uint64, to common.Address, value *big.Int, gas uint64, data []byte) *types.Transaction {
	if f.gasPrice != nil {
		return types.NewTx(&types.LegacyTx{Nonce: nonce, GasPrice: f.gasPrice, Gas: gas, To: &to, Value: value, Data: data})
	}
	return types.NewTx(&types.DynamicFeeTx{ChainID: chainID, Nonce: nonce, GasTipCap: f.tip, GasFeeCap: f.feeCap,
		Gas: gas, To: &to, Value: value, Data: data})
}

// Receipt polling.
const (
	receiptTimeout = 2 * time.Minute
	receiptPoll    = time.Second
)

// waitReceipt polls for a receipt until mined or two minutes pass.
func waitReceipt(ctx context.Context, c Client, h common.Hash) (*types.Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, receiptTimeout)
	defer cancel()
	var lastErr error
	for {
		r, err := c.TransactionReceipt(ctx, h)
		if err == nil {
			if r.Status != types.ReceiptStatusSuccessful {
				return r, fmt.Errorf("%w: %s", ErrReverted, h.Hex())
			}
			return r, nil
		}
		if !errors.Is(err, ethereum.NotFound) {
			lastErr = err
		}
		if err := sleepCtx(ctx, receiptPoll); err != nil {
			if lastErr != nil {
				err = lastErr
			}
			return nil, fmt.Errorf("transaction %s not confirmed yet: %w", h.Hex(), err)
		}
	}
}
