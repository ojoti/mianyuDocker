package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

type OrderInput struct {
	OrderID       string   `json:"orderId"`
	UserID        string   `json:"userId"`
	ProductID     string   `json:"productId"`
	Name          string   `json:"name,omitempty"`
	Region        string   `json:"region,omitempty"`
	NodeID        string   `json:"nodeId,omitempty"`
	TemplateID    *string  `json:"templateId,omitempty"`
	DurationDays  *int     `json:"durationDays,omitempty"`
	CPU           *float64 `json:"cpu,omitempty"`
	MemoryMiB     *int64   `json:"memoryMiB,omitempty"`
	DiskGiB       *int64   `json:"diskGiB,omitempty"`
	BandwidthMbps *int64   `json:"bandwidthMbps,omitempty"`
	TrafficGiB    *int64   `json:"trafficGiB,omitempty"`
	PortCount     *int     `json:"portCount,omitempty"`
	product       model.Product
}

func matches[T comparable](override *T, contracted T) bool {
	return override == nil || *override == contracted
}

func (o *OrderInput) verify(p model.Product) bool {
	return matches(o.CPU, p.CPU) && matches(o.MemoryMiB, p.MemoryMiB) && matches(o.DiskGiB, p.DiskGiB) &&
		matches(o.BandwidthMbps, p.BandwidthMbps) && matches(o.TrafficGiB, p.TrafficGiB) && matches(o.PortCount, p.PortCount) &&
		matches(o.TemplateID, p.TemplateID) && matches(o.DurationDays, p.DurationDays)
}

func resolveOrder(ctx context.Context, tx pgx.Tx, c *Command) error {
	o := c.Order
	if !model.CommerceID(o.OrderID) || !model.CommerceID(o.UserID) || !model.CommerceID(o.ProductID) ||
		strings.ContainsRune(o.NodeID, 0) || strings.ContainsRune(o.Region, 0) {
		return ErrInvalid
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM commerce_orders WHERE tenant_id=$1 AND project_id=$2 AND id=$3)`,
		c.Tenant, c.Project, o.OrderID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: order already exists", ErrConflict)
	}
	err := tx.QueryRow(ctx, `SELECT spec FROM commerce_products WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived FOR SHARE`, c.Tenant, c.Project, o.ProductID).Scan(&o.product)
	if err != nil {
		return err
	}
	if !o.product.Enabled {
		return fmt.Errorf("%w: product unavailable", ErrConflict)
	}
	if !o.verify(o.product) {
		return fmt.Errorf("%w: resource values must match the purchased product", ErrInvalid)
	}
	spec, err := validateSpec(ctx, tx, *c, o.product.EnvironmentRequest("product-validation"))
	if errors.Is(err, ErrInvalid) {
		return fmt.Errorf("%w: product no longer matches an active template", ErrConflict)
	}
	if err != nil {
		return err
	}
	var q model.Quota
	var enabled bool
	err = tx.QueryRow(ctx, `SELECT enabled,quota FROM commerce_customers WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived FOR UPDATE`,
		c.Tenant, c.Project, o.UserID).Scan(&enabled, &q)
	if err != nil {
		return err
	}
	if !enabled {
		return ErrForbidden
	}

	var used model.Quota
	err = tx.QueryRow(ctx, `SELECT COUNT(*),COALESCE(SUM(e.cpu_milli),0),COALESCE(SUM(e.memory_mib),0),COALESCE(SUM(e.ephemeral_disk_gib),0)
		FROM commerce_orders o JOIN environments e ON e.id=o.environment_id
		WHERE o.tenant_id=$1 AND o.project_id=$2 AND o.customer_id=$3 AND e.deleted_at IS NULL`,
		c.Tenant, c.Project, o.UserID).Scan(&used.Environments, &used.CPUMilli, &used.MemoryMiB, &used.EphemeralDiskGiB)
	if err != nil {
		return err
	}
	name := o.Name
	if name == "" {
		name = "order-" + strings.TrimPrefix(identity.New("srv"), "srv_")[:16]
	}
	c.Create = o.product.EnvironmentRequest(name)
	c.Create.ClientReferenceID = o.OrderID
	c.Create.Region = o.Region
	c.Create.NodeID = o.NodeID
	c.Create.TemplateVersion = spec.TemplateVersion
	if !c.AllowPublicPorts {
		c.Create.Ports = spec.Ports
		for i, p := range c.Create.Ports {
			if p.Exposure == "PUBLIC" {
				c.Create.Ports[i].Exposure = "PROJECT"
			}
		}
	}
	r := c.Create.Resources.Limits
	if (q.Environments > 0 && used.Environments >= q.Environments) ||
		(q.CPUMilli > 0 && used.CPUMilli+r.CPUMilli > q.CPUMilli) ||
		(q.MemoryMiB > 0 && used.MemoryMiB+r.MemoryMiB > q.MemoryMiB) ||
		(q.EphemeralDiskGiB > 0 && used.EphemeralDiskGiB+r.EphemeralDiskGiB > q.EphemeralDiskGiB) {
		return fmt.Errorf("%w: customer quota exceeded", ErrQuota)
	}
	return nil
}

func attachOrder(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, c Command) error {
	o := c.Order
	if o == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO commerce_orders(tenant_id,project_id,id,customer_id,product_id,product,environment_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, c.Tenant, c.Project, o.OrderID, o.UserID, o.ProductID, o.product, e.ID); err != nil {
		return err
	}
	return tx.QueryRow(ctx, `UPDATE environments SET expires_at=created_at+$2::integer*interval '1 day' WHERE id=$1 RETURNING expires_at`,
		e.ID, o.product.DurationDays).Scan(&e.Status.ExpiresAt)
}

func authorizeCommerce(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, c Command) error {
	var reason string
	var portCount int
	err := tx.QueryRow(ctx, `SELECT suspension,(product->>'portCount')::integer FROM commerce_status WHERE environment_id=$1`, e.ID).Scan(&reason, &portCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	switch c.Action {
	case "STOP_ENVIRONMENT", "DELETE_ENVIRONMENT":
		return nil
	case "UPDATE_ENVIRONMENT":
		return fmt.Errorf("%w: order resources and lifecycle are managed by the contract", ErrConflict)
	case "PORTS_ENVIRONMENT":
		// A zero count inherits the original template's public + project ports.
		if portCount == 0 {
			err = tx.QueryRow(ctx, `SELECT count(*) FROM environment_specs s, jsonb_array_elements(s.spec->'ports') p
				WHERE s.environment_id=$1 AND s.revision=1 AND p->>'exposure'<>'NONE'`, e.ID).Scan(&portCount)
			if err != nil {
				return err
			}
		}
		for _, p := range c.Ports {
			if strings.ToUpper(p.Exposure) != "NONE" {
				portCount--
			}
		}
		if portCount < 0 {
			return ErrForbidden
		}
	}
	if reason != "" {
		return fmt.Errorf("%w: order suspended (%s)", ErrConflict, reason)
	}
	if c.Action == "START_ENVIRONMENT" {
		_, err = tx.Exec(ctx, `UPDATE commerce_orders SET resume_when_active=false WHERE environment_id=$1`, e.ID)
	}
	return err
}

func (db *DB) commerceAudit(ctx context.Context, tx pgx.Tx, c Command, action, resource, id string) error {
	return db.CreateAuditLog(ctx, tx, &AuditLogEntry{TenantID: c.Tenant, ProjectID: c.Project, ActorType: "client", ActorID: c.Actor,
		Action: action, ResourceType: resource, ResourceID: id, RequestID: c.RequestID, SourceIP: c.SourceIP})
}

func (db *DB) RenewOrder(ctx context.Context, c Command, orderID string, days int) (time.Time, error) {
	var expiry time.Time
	if days < 1 || days > 3650 || !model.CommerceID(orderID) || c.Key == "" || len(c.Key) > 128 {
		return expiry, ErrInvalid
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return expiry, err
	}
	defer tx.Rollback(ctx)
	var id, desired string
	var canRenew bool
	err = tx.QueryRow(ctx, `SELECT e.id,e.desired_state,(e.expires_at+(o.product->>'graceDays')::integer*interval '1 day'>clock_timestamp()
		AND p.status='ACTIVE' AND t.status='ACTIVE' AND c.enabled)
		FROM commerce_orders o JOIN environments e ON e.id=o.environment_id
		JOIN projects p ON p.id=o.project_id JOIN tenants t ON t.id=o.tenant_id
		JOIN commerce_customers c ON (o.tenant_id,o.project_id,o.customer_id)=(c.tenant_id,c.project_id,c.id)
		WHERE o.tenant_id=$1 AND o.project_id=$2 AND o.id=$3 FOR UPDATE OF e`, c.Tenant, c.Project, orderID).Scan(&id, &desired, &canRenew)
	if err != nil {
		return expiry, err
	}
	var previous int
	err = tx.QueryRow(ctx, `SELECT days,expires_at FROM commerce_renewals WHERE tenant_id=$1 AND project_id=$2 AND order_id=$3 AND idempotency_key=$4`,
		c.Tenant, c.Project, orderID, c.Key).Scan(&previous, &expiry)
	if err == nil {
		if previous != days {
			return time.Time{}, ErrKey
		}
		return expiry, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return expiry, err
	}
	if desired == model.DesiredDeleted || !canRenew {
		return expiry, ErrConflict
	}
	err = tx.QueryRow(ctx, `UPDATE environments SET expires_at=greatest(expires_at,clock_timestamp())+$2::integer*interval '1 day'
		WHERE id=$1 RETURNING expires_at`, id, days).Scan(&expiry)
	if err != nil {
		return expiry, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO commerce_renewals(tenant_id,project_id,order_id,idempotency_key,days,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, c.Tenant, c.Project, orderID, c.Key, days, expiry); err != nil {
		return expiry, err
	}
	if err = db.commerceAudit(ctx, tx, c, "RENEW_ORDER", "order", orderID); err != nil {
		return expiry, err
	}
	return expiry, tx.Commit(ctx)
}

func (db *DB) Orders(ctx context.Context, c Command, user, orderID, cursor string, limit int) ([]model.Order, string, error) {
	if limit < 1 || limit > 200 || (cursor != "" && !model.CommerceID(cursor)) || (user != "" && !model.CommerceID(user)) ||
		(orderID != "" && !model.CommerceID(orderID)) {
		return nil, "", ErrInvalid
	}
	rows, err := db.Pool.Query(ctx, `SELECT id,customer_id,product,environment_id,name,COALESCE(node_id,''),phase,suspension,
		created_at,expires_at,purge_at,rx_bytes,tx_bytes,endpoints FROM commerce_status
		WHERE tenant_id=$1 AND project_id=$2 AND ($3='' OR customer_id=$3) AND ($4='' OR id=$4) AND id>$5
		ORDER BY id LIMIT $6`, c.Tenant, c.Project, user, orderID, cursor, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	result := []model.Order{}
	for rows.Next() {
		var o model.Order
		if err = rows.Scan(&o.OrderID, &o.UserID, &o.Product, &o.EnvironmentID, &o.Name, &o.NodeID, &o.Phase, &o.Suspension,
			&o.CreatedAt, &o.ExpiresAt, &o.PurgeAt, &o.RXBytes, &o.TXBytes, &o.Endpoints); err != nil {
			return nil, "", err
		}
		result = append(result, o)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	if orderID != "" && len(result) == 0 {
		return nil, "", pgx.ErrNoRows
	}
	if len(result) > limit {
		return result[:limit], result[limit-1].OrderID, nil
	}
	return result, "", nil
}
