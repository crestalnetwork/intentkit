// Package lendingtest adds canned-response mock contracts to chaintest's
// simulated chain, for tests of protocol toolsets. Only tests import it.
package lendingtest

import (
	"context"
	"encoding/binary"
	"math/big"
	"sort"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Response is the canned answer of a mock contract to one method.
type Response struct {
	Selector [4]byte
	Data     []byte
	Revert   bool
}

// Returns answers method of a with the ABI-encoded outputs.
func Returns(a abi.ABI, method string, outputs ...any) Response {
	m, ok := a.Methods[method]
	if !ok {
		panic("lendingtest: unknown method " + method)
	}
	data, err := m.Outputs.Pack(outputs...)
	if err != nil {
		panic(err)
	}
	return Response{Selector: [4]byte(m.ID), Data: data}
}

// Reverts makes method of a revert.
func Reverts(a abi.ABI, method string) Response {
	return Response{Selector: [4]byte(a.Methods[method].ID), Revert: true}
}

// Mock is a contract that answers each response's selector with its canned
// data and accepts any other call (empty return).
func Mock(responses ...Response) types.Account {
	return chaintest.Code(mockCode(responses))
}

// ERC20 is a mock token with fixed metadata, allowance and balance.
func ERC20(decimals uint8, symbol string, allowance, balance int64) types.Account {
	return Mock(
		Returns(wallets.ERC20ABI, "decimals", decimals),
		Returns(wallets.ERC20ABI, "symbol", symbol),
		Returns(wallets.ERC20ABI, "allowance", big.NewInt(allowance)),
		Returns(wallets.ERC20ABI, "balanceOf", big.NewInt(balance)),
	)
}

// mockCode assembles the mock: a selector dispatch table, then one body per
// response that CODECOPYs its data from the code tail and RETURNs it.
func mockCode(responses []Response) []byte {
	sort.Slice(responses, func(i, j int) bool {
		return binary.BigEndian.Uint32(responses[i].Selector[:]) < binary.BigEndian.Uint32(responses[j].Selector[:])
	})
	const header, entry, body, revert = 6, 11, 16, 5
	pos := header + entry*len(responses) + 1
	dests := make([]int, len(responses))
	for i, r := range responses {
		dests[i] = pos
		if r.Revert {
			pos += revert
		} else {
			pos += body
		}
	}
	// PUSH1 0 CALLDATALOAD PUSH1 0xe0 SHR: the selector.
	code := []byte{0x60, 0x00, 0x35, 0x60, 0xe0, 0x1c}
	for i, r := range responses {
		// DUP1 PUSH4 sel EQ PUSH2 dest JUMPI
		code = append(code, 0x80, 0x63)
		code = append(code, r.Selector[:]...)
		code = append(code, 0x14, 0x61, byte(dests[i]>>8), byte(dests[i]), 0x57)
	}
	code = append(code, 0x00) // STOP: unknown selectors succeed
	data := pos
	for _, r := range responses {
		if r.Revert {
			// JUMPDEST PUSH1 0 DUP1 REVERT
			code = append(code, 0x5b, 0x60, 0x00, 0x80, 0xfd)
			continue
		}
		n := len(r.Data)
		// JUMPDEST PUSH2 n PUSH2 off PUSH1 0 CODECOPY PUSH2 n PUSH1 0 RETURN
		code = append(code, 0x5b, 0x61, byte(n>>8), byte(n), 0x61, byte(data>>8), byte(data), 0x60, 0x00, 0x39,
			0x61, byte(n>>8), byte(n), 0x60, 0x00, 0xf3)
		data += n
	}
	for _, r := range responses {
		code = append(code, r.Data...)
	}
	return code
}

// Calls returns every mined transaction as "to:calldata", oldest first.
func Calls(t testing.TB, c *chaintest.Chain) []string {
	t.Helper()
	ctx := context.Background()
	cl := c.Backend.Client()
	head, err := cl.BlockNumber(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for n := uint64(1); n <= head; n++ {
		blk, err := cl.BlockByNumber(ctx, new(big.Int).SetUint64(n))
		if err != nil {
			t.Fatal(err)
		}
		for _, tx := range blk.Transactions() {
			out = append(out, Call(*tx.To(), tx.Data()))
		}
	}
	return out
}

// Call renders a contract call as Calls lists it.
func Call(to common.Address, data []byte) string { return to.Hex() + ":" + hexutil.Encode(data) }

// Packed renders a contract call packed with a.
func Packed(to common.Address, a abi.ABI, method string, args ...any) string {
	data, err := a.Pack(method, args...)
	if err != nil {
		panic(err)
	}
	return Call(to, data)
}

// LastTx returns the hash of the latest mined transaction.
func LastTx(t testing.TB, c *chaintest.Chain) common.Hash {
	t.Helper()
	blk, err := c.Backend.Client().BlockByNumber(context.Background(), nil)
	if err != nil || len(blk.Transactions()) == 0 {
		t.Fatal("no transaction mined")
	}
	return blk.Transactions()[0].Hash()
}
