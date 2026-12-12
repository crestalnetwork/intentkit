package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/engine"
)

// streamRun writes a run's frames as server-sent events, one complete chat
// message per event, ending with [DONE]. Each event is written and flushed
// in one piece because clients parse event and data lines per read. A
// client that goes away detaches from the run, which keeps going and saves
// its results.
func streamRun(c *echo.Context, run *engine.Run) error {
	w := c.Response()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	ctx := c.Request().Context()
	var buf []byte
	write := func(data []byte) bool {
		// A client that stops reading must not stall the run: the deadline
		// fails the write, and the run is detached.
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
		buf = append(buf[:0], "event: message\ndata: "...)
		buf = append(buf, data...)
		buf = append(buf, "\n\n"...)
		if _, err := w.Write(buf); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	frames := run.Frames()
	for {
		select {
		case <-ctx.Done():
			run.Detach()
			return nil
		case f, ok := <-frames:
			if !ok {
				write([]byte("[DONE]"))
				return nil
			}
			data, err := json.Marshal(f)
			if err != nil {
				continue
			}
			if !write(data) {
				run.Detach()
				return nil
			}
		}
	}
}

// sseWriteTimeout bounds one event write to a stalled client.
const sseWriteTimeout = 30 * time.Second
