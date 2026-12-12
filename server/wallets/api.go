package wallets

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Identity returns the authenticated user and the team of a team-API
// request (set by the role middleware).
type Identity func(c *echo.Context) (userID, teamID string)

// RegisterLocal mounts the local (single-user) wallet API on g. Every
// wallet belongs to the built-in system team:
//
//	GET    /wallets
//	POST   /wallets
//	PATCH  /wallets/:wallet_id
//	DELETE /wallets/:wallet_id
func RegisterLocal(g *echo.Group, env *tool.Env) {
	h := handlers{m: For(env)}
	sys := func(*echo.Context) (string, string) { return models.SystemID, models.SystemID }
	g.GET("/wallets", h.list(sys))
	g.POST("/wallets", h.create(sys))
	g.PATCH("/wallets/:wallet_id", h.update(sys))
	g.DELETE("/wallets/:wallet_id", h.remove(sys))
}

// RegisterTeam mounts the team wallet API on g, the "/teams/:team_id"
// group. Members list wallets; admins create, update, delete and set Safe
// spending limits:
//
//	GET    /wallets                            member
//	POST   /wallets                            admin
//	PATCH  /wallets/:wallet_id                 admin
//	DELETE /wallets/:wallet_id                 admin
//	PUT    /wallets/:wallet_id/spending-limit  admin
func RegisterTeam(g *echo.Group, env *tool.Env, member, admin echo.MiddlewareFunc, who Identity) {
	h := handlers{m: For(env)}
	g.GET("/wallets", h.list(who), member)
	g.POST("/wallets", h.create(who), admin)
	g.PATCH("/wallets/:wallet_id", h.update(who), admin)
	g.DELETE("/wallets/:wallet_id", h.remove(who), admin)
	g.PUT("/wallets/:wallet_id/spending-limit", h.spendingLimit(who), admin)
}

type handlers struct {
	m *Manager
}

func (h handlers) list(who Identity) echo.HandlerFunc {
	return func(c *echo.Context) error {
		_, team := who(c)
		rows, err := models.ListTeamWallets(c.Request().Context(), h.m.db, team)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, rows)
	}
}

type createRequest struct {
	Name                *string  `json:"name"`
	WalletProvider      *string  `json:"wallet_provider"`
	DefaultNetworkID    *string  `json:"default_network_id"`
	ReadonlyAddress     *string  `json:"readonly_address"`
	WeeklySpendingLimit *float64 `json:"weekly_spending_limit"`
}

func (h handlers) create(who Identity) echo.HandlerFunc {
	return func(c *echo.Context) error {
		var req createRequest
		if err := decodeBody(c, &req); err != nil {
			return err
		}
		if req.Name == nil {
			return validation("name is required")
		}
		if err := validateName(*req.Name); err != nil {
			return err
		}
		if req.WalletProvider == nil {
			return validation("wallet_provider is required")
		}
		if err := validateNetwork(req.DefaultNetworkID); err != nil {
			return err
		}
		if req.WeeklySpendingLimit != nil && *req.WeeklySpendingLimit < 0 {
			return validation("weekly_spending_limit must be greater than or equal to 0")
		}
		in := CreateInput{Name: *req.Name, Provider: *req.WalletProvider, WeeklySpendingLimit: req.WeeklySpendingLimit}
		if req.DefaultNetworkID != nil {
			in.NetworkID = *req.DefaultNetworkID
		}
		if req.ReadonlyAddress != nil {
			in.ReadonlyAddress = *req.ReadonlyAddress
		}
		user, team := who(c)
		w, err := h.m.Create(c.Request().Context(), team, user, in)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusCreated, w)
	}
}

type updateRequest struct {
	Name             *string `json:"name"`
	DefaultNetworkID *string `json:"default_network_id"`
}

func (h handlers) update(who Identity) echo.HandlerFunc {
	return func(c *echo.Context) error {
		var req updateRequest
		if err := decodeBody(c, &req); err != nil {
			return err
		}
		if req.Name != nil {
			if err := validateName(*req.Name); err != nil {
				return err
			}
		}
		if err := validateNetwork(req.DefaultNetworkID); err != nil {
			return err
		}
		_, team := who(c)
		w, err := h.m.Update(c.Request().Context(), team, c.Param("wallet_id"), req.Name, req.DefaultNetworkID)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, w)
	}
}

func (h handlers) remove(who Identity) echo.HandlerFunc {
	return func(c *echo.Context) error {
		_, team := who(c)
		if err := h.m.Delete(c.Request().Context(), team, c.Param("wallet_id")); err != nil {
			return err
		}
		return c.NoContent(http.StatusNoContent)
	}
}

type spendingLimitRequest struct {
	TokenAddress  *string          `json:"token_address"`
	SpendingLimit *decimal.Decimal `json:"spending_limit"`
}

func (h handlers) spendingLimit(who Identity) echo.HandlerFunc {
	return func(c *echo.Context) error {
		var req spendingLimitRequest
		if err := decodeBody(c, &req); err != nil {
			return err
		}
		if req.TokenAddress == nil {
			return validation("token_address is required")
		}
		if req.SpendingLimit == nil {
			return validation("spending_limit is required")
		}
		if req.SpendingLimit.IsNegative() {
			return validation("spending_limit must be greater than or equal to 0")
		}
		_, team := who(c)
		res, err := h.m.SetSpendingLimit(c.Request().Context(), team, c.Param("wallet_id"), *req.TokenAddress, *req.SpendingLimit)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, res)
	}
}

// maxBody caps request bodies.
const maxBody = 64 << 10

func decodeBody(c *echo.Context, v any) error {
	dec := json.NewDecoder(io.LimitReader(c.Request().Body, maxBody))
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return validation("request body is required")
		}
		return validation(err.Error())
	}
	return nil
}

func validation(msg string) error {
	return xerr.New(http.StatusUnprocessableEntity, "ValidationError", msg)
}

// validateName applies the Python request model's 1-50 character rule.
func validateName(name string) error {
	if n := utf8.RuneCountInString(name); n < 1 || n > 50 {
		return validation("name must be 1 to 50 characters")
	}
	return nil
}

// validateNetwork accepts null or a supported network id.
func validateNetwork(id *string) error {
	if id != nil && !IsNetworkID(*id) {
		return validation("default_network_id must be one of: " + strings.Join(NetworkIDs(), ", "))
	}
	return nil
}
