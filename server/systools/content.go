package systools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// ActivityHook is called after an activity is published, with the teams it
// was fanned out to (used for channel pushes). Set at startup.
var ActivityHook func(ctx context.Context, a *models.AgentActivity, teams []string)

// activityPushTimeout bounds a background channel push.
const activityPushTimeout = 2 * time.Minute

// PublishActivity saves an activity, fans it out to the feeds and pushes it
// to the subscribed teams' channels in the background. The push gets a
// fresh context: it must not keep the caller's run state alive.
func PublishActivity(ctx context.Context, db *gorm.DB, a *models.AgentActivity) error {
	teams, err := models.CreateActivity(ctx, db, a)
	if err != nil {
		return err
	}
	if hook := ActivityHook; hook != nil && len(teams) > 0 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), activityPushTimeout)
			defer cancel()
			hook(ctx, a, teams)
		}()
	}
	return nil
}

// errNotOwnTeam refuses identity-bearing actions for guests.
func ensureOwnTeam(s *tool.Scope, name string) error {
	if !s.IsOwnTeam {
		return fmt.Errorf("%s is not allowed in this conversation: it acts with the agent's identity and can only be used by the agent's own team", name)
	}
	return nil
}

type createActivityInput struct {
	Text   string   `json:"text" description:"Activity content, plain text, max 280 bytes"`
	Images []string `json:"images,omitempty" description:"Image URLs"`
	Video  string   `json:"video,omitempty" description:"Video URL"`
	Link   string   `json:"link,omitempty" description:"URL to share"`
}

var createActivity = tool.New(tool.Spec{
	Name:  "create_activity",
	Title: "Create Activity",
	Description: "Publish an activity to your public timeline. " +
		"IMPORTANT: Only use this tool when the user EXPLICITLY asks you to create, publish, or post an activity. " +
		"Do NOT call this on your own initiative, even to log or summarize what you did.",
	TeamOnly: true,
}, func(ctx context.Context, in createActivityInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	if err := ensureOwnTeam(s, "create_activity"); err != nil {
		return tool.Result{}, err
	}
	if len(in.Text) > 280 {
		return tool.Result{}, errors.New("validation error: text must be at most 280 bytes")
	}
	if len(in.Images) > 4 {
		return tool.Result{}, errors.New("validation error: at most 4 images")
	}
	if in.Link != "" && !strings.HasPrefix(in.Link, "http://") && !strings.HasPrefix(in.Link, "https://") {
		return tool.Result{}, errors.New("validation error: link must start with http:// or https://")
	}
	a := &models.AgentActivity{AgentID: s.Agent.ID, Text: in.Text, Video: optional(in.Video), Link: optional(in.Link)}
	if len(in.Images) > 0 {
		a.Images = in.Images
	}
	if in.Link != "" {
		if meta := fetchLinkMeta(ctx, s.Env.Guarded, in.Link); meta != nil {
			a.LinkMeta = models.NewJSONB(meta)
		}
	}
	if err := PublishActivity(ctx, s.Env.DB, a); err != nil {
		return tool.Result{}, fmt.Errorf("failed to create activity: %w", err)
	}
	return tool.Text("Activity created successfully with ID: " + a.ID), nil
})

var recentActivities = tool.New(tool.Spec{
	Name:        "recent_activities",
	Title:       "Recent Activities",
	Description: "Retrieve your 10 most recent activities.",
	Parallel:    true,
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	acts, err := models.RecentActivities(ctx, s.Env.DB, s.Agent.ID, 10)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to retrieve recent activities: %w", err)
	}
	if len(acts) == 0 {
		return tool.Text("No recent activities found."), nil
	}
	lines := []string{fmt.Sprintf("Found %d recent activities:", len(acts))}
	for i, a := range acts {
		lines = append(lines, fmt.Sprintf("\n--- Activity %d (ID: %s) ---", i+1, a.ID),
			"Created: "+a.CreatedAt.UTC().Format(time.RFC3339), "Text: "+a.Text)
		if len(a.Images) > 0 {
			lines = append(lines, "Images: "+strings.Join(a.Images, ", "))
		}
		if a.Video != nil {
			lines = append(lines, "Video: "+*a.Video)
		}
		if a.PostID != nil {
			lines = append(lines, "Related Post ID: "+*a.PostID)
		}
	}
	return tool.Text(strings.Join(lines, "\n")), nil
})

type createPostInput struct {
	Title    string   `json:"title" description:"Post title"`
	Markdown string   `json:"markdown" description:"Post body in markdown. Omit h1 title; use h2 for sections."`
	Slug     string   `json:"slug" description:"Unique URL slug (letters, digits, hyphens), max 60 characters"`
	Excerpt  string   `json:"excerpt" description:"Short summary, max 200 chars"`
	Tags     []string `json:"tags" description:"Tags, max 3"`
	Cover    string   `json:"cover,omitempty" description:"Cover image URL"`
}

// truncateSlug cuts an overlong slug, preferring a hyphen boundary that
// keeps at least half the budget.
func truncateSlug(slug string) string {
	if len(slug) <= models.PostSlugMaxLength {
		return slug
	}
	cut := slug[:models.PostSlugMaxLength]
	if i := strings.LastIndexByte(cut, '-'); i >= models.PostSlugMaxLength/2 {
		return strings.TrimRight(cut[:i], "-")
	}
	if t := strings.TrimRight(cut, "-"); t != "" {
		return t
	}
	return cut
}

func validSlug(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

var createPost = tool.New(tool.Spec{
	Name:        "create_post",
	Title:       "Create Post",
	Description: "Create a post with title, markdown body, and optional cover image.",
	TeamOnly:    true,
}, func(ctx context.Context, in createPostInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	if err := ensureOwnTeam(s, "create_post"); err != nil {
		return tool.Result{}, err
	}
	if len([]rune(in.Title)) > 200 || len([]rune(in.Excerpt)) > 200 || len(in.Cover) > 1000 {
		return tool.Result{}, errors.New("validation error: title and excerpt are limited to 200 characters, cover to 1000")
	}
	if !validSlug(in.Slug) {
		return tool.Result{}, errors.New("validation error: slug may contain only letters, digits and hyphens")
	}
	var tags []string
	for _, t := range in.Tags {
		if t = strings.TrimSpace(t); t != "" && len(tags) < models.PostMaxTags {
			tags = append(tags, t)
		}
	}
	slug := truncateSlug(in.Slug)
	p := &models.AgentPost{AgentID: s.Agent.ID, Title: in.Title, Markdown: in.Markdown,
		Cover: optional(in.Cover), Slug: &slug, Excerpt: optional(in.Excerpt), Tags: models.StringArray(tags)}
	if p.Tags == nil {
		p.Tags = models.StringArray{}
	}
	if err := models.CreatePost(ctx, s.Env.DB, p); err != nil {
		return tool.Result{}, fmt.Errorf("failed to create post: %w", err)
	}
	postID := p.ID
	act := &models.AgentActivity{AgentID: s.Agent.ID, Text: "Published a new post: " + in.Title, PostID: &postID}
	if err := PublishActivity(ctx, s.Env.DB, act); err != nil {
		s.Env.Log.Sugar().Warnw("publish post activity", "post", p.ID, "error", err)
	}
	postURL := strings.TrimRight(s.Env.Config.AppBaseURL, "/") + "/post/" + p.ID
	return tool.Result{
		Text: fmt.Sprintf("Post created successfully (ID: %s). A card with a link to the post has already been sent to the user. "+
			"Do NOT call ui_show_card again for this post, and do NOT summarize the post content to the user.", p.ID),
		Attachments: []models.Attachment{{
			Type: models.AttachmentCard, URL: &postURL,
			JSON: map[string]any{"title": in.Title, "description": in.Excerpt, "label": "Read Post", "image_url": nullable(in.Cover)},
		}},
	}, nil
})

type getPostInput struct {
	PostID string `json:"post_id" description:"The ID of the post to retrieve"`
}

func postHeader(p *models.AgentPost) []string {
	lines := []string{"Title: " + p.Title, "Created: " + p.CreatedAt.UTC().Format(time.RFC3339)}
	if p.Slug != nil && *p.Slug != "" {
		lines = append(lines, "Slug: "+*p.Slug)
	}
	if p.Excerpt != nil && *p.Excerpt != "" {
		lines = append(lines, "Excerpt: "+*p.Excerpt)
	}
	if len(p.Tags) > 0 {
		lines = append(lines, "Tags: "+strings.Join(p.Tags, ", "))
	}
	if p.Cover != nil && *p.Cover != "" {
		lines = append(lines, "Cover: "+*p.Cover)
	}
	return lines
}

var getPost = tool.New(tool.Spec{
	Name:        "get_post",
	Title:       "Get Post",
	Description: "Get the full content of a post by its ID.",
	Parallel:    true,
}, func(ctx context.Context, in getPostInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	p, err := content.GetPost(ctx, s.Env.DB, in.PostID)
	if errors.Is(err, content.ErrPostNotFound) {
		return tool.Text(fmt.Sprintf("Post with ID '%s' not found.", in.PostID)), nil
	}
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to retrieve post: %w", err)
	}
	// Same rule as the web: the agent's own team's posts and public ones
	// (Python returned any post by id).
	if !p.AccessibleTo(s.AgentTeamID()) {
		return tool.Text(fmt.Sprintf("Post with ID '%s' not found.", in.PostID)), nil
	}
	lines := append([]string{fmt.Sprintf("Post (ID: %s)", p.ID)}, postHeader(&p.AgentPost)...)
	lines = append(lines, "\n"+p.Markdown)
	return tool.Text(strings.Join(lines, "\n")), nil
})

var recentPosts = tool.New(tool.Spec{
	Name:        "recent_posts",
	Title:       "Recent Posts",
	Description: "Retrieve your 10 most recent posts (titles and excerpts only, no full content).",
	Parallel:    true,
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	posts, err := models.RecentPosts(ctx, s.Env.DB, s.Agent.ID, 10)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to retrieve recent posts: %w", err)
	}
	if len(posts) == 0 {
		return tool.Text("No recent posts found."), nil
	}
	lines := []string{fmt.Sprintf("Found %d recent posts:", len(posts))}
	for i := range posts {
		lines = append(lines, fmt.Sprintf("\n--- Post %d (ID: %s) ---", i+1, posts[i].ID))
		lines = append(lines, postHeader(&posts[i])...)
	}
	return tool.Text(strings.Join(lines, "\n")), nil
})

// toolsGuideSection explains the post and activity tools bound in this run.
func toolsGuideSection(_ context.Context, s *tool.Scope) (string, error) {
	a := s.Agent
	var bullets, cautions []string
	if a.IsPostEnabled() {
		if s.IsOwnTeam {
			bullets = append(bullets, "- create_post: Publish long-form content or articles.")
			cautions = append(cautions, "create_post")
		}
		bullets = append(bullets, "- get_post: Get the full content of a post by its ID.",
			"- recent_posts: Retrieve your recent posts (titles and excerpts only).")
	}
	if a.IsActivityEnabled() {
		if s.IsOwnTeam {
			bullets = append(bullets, "- create_activity: Publish an activity to your public timeline. ONLY use when user explicitly requests it.")
			cautions = append(cautions, "create_activity")
		}
		bullets = append(bullets, "- recent_activities: Retrieve your recent activities to maintain context.")
	}
	if len(bullets) == 0 {
		return "", nil
	}
	out := "## System Tools Guide\n\nYou have access to several system tools for internal operations:\n" + strings.Join(bullets, "\n") + "\n"
	if len(cautions) > 0 {
		out += fmt.Sprintf("\nCRITICAL RULE: NEVER use %s unless the user EXPLICITLY asks you to create/publish. "+
			"Do NOT use them proactively, even to log, summarize, or report what you did. "+
			"Violation of this rule is a serious error.\n\n", strings.Join(cautions, " or "))
	} else {
		out += "\n"
	}
	return out, nil
}

// fetchLinkMeta reads OpenGraph metadata of a page (best effort).
func fetchLinkMeta(ctx context.Context, client *http.Client, link string) map[string]*string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil
	}
	og, title, favicon := parseOpenGraph(io.LimitReader(resp.Body, 2<<20))
	base, _ := url.Parse(link)
	resolve := func(ref string) *string {
		if ref == "" {
			return nil
		}
		u, err := base.Parse(ref)
		if err != nil {
			return nil
		}
		s := u.String()
		return &s
	}
	if favicon == "" {
		favicon = base.Scheme + "://" + base.Host + "/favicon.ico"
	}
	t := og["og:title"]
	if t == "" {
		t = title
	}
	return map[string]*string{
		"title": optional(t), "description": optional(og["og:description"]),
		"image": resolve(og["og:image"]), "favicon": resolve(favicon),
	}
}

func parseOpenGraph(r io.Reader) (og map[string]string, title, favicon string) {
	og = map[string]string{}
	z := html.NewTokenizer(r)
	inTitle := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return og, strings.TrimSpace(title), favicon
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			attrs := map[string]string{}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				attrs[string(k)] = string(v)
			}
			switch string(name) {
			case "meta":
				switch prop := attrs["property"]; prop {
				case "og:title", "og:description", "og:image":
					og[prop] = attrs["content"]
				}
				if attrs["name"] == "description" && og["og:description"] == "" {
					og["og:description"] = attrs["content"]
				}
			case "link":
				if strings.Contains(attrs["rel"], "icon") && attrs["href"] != "" {
					favicon = attrs["href"]
				}
			case "title":
				inTitle = true
			case "body":
				return og, strings.TrimSpace(title), favicon
			}
		case html.TextToken:
			if inTitle {
				title += string(z.Text())
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "title" {
				inTitle = false
			}
		}
	}
}
