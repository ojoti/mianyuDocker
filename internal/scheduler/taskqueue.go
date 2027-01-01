package scheduler

import (
	"context"
	"sync"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

// Log reads have no side effects and only live as long as the caller waits.
// Unlike mutations they never need a persistent job or a database copy of the logs.
type LogRequests struct {
	mu      sync.Mutex
	pending map[string]*logRequest
}
type logRequest struct {
	task  model.AgentTask
	sent  bool
	reply chan model.TaskResult
}

func (q *LogRequests) Read(ctx context.Context, node, env string, limit int, since time.Time) (model.TaskResult, bool) {
	t := model.AgentTask{ID: identity.New("log"), NodeID: node, EnvironmentID: env, Action: "LOGS", LeaseToken: identity.New("lease"), LogLimit: limit, LogSince: since}
	request := &logRequest{task: t, reply: make(chan model.TaskResult, 1)}
	q.mu.Lock()
	if q.pending == nil {
		q.pending = make(map[string]*logRequest)
	}
	if len(q.pending) >= 32 {
		q.mu.Unlock()
		return model.TaskResult{}, false
	}
	q.pending[t.ID] = request
	q.mu.Unlock()
	defer func() { q.mu.Lock(); delete(q.pending, t.ID); q.mu.Unlock() }()
	select {
	case r := <-request.reply:
		return r, true
	case <-ctx.Done():
		return model.TaskResult{}, false
	}
}
func (q *LogRequests) Lease(node string) *model.AgentTask {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, r := range q.pending {
		if !r.sent && r.task.NodeID == node {
			r.sent = true
			return &r.task
		}
	}
	return nil
}
func (q *LogRequests) Reply(node, id string, result model.TaskResult) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	r := q.pending[id]
	if r == nil || !r.sent || r.task.NodeID != node || result.LeaseToken != r.task.LeaseToken {
		return false
	}
	select {
	case r.reply <- result:
	default:
	}
	return true
}
