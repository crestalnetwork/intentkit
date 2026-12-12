package tool

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Toolset is a group of tools an agent enables as a whole.
type Toolset struct {
	// Name is the stable identifier stored on agents.
	Name        string
	Title       string
	Description string
	// Tags group toolsets in pickers; the first is the primary group.
	Tags []string
	// Web3 marks crypto/on-chain toolsets (grouped separately in pickers).
	Web3 bool
	// Wallet toolsets operate team wallets; enabling one requires the team
	// to own a wallet. Wallet implies Web3.
	Wallet bool
	// Icon is the icon file name (e.g. "dexscreener.png"), served at
	// /tools/{toolset}/{icon}; IconData holds its bytes (go:embed).
	Icon     string
	IconData []byte
	// Available reports whether the toolset can run in this deployment
	// (keys configured). Nil means always.
	Available func(env *Env) bool
	// Tools of the set.
	Tools []*Tool
	// Resolve, when set, supplies tools discovered per run in addition to
	// Tools (remote MCP servers own their tool lists). The engine calls it
	// at bind time under a short deadline, so it should answer from a
	// cache; on error the run goes on without those tools.
	Resolve func(ctx context.Context, s *Scope) ([]*Tool, error)
}

var (
	registryMu sync.RWMutex
	toolsets   = map[string]*Toolset{}
	toolOwner  = map[string]string{} // tool name -> toolset name
)

// Register adds a toolset. It panics on duplicate toolset or tool names,
// which are programming errors caught at startup.
func Register(ts *Toolset) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if ts.Name == "" {
		panic("tool: toolset name is required")
	}
	if _, dup := toolsets[ts.Name]; dup {
		panic(fmt.Sprintf("tool: duplicate toolset %q", ts.Name))
	}
	if ts.Wallet {
		ts.Web3 = true
	}
	for _, t := range ts.Tools {
		if owner, dup := toolOwner[t.Name]; dup {
			panic(fmt.Sprintf("tool: %q registered by %q and %q", t.Name, owner, ts.Name))
		}
		toolOwner[t.Name] = ts.Name
	}
	toolsets[ts.Name] = ts
}

// Get returns a registered toolset.
func Get(name string) (*Toolset, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	ts, ok := toolsets[name]
	return ts, ok
}

// All returns every registered toolset sorted by name.
func All() []*Toolset {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]*Toolset, 0, len(toolsets))
	for _, ts := range toolsets {
		out = append(out, ts)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ToolsetOf returns the toolset owning a tool name.
func ToolsetOf(toolName string) (string, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	name, ok := toolOwner[toolName]
	return name, ok
}

// IsAvailable reports whether the toolset can run with env.
func (ts *Toolset) IsAvailable(env *Env) bool {
	return ts.Available == nil || ts.Available(env)
}

// Normalize returns the known toolset names of names, deduplicated and
// sorted. Unknown names are reported separately.
func Normalize(names []string) (known, unknown []string) {
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if _, ok := Get(n); ok {
			known = append(known, n)
		} else {
			unknown = append(unknown, n)
		}
	}
	slices.Sort(known)
	return known, unknown
}

// FromToolNames maps legacy per-tool names to the toolsets owning them. A
// name that is itself a toolset maps to it: remote MCP toolsets stored
// their server name as their only tool.
func FromToolNames(tools []string) []string {
	var names []string
	for _, t := range tools {
		if ts, ok := ToolsetOf(t); ok {
			names = append(names, ts)
		} else if _, ok := Get(t); ok {
			names = append(names, t)
		}
	}
	known, _ := Normalize(names)
	return known
}

// Selected limits a legacy or curated set to the tools explicitly granted.
// A new set has no per-tool entries. The same filter drives API and engine.
func (ts *Toolset) Selected(a *models.Agent) []*Tool {
	limited := a.TeamIDOr("") == models.PredefinedID && a.Owner != nil && *a.Owner == models.PredefinedID
	for _, name := range a.Tools.Data {
		if owner, ok := ToolsetOf(name); ok && owner == ts.Name {
			limited = true
			break
		}
	}
	if !limited {
		return ts.Tools
	}
	var selected []*Tool
	for _, t := range ts.Tools {
		if slices.Contains(a.Tools.Data, t.Name) {
			selected = append(selected, t)
		}
	}
	return selected
}
