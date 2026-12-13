package systools

import (
	"context"
	"crypto/sha256"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/textutil"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

// A reader is bound to one run. Only the extraction is reusable. Every
// request still goes through URL checks, a fresh read and render pacing.
type pageReader struct {
	mu    sync.Mutex
	next  int
	pages [4]*pageExtraction
}

type pageExtraction struct {
	digest [sha256.Size]byte
	ready  chan struct{}
	text   string // published by closing ready, empty on failure
}

func (r *pageReader) reserve(digest [sha256.Size]byte) (*pageExtraction, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.pages {
		if p != nil && p.digest == digest {
			return p, false
		}
	}
	p := &pageExtraction{digest: digest, ready: make(chan struct{})}
	r.pages[r.next] = p
	r.next = (r.next + 1) % len(r.pages)
	return p, true
}

func (r *pageReader) finish(p *pageExtraction) {
	if p.text == "" {
		r.mu.Lock()
		for i, entry := range r.pages {
			if entry == p {
				r.pages[i] = nil
			}
		}
		r.mu.Unlock()
	}
	close(p.ready)
}

// Pass a short note through unchanged when it has no links, embedded
// elements or common signs of page chrome. Leave ambiguous pages to the
// configured extractor.
var pageChrome = regexp.MustCompile(`(?i)\]\(|\]\[|\]:|https?://|<[/!a-z]|\b(cookie[s]?|menu|subscribe|advertisement|privacy|newsletter|sign (in|up)|log in|navigation|terms of use)\b|菜单|订阅|广告|登录|隐私`)

const (
	shortPageBytes  = 2048
	maxCleanupBytes = 2 * maxPageBytes
	sourceCutNotice = "\n\n... (source truncated before cleanup)"
)

func (r *pageReader) clean(ctx context.Context, s *tool.Scope, content string, stats *tracing.WebpageStats) string {
	start := time.Now()
	defer func() { stats.Clean = time.Since(start) }()
	stats.SourceBytes = len(content)
	if len(content) <= shortPageBytes && !pageChrome.MatchString(content) {
		stats.Cleanup = "plain"
		return content
	}
	stats.Cleanup = "unavailable"
	if s.Env.LLM == nil {
		return truncatePage(content)
	}
	info := s.Env.LLM.Catalog().PickLongContext()
	if info == nil {
		return truncatePage(content)
	}
	// Bound work even if a renderer supplies megabytes of markup. Reserve
	// half the context for the output and count input bytes conservatively.
	limit := min(maxCleanupBytes, info.ContextLength/2-len(cleanContentPrompt)-128)
	if limit < shortPageBytes {
		return truncatePage(content)
	}
	stats.Cleanup = "fallback"
	if ctx.Err() != nil {
		return truncatePage(content)
	}

	p, owner := r.reserve(sha256.Sum256([]byte(content)))
	if !owner {
		select {
		case <-ctx.Done():
		case <-p.ready:
			if p.text != "" {
				stats.Cleanup = "reused"
				return p.text
			}
		}
		return truncatePage(content)
	}
	defer r.finish(p)
	input, clipped := textutil.Cut(content, limit)
	stats.CleanupInputBytes = len(input)
	cleanCtx := tracing.WithPurpose(ctx, tracing.PurposeWebpage)
	text, usage, err := s.Env.LLM.Complete(cleanCtx, info, cleanContentPrompt, input)
	if s.ChargeInternalLLM != nil && (err == nil || usage != (tool.InternalUsage{})) {
		s.ChargeInternalLLM(ctx, info, usage)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.Env.Log.Warn("could not clean webpage")
		}
		return truncatePage(content)
	}
	if strings.TrimSpace(text) == "" || ctx.Err() != nil {
		return truncatePage(content)
	}
	stats.Cleanup = "generated"
	if clipped {
		text, _ = textutil.Cut(text, maxPageBytes-len(sourceCutNotice))
		text += sourceCutNotice
	}
	p.text = strings.Clone(truncatePage(text))
	return p.text
}
