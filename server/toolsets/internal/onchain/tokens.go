package onchain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Token is a well-known token of a network.
type Token struct {
	Symbol  string
	Address common.Address
}

func tok(symbol, address string) Token {
	return Token{Symbol: symbol, Address: common.HexToAddress(address)}
}

// tokens are the frequently used tokens per network, in display order.
// USDC comes first, from the network table.
var tokens = func() map[string][]Token {
	others := map[string][]Token{
		"base-mainnet": {
			tok("EURC", "0x60a3E35Cc302bFA44Cb288Bc5a4F316Fdb1adb42"),
			tok("CBBTC", "0xcbB7C0000aB88B473b1f5aFd9ef808440eed33Bf"),
			tok("CBETH", "0x2Ae3F1Ec7F1F5012CFEab0185bfc7aa3cf0DEc22"),
			tok("WETH", "0x4200000000000000000000000000000000000006"),
			tok("ZORA", "0x1111111111166b7FE7bd91427724B487980aFc69"),
			tok("AERO", "0x940181a94a35a4569e4529a3cdfb74e38fd98631"),
			tok("BNKR", "0x22af33fe49fd1fa80c7149773dde5890d3c76f3b"),
			tok("CLANKER", "0x1bc0c42215582d5a085795f4badbac3ff36d1bcb"),
		},
		"base-sepolia": {
			tok("EURC", "0x808456652fdb597867f38412077A9182bf77359F"),
			tok("CBBTC", "0xcbB7C0006F23900c38EB856149F799620fcb8A4a"),
			tok("WETH", "0x4200000000000000000000000000000000000006"),
		},
		"ethereum-mainnet": {
			tok("EURC", "0x1abaea1f7c830bd89acc67ec4af516284b1bc33c"),
			tok("CBBTC", "0xcbB7C0000aB88B473b1f5aFd9ef808440eed33Bf"),
			tok("WETH", "0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2"),
			tok("CBETH", "0xBe9895146f7AF43049ca1c1AE358B0541Ea49704"),
		},
		"polygon-mainnet":  {},
		"arbitrum-mainnet": {tok("WETH", "0x82aF49447D8a07e3bd95BD0d56f35241523fBab1")},
		"optimism-mainnet": {tok("WETH", "0x4200000000000000000000000000000000000006")},
	}
	out := make(map[string][]Token, len(others))
	for id, rest := range others {
		n, err := wallets.LookupNetwork(id)
		if err != nil {
			panic("onchain: unknown network " + id)
		}
		out[id] = append([]Token{{Symbol: "USDC", Address: n.USDC}}, rest...)
	}
	return out
}()

// normalizeNetwork maps a network alias ("polygon") to its id; unknown ids
// are kept as given.
func normalizeNetwork(networkID string) string {
	if n, err := wallets.LookupNetwork(networkID); err == nil {
		return n.ID
	}
	return networkID
}

// Tokens returns the well-known tokens of a network.
func Tokens(networkID string) []Token { return tokens[normalizeNetwork(networkID)] }

// TokenAddress returns the address of a well-known token by symbol (case
// insensitive).
func TokenAddress(networkID, symbol string) (common.Address, bool) {
	for _, t := range Tokens(networkID) {
		if strings.EqualFold(t.Symbol, strings.TrimSpace(symbol)) {
			return t.Address, true
		}
	}
	return common.Address{}, false
}

// Multicall3 is deployed at the same address on every supported chain.
var multicall3 = common.HexToAddress("0xcA11bde05977b3631167028862bE2a173976CA11")

var multicallABI = wallets.MustABI(`[{"type":"function","name":"aggregate3","stateMutability":"view",
"inputs":[{"name":"calls","type":"tuple[]","components":[{"name":"target","type":"address"},{"name":"allowFailure","type":"bool"},{"name":"callData","type":"bytes"}]}],
"outputs":[{"name":"returnData","type":"tuple[]","components":[{"name":"success","type":"bool"},{"name":"returnData","type":"bytes"}]}]}]`)

type call3 struct {
	Target       common.Address
	AllowFailure bool
	CallData     []byte
}

type result3 struct {
	Success    bool
	ReturnData []byte
}

// TokenDetails describes an ERC-20 token and one holder's balance.
type TokenDetails struct {
	Name     string
	Symbol   string
	Decimals uint8
	Balance  *big.Int
}

// FormattedBalance renders the balance in whole units ("1.5").
func (d *TokenDetails) FormattedBalance() string { return wallets.FormatUnits(d.Balance, d.Decimals) }

// Calldata of the argument-free ERC-20 views read for TokenDetails, in
// result order before balanceOf.
var viewCalls = [][]byte{
	wallets.ERC20ABI.Methods["name"].ID,
	wallets.ERC20ABI.Methods["symbol"].ID,
	wallets.ERC20ABI.Methods["decimals"].ID,
}

// tokenCallCount is the number of calls per token: the views and balanceOf.
const tokenCallCount = 4

// GetTokenDetails reads an ERC-20 token's name, symbol, decimals and the
// balance of owner. It returns nil without error when token is not an ERC-20
// contract (an EOA or another contract).
func GetTokenDetails(ctx context.Context, c ethereum.ContractCaller, token, owner common.Address) (*TokenDetails, error) {
	ds, err := GetTokensDetails(ctx, c, owner, token)
	if err != nil {
		return nil, err
	}
	return ds[0], nil
}

// GetTokensDetails is GetTokenDetails for several tokens in one Multicall3
// request, falling back to single calls where Multicall3 is not deployed.
// Each entry is nil when that address is not an ERC-20 contract.
func GetTokensDetails(ctx context.Context, c ethereum.ContractCaller, owner common.Address, tokens ...common.Address) ([]*TokenDetails, error) {
	balanceOf, err := wallets.ERC20ABI.Pack("balanceOf", owner)
	if err != nil {
		return nil, err
	}
	calls := make([]call3, 0, len(tokens)*tokenCallCount)
	for _, token := range tokens {
		for _, data := range viewCalls {
			calls = append(calls, call3{Target: token, AllowFailure: true, CallData: data})
		}
		calls = append(calls, call3{Target: token, AllowFailure: true, CallData: balanceOf})
	}
	outs, err := multicall(ctx, c, calls)
	if errors.Is(err, errNoMulticall) {
		outs, err = singleCalls(ctx, c, calls)
	}
	if err != nil {
		return nil, err
	}
	ds := make([]*TokenDetails, len(tokens))
	for i := range tokens {
		ds[i] = decodeTokenDetails(outs[i*tokenCallCount : (i+1)*tokenCallCount])
	}
	return ds, nil
}

// errNoMulticall reports a chain without Multicall3: the call succeeds with
// no data.
var errNoMulticall = errors.New("multicall3 is not deployed")

// multicall runs calls through Multicall3. Transport failures are returned
// as they are; they would fail single calls too.
func multicall(ctx context.Context, c ethereum.ContractCaller, calls []call3) ([][]byte, error) {
	data, err := multicallABI.Pack("aggregate3", calls)
	if err != nil {
		return nil, err
	}
	raw, err := c.CallContract(ctx, ethereum.CallMsg{To: &multicall3, Data: data}, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errNoMulticall
	}
	res, err := multicallABI.Unpack("aggregate3", raw)
	if err != nil {
		return nil, fmt.Errorf("decode aggregate3: %w", err)
	}
	results := *abi.ConvertType(res[0], new([]result3)).(*[]result3)
	if len(results) != len(calls) {
		return nil, fmt.Errorf("aggregate3 returned %d results for %d calls", len(results), len(calls))
	}
	outs := make([][]byte, len(results))
	for i, r := range results {
		if r.Success {
			outs[i] = r.ReturnData
		}
	}
	return outs, nil
}

// singleCalls runs calls concurrently, one eth_call each. A reverted call
// yields nil output; a transport failure fails the whole read.
func singleCalls(ctx context.Context, c ethereum.ContractCaller, calls []call3) ([][]byte, error) {
	outs := make([][]byte, len(calls))
	errs := make([]error, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() {
			out, err := c.CallContract(ctx, ethereum.CallMsg{To: &call.Target, Data: call.CallData}, nil)
			if err != nil && !isExecutionError(err) {
				errs[i] = err
			}
			outs[i] = out
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return outs, nil
}

// isExecutionError reports a reverted call (as opposed to a transport
// failure).
func isExecutionError(err error) bool {
	var de rpc.DataError
	if errors.As(err, &de) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "execution reverted") || strings.Contains(msg, "invalid opcode")
}

// decodeTokenDetails decodes name, symbol, decimals and balanceOf outputs;
// any missing or malformed output means the contract is not an ERC-20.
func decodeTokenDetails(outs [][]byte) *TokenDetails {
	for _, o := range outs {
		if len(o) == 0 {
			return nil
		}
	}
	name, ok1 := decodeString("name", outs[0])
	symbol, ok2 := decodeString("symbol", outs[1])
	dec, err3 := wallets.ERC20ABI.Unpack("decimals", outs[2])
	bal, err4 := wallets.ERC20ABI.Unpack("balanceOf", outs[3])
	if !ok1 || !ok2 || err3 != nil || err4 != nil {
		return nil
	}
	return &TokenDetails{Name: name, Symbol: symbol, Decimals: dec[0].(uint8), Balance: bal[0].(*big.Int)}
}

// decodeString decodes a string view, also from tokens that return bytes32
// (MKR and other early tokens).
func decodeString(method string, out []byte) (string, bool) {
	if res, err := wallets.ERC20ABI.Unpack(method, out); err == nil {
		return res[0].(string), true
	}
	if len(out) == 32 {
		return string(bytes.TrimRight(out, "\x00")), true
	}
	return "", false
}
