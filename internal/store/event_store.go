package store

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// CreateEnvironmentEvent 记录一条环境事件。
func (db *DB) CreateEnvironmentEvent(ctx context.Context, tx pgx.Tx, eventID, tenantID, projectID, envID, opID, eventType string, resourceVersion int64, prevPhase, curPhase, reason string) error {
	var opVal any
	if opID != "" {
		opVal = opID
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO environment_events (id, tenant_id, project_id, environment_id, operation_id, event_type, resource_version, previous_phase, current_phase, reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''))
	`, eventID, tenantID, projectID, envID, opVal, eventType, resourceVersion, prevPhase, curPhase, reason)
	return err
}

// ListEnvironmentEvents 按 occurred_at DESC 查询环境事件，cursor 为 occurred_at 的 RFC3339 表示。
func (db *DB) ListEnvironmentEvents(ctx context.Context, tenantID, envID string, limit int, cursor string) ([]EnvironmentEventRow, string, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	args := []any{tenantID, envID}
	query := `
		SELECT id, event_type, resource_version, previous_phase, current_phase, reason, occurred_at
		FROM environment_events
		WHERE tenant_id = $1 AND environment_id = $2`
	if cursor != "" {
		ct, err := time.Parse(time.RFC3339Nano, cursor)
		if err == nil {
			args = append(args, ct)
			query += ` AND occurred_at < $` + strconv.Itoa(len(args))
		}
	}
	args = append(args, limit)
	query += ` ORDER BY occurred_at DESC LIMIT $` + strconv.Itoa(len(args))

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	events := []EnvironmentEventRow{}
	for rows.Next() {
		var e EnvironmentEventRow
		var prevPhase, curPhase, reason *string
		if err := rows.Scan(&e.ID, &e.EventType, &e.ResourceVersion, &prevPhase, &curPhase, &reason, &e.OccurredAt); err != nil {
			return nil, "", err
		}
		if prevPhase != nil {
			e.PreviousPhase = *prevPhase
		}
		if curPhase != nil {
			e.CurrentPhase = *curPhase
		}
		if reason != nil {
			e.Reason = *reason
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}

	nextCursor := ""
	if len(events) == limit {
		nextCursor = events[len(events)-1].OccurredAt.Format(time.RFC3339Nano)
	}
	return events, nextCursor, nil
}

// CreateOutboxEvent 向 outbox 写入一条待发布事件。
func (db *DB) CreateOutboxEvent(ctx context.Context, tx pgx.Tx, eventID, tenantID, projectID, aggType, aggID, eventType string, resourceVersion int64, payload []byte) error {
	var rv any = resourceVersion
	_, err := tx.Exec(ctx, `
		INSERT INTO outbox_events (id, tenant_id, project_id, aggregate_type, aggregate_id, event_type, resource_version, payload)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8)
	`, eventID, tenantID, projectID, aggType, aggID, eventType, rv, payload)
	return err
}

// CreateAuditLog 写入一条审计日志。
func (db *DB) CreateAuditLog(ctx context.Context, tx pgx.Tx, log *AuditLogEntry) error {
	var projectID any
	if log.ProjectID != "" {
		projectID = log.ProjectID
	}
	var resourceID any
	if log.ResourceID != "" {
		resourceID = log.ResourceID
	}
	var requestID any
	if log.RequestID != "" {
		requestID = log.RequestID
	}
	var sourceIP any
	if log.SourceIP != "" {
		sourceIP = log.SourceIP
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_logs (tenant_id, project_id, actor_type, actor_id, action, resource_type, resource_id, request_id, source_ip)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, log.TenantID, projectID, log.ActorType, log.ActorID, log.Action, log.ResourceType, resourceID, requestID, sourceIP)
	return err
}
