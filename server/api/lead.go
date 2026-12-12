package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/teams"
)

// leadChannels serves a team's lead channel settings. team resolves the
// request's team.
type leadChannels struct {
	s    *Server
	team func(*echo.Context) string
}

// decodeJSON reads a JSON body without echo's binder (which would copy
// path parameters into map targets). An empty body leaves v unchanged.
func decodeJSON(c *echo.Context, v any) error {
	err := json.NewDecoder(c.Request().Body).Decode(v)
	if err != nil && !errors.Is(err, io.EOF) {
		return validation("Invalid JSON body: " + err.Error())
	}
	return nil
}

func (h leadChannels) list(c *echo.Context) error {
	rows, err := lead.ListChannels(c.Request().Context(), h.s.env.DB, h.team(c))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

// tokenChannels take a user-supplied bot config. Slack and Lark installs
// come only from their OAuth flows: a hand-written config could claim
// another organization's workspace and receive its messages.
var tokenChannels = map[string]bool{models.ChannelTelegram: true, models.ChannelWechat: true}

func (h leadChannels) set(c *echo.Context) error {
	ct := c.Param("channel_type")
	if !tokenChannels[ct] {
		return errBadRequest("UnsupportedChannel", "Channel '"+ct+"' is not available in this deployment")
	}
	cfg := map[string]any{}
	if err := decodeJSON(c, &cfg); err != nil {
		return err
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	ch, err := lead.SetChannel(c.Request().Context(), h.s.env.DB, h.team(c), ct, cfg, userOf(c))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, ch)
}

func (h leadChannels) remove(c *echo.Context) error {
	if err := lead.RemoveChannel(c.Request().Context(), h.s.env.DB, h.team(c), c.Param("channel_type")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h leadChannels) defaultChannel(c *echo.Context) error {
	d, err := teams.GetDefaultChannel(c.Request().Context(), h.s.env.DB, h.team(c))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, d)
}

func (h leadChannels) setDefault(c *echo.Context) error {
	var body struct {
		ChannelType string `json:"channel_type"`
	}
	if err := decodeJSON(c, &body); err != nil {
		return err
	}
	if body.ChannelType == "" {
		return validation("Field 'channel_type' is required")
	}
	if err := teams.SetDefaultChannel(c.Request().Context(), h.s.env.DB, h.team(c), body.ChannelType); err != nil {
		return teamError(err, "InvalidDefaultChannel")
	}
	return c.JSON(http.StatusOK, map[string]string{"default_channel": body.ChannelType})
}

// defaultMessages lists the lead's conversation on the push chat.
func (h leadChannels) defaultMessages(c *echo.Context) error {
	ctx := c.Request().Context()
	limit, err := pageLimit(c, 20)
	if err != nil {
		return err
	}
	team := h.team(c)
	chatID, err := lead.DefaultChannelChatID(ctx, h.s.env.DB, team)
	if err != nil {
		return err
	}
	if chatID == "" {
		return c.JSON(http.StatusOK, &models.ChatMessagePage{Data: []models.ChatMessage{}})
	}
	page, err := models.ListChatMessages(ctx, h.s.env.DB, lead.AgentID(team), chatID, c.QueryParam("cursor"), limit)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

func (h leadChannels) telegramStatus(c *echo.Context) error {
	st, err := lead.GetTelegramStatus(c.Request().Context(), h.s.env.DB, h.team(c))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, st)
}

func (h leadChannels) removeWhitelist(c *echo.Context) error {
	if err := lead.RemoveTelegramWhitelist(c.Request().Context(), h.s.env.DB, h.team(c), c.Param("chat_id")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h leadChannels) connectTelegram(c *echo.Context) error {
	token, err := lead.EnsureBindToken(c.Request().Context(), h.s.env.DB, h.team(c), models.ChannelTelegram, userOf(c))
	if err != nil {
		return err
	}
	out := map[string]any{"bind_token": token, "bot_username": nil, "deep_link": nil}
	if u := h.s.env.Config.Channels.TelegramTeamBotUsername; u != "" {
		out["bot_username"] = u
		out["deep_link"] = "https://t.me/" + u + "?startgroup=" + token
	}
	return c.JSON(http.StatusOK, out)
}

func (h leadChannels) chats(c *echo.Context) error {
	rows, err := lead.ListChannelChats(c.Request().Context(), h.s.env.DB, h.team(c), c.Param("channel_type"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

func (h leadChannels) unbind(c *echo.Context) error {
	err := lead.UnbindChannelChat(c.Request().Context(), h.s.env.DB, h.team(c), c.Param("channel_type"), c.Param("chat_id"))
	if err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// install answers the consent page that installs the channel's app.
func (h leadChannels) install(channelType string) echo.HandlerFunc {
	return func(c *echo.Context) error {
		u, err := h.s.lead.InstallURL(h.team(c), channelType, userOf(c))
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, map[string]string{"url": u})
	}
}

// oauthComplete finishes a Slack/Lark install. Not team-scoped: the team
// and channel come from the signed state, which also binds the install to
// the admin who started it.
func (s *Server) oauthComplete(c *echo.Context) error {
	var body struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if err := decodeJSON(c, &body); err != nil {
		return err
	}
	if body.Code == "" || body.State == "" {
		return validation("Fields 'code' and 'state' are required")
	}
	team, channel, err := s.lead.CompleteOAuth(c.Request().Context(), userOf(c), body.Code, body.State)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]string{"team_id": team, "channel": channel})
}

// leadLocalChannelRoutes mounts the local API's channel endpoints (the
// built-in "system" team; no roles).
func (s *Server) leadLocalChannelRoutes(g *echo.Group) {
	h := leadChannels{s: s, team: func(*echo.Context) string { return models.SystemID }}
	g.GET("/lead/channels", h.list)
	g.POST("/lead/channels/:channel_type", h.set)
	g.DELETE("/lead/channels/:channel_type", h.remove)
	g.GET("/lead/channel/default", h.defaultChannel)
	g.PUT("/lead/channel/default", h.setDefault)
	g.GET("/lead/channel/default/messages", h.defaultMessages)
	g.GET("/lead/channels/telegram/status", h.telegramStatus)
	g.DELETE("/lead/channels/telegram/whitelist/:chat_id", h.removeWhitelist)
}

// leadTeamChannelRoutes mounts the team API's channel endpoints: members
// read, admins write.
func (s *Server) leadTeamChannelRoutes(e *echo.Echo, t *echo.Group, member, admin echo.MiddlewareFunc) {
	h := leadChannels{s: s, team: teamOf}
	t.GET("/lead/channels", h.list, member)
	t.POST("/lead/channels/telegram/connect", h.connectTelegram, admin)
	t.GET("/lead/channels/slack/install", h.install(models.ChannelSlack), admin)
	t.GET("/lead/channels/lark/install", h.install(models.ChannelLark), admin)
	t.GET("/lead/channels/telegram/status", h.telegramStatus, member)
	t.DELETE("/lead/channels/telegram/whitelist/:chat_id", h.removeWhitelist, admin)
	t.POST("/lead/channels/:channel_type", h.set, admin)
	t.DELETE("/lead/channels/:channel_type", h.remove, admin)
	t.GET("/lead/channels/:channel_type/chats", h.chats, member)
	t.DELETE("/lead/channels/:channel_type/chats/:chat_id", h.unbind, admin)
	t.GET("/lead/channel/default", h.defaultChannel, member)
	t.PUT("/lead/channel/default", h.setDefault, admin)
	t.GET("/lead/channel/default/messages", h.defaultMessages, member)
	e.POST("/lead/oauth/complete", s.oauthComplete, s.requireUser)
}
