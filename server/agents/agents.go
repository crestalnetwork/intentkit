// Package agents is the agent management service shared by the HTTP API
// and the team lead's tools: create, update, archive, publish.
//
// Every mutation goes through Validate, so the API and the lead enforce the
// same rules. Errors are xerr values carrying the API error key.
package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hack-fan/x/xerr"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Change hooks run after an agent is written (cache invalidation). They are
// registered at startup.
var (
	hooksMu sync.RWMutex
	hooks   []func(a *models.Agent)
)

// OnChange registers a hook called after every agent write.
func OnChange(fn func(a *models.Agent)) {
	hooksMu.Lock()
	hooks = append(hooks, fn)
	hooksMu.Unlock()
}

func changed(a *models.Agent) {
	hooksMu.RLock()
	defer hooksMu.RUnlock()
	for _, fn := range hooks {
		fn(a)
	}
}

func bad(key, msg string) error { return xerr.New(http.StatusBadRequest, key, msg) }

// Validation errors use the API's 422 shape.
func invalid(msg string) error {
	return xerr.New(http.StatusUnprocessableEntity, "ValidationError", msg)
}

// ErrAgentNotFound is returned for unknown agents.
var ErrAgentNotFound = xerr.New(http.StatusNotFound, "AgentNotFound", "Agent not found")

var (
	slugPattern = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)
	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	h1Line      = regexp.MustCompile(`(?m)^# `)
	h1h2Line    = regexp.MustCompile(`(?m)^##? `)
)

// Editable lists the fields a full override replaces (absent → reset).
var Editable = []string{
	"name", "picture", "description", "model", "reasoning_effort", "system_prompt",
	"sub_agent_prompt", "extra_prompt", "telegram_entrypoint_prompt", "xmtp_entrypoint_prompt",
	"wechat_entrypoint_prompt", "search_internet", "enable_activity", "enable_post", "sub_agents",
	"skills", "toolsets", "telegram_entrypoint_enabled", "telegram_config",
	"discord_entrypoint_enabled", "discord_config", "upstream_extra",
}

// Fields is a JSON object of agent fields; only present keys change.
type Fields map[string]json.RawMessage

// apply decodes fields onto a. Unknown keys are ignored. A legacy "tools"
// list (per-tool names) enables the toolsets that own those tools.
func (f Fields) apply(a *models.Agent) error {
	str := func(key string, dst **string, maxLen int) error {
		v, ok := f[key]
		if !ok {
			return nil
		}
		var p *string
		if err := json.Unmarshal(v, &p); err != nil {
			return invalid(fmt.Sprintf("Field '%s' must be a string", key))
		}
		if p != nil && maxLen > 0 && len([]rune(*p)) > maxLen {
			return invalid(fmt.Sprintf("Field '%s' must be at most %d characters", key, maxLen))
		}
		*dst = p
		return nil
	}
	boolean := func(key string, dst **bool) error {
		v, ok := f[key]
		if !ok {
			return nil
		}
		var p *bool
		if err := json.Unmarshal(v, &p); err != nil {
			return invalid(fmt.Sprintf("Field '%s' must be a boolean", key))
		}
		*dst = p
		return nil
	}
	list := func(key string, dst *models.JSONB[[]string]) error {
		v, ok := f[key]
		if !ok {
			return nil
		}
		var p []string
		if err := json.Unmarshal(v, &p); err != nil {
			return invalid(fmt.Sprintf("Field '%s' must be a list of strings", key))
		}
		*dst = models.JSONB[[]string]{}
		if p != nil {
			*dst = models.NewJSONB(p)
		}
		return nil
	}
	object := func(key string, dst *models.JSONB[map[string]any]) error {
		v, ok := f[key]
		if !ok {
			return nil
		}
		if err := json.Unmarshal(v, dst); err != nil {
			return invalid(fmt.Sprintf("Field '%s' must be an object", key))
		}
		return nil
	}
	// Responses leave credentials out, so a config written back without
	// them keeps the stored ones.
	secretObject := func(key string, dst *models.SecretConfig) error {
		prev := dst.Data
		if err := object(key, &dst.JSONB); err != nil {
			return err
		}
		dst.KeepSecrets(prev)
		return nil
	}
	previousSets := a.Toolsets.Data
	steps := []error{
		str("name", &a.Name, 50), str("picture", &a.Picture, 1000), str("description", &a.Description, 2000),
		str("reasoning_effort", &a.ReasoningEffort, 0), str("system_prompt", &a.SystemPrompt, 200_000),
		str("sub_agent_prompt", &a.SubAgentPrompt, 20_000), str("extra_prompt", &a.ExtraPrompt, 20_000),
		str("telegram_entrypoint_prompt", &a.TelegramEntrypointPrompt, 10_000),
		str("xmtp_entrypoint_prompt", &a.XMTPEntrypointPrompt, 10_000),
		str("wechat_entrypoint_prompt", &a.WechatEntrypointPrompt, 10_000),
		str("upstream_id", &a.UpstreamID, 100),
		boolean("search_internet", &a.SearchInternet), boolean("enable_activity", &a.EnableActivity),
		boolean("enable_post", &a.EnablePost), boolean("telegram_entrypoint_enabled", &a.TelegramEntrypointEnabled),
		boolean("discord_entrypoint_enabled", &a.DiscordEntrypointEnabled),
		list("sub_agents", &a.SubAgents), list("skills", &a.Skills), list("toolsets", &a.Toolsets),
		secretObject("telegram_config", &a.TelegramConfig), secretObject("discord_config", &a.DiscordConfig),
		object("upstream_extra", &a.UpstreamExtra),
	}
	for _, err := range steps {
		if err != nil {
			return err
		}
	}
	if v, ok := f["model"]; ok {
		var m *string
		if err := json.Unmarshal(v, &m); err != nil {
			return invalid("Field 'model' must be a string")
		}
		a.Model = ""
		if m != nil {
			a.Model = *m
		}
	}
	if _, has := f["toolsets"]; has {
		// Keep restrictions on unchanged sets. Only removing and adding a
		// set again opts into all its tools. A clear must clear the old list too.
		keep := []string{}
		for _, name := range a.Tools.Data {
			owner, ok := tool.ToolsetOf(name)
			if !ok {
				owner = name
			}
			if slices.Contains(previousSets, owner) && slices.Contains(a.Toolsets.Data, owner) {
				keep = append(keep, name)
			}
		}
		a.Tools = models.JSONB[[]string]{}
		if len(keep) > 0 {
			a.Tools = models.NewJSONB(keep)
		}
		if len(a.Toolsets.Data) == 0 {
			a.Toolsets = models.NewJSONB([]string{})
		}
	} else {
		if v, ok := f["tools"]; ok {
			var names []string
			if err := json.Unmarshal(v, &names); err != nil {
				return invalid("Field 'tools' must be a list of strings")
			}
			a.Toolsets = models.NewJSONB(tool.FromToolNames(names))
			a.Tools = models.NewJSONB(names)
		}
	}
	return nil
}

// slugField returns the requested slug ("" clears) and whether it is set.
func (f Fields) slugField() (*string, bool, error) {
	v, ok := f["slug"]
	if !ok {
		return nil, false, nil
	}
	var slug *string
	if err := json.Unmarshal(v, &slug); err != nil {
		return nil, true, invalid("Field 'slug' must be a string")
	}
	if slug != nil && *slug == "" {
		slug = nil
	}
	return slug, true, nil
}

// Create inserts a new team agent owned by owner. Fields may carry "id"
// and "slug". New agents start at team visibility; publishing is separate.
func Create(ctx context.Context, env *tool.Env, owner, teamID string, f Fields) (*models.Agent, error) {
	a := &models.Agent{ID: models.NewID(), Owner: &owner, TeamID: &teamID}
	if v, ok := f["id"]; ok {
		var id string
		if json.Unmarshal(v, &id) == nil && id != "" {
			if len(id) < 2 || len(id) > 67 || !idPattern.MatchString(id) {
				return nil, invalid("Field 'id' must be 2-67 lowercase letters, digits and hyphens")
			}
			// Team leads own the "team-" namespace (synthetic agents).
			if strings.HasPrefix(id, models.LeadAgentPrefix) {
				return nil, invalid(fmt.Sprintf("Field 'id' must not start with %q", models.LeadAgentPrefix))
			}
			a.ID = id
		}
	}
	if err := f.apply(a); err != nil {
		return nil, err
	}
	slug, _, err := f.slugField()
	if err != nil {
		return nil, err
	}
	a.Slug = slug
	if a.UpstreamID != nil && *a.UpstreamID != "" {
		var n int64
		if err := env.DB.WithContext(ctx).Model(&models.Agent{}).Where("upstream_id = ?", *a.UpstreamID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, bad("BadRequest", "Agent with this upstream ID already exists")
		}
	}
	vis := models.VisibilityTeam
	a.Visibility = &vis
	if err := Validate(ctx, env, a, nil); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	a.CreatedAt, a.UpdatedAt = now, now
	a.Version = version(a)
	err = env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(a)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return bad("AgentExists", fmt.Sprintf("Agent with ID '%s' already exists", a.ID))
		}
		// The owning team follows its own agent's content.
		return tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&models.TeamSubscription{TeamID: teamID, AgentID: a.ID, SubscribedAt: now}).Error
	})
	if err != nil {
		return nil, err
	}
	changed(a)
	return a, nil
}

// Update applies fields to an existing agent. With override, every
// editable field absent from f is reset; visibility is never changed here.
func Update(ctx context.Context, env *tool.Env, a *models.Agent, f Fields, override bool) (*models.Agent, error) {
	if override {
		full := Fields{}
		for k, v := range f {
			full[k] = v
		}
		for _, k := range Editable {
			if _, ok := full[k]; ok {
				continue
			}
			if _, legacy := full["tools"]; k == "toolsets" && legacy {
				continue
			}
			full[k] = json.RawMessage("null")
		}
		f = full
	}
	var next models.Agent
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAgent(tx, a.ID, &next); err != nil {
			return err
		}
		prev := next
		if err := f.apply(&next); err != nil {
			return err
		}
		if slug, ok, err := f.slugField(); err != nil {
			return err
		} else if ok {
			if prev.Slug != nil && (slug == nil || *slug != *prev.Slug) {
				return bad("SlugImmutable", "Slug cannot be changed once set")
			}
			next.Slug = slug
		}
		_, subChanging := f["sub_agents"]
		if err := validate(ctx, tx, env.LLM.Catalog(), &next, &prev); err != nil {
			return err
		}
		if next.IsPublic() && subChanging {
			if err := ensureSubAgentsPublic(ctx, tx, &next); err != nil {
				return err
			}
		}
		next.UpdatedAt = time.Now().UTC()
		next.Version = version(&next)
		return tx.Save(&next).Error
	})
	if err != nil {
		return nil, err
	}
	changed(&next)
	return &next, nil
}

// lockAgent reads the current row before merging or validating a state change.
func lockAgent(tx *gorm.DB, id string, a *models.Agent) error {
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(a, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrAgentNotFound
	}
	return err
}

// errBYOKPublic refuses a public agent on a BYOK model: other people's
// chats would spend the team's own key.
var errBYOKPublic = bad("BYOKModelNotPublic",
	"An agent using your team's own model key (BYOK) can't be public. Switch it to a platform model first.")

// validateBYOK keeps a BYOK model to its team's private agents. The key must
// exist when the model is chosen; a key removed later fails the agent's
// runs instead of blocking unrelated edits.
func validateBYOK(ctx context.Context, db *gorm.DB, a, prev *models.Agent, info *llm.ModelInfo) error {
	if a.TeamID == nil {
		return bad("BYOKModelUnavailable", "Only team agents can use a BYOK model")
	}
	if a.IsPublic() {
		return errBYOKPublic
	}
	if prev != nil && prev.Model == info.ID {
		return nil
	}
	keys, err := models.TeamLLMKeyProviders(ctx, db, *a.TeamID)
	if err != nil {
		return err
	}
	if !slices.Contains(keys, string(info.BYOK)) {
		return bad("BYOKKeyMissing", fmt.Sprintf("Add your %s key on the BYOK page to use %s", info.BYOK.Name(), info.Name))
	}
	return nil
}

// Validate checks and normalizes an agent before saving. prev is the stored
// version on updates (nil on create).
func Validate(ctx context.Context, env *tool.Env, a, prev *models.Agent) error {
	return validate(ctx, env.DB.WithContext(ctx), env.LLM.Catalog(), a, prev)
}

func validate(ctx context.Context, db *gorm.DB, cat *llm.Catalog, a, prev *models.Agent) error {
	if a.Model == "" {
		if m := cat.PickDefault(); m != nil {
			a.Model = m.ID
		}
	}
	info, err := cat.Get(a.Model)
	if err != nil {
		return bad("ModelNotFound", fmt.Sprintf("Model '%s' is not available", a.Model))
	}
	if info.BYOK != "" {
		if err := validateBYOK(ctx, db, a, prev, info); err != nil {
			return err
		}
	}
	a.Model = info.ID
	if a.ReasoningEffort != nil && *a.ReasoningEffort != "" && !llm.Effort(*a.ReasoningEffort).Valid() {
		return invalid("Field 'reasoning_effort' must be one of none, minimal, low, medium, high, xhigh, max")
	}
	if a.SystemPrompt != nil && h1Line.MatchString(*a.SystemPrompt) {
		return invalid("Field 'system_prompt' must not contain level-1 headings ('# ')")
	}
	for name, p := range map[string]*string{"sub_agent_prompt": a.SubAgentPrompt, "extra_prompt": a.ExtraPrompt} {
		if p != nil && h1h2Line.MatchString(*p) {
			return invalid(fmt.Sprintf("Field '%s' must not contain '# ' or '## ' headings", name))
		}
	}
	if a.Slug != nil {
		if len(*a.Slug) < 2 || len(*a.Slug) > 60 || !slugPattern.MatchString(*a.Slug) {
			return invalid("Field 'slug' must be 2-60 characters of lowercase letters, digits and hyphens")
		}
		// A slug may not equal another agent's id either: references
		// resolve ids first, and a look-alike slug must not shadow one.
		var n int64
		if err := db.Model(&models.Agent{}).Where("(slug = ? OR id = ?) AND id <> ?", *a.Slug, *a.Slug, a.ID).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return bad("SlugAlreadyExists", fmt.Sprintf("Slug '%s' is already in use", *a.Slug))
		}
	}
	if prev == nil {
		var n int64
		if err := db.Model(&models.Agent{}).Where("slug = ?", a.ID).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return bad("AgentExists", fmt.Sprintf("Agent ID '%s' is already used as a slug", a.ID))
		}
	}
	var had []string
	if prev != nil {
		had = prev.Toolsets.Data
	}
	if err := normalizeToolsets(db, a, had); err != nil {
		return err
	}
	var hadSubs []string
	if prev != nil {
		hadSubs = prev.SubAgents.Data
	}
	for _, ref := range a.SubAgents.Data {
		if ref == a.ID || a.Slug != nil && ref == *a.Slug {
			return bad("InvalidSubAgent", "An agent cannot be its own sub-agent")
		}
		if slices.Contains(hadSubs, ref) {
			// Stored references never block a save; call_agent re-checks
			// access at run time.
			continue
		}
		sub, err := models.GetAgentByIDOrSlug(ctx, db, ref)
		if errors.Is(err, models.ErrNotFound) || err == nil && sub.ArchivedAt != nil {
			return bad("InvalidSubAgent", fmt.Sprintf("Sub-agent '%s' not found", ref))
		}
		if err != nil {
			return err
		}
		// Another team's private agent is not reachable.
		if !sub.IsPublic() && (sub.TeamID == nil || a.TeamID == nil || *sub.TeamID != *a.TeamID) {
			return bad("InvalidSubAgent", fmt.Sprintf("Sub-agent '%s' not found", ref))
		}
	}
	var keep []string
	if prev != nil {
		keep = prev.Skills.Data
	}
	return normalizeSkills(ctx, db, a, keep)
}

// normalizeToolsets dedups the toolset list and rejects unknown names and
// newly enabled wallet toolsets on a team without wallets. Names the agent
// already had (in had) are never a reason to refuse a save: a retired
// toolset is dropped silently, and an enabled wallet toolset stays.
func normalizeToolsets(db *gorm.DB, a *models.Agent, had []string) error {
	if !a.Toolsets.Valid {
		return nil
	}
	known, unknown := tool.Normalize(a.Toolsets.Data)
	unknown = slices.DeleteFunc(unknown, func(n string) bool { return slices.Contains(had, n) })
	if len(unknown) > 0 {
		return bad("InvalidToolset", "Unknown toolsets: "+strings.Join(unknown, ", "))
	}
	if known == nil {
		known = []string{}
	}
	a.Toolsets = models.NewJSONB(known)
	needsWallet := slices.ContainsFunc(known, func(n string) bool {
		ts, ok := tool.Get(n)
		return ok && ts.Wallet && !slices.Contains(had, n)
	})
	if !needsWallet {
		return nil
	}
	var n int64
	if err := db.Table("team_wallets").Where("team_id = ?", a.TeamIDOr(models.SystemID)).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		// Key predates the web3/wallet flag split; kept for API stability.
		return bad("Web3ToolsRequireWallet", "This team has no crypto wallets, so wallet-operating web3 tools "+
			"cannot be enabled. Create a wallet first in the Crypto Wallets page.")
	}
	return nil
}

// normalizeSkills dedups the skill list and rejects unknown names, except
// names in keep (skills the agent had that were since deleted), which are
// dropped silently.
func normalizeSkills(ctx context.Context, db *gorm.DB, a *models.Agent, keep []string) error {
	if len(a.Skills.Data) == 0 {
		a.Skills = models.JSONB[[]string]{}
		return nil
	}
	if a.TeamID == nil {
		return bad("SkillsRequireTeam", "Only team agents can enable skills")
	}
	var names []string
	for _, n := range a.Skills.Data {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	var existing []string
	if err := db.WithContext(ctx).Model(&models.TeamSkill{}).
		Where("team_id = ? AND name IN ?", *a.TeamID, names).Pluck("name", &existing).Error; err != nil {
		return err
	}
	var out []string
	for _, n := range names {
		switch {
		case slices.Contains(existing, n):
			out = append(out, n)
		case !slices.Contains(keep, n):
			return bad("InvalidSkillName", fmt.Sprintf("Unknown skill '%s'. Use the team's skill list for valid names.", n))
		}
	}
	a.Skills = models.JSONB[[]string]{}
	if len(out) > 0 {
		a.Skills = models.NewJSONB(out)
	}
	return nil
}

// ensureSubAgentsPublic requires every sub-agent of a public agent to be a
// live public agent: guests can reach them through call_agent.
func ensureSubAgentsPublic(ctx context.Context, db *gorm.DB, a *models.Agent) error {
	var bad_ []string
	for _, ref := range a.SubAgents.Data {
		if ref == a.ID || a.Slug != nil && ref == *a.Slug {
			continue
		}
		sub, err := models.GetAgentByIDOrSlug(ctx, db, ref)
		if err != nil && !errors.Is(err, models.ErrNotFound) {
			return err
		}
		if sub == nil || sub.ArchivedAt != nil || !sub.IsPublic() {
			bad_ = append(bad_, ref)
		}
	}
	if len(bad_) > 0 {
		return bad("SubAgentsNotPublic", "All sub-agents of a public agent must be public themselves. Not public: "+strings.Join(bad_, ", "))
	}
	return nil
}

// ensureNotReferencedByPublic refuses hiding or archiving an agent a live
// public agent delegates to (by id or slug).
func ensureNotReferencedByPublic(ctx context.Context, db *gorm.DB, a *models.Agent) error {
	refs := []string{a.ID}
	if a.Slug != nil {
		refs = append(refs, *a.Slug)
	}
	q := db.WithContext(ctx).Model(&models.Agent{}).Select("id, name").
		Where("visibility >= ? AND archived_at IS NULL AND id <> ?", models.VisibilityPublic, a.ID)
	cond := db.Where("sub_agents @> ?", jsonList(refs[0]))
	for _, r := range refs[1:] {
		cond = cond.Or("sub_agents @> ?", jsonList(r))
	}
	var rows []struct {
		ID   string
		Name *string
	}
	if err := q.Where(cond).Order("id").Limit(5).Scan(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.ID
		if r.Name != nil && *r.Name != "" {
			names[i] = *r.Name
		}
	}
	return xerr.New(http.StatusConflict, "ReferencedByPublicAgent",
		"This agent is a sub-agent of public agent(s) and cannot be hidden, archived, or deleted while referenced: "+strings.Join(names, ", "))
}

func jsonList(s string) string {
	b, _ := json.Marshal([]string{s})
	return string(b)
}

// Archive hides an agent from lists and stops it from running.
func Archive(ctx context.Context, env *tool.Env, a *models.Agent) error {
	if a.ArchivedAt != nil {
		return nil
	}
	if err := ensureNotReferencedByPublic(ctx, env.DB, a); err != nil {
		return err
	}
	now := time.Now().UTC()
	if err := env.DB.WithContext(ctx).Model(a).Updates(map[string]any{"archived_at": now, "updated_at": now}).Error; err != nil {
		return err
	}
	a.ArchivedAt, a.UpdatedAt = &now, now
	changed(a)
	return nil
}

// Reactivate un-archives an agent. A public agent takes a public slot again.
func Reactivate(ctx context.Context, env *tool.Env, a *models.Agent) error {
	var next models.Agent
	revived := false
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAgent(tx, a.ID, &next); err != nil {
			return err
		}
		if next.ArchivedAt == nil {
			return nil
		}
		next.ArchivedAt = nil
		if next.IsPublic() {
			if llm.IsBYOK(next.Model) {
				return errBYOKPublic
			}
			if err := ensureSubAgentsPublic(ctx, tx, &next); err != nil {
				return err
			}
			if next.TeamID != nil {
				if err := ensurePublicSlot(tx, *next.TeamID); err != nil {
					return err
				}
			}
		}
		revived = true
		next.UpdatedAt = time.Now().UTC()
		return tx.Model(&next).Updates(map[string]any{"archived_at": nil, "updated_at": next.UpdatedAt}).Error
	})
	if err != nil {
		return err
	}
	*a = next
	if revived {
		changed(a)
	}
	return nil
}

// ensurePublicSlot locks the team row and refuses when its live public
// agents already fill the limit.
func ensurePublicSlot(tx *gorm.DB, teamID string) error {
	var team models.Team
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Limit(1).Find(&team, "id = ?", teamID).Error
	if err != nil {
		return err
	}
	if team.ID == "" {
		return xerr.New(http.StatusNotFound, "TeamNotFound", fmt.Sprintf("Team %s not found", teamID))
	}
	var n int64
	if err := tx.Model(&models.Agent{}).Where("team_id = ? AND visibility >= ? AND archived_at IS NULL",
		teamID, models.VisibilityPublic).Count(&n).Error; err != nil {
		return err
	}
	if int(n) >= team.PublicAgentLimit {
		return xerr.New(http.StatusForbidden, "PublicAgentLimitReached",
			fmt.Sprintf("Team has reached its public agent limit (%d)", team.PublicAgentLimit))
	}
	return nil
}

// PublicInfo is the publish form. Only present fields are written.
type PublicInfo struct {
	Description     *string               `json:"description"`
	ExternalWebsite *string               `json:"external_website"`
	Ticker          *string               `json:"ticker"`
	TokenAddress    *string               `json:"token_address"`
	TokenPool       *string               `json:"token_pool"`
	ExampleIntro    *string               `json:"example_intro"`
	Examples        []models.AgentExample `json:"examples"`
	Tags            []string              `json:"tags"`
	PublicExtra     map[string]any        `json:"public_extra"`
}

func (p *PublicInfo) validate() error {
	for _, c := range []struct {
		v   *string
		n   int
		key string
	}{{p.Ticker, 10, "ticker"}, {p.TokenAddress, 66, "token_address"}, {p.TokenPool, 66, "token_pool"},
		{p.ExampleIntro, 2000, "example_intro"}, {p.Description, 2000, "description"}} {
		if c.v != nil && len([]rune(*c.v)) > c.n {
			return invalid(fmt.Sprintf("Field '%s' must be at most %d characters", c.key, c.n))
		}
	}
	if len(p.Examples) > 6 {
		return invalid("Field 'examples' allows at most 6 items")
	}
	if len(p.Tags) > 10 {
		return invalid("Field 'tags' allows at most 10 items")
	}
	return nil
}

// Publish makes an agent public after applying the publish form.
func Publish(ctx context.Context, env *tool.Env, a *models.Agent, info PublicInfo) (*models.Agent, error) {
	if err := info.validate(); err != nil {
		return nil, err
	}
	var next models.Agent
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAgent(tx, a.ID, &next); err != nil {
			return err
		}
		if next.TeamID == nil {
			return bad("AgentHasNoTeam", "Only team-owned agents can be published")
		}
		if llm.IsBYOK(next.Model) {
			return errBYOKPublic
		}
		if err := ensureSubAgentsPublic(ctx, tx, &next); err != nil {
			return err
		}
		// Re-publishing keeps the agent's own slot.
		if !next.IsPublic() {
			if err := ensurePublicSlot(tx, *next.TeamID); err != nil {
				return err
			}
		}
		applyPublicInfo(&next, info)
		vis := models.VisibilityPublic
		next.Visibility = &vis
		now := time.Now().UTC()
		next.PublicInfoUpdatedAt, next.UpdatedAt = &now, now
		return tx.Save(&next).Error
	})
	if err != nil {
		return nil, err
	}
	changed(&next)
	return &next, nil
}

func applyPublicInfo(a *models.Agent, p PublicInfo) {
	set := func(dst **string, v *string) {
		if v != nil {
			*dst = v
		}
	}
	set(&a.Description, p.Description)
	set(&a.ExternalWebsite, p.ExternalWebsite)
	set(&a.Ticker, p.Ticker)
	set(&a.TokenAddress, p.TokenAddress)
	set(&a.TokenPool, p.TokenPool)
	set(&a.ExampleIntro, p.ExampleIntro)
	if p.Examples != nil {
		a.Examples = models.NewJSONB(p.Examples)
	}
	if p.Tags != nil {
		a.Tags = p.Tags
	}
	if p.PublicExtra != nil {
		a.PublicExtra = models.NewJSONB(p.PublicExtra)
	}
}

// Unpublish returns an agent to team visibility and drops its subscribers
// (feed rows stay).
func Unpublish(ctx context.Context, env *tool.Env, a *models.Agent) (*models.Agent, error) {
	if err := ensureNotReferencedByPublic(ctx, env.DB, a); err != nil {
		return nil, err
	}
	next := *a
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		vis := models.VisibilityTeam
		next.Visibility = &vis
		next.UpdatedAt = time.Now().UTC()
		if err := tx.Model(&next).Updates(map[string]any{"visibility": vis, "updated_at": next.UpdatedAt}).Error; err != nil {
			return err
		}
		return tx.Where("agent_id = ?", a.ID).Delete(&models.TeamSubscription{}).Error
	})
	if err != nil {
		return nil, err
	}
	changed(&next)
	return &next, nil
}

// version hashes the agent's configuration so clients can detect changes.
func version(a *models.Agent) *string {
	cfg := *a
	cfg.Version, cfg.CreatedAt, cfg.UpdatedAt, cfg.Statistics, cfg.Assets = nil, time.Time{}, time.Time{}, models.JSONB[map[string]any]{}, models.JSONB[map[string]any]{}
	b, _ := json.Marshal(struct {
		models.Agent
		Selected []string `json:"selected_tools,omitempty"`
	}{cfg, cfg.Tools.Data})
	sum := sha256.Sum256(b)
	v := hex.EncodeToString(sum[:])
	return &v
}
