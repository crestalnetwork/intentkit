// Package cryptopanic fetches BTC/ETH news from the CryptoPanic aggregator
// and frames recent headlines for sentiment analysis.
package cryptopanic

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed cryptopanic.png
var icon []byte

// postsURL is the CryptoPanic posts endpoint; a variable so tests can point
// it at a fake.
var postsURL = "https://cryptopanic.com/api/v1/posts/"

func init() {
	tool.Register(&tool.Toolset{
		Name:  "cryptopanic",
		Title: "CryptoPanic",
		Description: "CryptoPanic is a news aggregator platform indicating impact on price and market for " +
			"traders and cryptocurrency enthusiasts.",
		Tags:      []string{"Analytics", "Crypto", "Knowledge Base"},
		Web3:      true,
		Icon:      "cryptopanic.png",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.CryptoPanic != "" },
		Tools:     []*tool.Tool{fetchCryptoNews, fetchCryptoSentiment},
	})
}

// normalizeCurrency maps the input to a supported currency, BTC by default.
func normalizeCurrency(c string) string {
	c = strings.ToUpper(strings.TrimSpace(c))
	if c != "ETH" {
		return "BTC"
	}
	return c
}

type newsItem struct {
	Title       string `json:"title"`
	PublishedAt string `json:"published_at"`
	Source      string `json:"source"`
}

// fetchNews returns the latest posts for currency, newest first, with
// duplicate titles removed.
func fetchNews(ctx context.Context, currency string) ([]newsItem, error) {
	var resp struct {
		Results []struct {
			Title       string `json:"title"`
			PublishedAt string `json:"published_at"`
			Source      struct {
				Domain string `json:"domain"`
			} `json:"source"`
		} `json:"results"`
	}
	err := tool.DoJSON(ctx, tool.Request{
		URL: postsURL,
		Query: url.Values{
			"auth_token": {tool.ScopeFrom(ctx).Env.Config.Tools.CryptoPanic},
			"public":     {"true"},
			"currencies": {currency},
			"sort":       {"-published_at"},
		},
		Timeout: 10 * time.Second,
	}, &resp)
	if err != nil {
		return nil, fmt.Errorf("error fetching news from CryptoPanic: %w", redact(err))
	}
	seen := make(map[string]bool, len(resp.Results))
	items := make([]newsItem, 0, len(resp.Results))
	for _, p := range resp.Results {
		if seen[p.Title] {
			continue
		}
		seen[p.Title] = true
		items = append(items, newsItem{
			Title:       p.Title,
			PublishedAt: cmp.Or(p.PublishedAt, "Unknown"),
			Source:      cmp.Or(p.Source.Domain, "CryptoPanic"),
		})
	}
	return items, nil
}

// redact drops the request URL from transport errors: its query carries
// the API key.
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s request failed: %w", ue.Op, ue.Err)
	}
	return err
}

type newsInput struct {
	Query    string `json:"query" description:"Search query (e.g., 'btc news')"`
	Currency string `json:"currency,omitempty" description:"BTC or ETH"`
}

var fetchCryptoNews = tool.New(tool.Spec{
	Name:        "fetch_crypto_news",
	Title:       "Fetch Crypto News",
	Description: "Fetch latest crypto news for BTC or ETH from CryptoPanic, sorted by recency.",
	Parallel:    true,
}, func(ctx context.Context, in newsInput) (tool.Result, error) {
	currency := normalizeCurrency(in.Currency)
	items, err := fetchNews(ctx, currency)
	if err != nil {
		return tool.Result{}, err
	}
	summary := fmt.Sprintf("No news posts found for %s.", currency)
	if len(items) > 0 {
		summary = fmt.Sprintf("Fetched %d unique news posts for %s, sorted by recency.", len(items), currency)
	}
	return tool.JSON(map[string]any{"currency": currency, "news_items": items, "summary": summary})
})

type sentimentInput struct {
	Currency string `json:"currency,omitempty" description:"BTC or ETH"`
}

// maxHeadlines is how many headlines the sentiment prompt carries.
const maxHeadlines = 5

const insightsPrompt = `%s Headlines (%d posts):
%s

Analyze these headlines for %s. Summarize trends, opportunities, and risks. Classify outlook as Bullish/Bearish with buy/sell/hold opinion. Provide concise analysis without headings.`

var fetchCryptoSentiment = tool.New(tool.Spec{
	Name:        "fetch_crypto_sentiment",
	Title:       "Fetch Crypto Sentiment",
	Description: "Provides AI-driven market sentiment analysis for BTC or ETH based on recent news.",
	Parallel:    true,
}, func(ctx context.Context, in sentimentInput) (tool.Result, error) {
	currency := normalizeCurrency(in.Currency)
	items, err := fetchNews(ctx, currency)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to fetch news for analysis: %w", err)
	}
	var headlines []string
	for _, it := range items[:min(len(items), maxHeadlines)] {
		headlines = append(headlines, it.Title)
	}
	summary := fmt.Sprintf("Generated insights for %s based on %d news items sorted by recency.", currency, len(items))
	if len(items) == 0 {
		headlines = []string{"No recent news available"}
		summary = fmt.Sprintf("No news found for %s to analyze.", currency)
	}
	var numbered strings.Builder
	for i, h := range headlines {
		if i > 0 {
			numbered.WriteByte('\n')
		}
		fmt.Fprintf(&numbered, "%d. %s", i+1, h)
	}
	return tool.JSON(map[string]any{
		"currency":    currency,
		"total_posts": len(items),
		"headlines":   headlines,
		"prompt":      fmt.Sprintf(insightsPrompt, currency, len(items), numbered.String(), currency),
		"summary":     summary,
	})
})
