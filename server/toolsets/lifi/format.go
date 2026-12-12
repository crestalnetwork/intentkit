package lifi

import (
	"cmp"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
)

// formatQuote renders a quote as markdown.
func formatQuote(q *quote) string {
	a, e := q.Action, q.Estimate
	var b strings.Builder
	b.WriteString("### Token Transfer Quote\n\n")
	fmt.Fprintf(&b, "**From:** %s %s on %s\n", formatAmount(a.FromAmount, a.FromToken.decimals()),
		cmp.Or(a.FromToken.Symbol, "Unknown"), chainNameOf(a.FromChainID))
	fmt.Fprintf(&b, "**To:** %s %s on %s\n", formatAmount(e.ToAmount, a.ToToken.decimals()),
		cmp.Or(a.ToToken.Symbol, "Unknown"), chainNameOf(a.ToChainID))
	fmt.Fprintf(&b, "**Minimum Received:** %s %s\n", formatAmount(e.ToAmountMin, a.ToToken.decimals()),
		cmp.Or(a.ToToken.Symbol, "Unknown"))
	fmt.Fprintf(&b, "**Bridge/Exchange:** %s\n\n", cmp.Or(q.Tool, "Unknown"))
	if e.FromAmountUSD != "" && e.ToAmountUSD != "" {
		fmt.Fprintf(&b, "**Value:** $%s → $%s\n\n", e.FromAmountUSD, e.ToAmountUSD)
	}
	if d, ok := e.ExecutionDuration.float(); ok && d != 0 {
		fmt.Fprintf(&b, "**Estimated Time:** %s\n\n", formatDuration(int64(d)))
	}
	var fees []cost
	for _, s := range q.IncludedSteps {
		fees = append(fees, s.Estimate.FeeCosts...)
	}
	if len(fees) > 0 {
		b.WriteString(formatCosts("**Fees:**\n", "Total Fees", fees, func(c cost) string {
			pct := ""
			if c.Percentage != "" && c.Percentage != "0" {
				if p, ok := c.Percentage.float(); ok {
					pct = fmt.Sprintf(" (%.3f%%)", p*100)
				}
			}
			return fmt.Sprintf("%s: %s %s%s", cmp.Or(c.Name, "Unknown fee"),
				formatAmount(c.Amount, c.Token.decimals()), c.Token.Symbol, pct)
		}) + "\n")
	}
	if len(e.GasCosts) > 0 {
		b.WriteString(formatCosts("**Gas Cost:**\n", "Total Gas", e.GasCosts, func(c cost) string {
			return fmt.Sprintf("%s: %s %s", cmp.Or(c.Type, "SEND"),
				formatAmount(c.Amount, c.Token.decimals()), cmp.Or(c.Token.Symbol, "ETH"))
		}) + "\n")
	}
	if len(q.IncludedSteps) > 1 {
		b.WriteString("**Route:**\n")
		for i, s := range q.IncludedSteps {
			fmt.Fprintf(&b, "%d. %s (%s)\n", i+1, cmp.Or(s.Tool, "Unknown"), cmp.Or(s.Type, "unknown"))
		}
		b.WriteString("\n")
	}
	b.WriteString("---\n*Use lifi_token_execute to perform this transfer*")
	return b.String()
}

// formatCosts lists fee or gas costs with their USD values and a USD total.
func formatCosts(header, totalLabel string, costs []cost, line func(cost) string) string {
	var b strings.Builder
	b.WriteString(header)
	total := 0.0
	for _, c := range costs {
		b.WriteString("- " + line(c))
		if usd, ok := c.AmountUSD.float(); ok && usd > 0 {
			fmt.Fprintf(&b, " ($%s)", c.AmountUSD)
			total += usd
		}
		b.WriteString("\n")
	}
	if total > 0 {
		fmt.Fprintf(&b, "- **%s:** ~$%.4f\n", totalLabel, total)
	}
	return b.String()
}

func chainNameOf(id flex) string {
	n, err := strconv.ParseInt(string(id), 10, 64)
	if err != nil {
		return "Chain " + string(id)
	}
	return chainName(n)
}

// formatAmount renders base units as a human amount: two decimals with
// thousands separators from 1,000, four from 1, six from 0.01, else eight.
// Unparsable amounts are returned as given.
func formatAmount(amount flex, decimals int32) string {
	s := strings.TrimSpace(string(amount))
	if s == "" {
		s = "0"
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return string(amount)
	}
	f, _ := decimal.NewFromBigInt(v, -decimals).Float64()
	switch {
	case f >= 1000:
		whole, frac, _ := strings.Cut(strconv.FormatFloat(f, 'f', 2, 64), ".")
		return groupThousands(whole) + "." + frac
	case f >= 1:
		return strconv.FormatFloat(f, 'f', 4, 64)
	case f >= 0.01:
		return strconv.FormatFloat(f, 'f', 6, 64)
	default:
		return strconv.FormatFloat(f, 'f', 8, 64)
	}
}

// groupThousands inserts commas into a non-negative integer string.
func groupThousands(s string) string {
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// formatDuration renders seconds as "N seconds", "M minutes S seconds" or
// "H hours M minutes".
func formatDuration(d int64) string {
	switch {
	case d < 60:
		return fmt.Sprintf("%d seconds", d)
	case d < 3600:
		return fmt.Sprintf("%d minutes %d seconds", d/60, d%60)
	default:
		return fmt.Sprintf("%d hours %d minutes", d/3600, d%3600/60)
	}
}
