package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
)

type HourlyUsage struct {
	Hour    time.Time `json:"hour"`
	Samples int       `json:"samples"`
	CPU     float64   `json:"cpuPercent"`
	Memory  int64     `json:"memoryBytes"`
	Disk    *int64    `json:"diskBytes"`
	RX      int64     `json:"rxBytes"`
	TX      int64     `json:"txBytes"`
}

func recordHourly(ctx context.Context, tx pgx.Tx, s model.FleetSample, rx, txBytes int64) error {
	// Consume the same deltas as monthly accounting, inside the sample transaction.
	_, err := tx.Exec(ctx, `INSERT INTO environment_hourly_usage AS u
		(environment_id,hour_start,samples,cpu_sum,memory_sum,disk_sum,disk_samples,rx_bytes,tx_bytes)
		VALUES($1,date_trunc('hour',$2::timestamptz,'UTC'),1,$3,$4::bigint,COALESCE($5::bigint,0),($5::bigint IS NOT NULL)::int,$6,$7)
		ON CONFLICT(environment_id,hour_start) DO UPDATE SET
			samples=u.samples+1,cpu_sum=u.cpu_sum+excluded.cpu_sum,memory_sum=u.memory_sum+excluded.memory_sum,
			disk_sum=u.disk_sum+excluded.disk_sum,disk_samples=u.disk_samples+excluded.disk_samples,
			rx_bytes=u.rx_bytes+excluded.rx_bytes,tx_bytes=u.tx_bytes+excluded.tx_bytes`,
		s.EnvironmentID, s.CollectedAt, s.CPUPercent, s.MemoryBytes, s.DiskBytes, rx, txBytes)
	return err
}

func (db *DB) HourlyUsage(ctx context.Context, tenant, project, env string, limit int) ([]HourlyUsage, error) {
	if limit < 1 || limit > 744 {
		return nil, ErrInvalid
	}
	rows, err := db.Pool.Query(ctx, `SELECT u.hour_start,u.samples,u.cpu_sum/u.samples,round(u.memory_sum/u.samples)::bigint,
		round(u.disk_sum/nullif(u.disk_samples,0))::bigint,u.rx_bytes,u.tx_bytes
		FROM environment_hourly_usage u JOIN environments e ON e.id=u.environment_id
		WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3 ORDER BY u.hour_start DESC LIMIT $4`, tenant, project, env, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[HourlyUsage])
}
