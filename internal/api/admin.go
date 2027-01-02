package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/release"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) mountAdmin(m *http.ServeMux) {
	for _, resource := range []string{"templates", "clients", "settings", "audit", "alerts", "diagnostics"} {
		m.HandleFunc("GET /api/v1/admin/"+resource, s.adminRead(resource))
	}
	m.HandleFunc("GET /api/v1/admin/templates/{id}", s.adminRead("templates"))
	for _, resource := range []string{"templates", "clients"} {
		m.HandleFunc("POST /api/v1/admin/"+resource, s.adminWrite(resource))
		m.HandleFunc("PUT /api/v1/admin/"+resource+"/{id}", s.adminWrite(resource))
		m.HandleFunc("DELETE /api/v1/admin/"+resource+"/{id}", s.adminWrite(resource))
	}
	m.HandleFunc("PUT /api/v1/admin/settings", s.adminWrite("settings"))
}

type platformSettings struct {
	Name     string      `json:"name"`
	Quota    model.Quota `json:"quota"`
	TTL      int         `json:"ttlSeconds"`
	Email    bool        `json:"email"`
	Wecom    bool        `json:"wecom"`
	DingTalk bool        `json:"dingtalk"`
}

func (s *Server) settings(ctx context.Context, c auth.Claims) (platformSettings, error) {
	var cfg platformSettings
	q := &cfg.Quota
	err := s.store.Pool.QueryRow(ctx, `SELECT COALESCE(s.display_name,'mianyuDocker'),p.quota_cpu_milli,p.quota_memory_mib,p.quota_ephemeral_disk_gib,
		p.quota_environments,p.default_ttl_seconds,COALESCE(s.notify_email,false),COALESCE(s.notify_wecom,false),COALESCE(s.notify_dingtalk,false)
		FROM projects p LEFT JOIN platform_settings s ON s.project_id=p.id WHERE p.tenant_id=$1 AND p.id=$2`, c.TenantID, c.ProjectID).
		Scan(&cfg.Name, &q.CPUMilli, &q.MemoryMiB, &q.EphemeralDiskGiB, &q.Environments, &cfg.TTL, &cfg.Email, &cfg.Wecom, &cfg.DingTalk)
	return cfg, err
}

func (s *Server) adminRead(resource string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := requireAdmin(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		response := map[string]any{}
		var err error
		switch resource {
		case "templates":
			response["items"], err = s.store.AdminTemplates(ctx, c.TenantID, c.ProjectID, r.PathValue("id"))
		case "settings":
			response["settings"], err = s.settings(ctx, c)
			response["channels"] = map[string]bool{"email": s.cfg.SMTPHost != "", "wecom": s.cfg.WecomKey != "", "dingtalk": s.cfg.DingTalkKey != ""}
			response["totp"] = s.cfg.ConsoleTOTP != ""
		case "clients":
			rows, e := s.store.Pool.Query(ctx, `SELECT id,name,scopes,cidrs,rpm,enabled FROM api_clients WHERE tenant_id=$1 AND project_id=$2 ORDER BY created_at DESC`, c.TenantID, c.ProjectID)
			if e != nil {
				s.failure(w, r, e)
				return
			}
			defer rows.Close()
			policies := []clientPolicy{}
			if c.TenantID == s.cfg.APITenantID && c.ProjectID == s.cfg.APIProjectID {
				policies = append(policies, s.builtinClient())
			}
			for rows.Next() {
				var p clientPolicy
				if err = rows.Scan(&p.ID, &p.Name, &p.Scopes, &p.CIDRs, &p.RPM, &p.Enabled); err != nil {
					break
				}
				policies = append(policies, p)
			}
			if err == nil {
				err = rows.Err()
			}
			response["items"] = policies
		case "diagnostics":
			var applied, nodes, active, blocked, dead, expired int
			err = s.store.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM schema_migrations),
				(SELECT count(*) FROM nodes n LEFT JOIN fleet_nodes f USING(id) WHERE n.status='READY' AND n.last_heartbeat_at>$3
				AND NOT COALESCE(f.maintenance,false) AND (n.id=$4 OR f.enabled AND f.token_hash IS NOT NULL)),
				(SELECT count(DISTINCT id) FROM environment_templates WHERE tenant_id=$1 AND project_id=$2 AND status='ACTIVE'),
				(SELECT count(*) FROM operations WHERE tenant_id=$1 AND project_id=$2 AND status='RUNNING' AND lease_expires_at<now()),
				(SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND project_id=$2 AND status='DEAD'),
				(SELECT count(*) FROM tool_jobs WHERE tenant_id=$1 AND project_id=$2 AND finished_at IS NULL AND deadline<now())`,
				c.TenantID, c.ProjectID, time.Now().Add(-s.cfg.NodeOfflineAfter), s.cfg.AgentID).Scan(&applied, &nodes, &active, &blocked, &dead, &expired)
			response = map[string]any{"version": release.Current, "migrations": applied, "readyNodes": nodes, "activeTemplates": active, "expiredLeases": blocked,
				"deadWebhooks": dead, "expiredTools": expired, "https": strings.HasPrefix(s.cfg.PublicBaseURL, "https://"), "totp": s.cfg.ConsoleTOTP != "", "checkedAt": time.Now()}
		case "audit", "alerts":
			before := int64(0)
			if raw := r.URL.Query().Get("before"); raw != "" {
				before, err = strconv.ParseInt(raw, 10, 64)
				if err != nil || before < 1 {
					s.failure(w, r, store.ErrInvalid)
					return
				}
			}
			filter := strings.TrimSpace(r.URL.Query().Get("q"))
			if len(filter) > 128 {
				s.failure(w, r, store.ErrInvalid)
				return
			}
			query := `SELECT json_build_object('id',id::text,'actor',actor_id,'action',action,'type',resource_type,'resource',resource_id,
				'ip',host(source_ip),'requestId',request_id,'time',occurred_at)
				FROM audit_logs WHERE tenant_id=$1 AND project_id=$2 AND ($3::bigint=0 OR id<$3)
				AND ($4='' OR position(lower($4) in lower(concat_ws(' ',actor_id,action,resource_id,request_id)))>0)
				ORDER BY id DESC LIMIT 51`
			if resource == "alerts" {
				query = `SELECT json_build_object('id',a.id::text,'node',a.node_id,'environment',a.environment_id,'code',a.code,'time',a.occurred_at,
					'channels',(SELECT json_object_agg(channel,CASE WHEN delivered_at IS NOT NULL THEN 'SENT' WHEN attempts>=6 THEN 'FAILED' ELSE 'PENDING' END)
					FROM alert_notifications WHERE alert_id=a.id AND project_id=$2))
					FROM fleet_alerts a LEFT JOIN environments e ON e.id=a.environment_id
					WHERE (a.environment_id IS NULL OR (e.tenant_id=$1 AND e.project_id=$2)) AND ($3::bigint=0 OR a.id<$3)
					AND ($4='' OR position(lower($4) in lower(concat_ws(' ',a.node_id,a.environment_id,a.code)))>0)
					ORDER BY a.id DESC LIMIT 51`
			}
			rows, e := s.store.Pool.Query(ctx, query, c.TenantID, c.ProjectID, before, filter)
			if e != nil {
				s.failure(w, r, e)
				return
			}
			items, e := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
			err = e
			if len(items) > 50 {
				items = items[:50]
				response["next"] = items[49]["id"]
			}
			response["items"] = items
		}
		if err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, response)
	}
}

func (s *Server) adminWrite(resource string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := requireAdmin(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		tx, err := s.store.BeginTx(ctx)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		defer tx.Rollback(ctx)
		id := r.PathValue("id")
		var data any
		switch resource {
		case "templates":
			var t store.AdminTemplate
			if readJSON(w, r, &t) != nil {
				err = store.ErrInvalid
				break
			}
			err = s.store.SaveTemplate(ctx, tx, c.TenantID, c.ProjectID, id, &t, r.Method == "DELETE")
			if id == "" {
				id = t.ID
			}
			data = t
		case "clients":
			if id == s.cfg.APIClientID {
				err = store.ErrForbidden
				break
			}
			var p clientPolicy
			if r.Method != "DELETE" {
				if readJSON(w, r, &p) != nil || !s.validClient(&p) {
					err = store.ErrInvalid
					break
				}
			}
			var tag pgconn.CommandTag
			switch r.Method {
			case "POST":
				id = identity.New("client")
				secret := rand.Text() + rand.Text()
				tag, err = tx.Exec(ctx, `INSERT INTO api_clients(id,tenant_id,project_id,name,secret_hash,scopes,cidrs,rpm,enabled)
					VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, c.TenantID, c.ProjectID, p.Name, clientHash(secret), p.Scopes, p.CIDRs, p.RPM, p.Enabled)
				data = map[string]string{"id": id, "secret": secret}
			case "PUT":
				tag, err = tx.Exec(ctx, `UPDATE api_clients SET name=$4,scopes=$5,cidrs=$6,rpm=$7,enabled=$8 WHERE id=$1 AND tenant_id=$2 AND project_id=$3`,
					id, c.TenantID, c.ProjectID, p.Name, p.Scopes, p.CIDRs, p.RPM, p.Enabled)
			case "DELETE":
				tag, err = tx.Exec(ctx, `DELETE FROM api_clients WHERE id=$1 AND tenant_id=$2 AND project_id=$3`, id, c.TenantID, c.ProjectID)
			}
			if err == nil && tag.RowsAffected() != 1 {
				err = pgx.ErrNoRows
			}
		case "settings":
			var cfg platformSettings
			if readJSON(w, r, &cfg) != nil {
				err = store.ErrInvalid
				break
			}
			id = c.ProjectID
			err = s.saveSettings(ctx, tx, c, cfg)
		}
		if err == nil {
			err = s.store.CreateAuditLog(ctx, tx, &store.AuditLogEntry{TenantID: c.TenantID, ProjectID: c.ProjectID, ActorType: "admin", ActorID: c.Subject,
				Action: r.Method + "_" + strings.ToUpper(resource), ResourceType: resource, ResourceID: id, RequestID: requestIDFromContext(ctx), SourceIP: remoteIP(r)})
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			var dbErr *pgconn.PgError
			if errors.As(err, &dbErr) && dbErr.Code == "23505" {
				err = store.ErrConflict
			}
			s.failure(w, r, err)
			return
		}
		if data == nil || r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		sendJSON(w, 200, data)
	}
}

func (s *Server) validClient(p *clientPolicy) bool {
	p.Name = strings.TrimSpace(p.Name)
	if len(p.Name) == 0 || len(p.Name) > 128 || strings.ContainsRune(p.Name, 0) || p.RPM < 1 || p.RPM > 60000 || len(p.CIDRs) > 64 ||
		!withinPolicy(p.Scopes, s.builtinClient().Scopes) {
		return false
	}
	if p.CIDRs == nil {
		p.CIDRs = []string{}
	}
	for i, v := range p.CIDRs {
		network, err := netip.ParsePrefix(strings.TrimSpace(v))
		if err != nil {
			return false
		}
		p.CIDRs[i] = network.Masked().String()
	}
	return true
}

func (s *Server) saveSettings(ctx context.Context, tx pgx.Tx, c auth.Claims, cfg platformSettings) error {
	cfg.Name = strings.TrimSpace(cfg.Name)
	q := cfg.Quota
	if len(cfg.Name) == 0 || len([]rune(cfg.Name)) > 24 || strings.ContainsRune(cfg.Name, 0) || cfg.TTL < 600 || cfg.TTL > 2592000 ||
		q.Environments < 0 || q.Environments > 1000000 || q.CPUMilli < 0 || q.MemoryMiB < 0 || q.EphemeralDiskGiB < 0 ||
		cfg.Email && s.cfg.SMTPHost == "" || cfg.Wecom && s.cfg.WecomKey == "" || cfg.DingTalk && s.cfg.DingTalkKey == "" {
		return store.ErrInvalid
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM projects WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, c.TenantID, c.ProjectID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE projects SET quota_cpu_milli=$3,quota_memory_mib=$4,quota_ephemeral_disk_gib=$5,quota_environments=$6,default_ttl_seconds=$7
		WHERE tenant_id=$1 AND id=$2 AND (SELECT count(*)<=$6 AND COALESCE(sum(cpu_milli),0)<=$3 AND COALESCE(sum(memory_mib),0)<=$4
			AND COALESCE(sum(ephemeral_disk_gib),0)<=$5 FROM resource_reservations WHERE tenant_id=$1 AND project_id=$2 AND state IN ('HELD','ACTIVE'))`,
		c.TenantID, c.ProjectID, q.CPUMilli, q.MemoryMiB, q.EphemeralDiskGiB, q.Environments, cfg.TTL)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return store.ErrQuota
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_settings(project_id,notify_email,notify_wecom,notify_dingtalk,display_name) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(project_id) DO UPDATE SET notify_email=$2,notify_wecom=$3,notify_dingtalk=$4,display_name=$5,updated_at=now()`,
		c.ProjectID, cfg.Email, cfg.Wecom, cfg.DingTalk, cfg.Name)
	return err
}
