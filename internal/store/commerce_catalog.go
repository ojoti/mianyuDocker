package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

type ProductListing struct {
	model.Product
	Available bool `json:"available"`
}

func (db *DB) Products(ctx context.Context, c Command, id string, includeDisabled bool) ([]ProductListing, error) {
	rows, err := db.Pool.Query(ctx, `SELECT spec FROM commerce_products WHERE tenant_id=$1 AND project_id=$2
		AND NOT archived AND ($3='' OR id=$3) AND ($4 OR (spec->>'enabled')::boolean) ORDER BY id`,
		c.Tenant, c.Project, id, includeDisabled)
	if err != nil {
		return nil, err
	}
	products, err := pgx.CollectRows(rows, pgx.RowTo[model.Product])
	if err != nil {
		return nil, err
	}
	templates, err := db.ListTemplates(ctx, c.Tenant, c.Project)
	if err != nil {
		return nil, err
	}
	active := make(map[string]model.Template, len(templates))
	for _, t := range templates {
		active[t.ID] = t
	}
	items := make([]ProductListing, 0, len(products))
	for _, p := range products {
		t, ok := active[p.TemplateID]
		available := false
		if ok && p.Enabled {
			_, e := t.Resolve(p.EnvironmentRequest("product-validation"))
			available = e == nil
		}
		if includeDisabled || available {
			items = append(items, ProductListing{Product: p, Available: available})
		}
	}
	return items, nil
}

func (db *DB) Customers(ctx context.Context, c Command, id string) ([]model.Customer, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id,name,enabled,quota FROM commerce_customers
		WHERE tenant_id=$1 AND project_id=$2 AND NOT archived AND ($3='' OR id=$3) ORDER BY id`,
		c.Tenant, c.Project, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.Customer])
}

func (db *DB) ChangeProduct(ctx context.Context, c Command, p model.Product) error {
	if !model.CommerceID(p.ProductID) || (c.Method != "DELETE" && !p.Valid()) {
		return ErrInvalid
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if c.Method != "DELETE" {
		if _, err = validateSpec(ctx, tx, c, p.EnvironmentRequest("product-validation")); err != nil {
			return err
		}
	}
	var tag pgconn.CommandTag
	switch c.Method {
	case "POST":
		tag, err = tx.Exec(ctx, `INSERT INTO commerce_products(tenant_id,project_id,id,spec) VALUES($1,$2,$3,$4)
			ON CONFLICT DO NOTHING`, c.Tenant, c.Project, p.ProductID, p)
	case "PUT":
		tag, err = tx.Exec(ctx, `UPDATE commerce_products SET spec=$4 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived`,
			c.Tenant, c.Project, p.ProductID, p)
	case "DELETE":
		tag, err = tx.Exec(ctx, `UPDATE commerce_products SET archived=true WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived`,
			c.Tenant, c.Project, p.ProductID)
	default:
		return ErrInvalid
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if c.Method == "POST" {
			return ErrConflict
		}
		return pgx.ErrNoRows
	}
	if err = db.commerceAudit(ctx, tx, c, c.Method+"_PRODUCT", "product", p.ProductID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *DB) ChangeCustomer(ctx context.Context, c Command, u model.Customer) error {
	if !model.CommerceID(u.UserID) || (c.Method != "DELETE" && !u.Valid()) {
		return ErrInvalid
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var tag pgconn.CommandTag
	switch c.Method {
	case "POST":
		tag, err = tx.Exec(ctx, `INSERT INTO commerce_customers(tenant_id,project_id,id,name,enabled,quota)
			VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, c.Tenant, c.Project, u.UserID, u.Name, u.Enabled, u.Quota)
	case "PUT":
		tag, err = tx.Exec(ctx, `UPDATE commerce_customers SET name=$4,enabled=$5,quota=$6
			WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived`, c.Tenant, c.Project, u.UserID, u.Name, u.Enabled, u.Quota)
	case "DELETE":
		tag, err = tx.Exec(ctx, `UPDATE commerce_customers SET enabled=false,archived=true WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND NOT archived`,
			c.Tenant, c.Project, u.UserID)
		if err != nil {
			return err
		}
		var active bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM commerce_orders o JOIN environments e ON e.id=o.environment_id
			WHERE o.tenant_id=$1 AND o.project_id=$2 AND o.customer_id=$3 AND e.deleted_at IS NULL)`,
			c.Tenant, c.Project, u.UserID).Scan(&active); err != nil {
			return err
		}
		if active {
			return fmt.Errorf("%w: customer still has active environments", ErrConflict)
		}
	default:
		return ErrInvalid
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if c.Method == "POST" {
			return ErrConflict
		}
		return pgx.ErrNoRows
	}
	if !u.Enabled || c.Method == "DELETE" {
		if _, err = tx.Exec(ctx, `DELETE FROM commerce_access WHERE tenant_id=$1 AND project_id=$2 AND customer_id=$3`,
			c.Tenant, c.Project, u.UserID); err != nil {
			return err
		}
	}
	if err = db.commerceAudit(ctx, tx, c, c.Method+"_CUSTOMER", "customer", u.UserID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
