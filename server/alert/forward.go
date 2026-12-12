package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"golang.org/x/time/rate"

	"github.com/crestalnetwork/intentkit/server/textutil"
)

// The Python service's alert handler limit: at most forwardBurst error logs
// reach the chat per forwardWindow across replicas sharing Redis.
const (
	forwardBurst  = 3
	forwardWindow = time.Minute
	// forwardStackBytes keeps a stack trace from crowding out the message.
	forwardStackBytes = 1500
)

// Forward tees log into a core that sends entries at Error and above to the
// operators' chat, as the Python service's alert handler did. Entries over
// the rate limit are dropped before they are formatted, sending runs in the
// background so logging never blocks, and the next alert that gets through
// counts what was held back. Without a configured alert service log is
// returned unchanged. s must log to log itself (never to the returned
// logger), so a failing send cannot feed back into the chat.
func Forward(ctx context.Context, log *zap.Logger, s *Sender, rdb *redis.Client, env, release string) *zap.Logger {
	if !s.configured() {
		return log
	}
	f := newForwarder(s, log, env, release, forwardBurst, forwardWindow)
	f.redis = rdb
	return tee(ctx, log, f)
}

func newForwarder(s *Sender, log *zap.Logger, env, release string, burst int, window time.Duration) *forwarder {
	return &forwarder{s: s, log: log.Named("alert"), env: env, release: release,
		lim: rate.NewLimiter(rate.Every(window/time.Duration(burst)), burst), q: make(chan pendingAlert, burst)}
}

// tee runs the asynchronous sender for the lifetime of ctx.
func tee(ctx context.Context, log *zap.Logger, f *forwarder) *zap.Logger {
	go f.run(ctx)
	return log.WithOptions(zap.WrapCore(func(c zapcore.Core) zapcore.Core {
		return zapcore.NewTee(c, &forwardCore{f: f})
	}))
}

type forwarder struct {
	s            *Sender
	log          *zap.Logger
	env, release string
	lim          *rate.Limiter
	q            chan pendingAlert
	redis        *redis.Client
	held         atomic.Int64
}

type pendingAlert struct {
	text string
	held int64
}

// Use the same sorted set and epoch-second scores as the legacy Python service.
const sharedAlertKey = "intentkit:alert:rate_limit:alert"

var admitShared = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) + tonumber(t[2]) / 1000000
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - tonumber(ARGV[1]))
local count = redis.call('ZCARD', KEYS[1])
if count >= tonumber(ARGV[2]) then return 0 end
redis.call('ZADD', KEYS[1], now, t[1] .. ':' .. t[2] .. ':' .. count)
redis.call('EXPIRE', KEYS[1], ARGV[1])
return 1`)

func (f *forwarder) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-f.q:
			if f.redis != nil {
				accepted, err := admitShared.Run(ctx, f.redis, []string{sharedAlertKey}, int(forwardWindow.Seconds()), forwardBurst).Int()
				if err == nil && accepted == 0 {
					f.held.Add(msg.held + 1)
					continue
				}
				if err != nil && ctx.Err() == nil {
					f.log.Warn("shared alert limiter unavailable; using local limit", zap.Error(err))
				}
			}
			if msg.held > 0 {
				msg.text += fmt.Sprintf("\n\n(%d more errors on this instance were not forwarded)", msg.held)
			}
			if err := f.s.Send(ctx, msg.text); err != nil && ctx.Err() == nil {
				f.log.Warn("forward error log", zap.Error(err))
			}
		}
	}
}

// admit reports whether an entry may be sent, counting the ones held back.
func (f *forwarder) admit() bool {
	if f.lim.Allow() {
		return true
	}
	f.held.Add(1)
	return false
}

func (f *forwarder) enqueue(e zapcore.Entry, fields map[string]any) {
	var b strings.Builder
	fmt.Fprintf(&b, "🚨 %s | %s\n📦 %s | 🌍 %s\n\n%s", e.Level.CapitalString(), e.LoggerName, f.release, f.env, e.Message)
	if len(fields) > 0 {
		j, _ := json.Marshal(fields)
		b.WriteString("\n")
		b.Write(j)
	}
	if e.Caller.Defined {
		b.WriteString("\n" + e.Caller.TrimmedPath())
	}
	if e.Stack != "" {
		stack, _ := textutil.Cut(e.Stack, forwardStackBytes)
		b.WriteString("\n\n" + stack)
	}
	n := f.held.Swap(0)
	select {
	case f.q <- pendingAlert{text: b.String(), held: n}:
	default:
		f.held.Add(n + 1)
	}
}

// forwardCore hands Error and above entries, with their fields, to the
// forwarder.
type forwardCore struct {
	f      *forwarder
	fields []zapcore.Field
}

func (c *forwardCore) Enabled(l zapcore.Level) bool { return l >= zapcore.ErrorLevel }

func (c *forwardCore) With(fields []zapcore.Field) zapcore.Core {
	return &forwardCore{f: c.f, fields: slices.Concat(c.fields, chatFields(fields))}
}

func (c *forwardCore) Check(e zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(e.Level) && c.f.admit() {
		return ce.AddCore(e, c)
	}
	return ce
}

func (c *forwardCore) Write(e zapcore.Entry, fields []zapcore.Field) error {
	enc := zapcore.NewMapObjectEncoder()
	for _, f := range c.fields {
		f.AddTo(enc)
	}
	for _, f := range chatFields(fields) {
		f.AddTo(enc)
	}
	c.f.enqueue(e, enc.Fields)
	return nil
}

func (c *forwardCore) Sync() error { return nil }

// Chat is external to the log store. Only operational identifiers cross that
// boundary; errors, URLs, panic values and SQL can contain request data.
func chatFields(fields []zapcore.Field) []zapcore.Field {
	var out []zapcore.Field
	for _, f := range fields {
		switch f.Key {
		case "agent", "team", "channel", "job", "tool", "sqlstate":
			if f.Type == zapcore.StringType {
				out = append(out, f)
			}
		}
	}
	return out
}
