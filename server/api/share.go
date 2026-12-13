package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
)

type shareLinkRequest struct {
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
}

type shareLinkResponse struct {
	ID         string    `json:"id"`
	URL        string    `json:"url"`
	TargetType string    `json:"target_type"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// createShareLink shares a post from an agent visible to the team or one of
// the caller's own chats. Team membership alone does not grant access to
// another user's chat.
func (s *Server) createShareLink(c *echo.Context) error {
	var req shareLinkRequest
	if err := bind(c, &req); err != nil {
		return err
	}
	if req.TargetType != models.ShareTargetPost && req.TargetType != models.ShareTargetChat {
		return validation("Field 'target_type' must be 'chat' or 'post'")
	}
	if req.TargetID == "" || len(req.TargetID) > 40 {
		return validation("Field 'target_id' must be 1 to 40 characters")
	}
	ctx := c.Request().Context()
	db := s.env.DB
	team := teamOf(c)
	var agentID string
	if req.TargetType == models.ShareTargetPost {
		p, err := content.GetPost(ctx, db, req.TargetID)
		if err != nil {
			return err
		}
		if !p.AccessibleTo(team) {
			return content.ErrAgentNotFound
		}
		agentID = p.AgentID
	} else {
		chatNotFound := errNotFound("NotFound", "Chat not found")
		chat, err := models.GetChat(ctx, db, req.TargetID)
		if errors.Is(err, models.ErrNotFound) {
			return chatNotFound
		}
		if err != nil {
			return err
		}
		if _, err := content.AccessibleAgent(ctx, db, chat.AgentID, team); err != nil {
			return err
		}
		if chat.UserID != userOf(c) {
			return chatNotFound
		}
		agentID = chat.AgentID
	}
	link, err := content.CreateShareLink(ctx, db, req.TargetType, req.TargetID, agentID, userOf(c), team)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, shareLinkResponse{
		ID:         link.ID,
		URL:        strings.TrimRight(s.env.Config.AppBaseURL, "/") + "/share/" + link.ID,
		TargetType: link.TargetType,
		ExpiresAt:  link.ExpiresAt,
	})
}
