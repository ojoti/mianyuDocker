package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

// GetQuota 查询项目配额和已用配额（从 resource_reservations WHERE state IN ('HELD','ACTIVE') 聚合）。
func (db *DB) GetQuota(ctx context.Context, tenantID, projectID string) (*model.QuotaResponse, error) {
	return getQuota(ctx, db.Pool, tenantID, projectID)
}

func getQuota(ctx context.Context, q queryer, tenantID, projectID string) (*model.QuotaResponse, error) {
	var resp model.QuotaResponse
	var reservedEnvironments int64

	err := q.QueryRow(ctx, `
		SELECT
			p.quota_cpu_milli, p.quota_memory_mib, p.quota_ephemeral_disk_gib, p.quota_environments,
			COALESCE(SUM(r.cpu_milli), 0),
			COALESCE(SUM(r.memory_mib), 0),
			COALESCE(SUM(r.ephemeral_disk_gib), 0),
			COUNT(r.id)
		FROM projects p
		LEFT JOIN resource_reservations r
			ON r.tenant_id = p.tenant_id AND r.project_id = p.id AND r.state IN ('HELD', 'ACTIVE')
		WHERE p.tenant_id = $1 AND p.id = $2
		GROUP BY p.id
	`, tenantID, projectID).Scan(
		&resp.Quota.CPUMilli, &resp.Quota.MemoryMiB, &resp.Quota.EphemeralDiskGiB, &resp.Quota.Environments,
		&resp.Reserved.CPUMilli, &resp.Reserved.MemoryMiB, &resp.Reserved.EphemeralDiskGiB, &reservedEnvironments,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	resp.Reserved.Environments = reservedEnvironments
	return &resp, nil
}

func checkQuota(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, cpu, memory, disk, count int64) error {
	q, err := getQuota(ctx, tx, e.TenantID, e.ProjectID)
	if err != nil {
		return err
	}
	if q == nil {
		return pgx.ErrNoRows
	}
	if q.Reserved.CPUMilli+cpu > q.Quota.CPUMilli || q.Reserved.MemoryMiB+memory > q.Quota.MemoryMiB ||
		q.Reserved.EphemeralDiskGiB+disk > q.Quota.EphemeralDiskGiB || q.Reserved.Environments+count > q.Quota.Environments {
		return ErrQuota
	}
	return nil
}

func (db *DB) assign(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, agentID string, offlineAfter time.Duration, restore bool) error {
	r := e.Spec.Resources.Limits
	required := map[string]bool{}
	if restore {
		required["restoreOnCreate"] = true
	}
	if r.EphemeralDiskGiB > 0 {
		required["diskQuota"] = true
	}
	if e.Spec.VolumeGiB > 0 {
		required["volumeQuota"] = true
		// A quota-backed volume consumes the same node and project disk budget.
		r.EphemeralDiskGiB += e.Spec.VolumeGiB
	}
	if e.Spec.UploadMbps > 0 || e.Spec.DownloadMbps > 0 {
		required["bandwidth"] = true
	}
	if len(e.Spec.Region) > 128 || len(e.Spec.NodeID) > 128 {
		return ErrInvalid
	}
	if err := checkQuota(ctx, tx, e, r.CPUMilli, r.MemoryMiB, r.EphemeralDiskGiB, 1); err != nil {
		return err
	}
	ports := 0
	for _, p := range e.Spec.Ports {
		if p.Exposure != "NONE" {
			ports++
		}
	}
	const candidates = ` FROM nodes n LEFT JOIN fleet_nodes f ON f.id=n.id
		WHERE n.status='READY' AND n.last_heartbeat_at>$1
		AND (n.id=$2 OR (f.enabled AND f.token_hash IS NOT NULL))
		AND NOT COALESCE(f.maintenance,false)
		AND ($3='' OR n.id=$3) AND ($4='' OR f.region=$4)`
	cutoff := time.Now().Add(-offlineAfter)
	if len(required) > 0 {
		var supported bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1`+candidates+` AND n.capabilities @> $5::jsonb)`,
			cutoff, agentID, e.Spec.NodeID, e.Spec.Region, required).Scan(&supported); err != nil {
			return err
		}
		if !supported {
			return ErrCapability
		}
	}
	// Prefer the smallest dominant resource share after placement. Node row
	// locks serialize capacity reservations and port allocation across projects.
	err := tx.QueryRow(ctx, `SELECT n.id`+candidates+`
		AND allocatable_cpu_milli-reserved_cpu_milli >= $5 AND allocatable_memory_mib-reserved_memory_mib >= $6
		AND allocatable_ephemeral_disk_gib-reserved_ephemeral_disk_gib >= $7 AND reserved_environments<allocatable_environments
		AND n.capabilities @> $9::jsonb
		AND (COALESCE(f.port_start,0)=0 OR f.port_end-f.port_start+1 -
			(SELECT count(*) FROM fleet_port_leases l WHERE l.node_id=n.id)>=$8)
		ORDER BY greatest((reserved_cpu_milli+$5)::numeric/nullif(allocatable_cpu_milli,0),
			(reserved_memory_mib+$6)::numeric/nullif(allocatable_memory_mib,0)),reserved_environments,n.id
		LIMIT 1 FOR UPDATE OF n`, cutoff, agentID, e.Spec.NodeID, e.Spec.Region,
		r.CPUMilli, r.MemoryMiB, r.EphemeralDiskGiB, ports, required).Scan(&e.Status.NodeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCapacity
	}
	if err != nil {
		return err
	}
	prior := len(e.Spec.HostPorts)
	if err := reservePorts(ctx, tx, e); err != nil {
		return err
	}
	if len(e.Spec.HostPorts) > 0 || prior > 0 {
		body, err := json.Marshal(e.Spec)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE environment_specs SET spec=$3,spec_sha256=$4 WHERE environment_id=$1 AND revision=$2`,
			e.ID, e.Revision, body, fmt.Sprintf("%x", sha256.Sum256(body))); err != nil {
			return err
		}
	}
	return db.ReserveNodeResources(ctx, tx, identity.New("res"), e.TenantID, e.ProjectID, e.ID, e.Status.NodeID, r, time.Now().Add(5*time.Minute))
}

func reservePorts(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord) error {
	node := e.Status.NodeID
	if _, err := tx.Exec(ctx, `SELECT id FROM nodes WHERE id=$1 FOR UPDATE`, node); err != nil {
		return err
	}
	var low, high int
	err := tx.QueryRow(ctx, `SELECT port_start,port_end FROM fleet_nodes WHERE id=$1`, node).Scan(&low, &high)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	e.Spec.HostPorts = nil
	if low == 0 {
		return nil
	}
	// Hold retired ports until the new observed revision is confirmed. If a
	// rebuild fails, the previous container may still be serving them.
	if _, err := tx.Exec(ctx, `UPDATE fleet_port_leases SET pending_release=true WHERE environment_id=$1`, e.ID); err != nil {
		return err
	}
	result := map[string]int{}
	for _, p := range e.Spec.Ports {
		if p.Exposure == "NONE" {
			continue
		}
		var port int
		err := tx.QueryRow(ctx, `UPDATE fleet_port_leases SET pending_release=false
			WHERE environment_id=$1 AND node_id=$2 AND port_name=$3 RETURNING host_port`, e.ID, node, p.Name).Scan(&port)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `INSERT INTO fleet_port_leases(node_id,host_port,environment_id,port_name)
				SELECT $1,port,$2,$3 FROM generate_series($4::int,$5::int) AS port WHERE NOT EXISTS
					(SELECT 1 FROM fleet_port_leases l WHERE l.node_id=$1 AND l.host_port=port)
				ORDER BY port LIMIT 1 RETURNING host_port`, node, e.ID, p.Name, low, high).Scan(&port)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCapacity
			}
		}
		if err != nil {
			return err
		}
		result[p.Name] = port
	}
	e.Spec.HostPorts = result
	return nil
}

// During a resize, keep the larger of old and new until Docker confirms the new limits.
func resize(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, confirmed bool) error {
	var oldCPU, oldMem int64
	err := tx.QueryRow(ctx, `SELECT cpu_milli,memory_mib FROM resource_reservations WHERE environment_id=$1 AND state='ACTIVE' FOR UPDATE`, e.ID).Scan(&oldCPU, &oldMem)
	if err != nil {
		return err
	}
	r := e.Spec.Resources.Limits
	cpu, mem := r.CPUMilli-oldCPU, r.MemoryMiB-oldMem
	if !confirmed {
		cpu, mem = max(cpu, 0), max(mem, 0)
		if err := checkQuota(ctx, tx, e, cpu, mem, 0, 0); err != nil {
			return err
		}
	}
	if cpu == 0 && mem == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `UPDATE nodes SET reserved_cpu_milli=reserved_cpu_milli+$2,reserved_memory_mib=reserved_memory_mib+$3
		WHERE id=$1 AND reserved_cpu_milli+$2<=allocatable_cpu_milli AND reserved_memory_mib+$3<=allocatable_memory_mib`, e.Status.NodeID, cpu, mem)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrCapacity
	}
	_, err = tx.Exec(ctx, `UPDATE resource_reservations SET cpu_milli=cpu_milli+$2,memory_mib=memory_mib+$3
		WHERE environment_id=$1 AND state='ACTIVE'`, e.ID, cpu, mem)
	return err
}

// ReserveNodeResources 插入 resource_reservations 行，同时递增 nodes.reserved_*。
func (db *DB) ReserveNodeResources(ctx context.Context, tx pgx.Tx, reservationID, tenantID, projectID, envID, nodeID string, resources model.ResourceValues, leaseExpiry time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO resource_reservations (id, tenant_id, project_id, environment_id, node_id, state, cpu_milli, memory_mib, ephemeral_disk_gib, lease_expires_at)
		VALUES ($1, $2, $3, $4, $5, 'HELD', $6, $7, $8, $9)
	`, reservationID, tenantID, projectID, envID, nodeID,
		resources.CPUMilli, resources.MemoryMiB, resources.EphemeralDiskGiB, leaseExpiry)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE nodes SET
			reserved_cpu_milli = reserved_cpu_milli + $2,
			reserved_memory_mib = reserved_memory_mib + $3,
			reserved_ephemeral_disk_gib = reserved_ephemeral_disk_gib + $4,
			reserved_environments = reserved_environments + 1
		WHERE id = $1
	`, nodeID, resources.CPUMilli, resources.MemoryMiB, resources.EphemeralDiskGiB)
	return err
}

// ActivateReservation 将 reservation 从 HELD 改为 ACTIVE，清除 lease_expires_at。
func (db *DB) ActivateReservation(ctx context.Context, tx pgx.Tx, envID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE resource_reservations SET
			state = 'ACTIVE',
			lease_expires_at = NULL,
			accepted_at = clock_timestamp()
		WHERE environment_id = $1 AND state = 'HELD'
	`, envID)
	return err
}

// ReleaseReservation 将 reservation 改为 RELEASED，递减 nodes.reserved_*。
func (db *DB) ReleaseReservation(ctx context.Context, tx pgx.Tx, envID string) error {
	var nodeID string
	var cpuMilli, memoryMiB, ephemeralDiskGiB int64

	err := tx.QueryRow(ctx, `
		UPDATE resource_reservations SET
			state = 'RELEASED',
			released_at = clock_timestamp()
		WHERE environment_id = $1 AND state IN ('HELD', 'ACTIVE')
		RETURNING node_id, cpu_milli, memory_mib, ephemeral_disk_gib
	`, envID).Scan(&nodeID, &cpuMilli, &memoryMiB, &ephemeralDiskGiB)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE nodes SET
			reserved_cpu_milli = reserved_cpu_milli - $2,
			reserved_memory_mib = reserved_memory_mib - $3,
			reserved_ephemeral_disk_gib = reserved_ephemeral_disk_gib - $4,
			reserved_environments = reserved_environments - 1
		WHERE id = $1
	`, nodeID, cpuMilli, memoryMiB, ephemeralDiskGiB)
	if err == nil {
		_, err = tx.Exec(ctx, `DELETE FROM fleet_port_leases WHERE environment_id=$1`, envID)
	}
	return err
}
