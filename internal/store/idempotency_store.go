package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ojoti/mianyuDocker/internal/model"
)

var (
	ErrConflict   = errors.New("operation conflicts with current environment state")
	ErrVersion    = errors.New("environment revision has changed")
	ErrKey        = errors.New("idempotency key already used with different parameters")
	ErrQuota      = errors.New("project quota exceeded")
	ErrCapacity   = errors.New("no available node capacity")
	ErrCapability = errors.New("requested feature unavailable on this installation")
	ErrForbidden  = errors.New("insufficient scope")
	ErrInvalid    = errors.New("invalid configuration")
)

type Command struct {
	Copy                                                          *CopyInput
	commerceResize, commerceReplay                                bool
	commerceStop, fleetStop                                       bool
	Order                                                         *OrderInput
	Ports                                                         []model.Port
	Tenant, Project, Actor, RequestID, SourceIP                   string
	Method, Path, Key, Hash, Action, EnvironmentID, RetryID, ETag string
	AllowWrite, AllowOperate                                      bool
	AgentID                                                       string
	AllowPublicPorts                                              bool
	Create                                                        model.CreateEnvironmentRequest
	Patch                                                         []byte
	Grace                                                         int
	OfflineAfter                                                  time.Duration
}
type Accepted struct {
	EnvironmentID           string    `json:"environmentId"`
	OperationID             string    `json:"operationId"`
	RetriedOperationID      string    `json:"retriedOperationId,omitempty"`
	ResourceID              string    `json:"resourceId,omitempty"`
	Status                  string    `json:"status"`
	Phase                   string    `json:"phase"`
	ResolvedTemplateVersion int64     `json:"resolvedTemplateVersion,omitempty"`
	CreatedAt               time.Time `json:"createdAt"`
}

// Lock the project before comparing quota and recording the accepted command.
// A concurrent replay sees either the entire accepted response or no write.
func (db *DB) Submit(ctx context.Context, c Command) (Accepted, error) {
	var a Accepted
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return a, err
	}
	defer tx.Rollback(ctx)
	var active bool
	err = tx.QueryRow(ctx, `SELECT true FROM projects p JOIN tenants t ON t.id=p.tenant_id
		WHERE p.tenant_id=$1 AND p.id=$2 AND p.status='ACTIVE' AND t.status='ACTIVE' FOR UPDATE OF p`, c.Tenant, c.Project).Scan(&active)
	if err != nil {
		return a, err
	}
	if c.RetryID != "" {
		err = tx.QueryRow(ctx, `SELECT environment_id,operation_type FROM operations WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			c.Tenant, c.Project, c.RetryID).Scan(&c.EnvironmentID, &c.Action)
		if err != nil {
			return a, err
		}
	}
	switch c.Action {
	case "CREATE_ENVIRONMENT", "UPDATE_ENVIRONMENT", "DELETE_ENVIRONMENT", "REINSTALL_ENVIRONMENT", "PORTS_ENVIRONMENT":
		if !c.AllowWrite {
			return a, ErrForbidden
		}
	default:
		if !c.AllowOperate {
			return a, ErrForbidden
		}
	}
	var hash string
	err = tx.QueryRow(ctx, `SELECT i.request_sha256,i.response_body FROM idempotency_records i
		JOIN operations o ON o.id=i.operation_id WHERE i.tenant_id=$1 AND i.http_method=$2
		AND i.normalized_path=$3 AND i.idempotency_key=$4 AND i.expires_at>clock_timestamp()
		AND o.project_id=$5`, c.Tenant, c.Method, c.Path, c.Key, c.Project).Scan(&hash, &a)
	if err == nil {
		if c.Hash != hash {
			return Accepted{}, ErrKey
		}
		return a, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return a, err
	}
	if c.Copy != nil {
		if err = prepareCopy(ctx, tx, &c); err != nil {
			return a, err
		}
	}
	a, err = db.enqueue(ctx, tx, c)
	if err == nil && c.Copy != nil {
		err = recordCopy(ctx, tx, c, a.EnvironmentID)
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return a, ErrConflict
		}
		return a, err
	}
	body, err := json.Marshal(a)
	if err != nil {
		return a, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO idempotency_records
		(tenant_id,http_method,normalized_path,idempotency_key,request_sha256,state,response_status,response_body,operation_id,completed_at,expires_at)
		VALUES ($1,$2,$3,$4,$5,'COMPLETED',202,$6,$7,clock_timestamp(),clock_timestamp()+interval '24 hours')
		ON CONFLICT (tenant_id,http_method,normalized_path,idempotency_key) DO UPDATE
		SET request_sha256=excluded.request_sha256,response_body=excluded.response_body,operation_id=excluded.operation_id,
		completed_at=excluded.completed_at,expires_at=excluded.expires_at
		WHERE idempotency_records.expires_at<=clock_timestamp()`, c.Tenant, c.Method, c.Path, c.Key, c.Hash, body, a.OperationID)
	if err != nil {
		return a, err
	}
	if tag.RowsAffected() != 1 {
		return a, ErrKey
	}
	return a, tx.Commit(ctx)
}
