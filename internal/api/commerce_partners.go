package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

// Only the designated partner credential receives delegated customer CRUD.
// A regular commerce:write client may issue SSO tickets but not edit customers.
func (s *Server) partnerCustomers(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "commerce:write")
	if !ok {
		return
	}
	var delegated bool
	err := s.store.Pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM commerce_partners
		WHERE tenant_id=$1 AND project_id=$2 AND client_id=$3)`, c.TenantID, c.ProjectID, c.Subject).Scan(&delegated)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	if !delegated {
		s.failure(w, r, store.ErrForbidden)
		return
	}
	s.serveCatalog(w, r, "customers", c)
}

type partnerInput struct {
	ProjectID   string      `json:"projectId"`
	Name        string      `json:"name"`
	Quota       model.Quota `json:"quota"`
	Enabled     bool        `json:"enabled"`
	CopyCatalog bool        `json:"copyCatalog,omitempty"`
}

type partnerListing struct {
	partnerInput
	TenantID string `json:"tenantId"`
	ClientID string `json:"clientId"`
	Secret   string `json:"secret,omitempty"`
}

const partnerSelect = `SELECT p.tenant_id,p.id,p.name,p.quota_cpu_milli,p.quota_memory_mib,p.quota_ephemeral_disk_gib,
	p.quota_environments,p.status='ACTIVE' AND t.status='ACTIVE',COALESCE(cp.client_id,'')
	FROM commerce_partners cp JOIN projects p ON p.id=cp.project_id JOIN tenants t ON t.id=p.tenant_id`

func readPartner(row pgx.Row) (partnerListing, error) {
	var p partnerListing
	q := &p.Quota
	err := row.Scan(&p.TenantID, &p.ProjectID, &p.Name, &q.CPUMilli, &q.MemoryMiB, &q.EphemeralDiskGiB, &q.Environments, &p.Enabled, &p.ClientID)
	return p, err
}

func (s *Server) partners(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "GET" {
		rows, err := s.store.Pool.Query(ctx, partnerSelect+` ORDER BY p.created_at DESC,p.id`)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (partnerListing, error) { return readPartner(row) })
		if err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, map[string]any{"items": items})
		return
	}
	id := r.PathValue("partner")
	rotate := r.Method == "POST" && id != ""
	var input partnerInput
	if !rotate {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if readJSON(w, r, &input) != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		input.Name = strings.TrimSpace(input.Name)
		q := input.Quota
		if id == "" {
			id = input.ProjectID
		}
		if !model.CommerceID(id) || id != input.ProjectID || id == s.cfg.APIProjectID || input.Name == "" || len(input.Name) > 128 ||
			strings.ContainsRune(input.Name, 0) || q.CPUMilli < 0 || q.MemoryMiB < 0 || q.EphemeralDiskGiB < 0 ||
			q.Environments < 0 || q.Environments > 1000000 || (r.Method == "PUT" && input.CopyCatalog) {
			s.failure(w, r, store.ErrInvalid)
			return
		}
	}
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var p partnerListing
	action := "CREATE_PARTNER"
	if rotate || r.Method == "PUT" {
		p, err = readPartner(tx.QueryRow(ctx, partnerSelect+` WHERE p.id=$1 FOR UPDATE OF p,cp`, id))
		if err == nil && !rotate {
			action = "UPDATE_PARTNER"
			err = updatePartner(ctx, tx, &p, input)
		} else if rotate {
			action = "ROTATE_PARTNER"
		}
	} else {
		p = partnerListing{partnerInput: input, TenantID: identity.New("tnt")}
		err = s.createPartner(ctx, tx, p, c)
	}
	if err == nil && r.Method == "POST" {
		err = issuePartnerCredential(ctx, tx, &p)
	}
	if err == nil {
		err = s.store.CreateAuditLog(ctx, tx, &store.AuditLogEntry{TenantID: s.cfg.APITenantID, ProjectID: s.cfg.APIProjectID,
			ActorType: "admin", ActorID: c.Subject, Action: action, ResourceType: "partner", ResourceID: id,
			RequestID: requestIDFromContext(ctx), SourceIP: remoteIP(r)})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			err = store.ErrConflict
		}
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, p)
}

func (s *Server) createPartner(ctx context.Context, tx pgx.Tx, p partnerListing, c auth.Claims) error {
	if _, err := tx.Exec(ctx, `INSERT INTO tenants(id,name) VALUES($1,$2)`, p.TenantID, p.Name); err != nil {
		return err
	}
	q := p.Quota
	_, err := tx.Exec(ctx, `INSERT INTO projects(id,tenant_id,name,status,quota_cpu_milli,quota_memory_mib,quota_ephemeral_disk_gib,quota_environments)
		VALUES($1,$2,$3,CASE WHEN $4 THEN 'ACTIVE' ELSE 'SUSPENDED' END,$5,$6,$7,$8)`, p.ProjectID, p.TenantID, p.Name, p.Enabled,
		q.CPUMilli, q.MemoryMiB, q.EphemeralDiskGiB, q.Environments)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO commerce_partners(tenant_id,project_id) VALUES($1,$2)`, p.TenantID, p.ProjectID); err != nil {
		return err
	}
	if !p.CopyCatalog {
		return nil
	}
	// Copy public catalog definitions only. Never copy project credentials or customer data.
	_, err = tx.Exec(ctx, `INSERT INTO environment_templates(tenant_id,project_id,id,version,name,description,status,image_ref,image_digest,
		pull_policy,command,ports,parameter_schema,security_policy,health_check,min_cpu_milli,max_cpu_milli,default_cpu_milli,
		min_memory_mib,max_memory_mib,default_memory_mib,min_ephemeral_disk_gib,max_ephemeral_disk_gib,default_ephemeral_disk_gib,
		default_pids_limit,created_by)
		SELECT DISTINCT ON (id) $1,$2,id,1,name,description,'ACTIVE',image_ref,image_digest,pull_policy,command,ports,parameter_schema,
		security_policy,health_check,min_cpu_milli,max_cpu_milli,default_cpu_milli,min_memory_mib,max_memory_mib,default_memory_mib,
		min_ephemeral_disk_gib,max_ephemeral_disk_gib,default_ephemeral_disk_gib,default_pids_limit,$3
		FROM environment_templates WHERE tenant_id=$4 AND project_id=$5 AND status='ACTIVE' ORDER BY id,version DESC`,
		p.TenantID, p.ProjectID, c.Subject, s.cfg.APITenantID, s.cfg.APIProjectID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO commerce_products(tenant_id,project_id,id,spec)
		SELECT $1,$2,id,spec FROM commerce_products WHERE tenant_id=$3 AND project_id=$4 AND NOT archived AND (spec->>'enabled')::boolean`,
		p.TenantID, p.ProjectID, s.cfg.APITenantID, s.cfg.APIProjectID)
	return err
}

func updatePartner(ctx context.Context, tx pgx.Tx, p *partnerListing, input partnerInput) error {
	q := input.Quota
	tag, err := tx.Exec(ctx, `UPDATE projects SET name=$2,status=CASE WHEN $3 THEN 'ACTIVE' ELSE 'SUSPENDED' END,
		quota_cpu_milli=$4,quota_memory_mib=$5,quota_ephemeral_disk_gib=$6,quota_environments=$7
		WHERE id=$1 AND (SELECT COALESCE(sum(cpu_milli),0)<=$4 AND COALESCE(sum(memory_mib),0)<=$5 AND
			COALESCE(sum(ephemeral_disk_gib),0)<=$6 AND count(*)<=$7 FROM resource_reservations
			WHERE project_id=$1 AND state IN ('HELD','ACTIVE'))`, p.ProjectID, input.Name, input.Enabled,
		q.CPUMilli, q.MemoryMiB, q.EphemeralDiskGiB, q.Environments)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return store.ErrQuota
	}
	if _, err = tx.Exec(ctx, `UPDATE tenants SET name=$2 WHERE id=$1`, p.TenantID, input.Name); err != nil {
		return err
	}
	if !input.Enabled {
		if _, err = tx.Exec(ctx, `DELETE FROM commerce_access WHERE project_id=$1`, p.ProjectID); err != nil {
			return err
		}
	}
	p.partnerInput = input
	return nil
}

func issuePartnerCredential(ctx context.Context, tx pgx.Tx, p *partnerListing) error {
	policy := clientPolicy{Name: "代理商", Scopes: []string{"environment:read", "commerce:write"}, CIDRs: []string{}, RPM: 300, Enabled: true}
	if p.ClientID != "" {
		// Change the subject as well as the secret to revoke previously issued bearer tokens immediately.
		err := tx.QueryRow(ctx, `DELETE FROM api_clients WHERE id=$1 AND project_id=$2 RETURNING name,scopes,cidrs,rpm,enabled`,
			p.ClientID, p.ProjectID).Scan(&policy.Name, &policy.Scopes, &policy.CIDRs, &policy.RPM, &policy.Enabled)
		if err != nil {
			return err
		}
	}
	p.ClientID, p.Secret = identity.New("client"), rand.Text()+rand.Text()
	_, err := tx.Exec(ctx, `INSERT INTO api_clients(id,tenant_id,project_id,name,secret_hash,scopes,cidrs,rpm,enabled)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, p.ClientID, p.TenantID, p.ProjectID, policy.Name, clientHash(p.Secret),
		policy.Scopes, policy.CIDRs, policy.RPM, policy.Enabled)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE commerce_partners SET client_id=$2 WHERE project_id=$1`, p.ProjectID, p.ClientID)
	return err
}
