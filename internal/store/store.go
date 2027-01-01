package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

type DB struct {
	Pool *pgxpool.Pool
}

func New(ctx context.Context, databaseURL string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 20
	cfg.MinConns = 2
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &DB{Pool: pool}, nil
}

func (db *DB) Close() { db.Pool.Close() }

func (db *DB) Ping(ctx context.Context) error { return db.Pool.Ping(ctx) }

func (db *DB) BeginTx(ctx context.Context) (pgx.Tx, error) {
	return db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
}

type scanner interface{ Scan(...any) error }
type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type NodeInfo struct {
	ID, Hostname, Status, Arch, DockerVersion string
	Labels, Capabilities                      map[string]any
	Allocatable, Reserved                     model.NodeCapacity
	LastHeartbeat                             *time.Time
}

type EnvironmentRecord struct {
	model.Environment
	ResourceVersion int64 `json:"resourceRevision"`
}

type EnvironmentEventRow struct {
	ID              string    `json:"eventId"`
	EventType       string    `json:"eventType"`
	ResourceVersion int64     `json:"resourceRevision"`
	PreviousPhase   string    `json:"previousPhase,omitempty"`
	CurrentPhase    string    `json:"currentPhase"`
	Reason          string    `json:"reason,omitempty"`
	OccurredAt      time.Time `json:"occurredAt"`
}

type AuditLogEntry struct {
	TenantID, ProjectID, ActorType, ActorID, Action, ResourceType, ResourceID, RequestID, SourceIP string
}
