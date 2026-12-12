package aavev3

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// noReferral is the Aave referral code the tools pass.
const noReferral = uint16(0)

// reserve resolves the Aave market of the wallet's network and the token.
func reserve(ctx context.Context, w wallets.Wallet, tokenAddress string) (deployment, common.Address, lending.Token, error) {
	dep, err := deploymentOf(w.Network().ID)
	if err != nil {
		return deployment{}, common.Address{}, lending.Token{}, err
	}
	token, err := wallets.ParseAddress(tokenAddress)
	if err != nil {
		return deployment{}, common.Address{}, lending.Token{}, err
	}
	info, err := lending.TokenInfo(ctx, w.Client(), w.Network().ChainID, token)
	return dep, token, info, err
}

// rateMode validates an interest rate mode; zero means variable.
func rateMode(mode int) (*big.Int, string, error) {
	switch mode {
	case 1:
		return big.NewInt(1), "stable", nil
	case 0, 2:
		return big.NewInt(2), "variable", nil
	}
	return nil, "", errors.New("interest_rate_mode must be 1 (stable) or 2 (variable)")
}

type supplyInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress  string `json:"token_address" description:"ERC20 token contract address to supply"`
	Amount        string `json:"amount" description:"Amount in human-readable units (e.g. '100' for 100 USDC)"`
}

func (in supplyInput) Wallet() string { return in.WalletAddress }

var supply = lending.SigningTool(tool.Spec{
	Name:  "aave_v3_supply",
	Title: "Supply",
	Description: "Supply (deposit) tokens into Aave V3 lending protocol. " +
		"The supplied tokens earn interest and can be used as collateral for borrowing. " +
		"Provide the token contract address and amount in human-readable format.",
}, "supply failed", doSupply)

func doSupply(ctx context.Context, w wallets.Wallet, in supplyInput) (string, error) {
	dep, token, info, err := reserve(ctx, w, in.TokenAddress)
	if err != nil {
		return "", err
	}
	amount, err := onchain.ParseAmount(in.Amount, info.Decimals)
	if err != nil {
		return "", err
	}
	if err := lending.EnsureAllowance(ctx, w, token, dep.pool, amount); err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, dep.pool, poolABI, "supply", token, amount, w.Address(), noReferral)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Aave V3 Supply**\nSupplied: %s %s\nNetwork: %s\nTx: %s",
		in.Amount, info.Symbol, w.Network().ID, h.Hex()), nil
}

type withdrawInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress  string `json:"token_address" description:"ERC20 token contract address to withdraw"`
	Amount        string `json:"amount" description:"Amount in human-readable units (e.g. '100'), or 'max' to withdraw all"`
}

func (in withdrawInput) Wallet() string { return in.WalletAddress }

var withdraw = lending.SigningTool(tool.Spec{
	Name:  "aave_v3_withdraw",
	Title: "Withdraw",
	Description: "Withdraw supplied tokens from Aave V3. " +
		"Use 'max' as amount to withdraw the entire supplied balance. " +
		"Note: withdrawing may affect your health factor if used as collateral.",
}, "withdraw failed", doWithdraw)

func doWithdraw(ctx context.Context, w wallets.Wallet, in withdrawInput) (string, error) {
	dep, token, info, err := reserve(ctx, w, in.TokenAddress)
	if err != nil {
		return "", err
	}
	amount, shown := abi.MaxUint256, "all (max)"
	if !lending.IsMax(in.Amount) {
		if amount, err = onchain.ParseAmount(in.Amount, info.Decimals); err != nil {
			return "", err
		}
		shown = in.Amount
	}
	h, err := lending.Exec(ctx, w, dep.pool, poolABI, "withdraw", token, amount, w.Address())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Aave V3 Withdraw**\nWithdrawn: %s %s\nNetwork: %s\nTx: %s",
		shown, info.Symbol, w.Network().ID, h.Hex()), nil
}

type borrowInput struct {
	WalletAddress    string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress     string `json:"token_address" description:"ERC20 token contract address to borrow"`
	Amount           string `json:"amount" description:"Amount to borrow in human-readable units (e.g. '1000' for 1000 USDC)"`
	InterestRateMode int    `json:"interest_rate_mode,omitempty" description:"Interest rate mode: 1 for stable (if available), 2 for variable. Default: 2 (variable)"`
}

func (in borrowInput) Wallet() string { return in.WalletAddress }

var borrow = lending.SigningTool(tool.Spec{
	Name:  "aave_v3_borrow",
	Title: "Borrow",
	Description: "Borrow tokens from Aave V3 against your supplied collateral. " +
		"You must have sufficient collateral and health factor to borrow. " +
		"Default interest rate mode is variable (2). Stable rate (1) is disabled on most markets.",
}, "borrow failed", doBorrow)

func doBorrow(ctx context.Context, w wallets.Wallet, in borrowInput) (string, error) {
	mode, modeName, err := rateMode(in.InterestRateMode)
	if err != nil {
		return "", err
	}
	dep, token, info, err := reserve(ctx, w, in.TokenAddress)
	if err != nil {
		return "", err
	}
	amount, err := onchain.ParseAmount(in.Amount, info.Decimals)
	if err != nil {
		return "", err
	}
	// No approval: Aave mints debt tokens to the borrower.
	h, err := lending.Exec(ctx, w, dep.pool, poolABI, "borrow", token, amount, mode, noReferral, w.Address())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Aave V3 Borrow**\nBorrowed: %s %s\nRate Mode: %s\nNetwork: %s\nTx: %s",
		in.Amount, info.Symbol, modeName, w.Network().ID, h.Hex()), nil
}

type repayInput struct {
	WalletAddress    string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress     string `json:"token_address" description:"ERC20 token contract address to repay"`
	Amount           string `json:"amount" description:"Amount to repay in human-readable units (e.g. '100'), or 'max' to repay full debt"`
	InterestRateMode int    `json:"interest_rate_mode,omitempty" description:"Interest rate mode of the debt: 1 for stable, 2 for variable. Default: 2 (variable)"`
}

func (in repayInput) Wallet() string { return in.WalletAddress }

var repay = lending.SigningTool(tool.Spec{
	Name:  "aave_v3_repay",
	Title: "Repay",
	Description: "Repay borrowed tokens on Aave V3. " +
		"Use 'max' as amount to repay the full outstanding debt. " +
		"Default interest rate mode is variable (2).",
}, "repay failed", doRepay)

func doRepay(ctx context.Context, w wallets.Wallet, in repayInput) (string, error) {
	mode, modeName, err := rateMode(in.InterestRateMode)
	if err != nil {
		return "", err
	}
	dep, token, info, err := reserve(ctx, w, in.TokenAddress)
	if err != nil {
		return "", err
	}
	var amount, approval *big.Int
	shown := in.Amount
	if lending.IsMax(in.Amount) {
		// The pool takes the whole debt, which the wallet's balance must
		// cover, so approving the balance suffices (no unlimited approval).
		amount, shown = abi.MaxUint256, "max"
		if approval, err = wallets.ERC20Balance(ctx, w.Client(), token, w.Address()); err != nil {
			return "", err
		}
	} else {
		if amount, err = onchain.ParseAmount(in.Amount, info.Decimals); err != nil {
			return "", err
		}
		approval = amount
	}
	if err := lending.EnsureAllowance(ctx, w, token, dep.pool, approval); err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, dep.pool, poolABI, "repay", token, amount, mode, w.Address())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Aave V3 Repay**\nRepaid: %s %s\nRate Mode: %s\nNetwork: %s\nTx: %s",
		shown, info.Symbol, modeName, w.Network().ID, h.Hex()), nil
}

type collateralInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress    string `json:"token_address" description:"ERC20 token contract address"`
	UseAsCollateral *bool  `json:"use_as_collateral" description:"True to enable as collateral, False to disable"`
}

func (in collateralInput) Wallet() string { return in.WalletAddress }

var setCollateral = lending.SigningTool(tool.Spec{
	Name:  "aave_v3_set_collateral",
	Title: "Set Collateral",
	Description: "Enable or disable a supplied asset as collateral on Aave V3. " +
		"Disabling collateral may affect your health factor and borrowing capacity. " +
		"You can only disable collateral if it would not cause liquidation.",
}, "set collateral failed", doSetCollateral)

func doSetCollateral(ctx context.Context, w wallets.Wallet, in collateralInput) (string, error) {
	if in.UseAsCollateral == nil {
		return "", errors.New("use_as_collateral is required")
	}
	dep, token, info, err := reserve(ctx, w, in.TokenAddress)
	if err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, dep.pool, poolABI, "setUserUseReserveAsCollateral", token, *in.UseAsCollateral)
	if err != nil {
		return "", err
	}
	action := "Disabled"
	if *in.UseAsCollateral {
		action = "Enabled"
	}
	return fmt.Sprintf("**Aave V3 Set Collateral**\n%s %s as collateral\nNetwork: %s\nTx: %s",
		action, info.Symbol, w.Network().ID, h.Hex()), nil
}
