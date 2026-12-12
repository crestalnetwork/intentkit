// Package wallets gives tools signing access to team wallets and manages
// them (create, rename, delete, Safe spending limits).
//
// Agents never own wallets. A team owns a pool of wallets; a wallet tool
// takes a wallet_address argument naming one of them (the pool is listed in
// the agent's system prompt) and resolves it with ForScope, which also
// enforces the signing rule: only the agent's own team may operate its
// wallets. The network follows the wallet (its default_network_id).
//
// Providers:
//   - native: a private key stored in the wallet row; nonces are allocated
//     under a per-address lock shared by all instances (Redis).
//   - cdp: a Coinbase Developer Platform server account; CDP fills nonce
//     and gas.
//   - privy: a Privy server wallet (EOA); Privy fills nonce and gas.
//   - safe: a Safe smart account owned by a Privy wallet. With a master
//     wallet configured, the owner signs and the master wallet relays and
//     pays gas; otherwise the owner executes directly. Deploying a Safe and
//     changing its spending limits always need the master wallet. Token transfers
//     (ERC-20 transfer calls) go through the Allowance Module when it is
//     enabled, so spending limits apply to them. The owner can still run
//     any other call (approvals, swaps): the limit is a policy of this
//     code path, not an on-chain guarantee.
//   - readonly: a watched address; it cannot sign.
//
// Everything process-wide (RPC clients, provider API clients, the nonce
// allocator) lives in one Manager per tool.Env; wallet values are cheap and
// built per call, so nothing per agent stays in memory.
package wallets

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/rlock"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// AddressArgDescription describes the wallet_address argument of wallet
// tools; keep tool schemas consistent across toolsets.
const AddressArgDescription = "Address of the team wallet to use. Must be one of the wallet addresses " +
	"listed in your system prompt."

// Wallet is a signing-capable team wallet on its network.
type Wallet interface {
	// Address holds the funds and sends transactions (the Safe for safe
	// wallets).
	Address() common.Address
	// SignerAddress is the EOA whose key produces signatures. It differs
	// from Address only for safe wallets, where it is the Privy owner.
	SignerAddress() common.Address
	// Provider is the team wallet provider: cdp, native, privy or safe.
	Provider() string
	// Network is the wallet's network.
	Network() *Network
	// Client is the shared RPC client of the network, for reads.
	Client() Client
	// SendTransaction sends a call or transfer from Address. Nonce, gas and
	// fees are handled by the provider. It returns once the transaction is
	// broadcast (relayed Safe transactions return once mined).
	SendTransaction(ctx context.Context, tx TxRequest) (common.Hash, error)
	// WaitForReceipt waits up to two minutes for a transaction to be mined.
	// A reverted transaction returns its receipt and an error wrapping
	// ErrReverted.
	WaitForReceipt(ctx context.Context, h common.Hash) (*types.Receipt, error)
	// SignMessage signs an EIP-191 personal message; signatures are 65
	// bytes r||s||v with v in {27, 28}.
	SignMessage(ctx context.Context, msg []byte) ([]byte, error)
	// SignTypedData signs EIP-712 typed data. The EIP712Domain type is
	// derived from the domain when absent.
	SignTypedData(ctx context.Context, data apitypes.TypedData) ([]byte, error)
	// SignHash signs a raw 32-byte hash. Never sign a hash you did not
	// compute yourself.
	SignHash(ctx context.Context, h common.Hash) ([]byte, error)
}

// TxRequest is a transaction to send from a wallet.
type TxRequest struct {
	To common.Address
	// Value in wei; nil means zero.
	Value *big.Int
	Data  []byte
	// Gas overrides the estimated gas limit (native wallets only; other
	// providers estimate on their side).
	Gas uint64
}

func (r TxRequest) value() *big.Int {
	if r.Value == nil {
		return new(big.Int)
	}
	return r.Value
}

// ErrSigningNotAllowed is returned when a wallet is requested for signing
// outside the agent's own team.
var ErrSigningNotAllowed = xerr.New(http.StatusForbidden, "SigningNotAllowed",
	"Signing is not allowed in this conversation: this agent is being used outside its own team, "+
		"and team wallets can only be operated by the team itself.")

// ErrReverted marks a transaction that was mined but failed, or that gas
// estimation showed would revert.
var ErrReverted = errors.New("transaction reverted")

// Provider configuration errors.
var (
	errCDPNotConfigured   = xerr.New(http.StatusInternalServerError, "CdpNotConfigured", "CDP API keys are not configured.")
	errPrivyNotConfigured = xerr.New(http.StatusInternalServerError, "PrivyConfigError", "Privy credentials missing")
	errNoMaster           = xerr.New(http.StatusInternalServerError, "ConfigError",
		"MASTER_WALLET_PRIVATE_KEY not configured. A master wallet pays gas for Safe deployments and relayed Safe transactions.")
)

// Manager holds the process-wide wallet dependencies of one tool.Env.
type Manager struct {
	db    *gorm.DB
	log   *zap.Logger
	rpc   *rpcPool
	locks *rlock.Locker
	nonce *nonceManager
	cdp   *cdpClient   // nil when CDP is not configured
	privy *privyClient // nil when Privy is not configured
	// master pays gas for Safe deployments and relayed Safe transactions.
	master *ecdsa.PrivateKey
}

var managers sync.Map // *tool.Env -> *Manager

// For returns the manager of env, built on first use.
func For(env *tool.Env) *Manager {
	if m, ok := managers.Load(env); ok {
		return m.(*Manager)
	}
	m, _ := managers.LoadOrStore(env, New(env))
	return m.(*Manager)
}

// New builds a manager from env. Misconfigured provider keys are logged and
// leave that provider unavailable; they never fail startup.
func New(env *tool.Env) *Manager {
	log := env.Log
	if log == nil {
		log = zap.NewNop()
	}
	log = log.Named("wallets")
	hc := env.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	m := &Manager{db: env.DB, log: log, locks: rlock.NewLocker(env.Redis, log)}
	m.nonce = &nonceManager{locks: m.locks, rdb: env.Redis}
	keys := configKeys(env)
	m.rpc = newRPCPool(&rpcResolver{quickNodeKey: keys.QuickNode, infuraKey: strings.TrimSpace(keys.Infura), http: hc}, hc.Transport)
	if keys.CDPAPIKeyID != "" && keys.CDPAPIKeySec != "" {
		m.cdp = &cdpClient{keyID: keys.CDPAPIKeyID, keySecret: keys.CDPAPIKeySec,
			walletSecret: keys.CDPWalletSec, baseURL: cdpBaseURL, http: hc}
	}
	if keys.PrivyAppID != "" && keys.PrivyAppSecret != "" {
		raw := keys.PrivyAuthKeys
		if raw == "" {
			raw = keys.PrivyAuthKey
		}
		m.privy = newPrivyClient(keys.PrivyAppID, keys.PrivyAppSecret, keys.PrivyBaseURL, raw, hc, log)
		if len(m.privy.keys) == 0 {
			log.Warn("no usable Privy authorization key: wallet requests are sent unsigned and Privy may reject them")
		}
	}
	if k := cleanSecret(keys.MasterWalletKey); k != "" {
		key, err := parsePrivateKey(k)
		if err != nil {
			log.Error("MASTER_WALLET_PRIVATE_KEY is invalid; relayed Safe transactions are disabled")
		} else {
			m.master = key
		}
	}
	return m
}

// UseChain makes this manager serve network n through client c, also for
// ids outside the built-in networks. Tests use it to run wallets on a
// simulated chain.
func (m *Manager) UseChain(n *Network, c Client) { m.rpc.use(n, c) }

// Network resolves a network id or alias.
func (m *Manager) Network(id string) (*Network, error) {
	if n, ok := m.rpc.custom(id); ok {
		return n, nil
	}
	return LookupNetwork(id)
}

// Client returns the shared RPC client of a network.
func (m *Manager) Client(ctx context.Context, networkID string) (Client, *Network, error) {
	n, err := m.Network(networkID)
	if err != nil {
		return nil, nil, err
	}
	c, err := m.rpc.client(ctx, n)
	if err != nil {
		return nil, nil, err
	}
	return c, n, nil
}

// ForScope resolves one of the scope's team wallets by address for signing.
// It fails unless the agent's own team runs the conversation.
func ForScope(ctx context.Context, s *tool.Scope, address string) (Wallet, error) {
	return For(s.Env).ForScope(ctx, s, address)
}

// ForScope is the package-level ForScope on this manager.
func (m *Manager) ForScope(ctx context.Context, s *tool.Scope, address string) (Wallet, error) {
	if !s.IsOwnTeam {
		return nil, ErrSigningNotAllowed
	}
	w, err := m.Lookup(ctx, s.AgentTeamID(), address)
	if err != nil {
		return nil, err
	}
	return m.Open(ctx, w)
}

// Lookup resolves one of the scope's team wallets by address for reads; it
// works for every provider, readonly included, and needs no signing right.
func Lookup(ctx context.Context, s *tool.Scope, address string) (*models.TeamWallet, error) {
	return For(s.Env).Lookup(ctx, s.AgentTeamID(), address)
}

// Lookup resolves a team's wallet by address.
func (m *Manager) Lookup(ctx context.Context, teamID, address string) (*models.TeamWallet, error) {
	address = strings.TrimSpace(address)
	w, err := models.GetTeamWalletByAddress(ctx, m.db, teamID, address)
	if errors.Is(err, models.ErrNotFound) {
		return nil, xerr.New(http.StatusBadRequest, "WalletNotFound", fmt.Sprintf(
			"Wallet '%s' is not one of this team's wallets. Use one of the wallet addresses listed in the system prompt.",
			address))
	}
	return w, err
}

// ReadClient resolves a team wallet of the scope and returns the RPC client
// of its network, for read-only tools.
func ReadClient(ctx context.Context, s *tool.Scope, address string) (Client, *Network, error) {
	m := For(s.Env)
	w, err := m.Lookup(ctx, s.AgentTeamID(), address)
	if err != nil {
		return nil, nil, err
	}
	return m.Client(ctx, w.Network())
}

// List returns the wallets of the scope's agent team, oldest first.
func List(ctx context.Context, s *tool.Scope) ([]models.TeamWallet, error) {
	return models.ListTeamWallets(ctx, s.Env.DB, s.AgentTeamID())
}

// Open builds the signing wallet of a team wallet row.
func (m *Manager) Open(ctx context.Context, w *models.TeamWallet) (Wallet, error) {
	var open func(b base, w *models.TeamWallet) (Wallet, error)
	switch w.WalletProvider {
	case models.WalletProviderCDP:
		open = m.openCDP
	case models.WalletProviderNative:
		open = openNative
	case models.WalletProviderPrivy:
		open = m.openPrivy
	case models.WalletProviderSafe:
		open = m.openSafe
	case models.WalletProviderReadonly:
		return nil, xerr.New(http.StatusBadRequest, "ReadonlyWalletNotSupported",
			"Readonly wallets cannot perform on-chain operations that require signing.")
	default:
		return nil, xerr.New(http.StatusBadRequest, "UnsupportedWalletProvider", fmt.Sprintf(
			"Wallet provider '%s' is not supported for on-chain operations. "+
				"Supported providers are: 'cdp', 'native', 'safe', 'privy'.", w.WalletProvider))
	}
	c, n, err := m.Client(ctx, w.Network())
	if err != nil {
		return nil, err
	}
	return open(base{m: m, net: n, client: c, provider: w.WalletProvider}, w)
}

// base is shared by all wallet implementations. addr is the signing
// address, which is also the wallet address except for Safes.
type base struct {
	m        *Manager
	net      *Network
	client   Client
	provider string
	addr     common.Address
}

func (b *base) Address() common.Address       { return b.addr }
func (b *base) SignerAddress() common.Address { return b.addr }
func (b *base) Network() *Network             { return b.net }
func (b *base) Client() Client                { return b.client }
func (b *base) Provider() string              { return b.provider }

func (b *base) WaitForReceipt(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	return waitReceipt(ctx, b.client, h)
}

// hashSigner signs raw hashes; messages and typed data are hashed locally
// and signed through it.
type hashSigner interface {
	SignHash(ctx context.Context, h common.Hash) ([]byte, error)
}

func signMessageHash(ctx context.Context, s hashSigner, msg []byte) ([]byte, error) {
	return s.SignHash(ctx, MessageHash(msg))
}

func signTypedDataHash(ctx context.Context, s hashSigner, data apitypes.TypedData) ([]byte, error) {
	h, err := TypedDataHash(data)
	if err != nil {
		return nil, err
	}
	return s.SignHash(ctx, h)
}

// invalidData reports a provider payload that does not decode.
func invalidData(w *models.TeamWallet) error {
	return xerr.New(http.StatusInternalServerError, "WalletDataInvalid", fmt.Sprintf("Wallet %s has an unreadable provider payload.", w.ID))
}

// notInitialized reports a wallet row without its provider payload.
func notInitialized(prefix string, w *models.TeamWallet) error {
	return xerr.New(http.StatusBadRequest, prefix+"NotInitialized", fmt.Sprintf("Wallet %s has no provider data.", w.ID))
}

// PromptSection renders the "Team Wallets" system prompt section of a
// team, or "" when it owns no wallet. The caller decides whether wallet
// tools are bound in the run (Python lists wallets only then).
func PromptSection(ctx context.Context, db *gorm.DB, teamID string) (string, error) {
	rows, err := models.ListTeamWallets(ctx, db, teamID)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	lines := []string{
		"## Team Wallets\n",
		"Your team owns the following crypto wallets. Wallet-operating tools take a " +
			"`wallet_address` argument — pass the address of the wallet you " +
			"want to use. Ask the user which wallet to use when it is unclear.\n",
	}
	for _, w := range rows {
		addr := w.Address()
		if addr == "" && w.SolanaWalletAddress != nil {
			addr = *w.SolanaWalletAddress
		}
		if addr == "" {
			addr = "n/a"
		}
		lines = append(lines, fmt.Sprintf("- %s: `%s` (provider: %s, network: %s)", w.Name, addr, w.WalletProvider, w.Network()))
	}
	lines = append(lines, "\nEach wallet operates on its own network shown above. On-chain "+
		"reads work anywhere, but transactions and signing are only "+
		"permitted when you are serving your own team.\n")
	return strings.Join(lines, "\n"), nil
}
