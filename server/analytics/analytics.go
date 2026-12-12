// Package analytics refreshes the derived per-agent figures: the action
// cost estimates (agent_quotas) and credits spent on each agent. Each refresh is one set-based
// statement over all agents, run by the maintenance jobs.
//
// The cached JSON keeps the Python service's format (decimals as strings,
// timestamps in UTC with milliseconds), so rows written by either service
// read the same. Writes skip unchanged rows and leave agents.updated_at
// alone: it marks agent edits (executor cache, roster order).
package analytics

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"gorm.io/gorm"
)

const (
	// actionCostWindow is how far back action costs are measured.
	actionCostWindow = 72 * time.Hour
	// minActions is the number of actions by users other than the agent's
	// owner below which the estimates stay zero.
	minActions = 10
	// usageWindow is the window of the "last 24h" statistics.
	usageWindow = 24 * time.Hour
)

// halfEven4 rounds a numeric SQL expression to 4 places with ties to even,
// as Python's Decimal.quantize does in its default context (PostgreSQL's
// round() takes ties away from zero).
func halfEven4(x string) string {
	return fmt.Sprintf(`(CASE WHEN abs(%[1]s * 10000 %% 1) = 0.5 AND trunc(%[1]s * 10000) %% 2 = 0
		THEN trunc(%[1]s, 4) ELSE round(%[1]s, 4) END)`, x)
}

// actionCostsSQL computes the estimates of every agent with enough actions
// in the window, upserts them and zeroes the estimates of all other agents.
//
// An action is one agent run (start_message_id): the sum of its message
// and tool call charges. Quintiles come from NTILE(5) over the action
// costs; low is the mean of the cheapest fifth, medium of the middle three
// fifths, high of the dearest fifth. Only actions by users other than the
// owner count toward the threshold (any user's when the agent has no
// owner, as SQLAlchemy renders Python's user_id != None as IS NOT NULL);
// the estimates use all actions.
var actionCostsSQL = `WITH actions AS (
	SELECT e.agent_id, sum(e.total_amount) AS cost,
		bool_or(e.user_id IS NOT NULL AND e.user_id IS DISTINCT FROM a.owner) AS by_other
	FROM credit_events e
	JOIN agents a ON a.id = e.agent_id
	WHERE e.created_at >= @since
		AND e.upstream_type = 'executor'
		AND e.event_type IN ('message', 'tool_call')
		AND e.start_message_id IS NOT NULL
	GROUP BY e.agent_id, e.start_message_id
),
ranked AS (
	SELECT agent_id, cost, by_other,
		ntile(5) OVER (PARTITION BY agent_id ORDER BY cost) AS quintile
	FROM actions
),
costs AS (
	SELECT agent_id,
		avg(cost) AS avg_cost, min(cost) AS min_cost, max(cost) AS max_cost,
		avg(cost) FILTER (WHERE quintile = 1) AS low_cost,
		avg(cost) FILTER (WHERE quintile BETWEEN 2 AND 4) AS medium_cost,
		avg(cost) FILTER (WHERE quintile = 5) AS high_cost
	FROM ranked
	GROUP BY agent_id
	HAVING count(*) FILTER (WHERE by_other) >= @min_actions
),
upserted AS (
	INSERT INTO agent_quotas AS q (id, plan,
		message_count_total, message_limit_total, message_count_monthly, message_limit_monthly,
		message_count_daily, message_limit_daily, autonomous_count_total, autonomous_limit_total,
		autonomous_count_monthly, autonomous_limit_monthly, free_income_daily,
		avg_action_cost, min_action_cost, max_action_cost,
		low_action_cost, medium_action_cost, high_action_cost)
	SELECT agent_id, 'self-hosted',
		0, 99999999, 0, 99999999, 0, 99999999, 0, 99999999, 0, 99999999, 0,
		` + halfEven4("avg_cost") + `, min_cost, max_cost,
		` + halfEven4("low_cost") + `, ` + halfEven4("medium_cost") + `, ` + halfEven4("high_cost") + `
	FROM costs
	ON CONFLICT (id) DO UPDATE SET
		avg_action_cost = EXCLUDED.avg_action_cost, min_action_cost = EXCLUDED.min_action_cost,
		max_action_cost = EXCLUDED.max_action_cost, low_action_cost = EXCLUDED.low_action_cost,
		medium_action_cost = EXCLUDED.medium_action_cost, high_action_cost = EXCLUDED.high_action_cost,
		updated_at = now()
	WHERE (q.avg_action_cost, q.min_action_cost, q.max_action_cost,
			q.low_action_cost, q.medium_action_cost, q.high_action_cost)
		IS DISTINCT FROM (EXCLUDED.avg_action_cost, EXCLUDED.min_action_cost, EXCLUDED.max_action_cost,
			EXCLUDED.low_action_cost, EXCLUDED.medium_action_cost, EXCLUDED.high_action_cost)
	RETURNING 1
),
zeroed AS (
	UPDATE agent_quotas q SET
		avg_action_cost = 0, min_action_cost = 0, max_action_cost = 0,
		low_action_cost = 0, medium_action_cost = 0, high_action_cost = 0,
		updated_at = now()
	WHERE NOT EXISTS (SELECT 1 FROM costs c WHERE c.agent_id = q.id)
		AND (q.avg_action_cost, q.min_action_cost, q.max_action_cost,
			q.low_action_cost, q.medium_action_cost, q.high_action_cost)
		IS DISTINCT FROM (0, 0, 0, 0, 0, 0)
	RETURNING 1
)
SELECT (SELECT count(*) FROM upserted) + (SELECT count(*) FROM zeroed)`

// UpdateActionCosts recomputes every agent's action cost estimates from
// the last three days of charges and returns the number of rows changed.
// Hourly, payment or not.
func UpdateActionCosts(ctx context.Context, db *gorm.DB) (int, error) {
	var n int
	err := db.WithContext(ctx).Raw(actionCostsSQL,
		sql.Named("since", time.Now().Add(-actionCostWindow)),
		sql.Named("min_actions", minActions)).Scan(&n).Error
	if err != nil {
		return 0, fmt.Errorf("update action costs: %w", err)
	}
	return n, nil
}

// nonZero renders a summed numeric as Python's `total or Decimal("0")`:
// "0" for NULL or zero, the sum's text otherwise.
func nonZero(x string) string {
	return `coalesce(nullif(` + x + `, 0)::text, '0')`
}

// quotaCost renders an action cost estimate: the stored value, or "0" (the
// model default) when the agent has no quota row.
func quotaCost(col string) string {
	return `coalesce(q.` + col + `::text, '0')`
}

// statisticsSQL caches usage and action costs, including agents with no charges.
var statisticsSQL = `WITH usage AS (
	SELECT agent_id,
		sum(total_amount) AS total_spend,
		sum(permanent_amount) AS permanent_spend,
		sum(total_amount) FILTER (WHERE created_at >= @from AND created_at <= @to) AS last_24h_spend,
		sum(permanent_amount) FILTER (WHERE created_at >= @from AND created_at <= @to) AS last_24h_permanent_spend
	FROM credit_events
	WHERE agent_id IS NOT NULL AND direction = 'expense'
	GROUP BY agent_id
),
stats AS (
	SELECT a.id, jsonb_build_object(
		'agent_id', a.id,
		'total_spend', ` + nonZero("i.total_spend") + `,
		'permanent_spend', ` + nonZero("i.permanent_spend") + `,
		'last_24h_spend', ` + nonZero("i.last_24h_spend") + `,
		'last_24h_permanent_spend', ` + nonZero("i.last_24h_permanent_spend") + `,
		'avg_action_cost', ` + quotaCost("avg_action_cost") + `,
		'min_action_cost', ` + quotaCost("min_action_cost") + `,
		'max_action_cost', ` + quotaCost("max_action_cost") + `,
		'low_action_cost', ` + quotaCost("low_action_cost") + `,
		'medium_action_cost', ` + quotaCost("medium_action_cost") + `,
		'high_action_cost', ` + quotaCost("high_action_cost") + `
	) AS doc
	FROM agents a
	LEFT JOIN usage i ON i.agent_id = a.id
	LEFT JOIN agent_quotas q ON q.id = a.id
)
UPDATE agents a SET statistics = stats.doc
FROM stats
WHERE a.id = stats.id AND a.statistics IS DISTINCT FROM stats.doc`

// UpdateStatistics refreshes usage statistics and returns the number of changed agents.
func UpdateStatistics(ctx context.Context, db *gorm.DB) (int, error) {
	end := time.Now()
	res := db.WithContext(ctx).Exec(statisticsSQL,
		sql.Named("from", end.Add(-usageWindow)), sql.Named("to", end))
	if res.Error != nil {
		return 0, fmt.Errorf("update agent statistics: %w", res.Error)
	}
	return int(res.RowsAffected), nil
}
