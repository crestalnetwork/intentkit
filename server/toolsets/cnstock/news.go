package cnstock

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

const (
	newsTTL      = 5 * time.Minute
	maxNewsItems = 50
	// newsCallback names the JSONP wrapper the search API insists on.
	newsCallback = "jQuery35101792940631092459_1764599530165"
)

type newsInput struct {
	Scope  string `json:"scope" enum:"stock,macro" description:"'stock' for news of a single ticker (requires symbol); 'macro' for top financial headlines."`
	Symbol string `json:"symbol,omitempty" description:"6-digit A-share code; required when scope='stock'."`
	Limit  int    `json:"limit,omitempty" description:"Maximum number of news items to return (1-50)."`
}

var getNews = newTool(tool.Spec{
	Name:  "cn_stock_get_news",
	Title: "Get News",
	Description: "Get recent news for a specific A-share or top macro financial headlines. " +
		"Use for sentiment context before deeper analysis.",
}, func(ctx context.Context, in newsInput) (tool.Result, error) {
	scope, err := enumArg("scope", in.Scope, "stock", "macro")
	if err != nil {
		return tool.Result{}, err
	}
	limit, err := intArg("limit", in.Limit, 10, 1, maxNewsItems)
	if err != nil {
		return tool.Result{}, err
	}
	key, load := "news:macro", fetchMacroNews
	if scope == "stock" {
		code, err := stockArg(in.Symbol)
		if err != nil {
			return tool.Result{}, err
		}
		key = "news:stock:" + code
		load = func(ctx context.Context) ([]record, error) { return fetchStockNews(ctx, code) }
	}
	rows, err := cached(ctx, key, newsTTL, load)
	if err != nil {
		return tool.Result{}, err
	}
	return jsonResult(rows[:min(limit, len(rows))])
})

// emTags strips the search highlighting East Money wraps around matches.
var emTags = strings.NewReplacer("(<em>", "", "</em>)", "", "<em>", "", "</em>", "")

// fetchStockNews searches East Money's articles mentioning a code.
func fetchStockNews(ctx context.Context, code string) ([]record, error) {
	param, err := marshal(map[string]any{
		"uid":           "",
		"keyword":       code,
		"type":          []string{"cmsArticleWebOld"},
		"client":        "web",
		"clientType":    "web",
		"clientVersion": "curr",
		"param": map[string]any{
			"cmsArticleWebOld": map[string]any{
				"searchScope": "default",
				"sort":        "default",
				"pageIndex":   1,
				"pageSize":    maxNewsItems,
				"preTag":      "<em>",
				"postTag":     "</em>",
			},
		},
	})
	if err != nil {
		return nil, err
	}
	q := url.Values{"cb": {newsCallback}, "param": {string(param)}}
	headers := map[string]string{"Referer": "https://so.eastmoney.com/news/s?keyword=" + code}
	body, err := fetch(ctx, emSearchURL+"/search/jsonp", q, headers)
	if err != nil {
		return nil, err
	}
	// Unwrap the JSONP callback.
	if i, j := bytes.IndexByte(body, '('), bytes.LastIndexByte(body, ')'); i >= 0 && j > i {
		body = body[i+1 : j]
	}
	var resp struct {
		Code   int    `json:"code"`
		Msg    string `json:"msg"`
		Result *struct {
			Articles []struct {
				Date      string `json:"date"`
				Code      string `json:"code"`
				Title     string `json:"title"`
				Content   string `json:"content"`
				MediaName string `json:"mediaName"`
				URL       string `json:"url"`
			} `json:"cmsArticleWebOld"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode upstream response: %w", err)
	}
	if resp.Code != 0 || resp.Result == nil {
		return nil, fmt.Errorf("news search failed: %s (code %d)", resp.Msg, resp.Code)
	}
	rows := make([]record, 0, len(resp.Result.Articles))
	for _, a := range resp.Result.Articles {
		content := emTags.Replace(a.Content)
		content = strings.ReplaceAll(strings.ReplaceAll(content, "\u3000", ""), "\r\n", " ")
		link := a.URL
		if link == "" {
			link = "http://finance.eastmoney.com/a/" + a.Code + ".html"
		}
		rows = append(rows, record{
			{"关键词", code},
			{"新闻标题", emTags.Replace(a.Title)},
			{"新闻内容", content},
			{"发布时间", a.Date},
			{"文章来源", a.MediaName},
			{"新闻链接", link},
		})
	}
	return rows, nil
}

// fetchMacroNews reads East Money's 7x24 global financial flash news.
func fetchMacroNews(ctx context.Context) ([]record, error) {
	var resp struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Data    *struct {
			List []struct {
				Title    string `json:"title"`
				Summary  string `json:"summary"`
				ShowTime string `json:"showTime"`
				Code     string `json:"code"`
			} `json:"fastNewsList"`
		} `json:"data"`
	}
	q := url.Values{
		"client":     {"web"},
		"biz":        {"web_724"},
		"fastColumn": {"102"},
		"sortEnd":    {""},
		"pageSize":   {strconv.Itoa(maxNewsItems)},
		"req_trace":  {strconv.FormatInt(now().UnixMilli(), 10)},
	}
	if err := fetchJSON(ctx, emFastNewsURL+"/comm/web/getFastNewsList", q, &resp); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return nil, fmt.Errorf("news feed failed: %s (code %s)", resp.Message, resp.Code)
	}
	rows := make([]record, 0, len(resp.Data.List))
	for _, n := range resp.Data.List {
		rows = append(rows, record{
			{"标题", n.Title},
			{"摘要", n.Summary},
			{"发布时间", n.ShowTime},
			{"链接", "https://finance.eastmoney.com/a/" + n.Code + ".html"},
		})
	}
	return rows, nil
}
