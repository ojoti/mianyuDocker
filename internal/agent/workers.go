package agent

import (
	"context"
	"sync"
	"time"
)

// Reserve a position before starting a goroutine: a DELETE that cancels a
// running CREATE must not overtake it, even when the CPU is busy.
type dispatch struct {
	mu    sync.Mutex
	tails map[string]chan struct{}
}

func (d *dispatch) reserve(key string) (<-chan struct{}, func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	previous := d.tails[key]
	done := make(chan struct{})
	d.tails[key] = done
	return previous, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.tails[key] == done {
			delete(d.tails, key)
		}
		close(done)
	}
}

func (a *Agent) poll(ctx context.Context, queue *dispatch, lane string, n int) {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, n)
	next := lane
	for ctx.Err() == nil {
		// Do not lease work while every worker in this lane is busy.
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		task, err := a.leaseTask(ctx, next)
		if err != nil || task == nil || task.NodeID != a.config.ID {
			<-slots
			if err != nil && ctx.Err() == nil {
				a.logger.Warn("task lease failed", "lane", lane, "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(a.config.PollInterval):
			}
			continue
		}
		if lane == "work" {
			next = "tools-first"
			if task.Action == "TOOL" {
				next = "work"
			}
		}
		key := task.EnvironmentID
		if task.Action == "LOGS" {
			key = "read:" + key
		}
		previous, release := queue.reserve(key)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer release()
			if previous != nil {
				select {
				case <-previous:
				case <-ctx.Done():
					return
				}
			}
			if !task.CreatedAt.IsZero() {
				a.logger.Info("task dispatched", "taskId", task.ID, "queueMs", time.Since(task.CreatedAt).Milliseconds())
			}
			a.execute(ctx, *task)
		}()
	}
}
