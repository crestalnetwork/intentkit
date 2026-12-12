// Package basename registers Basenames (ENS-style names on Base) for a
// team wallet.
package basename

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed basename.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "basename",
		Title:       "Basename",
		Description: "Basename ENS-style name registration on Base network",
		Tags:        []string{"Crypto", "Identity"},
		Wallet:      true,
		Icon:        "basename.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{register},
	})
}

// deployment holds the Basenames contracts of one network.
type deployment struct {
	suffix     string
	registrar  common.Address
	l2Resolver common.Address
}

var deployments = map[string]deployment{
	"base-mainnet": {
		suffix:     ".base.eth",
		registrar:  common.HexToAddress("0x4cCb0BB02FCABA27e82a56646E81d8c5bC4119a5"),
		l2Resolver: common.HexToAddress("0xC6d566A56A1aFf6508b41f6c90ff131615583BCD"),
	},
	"base-sepolia": {
		suffix:     ".basetest.eth",
		registrar:  common.HexToAddress("0x49aE3cC2e3AA768B1e5654f5D3C6002144A59581"),
		l2Resolver: common.HexToAddress("0x6533C94869D28fAA8dF77cc63f9e2b2D6Cf77eBA"),
	},
}

// registrationDuration is one year in seconds.
var registrationDuration = big.NewInt(31557600)

var (
	resolverABI = wallets.MustABI(`[
{"type":"function","name":"setAddr","stateMutability":"nonpayable","inputs":[{"name":"node","type":"bytes32"},{"name":"a","type":"address"}],"outputs":[]},
{"type":"function","name":"setName","stateMutability":"nonpayable","inputs":[{"name":"node","type":"bytes32"},{"name":"newName","type":"string"}],"outputs":[]}
]`)
	registrarABI = wallets.MustABI(`[{"type":"function","name":"register","stateMutability":"payable","inputs":[{"name":"request","type":"tuple","components":[
{"name":"name","type":"string"},{"name":"owner","type":"address"},{"name":"duration","type":"uint256"},
{"name":"resolver","type":"address"},{"name":"data","type":"bytes[]"},{"name":"reverseRecord","type":"bool"}]}],"outputs":[]}]`)
)

// registerRequest is RegistrarController.RegisterRequest.
type registerRequest struct {
	Name          string
	Owner         common.Address
	Duration      *big.Int
	Resolver      common.Address
	Data          [][]byte
	ReverseRecord bool
}

// namehash is the ENS namehash of a normalized (lowercase) name.
func namehash(name string) common.Hash {
	var node common.Hash
	if name == "" {
		return node
	}
	labels := strings.Split(name, ".")
	for i := len(labels) - 1; i >= 0; i-- {
		node = crypto.Keccak256Hash(node[:], crypto.Keccak256([]byte(labels[i])))
	}
	return node
}

type registerInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	Basename      string `json:"basename" description:"Basename to register (e.g., 'myname.base.eth' or 'myname.basetest.eth')"`
	Amount        string `json:"amount,omitempty" description:"ETH amount for registration (default 0.002)"`
}

var register = tool.New(tool.Spec{
	Name:        "basename_register_basename",
	Title:       "Register Basename",
	Description: "Register a Basename ENS-style domain on Base network. Use .base.eth suffix for base-mainnet and .basetest.eth for base-sepolia. Names are first-come, first-served; if registration fails, try a more unique name.",
	TeamOnly:    true,
}, func(ctx context.Context, in registerInput) (tool.Result, error) {
	amount := strings.TrimSpace(in.Amount)
	if amount == "" {
		amount = "0.002"
	}
	value, err := onchain.ParseAmount(amount, 18)
	if err != nil {
		return tool.Result{}, err
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	network := w.Network().ID
	dep, ok := deployments[network]
	if !ok {
		return tool.Result{}, fmt.Errorf("basename registration is only supported on Base networks. "+
			"Wallet network: %s. Supported networks: base-mainnet, base-sepolia", network)
	}
	name, label, err := normalize(in.Basename, network)
	if err != nil {
		return tool.Result{}, err
	}
	bal, err := wallets.NativeBalance(ctx, w)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error registering basename: %w", err)
	}
	if bal.Cmp(value) < 0 {
		return tool.Result{}, fmt.Errorf("error registering basename: Insufficient ETH balance. Registration requires %s ETH plus gas fees", amount)
	}

	owner, node := w.Address(), namehash(name)
	addrData, err := resolverABI.Pack("setAddr", node, owner)
	if err != nil {
		return tool.Result{}, err
	}
	nameData, err := resolverABI.Pack("setName", node, name)
	if err != nil {
		return tool.Result{}, err
	}
	req := registerRequest{Name: label, Owner: owner, Duration: registrationDuration, Resolver: dep.l2Resolver,
		Data: [][]byte{addrData, nameData}, ReverseRecord: true}
	h, err := onchain.Transact(ctx, w, dep.registrar, registrarABI, value, "register", req)
	if errors.Is(err, wallets.ErrReverted) {
		return tool.Result{}, fmt.Errorf("transaction failed (%w). The basename may already be taken. Try a more unique name", err)
	}
	if err != nil {
		return tool.Result{}, fmt.Errorf("error registering basename: %w", err)
	}
	return tool.Text(fmt.Sprintf("Successfully registered basename %s for address %s.\n%s", name, owner.Hex(), onchain.TxInfo(w, h))), nil
})

// normalize lowercases a basename and adds the suffix of the network (a
// Basenames network); it returns the full name and its label.
func normalize(basename, network string) (name, label string, err error) {
	suffix := deployments[network].suffix
	name = strings.ToLower(strings.TrimSpace(basename))
	for _, d := range deployments {
		if d.suffix != suffix && strings.HasSuffix(name, d.suffix) {
			return "", "", fmt.Errorf("basename %s does not match the wallet network %s: use the %s suffix there", basename, network, suffix)
		}
	}
	name = strings.TrimSuffix(name, suffix)
	if name == "" || strings.Contains(name, ".") {
		return "", "", fmt.Errorf("invalid basename %q: expected a single label such as 'myname%s'", basename, suffix)
	}
	return name + suffix, name, nil
}
