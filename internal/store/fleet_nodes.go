package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

type FleetPolicy struct {
	ID            string `json:"id"`
	Region        string `json:"region"`
	Group         string `json:"group"`
	Line          string `json:"line"`
	CPUPercent    int    `json:"cpuPercent"`
	MemoryPercent int    `json:"memoryPercent"`
	PortStart     int    `json:"portStart"`
	PortEnd       int    `json:"portEnd"`
	Maintenance   bool   `json:"maintenance"`
	AutoRepair    *bool  `json:"autoRepair"`
}

type FleetNode struct {
	FleetPolicy
	Name          string             `json:"name"`
	Status        string             `json:"status"`
	Enabled       bool               `json:"enabled"`
	Local         bool               `json:"local"`
	LastHeartbeat *time.Time         `json:"lastHeartbeat,omitempty"`
	DockerVersion string             `json:"dockerVersion"`
	Allocatable   model.NodeCapacity `json:"allocatable"`
	Reserved      model.NodeCapacity `json:"reserved"`
	PhysicalCPU   int64              `json:"physicalCpuMilli"`
	PhysicalRAM   int64              `json:"physicalMemoryMiB"`
	DiskQuota     bool               `json:"diskQuota"`
	VolumeQuota   bool               `json:"volumeQuota"`
	Bandwidth     bool               `json:"bandwidth"`
	PortUsed      int                `json:"portUsed"`
	Environments  int                `json:"environments"`
}

var fleetID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func (db *DB) FleetNodes(ctx context.Context, local string, offlineAfter time.Duration) ([]FleetNode, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH enrolled AS (SELECT $1::text AS id UNION SELECT id FROM fleet_nodes WHERE token_hash IS NOT NULL)
		SELECT a.id,a.id=$1,COALESCE(n.hostname,a.id),COALESCE(f.enabled,true),
			COALESCE(f.region,''),COALESCE(f.node_group,''),COALESCE(f.line,''),
			COALESCE(f.cpu_percent,100),COALESCE(f.memory_percent,100),COALESCE(f.port_start,0),COALESCE(f.port_end,0),
			COALESCE(f.maintenance,false),COALESCE(f.auto_repair,true),
			CASE WHEN f.enabled=false THEN 'DISABLED' WHEN n.id IS NULL THEN 'UNREGISTERED'
				WHEN n.status IN ('READY','DRAINING') AND (n.last_heartbeat_at IS NULL OR n.last_heartbeat_at<=$2)
					THEN 'UNREACHABLE' ELSE n.status END,
			n.last_heartbeat_at,COALESCE(n.docker_version,''),COALESCE(n.capabilities @> '{"diskQuota":true}',false),
			COALESCE(n.capabilities @> '{"volumeQuota":true}',false),COALESCE(n.capabilities @> '{"bandwidth":true}',false),
			COALESCE(n.physical_cpu_milli,0),COALESCE(n.physical_memory_mib,0),
			COALESCE(n.allocatable_cpu_milli,0),COALESCE(n.allocatable_memory_mib,0),COALESCE(n.allocatable_ephemeral_disk_gib,0),
			COALESCE(n.reserved_cpu_milli,0),COALESCE(n.reserved_memory_mib,0),COALESCE(n.reserved_ephemeral_disk_gib,0),
			COALESCE(n.reserved_environments,0),(SELECT count(*) FROM fleet_port_leases WHERE node_id=a.id)
		FROM enrolled a LEFT JOIN nodes n USING(id) LEFT JOIN fleet_nodes f USING(id)
		ORDER BY a.id=$1 DESC,a.id`, local, time.Now().Add(-offlineAfter))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []FleetNode{}
	for rows.Next() {
		var n FleetNode
		if err := rows.Scan(&n.ID, &n.Local, &n.Name, &n.Enabled, &n.Region, &n.Group, &n.Line,
			&n.CPUPercent, &n.MemoryPercent, &n.PortStart, &n.PortEnd, &n.Maintenance, &n.AutoRepair,
			&n.Status, &n.LastHeartbeat, &n.DockerVersion, &n.DiskQuota, &n.VolumeQuota, &n.Bandwidth, &n.PhysicalCPU, &n.PhysicalRAM,
			&n.Allocatable.CPUMilli, &n.Allocatable.MemoryMiB, &n.Allocatable.EphemeralDiskGiB,
			&n.Reserved.CPUMilli, &n.Reserved.MemoryMiB, &n.Reserved.EphemeralDiskGiB, &n.Environments, &n.PortUsed); err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	return items, rows.Err()
}

// Enrolled agents use a high-entropy random token displayed only on creation
// or rotation. The local agent's token is never accepted for remote IDs.
func (db *DB) FleetAuthenticated(ctx context.Context, id, token string) (bool, error) {
	if len(token) != len("node_")+32 || !fleetID.MatchString(id) {
		return false, nil
	}
	sum := sha256.Sum256([]byte(token))
	var ok bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM fleet_nodes WHERE id=$1 AND token_hash=$2 AND enabled)`, id, sum[:]).Scan(&ok)
	return ok, err
}

func (db *DB) ChangeFleet(ctx context.Context, local string, policy FleetPolicy, audit AuditLogEntry) (string, error) {
	id := policy.ID
	if id == "" || (id != local && !fleetID.MatchString(id)) || len(policy.Region) > 128 || len(policy.Line) > 128 || len(policy.Group) > 128 {
		return "", ErrInvalid
	}
	if policy.CPUPercent == 0 {
		policy.CPUPercent = 100
	}
	if policy.MemoryPercent == 0 {
		policy.MemoryPercent = 100
	}
	if policy.CPUPercent < 100 || policy.CPUPercent > 400 || policy.MemoryPercent < 100 || policy.MemoryPercent > 200 ||
		((policy.PortStart != 0 || policy.PortEnd != 0) && (policy.PortStart < 1024 || policy.PortEnd < policy.PortStart || policy.PortEnd > 65535)) {
		return "", ErrInvalid
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,42))`, id); err != nil {
		return "", err
	}
	var registered, paired bool
	var held int
	err = tx.QueryRow(ctx, `SELECT reserved_environments FROM nodes WHERE id=$1 FOR UPDATE`, id).Scan(&held)
	if err == nil {
		registered = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM fleet_nodes WHERE id=$1 AND token_hash IS NOT NULL)`, id).Scan(&paired)
	if err != nil {
		return "", err
	}
	if id != local && audit.Action != "NODE_ENROLL" && !paired {
		return "", ErrInvalid
	}
	var token string
	var hash []byte
	if audit.Action == "NODE_ENROLL" || audit.Action == "NODE_ROTATE" {
		if id == local || (audit.Action == "NODE_ENROLL" && (paired || registered)) {
			return "", ErrConflict
		}
		token = identity.New("node")
		sum := sha256.Sum256([]byte(token))
		hash = sum[:]
	}
	switch audit.Action {
	case "NODE_ENROLL", "NODE_UPDATE":
		var valid bool
		err = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM fleet_port_leases
			WHERE node_id=$1 AND host_port NOT BETWEEN $2 AND $3) AND NOT EXISTS(
			SELECT 1 FROM nodes WHERE id=$1 AND (physical_cpu_milli*$4::bigint/100 < reserved_cpu_milli
				OR physical_memory_mib*$5::bigint/100 < reserved_memory_mib))`, id, policy.PortStart, policy.PortEnd, policy.CPUPercent, policy.MemoryPercent).Scan(&valid)
		if err != nil {
			return "", err
		}
		if !valid {
			return "", ErrConflict
		}
		_, err = tx.Exec(ctx, `INSERT INTO fleet_nodes(id,token_hash,region,node_group,line,cpu_percent,memory_percent,
			port_start,port_end,maintenance,auto_repair) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,COALESCE($11,true))
			ON CONFLICT(id) DO UPDATE SET region=$3,node_group=$4,line=$5,cpu_percent=$6,memory_percent=$7,
			port_start=$8,port_end=$9,maintenance=$10,auto_repair=COALESCE($11,fleet_nodes.auto_repair)`,
			id, hash, policy.Region, policy.Group, policy.Line, policy.CPUPercent, policy.MemoryPercent, policy.PortStart, policy.PortEnd, policy.Maintenance, policy.AutoRepair)
		if err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `UPDATE nodes SET allocatable_cpu_milli=physical_cpu_milli*$2::bigint/100,
			allocatable_memory_mib=physical_memory_mib*$3::bigint/100,
			status=CASE WHEN status NOT IN ('READY','DRAINING') THEN status WHEN $4 THEN 'DRAINING' ELSE 'READY' END,
			version=version+1 WHERE id=$1`, id, policy.CPUPercent, policy.MemoryPercent, policy.Maintenance)
	case "NODE_ROTATE":
		_, err = tx.Exec(ctx, `UPDATE fleet_nodes SET token_hash=$2,enabled=true WHERE id=$1`, id, hash)
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE nodes SET status='REGISTERING',last_heartbeat_at=NULL WHERE id=$1`, id)
		}
	case "NODE_DISABLE":
		if id == local || held > 0 {
			return "", ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE fleet_nodes SET enabled=false WHERE id=$1`, id)
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE nodes SET status='DISABLED' WHERE id=$1`, id)
		}
	default:
		return "", ErrInvalid
	}
	if err != nil {
		return "", err
	}
	audit.ResourceType = "node"
	audit.ResourceID = id
	if err := db.CreateAuditLog(ctx, tx, &audit); err != nil {
		return "", err
	}
	return token, tx.Commit(ctx)
}
