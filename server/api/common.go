package api

import (
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// agentTagCategories groups the public agent tags for the UI selector.
var agentTagCategories = []struct {
	Category string
	Tags     []string
}{
	{"productivity", []string{"productivity", "writing", "translation", "coding", "summarization", "email", "meetings"}},
	{"creative", []string{"creative-writing", "art", "design", "music", "video", "photography", "roleplay", "storytelling"}},
	{"education", []string{"education", "language-learning", "math", "science", "tutoring"}},
	{"lifestyle", []string{"lifestyle", "fitness", "cooking", "travel", "fashion", "parenting", "pets", "shopping"}},
	{"entertainment", []string{"games", "movies", "tv", "books", "anime", "comics", "sports"}},
	{"knowledge", []string{"research", "news", "history", "philosophy", "psychology"}},
	{"health", []string{"health", "mental-health", "nutrition", "meditation"}},
	{"companion", []string{"companion", "friendship", "dating"}},
	{"business", []string{"business", "finance", "marketing", "sales", "legal", "hr"}},
	{"tech", []string{"developer-tools", "data-analysis", "automation", "security"}},
	{"other", []string{"utility", "other"}},
}

func (s *Server) commonRoutes(e *echo.Echo) {
	e.GET("/health", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "healthy"})
	})
	e.GET("/ready", s.readiness())
	e.GET("/metadata/llms", s.listModels)
	e.GET("/metadata/tools", s.listToolCatalog)
	e.GET("/metadata/toolsets", s.listToolsets)
	e.GET("/schema/agent-public-tags", func(c *echo.Context) error {
		var out []map[string]string
		for _, cat := range agentTagCategories {
			for _, t := range cat.Tags {
				out = append(out, map[string]string{"value": t, "category": cat.Category})
			}
		}
		c.Response().Header().Set("Cache-Control", "public, max-age=3600")
		return c.JSON(http.StatusOK, out)
	})
	e.GET("/tools/:toolset/:icon", s.toolIcon)
}

type modelView struct {
	*llm.ModelInfo
	ID           string `json:"id"`
	ProviderName string `json:"provider_name"`
}

func (s *Server) listModels(c *echo.Context) error {
	return c.JSON(http.StatusOK, s.modelViews(nil, s.env.LLM.Catalog().All()))
}

// modelViews appends the views of list to out.
func (s *Server) modelViews(out []modelView, list []*llm.ModelInfo) []modelView {
	if out == nil {
		out = make([]modelView, 0, len(list))
	}
	for _, m := range list {
		out = append(out, modelView{
			ModelInfo:    m,
			ID:           s.env.LLM.Catalog().SelectionID(m),
			ProviderName: s.env.LLM.ProviderName(m),
		})
	}
	return out
}

type toolView struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

type toolsetView struct {
	Name        string              `json:"name"`
	Title       string              `json:"title"`
	Description string              `json:"description"`
	Tags        []string            `json:"x-tags"`
	Icon        string              `json:"x-icon,omitempty"`
	Web3        bool                `json:"x-web3,omitempty"`
	Wallet      bool                `json:"x-wallet,omitempty"`
	Tools       map[string]toolView `json:"tools"`
}

func (s *Server) toolsetViews() []toolsetView {
	out := []toolsetView{}
	for _, ts := range tool.All() {
		if !ts.IsAvailable(s.env) {
			continue
		}
		v := toolsetView{Name: ts.Name, Title: ts.Title, Description: ts.Description,
			Tags: ts.Tags, Web3: ts.Web3, Wallet: ts.Wallet, Tools: map[string]toolView{}}
		if v.Tags == nil {
			v.Tags = []string{}
		}
		if ts.Icon != "" {
			v.Icon = "/tools/" + ts.Name + "/" + ts.Icon
		}
		for _, t := range ts.Tools {
			if t.Available != nil && !t.Available(s.env) {
				continue
			}
			title := t.Title
			if title == "" {
				title = t.Name
			}
			v.Tools[t.Name] = toolView{Title: title, Description: t.Description}
		}
		out = append(out, v)
	}
	return out
}

// listToolCatalog keeps the legacy shape: an object keyed by toolset.
func (s *Server) listToolCatalog(c *echo.Context) error {
	out := map[string]toolsetView{}
	for _, v := range s.toolsetViews() {
		out[v.Name] = v
	}
	c.Response().Header().Set("Cache-Control", "public, max-age=3600")
	return c.JSON(http.StatusOK, out)
}

// listToolsets returns the toolset catalog as a list.
func (s *Server) listToolsets(c *echo.Context) error {
	c.Response().Header().Set("Cache-Control", "public, max-age=3600")
	return c.JSON(http.StatusOK, s.toolsetViews())
}

func (s *Server) toolIcon(c *echo.Context) error {
	ts, ok := tool.Get(c.Param("toolset"))
	if !ok || ts.Icon == "" || len(ts.IconData) == 0 {
		return errNotFound("NotFound", "Icon not found")
	}
	// Accept any extension the old paths used; the icon is unique per set.
	if name := c.Param("icon"); strings.TrimSuffix(name, path.Ext(name)) != strings.TrimSuffix(ts.Icon, path.Ext(ts.Icon)) {
		return errNotFound("NotFound", "Icon not found")
	}
	ct := mime.TypeByExtension(path.Ext(ts.Icon))
	if ct == "" {
		ct = http.DetectContentType(ts.IconData)
	}
	c.Response().Header().Set("Cache-Control", "public, max-age=86400")
	return c.Blob(http.StatusOK, ct, ts.IconData)
}
