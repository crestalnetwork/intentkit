// Package superfluid creates, updates and deletes Superfluid money streams
// from a team wallet through the CFAv1Forwarder.
package superfluid

import (
	"context"
	_ "embed"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed superfluid.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "superfluid",
		Title:       "Superfluid",
		Description: "Superfluid streaming payment actions for continuous real-time token transfers",
		Tags:        []string{"DeFi"},
		Wallet:      true,
		Icon:        "superfluid.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{createFlow, updateFlow, deleteFlow},
	})
}

// forwarder is Superfluid's CFAv1Forwarder, at the same address on every
// EVM chain.
var forwarder = common.HexToAddress("0xcfA132E353cB4E398080B9700609bb008eceB125")

var forwarderABI = wallets.MustABI(`[
{"type":"function","name":"createFlow","stateMutability":"nonpayable","inputs":[{"name":"token","type":"address"},{"name":"sender","type":"address"},{"name":"receiver","type":"address"},{"name":"flowrate","type":"int96"},{"name":"userData","type":"bytes"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"function","name":"updateFlow","stateMutability":"nonpayable","inputs":[{"name":"token","type":"address"},{"name":"sender","type":"address"},{"name":"receiver","type":"address"},{"name":"flowrate","type":"int96"},{"name":"userData","type":"bytes"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"function","name":"deleteFlow","stateMutability":"nonpayable","inputs":[{"name":"token","type":"address"},{"name":"sender","type":"address"},{"name":"receiver","type":"address"},{"name":"userData","type":"bytes"}],"outputs":[{"name":"","type":"bool"}]}
]`)

// maxFlowRate is the largest int96.
var maxFlowRate = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 95), big.NewInt(1))

func parseFlowRate(s string) (*big.Int, error) {
	r, ok := new(big.Int).SetString(strings.TrimSpace(s), 10)
	if !ok || r.Sign() <= 0 || r.Cmp(maxFlowRate) > 0 {
		return nil, fmt.Errorf("invalid flow rate %q: expected a positive whole number of wei per second", s)
	}
	return r, nil
}

// parseFlow parses the token and receiver of a stream.
func parseFlow(token, receiver string) (common.Address, common.Address, error) {
	t, err := wallets.ParseAddress(token)
	if err != nil {
		return common.Address{}, common.Address{}, err
	}
	r, err := wallets.ParseAddress(receiver)
	return t, r, err
}

// sendFlow calls a forwarder method with the wallet as sender: args after
// the receiver come before the empty userData. It returns the transaction
// lines of the result.
func sendFlow(ctx context.Context, walletAddress, method string, token, receiver common.Address, args ...any) (string, error) {
	w, err := onchain.Wallet(ctx, walletAddress)
	if err != nil {
		return "", err
	}
	all := append(append([]any{token, w.Address(), receiver}, args...), []byte{})
	h, err := onchain.Transact(ctx, w, forwarder, forwarderABI, nil, method, all...)
	if err != nil {
		return "", err
	}
	return onchain.TxInfo(w, h), nil
}

type createInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress  string `json:"token_address" description:"Super Token contract address"`
	Recipient     string `json:"recipient" description:"Recipient wallet address"`
	FlowRate      string `json:"flow_rate" description:"Flow rate in wei/second (whole number, no decimals)"`
}

var createFlow = tool.New(tool.Spec{
	Name:        "superfluid_create_flow",
	Title:       "Create Flow",
	Description: "Create a Superfluid money stream. Token must be a Super Token. Flow rate in wei/second (no decimals). Example: 1 token/month ~ 385802469135802 wei/s.",
	TeamOnly:    true,
}, func(ctx context.Context, in createInput) (tool.Result, error) {
	token, receiver, err := parseFlow(in.TokenAddress, in.Recipient)
	if err != nil {
		return tool.Result{}, err
	}
	rate, err := parseFlowRate(in.FlowRate)
	if err != nil {
		return tool.Result{}, err
	}
	tx, err := sendFlow(ctx, in.WalletAddress, "createFlow", token, receiver, rate)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error creating flow: %w", err)
	}
	return tool.Text(fmt.Sprintf("Flow created successfully.\nToken: %s\nRecipient: %s\nFlow rate: %s wei/second\n%s",
		token.Hex(), receiver.Hex(), rate, tx)), nil
})

type updateInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress  string `json:"token_address" description:"Super Token contract address"`
	Recipient     string `json:"recipient" description:"Recipient wallet address"`
	NewFlowRate   string `json:"new_flow_rate" description:"New flow rate in wei/second (whole number, no decimals)"`
}

var updateFlow = tool.New(tool.Spec{
	Name:        "superfluid_update_flow",
	Title:       "Update Flow",
	Description: "Update the flow rate of an existing Superfluid stream. Rate in wei/second (no decimals). Stream must already exist.",
	TeamOnly:    true,
}, func(ctx context.Context, in updateInput) (tool.Result, error) {
	token, receiver, err := parseFlow(in.TokenAddress, in.Recipient)
	if err != nil {
		return tool.Result{}, err
	}
	rate, err := parseFlowRate(in.NewFlowRate)
	if err != nil {
		return tool.Result{}, err
	}
	tx, err := sendFlow(ctx, in.WalletAddress, "updateFlow", token, receiver, rate)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error updating flow: %w", err)
	}
	return tool.Text(fmt.Sprintf("Flow updated successfully.\nToken: %s\nRecipient: %s\nNew flow rate: %s wei/second\n%s",
		token.Hex(), receiver.Hex(), rate, tx)), nil
})

type deleteInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress  string `json:"token_address" description:"Super Token contract address"`
	Recipient     string `json:"recipient" description:"Address receiving or sending the stream"`
}

var deleteFlow = tool.New(tool.Spec{
	Name:        "superfluid_delete_flow",
	Title:       "Delete Flow",
	Description: "Delete an existing Superfluid money stream. The stream stops immediately.",
	TeamOnly:    true,
}, func(ctx context.Context, in deleteInput) (tool.Result, error) {
	token, receiver, err := parseFlow(in.TokenAddress, in.Recipient)
	if err != nil {
		return tool.Result{}, err
	}
	tx, err := sendFlow(ctx, in.WalletAddress, "deleteFlow", token, receiver)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error deleting flow: %w", err)
	}
	return tool.Text(fmt.Sprintf("Flow deleted successfully.\nToken: %s\nRecipient: %s\n%s",
		token.Hex(), receiver.Hex(), tx)), nil
})
