package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

// nodeOfflineThreshold 是节点心跳超时阈值，与 config.NodeOfflineAfter 默认值一致。
const nodeOfflineThreshold = 30 * time.Second

// defaultAllocatableEnvironments 是单节点可承载的环境数量上限。
const defaultAllocatableEnvironments = 100

// Persist the physical capacity separately so re-registering never applies an
// oversubscription multiplier twice or clears the operator's maintenance flag.
func (db *DB) RegisterNode(ctx context.Context, reg model.NodeRegistration) error {
	if reg.Capacity.CPUMilli <= 0 || reg.Capacity.CPUMilli > 1<<40 ||
		reg.Capacity.MemoryMiB <= 0 || reg.Capacity.MemoryMiB > 1<<40 ||
		reg.Capacity.EphemeralDiskGiB < 0 || reg.Capacity.EphemeralDiskGiB > 1<<40 {
		return ErrInvalid
	}
	labels := map[string]any{
		"advertise_address": reg.AdvertiseAddress,
	}
	labelsJSON, err := json.Marshal(labels)
	if err != nil {
		return err
	}
	capsJSON, err := json.Marshal(reg.Capabilities)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,42))", reg.ID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO nodes (
			id, hostname, status, architecture, docker_version,
			labels, capabilities,
			allocatable_cpu_milli, allocatable_memory_mib, allocatable_ephemeral_disk_gib, allocatable_environments,
			last_heartbeat_at, version, physical_cpu_milli,physical_memory_mib
		) SELECT $1, $2, CASE WHEN NOT f.enabled THEN 'DISABLED' WHEN f.maintenance THEN 'DRAINING' ELSE 'READY' END,
			'amd64', NULLIF($3, ''), $4, $5,
			$6::bigint*COALESCE(f.cpu_percent,100)/100,$7::bigint*COALESCE(f.memory_percent,100)/100,
			$8, $9, clock_timestamp(), 1,$6,$7
		FROM (VALUES(1)) v(x) LEFT JOIN fleet_nodes f ON f.id=$1
		ON CONFLICT (id) DO UPDATE SET
			hostname = EXCLUDED.hostname,
			status = EXCLUDED.status,
			architecture = 'amd64',
			docker_version = EXCLUDED.docker_version,
			labels = EXCLUDED.labels,
			capabilities = EXCLUDED.capabilities,
			allocatable_cpu_milli = EXCLUDED.allocatable_cpu_milli,
			allocatable_memory_mib = EXCLUDED.allocatable_memory_mib,
			allocatable_ephemeral_disk_gib = EXCLUDED.allocatable_ephemeral_disk_gib,
			allocatable_environments = EXCLUDED.allocatable_environments,
			physical_cpu_milli = EXCLUDED.physical_cpu_milli,
			physical_memory_mib = EXCLUDED.physical_memory_mib,
			last_heartbeat_at = clock_timestamp(),
			version = nodes.version + 1
	`,
		reg.ID, reg.Name, reg.DockerVersion,
		labelsJSON, capsJSON,
		reg.Capacity.CPUMilli, reg.Capacity.MemoryMiB, reg.Capacity.EphemeralDiskGiB,
		defaultAllocatableEnvironments,
	)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// HeartbeatNode 更新 last_heartbeat_at=now()，如果节点之前是 UNREACHABLE 则恢复为 READY。
func (db *DB) HeartbeatNode(ctx context.Context, nodeID, status string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE nodes SET
			last_heartbeat_at = clock_timestamp(),
			status = CASE WHEN status <> 'UNREACHABLE' THEN status
				WHEN EXISTS(SELECT 1 FROM fleet_nodes f WHERE f.id=$1 AND f.maintenance) THEN 'DRAINING' ELSE 'READY' END
		WHERE id = $1
	`, nodeID)
	return err
}

// GetNode 查询单个节点，未找到时返回 (nil, nil)。
func (db *DB) GetNode(ctx context.Context, nodeID string) (*NodeInfo, error) {
	var n NodeInfo
	var labelsJSON, capsJSON []byte
	var dockerVersion *string

	err := db.Pool.QueryRow(ctx, `
		SELECT id, hostname, status, architecture, docker_version, labels, capabilities,
			allocatable_cpu_milli, allocatable_memory_mib, allocatable_ephemeral_disk_gib,
			reserved_cpu_milli, reserved_memory_mib, reserved_ephemeral_disk_gib,
			last_heartbeat_at
		FROM nodes
		WHERE id = $1
	`, nodeID).Scan(
		&n.ID, &n.Hostname, &n.Status, &n.Arch, &dockerVersion,
		&labelsJSON, &capsJSON,
		&n.Allocatable.CPUMilli, &n.Allocatable.MemoryMiB, &n.Allocatable.EphemeralDiskGiB,
		&n.Reserved.CPUMilli, &n.Reserved.MemoryMiB, &n.Reserved.EphemeralDiskGiB,
		&n.LastHeartbeat,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if dockerVersion != nil {
		n.DockerVersion = *dockerVersion
	}
	if labelsJSON != nil {
		_ = json.Unmarshal(labelsJSON, &n.Labels)
	}
	if capsJSON != nil {
		_ = json.Unmarshal(capsJSON, &n.Capabilities)
	}
	return &n, nil
}

// ListSchedulableNodes 查询 status='READY' 且 last_heartbeat_at 在阈值内的节点。
func (db *DB) ListSchedulableNodes(ctx context.Context) ([]NodeInfo, error) {
	cutoff := time.Now().Add(-nodeOfflineThreshold)
	rows, err := db.Pool.Query(ctx, `
		SELECT id, hostname, status, architecture, docker_version, labels, capabilities,
			allocatable_cpu_milli, allocatable_memory_mib, allocatable_ephemeral_disk_gib,
			reserved_cpu_milli, reserved_memory_mib, reserved_ephemeral_disk_gib,
			last_heartbeat_at
		FROM nodes
		WHERE status = 'READY' AND last_heartbeat_at > $1
		ORDER BY id
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var nodes []NodeInfo
	for rows.Next() {
		var n NodeInfo
		var labelsJSON, capsJSON []byte
		var dockerVersion *string
		if err := rows.Scan(
			&n.ID, &n.Hostname, &n.Status, &n.Arch, &dockerVersion,
			&labelsJSON, &capsJSON,
			&n.Allocatable.CPUMilli, &n.Allocatable.MemoryMiB, &n.Allocatable.EphemeralDiskGiB,
			&n.Reserved.CPUMilli, &n.Reserved.MemoryMiB, &n.Reserved.EphemeralDiskGiB,
			&n.LastHeartbeat,
		); err != nil {
			return nil, err
		}
		if dockerVersion != nil {
			n.DockerVersion = *dockerVersion
		}
		if labelsJSON != nil {
			_ = json.Unmarshal(labelsJSON, &n.Labels)
		}
		if capsJSON != nil {
			_ = json.Unmarshal(capsJSON, &n.Capabilities)
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

// MarkNodesOffline 将心跳超时的 READY 节点标记为 UNREACHABLE。
func (db *DB) MarkNodesOffline(ctx context.Context, before time.Time) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE nodes SET status = 'UNREACHABLE'
		WHERE status IN ('READY','DRAINING')
			AND (last_heartbeat_at IS NULL OR last_heartbeat_at < $1)
	`, before)
	return err
}
