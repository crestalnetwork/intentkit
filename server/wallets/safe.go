package wallets

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/hack-fan/x/xerr"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Safe v1.3.0 contracts, at the same address on every supported chain.
var (
	safeProxyFactory    = common.HexToAddress("0xa6B71E26C5e0845f74c812102Ca7114b6a896AB2")
	safeFallbackHandler = common.HexToAddress("0xf48f2B2d2a534e402487b3ee7C18c33Aec0Fe5e4")
	multiSendCallOnly   = common.HexToAddress("0x40A2aCCbd92BCA938b02010E17A5b8929b49130D")
)

// safeProxyCreationCode is the GnosisSafeProxy creation code of the v1.3.0
// factory; the CREATE2 address commits to it.
var safeProxyCreationCode = common.FromHex("608060405234801561001057600080fd5b506040516101e63803806101e68339818101604052602081101561003357600080fd5b8101908080519060200190929190505050600073ffffffffffffffffffffffffffffffffffffffff168173ffffffffffffffffffffffffffffffffffffffff1614156100ca576040517f08c379a00000000000000000000000000000000000000000000000000000000081526004018080602001828103825260228152602001806101c46022913960400191505060405180910390fd5b806000806101000a81548173ffffffffffffffffffffffffffffffffffffffff021916908373ffffffffffffffffffffffffffffffffffffffff1602179055505060ab806101196000396000f3fe608060405273ffffffffffffffffffffffffffffffffffffffff600054167fa619486e0000000000000000000000000000000000000000000000000000000060003514156050578060005260206000f35b3660008037600080366000845af43d6000803e60008114156070573d6000fd5b3d6000f3fea2646970667358221220d1429297349653a4918076d650332de1a1068c5f3e07c5c82360c277770b955264736f6c63430007060033496e76616c69642073696e676c65746f6e20616464726573732070726f7669646564")

// Event topics checked in Safe receipts.
var (
	topicExecutionSuccess = crypto.Keccak256Hash([]byte("ExecutionSuccess(bytes32,uint256)"))
	topicExecutionFailure = crypto.Keccak256Hash([]byte("ExecutionFailure(bytes32,uint256)"))
	topicProxyCreation    = crypto.Keccak256Hash([]byte("ProxyCreation(address,address)"))
)

// EIP-712 type hashes of Safe transactions.
var (
	safeDomainTypeHash = crypto.Keccak256Hash([]byte("EIP712Domain(uint256 chainId,address verifyingContract)"))
	safeTxTypeHash     = crypto.Keccak256Hash([]byte("SafeTx(address to,uint256 value,bytes data,uint8 operation," +
		"uint256 safeTxGas,uint256 baseGas,uint256 gasPrice,address gasToken,address refundReceiver,uint256 nonce)"))
)

// Safe operations.
const (
	opCall         uint8 = 0
	opDelegateCall uint8 = 1
)

// safeABI covers the Safe, its proxy factory, MultiSend and the Allowance
// Module (method names do not collide).
var safeABI = MustABI(`[
{"type":"function","name":"setup","inputs":[{"name":"_owners","type":"address[]"},{"name":"_threshold","type":"uint256"},
 {"name":"to","type":"address"},{"name":"data","type":"bytes"},{"name":"fallbackHandler","type":"address"},
 {"name":"paymentToken","type":"address"},{"name":"payment","type":"uint256"},{"name":"paymentReceiver","type":"address"}],"outputs":[]},
{"type":"function","name":"execTransaction","inputs":[{"name":"to","type":"address"},{"name":"value","type":"uint256"},
 {"name":"data","type":"bytes"},{"name":"operation","type":"uint8"},{"name":"safeTxGas","type":"uint256"},
 {"name":"baseGas","type":"uint256"},{"name":"gasPrice","type":"uint256"},{"name":"gasToken","type":"address"},
 {"name":"refundReceiver","type":"address"},{"name":"signatures","type":"bytes"}],"outputs":[{"name":"success","type":"bool"}]},
{"type":"function","name":"nonce","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"isModuleEnabled","stateMutability":"view","inputs":[{"name":"module","type":"address"}],"outputs":[{"name":"","type":"bool"}]},
{"type":"function","name":"enableModule","inputs":[{"name":"module","type":"address"}],"outputs":[]},
{"type":"function","name":"createProxyWithNonce","inputs":[{"name":"_singleton","type":"address"},{"name":"initializer","type":"bytes"},
 {"name":"saltNonce","type":"uint256"}],"outputs":[{"name":"proxy","type":"address"}]},
{"type":"function","name":"multiSend","inputs":[{"name":"transactions","type":"bytes"}],"outputs":[]},
{"type":"function","name":"addDelegate","inputs":[{"name":"delegate","type":"address"}],"outputs":[]},
{"type":"function","name":"setAllowance","inputs":[{"name":"delegate","type":"address"},{"name":"token","type":"address"},
 {"name":"allowanceAmount","type":"uint96"},{"name":"resetTimeMin","type":"uint16"},{"name":"resetBaseMin","type":"uint32"}],"outputs":[]},
{"type":"function","name":"getTokenAllowance","stateMutability":"view","inputs":[{"name":"safe","type":"address"},
 {"name":"delegate","type":"address"},{"name":"token","type":"address"}],"outputs":[{"name":"","type":"uint256[5]"}]},
{"type":"function","name":"generateTransferHash","stateMutability":"view","inputs":[{"name":"safe","type":"address"},
 {"name":"token","type":"address"},{"name":"to","type":"address"},{"name":"amount","type":"uint96"},
 {"name":"paymentToken","type":"address"},{"name":"payment","type":"uint96"},{"name":"nonce","type":"uint16"}],"outputs":[{"name":"","type":"bytes32"}]},
{"type":"function","name":"executeAllowanceTransfer","inputs":[{"name":"safe","type":"address"},{"name":"token","type":"address"},
 {"name":"to","type":"address"},{"name":"amount","type":"uint96"},{"name":"paymentToken","type":"address"},
 {"name":"payment","type":"uint96"},{"name":"delegate","type":"address"},{"name":"signature","type":"bytes"}],"outputs":[]}
]`)

// maxUint96 bounds Allowance Module amounts.
var maxUint96 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 96), big.NewInt(1))

func word(v *big.Int) []byte { return math.PaddedBigBytes(v, 32) }

// mustPack encodes a call; arguments are built in code, so a failure is a
// programming error.
func mustPack(a abi.ABI, method string, args ...any) []byte {
	data, err := a.Pack(method, args...)
	if err != nil {
		panic(fmt.Sprintf("wallets: pack %s: %v", method, err))
	}
	return data
}

// safeInitializer is the setup() call of a 1-of-1 Safe owned by owner.
func safeInitializer(owner common.Address) []byte {
	return mustPack(safeABI, "setup", []common.Address{owner}, big.NewInt(1), common.Address{}, []byte{},
		safeFallbackHandler, common.Address{}, new(big.Int), common.Address{})
}

// safeSaltNonce derives the CREATE2 salt nonce of a Privy wallet's Safe:
// the first 8 bytes of keccak256(wallet id), big endian.
func safeSaltNonce(privyWalletID string) uint64 {
	return binary.BigEndian.Uint64(crypto.Keccak256([]byte(privyWalletID))[:8])
}

// predictSafeAddress computes the counterfactual address the proxy factory
// deploys a 1-of-1 Safe of owner to:
// salt = keccak(keccak(initializer) ++ saltNonce),
// init code = creation code ++ abi.encode(singleton).
func predictSafeAddress(n *Network, owner common.Address, saltNonce uint64) common.Address {
	salt := crypto.Keccak256(crypto.Keccak256(safeInitializer(owner)), word(new(big.Int).SetUint64(saltNonce)))
	initCode := append(append([]byte{}, safeProxyCreationCode...), common.LeftPadBytes(n.singleton.Bytes(), 32)...)
	return crypto.CreateAddress2(safeProxyFactory, [32]byte(salt), crypto.Keccak256(initCode))
}

// SafeTxHash is the EIP-712 hash Safe owners sign for a transaction with
// zero gas refund parameters.
func SafeTxHash(chainID int64, safe, to common.Address, value *big.Int, data []byte, operation uint8, nonce *big.Int) common.Hash {
	zero := make([]byte, 32)
	domain := crypto.Keccak256(safeDomainTypeHash[:], word(big.NewInt(chainID)), common.LeftPadBytes(safe.Bytes(), 32))
	if value == nil {
		value = new(big.Int)
	}
	structHash := crypto.Keccak256(safeTxTypeHash[:], common.LeftPadBytes(to.Bytes(), 32), word(value),
		crypto.Keccak256(data), word(big.NewInt(int64(operation))), zero, zero, zero, zero, zero, word(nonce))
	return crypto.Keccak256Hash([]byte{0x19, 0x01}, domain, structHash)
}

// encodeExecTransaction encodes execTransaction with zero gas refund
// parameters.
func encodeExecTransaction(to common.Address, value *big.Int, data []byte, operation uint8, signatures []byte) []byte {
	if value == nil {
		value = new(big.Int)
	}
	return mustPack(safeABI, "execTransaction", to, value, data, operation, new(big.Int), new(big.Int), new(big.Int),
		common.Address{}, common.Address{}, signatures)
}

// prevalidatedSignature is the Safe signature of an owner that is also
// msg.sender: r = owner, s = 0, v = 1.
func prevalidatedSignature(owner common.Address) []byte {
	sig := make([]byte, 65)
	copy(sig[12:32], owner.Bytes())
	sig[64] = 1
	return sig
}

// multiSendTx is one call in a MultiSend batch.
type multiSendTx struct {
	To    common.Address
	Value *big.Int
	Data  []byte
}

// encodeMultiSend packs calls for MultiSend: operation(1) to(20)
// value(32) length(32) data, then wraps them in multiSend(bytes).
func encodeMultiSend(txs []multiSendTx) []byte {
	var packed []byte
	for _, tx := range txs {
		v := tx.Value
		if v == nil {
			v = new(big.Int)
		}
		packed = append(packed, opCall)
		packed = append(packed, tx.To.Bytes()...)
		packed = append(packed, word(v)...)
		packed = append(packed, word(big.NewInt(int64(len(tx.Data))))...)
		packed = append(packed, tx.Data...)
	}
	return mustPack(safeABI, "multiSend", packed)
}

// safeExecResult checks the Safe's execution events in a receipt:
// execTransaction does not revert when the inner call fails, it emits
// ExecutionFailure.
func safeExecResult(r *types.Receipt, safe common.Address) error {
	for _, l := range r.Logs {
		if l.Address != safe || len(l.Topics) == 0 {
			continue
		}
		switch l.Topics[0] {
		case topicExecutionSuccess:
			return nil
		case topicExecutionFailure:
			return xerr.New(http.StatusInternalServerError, "SafeExecutionFailed",
				"Safe execTransaction returned failure. This typically means the signature is invalid "+
					"or the signer is not a Safe owner.")
		}
	}
	return xerr.New(http.StatusInternalServerError, "SafeExecutionFailed",
		"Safe transaction completed but no ExecutionSuccess event was found. "+
			"The Safe execution may have failed. Please verify the signer is a Safe owner.")
}

// safeLockWait bounds the wait for a busy Safe.
const safeLockWait = 2 * time.Minute

// lockSafe serializes transactions of one Safe: each consumes the Safe (or
// allowance) nonce read before it.
func (m *Manager) lockSafe(ctx context.Context, n *Network, safe common.Address) (func(), error) {
	return lockWallet(ctx, m.locks, "intentkit:wallet:safe:"+n.ID+":"+strings.ToLower(safe.Hex()), safeLockWait)
}

// relay sends a call from the master wallet, which pays the gas, and waits
// for it to be mined.
func (m *Manager) relay(ctx context.Context, n *Network, c Client, to common.Address, data []byte) (*types.Receipt, common.Hash, error) {
	if m.master == nil {
		return nil, common.Hash{}, errNoMaster
	}
	h, err := m.sendLocal(ctx, n, c, m.master, TxRequest{To: to, Data: data})
	if err != nil {
		return nil, common.Hash{}, err
	}
	r, err := waitReceipt(ctx, c, h)
	if errors.Is(err, ErrReverted) {
		return r, h, xerr.Join(http.StatusInternalServerError, "TxFailed", "Transaction failed on-chain", err)
	}
	return r, h, err
}

// liveSafe performs Safe steps on chain for one Privy-owned Safe.
type liveSafe struct {
	m        *Manager
	net      *Network
	c        Client
	walletID string // Privy wallet that owns the Safe
}

func (s liveSafe) code(ctx context.Context, addr common.Address) ([]byte, error) {
	return s.c.CodeAt(ctx, addr, nil)
}

func (s liveSafe) safeNonce(ctx context.Context, safe common.Address) (uint64, error) {
	out, err := Call(ctx, s.c, safe, safeABI, "nonce")
	if err != nil {
		return 0, xerr.Newf(http.StatusBadGateway, "RPCError", "Failed to get Safe nonce: %v", err)
	}
	return out[0].(*big.Int).Uint64(), nil
}

func (s liveSafe) moduleEnabled(ctx context.Context, safe, module common.Address) (bool, error) {
	out, err := Call(ctx, s.c, safe, safeABI, "isModuleEnabled", module)
	if err != nil {
		// An undeployed Safe has no code: nothing is enabled.
		code, cerr := s.c.CodeAt(ctx, safe, nil)
		if cerr == nil && len(code) == 0 {
			return false, nil
		}
		return false, xerr.Newf(http.StatusBadGateway, "RPCError", "Failed to read Safe modules: %v", err)
	}
	return out[0].(bool), nil
}

func (s liveSafe) decimals(ctx context.Context, token common.Address) (uint8, error) {
	return ERC20Decimals(ctx, s.c, token)
}

// deploy creates a Safe through the proxy factory with the master wallet
// and returns the deployed address from the ProxyCreation event.
func (s liveSafe) deploy(ctx context.Context, owner common.Address, saltNonce uint64) (common.Hash, common.Address, error) {
	data := mustPack(safeABI, "createProxyWithNonce", s.net.singleton, safeInitializer(owner), new(big.Int).SetUint64(saltNonce))
	r, h, err := s.m.relay(ctx, s.net, s.c, safeProxyFactory, data)
	if err != nil {
		if errors.Is(err, ErrReverted) {
			return h, common.Address{}, xerr.New(http.StatusInternalServerError, "DeploymentFailed", "Safe deployment transaction failed")
		}
		return h, common.Address{}, err
	}
	for _, l := range r.Logs {
		if len(l.Topics) > 0 && l.Topics[0] == topicProxyCreation && len(l.Data) >= 32 {
			return h, common.BytesToAddress(l.Data[12:32]), nil
		}
	}
	return h, common.Address{}, xerr.New(http.StatusInternalServerError, "DeploymentFailed",
		"Could not extract deployed Safe address from ProxyCreation event")
}

// waitDeployed polls until the Safe's code is visible on the RPC node
// (load-balanced nodes lag behind the one that mined it).
func (s liveSafe) waitDeployed(ctx context.Context, safe common.Address) bool {
	for attempt := range 15 {
		if code, err := s.c.CodeAt(ctx, safe, nil); err == nil && len(code) > 0 {
			return true
		}
		if attempt < 14 && sleepCtx(ctx, time.Second) != nil {
			return false
		}
	}
	return false
}

// execOwner executes a Safe transaction signed by the Privy owner and
// relayed by the master wallet, at an explicit Safe nonce.
func (s liveSafe) execOwner(ctx context.Context, safe, to common.Address, value *big.Int, data []byte, op uint8, nonce uint64) (common.Hash, error) {
	h := SafeTxHash(s.net.ChainID, safe, to, value, data, op, new(big.Int).SetUint64(nonce))
	sig, err := s.m.privy.signHash(ctx, s.walletID, h)
	if err != nil {
		return common.Hash{}, err
	}
	r, txHash, err := s.m.relay(ctx, s.net, s.c, safe, encodeExecTransaction(to, value, data, op, sig))
	if err != nil {
		return txHash, err
	}
	return txHash, safeExecResult(r, safe)
}

// safeChain is the chain side of Safe management; tests replace it to
// check the orchestration.
type safeChain interface {
	code(ctx context.Context, addr common.Address) ([]byte, error)
	safeNonce(ctx context.Context, safe common.Address) (uint64, error)
	moduleEnabled(ctx context.Context, safe, module common.Address) (bool, error)
	decimals(ctx context.Context, token common.Address) (uint8, error)
	deploy(ctx context.Context, owner common.Address, saltNonce uint64) (common.Hash, common.Address, error)
	waitDeployed(ctx context.Context, safe common.Address) bool
	execOwner(ctx context.Context, safe, to common.Address, value *big.Int, data []byte, op uint8, nonce uint64) (common.Hash, error)
}

// SpendingLimitResult reports a spending limit change.
type SpendingLimitResult struct {
	AllowanceModuleEnabled  bool                `json:"allowance_module_enabled"`
	SpendingLimitConfigured bool                `json:"spending_limit_configured"`
	TxHashes                []map[string]string `json:"tx_hashes"`
	NextNonce               uint64              `json:"next_nonce"`
}

// spendingLimit configures the owner's Allowance Module limit for a token.
type spendingLimit struct {
	Safe, Owner, Token common.Address
	Limit              decimal.Decimal
	ResetMinutes       int
	// Nonce is the Safe nonce to start from; nil reads it from the chain.
	Nonce *uint64
}

// weekMinutes is the reset period of limits set at wallet creation.
const weekMinutes = 7 * 24 * 60

// setSpendingLimit sets (or overwrites) the delegate's allowance for a
// token: it enables the Allowance Module when needed, then adds the
// delegate and sets the allowance in one MultiSend.
func setSpendingLimit(ctx context.Context, sc safeChain, n *Network, p spendingLimit) (*SpendingLimitResult, error) {
	if p.Limit.IsNegative() {
		return nil, xerr.New(http.StatusBadRequest, "InvalidSpendingLimit", "Spending limit must be greater than or equal to 0.")
	}
	if p.ResetMinutes < 0 || p.ResetMinutes > 65535 {
		return nil, xerr.New(http.StatusBadRequest, "InvalidResetTimeMinutes", "reset_time_minutes must be between 0 and 65535.")
	}
	decimals, err := sc.decimals(ctx, p.Token)
	if err != nil {
		return nil, xerr.Newf(http.StatusBadRequest, "InvalidTokenDecimals", "Failed to read token decimals: %v", err)
	}
	scaled := p.Limit.Shift(int32(decimals))
	if !scaled.Equal(scaled.Truncate(0)) {
		return nil, xerr.New(http.StatusBadRequest, "InvalidSpendingLimitPrecision",
			"Spending limit has more precision than token decimals allow.")
	}
	amount := scaled.BigInt()
	if amount.Cmp(maxUint96) > 0 {
		return nil, xerr.New(http.StatusBadRequest, "SpendingLimitTooLarge",
			"Spending limit exceeds uint96 maximum supported by Allowance Module.")
	}
	enabled, err := sc.moduleEnabled(ctx, p.Safe, n.allowance)
	if err != nil {
		return nil, err
	}
	var nonce uint64
	if p.Nonce != nil {
		nonce = *p.Nonce
	} else if nonce, err = sc.safeNonce(ctx, p.Safe); err != nil {
		return nil, err
	}
	res := &SpendingLimitResult{TxHashes: []map[string]string{}}
	if amount.Sign() > 0 && !enabled {
		h, err := sc.execOwner(ctx, p.Safe, p.Safe, nil, mustPack(safeABI, "enableModule", n.allowance), opCall, nonce)
		if err != nil {
			return nil, err
		}
		res.TxHashes = append(res.TxHashes, map[string]string{"enable_module": h.Hex()})
		enabled = true
		nonce++
	}
	if amount.Sign() > 0 || enabled {
		batch := encodeMultiSend([]multiSendTx{
			{To: n.allowance, Data: mustPack(safeABI, "addDelegate", p.Owner)},
			{To: n.allowance, Data: mustPack(safeABI, "setAllowance", p.Owner, p.Token, amount, uint16(p.ResetMinutes), uint32(0))},
		})
		h, err := sc.execOwner(ctx, p.Safe, multiSendCallOnly, nil, batch, opDelegateCall, nonce)
		if err != nil {
			return nil, err
		}
		res.TxHashes = append(res.TxHashes, map[string]string{"set_spending_limit": h.Hex()})
		res.SpendingLimitConfigured = true
		nonce++
	}
	res.AllowanceModuleEnabled = enabled
	res.NextNonce = nonce
	return res, nil
}

// safeDeployment is the outcome of deploySafe, stored in wallet_data.
type safeDeployment struct {
	SafeAddress             string              `json:"safe_address"`
	OwnerAddress            string              `json:"owner_address"`
	NetworkID               string              `json:"network_id"`
	ChainID                 int64               `json:"chain_id"`
	SaltNonce               uint64              `json:"salt_nonce"`
	TxHashes                []map[string]string `json:"tx_hashes"`
	AllowanceModuleEnabled  bool                `json:"allowance_module_enabled"`
	SpendingLimitConfigured bool                `json:"spending_limit_configured"`
	AlreadyDeployed         bool                `json:"already_deployed"`
}

// deploySafe deploys (or finds) the Safe of a Privy wallet and applies the
// weekly USDC limit when given. Deployment is idempotent: the address is
// derived from the Privy wallet id.
func deploySafe(ctx context.Context, sc safeChain, n *Network, privyWalletID string, owner common.Address,
	weeklyUSDC *decimal.Decimal) (*safeDeployment, error) {
	saltNonce := safeSaltNonce(privyWalletID)
	predicted := predictSafeAddress(n, owner, saltNonce)
	d := &safeDeployment{
		SafeAddress: predicted.Hex(), OwnerAddress: owner.Hex(), NetworkID: n.ID, ChainID: n.ChainID,
		SaltNonce: saltNonce, TxHashes: []map[string]string{},
	}
	code, err := sc.code(ctx, predicted)
	if err != nil {
		return nil, xerr.Newf(http.StatusBadGateway, "RPCError", "Failed to check Safe deployment: %v", err)
	}
	d.AlreadyDeployed = len(code) > 0
	if !d.AlreadyDeployed {
		h, actual, err := sc.deploy(ctx, owner, saltNonce)
		if err != nil {
			return nil, err
		}
		d.TxHashes = append(d.TxHashes, map[string]string{"deploy_safe": h.Hex()})
		if actual != predicted {
			return nil, xerr.New(http.StatusInternalServerError, "AddressMismatch", fmt.Sprintf(
				"Safe address prediction mismatch: predicted %s, but actually deployed to %s.", predicted.Hex(), actual.Hex()))
		}
		if !sc.waitDeployed(ctx, predicted) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, xerr.New(http.StatusInternalServerError, "DeploymentSyncTimeout", fmt.Sprintf(
				"Safe %s deployed but not visible after waiting. RPC node may be slow to sync. Please retry.", predicted.Hex()))
		}
	}
	if weeklyUSDC == nil {
		return d, nil
	}
	// A fresh Safe starts at nonce 0; nodes may lag, so do not ask them.
	var nonce *uint64
	if !d.AlreadyDeployed {
		zero := uint64(0)
		nonce = &zero
	}
	res, err := setSpendingLimit(ctx, sc, n, spendingLimit{
		Safe: predicted, Owner: owner, Token: n.USDC, Limit: *weeklyUSDC,
		ResetMinutes: weekMinutes, Nonce: nonce,
	})
	if err != nil {
		return nil, err
	}
	d.TxHashes = append(d.TxHashes, res.TxHashes...)
	d.AllowanceModuleEnabled = res.AllowanceModuleEnabled
	d.SpendingLimitConfigured = res.SpendingLimitConfigured
	return d, nil
}

// safeWallet is a Safe smart account owned by a Privy wallet; the embedded
// Privy wallet (the owner) signs.
type safeWallet struct {
	privyWallet
	safe common.Address
}

// safePayload is the payload of a safe wallet with a valid Safe address.
func (m *Manager) safePayload(w *models.TeamWallet) (privyPayload, error) {
	p, err := m.privyPayload(w)
	if err == nil && !common.IsHexAddress(p.SmartWalletAddress) {
		err = notInitialized("PrivyWallet", w)
	}
	return p, err
}

func (m *Manager) openSafe(b base, w *models.TeamWallet) (Wallet, error) {
	p, err := m.safePayload(w)
	if err != nil {
		return nil, err
	}
	b.addr = common.HexToAddress(p.PrivyWalletAddress)
	return &safeWallet{privyWallet: privyWallet{base: b, walletID: p.PrivyWalletID},
		safe: common.HexToAddress(p.SmartWalletAddress)}, nil
}

// Address is the Safe; SignerAddress stays the owner.
func (w *safeWallet) Address() common.Address { return w.safe }

func (w *safeWallet) chain() liveSafe {
	return liveSafe{m: w.m, net: w.net, c: w.client, walletID: w.walletID}
}

// transferSelector is the selector of ERC-20 transfer(address,uint256).
var transferSelector = ERC20ABI.Methods["transfer"].ID

// SendTransaction executes a call from the Safe. ERC-20 transfer calls go
// through the spending limit when one is configured. With a master wallet
// the owner signs and the master relays (the Safe needs no gas token);
// otherwise the owner executes directly and pays gas.
func (w *safeWallet) SendTransaction(ctx context.Context, tx TxRequest) (common.Hash, error) {
	if tx.value().Sign() == 0 && len(tx.Data) == 68 && bytes.Equal(tx.Data[:4], transferSelector) {
		if args, err := ERC20ABI.Methods["transfer"].Inputs.Unpack(tx.Data[4:]); err == nil {
			return w.transferERC20(ctx, tx, args[0].(common.Address), args[1].(*big.Int))
		}
	}
	return w.exec(ctx, tx)
}

// exec runs a call from the Safe as its owner. With zero safeTxGas and
// gasPrice a failing inner call reverts the whole execTransaction (GS013),
// so the receipt status reports it.
func (w *safeWallet) exec(ctx context.Context, tx TxRequest) (common.Hash, error) {
	if w.m.master == nil {
		data := encodeExecTransaction(tx.To, tx.value(), tx.Data, opCall, prevalidatedSignature(w.addr))
		return w.m.privy.sendTransaction(ctx, w.walletID, w.net.ChainID, TxRequest{To: w.safe, Data: data})
	}
	release, err := w.m.lockSafe(ctx, w.net, w.safe)
	if err != nil {
		return common.Hash{}, err
	}
	defer release()
	sc := w.chain()
	nonce, err := sc.safeNonce(ctx, w.safe)
	if err != nil {
		return common.Hash{}, err
	}
	return sc.execOwner(ctx, w.safe, tx.To, tx.value(), tx.Data, opCall, nonce)
}

// transferERC20 moves tokens out of the Safe. When the Allowance Module is
// enabled the transfer spends the owner's allowance, so the spending limit
// holds; otherwise the owner executes the transfer call itself.
func (w *safeWallet) transferERC20(ctx context.Context, call TxRequest, to common.Address, amount *big.Int) (common.Hash, error) {
	token, module := call.To, w.net.allowance
	enabled, err := w.chain().moduleEnabled(ctx, w.safe, module)
	if err != nil {
		return common.Hash{}, err
	}
	if !enabled {
		return w.exec(ctx, call)
	}
	if amount.Cmp(maxUint96) > 0 {
		return common.Hash{}, xerr.New(http.StatusBadRequest, "InvalidAmount", "Amount exceeds the Allowance Module's uint96 range.")
	}
	release, err := w.m.lockSafe(ctx, w.net, w.safe)
	if err != nil {
		return common.Hash{}, err
	}
	defer release()
	out, err := Call(ctx, w.client, module, safeABI, "getTokenAllowance", w.safe, w.addr, token)
	if err != nil {
		return common.Hash{}, xerr.Newf(http.StatusBadGateway, "RPCError", "Failed to get allowance: %v", err)
	}
	// [amount, spent, resetTimeMin, lastResetMin, nonce]
	nonce := out[0].([5]*big.Int)[4]
	out, err = Call(ctx, w.client, module, safeABI, "generateTransferHash",
		w.safe, token, to, amount, common.Address{}, new(big.Int), uint16(nonce.Uint64()))
	if err != nil {
		return common.Hash{}, xerr.Newf(http.StatusBadGateway, "RPCError", "Failed to generate transfer hash: %v", err)
	}
	sig, err := w.SignHash(ctx, out[0].([32]byte))
	if err != nil {
		return common.Hash{}, err
	}
	data := mustPack(safeABI, "executeAllowanceTransfer", w.safe, token, to, amount, common.Address{}, new(big.Int), w.addr, sig)
	var h common.Hash
	if w.m.master == nil {
		// Anyone may submit a delegate-signed transfer; the owner pays gas.
		// Hold the lock until mined: the next transfer needs the advanced
		// allowance nonce.
		if h, err = w.m.privy.sendTransaction(ctx, w.walletID, w.net.ChainID, TxRequest{To: module, Data: data}); err == nil {
			_, err = waitReceipt(ctx, w.client, h)
		}
	} else {
		_, h, err = w.m.relay(ctx, w.net, w.client, module, data)
	}
	if errors.Is(err, ErrReverted) {
		return h, xerr.New(http.StatusBadRequest, "SpendingLimitExceeded",
			"Transaction failed. This likely means the spending limit has been exceeded or the Safe has insufficient funds.")
	}
	return h, err
}
