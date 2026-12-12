package channels

import (
	"sync"

	"go.uber.org/zap"
)

// Queue runs each chat's jobs one at a time, in arrival order, while other
// chats run in parallel: a chat's messages then run in order instead of
// colliding on the thread lock. The zero value is ready to use.
type Queue struct {
	// Log reports jobs that panic (a panicking job never takes the
	// process down).
	Log *zap.Logger

	wg     sync.WaitGroup
	mu     sync.Mutex
	queues map[string][]func() // a key is present while its worker runs
	closed bool
}

// MaxBacklog bounds the jobs waiting per chat: each is a full agent run.
const MaxBacklog = 20

// Push queues job under key, reporting false when the chat's backlog is
// full or the queue is closed.
func (q *Queue) Push(key string, job func()) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	if q.queues == nil {
		q.queues = map[string][]func(){}
	}
	jobs, running := q.queues[key]
	if len(jobs) >= MaxBacklog {
		return false
	}
	q.queues[key] = append(jobs, job)
	// Started under the lock, so Close sees every worker.
	if !running {
		q.wg.Go(func() { q.drain(key) })
	}
	return true
}

// Wait blocks until every queued job has run.
func (q *Queue) Wait() { q.wg.Wait() }

// Close refuses new jobs and waits for the queued ones (shutdown).
func (q *Queue) Close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.wg.Wait()
}

// Closed reports whether the queue refuses jobs.
func (q *Queue) Closed() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.closed
}

func (q *Queue) drain(key string) {
	for {
		q.mu.Lock()
		jobs := q.queues[key]
		if len(jobs) == 0 {
			delete(q.queues, key)
			q.mu.Unlock()
			return
		}
		job := jobs[0]
		jobs[0] = nil // release the finished job's captures
		q.queues[key] = jobs[1:]
		q.mu.Unlock()
		q.run(job)
	}
}

func (q *Queue) run(job func()) {
	defer func() {
		if r := recover(); r != nil && q.Log != nil {
			q.Log.Error("channel job panicked", zap.Any("panic", r), zap.Stack("stack"))
		}
	}()
	job()
}
