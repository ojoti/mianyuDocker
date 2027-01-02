package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
)

type OrderChange struct {
	Action    string `json:"action"`
	GiB       int64  `json:"gib,omitempty"`
	ProductID string `json:"productId,omitempty"`
}

func (o OrderChange) valid() bool {
	switch o.Action {
	case "freeze", "unfreeze", "reset-traffic":
		return o.GiB == 0 && o.ProductID == ""
	case "add-traffic":
		return o.GiB > 0 && o.GiB <= 1000000000 && o.ProductID == ""
	case "change-plan":
		return o.GiB == 0 && model.CommerceID(o.ProductID)
	}
	return false
}

type ChangeReceipt struct {
	OrderID     string `json:"orderId"`
	Action      string `json:"action"`
	OperationID string `json:"operationId,omitempty"`
}

func (db *DB) AdjustOrder(ctx context.Context, c Command, orderID string, change OrderChange) (ChangeReceipt, error) {
	out := ChangeReceipt{OrderID: orderID, Action: change.Action}
	if !change.valid() || !model.CommerceID(orderID) || c.Key == "" || len(c.Key) > 128 {
		return out, ErrInvalid
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// Match Submit's lock order: project, then the environment and its contract.
	var active bool
	err = tx.QueryRow(ctx, `SELECT p.status='ACTIVE' AND t.status='ACTIVE' FROM projects p JOIN tenants t ON t.id=p.tenant_id
		WHERE p.tenant_id=$1 AND p.id=$2 FOR UPDATE OF p`, c.Tenant, c.Project).Scan(&active)
	if err != nil {
		return out, err
	}
	if !active {
		return out, ErrForbidden
	}
	e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+` JOIN commerce_orders o ON o.environment_id=e.id
		WHERE o.tenant_id=$1 AND o.project_id=$2 AND o.id=$3 FOR UPDATE OF e,o`, c.Tenant, c.Project, orderID))
	if err != nil {
		return out, err
	}
	var old OrderChange
	err = tx.QueryRow(ctx, `SELECT change,receipt FROM commerce_adjustments WHERE environment_id=$1 AND idempotency_key=$2`,
		e.ID, c.Key).Scan(&old, &out)
	if err == nil {
		if old != change {
			return out, ErrKey
		}
		return out, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	var current model.Product
	var customer, reason string
	var pending, purging bool
	err = tx.QueryRow(ctx, `SELECT product,customer_id,suspension,pending_revision IS NOT NULL,purge_at<=now()
		FROM commerce_status WHERE environment_id=$1`, e.ID).Scan(&current, &customer, &reason, &pending, &purging)
	if err != nil {
		return out, err
	}
	if purging || reason == "CLOSED" {
		return out, ErrConflict
	}
	switch change.Action {
	case "freeze", "unfreeze":
		_, err = tx.Exec(ctx, `UPDATE commerce_orders SET frozen=$2 WHERE environment_id=$1`, e.ID, change.Action == "freeze")
	case "add-traffic":
		if current.TrafficGiB == 0 {
			return out, ErrConflict
		}
		tag, e2 := tx.Exec(ctx, `INSERT INTO commerce_allowances(environment_id,month,extra_gib)
			VALUES($1,date_trunc('month',now() AT TIME ZONE 'UTC')::date,$2)
			ON CONFLICT(environment_id,month) DO UPDATE SET extra_gib=commerce_allowances.extra_gib+excluded.extra_gib
			WHERE commerce_allowances.extra_gib+excluded.extra_gib<=1000000000`, e.ID, change.GiB)
		if e2 != nil {
			return out, e2
		}
		if tag.RowsAffected() != 1 {
			return out, ErrQuota
		}
	case "reset-traffic":
		_, err = tx.Exec(ctx, `INSERT INTO commerce_allowances(environment_id,month,reset_rx,reset_tx)
			SELECT $1,m.month,COALESCE(t.rx_bytes,0),COALESCE(t.tx_bytes,0)
			FROM (SELECT date_trunc('month',now() AT TIME ZONE 'UTC')::date AS month) m
			LEFT JOIN environment_traffic t ON t.environment_id=$1 AND t.month=m.month
			ON CONFLICT(environment_id,month) DO UPDATE SET reset_rx=excluded.reset_rx,reset_tx=excluded.reset_tx`, e.ID)
	case "change-plan":
		if pending || reason != "" || e.Status.ObservedRevision != e.Revision ||
			(e.Status.Phase != model.PhaseRunning && e.Status.Phase != model.PhaseStopped) {
			return out, ErrConflict
		}
		out.OperationID, err = db.changePlan(ctx, tx, c, e, customer, current, change.ProductID)
	}
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO commerce_adjustments(environment_id,idempotency_key,change,receipt) VALUES($1,$2,$3,$4)`,
		e.ID, c.Key, change, out); err != nil {
		return out, err
	}
	if err = db.commerceAudit(ctx, tx, c, "ORDER_"+strings.ToUpper(strings.ReplaceAll(change.Action, "-", "_")), "order", orderID); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func (db *DB) changePlan(ctx context.Context, tx pgx.Tx, c Command, e *EnvironmentRecord, customer string, current model.Product, id string) (string, error) {
	var next model.Product
	if err := tx.QueryRow(ctx, `SELECT spec FROM commerce_products WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived FOR SHARE`,
		c.Tenant, c.Project, id).Scan(&next); err != nil {
		return "", err
	}
	if !next.Enabled || next == current {
		return "", ErrConflict
	}
	if current.TemplateID != next.TemplateID || current.DiskGiB != next.DiskGiB || current.VolumeGiB != next.VolumeGiB ||
		current.PortCount != next.PortCount || current.UploadMbps != next.UploadMbps || current.DownloadMbps != next.DownloadMbps {
		return "", fmt.Errorf("%w: template, volume, disk, bandwidth and port allocation must match", ErrInvalid)
	}
	req := next.EnvironmentRequest(e.Name)
	if _, err := validateSpec(ctx, tx, c, req); err != nil {
		return "", err
	}
	c.Action = "UPDATE_ENVIRONMENT"
	c.EnvironmentID = e.ID
	c.commerceResize = true
	req.Resources.Limits.PIDs = e.Spec.Resources.Limits.PIDs
	e.Spec.Resources = req.Resources
	if _, err := validateSpec(ctx, tx, c, e.Spec.CreateEnvironmentRequest); err != nil {
		return "", err
	}
	if err := checkCustomerQuota(ctx, tx, c, customer, e.ID, e.Spec.CreateEnvironmentRequest); err != nil {
		return "", err
	}
	if err := resize(ctx, tx, e, false); err != nil {
		return "", err
	}
	e.Revision++
	if err := insertSpec(ctx, tx, e, c.Actor); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE environments SET revision=$2,cpu_milli=$3,memory_mib=$4 WHERE id=$1`,
		e.ID, e.Revision, req.Resources.Limits.CPUMilli, req.Resources.Limits.MemoryMiB); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE commerce_orders SET pending_product=$2,pending_revision=$3 WHERE environment_id=$1`,
		e.ID, next, e.Revision); err != nil {
		return "", err
	}
	accepted, err := db.enqueue(ctx, tx, c)
	return accepted.OperationID, err
}
