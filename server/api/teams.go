package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/avatar"
	"github.com/crestalnetwork/intentkit/server/credit"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/teams"
	"github.com/crestalnetwork/intentkit/server/users"
)

func errHTTP(status int, key, msg string) error { return xerr.New(status, key, msg) }

// teamError maps a refused membership request to its response: the role
// refusals to their fixed answers, other refusals to a 400 with the
// route's error key. Other errors pass through.
func teamError(err error, key string) error {
	var te teams.Error
	switch {
	case errors.Is(err, teams.ErrOwnerCannotLeave):
		return errBadRequest("OwnerCannotLeave", "Owners cannot leave their team. Transfer ownership first.")
	case errors.Is(err, teams.ErrNotOwner):
		return errForbidden("InsufficientRole", "Only the team owner can transfer ownership")
	case errors.Is(err, teams.ErrInsufficientRole):
		return errForbidden("InsufficientRole", "Only owners can remove admins or owners")
	case errors.As(err, &te):
		return errBadRequest(key, te.Error())
	}
	return err
}

var okBody = map[string]bool{"ok": true}

var decimalTwo = decimal.NewFromInt(2)

func checkName(field string, v string) error {
	if n := utf8.RuneCountInString(v); n < 1 || n > 100 {
		return validation("Field '" + field + "' must be 1 to 100 characters")
	}
	return nil
}

// flexTime accepts RFC 3339 times and, like the Python API, naive ISO
// times (taken as UTC).
type flexTime struct{ time.Time }

func (t *flexTime) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", time.DateOnly} {
		if v, err := time.Parse(layout, s); err == nil {
			t.Time = v.UTC()
			return nil
		}
	}
	return errors.New("invalid datetime: " + s)
}

type createTeamRequest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type createInviteRequest struct {
	Role      *string   `json:"role"`
	MaxUses   *int      `json:"max_uses"`
	ExpiresAt *flexTime `json:"expires_at"`
}

type updateTeamRequest struct {
	Name   *string `json:"name"`
	Avatar *string `json:"avatar"`
}

type generateAvatarRequest struct {
	Prompt         string `json:"prompt"`
	IdempotencyKey string `json:"idempotency_key"`
}

// teamManagementRoutes serve team creation, joining and the membership,
// profile and channel settings of a team.
func (s *Server) teamManagementRoutes(e *echo.Echo, member, admin echo.MiddlewareFunc) {
	e.POST("/teams", s.createTeam, s.requireUser)
	e.POST("/teams/join", s.joinTeam, s.requireUser)

	t := e.Group("/teams/:team_id")
	t.PATCH("", s.updateTeam, admin)
	t.POST("/invite", s.createInvite, admin)
	t.GET("/members", func(c *echo.Context) error {
		rows, err := teams.Members(c.Request().Context(), s.env.DB, teamOf(c))
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, rows)
	}, member)
	t.POST("/leave", s.leaveTeam, member)
	t.DELETE("/members/:member_id", s.removeMember, admin)
	t.POST("/transfer-ownership", s.transferOwnership, admin)
	t.POST("/generate-avatar", s.generateTeamAvatar, member)
	t.GET("/channel/default", func(c *echo.Context) error {
		ch, err := teams.GetDefaultChannel(c.Request().Context(), s.env.DB, teamOf(c))
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, ch)
	}, member)
	t.PUT("/channel/default", func(c *echo.Context) error {
		var req struct {
			ChannelType *string `json:"channel_type"`
		}
		if err := bind(c, &req); err != nil {
			return err
		}
		if req.ChannelType == nil {
			return validation("Field 'channel_type' is required")
		}
		if err := teams.SetDefaultChannel(c.Request().Context(), s.env.DB, teamOf(c), *req.ChannelType); err != nil {
			return teamError(err, "InvalidDefaultChannel")
		}
		return c.JSON(http.StatusOK, map[string]string{"default_channel": *req.ChannelType})
	}, admin)

	t.POST("/share-links", s.createShareLink, member)
	t.GET("/usage", s.teamUsage, member)
	t.GET("/usage/byok", s.teamBYOKUsage, member)
	t.GET("/memories", func(c *echo.Context) error { return s.listMemories(c, teamOf(c), userOf(c)) }, member)
	t.GET("/wechat/qrcode", s.wechatQRCode, admin)
	t.GET("/wechat/qrcode/status", s.wechatQRStatus, admin)
	t.POST("/wechat/connect", func(c *echo.Context) error { return s.wechatConnect(c, teamOf(c), userOf(c)) }, admin)
	s.teamContentRoutes(t, member)
	s.teamSkillRoutes(t, member)
}

// createTeam creates a team owned by the caller. The first team a user
// creates may start on the free plan; its avatar is generated in the
// background.
func (s *Server) createTeam(c *echo.Context) error {
	var req createTeamRequest
	if err := bind(c, &req); err != nil {
		return err
	}
	if err := teams.ValidateID(req.ID); err != nil {
		return validation(err.Error())
	}
	if err := checkName("name", req.Name); err != nil {
		return err
	}
	ctx := c.Request().Context()
	uid := userOf(c)
	team, err := teams.Create(ctx, s.env.DB, req.ID, req.Name, uid)
	if err != nil {
		return teamError(err, "TeamCreateFailed")
	}
	plan, err := s.initialPlan(ctx, uid)
	if err != nil {
		s.log.Warn("initial team plan", zap.String("team", team.ID), zap.Error(err))
	} else if plan != models.PlanNone {
		if err := teams.SetPlan(ctx, s.env.DB, team.ID, plan); err != nil {
			return err
		}
		team.Plan = plan
	}
	s.backfillTeamAvatar(ctx, team.ID, team.Name)
	return c.JSON(http.StatusCreated, teams.NewView(*team, ""))
}

// initialPlan decides a new team's plan from the creator's signup
// identities.
func (s *Server) initialPlan(ctx context.Context, userID string) (string, error) {
	return teams.InitialPlan(ctx, s.env.DB, userID,
		func(ctx context.Context) (bool, string) {
			linked := users.LinkedProviders(users.New(s.env).Identities(ctx, userID))
			if linked.EVM != nil {
				return linked.Google != nil, linked.EVM.Address
			}
			return linked.Google != nil, ""
		},
		func(ctx context.Context, address string) float64 {
			v, err := teams.WalletNetWorth(ctx, s.env.HTTP, s.env.Config.Tools.Moralis, address)
			if err != nil {
				s.log.Warn("wallet net worth", zap.Error(err))
			}
			return v
		})
}

// avatarSlots bounds concurrent background team avatar generations.
var avatarSlots = make(chan struct{}, 4)

// backfillTeamAvatar generates a team avatar in the background, if
// avatars are available and a slot is free; a team created while all
// slots are busy keeps its empty avatar.
func (s *Server) backfillTeamAvatar(ctx context.Context, teamID, name string) {
	gen := avatar.New(s.env)
	if !gen.Available() {
		return
	}
	select {
	case avatarSlots <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-avatarSlots }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		path, err := gen.ForTeam(ctx, teamID, name)
		if err != nil {
			s.log.Warn("team avatar backfill", zap.String("team", teamID), zap.Error(err))
			return
		}
		if err := teams.SetAvatarIfEmpty(ctx, s.env.DB, teamID, path); err != nil {
			s.log.Warn("team avatar backfill write", zap.String("team", teamID), zap.Error(err))
		}
	}()
}

func (s *Server) createInvite(c *echo.Context) error {
	var req createInviteRequest
	if c.Request().ContentLength != 0 {
		if err := bind(c, &req); err != nil {
			return err
		}
	}
	role := models.RoleMember
	if req.Role != nil {
		role = *req.Role
	}
	if models.RoleLevel(role) == 0 {
		return validation("Field 'role' must be one of 'owner', 'admin', 'member'")
	}
	var expires *time.Time
	if req.ExpiresAt != nil {
		expires = &req.ExpiresAt.Time
	}
	inv, err := teams.CreateInvite(c.Request().Context(), s.env.DB, teamOf(c), userOf(c), role, req.MaxUses, expires)
	if err != nil {
		return teamError(err, "InviteCreateFailed")
	}
	return c.JSON(http.StatusCreated, inv)
}

func (s *Server) joinTeam(c *echo.Context) error {
	var req struct {
		Code *string `json:"code"`
	}
	if err := bind(c, &req); err != nil {
		return err
	}
	if req.Code == nil {
		return validation("Field 'code' is required")
	}
	ctx := c.Request().Context()
	team, err := teams.Join(ctx, s.env.DB, *req.Code, userOf(c))
	if err != nil {
		return teamError(err, "JoinTeamFailed")
	}
	s.invalidateRole(ctx, team.ID, userOf(c))
	return c.JSON(http.StatusOK, teams.NewView(*team, ""))
}

func (s *Server) updateTeam(c *echo.Context) error {
	var req updateTeamRequest
	if err := bind(c, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if err := checkName("name", *req.Name); err != nil {
			return err
		}
	}
	team, err := teams.Update(c.Request().Context(), s.env.DB, teamOf(c), req.Name, req.Avatar)
	if err != nil {
		return teamError(err, "TeamUpdateFailed")
	}
	return c.JSON(http.StatusOK, teams.NewView(*team, ""))
}

func (s *Server) leaveTeam(c *echo.Context) error {
	ctx := c.Request().Context()
	if err := teams.Leave(ctx, s.env.DB, teamOf(c), userOf(c)); err != nil {
		return teamError(err, "LeaveTeamFailed")
	}
	s.invalidateRole(ctx, teamOf(c), userOf(c))
	return c.JSON(http.StatusOK, okBody)
}

func (s *Server) removeMember(c *echo.Context) error {
	ctx := c.Request().Context()
	target := c.Param("member_id")
	if err := teams.RemoveMember(ctx, s.env.DB, teamOf(c), userOf(c), target); err != nil {
		return teamError(err, "RemoveMemberFailed")
	}
	s.invalidateRole(ctx, teamOf(c), target)
	return c.JSON(http.StatusOK, okBody)
}

func (s *Server) transferOwnership(c *echo.Context) error {
	var req struct {
		UserID *string `json:"user_id"`
	}
	if err := bind(c, &req); err != nil {
		return err
	}
	if req.UserID == nil {
		return validation("Field 'user_id' is required")
	}
	ctx := c.Request().Context()
	team, caller := teamOf(c), userOf(c)
	if err := teams.TransferOwnership(ctx, s.env.DB, team, caller, *req.UserID); err != nil {
		return teamError(err, "TransferOwnershipFailed")
	}
	s.invalidateRole(ctx, team, caller)
	s.invalidateRole(ctx, team, *req.UserID)
	// The lead is built as the team owner.
	s.invalidateLead(team)
	return c.JSON(http.StatusOK, okBody)
}

// generateTeamAvatar renders an avatar (for a user or team profile) from a
// description and charges the team. The idempotency key is the charge's
// upstream id: a key that was already charged is refused with the ledger's
// duplicate error, before rendering instead of (as in Python) after it.
func (s *Server) generateTeamAvatar(c *echo.Context) error {
	var req generateAvatarRequest
	if err := bind(c, &req); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(req.Prompt); n < 1 || n > 500 {
		return validation("Field 'prompt' must be 1 to 500 characters")
	}
	if n := len(req.IdempotencyKey); n < 8 || n > 64 {
		return validation("Field 'idempotency_key' must be 8 to 64 characters")
	}
	gen := avatar.New(s.env)
	if !gen.Available() {
		return errHTTP(http.StatusNotImplemented, "AvatarGenerationUnavailable", "Avatar generation is not configured")
	}
	ctx := c.Request().Context()
	team := teamOf(c)
	txID := "avatar_" + req.IdempotencyKey
	l := s.ledger()
	duplicate := errBadRequest("DuplicateTransaction",
		"Transaction with upstream_tx_id '"+txID+"' already exists. Do not resubmit.")
	if _, err := l.EventByUpstream(ctx, models.UpstreamAPI, txID); err == nil {
		return duplicate
	} else if !errors.Is(err, models.ErrNotFound) {
		return err
	}
	// Expenses may overdraw permanent credits (so running chats are not cut
	// off); this direct path checks up front that the team can pay a
	// 100%-fee charge.
	acct, err := l.Account(ctx, models.OwnerTeam, team)
	if err != nil {
		return err
	}
	if acct.Balance().LessThan(models.AvatarGenerationBasePrice.Mul(decimalTwo)) {
		return errHTTP(http.StatusPaymentRequired, "InsufficientCredits", "Not enough credits to generate an avatar")
	}
	path, err := gen.FromDescription(ctx, req.Prompt, "avatars/generated/"+team)
	if err != nil {
		s.log.Warn("generate avatar", zap.String("team", team), zap.Error(err))
		return errHTTP(http.StatusBadGateway, "AvatarGenerationFailed", "Avatar generation failed, please try again")
	}
	if _, err := l.ExpenseMedia(ctx, team, userOf(c), txID, models.AvatarGenerationBasePrice); errors.Is(err, credit.ErrDuplicate) {
		return duplicate // a concurrent request with the same key won
	} else if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]string{"path": path})
}
