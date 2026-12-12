package wallets

import (
	"context"
	"slices"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// PromptHook lists the team's wallets when the run has wallet-operating
// tools: the agent enables a wallet toolset and serves its own team (wallet
// tools are hidden from guests).
func PromptHook(ctx context.Context, s *tool.Scope) (string, error) {
	if !s.IsOwnTeam || !slices.ContainsFunc(s.Agent.Toolsets.Data, func(n string) bool {
		ts, ok := tool.Get(n)
		return ok && ts.Wallet
	}) {
		return "", nil
	}
	return PromptSection(ctx, s.Env.DB, s.AgentTeamID())
}
