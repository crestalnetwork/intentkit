package credit

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/db"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// TestChargeThroughput measures charges per second with 64 payers charging
// concurrently (tool calls with platform fees, so every charge
// touches the shared platform accounts). It runs only with
// INTENTKIT_CREDIT_BENCH set (seconds to run, default 5).
func TestChargeThroughput(t *testing.T) {
	secs, _ := strconv.Atoi(os.Getenv("INTENTKIT_CREDIT_BENCH"))
	if os.Getenv("INTENTKIT_CREDIT_BENCH") == "" {
		t.Skip("INTENTKIT_CREDIT_BENCH not set")
	}
	if secs <= 0 {
		secs = 5
	}
	const payers = 64
	ctx := context.Background()
	_, dsn := testdb.NewWithDSN(t, true)
	gdb, err := db.OpenDSN(ctx, dsn, payers, zap.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() {
		if s, err := gdb.DB(); err == nil {
			_ = s.Close()
		}
	})
	env := &tool.Env{Config: &config.Config{PaymentEnabled: true}, DB: gdb, Settings: models.NewSettings(gdb)}
	b := New(env)
	f := &fixture{db: gdb, b: b, l: b.Ledger()}
	agent := f.agent(t, "bench-agent", "owner-team", "owner")
	for i := range payers {
		_, err := f.l.Recharge(ctx, fmt.Sprintf("payer%d", i), d("1000000"), fmt.Sprintf("rc%d", i), "")
		require.NoError(t, err)
	}
	// Warm up: create every account the charges touch.
	_, err = b.ChargeTool(ctx, run(agent, "payer0"), "x", "warm", "warm", d("1"), nil)
	require.NoError(t, err)

	var n atomic.Int64
	var wg sync.WaitGroup
	deadline := time.Now().Add(time.Duration(secs) * time.Second)
	start := time.Now()
	for i := range payers {
		wg.Go(func() {
			payer := fmt.Sprintf("payer%d", i)
			for j := 0; time.Now().Before(deadline); j++ {
				id := fmt.Sprintf("%d-%d", i, j)
				if _, err := b.ChargeTool(ctx, run(agent, payer), "x", "c", id, d("1"), nil); err != nil {
					t.Error(err)
					return
				}
				n.Add(1)
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	t.Logf("%d charges in %s: %.0f charges/s (%d payers)", n.Load(), elapsed.Round(time.Millisecond), float64(n.Load())/elapsed.Seconds(), payers)
	f.requireBalanced(t)
}
