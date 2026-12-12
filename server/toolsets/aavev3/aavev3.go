// Package aavev3 supplies, withdraws, borrows and repays on the Aave V3
// lending protocol with a team wallet, and reads market and account data.
//
// The network follows the wallet: action tools run on the network of the
// wallet they name.
package aavev3

import (
	_ "embed"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed aave_v3.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:  "aave_v3",
		Title: "Aave V3",
		Description: "Aave V3 lending protocol: supply, borrow, repay, and manage collateral positions " +
			"across multiple EVM chains",
		Tags:     []string{"DeFi"},
		Wallet:   true,
		Icon:     "aave_v3.svg",
		IconData: icon,
		Tools: []*tool.Tool{
			getUserAccountData, getReserveData, supply, withdraw, borrow, repay, setCollateral,
		},
	})
}

// deployment is the Aave V3 market of one network.
type deployment struct {
	pool         common.Address
	dataProvider common.Address
}

// supportedNetworks lists the networks with an Aave V3 market, in the order
// error messages name them.
var supportedNetworks = []string{
	"ethereum-mainnet", "polygon-mainnet", "arbitrum-mainnet", "optimism-mainnet", "base-mainnet", "bnb-mainnet",
}

var deployments = func() map[string]deployment {
	l2 := deployment{
		pool:         common.HexToAddress("0x794a61358D6845594F94dc1DB02A252b5b4814aD"),
		dataProvider: common.HexToAddress("0x243Aa95cAC2a25651eda86e80bEe66114413c43b"),
	}
	return map[string]deployment{
		"ethereum-mainnet": {
			pool:         common.HexToAddress("0x87870Bca3F3fD6335C3F4ce8392D69350B4fA4E2"),
			dataProvider: common.HexToAddress("0x0a16f2FCC0D44FaE41cc54e079281D84A363bECD"),
		},
		"polygon-mainnet":  l2,
		"arbitrum-mainnet": l2,
		"optimism-mainnet": l2,
		"base-mainnet": {
			pool:         common.HexToAddress("0xA238Dd80C259a72e81d7e4664a9801593F98d1c5"),
			dataProvider: common.HexToAddress("0x0F43731EB8d45A581f4a36DD74F5f358bc90C73A"),
		},
		"bnb-mainnet": {
			pool:         common.HexToAddress("0x6807dc923806fE8Fd134338EABCA509979a7e0cB"),
			dataProvider: common.HexToAddress("0xc90Df74A7c16245c5F5C5870327Ceb38Fe5d5328"),
		},
	}
}()

func deploymentOf(networkID string) (deployment, error) {
	d, ok := deployments[networkID]
	if !ok {
		return deployment{}, fmt.Errorf("network %s is not supported by Aave V3. Supported networks: %s",
			networkID, strings.Join(supportedNetworks, ", "))
	}
	return d, nil
}

// poolABI covers the Pool functions the tools call.
var poolABI = wallets.MustABI(`[
{"type":"function","name":"supply","stateMutability":"nonpayable","inputs":[{"name":"asset","type":"address"},{"name":"amount","type":"uint256"},{"name":"onBehalfOf","type":"address"},{"name":"referralCode","type":"uint16"}],"outputs":[]},
{"type":"function","name":"withdraw","stateMutability":"nonpayable","inputs":[{"name":"asset","type":"address"},{"name":"amount","type":"uint256"},{"name":"to","type":"address"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"borrow","stateMutability":"nonpayable","inputs":[{"name":"asset","type":"address"},{"name":"amount","type":"uint256"},{"name":"interestRateMode","type":"uint256"},{"name":"referralCode","type":"uint16"},{"name":"onBehalfOf","type":"address"}],"outputs":[]},
{"type":"function","name":"repay","stateMutability":"nonpayable","inputs":[{"name":"asset","type":"address"},{"name":"amount","type":"uint256"},{"name":"interestRateMode","type":"uint256"},{"name":"onBehalfOf","type":"address"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"setUserUseReserveAsCollateral","stateMutability":"nonpayable","inputs":[{"name":"asset","type":"address"},{"name":"useAsCollateral","type":"bool"}],"outputs":[]},
{"type":"function","name":"getUserAccountData","stateMutability":"view","inputs":[{"name":"user","type":"address"}],"outputs":[{"name":"totalCollateralBase","type":"uint256"},{"name":"totalDebtBase","type":"uint256"},{"name":"availableBorrowsBase","type":"uint256"},{"name":"currentLiquidationThreshold","type":"uint256"},{"name":"ltv","type":"uint256"},{"name":"healthFactor","type":"uint256"}]}
]`)

// dataProviderABI covers the Pool Data Provider functions the tools call.
var dataProviderABI = wallets.MustABI(`[
{"type":"function","name":"getReserveData","stateMutability":"view","inputs":[{"name":"asset","type":"address"}],"outputs":[{"name":"unbacked","type":"uint256"},{"name":"accruedToTreasuryScaled","type":"uint256"},{"name":"totalAToken","type":"uint256"},{"name":"totalStableDebt","type":"uint256"},{"name":"totalVariableDebt","type":"uint256"},{"name":"liquidityRate","type":"uint256"},{"name":"variableBorrowRate","type":"uint256"},{"name":"stableBorrowRate","type":"uint256"},{"name":"averageStableBorrowRate","type":"uint256"},{"name":"liquidityIndex","type":"uint256"},{"name":"variableBorrowIndex","type":"uint256"},{"name":"lastUpdateTimestamp","type":"uint40"}]},
{"type":"function","name":"getReserveConfigurationData","stateMutability":"view","inputs":[{"name":"asset","type":"address"}],"outputs":[{"name":"decimals","type":"uint256"},{"name":"ltv","type":"uint256"},{"name":"liquidationThreshold","type":"uint256"},{"name":"liquidationBonus","type":"uint256"},{"name":"reserveFactor","type":"uint256"},{"name":"usageAsCollateralEnabled","type":"bool"},{"name":"borrowingEnabled","type":"bool"},{"name":"stableBorrowRateEnabled","type":"bool"},{"name":"isActive","type":"bool"},{"name":"isFrozen","type":"bool"}]}
]`)

// fixed renders raw / 10^scale with places decimals, rounding half to even
// like Python's Decimal formatting.
func fixed(raw *big.Int, scale, places int32) string {
	return decimal.NewFromBigInt(raw, -scale).StringFixedBank(places)
}

// bps renders basis points as a percentage ("82.50%").
func bps(raw *big.Int) string { return fixed(raw, 2, 2) + "%" }

// ray renders a RAY rate (27 decimals) as a percentage.
func ray(raw *big.Int) string { return fixed(raw, 25, 2) + "%" }

// usd renders an Aave base currency value (USD, 8 decimals) as "$1,234.56".
func usd(raw *big.Int) string {
	whole, frac, _ := strings.Cut(fixed(raw, 8, 2), ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return "$" + b.String() + "." + frac
}

// healthFactor renders the health factor (18 decimals); the maximum value
// means no debt.
func healthFactor(raw *big.Int) string {
	if raw.Cmp(abi.MaxUint256) == 0 {
		return "∞ (no borrows)"
	}
	return fixed(raw, 18, 4)
}
