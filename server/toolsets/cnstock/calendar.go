package cnstock

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// calendarTTL shares a month of the calendar: the exchange publishes the
// year ahead and rarely revises it.
const calendarTTL = 24 * time.Hour

type tradingDayInput struct {
	OnDate string `json:"on_date,omitempty" description:"Date in YYYY-MM-DD or YYYYMMDD; defaults to today (Asia/Shanghai)."`
}

type tradingDayResult struct {
	Date         string `json:"date"`
	IsTradingDay bool   `json:"is_trading_day"`
}

var isTradingDay = newTool(tool.Spec{
	Name:  "cn_stock_is_trading_day",
	Title: "Is Trading Day",
	Description: "Check whether a given date is an A-share trading day (excludes weekends and " +
		"Chinese stock-market holidays). Always call this at the start of a scheduled " +
		"task before doing further analysis — cron triggers do not skip holidays.",
}, func(ctx context.Context, in tradingDayInput) (tool.Result, error) {
	day, err := dateArg(in.OnDate)
	if err != nil {
		return tool.Result{}, err
	}
	month := day.Format("2006-01")
	days, err := cached(ctx, "calendar:"+month, calendarTTL, func(ctx context.Context) (map[string]bool, error) {
		return fetchCalendarMonth(ctx, month)
	})
	if err != nil {
		return tool.Result{}, err
	}
	if len(days) == 0 {
		return tool.Result{}, fmt.Errorf("no A-share trading calendar for %s: the exchange publishes it "+
			"from 2005 through the current year", month)
	}
	date := day.Format(time.DateOnly)
	return jsonResult(tradingDayResult{Date: date, IsTradingDay: days[date]})
})

// fetchCalendarMonth reads a month (YYYY-MM) of the Shenzhen Stock
// Exchange's trading calendar, which all A-share exchanges share: whether
// each day of the month is a trading day, by YYYY-MM-DD. It is empty for
// months the exchange has not published.
func fetchCalendarMonth(ctx context.Context, month string) (map[string]bool, error) {
	var resp struct {
		Data []struct {
			Date    string `json:"jyrq"`
			Trading string `json:"jybz"`
		} `json:"data"`
	}
	q := url.Values{"month": {month}}
	if err := fetchJSON(ctx, szseURL+"/api/report/exchange/onepersistenthour/monthList", q, &resp); err != nil {
		return nil, err
	}
	days := make(map[string]bool, len(resp.Data))
	for _, d := range resp.Data {
		days[d.Date] = d.Trading == "1"
	}
	return days, nil
}
