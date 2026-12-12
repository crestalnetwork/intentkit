package telegram

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
)

// pollWait is the long-poll timeout: Telegram holds the request up to
// this long when there are no updates.
const pollWait = 30 * time.Second

// startPollers lets every bot without a poller here (and not waiting
// out a bad token) try to take its lease; the winner polls until the lease
// or the bot goes away.
func (s *Service) startPollers(ctx context.Context) {
	now := time.Now().UnixNano()
	var ids []string
	for _, e := range s.entries() {
		if now >= e.pollWait.Load() {
			ids = append(ids, e.id)
		}
	}
	s.pollers.Start(ctx, ids)
}

// poll runs a bot's long poll while this instance holds its lease.
func (s *Service) poll(ctx context.Context, id string) {
	s.mu.RLock()
	e := s.bots[id]
	s.mu.RUnlock()
	if e == nil {
		return
	}
	if err := s.identify(ctx, e); err != nil {
		s.log.Warn("Telegram bot not polled", zap.String("bot", e.id), zap.String("owner", e.owner), zap.Error(err))
		e.pollWait.Store(time.Now().Add(retryDelay(err)).UnixNano())
		return
	}
	// getUpdates is refused while a webhook is set (a deployment that
	// used webhooks before); deleting none is fine.
	if err := e.bot.deleteWebhook(ctx); err != nil {
		s.log.Warn("delete Telegram webhook before polling", zap.String("bot", e.id), zap.Error(err))
	}
	var offset int64
	retry := channels.Retry{Log: s.log, What: "Telegram getUpdates"}
	for {
		updates, err := e.bot.getUpdates(ctx, offset, pollWait)
		if ctx.Err() != nil {
			// Confirm the handled batch so the next owner does not get
			// it again.
			if offset > 0 {
				cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = e.bot.getUpdates(cctx, offset, 0)
				cancel()
			}
			return
		}
		if err != nil {
			var after time.Duration
			var ae *apiError
			if errors.As(err, &ae) {
				after = time.Duration(ae.RetryAfter) * time.Second
			}
			if !retry.Failed(ctx, err, after, zap.String("bot", e.id)) {
				return
			}
			continue
		}
		retry.Succeeded(zap.String("bot", e.id))
		for i := range updates {
			if updates[i].UpdateID >= offset {
				offset = updates[i].UpdateID + 1
				s.dispatch(ctx, e, &updates[i])
			}
		}
	}
}
