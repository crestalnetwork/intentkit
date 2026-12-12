package wallets

import (
	"fmt"
	"math/big"
	"net/http"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/hack-fan/x/xerr"
	"github.com/shopspring/decimal"
)

// ParseUnits converts a decimal amount ("1.5", "0.000001") to base units
// with decimals. Negative amounts and more fractional digits than decimals
// allow are rejected.
func ParseUnits(amount string, decimals uint8) (*big.Int, error) {
	d, err := decimal.NewFromString(strings.TrimSpace(amount))
	if err != nil {
		return nil, xerr.New(http.StatusBadRequest, "InvalidAmount", fmt.Sprintf("Invalid amount %q.", amount))
	}
	return DecimalToUnits(d, decimals)
}

// DecimalToUnits converts a decimal amount to base units with decimals.
func DecimalToUnits(d decimal.Decimal, decimals uint8) (*big.Int, error) {
	if d.IsNegative() {
		return nil, xerr.New(http.StatusBadRequest, "InvalidAmount", "Amount must not be negative.")
	}
	scaled := d.Shift(int32(decimals))
	if !scaled.Equal(scaled.Truncate(0)) {
		return nil, xerr.New(http.StatusBadRequest, "InvalidAmount",
			fmt.Sprintf("Amount %s has more than %d decimal places.", d.String(), decimals))
	}
	return scaled.BigInt(), nil
}

// FormatUnits renders base units as a decimal amount without trailing
// zeros ("1.5", "0", "1000").
func FormatUnits(v *big.Int, decimals uint8) string {
	if v == nil {
		return "0"
	}
	return decimal.NewFromBigInt(v, -int32(decimals)).String()
}

// ParseAddress validates a hex address. Mixed-case input must carry a
// valid EIP-55 checksum, catching mistyped addresses.
func ParseAddress(s string) (common.Address, error) {
	s = strings.TrimSpace(s)
	if !common.IsHexAddress(s) {
		return common.Address{}, xerr.New(http.StatusBadRequest, "InvalidAddress", fmt.Sprintf("Invalid address %q.", s))
	}
	a := common.HexToAddress(s)
	body := strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	if body != strings.ToLower(body) && body != strings.ToUpper(body) && a.Hex()[2:] != body {
		return common.Address{}, xerr.New(http.StatusBadRequest, "InvalidAddress", fmt.Sprintf("Address %q has an invalid checksum.", s))
	}
	return a, nil
}
