package engine

import (
	"context"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// SubAgentTimeout bounds one call_agent run.
const SubAgentTimeout = 10 * time.Minute

// subCaller runs sub-agents on behalf of a run. Sub-runs inherit the
// caller's context, so cancelling the caller (user cancel, timeout) stops
// the whole call chain.
type subCaller struct {
	e  *Engine
	st *runState
}

func (e *Engine) caller(st *runState) tool.AgentCaller {
	return subCaller{e: e, st: st}
}

// CallAgent implements tool.AgentCaller. Access checks (whitelist, depth,
// thread ownership) are the calling tool's job.
func (c subCaller) CallAgent(ctx context.Context, req tool.CallRequest) ([]models.ChatMessage, error) {
	s := c.st.scope
	entry := s.Entrypoint
	msg := models.ChatMessage{
		AgentID:    req.AgentID,
		ChatID:     req.ChatID,
		AuthorID:   s.Agent.ID,
		AuthorType: models.AuthorInternal,
		ThreadType: &entry,
		Message:    req.Message,
	}
	if s.UserID != "" {
		uid := s.UserID
		msg.UserID = &uid
	}
	if len(req.Attachments) > 0 {
		msg.Attachments = models.NewJSONB(req.Attachments)
	}
	payer := s.Payer
	if payer == "" {
		payer = s.TeamID
	}
	// The sub-run acts for the same team as the caller, so the caller's
	// own agents keep their own-team tools.
	team := req.TeamID
	if team == "" {
		team = s.TeamID
	}
	ctx, cancel := context.WithTimeout(ctx, SubAgentTimeout)
	defer cancel()
	out := c.e.Execute(ctx, Request{
		Message:    msg,
		TeamID:     team,
		Payer:      payer,
		CallDepth:  s.CallDepth + 1,
		Inherit:    true,
		Agent:      req.Agent,
		ExtraTools: req.ExtraTools,
	})
	if err := ctx.Err(); err != nil {
		return out, err
	}
	return out, nil
}
