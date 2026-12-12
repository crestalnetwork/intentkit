package cnstock

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

const (
	boardTTL = time.Minute
	maxTop   = 50
	// boardPage is fetched from each end of the ranking: a margin over
	// maxTop absorbs boards without a change figure, which East Money may
	// sort to either end.
	boardPage = maxTop + 10
)

// boardFilters are East Money's list filters per board kind.
var boardFilters = map[string]string{
	"industry": "m:90 t:2 f:!50",
	"concept":  "m:90 t:3 f:!50",
}

// boardColumns are akshare's board-table columns (after the rank) with
// their East Money fields.
var boardColumns = []column{
	{"板块名称", "f14", 0, asText},
	{"板块代码", "f12", 0, asText},
	{"最新价", "f2", 0, asNumber},
	{"涨跌额", "f4", 0, asNumber},
	{"涨跌幅", "f3", 0, asNumber},
	{"总市值", "f20", 0, asNumber},
	{"换手率", "f8", 0, asNumber},
	{"上涨家数", "f104", 0, asNumber},
	{"下跌家数", "f105", 0, asNumber},
	{"领涨股票", "f128", 0, asText},
	{"领涨股票-涨跌幅", "f136", 0, asNumber},
}

type boardInput struct {
	Kind string `json:"kind,omitempty" enum:"industry,concept" description:"'industry' (行业板块) or 'concept' (概念板块)."`
	Top  int    `json:"top,omitempty" description:"Return top-N gainers and bottom-N losers by % change (1-50)."`
}

type boardResult struct {
	Kind    string   `json:"kind"`
	Gainers []record `json:"gainers"`
	Losers  []record `json:"losers"`
}

var getBoard = newTool(tool.Spec{
	Name:  "cn_stock_get_board",
	Title: "Get Board",
	Description: "Get a snapshot of industry or concept boards, sorted by intraday percentage " +
		"change. Use to identify hot sectors and rotation. Returns top gainers and " +
		"top losers.",
}, func(ctx context.Context, in boardInput) (tool.Result, error) {
	kind := cmp.Or(in.Kind, "industry")
	filter, err := lookupArg("kind", kind, boardFilters)
	if err != nil {
		return tool.Result{}, err
	}
	top, err := intArg("top", in.Top, 20, 1, maxTop)
	if err != nil {
		return tool.Result{}, err
	}
	snap, err := cached(ctx, "board:"+kind, boardTTL, func(ctx context.Context) (boardResult, error) {
		return fetchBoards(ctx, filter)
	})
	if err != nil {
		return tool.Result{}, err
	}
	return jsonResult(boardResult{
		Kind:    kind,
		Gainers: snap.Gainers[:min(top, len(snap.Gainers))],
		Losers:  snap.Losers[:min(top, len(snap.Losers))],
	})
})

// fetchBoards reads both ends of the board ranking by % change: the best
// boardPage boards (best first) and the worst (worst first), each ranked
// among all boards. Two pages replace paging through every board.
func fetchBoards(ctx context.Context, filter string) (boardResult, error) {
	var (
		pages [2]emList
		errs  [2]error
		wg    sync.WaitGroup
	)
	for i, order := range []string{"1", "0"} { // descending, ascending
		wg.Go(func() {
			q := url.Values{
				"pn":     {"1"},
				"pz":     {strconv.Itoa(boardPage)},
				"po":     {order},
				"np":     {"1"},
				"ut":     {emQuoteToken},
				"fltt":   {"2"},
				"invt":   {"2"},
				"fid":    {"f3"},
				"fs":     {filter},
				"fields": {emFields(boardColumns)},
			}
			errs[i] = fetchEM(ctx, emQuoteURL+"/api/qt/clist/get", q, &pages[i])
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return boardResult{}, err
		}
	}
	total := 0
	if pages[0].Data != nil {
		total = pages[0].Data.Total
	}
	return boardResult{
		Gainers: rankBoards(pages[0].rows(), 1, func(i int) int { return i + 1 }),
		Losers:  rankBoards(pages[1].rows(), -1, func(i int) int { return total - i }),
	}, nil
}

// rankBoards orders boards by % change (dir 1: highest first, -1: lowest
// first; a missing change counts as zero, as in Python) and prefixes each
// with its rank.
func rankBoards(rows []map[string]json.RawMessage, dir int, rank func(int) int) []record {
	type board struct {
		pct float64
		row map[string]json.RawMessage
	}
	boards := make([]board, len(rows))
	for i, row := range rows {
		boards[i] = board{floatOf(rawNumber(row["f3"])), row}
	}
	slices.SortStableFunc(boards, func(a, b board) int { return dir * cmp.Compare(b.pct, a.pct) })
	out := make([]record, len(boards))
	for i, b := range boards {
		out[i] = append(record{{"排名", rank(i)}}, emRecord(b.row, boardColumns)...)
	}
	return out
}
