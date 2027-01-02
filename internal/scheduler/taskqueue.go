package scheduler

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

// The request, node poll and result may reach different control planes.
// Only sealed payloads live in the short-lived PostgreSQL mailbox.
type LogRequests struct {
	DB   *store.DB
	Seal func(string, any) ([]byte, error)
	Open func(string, []byte, any) error
}

func (q LogRequests) Read(ctx context.Context, node, env string, limit int, since time.Time) (model.TaskResult, error) {
	t := model.AgentTask{ID: identity.New("log"), NodeID: node, EnvironmentID: env, Action: "LOGS", LeaseToken: identity.New("lease"), LogLimit: limit, LogSince: since}
	var result model.TaskResult
	if err := q.submit(ctx, t); err != nil {
		return result, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, _ = q.DB.Pool.Exec(cleanup, `DELETE FROM log_requests WHERE id=$1`, t.ID)
	}()
	poll := time.NewTicker(150 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-poll.C:
			var data []byte
			err := q.DB.Pool.QueryRow(ctx, `SELECT reply FROM log_requests WHERE id=$1 AND deadline>clock_timestamp()`, t.ID).Scan(&data)
			if err != nil {
				return result, err
			}
			if data != nil {
				err := q.Open("logs:response:"+t.ID, data, &result)
				return result, err
			}
		}
	}
}

func (q LogRequests) submit(ctx context.Context, t model.AgentTask) error {
	data, err := q.Seal("logs:request:"+t.ID, t)
	if err != nil {
		return err
	}
	tx, err := q.DB.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(734598012)`); err != nil {
		return err
	}
	token := sha256.Sum256([]byte(t.LeaseToken))
	tag, err := tx.Exec(ctx, `INSERT INTO log_requests(id,node_id,environment_id,token_digest,payload)
		SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM log_requests WHERE deadline>clock_timestamp())<32
		AND EXISTS(SELECT 1 FROM environments WHERE id=$3 AND node_id=$2 AND deleted_at IS NULL)`,
		t.ID, t.NodeID, t.EnvironmentID, token[:], data)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return store.ErrCapacity
	}
	return tx.Commit(ctx)
}

func (q LogRequests) Lease(ctx context.Context, node string) (*model.AgentTask, error) {
	var id, env string
	var data []byte
	err := q.DB.Pool.QueryRow(ctx, `UPDATE log_requests SET leased=true WHERE id=(
		SELECT l.id FROM log_requests l JOIN environments e ON e.id=l.environment_id AND e.node_id=l.node_id
		WHERE l.node_id=$1 AND NOT l.leased AND l.deadline>clock_timestamp() AND e.deleted_at IS NULL
		ORDER BY l.deadline LIMIT 1 FOR UPDATE OF l SKIP LOCKED)
		RETURNING id,environment_id,payload`, node).Scan(&id, &env, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t model.AgentTask
	if err := q.Open("logs:request:"+id, data, &t); err != nil {
		return nil, err
	}
	if t.ID != id || t.NodeID != node || t.EnvironmentID != env || t.Action != "LOGS" {
		return nil, store.ErrInvalid
	}
	return &t, nil
}

func (q LogRequests) Reply(ctx context.Context, node, id string, result model.TaskResult) error {
	if result.LeaseToken == "" || len(result.Logs) > 1000 {
		return store.ErrInvalid
	}
	remaining := 256 << 10
	for _, line := range result.Logs {
		remaining -= len(line)
		if remaining < 0 {
			return store.ErrInvalid
		}
	}
	data, err := q.Seal("logs:response:"+id, model.TaskResult{Success: result.Success, Logs: result.Logs})
	if err != nil {
		return err
	}
	token := sha256.Sum256([]byte(result.LeaseToken))
	tag, err := q.DB.Pool.Exec(ctx, `UPDATE log_requests SET reply=$4 WHERE id=$1 AND node_id=$2
		AND token_digest=$3 AND leased AND reply IS NULL AND deadline>clock_timestamp()`, id, node, token[:], data)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return store.ErrConflict
	}
	return nil
}
