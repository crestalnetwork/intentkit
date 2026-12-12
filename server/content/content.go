// Package content serves agents' published content: activities and posts,
// the per-team feeds they fan out to, team subscriptions and share links.
//
// Content rows store only the agent id; the agent's display name and
// picture are joined in at read time, so every listing is one query.
package content

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/hack-fan/x/xerr"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
)

// AgentInfo is the agent display info attached to content rows.
type AgentInfo struct {
	AgentName    *string `json:"agent_name"`
	AgentPicture *string `json:"agent_picture"`
}

// Activity is an activity with its agent's display info.
type Activity struct {
	models.AgentActivity
	AgentInfo
}

// Post is a full post with its agent's display info. The agent's access
// fields come with it, so access checks need no second query.
type Post struct {
	models.AgentPost
	AgentInfo
	AgentTeamID     *string    `json:"-"`
	AgentVisibility *int       `json:"-"`
	AgentArchivedAt *time.Time `json:"-"`
}

// Public reports whether the post's agent is published and not archived.
func (p *Post) Public() bool {
	return p.AgentVisibility != nil && *p.AgentVisibility >= models.VisibilityPublic && p.AgentArchivedAt == nil
}

// AccessibleTo reports whether a team may read the post: its own agents'
// posts and public agents' posts.
func (p *Post) AccessibleTo(teamID string) bool {
	return (p.AgentTeamID != nil && *p.AgentTeamID == teamID) || p.Public()
}

// PostBrief is a post without its body. Excerpt falls back to the first
// 500 characters of the markdown.
type PostBrief struct {
	ID        string             `json:"id"`
	AgentID   string             `json:"agent_id"`
	Title     string             `json:"title"`
	Cover     *string            `json:"cover"`
	Slug      *string            `json:"slug"`
	Excerpt   *string            `json:"excerpt"`
	Tags      models.StringArray `json:"tags"`
	CreatedAt time.Time          `json:"created_at"`
	AgentInfo
}

// Errors.
var (
	ErrPostNotFound  = xerr.New(http.StatusNotFound, "NotFound", "Post not found")
	ErrAgentNotFound = xerr.New(http.StatusNotFound, "NotFound", "Agent not found")
	errBadCursor     = xerr.New(http.StatusBadRequest, "InvalidCursor", "Malformed cursor")
)

// Column lists. The agent join is a LEFT JOIN: content of a deleted agent
// still lists, without display info.
const (
	activityColumns = "agent_activities.*, agents.name AS agent_name, agents.picture AS agent_picture"
	postColumns     = "agent_posts.*, agents.name AS agent_name, agents.picture AS agent_picture, " +
		"agents.team_id AS agent_team_id, agents.visibility AS agent_visibility, agents.archived_at AS agent_archived_at"
	briefColumns = "agent_posts.id, agent_posts.agent_id, agent_posts.title, agent_posts.cover, agent_posts.slug, " +
		"COALESCE(agent_posts.excerpt, left(agent_posts.markdown, 500)) AS excerpt, COALESCE(agent_posts.tags, '{}') AS tags, " +
		"agent_posts.created_at, " +
		"agents.name AS agent_name, agents.picture AS agent_picture"
	joinActivityAgent = "LEFT JOIN agents ON agents.id = agent_activities.agent_id"
	joinPostAgent     = "LEFT JOIN agents ON agents.id = agent_posts.agent_id"
)

// ListActivities returns the latest activities, of one agent or (agentID
// "") of all agents, newest first.
func ListActivities(ctx context.Context, db *gorm.DB, agentID string, limit int) ([]Activity, error) {
	q := db.WithContext(ctx).Table("agent_activities").Select(activityColumns).Joins(joinActivityAgent)
	if agentID != "" {
		q = q.Where("agent_activities.agent_id = ?", agentID)
	}
	rows := []Activity{}
	err := q.Order("agent_activities.created_at DESC").Limit(limit).Scan(&rows).Error
	return rows, err
}

// ListPostBriefs returns the latest posts, of one agent or (agentID "") of
// all agents, newest first, without their bodies.
func ListPostBriefs(ctx context.Context, db *gorm.DB, agentID string, limit int) ([]PostBrief, error) {
	q := db.WithContext(ctx).Table("agent_posts").Select(briefColumns).Joins(joinPostAgent)
	if agentID != "" {
		q = q.Where("agent_posts.agent_id = ?", agentID)
	}
	rows := []PostBrief{}
	err := q.Order("agent_posts.created_at DESC").Limit(limit).Scan(&rows).Error
	return rows, err
}

func getPost(ctx context.Context, db *gorm.DB, where string, args ...any) (*Post, error) {
	var rows []Post
	err := db.WithContext(ctx).Table("agent_posts").Select(postColumns).Joins(joinPostAgent).
		Where(where, args...).Limit(1).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrPostNotFound
	}
	p := &rows[0]
	if p.Tags == nil {
		p.Tags = models.StringArray{}
	}
	return p, nil
}

// GetPost loads a post with its agent's display info, or ErrPostNotFound.
func GetPost(ctx context.Context, db *gorm.DB, id string) (*Post, error) {
	return getPost(ctx, db, "agent_posts.id = ?", id)
}

// GetPostBySlug loads an agent's post by slug, or ErrPostNotFound.
func GetPostBySlug(ctx context.Context, db *gorm.DB, agentID, slug string) (*Post, error) {
	return getPost(ctx, db, "agent_posts.agent_id = ? AND agent_posts.slug = ?", agentID, slug)
}

// Accessible reports whether a team may read an agent's content: its own
// agents, and public agents of other teams that are not archived.
func Accessible(a *models.Agent, teamID string) bool {
	return (a.TeamID != nil && *a.TeamID == teamID) || a.IsPublic()
}

// agentColumns are the agent fields access checks and display need (not
// the prompts and configs).
const agentColumns = "id, slug, team_id, visibility, archived_at, name, picture"

// findAgent loads an agent's access and display fields by id (with bySlug,
// by id or slug, preferring the id); nil when missing.
func findAgent(ctx context.Context, db *gorm.DB, ref string, bySlug bool) (*models.Agent, error) {
	q := db.WithContext(ctx).Select(agentColumns)
	if bySlug {
		q = q.Where("id = ? OR slug = ?", ref, ref).Order(models.IDFirst(ref))
	} else {
		q = q.Where("id = ?", ref)
	}
	var rows []models.Agent
	if err := q.Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// AccessibleAgent loads an agent (id or slug) the team may read, or
// ErrAgentNotFound. Only access and display fields are loaded.
func AccessibleAgent(ctx context.Context, db *gorm.DB, ref, teamID string) (*models.Agent, error) {
	a, err := findAgent(ctx, db, ref, true)
	if err != nil {
		return nil, err
	}
	if a == nil || !Accessible(a, teamID) {
		return nil, ErrAgentNotFound
	}
	return a, nil
}

// Feeds.

// FeedPage is one page of a team feed. NextCursor is set when more items
// follow.
type FeedPage[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// Feed cursors are "<created_at RFC 3339>|<item id>", the position of the
// last item of the previous page. They are opaque to clients.
func parseCursor(cursor string) (time.Time, string, error) {
	ts, id, ok := strings.Cut(cursor, "|")
	if !ok {
		return time.Time{}, "", errBadCursor
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}, "", errBadCursor
	}
	return t, id, nil
}

func buildCursor(t time.Time, id string) *string {
	s := t.UTC().Format(time.RFC3339Nano) + "|" + id
	return &s
}

// feedSource names a feed table, its content table and the columns read.
type feedSource struct {
	feed, idCol, content, columns string
}

var (
	activityFeed = feedSource{"team_activity_feed", "activity_id", "agent_activities", activityColumns}
	postFeed     = feedSource{"team_post_feed", "post_id", "agent_posts", briefColumns}
)

// feed returns a page of a team's feed rows joined with the content and
// the agent, newest first. Items of agents the team can no longer read (a
// subscribed agent that was unpublished or archived) are left out. key
// gives an item's position for the next cursor.
func feed[T any](ctx context.Context, db *gorm.DB, src feedSource, teamID string, limit int, cursor string,
	key func(*T) (time.Time, string)) (*FeedPage[T], error) {
	q := db.WithContext(ctx).Table(src.feed+" f").Select(src.columns).
		Joins("JOIN "+src.content+" ON "+src.content+".id = f."+src.idCol).
		Joins("JOIN agents ON agents.id = f.agent_id").
		Where("f.team_id = ?", teamID).
		Where("(agents.team_id = ? OR (agents.visibility >= ? AND agents.archived_at IS NULL))", teamID, models.VisibilityPublic)
	if cursor != "" {
		t, id, err := parseCursor(cursor)
		if err != nil {
			return nil, err
		}
		// The plain created_at bound lets the (team_id, created_at) index
		// start at the cursor instead of the newest row.
		q = q.Where("f.created_at <= ? AND (f.created_at, f."+src.idCol+") < (?, ?)", t, t, id)
	}
	rows := []T{}
	if err := q.Order("f.created_at DESC, f." + src.idCol + " DESC").Limit(limit + 1).Scan(&rows).Error; err != nil {
		return nil, err
	}
	page := &FeedPage[T]{Items: rows}
	if len(rows) > limit {
		page.Items = rows[:limit]
		page.NextCursor = buildCursor(key(&page.Items[limit-1]))
	}
	return page, nil
}

// ActivityFeed returns a page of a team's activity feed.
func ActivityFeed(ctx context.Context, db *gorm.DB, teamID string, limit int, cursor string) (*FeedPage[Activity], error) {
	return feed(ctx, db, activityFeed, teamID, limit, cursor, func(a *Activity) (time.Time, string) { return a.CreatedAt, a.ID })
}

// PostFeed returns a page of a team's post feed.
func PostFeed(ctx context.Context, db *gorm.DB, teamID string, limit int, cursor string) (*FeedPage[PostBrief], error) {
	return feed(ctx, db, postFeed, teamID, limit, cursor, func(p *PostBrief) (time.Time, string) { return p.CreatedAt, p.ID })
}
