package dex

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Transact sends a call from the wallet and waits for it to be mined.
// Failures read "<what> failed: <cause>"; a revert's cause names the hash.
func Transact(ctx context.Context, w wallets.Wallet, to common.Address, value *big.Int, data []byte, what string) (common.Hash, *types.Receipt, error) {
	h, err := w.SendTransaction(ctx, wallets.TxRequest{To: to, Value: value, Data: data})
	if err != nil {
		return h, nil, fmt.Errorf("%s failed: %w", what, err)
	}
	r, err := w.WaitForReceipt(ctx, h)
	if err != nil {
		return h, r, fmt.Errorf("%s failed: %w", what, err)
	}
	return h, r, nil
}

// wrapNative deposits amount of the native token into its wrapped token.
func wrapNative(ctx context.Context, w wallets.Wallet, wrapped common.Address, amount *big.Int) error {
	_, _, err := Transact(ctx, w, wrapped, amount, Pack(wethABI, "deposit"), "wrap native token")
	return err
}

// transferTopic is the ERC-20/ERC-721 Transfer event.
var transferTopic = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

// mintedTokenID returns the id of the NFT a receipt minted at nft, nil
// when it minted none. ERC-721 Transfer logs index the token id, so they
// have four topics, unlike ERC-20 ones.
func mintedTokenID(r *types.Receipt, nft common.Address) *big.Int {
	for _, l := range r.Logs {
		if l.Address == nft && len(l.Topics) == 4 && l.Topics[0] == transferTopic && l.Topics[1] == (common.Hash{}) {
			return l.Topics[3].Big()
		}
	}
	return nil
}

// isRevert reports an execution revert from an eth_call.
func isRevert(err error) bool {
	var re rpc.Error
	if errors.As(err, &re) && re.ErrorCode() == 3 {
		return true
	}
	return strings.Contains(err.Error(), "execution reverted")
}
