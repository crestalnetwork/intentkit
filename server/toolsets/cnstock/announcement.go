package cnstock

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

const (
	announcementTTL     = 15 * time.Minute
	pastAnnouncementTTL = 6 * time.Hour
	maxAnnouncements    = 100
)

type announcementInput struct {
	OnDate string `json:"on_date,omitempty" description:"Date in YYYYMMDD; defaults to today. Announcements are released after market close."`
	Limit  int    `json:"limit,omitempty" description:"Maximum number of items to return (1-100)."`
}

var getAnnouncement = newTool(tool.Spec{
	Name:  "cn_stock_get_announcement",
	Title: "Get Announcement",
	Description: "Get the day's listed-company announcements (财报、重大事项、增持减持、停复牌等). " +
		"Use to surface material disclosures that may move stock prices.",
}, func(ctx context.Context, in announcementInput) (tool.Result, error) {
	day, err := dateArg(in.OnDate)
	if err != nil {
		return tool.Result{}, err
	}
	limit, err := intArg("limit", in.Limit, 20, 1, maxAnnouncements)
	if err != nil {
		return tool.Result{}, err
	}
	ttl := announcementTTL
	if day.Before(todayCN()) {
		ttl = pastAnnouncementTTL // a past day's list no longer grows
	}
	date := day.Format(time.DateOnly)
	rows, err := cached(ctx, "announce:"+date, ttl, func(ctx context.Context) ([]record, error) {
		return fetchAnnouncements(ctx, date)
	})
	if err != nil {
		return tool.Result{}, err
	}
	return jsonResult(rows[:min(limit, len(rows))])
})

// fetchAnnouncements reads the latest maxAnnouncements A-share
// announcements of a day (YYYY-MM-DD), newest first. The first page is all
// a call can return; akshare paged through the whole day.
func fetchAnnouncements(ctx context.Context, date string) ([]record, error) {
	var resp struct {
		Data *struct {
			List []struct {
				ArtCode    string `json:"art_code"`
				Title      string `json:"title"`
				NoticeDate string `json:"notice_date"`
				Codes      []struct {
					AnnType   string `json:"ann_type"`
					ShortName string `json:"short_name"`
					StockCode string `json:"stock_code"`
				} `json:"codes"`
				Columns []struct {
					ColumnName string `json:"column_name"`
				} `json:"columns"`
			} `json:"list"`
		} `json:"data"`
	}
	q := url.Values{
		"sr":            {"-1"},
		"page_size":     {strconv.Itoa(maxAnnouncements)},
		"page_index":    {"1"},
		"ann_type":      {"A"},
		"client_source": {"web"},
		"f_node":        {"0"},
		"s_node":        {"0"},
		"begin_time":    {date},
		"end_time":      {date},
	}
	if err := fetchJSON(ctx, emNoticeURL+"/api/security/ann", q, &resp); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return []record{}, nil
	}
	rows := make([]record, 0, len(resp.Data.List))
	for _, a := range resp.Data.List {
		// An announcement may name several securities; the A-share one is
		// listed.
		var code, name string
		for i, c := range a.Codes {
			if i == 0 || strings.HasPrefix(c.AnnType, "A") {
				code, name = c.StockCode, c.ShortName
			}
			if strings.HasPrefix(c.AnnType, "A") {
				break
			}
		}
		var column string
		if len(a.Columns) > 0 {
			column = a.Columns[0].ColumnName
		}
		rows = append(rows, record{
			{"代码", code},
			{"名称", name},
			{"公告标题", a.Title},
			{"公告类型", column},
			{"公告日期", a.NoticeDate[:min(10, len(a.NoticeDate))]},
			{"网址", "https://data.eastmoney.com/notices/detail/" + code + "/" + a.ArtCode + ".html"},
		})
	}
	return rows, nil
}
