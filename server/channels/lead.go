package channels

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
)

// Lead prepares team lead runs from channel messages.
type Lead interface {
	ChannelRequest(ctx context.Context, in lead.ChannelInput) (engine.Request, error)
}

// PushCommand makes the chat it is sent in the team's push target.
const PushCommand = "/default"

// SetPushTarget makes the input's chat the team's push target and tells
// the chat.
func SetPushTarget(ctx context.Context, db *gorm.DB, log *zap.Logger, in lead.ChannelInput, out Sender) error {
	if err := lead.SetPushChannel(ctx, db, in.TeamID, in.ChannelType, in.ChatID); err != nil {
		log.Error("set push channel", zap.String("team", in.TeamID), zap.String("channel", in.ChannelType), zap.Error(err))
		_ = out.SendText(ctx, "Failed to set the push channel.")
		return err
	}
	_ = out.SendText(ctx, "This chat is now the default push channel.")
	return nil
}

// RunLead runs the team lead on the input and delivers its output to the
// chat; a run that cannot start is apologized for.
func RunLead(ctx context.Context, eng *engine.Engine, l Lead, log *zap.Logger, in lead.ChannelInput, out Sender) {
	req, err := l.ChannelRequest(ctx, in)
	if err != nil {
		log.Error("prepare lead run", zap.String("team", in.TeamID), zap.String("channel", in.ChannelType), zap.Error(err))
		_ = out.SendText(ctx, "Sorry, I encountered an error processing your request.")
		return
	}
	Run(ctx, eng, req, out, log)
}

// Run runs req for a chat and sends its output. The chat's queue orders
// its messages here; a run of the chat that reached another instance
// first is waited for instead of refused.
func Run(ctx context.Context, eng *engine.Engine, req engine.Request, out Sender, log *zap.Logger) {
	req.WaitTurn = true
	Deliver(ctx, eng.Stream(ctx, req), out, log)
}

// Enqueue queues job under key unless claim (an event's id, "" for none)
// was taken within ttl; the claim is given back when the job is not
// queued, so a redelivery gets another chance. It reports false only when
// shutting down (the platform should retry, reaching another instance); a
// full backlog drops the event with a warning.
func Enqueue(ctx context.Context, c *Cache, q *Queue, claim string, ttl time.Duration, key string, job func()) bool {
	if claim != "" && !c.Once(ctx, claim, ttl) {
		return true
	}
	if q.Push(key, job) {
		return true
	}
	if claim != "" {
		c.Forget(ctx, claim)
	}
	if q.Closed() {
		return false
	}
	if q.Log != nil {
		q.Log.Warn("chat backlog full; event dropped", zap.String("chat", key))
	}
	return true
}

// sealedReported holds the installs whose sealed credentials were logged.
var sealedReported sync.Map

// Installed looks up a centralized app install for a platform account.
func Installed(ctx context.Context, db *gorm.DB, log *zap.Logger, channelType, account string) *models.TeamChannel {
	ch, err := lead.InstalledChannel(ctx, db, channelType, account)
	switch {
	case err != nil:
		log.Error("resolve the app install", zap.String("account", account), zap.Error(err))
	case ch == nil:
		log.Warn("event from an account no team installed", zap.String("account", account))
	default:
		// Otherwise the install's messages vanish without a trace. Once per
		// install and process: a standing misconfiguration must not use up
		// the alert budget.
		if keys := ch.SealedKeys(); len(keys) > 0 {
			if _, seen := sealedReported.LoadOrStore(ch.TeamID+"/"+channelType, true); !seen {
				log.Error("channel credentials cannot be decrypted (check ENCRYPTION_KEYS)", zap.String("team", ch.TeamID),
					zap.String("channel", channelType), zap.Strings("keys", keys))
			}
		}
	}
	return ch
}
