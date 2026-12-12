package lead

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// feedLimit is how many feed items the content tools show.
const feedLimit = 20

// author renders an item's agent as its name, else its id.
func author(info content.AgentInfo, id string) string {
	if info.AgentName != nil && *info.AgentName != "" {
		return *info.AgentName
	}
	return id
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// optionalLine renders "label: value" for a set value.
func optionalLine(lines []string, label string, v *string) []string {
	if v != nil && *v != "" {
		lines = append(lines, label+": "+*v)
	}
	return lines
}

// postMeta renders a post's optional fields.
func postMeta(lines []string, slug, excerpt *string, tags []string, cover *string) []string {
	lines = optionalLine(lines, "Slug", slug)
	lines = optionalLine(lines, "Excerpt", excerpt)
	if len(tags) > 0 {
		lines = append(lines, "Tags: "+strings.Join(tags, ", "))
	}
	return optionalLine(lines, "Cover", cover)
}

func (l *Lead) contentTools(t *leadTools) {
	t.recentActivities = teamTool(tool.Spec{
		Name:        "lead_recent_team_activities",
		Title:       "Recent Team Activities",
		Description: "Retrieve the team's 20 most recent activities from all subscribed agents.",
		Parallel:    true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		page, err := content.ActivityFeed(ctx, l.env.DB, teamID, feedLimit, "")
		if err != nil {
			return tool.Result{}, err
		}
		if len(page.Items) == 0 {
			return tool.Text("No recent activities found in the team feed."), nil
		}
		lines := []string{fmt.Sprintf("Found %d recent team activities:", len(page.Items))}
		for i, a := range page.Items {
			lines = append(lines, fmt.Sprintf("\n--- Activity %d (ID: %s) ---", i+1, a.ID),
				"Agent: "+author(a.AgentInfo, a.AgentID),
				"Created: "+iso(a.CreatedAt),
				"Text: "+a.Text)
			if len(a.Images) > 0 {
				lines = append(lines, "Images: "+strings.Join(a.Images, ", "))
			}
			lines = optionalLine(lines, "Video", a.Video)
			lines = optionalLine(lines, "Link", a.Link)
			lines = optionalLine(lines, "Related Post ID", a.PostID)
		}
		return tool.Text(strings.Join(lines, "\n")), nil
	})

	t.recentPosts = teamTool(tool.Spec{
		Name:  "lead_recent_team_posts",
		Title: "Recent Team Posts",
		Description: "Retrieve the team's 20 most recent posts (titles and excerpts, no full content). " +
			"Use lead_get_post to read full content of a specific post.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		page, err := content.PostFeed(ctx, l.env.DB, teamID, feedLimit, "")
		if err != nil {
			return tool.Result{}, err
		}
		if len(page.Items) == 0 {
			return tool.Text("No recent posts found in the team feed."), nil
		}
		lines := []string{fmt.Sprintf("Found %d recent team posts:", len(page.Items))}
		for i, p := range page.Items {
			lines = append(lines, fmt.Sprintf("\n--- Post %d (ID: %s) ---", i+1, p.ID),
				"Agent: "+author(p.AgentInfo, p.AgentID),
				"Title: "+p.Title,
				"Created: "+iso(p.CreatedAt))
			lines = postMeta(lines, p.Slug, p.Excerpt, p.Tags, p.Cover)
		}
		return tool.Text(strings.Join(lines, "\n")), nil
	})

	t.getPost = teamTool(tool.Spec{
		Name:        "lead_get_post",
		Title:       "Get Post",
		Description: "Get the full content of a post by its ID.",
		Parallel:    true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in struct {
		PostID string `json:"post_id" description:"The ID of the post to retrieve"`
	}) (tool.Result, error) {
		notFound := tool.Text(fmt.Sprintf("Post with ID '%s' not found.", in.PostID))
		p, err := content.GetPost(ctx, l.env.DB, in.PostID)
		if errors.Is(err, content.ErrPostNotFound) {
			return notFound, nil
		}
		if err != nil {
			return tool.Result{}, err
		}
		// The team reads its own agents' posts and public agents' posts
		// (the ones its feed shows); others read as missing.
		var readable bool
		if err := l.env.DB.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM agents WHERE id = ?
			AND (team_id = ? OR (visibility >= ? AND archived_at IS NULL)))`,
			p.AgentID, teamID, models.VisibilityPublic).Scan(&readable).Error; err != nil {
			return tool.Result{}, err
		}
		if !readable {
			return notFound, nil
		}
		lines := []string{
			fmt.Sprintf("Post (ID: %s)", p.ID),
			"Agent: " + author(p.AgentInfo, p.AgentID),
			"Title: " + p.Title,
			"Created: " + iso(p.CreatedAt),
		}
		lines = postMeta(lines, p.Slug, p.Excerpt, p.Tags, p.Cover)
		lines = append(lines, "\n"+p.Markdown)
		return tool.Text(strings.Join(lines, "\n")), nil
	})
}
