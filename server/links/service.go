// Package links lets a team link external app accounts (Gmail, GitHub,
// Notion, ...) through Composio, and gives the team lead tools that act
// through them.
//
// Flow, like the channel OAuth installs:
//
//  1. A member picks a whitelisted app; Connect asks Composio for a hosted
//     auth link and records a pending row keyed by the Composio connected
//     account id.
//  2. The browser runs the provider OAuth at Composio, which sends it back
//     to the SPA's /oauth/callback page with connected_account_id.
//  3. The SPA relays the id to the authenticated complete endpoint.
//     Complete requires the caller to be the user who started the attempt
//     (the pending row is the CSRF / session-binding guard) and verifies
//     the account is ACTIVE at Composio: query params are never trusted.
//
// Levels: team-level apps are linked and unlinked by team admins and shared
// by every member; user-level apps are linked by each member for
// themselves, and only that member (or an admin) may unlink them. All
// accounts live under the team's single Composio user (team-{team_id}); the
// level is an IntentKit concept, enforced here and by session pinning.
//
// Lead runs bind the links toolset (see Toolset): a Composio Tool Router
// session pinned to exactly the team-level accounts plus the current user's
// own, whose hosted MCP endpoint provides the COMPOSIO_* tools.
package links

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Expected failures are API errors the routes return as is; anything else
// is an upstream or database failure.
func errForbidden(msg string) error   { return xerr.New(http.StatusForbidden, "LinkForbidden", msg) }
func errInvalidLink(msg string) error { return xerr.New(http.StatusBadRequest, "InvalidLink", msg) }

// Service manages a deployment's team links. One per process (see For).
type Service struct {
	env *tool.Env
	log *zap.Logger
	// cc is nil when Composio is not configured: links are dormant.
	cc *composio

	active   activeCache
	sessions mcp.Cache[[]*tool.Tool]
	toolset  *tool.Toolset
}

var services sync.Map // *tool.Env -> *Service

// For returns the service of env, created on first use.
func For(env *tool.Env) *Service {
	if s, ok := services.Load(env); ok {
		return s.(*Service)
	}
	s, _ := services.LoadOrStore(env, newService(env))
	return s.(*Service)
}

func newService(env *tool.Env) *Service {
	log := env.Log
	if log == nil {
		log = zap.NewNop()
	}
	s := &Service{
		env: env,
		log: log.Named("links"),
		active: activeCache{
			items: map[activeKey]activeEntry{},
		},
		// Composio sessions are ephemeral; one is reused for a while by
		// every conversation with the same pinned accounts.
		sessions: mcp.Cache[[]*tool.Tool]{TTL: 20 * time.Minute, MaxStale: 10 * time.Minute},
	}
	if key := env.Config.Tools.Composio; key != "" {
		s.cc = newComposio(env.HTTP, key, env.Config.Tools.ComposioURL)
	}
	s.toolset = s.newToolset()
	return s
}

// Enabled reports whether Composio is configured.
func (s *Service) Enabled() bool { return s.cc != nil }

// ComposioUserID is the Composio user all of a team's accounts are linked
// under; it matches the lead's agent id (links belong to the team).
func ComposioUserID(teamID string) string { return "team-" + teamID }

// PageURL is the SPA URL of a team's Links page. The local deployment's
// synthetic system team has an un-prefixed route.
func (s *Service) PageURL(teamID string) string {
	base := strings.TrimRight(s.env.Config.AppBaseURL, "/")
	if teamID == models.SystemID {
		return base + "/links"
	}
	return base + "/t/" + teamID + "/links"
}

// checkRole refuses callers below the required role with msg.
func (s *Service) checkRole(ctx context.Context, teamID, userID, required, msg string) error {
	role, err := models.MemberRole(ctx, s.env.DB, teamID, userID)
	if err != nil {
		return err
	}
	if models.RoleLevel(role) < models.RoleLevel(required) {
		return errForbidden(msg)
	}
	return nil
}

// checkLevelRole refuses callers without the role a link level demands:
// admin for team-level apps, membership for user-level apps.
func (s *Service) checkLevelRole(ctx context.Context, teamID, userID, level string) error {
	if level == models.LinkLevelTeam {
		return s.checkRole(ctx, teamID, userID, models.RoleAdmin, "Admin or owner role required")
	}
	return s.checkRole(ctx, teamID, userID, models.RoleMember, "Team membership required")
}

// terminal reports Composio account statuses an attempt never recovers
// from.
func terminal(status string) bool {
	switch strings.ToLower(status) {
	case "failed", "expired", "revoked":
		return true
	}
	return false
}

// Connect starts linking an account of a whitelisted app and returns the
// URL the caller's browser must visit. Team-level apps need an admin (when
// verifyRoles); user-level links belong to the caller.
func (s *Service) Connect(ctx context.Context, teamID, appKey, userID string, verifyRoles bool) (string, error) {
	app, ok := LookupApp(appKey)
	if !ok {
		return "", xerr.New(http.StatusBadRequest, "InvalidLinkApp", fmt.Sprintf("App '%s' is not in the linkable whitelist", appKey))
	}
	if verifyRoles {
		if err := s.checkLevelRole(ctx, teamID, userID, app.Level); err != nil {
			return "", err
		}
	}
	if s.cc == nil {
		return "", xerr.New(http.StatusBadRequest, "ComposioNotConfigured", ErrNotConfigured.Error())
	}
	authConfigID, err := s.cc.authConfig(ctx, app.Toolkit)
	if err != nil {
		return "", err
	}
	req, err := s.cc.initiateLink(ctx, ComposioUserID(teamID), authConfigID, s.env.Config.OAuthRedirectURI())
	if err != nil {
		// The cached auth config may have been deleted or disabled.
		s.cc.authConfigs.Delete(app.Toolkit)
		return "", err
	}

	owner := ""
	if app.Level == models.LinkLevelUser {
		owner = userID
	}
	// A new attempt supersedes earlier ones that never completed (only the
	// same user's for user-level apps); their half-open accounts are
	// dropped at Composio too so they do not pile up.
	stale, err := models.DeletePendingTeamLinks(ctx, s.env.DB, teamID, app.Key, owner)
	if err != nil {
		return "", err
	}
	for _, id := range stale {
		s.deleteRemote(ctx, id)
	}
	link := &models.TeamLink{TeamID: teamID, App: app.Key, Level: app.Level,
		ConnectedAccountID: req.ConnectedAccountID, CreatedBy: userID}
	if owner != "" {
		link.UserID = &owner
	}
	if err := models.CreateTeamLink(ctx, s.env.DB, link); err != nil {
		return "", err
	}
	return req.RedirectURL, nil
}

// deleteRemote deletes a connected account at Composio, best-effort: the
// local row is authoritative and session pinning never exposes accounts
// without one.
func (s *Service) deleteRemote(ctx context.Context, accountID string) {
	if err := s.cc.deleteAccount(ctx, accountID); err != nil {
		s.log.Warn("delete composio account", zap.String("account", accountID), zap.Error(err))
	}
}

// Complete finishes a link attempt after the OAuth callback. The caller
// must be the user who started it and (when verifyRoles) hold the role
// its level demands. Completing an active link again succeeds, so a
// reloaded callback page does not error.
func (s *Service) Complete(ctx context.Context, userID, accountID string, verifyRoles bool) (*models.TeamLink, error) {
	link, err := models.GetTeamLinkByAccount(ctx, s.env.DB, accountID)
	if err != nil {
		return nil, err
	}
	if link == nil {
		return nil, errInvalidLink("Unknown or superseded link attempt")
	}
	// Identity before the idempotent return: other users must not probe an
	// account id for its team and app.
	if link.CreatedBy != userID {
		return nil, errInvalidLink("This link attempt was initiated by a different user")
	}
	if link.Status == models.LinkStatusActive {
		return link, nil
	}
	if verifyRoles {
		if err := s.checkLevelRole(ctx, link.TeamID, userID, link.Level); err != nil {
			return nil, err
		}
	}
	if s.cc == nil {
		return nil, ErrNotConfigured
	}
	acc, err := s.cc.getAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(acc.Status, models.LinkStatusActive) {
		if terminal(acc.Status) {
			// Drop the attempt here and at Composio.
			if err := models.DeleteTeamLink(ctx, s.env.DB, link.ID); err != nil {
				return nil, err
			}
			s.deleteRemote(ctx, accountID)
		}
		return nil, errInvalidLink(fmt.Sprintf("Account link did not complete (status: %s)", strings.ToUpper(acc.Status)))
	}
	updated, err := models.SetTeamLinkStatus(ctx, s.env.DB, link.ID, models.LinkStatusActive, acc.label())
	if err != nil {
		return nil, err
	}
	s.active.invalidate(link.TeamID)
	s.log.Info("linked account", zap.String("app", link.App), zap.String("account", accountID), zap.String("team", link.TeamID))
	if updated == nil {
		return link, nil
	}
	return updated, nil
}

// Delete unlinks an account, at Composio (best-effort) and locally.
// Team-level links need an admin (when verifyRoles); user-level links may
// be removed by their owner or an admin.
func (s *Service) Delete(ctx context.Context, teamID, linkID, userID string, verifyRoles bool) error {
	link, err := models.GetTeamLink(ctx, s.env.DB, linkID)
	if err != nil {
		return err
	}
	if link == nil || link.TeamID != teamID {
		return xerr.New(http.StatusNotFound, "LinkNotFound", "Link not found")
	}
	own := link.Level == models.LinkLevelUser && link.UserID != nil && *link.UserID == userID
	if verifyRoles && !own {
		if err := s.checkRole(ctx, teamID, userID, models.RoleAdmin, "Only the link's owner or a team admin can unlink"); err != nil {
			return err
		}
	}
	if s.cc != nil {
		s.deleteRemote(ctx, link.ConnectedAccountID)
	}
	if err := models.DeleteTeamLink(ctx, s.env.DB, linkID); err != nil {
		return err
	}
	s.active.invalidate(teamID)
	return nil
}

// AppLinks is one whitelisted app with the links visible to the viewer.
type AppLinks struct {
	App         string            `json:"app"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Level       string            `json:"level"`
	Categories  []string          `json:"categories"`
	Links       []models.TeamLink `json:"links"`
}

// Page is the Links page payload: whether the feature is configured, the
// whitelist's categories (the UI's filter row) and every app with its
// links.
type Page struct {
	Enabled    bool       `json:"enabled"`
	Categories []string   `json:"categories"`
	Apps       []AppLinks `json:"apps"`
}

// List returns the Links page for a viewer: team-level links plus the
// viewer's own user-level ones; other members' personal accounts are never
// exposed.
//
// Statuses are refreshed from Composio first, best-effort, so an account
// revoked or expired at the provider shows here (and stops being pinned
// into lead sessions) without a webhook. The refresh covers all of the
// team's links, so one member's page view heals everyone's statuses.
func (s *Service) List(ctx context.Context, teamID, userID string) (*Page, error) {
	all, err := models.ListTeamLinks(ctx, s.env.DB, teamID)
	if err != nil {
		return nil, err
	}
	if len(all) > 0 && s.cc != nil {
		if all, err = s.sync(ctx, teamID, all); err != nil {
			return nil, err
		}
	}
	byApp := map[string][]models.TeamLink{}
	for _, l := range all {
		// Pending attempts are in flight (or abandoned), not linked
		// accounts.
		if l.Status == models.LinkStatusPending {
			continue
		}
		if l.Level == models.LinkLevelTeam || l.UserID != nil && *l.UserID == userID {
			byApp[l.App] = append(byApp[l.App], l)
		}
	}
	page := &Page{Enabled: s.cc != nil, Categories: categories, Apps: make([]AppLinks, 0, len(apps))}
	for _, a := range apps {
		links := byApp[a.Key]
		if links == nil {
			links = []models.TeamLink{}
		}
		page.Apps = append(page.Apps, AppLinks{App: a.Key, Name: a.Name, Description: a.Description,
			Level: a.Level, Categories: a.Categories, Links: links})
	}
	return page, nil
}

// sync refreshes link statuses from Composio, tolerating API failures.
// Only accounts present in the response are updated: an absent one may be
// on a later page, so absence never means revocation.
//
// Team-level pending rows heal here too: when the provider OAuth finished
// but the browser never delivered the callback, the account is ACTIVE at
// Composio and the row is activated (an admin started the attempt, and the
// status comes from a server-to-server call). User-level rows are not:
// whoever consented at the provider owns the account, so a personal link
// is only bound by its initiator's Complete — otherwise a member could
// send their link to a teammate and act through the teammate's mailbox.
// Terminally failed attempts are dropped.
func (s *Service) sync(ctx context.Context, teamID string, links []models.TeamLink) ([]models.TeamLink, error) {
	accounts, err := s.cc.listAccounts(ctx, ComposioUserID(teamID))
	if err != nil {
		s.log.Warn("composio status sync", zap.String("team", teamID), zap.Error(err))
		return links, nil
	}
	byID := make(map[string]*account, len(accounts))
	for i := range accounts {
		if accounts[i].ID != "" {
			byID[accounts[i].ID] = &accounts[i]
		}
	}
	updates := map[string]string{}
	changed := false
	out := make([]models.TeamLink, 0, len(links))
	for _, l := range links {
		acc := byID[l.ConnectedAccountID]
		if acc == nil {
			out = append(out, l)
			continue
		}
		status := strings.ToLower(acc.Status)
		if l.Status == models.LinkStatusPending {
			switch {
			case status == models.LinkStatusActive && l.Level == models.LinkLevelTeam:
				updated, err := models.SetTeamLinkStatus(ctx, s.env.DB, l.ID, models.LinkStatusActive, acc.label())
				if err != nil {
					return nil, err
				}
				changed = true
				if updated != nil {
					l = *updated
				} else {
					l.Status = models.LinkStatusActive
				}
				out = append(out, l)
			default:
				if !terminal(status) {
					out = append(out, l) // OAuth still in flight
				} else if err := models.DeleteTeamLink(ctx, s.env.DB, l.ID); err != nil {
					return nil, err
				}
			}
			continue
		}
		if status != "" && status != l.Status {
			updates[l.ID] = status
			// Entering or leaving active changes the lead's tools.
			if l.Status == models.LinkStatusActive || status == models.LinkStatusActive {
				changed = true
			}
			l.Status = status
		}
		out = append(out, l)
	}
	if err := models.SetTeamLinkStatuses(ctx, s.env.DB, updates); err != nil {
		return nil, err
	}
	if changed {
		s.active.invalidate(teamID)
	}
	return out, nil
}

// activeTTL bounds how stale the active links of a conversation can be on
// instances that did not make the change (local changes invalidate).
const activeTTL = 10 * time.Second

// maxActiveEntries bounds the active links cache; a full cache is dropped.
const maxActiveEntries = 4096

type activeKey struct{ team, user string }

type activeEntry struct {
	links []models.TeamLink
	at    time.Time
}

// activeCache keeps the active links of recent conversations, so a lead
// run reads them once for its prompt and its tools.
type activeCache struct {
	mu    sync.Mutex
	items map[activeKey]activeEntry
}

func (c *activeCache) get(k activeKey) ([]models.TeamLink, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[k]
	if !ok || time.Since(e.at) >= activeTTL {
		return nil, false
	}
	return e.links, true
}

func (c *activeCache) put(k activeKey, links []models.TeamLink) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= maxActiveEntries {
		c.items = map[activeKey]activeEntry{}
	}
	c.items[k] = activeEntry{links: links, at: time.Now()}
}

func (c *activeCache) invalidate(teamID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.items, func(k activeKey, _ activeEntry) bool { return k.team == teamID })
}

// ActiveLinks returns the active links usable in one user's conversations:
// the team-level ones plus the user's own (team-level only without a
// user). Nothing is queried while Composio is unconfigured. The result is
// shared and must not be modified.
func (s *Service) ActiveLinks(ctx context.Context, teamID, userID string) ([]models.TeamLink, error) {
	if s.cc == nil {
		return nil, nil
	}
	k := activeKey{teamID, userID}
	if links, ok := s.active.get(k); ok {
		return links, nil
	}
	links, err := models.ListVisibleTeamLinks(ctx, s.env.DB, teamID, userID, models.LinkStatusActive)
	if err != nil {
		return nil, err
	}
	s.active.put(k, links)
	return links, nil
}
