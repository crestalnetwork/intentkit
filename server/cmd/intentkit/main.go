// Command intentkit runs the IntentKit server.
//
// Usage:
//
//	intentkit [-mode local|team] [serve]   serve the API (default)
//	intentkit migrate                      apply database migrations and exit
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"gorm.io/gorm"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // User time zones must work even in images without zoneinfo.

	"charm.land/fantasy"
	"github.com/hack-fan/x/xlog"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/accountcheck"
	"github.com/crestalnetwork/intentkit/server/agents"
	"github.com/crestalnetwork/intentkit/server/alert"
	"github.com/crestalnetwork/intentkit/server/analytics"
	"github.com/crestalnetwork/intentkit/server/api"
	"github.com/crestalnetwork/intentkit/server/autonomous"
	"github.com/crestalnetwork/intentkit/server/bus"
	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/channels/lark"
	"github.com/crestalnetwork/intentkit/server/channels/slack"
	"github.com/crestalnetwork/intentkit/server/channels/telegram"
	"github.com/crestalnetwork/intentkit/server/channels/wechat"
	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/credit"
	"github.com/crestalnetwork/intentkit/server/db"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/infra"
	"github.com/crestalnetwork/intentkit/server/jobs"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/links"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/secret"
	"github.com/crestalnetwork/intentkit/server/storage"
	"github.com/crestalnetwork/intentkit/server/systools"
	"github.com/crestalnetwork/intentkit/server/tool"
	_ "github.com/crestalnetwork/intentkit/server/toolsets/all"
	"github.com/crestalnetwork/intentkit/server/tracing"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// shutdownGrace bounds how long in-flight runs may finish after a signal.
const shutdownGrace = 2 * time.Minute

func main() {
	mode := flag.String("mode", "local", "API mode: local (no auth) or team (Supabase auth)")
	flag.Parse()
	if err := run(api.Mode(*mode), flag.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(mode api.Mode, cmd string) error {
	// Timestamps are stored and served in UTC regardless of the host zone.
	time.Local = time.UTC
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := xlog.New(cfg.Debug)
	defer func() { _ = log.Sync() }()
	keys, err := secret.ParseKeyring(cfg.EncryptionKeys)
	if err != nil {
		return err
	}
	secret.Use(keys)
	if keys == nil {
		log.Warn("ENCRYPTION_KEYS is not set: credentials (wallet keys, bot tokens, BYOK keys) are stored unencrypted")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var rdb *redis.Client
	if cmd == "" || cmd == "serve" {
		var stopTracing func(context.Context) error
		log, stopTracing, err = tracing.Setup(ctx, cfg, log)
		if err != nil {
			return err
		}
		defer func() {
			if err := stopTracing(context.Background()); err != nil {
				log.Warn("OTLP shutdown failed", zap.Error(err))
			}
		}()
		rdb, err = infra.OpenRedis(ctx, cfg.Redis, log)
		if err != nil {
			return err
		}
		if rdb == nil {
			log.Warn("REDIS_HOST is not set: thread locks, cancels and rate limits are local to this instance; run a single instance or configure Redis")
		} else {
			defer func() { _ = rdb.Close() }()
		}
	}
	hc := llm.NewHTTPClient()
	// Error logs also reach the operators' chat. The sender logs to the
	// plain logger, so its own failures are not forwarded.
	alerts := alert.New(cfg.Alert, hc, log)
	log = alert.Forward(ctx, log, alerts, rdb, cfg.Env, cfg.Release)

	gdb, err := db.Open(ctx, cfg.DB, log)
	if err != nil {
		return err
	}
	if sqlDB, err := gdb.DB(); err == nil {
		defer func() { _ = sqlDB.Close() }()
		if err := tracing.ObserveDB(sqlDB); err != nil {
			log.Warn("database metrics unavailable", zap.Error(err))
		}
	}
	switch cmd {
	case "check":
		results, err := accountcheck.Check(ctx, gdb)
		if err != nil {
			return err
		}
		issues := 0
		for _, r := range results {
			fmt.Printf("%s: %d issues\n", r.Name, r.Issues)
			issues += r.Issues
		}
		if issues != 0 {
			return fmt.Errorf("ledger checks failed (%d issues)", issues)
		}
		return nil
	case "admin":
		return setLimit(ctx, gdb, flag.Args()[1:])
	case "migrate":
		return db.Migrate(ctx, gdb)
	case "", "serve":
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
	if mode != api.ModeLocal && mode != api.ModeTeam {
		return fmt.Errorf("unknown mode %q", mode)
	}
	if cfg.DB.AutoMigrate {
		if err := db.Migrate(ctx, gdb); err != nil {
			return err
		}
	}
	catalog, err := llm.LoadCatalog(&cfg.LLM)
	if err != nil {
		return err
	}
	reg, err := llm.NewRegistry(&cfg.LLM, catalog, hc)
	if err != nil {
		return err
	}
	if tracing.Enabled() {
		reg.Wrap(func(lm fantasy.LanguageModel, info *llm.ModelInfo) fantasy.LanguageModel {
			return tracing.WrapModel(lm, info)
		})
	}
	env := &tool.Env{
		Config:   cfg,
		DB:       gdb,
		Redis:    rdb,
		HTTP:     hc,
		Guarded:  netguard.NewClient(60 * time.Second),
		LLM:      reg,
		Settings: models.NewSettings(gdb),
		Log:      log,
		Bus:      bus.New(rdb, log),
	}
	systools.UseBus(env.Bus)
	// Assign only a real store: a typed nil would read as configured.
	if cfg.S3.Bootstrap && (mode != api.ModeLocal || cfg.S3.EndpointURL == "" || !cfg.S3.Enabled()) {
		return errors.New("AWS_S3_BOOTSTRAP requires local mode, a custom endpoint, bucket and CDN URL")
	}
	if s := storage.New(cfg, hc); s != nil {
		if cfg.S3.Bootstrap {
			if err := s.Bootstrap(ctx); err != nil {
				return fmt.Errorf("initialize storage: %w", err)
			}
		}
		env.Storage = s
	}

	if err := models.EnsureBuiltinTeam(ctx, gdb, models.SystemID); err != nil {
		return err
	}
	// A failed sync leaves the stored public agents as they were.
	if res, err := agents.SyncPublic(ctx, env); err != nil {
		log.Error("sync public agents", zap.Error(err))
	} else if res != (agents.PublicSync{}) {
		log.Info("synced public agents", zap.Int("created", res.Created), zap.Int("updated", res.Updated),
			zap.Int("archived", res.Archived), zap.Int("failed", res.Failed))
	}
	billing := credit.New(env)
	eng := engine.New(engine.Options{
		Env:            env,
		Billing:        billing,
		TaskLookup:     autonomous.Lookup(gdb),
		SystemTools:    systools.Tools,
		PromptHooks:    promptHooks(env),
		ChannelPrompts: engine.ChannelPrompts{Telegram: cfg.TelegramPrompt, Wechat: cfg.WechatPrompt},
	})
	eng.Start(ctx)
	agents.OnChange(func(a *models.Agent) { eng.InvalidateAgent(a.ID) })

	leadSvc := lead.New(env)
	systools.ActivityHook = leadSvc.PushActivity
	sched := autonomous.NewScheduler(env, eng)
	sched.Runner.Lead = leadSvc
	var background sync.WaitGroup
	background.Go(func() { env.Bus.Run(ctx) })
	if cfg.SchedulerEnabled {
		background.Go(func() {
			if err := sched.Run(ctx); err != nil && ctx.Err() == nil {
				log.Error("autonomous scheduler stopped", zap.Error(err))
			}
		})
		maintenance, err := jobs.New(gdb, log, maintenanceJobs(env, billing, alerts)...)
		if err != nil {
			return err
		}
		background.Go(func() { maintenance.Run(ctx) })
	}

	tg := telegram.New(telegram.Options{Env: env, Engine: eng, Lead: leadSvc})
	leadSvc.RegisterPusher(models.ChannelTelegram, tg)
	wx := wechat.New(wechat.Options{Env: env, Engine: eng, Lead: leadSvc})
	leadSvc.RegisterPusher(models.ChannelWechat, wx)
	lk := lark.New(lark.Options{Env: env, Engine: eng, Lead: leadSvc})
	leadSvc.RegisterPusher(models.ChannelLark, lk)
	leadSvc.RegisterInstaller(models.ChannelLark, lk)
	sl := slack.New(slack.Options{Env: env, Engine: eng, Lead: leadSvc})
	leadSvc.RegisterPusher(models.ChannelSlack, sl)
	leadSvc.RegisterInstaller(models.ChannelSlack, sl)
	chans := []channels.Service{tg, wx, lk, sl}
	webhooks := map[string]http.HandlerFunc{}
	for _, c := range chans {
		maps.Copy(webhooks, c.Webhooks())
	}
	handler, err := api.New(api.Options{Env: env, Engine: eng, Mode: mode, Lead: leadSvc, Autonomous: sched.Runner,
		Webhooks: webhooks})
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", zap.String("addr", cfg.Listen), zap.String("mode", string(mode)))
		errc <- srv.ListenAndServe()
	}()
	// After the listener: registering a webhook can bring updates at once.
	for _, c := range chans {
		background.Go(func() { c.Run(ctx) })
	}
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	_ = srv.Shutdown(sctx)
	done := make(chan struct{})
	go func() {
		background.Wait()
		sched.Runner.Wait()
		eng.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-sctx.Done():
		log.Warn("runs still active at shutdown")
	}
	mcp.For(env).Close()
	return nil
}

// sealAfter is how long an instance runs before it seals stored secrets:
// a rolling restart that adds or rotates the key is over by then, so no
// instance still without the key meets values it cannot open.
const sealAfter = 30 * time.Minute

// maintenanceJobs are the periodic jobs of the deployment (UTC schedules).
func maintenanceJobs(env *tool.Env, billing *credit.Billing, alerts *alert.Sender) []jobs.Job {
	started := time.Now()
	out := []jobs.Job{
		// Off-peak, so its model calls stay clear of the hourly jobs.
		{Name: "memory_sweep", Spec: "30 3 * * *", Run: func(ctx context.Context) error {
			return systools.RunMemorySweep(ctx, env)
		}},
		// Model context of threads idle for 90 days; chat logs stay.
		{Name: "cleanup_threads", Spec: "20 2 * * *", Run: func(ctx context.Context) error {
			_, err := models.CleanupIdleThreads(ctx, env.DB, time.Now().AddDate(0, 0, -90), 500)
			return err
		}},
		{Name: "issue_plan_credits", Spec: "0 * * * *", Run: func(ctx context.Context) error {
			_, err := billing.Ledger().IssueDuePlanCredits(ctx)
			return err
		}},
		{Name: "update_agent_action_cost", Spec: "40 * * * *", Run: func(ctx context.Context) error {
			_, err := analytics.UpdateActionCosts(ctx, env.DB)
			return err
		}},
		// Seals plaintext credentials and those under a retired key; the
		// first runs after sealAfter (a slot that fires earlier, e.g. a
		// missed one at startup, waits for the next hour).
		{Name: "seal_secrets", Spec: "17 * * * *", Run: func(ctx context.Context) error {
			if time.Since(started) < sealAfter {
				return nil
			}
			n, err := models.SealStoredSecrets(ctx, env.DB)
			if n > 0 {
				env.Log.Info("sealed stored secrets", zap.Int("values", n))
			}
			return err
		}},
		// The usage page reads 30 days; keep 90.
		{Name: "cleanup_byok_usage", Spec: "50 2 * * *", Run: func(ctx context.Context) error {
			_, err := models.DeleteBYOKUsageBefore(ctx, env.DB, time.Now().AddDate(0, 0, -90))
			return err
		}},
	}
	if !env.Config.PaymentEnabled {
		return out
	}
	ledger := billing.Ledger()
	return append(out,
		jobs.Job{Name: "refill_free_credits", Spec: "0 0 * * *", Run: func(ctx context.Context) error {
			_, err := ledger.RefillAll(ctx)
			return err
		}},
		jobs.Job{Name: "update_agent_statistics", Spec: "1 0 * * *", Run: func(ctx context.Context) error {
			_, err := analytics.UpdateStatistics(ctx, env.DB)
			return err
		}},
		jobs.Job{Name: "quick_account_checks", Spec: "30 */8 * * *", Run: func(ctx context.Context) error {
			_, err := accountcheck.QuickChecks(ctx, env.DB, alerts)
			return err
		}},
		jobs.Job{Name: "slow_account_checks", Spec: "0 0,12 * * *", Run: func(ctx context.Context) error {
			_, err := accountcheck.SlowChecks(ctx, env.DB, alerts)
			return err
		}},
	)
}

// promptHooks are the system prompt sections contributed outside the
// engine: system tools, and the lead's linked-apps section.
func promptHooks(env *tool.Env) map[engine.PromptSlot][]engine.PromptHook {
	hooks := systools.PromptHooks()
	hooks[engine.SlotAgent] = append(hooks[engine.SlotAgent], wallets.PromptHook, links.For(env).PromptSection)
	return hooks
}

func setLimit(ctx context.Context, db *gorm.DB, args []string) error {
	if len(args) != 3 || args[0] != "set-public-agent-limit" || args[1] == "" {
		return errors.New("usage: intentkit admin set-public-agent-limit TEAM LIMIT")
	}
	limit, err := strconv.ParseInt(args[2], 10, 32)
	if err != nil || limit < 0 {
		return errors.New("limit must be a non-negative integer")
	}
	res := db.WithContext(ctx).Model(&models.Team{}).Where("id = ?", args[1]).Update("public_agent_limit", limit)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("team not found")
	}
	return nil
}
