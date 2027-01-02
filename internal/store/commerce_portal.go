package store

import (
	"context"
	"crypto/sha256"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

func accessDigest(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

func (db *DB) IssueTicket(ctx context.Context, c Command, userID string) (string, time.Time, error) {
	var expiry time.Time
	if !model.CommerceID(userID) {
		return "", expiry, ErrInvalid
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return "", expiry, err
	}
	defer tx.Rollback(ctx)
	ticket := identity.New("ticket")
	err = tx.QueryRow(ctx, `INSERT INTO commerce_access(digest,ticket,tenant_id,project_id,customer_id,expires_at)
		SELECT $1,true,c.tenant_id,c.project_id,c.id,clock_timestamp()+interval '60 seconds'
		FROM commerce_customers c JOIN projects p ON p.id=c.project_id JOIN tenants t ON t.id=c.tenant_id
		WHERE c.tenant_id=$2 AND c.project_id=$3 AND c.id=$4 AND c.enabled AND NOT c.archived
			AND p.status='ACTIVE' AND t.status='ACTIVE' FOR SHARE OF c RETURNING expires_at`,
		accessDigest(ticket), c.Tenant, c.Project, userID).Scan(&expiry)
	if err != nil {
		return "", expiry, err
	}
	if err = db.commerceAudit(ctx, tx, c, "ISSUE_SSO", "customer", userID); err != nil {
		return "", expiry, err
	}
	return ticket, expiry, tx.Commit(ctx)
}

type PortalUser struct {
	Tenant  string      `json:"-"`
	Project string      `json:"-"`
	ID      string      `json:"userId"`
	Name    string      `json:"name"`
	Quota   model.Quota `json:"quota"`
}

func (db *DB) CustomerUsage(ctx context.Context, u PortalUser) (model.Quota, error) {
	return readCustomerUsage(db.Pool.QueryRow(ctx, customerUsageQuery, u.Tenant, u.Project, u.ID, ""))
}

const accessLookup = `SELECT u.tenant_id,u.project_id,u.id,u.name,u.quota FROM commerce_access a
	JOIN commerce_customers u ON (a.tenant_id,a.project_id,a.customer_id)=(u.tenant_id,u.project_id,u.id)
	JOIN projects p ON p.id=a.project_id JOIN tenants t ON t.id=a.tenant_id
	WHERE a.digest=$1 AND a.ticket=$2 AND a.expires_at>clock_timestamp() AND u.enabled AND NOT u.archived
	AND p.status='ACTIVE' AND t.status='ACTIVE'`

func (db *DB) ExchangeTicket(ctx context.Context, c Command, ticket, previous string) (string, error) {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var u PortalUser
	err = tx.QueryRow(ctx, accessLookup+` FOR SHARE OF u`, accessDigest(ticket), true).
		Scan(&u.Tenant, &u.Project, &u.ID, &u.Name, &u.Quota)
	if err != nil {
		return "", err
	}
	session := identity.New("portal")
	tag, err := tx.Exec(ctx, `UPDATE commerce_access SET digest=$2,ticket=false,expires_at=clock_timestamp()+interval '1 hour'
		WHERE digest=$1 AND ticket AND expires_at>clock_timestamp()`, accessDigest(ticket), accessDigest(session))
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", pgx.ErrNoRows
	}
	if previous != "" {
		if _, err = tx.Exec(ctx, `DELETE FROM commerce_access WHERE digest=$1 AND NOT ticket`, accessDigest(previous)); err != nil {
			return "", err
		}
	}
	c.Tenant, c.Project, c.Actor = u.Tenant, u.Project, "portal:"+u.ID
	if err = db.commerceAudit(ctx, tx, c, "PORTAL_LOGIN", "customer", u.ID); err != nil {
		return "", err
	}
	return session, tx.Commit(ctx)
}

func (db *DB) PortalSession(ctx context.Context, session, envID string) (PortalUser, error) {
	var u PortalUser
	err := db.Pool.QueryRow(ctx, accessLookup+` AND ($3='' OR EXISTS(SELECT 1 FROM commerce_orders o
		WHERE (o.tenant_id,o.project_id,o.customer_id)=(u.tenant_id,u.project_id,u.id) AND o.environment_id=$3))`,
		accessDigest(session), false, envID).Scan(&u.Tenant, &u.Project, &u.ID, &u.Name, &u.Quota)
	return u, err
}

func (db *DB) TakePortalMutation(ctx context.Context, u PortalUser) (bool, error) {
	// Upsert serializes competing replicas. A delayed request from the previous
	// minute must not reset the counter after the window has advanced.
	tag, err := db.Pool.Exec(ctx, `INSERT INTO commerce_portal_limits AS lim
		(tenant_id,project_id,customer_id,minute_start,request_count)
		VALUES($1,$2,$3,date_trunc('minute',statement_timestamp()),1)
		ON CONFLICT (tenant_id,project_id,customer_id) DO UPDATE SET
			minute_start=excluded.minute_start,
			request_count=CASE WHEN excluded.minute_start>lim.minute_start THEN 1 ELSE lim.request_count+1 END
		WHERE excluded.minute_start>lim.minute_start OR
			(excluded.minute_start=lim.minute_start AND lim.request_count<30)`, u.Tenant, u.Project, u.ID)
	return tag.RowsAffected() == 1, err
}

func (db *DB) LogoutPortal(ctx context.Context, session string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM commerce_access WHERE digest=$1 AND NOT ticket`, accessDigest(session))
	return err
}
