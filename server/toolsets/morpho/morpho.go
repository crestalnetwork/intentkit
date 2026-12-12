// Package morpho deposits into and withdraws from MetaMorpho vaults, and
// supplies collateral, borrows and repays on Morpho Blue markets with a
// team wallet.
//
// The network follows the wallet: action tools run on the network of the
// wallet they name.
package morpho

import (
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed morpho.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:  "morpho",
		Title: "Morpho",
		Description: "Morpho protocol actions for vaults (deposit/withdraw) and Morpho Blue markets " +
			"(collateral, borrow, repay)",
		Tags:     []string{"DeFi"},
		Wallet:   true,
		Icon:     "morpho.svg",
		IconData: icon,
		Tools: []*tool.Tool{
			deposit, withdraw, getVaultData, supplyCollateral, withdrawCollateral, borrow, repay, getPosition,
		},
	})
}

// supportedNetworks are the networks the tools run on.
var supportedNetworks = []string{"base-mainnet", "base-sepolia"}

// morphoBlue is the Morpho Blue singleton (same address on every chain).
var morphoBlue = common.HexToAddress("0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb")

func checkNetwork(id string) error {
	if !slices.Contains(supportedNetworks, id) {
		return fmt.Errorf("network %s is not supported by Morpho. Supported networks: %s",
			id, strings.Join(supportedNetworks, ", "))
	}
	return nil
}

// marketParamsTuple is the MarketParams struct in ABI JSON.
const marketParamsTuple = `{"name":"marketParams","type":"tuple","components":[` +
	`{"name":"loanToken","type":"address"},{"name":"collateralToken","type":"address"},` +
	`{"name":"oracle","type":"address"},{"name":"irm","type":"address"},{"name":"lltv","type":"uint256"}]}`

// blueABI covers the Morpho Blue functions the tools call.
var blueABI = wallets.MustABI(`[
{"type":"function","name":"idToMarketParams","stateMutability":"view","inputs":[{"name":"id","type":"bytes32"}],"outputs":[{"name":"loanToken","type":"address"},{"name":"collateralToken","type":"address"},{"name":"oracle","type":"address"},{"name":"irm","type":"address"},{"name":"lltv","type":"uint256"}]},
{"type":"function","name":"position","stateMutability":"view","inputs":[{"name":"id","type":"bytes32"},{"name":"user","type":"address"}],"outputs":[{"name":"supplyShares","type":"uint256"},{"name":"borrowShares","type":"uint128"},{"name":"collateral","type":"uint128"}]},
{"type":"function","name":"market","stateMutability":"view","inputs":[{"name":"id","type":"bytes32"}],"outputs":[{"name":"totalSupplyAssets","type":"uint128"},{"name":"totalSupplyShares","type":"uint128"},{"name":"totalBorrowAssets","type":"uint128"},{"name":"totalBorrowShares","type":"uint128"},{"name":"lastUpdate","type":"uint128"},{"name":"fee","type":"uint128"}]},
{"type":"function","name":"supplyCollateral","stateMutability":"nonpayable","inputs":[` + marketParamsTuple + `,{"name":"assets","type":"uint256"},{"name":"onBehalf","type":"address"},{"name":"data","type":"bytes"}],"outputs":[]},
{"type":"function","name":"withdrawCollateral","stateMutability":"nonpayable","inputs":[` + marketParamsTuple + `,{"name":"assets","type":"uint256"},{"name":"onBehalf","type":"address"},{"name":"receiver","type":"address"}],"outputs":[]},
{"type":"function","name":"borrow","stateMutability":"nonpayable","inputs":[` + marketParamsTuple + `,{"name":"assets","type":"uint256"},{"name":"shares","type":"uint256"},{"name":"onBehalf","type":"address"},{"name":"receiver","type":"address"}],"outputs":[{"name":"assetsBorrowed","type":"uint256"},{"name":"sharesBorrowed","type":"uint256"}]},
{"type":"function","name":"repay","stateMutability":"nonpayable","inputs":[` + marketParamsTuple + `,{"name":"assets","type":"uint256"},{"name":"shares","type":"uint256"},{"name":"onBehalf","type":"address"},{"name":"data","type":"bytes"}],"outputs":[{"name":"assetsRepaid","type":"uint256"},{"name":"sharesRepaid","type":"uint256"}]}
]`)

// vaultABI covers the MetaMorpho (ERC-4626) vault functions the tools call.
var vaultABI = wallets.MustABI(`[
{"type":"function","name":"deposit","stateMutability":"nonpayable","inputs":[{"name":"assets","type":"uint256"},{"name":"receiver","type":"address"}],"outputs":[{"name":"shares","type":"uint256"}]},
{"type":"function","name":"withdraw","stateMutability":"nonpayable","inputs":[{"name":"assets","type":"uint256"},{"name":"receiver","type":"address"},{"name":"owner","type":"address"}],"outputs":[{"name":"shares","type":"uint256"}]},
{"type":"function","name":"totalAssets","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"asset","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"address"}]},
{"type":"function","name":"convertToAssets","stateMutability":"view","inputs":[{"name":"shares","type":"uint256"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"totalSupply","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"balanceOf","stateMutability":"view","inputs":[{"name":"account","type":"address"}],"outputs":[{"name":"","type":"uint256"}]}
]`)

// marketParams is Morpho Blue's MarketParams; field names follow the ABI
// components so it packs as the tuple.
type marketParams struct {
	LoanToken       common.Address
	CollateralToken common.Address
	Oracle          common.Address
	Irm             common.Address
	Lltv            *big.Int
}

// parseMarketID decodes a bytes32 market id.
func parseMarketID(s string) ([32]byte, error) {
	s = strings.TrimSpace(s)
	b, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X"))
	if err != nil || len(b) != 32 {
		return [32]byte{}, errors.New("market_id must be a 32-byte hex string (bytes32)")
	}
	return [32]byte(b), nil
}

// unpackMarketParams converts idToMarketParams outputs; a zero loan token
// means the market does not exist.
func unpackMarketParams(out []any, marketID string) (marketParams, error) {
	p := marketParams{
		LoanToken:       out[0].(common.Address),
		CollateralToken: out[1].(common.Address),
		Oracle:          out[2].(common.Address),
		Irm:             out[3].(common.Address),
		Lltv:            out[4].(*big.Int),
	}
	if p.LoanToken == (common.Address{}) {
		return p, fmt.Errorf("market %s does not exist on Morpho Blue", marketID)
	}
	return p, nil
}
