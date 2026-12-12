package links

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Toolset returns the toolset of env's linked accounts, for the lead's
// runs only (engine.Request.ExtraToolsets): it is not registered, so
// agents cannot enable it. Its tools are resolved per run from the run's
// team and user.
func Toolset(env *tool.Env) *tool.Toolset {
	return For(env).toolset
}

func (s *Service) newToolset() *tool.Toolset {
	return &tool.Toolset{
		Name:        "links",
		Title:       "Linked Accounts",
		Description: "Act through the team's linked external app accounts (Composio)",
		Available:   func(*tool.Env) bool { return s.cc != nil },
		Resolve:     s.resolve,
	}
}

// isLead reports whether the scope's agent is a team lead.
func isLead(sc *tool.Scope) bool {
	return sc.Agent.TeamID != nil && sc.Agent.ID == models.LeadAgentID(*sc.Agent.TeamID)
}

// resolve returns the Composio tools for the run's linked accounts: the
// team-level ones plus the current user's own. Nothing (and no error) when
// there are none. A Tool Router session is cached per pinned account set:
// conversations seeing the same accounts share it, and a link change on any
// instance pins a different set, hence a new session.
func (s *Service) resolve(ctx context.Context, sc *tool.Scope) ([]*tool.Tool, error) {
	if s.cc == nil || !isLead(sc) {
		return nil, nil
	}
	teamID := *sc.Agent.TeamID
	links, err := s.ActiveLinks(ctx, teamID, sc.UserID)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	accounts := map[string][]string{}
	for _, l := range links {
		if app, ok := LookupApp(l.App); ok { // removed apps' links go dormant
			accounts[app.Toolkit] = append(accounts[app.Toolkit], l.ConnectedAccountID)
		}
	}
	if len(accounts) == 0 {
		return nil, nil
	}
	toolkits := slices.Sorted(maps.Keys(accounts))
	key := sessionKey(teamID, toolkits, accounts)
	return s.sessions.Get(ctx, key, func(ctx context.Context) ([]*tool.Tool, error) {
		sess, err := s.cc.createSession(ctx, ComposioUserID(teamID), toolkits, accounts)
		if err != nil {
			return nil, err
		}
		client := mcp.For(s.env)
		ep := mcp.Endpoint{URL: sess.MCPURL, Transport: mcp.StreamableHTTP, Headers: s.cc.mcpHeaders()}
		infos, err := client.ListTools(ctx, ep)
		if err != nil {
			return nil, err
		}
		s.log.Info("loaded composio tools", zap.String("team", teamID), zap.String("session", sess.ID),
			zap.Int("tools", len(infos)), zap.Strings("toolkits", toolkits))
		return client.BuildTools(ep, infos, mcp.ToolOptions{
			// They act through the team's accounts.
			Spec: tool.Spec{TeamOnly: true},
			// A failing session (expired at Composio) is replaced on the
			// next run.
			OnFailure: func(error) { s.sessions.Delete(key) },
		}), nil
	})
}

// sessionKey digests a team's pinned accounts (toolkits sorted).
func sessionKey(teamID string, toolkits []string, accounts map[string][]string) string {
	h := sha256.New()
	h.Write([]byte(teamID))
	for _, tk := range toolkits {
		h.Write([]byte("\x00" + tk))
		for _, id := range slices.Sorted(slices.Values(accounts[tk])) {
			h.Write([]byte("\x01" + id))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PromptSection renders the lead's "Links" system prompt section for a run
// (an engine.PromptHook for engine.SlotAgent). It is present whenever
// Composio is configured, even with nothing linked, so the lead knows how
// to guide users to link apps; it ends with the accounts linked in this
// conversation.
func (s *Service) PromptSection(ctx context.Context, sc *tool.Scope) (string, error) {
	if s.cc == nil || !isLead(sc) {
		return "", nil
	}
	teamID := *sc.Agent.TeamID
	links, err := s.ActiveLinks(ctx, teamID, sc.UserID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(linksPromptHead)
	b.WriteString(s.PageURL(teamID) + "\n\n")
	b.WriteString("Accounts linked in this conversation:\n")
	if len(links) == 0 {
		b.WriteString("- (none yet)\n")
	}
	for _, l := range links {
		name := l.App
		if app, ok := LookupApp(l.App); ok {
			name = app.Name
		}
		label := l.ConnectedAccountID
		if l.AccountLabel != nil && *l.AccountLabel != "" {
			label = *l.AccountLabel
		}
		scope := "team account"
		if l.Level == models.LinkLevelUser {
			scope = "current user's account"
		}
		b.WriteString("- " + name + " (" + scope + "): " + label + "\n")
	}
	b.WriteString("\n")
	return b.String(), nil
}

// linksPromptHead is the fixed start of the Links section; the Links page
// URL follows it.
var linksPromptHead = func() string {
	var teamApps, userApps []string
	for _, a := range apps {
		if a.Level == models.LinkLevelTeam {
			teamApps = append(teamApps, a.Name)
		} else {
			userApps = append(userApps, a.Name)
		}
	}
	return "### Links\n\n" +
		"External app accounts can be linked for you to act through, at two levels:\n" +
		"- Team-level apps (linked by a team admin, shared by every member): " + strings.Join(teamApps, ", ") + ".\n" +
		"- User-level apps (each user links their own account; you act on the current user's own account): " +
		strings.Join(userApps, ", ") + ".\n\n" +
		"- When at least one account is linked, you have tools prefixed with `COMPOSIO_` to search for and " +
		"execute actions on the linked apps; prefer them whenever a request involves one of these apps.\n" +
		"- If the user asks about one of these apps but no usable account is linked in this conversation " +
		"(not linked, or expired/revoked), do not improvise or claim access. Instead, share this URL and explain who " +
		"can link it there — a team admin for team-level apps, the user themselves for user-level apps: "
}()
