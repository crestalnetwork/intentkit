package wallets

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"

	"github.com/crestalnetwork/intentkit/server/models"
)

// nativePayload is the wallet_data of a native wallet. The key is hex
// without 0x, as the Python service writes it; both forms are read.
type nativePayload struct {
	Address    string `json:"address"`
	PrivateKey string `json:"private_key"`
	NetworkID  string `json:"network_id"`
}

// newNativePayload generates a fresh key pair.
func newNativePayload(networkID string) (nativePayload, error) {
	key, err := crypto.GenerateKey()
	if err != nil {
		return nativePayload{}, err
	}
	return nativePayload{
		Address:    crypto.PubkeyToAddress(key.PublicKey).Hex(),
		PrivateKey: hex.EncodeToString(crypto.FromECDSA(key)),
		NetworkID:  networkID,
	}, nil
}

// nativeWallet signs with a private key kept in the wallet row.
type nativeWallet struct {
	base
	key *ecdsa.PrivateKey
}

func openNative(b base, w *models.TeamWallet) (Wallet, error) {
	var p nativePayload
	ok, err := w.DecodeWalletData(&p)
	if err != nil {
		return nil, invalidData(w)
	}
	if !ok || p.PrivateKey == "" {
		return nil, notInitialized("NativeWallet", w)
	}
	key, err := parsePrivateKey(p.PrivateKey)
	if err != nil {
		return nil, xerr.New(http.StatusInternalServerError, "NativeWalletInvalid",
			fmt.Sprintf("Wallet %s has an invalid key.", w.ID))
	}
	b.addr = crypto.PubkeyToAddress(key.PublicKey)
	if !strings.EqualFold(b.addr.Hex(), w.Address()) {
		return nil, xerr.New(http.StatusInternalServerError, "NativeWalletInvalid",
			fmt.Sprintf("Wallet %s key does not match its address.", w.ID))
	}
	return &nativeWallet{base: b, key: key}, nil
}

func (w *nativeWallet) SendTransaction(ctx context.Context, tx TxRequest) (common.Hash, error) {
	return w.m.sendLocal(ctx, w.net, w.client, w.key, tx)
}

func (w *nativeWallet) SignHash(_ context.Context, h common.Hash) ([]byte, error) {
	return signLocal(w.key, h)
}

func (w *nativeWallet) SignMessage(ctx context.Context, msg []byte) ([]byte, error) {
	return signMessageHash(ctx, w, msg)
}

func (w *nativeWallet) SignTypedData(ctx context.Context, data apitypes.TypedData) ([]byte, error) {
	return signTypedDataHash(ctx, w, data)
}
