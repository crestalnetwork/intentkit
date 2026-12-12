package agents

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/textutil"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// The curated public agents ship with the server: each Markdown file under
// public/ is one agent, named by its slug, with YAML front matter for its
// settings and the body for its system prompt. SyncPublic writes them at
// startup, owned by the predefined team; being public, their content
// reaches the public feed.
//
//go:embed public
var publicFS embed.FS

// publicIDPrefix plus the slug is a curated agent's id.
const publicIDPrefix = "public-"

// publicDef is one definition. The front matter is decoded strictly: an
// unknown key fails the file instead of being dropped, so a typo or a
// retired field cannot sit unnoticed.
type publicDef struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Tags        []string `yaml:"tags"`
	// Model is a catalog id; empty takes the deployment's default model.
	Model          string `yaml:"model"`
	SearchInternet bool   `yaml:"search_internet"`
	// Tools names the individual registry tools bound to this specialist.
	Tools []string `yaml:"tools"`

	Slug   string `yaml:"-"` // the file name
	prompt string
}

func parsePublicDef(name string, b []byte) (*publicDef, error) {
	meta, body, err := textutil.SplitFrontMatter(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var d publicDef
	if err := yaml.UnmarshalWithOptions([]byte(meta), &d, yaml.Strict()); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	switch {
	case d.Name == "":
		return nil, fmt.Errorf("%s: name is required", name)
	case d.Description == "":
		return nil, fmt.Errorf("%s: description is required", name)
	case body == "":
		return nil, fmt.Errorf("%s: the body (system prompt) is empty", name)
	}
	for _, toolName := range d.Tools {
		if _, ok := tool.ToolsetOf(toolName); !ok {
			return nil, fmt.Errorf("%s: unknown tool %q", name, toolName)
		}
	}
	d.Slug, d.prompt = strings.TrimSuffix(name, ".md"), body
	return &d, nil
}

// loadPublicDefs parses every definition. The files are embedded at build
// time and tested, so any bad one fails the whole load rather than syncing
// a partial set (which would archive the agents left out).
func loadPublicDefs(fsys fs.FS) ([]*publicDef, error) {
	var defs []*publicDef
	seen := map[string]bool{}
	err := fs.WalkDir(fsys, "public", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		d, err := parsePublicDef(path.Base(p), b)
		if err != nil {
			return err
		}
		if seen[d.Slug] {
			return fmt.Errorf("%s: another definition has the same file name", p)
		}
		seen[d.Slug] = true
		defs = append(defs, d)
		return nil
	})
	if err == nil && len(defs) == 0 {
		return nil, fmt.Errorf("public agent definitions are empty")
	}
	return defs, err
}

// PublicSync counts what SyncPublic changed.
type PublicSync struct {
	Created, Updated, Archived, Failed int
}

// SyncPublic brings the curated public agents in line with the shipped
// definitions. New ones are created and changed ones rewritten; one whose
// file is gone, or whose model this deployment cannot run, is archived,
// and revived once its model is back. A definition that fails validation
// (say its slug is taken by another team's agent) is logged and skipped.
func SyncPublic(ctx context.Context, env *tool.Env) (PublicSync, error) {
	defs, err := loadPublicDefs(publicFS)
	if err != nil {
		return PublicSync{}, err
	}
	return syncPublicDefs(ctx, env, defs)
}

func syncPublicDefs(ctx context.Context, env *tool.Env, defs []*publicDef) (PublicSync, error) {
	if err := models.EnsureBuiltinTeam(ctx, env.DB, models.PredefinedID); err != nil {
		return PublicSync{}, err
	}
	var res PublicSync
	var updated []*models.Agent
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Serialize starters even when there are no agent rows yet. Ordinary
		// publishes lock their agent before their team, so avoid taking a team lock here.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('intentkit:sync-public-agents', 0))").Error; err != nil {
			return err
		}
		if err := tx.Exec("INSERT INTO teams (id, name) VALUES (?, ?) ON CONFLICT DO NOTHING", models.PublicTeamID, models.PublicTeamID).Error; err != nil {
			return err
		}
		var stored []models.Agent
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("owner = ? AND (team_id = ? OR team_id IS NULL)", models.PredefinedID, models.PredefinedID).Order("id").Find(&stored).Error; err != nil {
			return err
		}
		bySlug := make(map[string]*models.Agent, len(stored))
		for i := range stored {
			if slug := stored[i].Slug; slug != nil {
				bySlug[*slug] = &stored[i]
			}
		}
		var subscriptions []models.TeamSubscription
		for _, d := range defs {
			prev := bySlug[d.Slug]
			next, written, err := writePublicDef(ctx, env, tx, d, prev)
			if e, ok := xerr.As(err); ok && e.Key == "ModelNotFound" {
				if d.Model == "" { // A replica without a default model must not unpublish the fleet's agents.
					delete(bySlug, d.Slug)
				}
				env.Log.Info("public agent model unavailable", zap.String("slug", d.Slug), zap.String("model", d.Model))
				continue
			}
			delete(bySlug, d.Slug)
			if err != nil {
				if _, ok := xerr.As(err); !ok {
					return err
				}
				env.Log.Warn("skip invalid public agent", zap.String("slug", d.Slug), zap.Error(err))
				res.Failed++
				continue
			}
			subscriptions = append(subscriptions, models.TeamSubscription{TeamID: models.PublicTeamID, AgentID: next.ID})
			if written {
				updated = append(updated, next)
				if prev == nil {
					res.Created++
				} else {
					res.Updated++
				}
			}
		}
		if len(subscriptions) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&subscriptions).Error; err != nil {
				return err
			}
		}
		for _, a := range bySlug {
			if a.ArchivedAt != nil {
				continue
			}
			if err := ensureNotReferencedByPublic(ctx, tx, a); err != nil {
				if _, ok := xerr.As(err); !ok {
					return err
				}
				env.Log.Warn("archiving referenced curated agent", zap.String("agent", a.ID), zap.Error(err))
			}
			now := time.Now().UTC()
			if err := tx.Model(a).Updates(map[string]any{"archived_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
			a.ArchivedAt = &now
			updated = append(updated, a)
			res.Archived++
		}
		return nil
	})
	if err != nil {
		return PublicSync{}, err
	}
	for _, a := range updated {
		changed(a)
	}
	return res, nil
}

// writePublicDef saves d over prev (nil to create) and reports whether it
// wrote; an unchanged definition writes nothing.
func writePublicDef(ctx context.Context, env *tool.Env, tx *gorm.DB, d *publicDef, prev *models.Agent) (*models.Agent, bool, error) {
	owner := models.PredefinedID
	next := models.Agent{ID: publicIDPrefix + d.Slug, Owner: &owner, TeamID: &owner}
	if prev != nil {
		next = *prev
	}
	vis := models.VisibilityPublic
	next.Slug, next.Name, next.Description = &d.Slug, &d.Name, &d.Description
	next.Tags, next.Model, next.SearchInternet = d.Tags, d.Model, &d.SearchInternet
	next.SystemPrompt, next.Toolsets = &d.prompt, models.NewJSONB(tool.FromToolNames(d.Tools))
	next.TeamID, next.Visibility, next.ArchivedAt = &owner, &vis, nil
	next.Tools = models.NewJSONB(d.Tools)
	next.SubAgents = models.JSONB[[]string]{}
	next.Skills = models.JSONB[[]string]{}
	if err := validate(ctx, tx, env.LLM.Catalog(), &next, prev); err != nil {
		return nil, false, err
	}
	// Hash the stored row itself, not its saved version, so a row edited
	// behind the definition's back is rewritten too.
	v := version(&next)
	if prev != nil && slices.Equal(prev.Tools.Data, d.Tools) && *version(prev) == *v {
		return &next, false, nil
	}
	now := time.Now().UTC()
	next.Version, next.UpdatedAt = v, now
	q := tx
	if prev == nil {
		next.CreatedAt = now
		q = q.Clauses(clause.OnConflict{DoNothing: true}).Create(&next)
	} else {
		q = q.Save(&next)
	}
	if q.Error != nil {
		return nil, false, q.Error
	}
	if q.RowsAffected == 0 {
		return nil, false, bad("AgentExists", fmt.Sprintf("Agent ID %q is already in use", next.ID))
	}
	return &next, true, nil
}
