package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/credit"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
)

type usageResponse struct {
	Account    *models.CreditAccount `json:"account"`
	Events     []models.CreditEvent  `json:"events"`
	NextCursor *string               `json:"next_cursor"`
	HasMore    bool                  `json:"has_more"`
}

var eventTypes = map[models.EventType]bool{
	models.EventMemory: true, models.EventMessage: true, models.EventToolCall: true, models.EventMedia: true,
	models.EventKnowledgeBase: true, models.EventRecharge: true, models.EventRefund: true,
	models.EventAdjustment: true, models.EventRefill: true, models.EventWithdraw: true,
	models.EventReward: true, models.EventEventReward: true, models.EventRechargeBonus: true,
	models.EventPlanCredit: true,
}

func (s *Server) ledger() *credit.Ledger {
	return credit.NewLedger(s.env.DB, s.env.Settings, s.env.Config.PaymentEnabled)
}

// teamUsage returns the team's credit account and a page of its events,
// newest first (cursor: the last event id of the previous page); a team
// without an account has no events.
func (s *Server) teamUsage(c *echo.Context) error {
	f := credit.EventFilter{
		Direction: models.Direction(c.QueryParam("direction")),
		EventType: models.EventType(c.QueryParam("event_type")),
	}
	if f.Direction != "" && f.Direction != models.DirectionIncome && f.Direction != models.DirectionExpense {
		return validation("Field 'query -> direction' must be 'income' or 'expense'")
	}
	if f.EventType != "" && !eventTypes[f.EventType] {
		return validation("Field 'query -> event_type' is not a valid event type")
	}
	limit, err := pageLimit(c, 50)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	l := s.ledger()
	out := usageResponse{Events: []models.CreditEvent{}}
	acct, err := l.FindAccount(ctx, models.OwnerTeam, teamOf(c))
	if errors.Is(err, models.ErrNotFound) {
		return c.JSON(http.StatusOK, out)
	}
	if err != nil {
		return err
	}
	page, err := l.ListTeamEvents(ctx, teamOf(c), f, c.QueryParam("cursor"), limit)
	if err != nil {
		return err
	}
	out.Account, out.NextCursor, out.HasMore = acct, page.NextCursor, page.HasMore
	if page.Items != nil {
		out.Events = page.Items
	}
	return c.JSON(http.StatusOK, out)
}

type byokUsageModel struct {
	models.BYOKUsageTotal
	Name         string `json:"name"`
	ProviderName string `json:"provider_name"`
}

type byokUsageResponse struct {
	Days int `json:"days"`
	// HasKeys tells a team without calls whether it has keys at all.
	HasKeys bool             `json:"has_keys"`
	Models  []byokUsageModel `json:"models"`
}

// byokUsageDays is the window of the BYOK usage summary.
const byokUsageDays = 30

// teamBYOKUsage sums the model calls the team's agents made on its own
// keys in the last byokUsageDays, per model. Their providers bill them;
// costs are at the catalog's list prices.
func (s *Server) teamBYOKUsage(c *echo.Context) error {
	ctx := c.Request().Context()
	since := time.Now().UTC().AddDate(0, 0, -byokUsageDays)
	totals, err := models.SumBYOKUsage(ctx, s.env.DB, teamOf(c), since)
	if err != nil {
		return err
	}
	out := byokUsageResponse{Days: byokUsageDays, Models: make([]byokUsageModel, 0, len(totals))}
	keys, err := models.TeamLLMKeyProviders(ctx, s.env.DB, teamOf(c))
	if err != nil {
		return err
	}
	out.HasKeys = len(keys) > 0
	catalog := s.env.LLM.Catalog()
	for _, t := range totals {
		m := byokUsageModel{BYOKUsageTotal: t, Name: t.Model, ProviderName: llm.BYOKProvider(t.Provider).Name()}
		// A row the catalog dropped since keeps its id as the name.
		if info, err := catalog.Get(t.Model); err == nil {
			m.Name = info.Name
		}
		out.Models = append(out.Models, m)
	}
	return c.JSON(http.StatusOK, out)
}
