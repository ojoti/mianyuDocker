package store

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

type FleetMetric struct {
	CollectedAt time.Time `json:"collectedAt"`
	State       string    `json:"state"`
	CPUPercent  float64   `json:"cpuPercent"`
	MemoryBytes int64     `json:"memoryBytes"`
	DiskBytes   *int64    `json:"diskBytes"`
	RXRate      int64     `json:"rxBytesPerSecond"`
	TXRate      int64     `json:"txBytesPerSecond"`
}

type FleetMetrics struct {
	Items   []FleetMetric `json:"items"`
	Month   string        `json:"month"`
	RXBytes int64         `json:"rxBytes"`
	TXBytes int64         `json:"txBytes"`
}

type FleetAlert struct {
	NodeID        string    `json:"nodeId"`
	EnvironmentID string    `json:"environmentId,omitempty"`
	Code          string    `json:"code"`
	At            time.Time `json:"occurredAt"`
}

func (db *DB) FleetTargets(ctx context.Context, node string, cutoff time.Time) ([]model.FleetTarget, error) {
	rows, err := db.Pool.Query(ctx, `SELECT e.id,e.resource_version,statement_timestamp()
		FROM environments e JOIN nodes n ON n.id=e.node_id
		WHERE e.node_id=$1 AND n.status IN ('READY','DRAINING') AND n.last_heartbeat_at>$2
		AND e.phase IN ('RUNNING','STOPPED') AND e.desired_state=e.phase AND e.observed_revision=e.revision
		ORDER BY e.id LIMIT $3`, node, cutoff, defaultAllocatableEnvironments)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.FleetTarget])
}

func (db *DB) FleetAlerts(ctx context.Context, tenant, project, local string) ([]FleetAlert, error) {
	rows, err := db.Pool.Query(ctx, `SELECT a.node_id,COALESCE(a.environment_id,''),a.code,a.occurred_at
		FROM fleet_alerts a LEFT JOIN environments e ON e.id=a.environment_id
		WHERE (a.environment_id IS NULL OR (e.tenant_id=$1 AND e.project_id=$2))
		AND (a.node_id=$3 OR EXISTS (SELECT 1 FROM fleet_nodes f WHERE f.id=a.node_id AND f.token_hash IS NOT NULL))
		ORDER BY a.occurred_at DESC LIMIT 50`, tenant, project, local)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[FleetAlert])
}

func (db *DB) FleetMetrics(ctx context.Context, environmentID string, limit int) (FleetMetrics, error) {
	var result FleetMetrics
	rows, err := db.Pool.Query(ctx, `SELECT * FROM (
		SELECT collected_at,state,cpu_percent,memory_bytes,disk_bytes,rx_bps,tx_bps
		FROM fleet_samples WHERE environment_id=$1 ORDER BY collected_at DESC LIMIT $2
		) s ORDER BY collected_at`, environmentID, limit)
	if err != nil {
		return result, err
	}
	result.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[FleetMetric])
	if err != nil {
		return result, err
	}
	err = db.Pool.QueryRow(ctx, `SELECT to_char(m.month,'YYYY-MM'),coalesce(rx_bytes,0),coalesce(tx_bytes,0)
		FROM (SELECT date_trunc('month',now() AT TIME ZONE 'UTC')::date AS month) m
		LEFT JOIN environment_traffic t ON t.month=m.month AND t.environment_id=$1`, environmentID).Scan(&result.Month, &result.RXBytes, &result.TXBytes)
	return result, err
}

func (db *DB) RecordFleet(ctx context.Context, node string, samples []model.FleetSample, public bool) error {
	if len(samples) > defaultAllocatableEnvironments {
		return ErrInvalid
	}
	for _, s := range samples {
		switch s.State {
		case "MISSING", "RUNNING", "STOPPED", "UNHEALTHY":
		default:
			return ErrInvalid
		}
		if s.EnvironmentID == "" || len(s.EnvironmentID) > 128 || s.ResourceVersion <= 0 || s.CollectedAt.IsZero() ||
			(s.State != "MISSING" && s.ContainerID == "") || len(s.ContainerID) > 128 ||
			math.IsNaN(s.CPUPercent) || s.CPUPercent < 0 || s.CPUPercent > 1e7 || s.MemoryBytes < 0 ||
			(s.DiskBytes != nil && *s.DiskBytes < 0) || s.RXBytes < 0 || s.TXBytes < 0 || s.RXBytes > 1<<60 || s.TXBytes > 1<<60 {
			return ErrInvalid
		}
	}
	for _, sample := range samples {
		if err := db.recordFleet(ctx, node, sample, public); err != nil {
			return err
		}
	}
	return nil
}

func delta(current, previous int64, same bool) int64 {
	if same && current >= previous {
		return current - previous
	}
	return current
}

func (db *DB) recordFleet(ctx context.Context, node string, s model.FleetSample, public bool) error {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+`
		WHERE e.node_id=$1 AND e.id=$2 AND e.resource_version=$3 AND e.observed_revision=e.revision
		AND e.phase IN ('RUNNING','STOPPED') AND e.desired_state=e.phase
		AND $4::timestamptz BETWEEN now()-interval '3 minutes' AND now() FOR UPDATE OF e`,
		node, s.EnvironmentID, s.ResourceVersion, s.CollectedAt))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var last time.Time
	var previous string
	var rx, txBytes int64
	err = tx.QueryRow(ctx, `SELECT collected_at,container_id,rx_bytes,tx_bytes
		FROM fleet_samples WHERE environment_id=$1 ORDER BY collected_at DESC LIMIT 1`, e.ID).
		Scan(&last, &previous, &rx, &txBytes)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !s.CollectedAt.After(last) {
		return nil
	}
	// Container network counters can reset on replacement or restart. Keep
	// the most recent raw sample even when the historical chart is trimmed.
	same := previous == s.ContainerID
	rx, txBytes = delta(s.RXBytes, rx, same), delta(s.TXBytes, txBytes, same)
	var rxRate, txRate int64
	if elapsed := s.CollectedAt.Sub(last).Seconds(); same && !last.IsZero() && elapsed >= 1 {
		rxRate, txRate = int64(float64(rx)/elapsed), int64(float64(txBytes)/elapsed)
	}
	_, err = tx.Exec(ctx, `INSERT INTO fleet_samples(environment_id,collected_at,container_id,state,
		cpu_percent,memory_bytes,disk_bytes,rx_bytes,tx_bytes,rx_bps,tx_bps)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, e.ID, s.CollectedAt, s.ContainerID, s.State,
		s.CPUPercent, s.MemoryBytes, s.DiskBytes, s.RXBytes, s.TXBytes, rxRate, txRate)
	if err != nil {
		return err
	}
	if err = recordHourly(ctx, tx, s, rx, txBytes); err != nil {
		return err
	}
	if rx != 0 || txBytes != 0 {
		_, err = tx.Exec(ctx, `INSERT INTO environment_traffic(environment_id,month,rx_bytes,tx_bytes)
			VALUES($1,date_trunc('month',$2::timestamptz AT TIME ZONE 'UTC')::date,$3,$4)
			ON CONFLICT(environment_id,month) DO UPDATE SET rx_bytes=environment_traffic.rx_bytes+EXCLUDED.rx_bytes,
			tx_bytes=environment_traffic.tx_bytes+EXCLUDED.tx_bytes`, e.ID, s.CollectedAt, rx, txBytes)
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM fleet_samples WHERE environment_id=$1 AND collected_at<$2::timestamptz-interval '24 hours'`, e.ID, s.CollectedAt); err != nil {
		return err
	}
	if e.Status.DesiredState != s.State {
		if err := db.repairFleet(ctx, tx, e, s, public); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (db *DB) CleanFleet(ctx context.Context) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM fleet_samples s USING environments e
		WHERE e.id=s.environment_id AND e.deleted_at IS NOT NULL AND s.collected_at<now()-interval '24 hours'`)
	return err
}

func (db *DB) repairFleet(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, s model.FleetSample, public bool) error {
	code := map[string]string{"UNHEALTHY": "CONTAINER_UNHEALTHY", "MISSING": "CONTAINER_MISSING",
		"STOPPED": "CONTAINER_EXITED", "RUNNING": "UNEXPECTED_RUNNING"}[s.State]
	var repair bool
	err := tx.QueryRow(ctx, `SELECT n.status='READY' AND coalesce(f.auto_repair,true) AND NOT coalesce(f.maintenance,false)
		FROM nodes n LEFT JOIN fleet_nodes f ON f.id=n.id WHERE n.id=$1`, e.Status.NodeID).Scan(&repair)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO fleet_alerts(node_id,environment_id,code)
		SELECT $1,$2,$3 WHERE NOT EXISTS (SELECT 1 FROM fleet_alerts WHERE environment_id=$2
		AND code=$3 AND occurred_at>now()-interval '5 minutes')`, e.Status.NodeID, e.ID, code)
	if err != nil || tag.RowsAffected() == 0 || !repair || s.State == "MISSING" || !e.Status.ExpiresAt.After(time.Now()) {
		return err
	}
	command := Command{Tenant: e.TenantID, Project: e.ProjectID, EnvironmentID: e.ID, Actor: "fleet-controller",
		Action: "RESTART_ENVIRONMENT", RequestID: identity.New("req"), AllowPublicPorts: public}
	if e.Status.DesiredState == model.DesiredStopped {
		command.Action = "STOP_ENVIRONMENT"
		command.fleetStop = true
	}
	// Keep the observation and alert even if a suspension or exposure policy
	// prevents remediation. Automatic repair never deletes or recreates data.
	nested, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer nested.Rollback(ctx)
	_, err = db.enqueue(ctx, nested, command)
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrForbidden) {
		return nil
	}
	if err != nil {
		return err
	}
	return nested.Commit(ctx)
}
