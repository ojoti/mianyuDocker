package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) mountTools(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/admin/tools", s.createTool)
	mux.HandleFunc("GET /api/v1/admin/tools/{id}", s.getTool)
	mux.HandleFunc("GET /api/v1/admin/environments/{environmentId}/backups", s.getBackups)
	mux.HandleFunc("PUT /api/v1/admin/environments/{environmentId}/backup-schedule", s.setBackupSchedule)
}

func (s *Server) toolCipher() (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, []byte(s.cfg.JWTSecret), nil, "mianyu/tools/v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Server) sealTool(id string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	box, err := s.toolCipher()
	if err != nil {
		return nil, err
	}
	return box.Seal(nil, nil, raw, []byte(id)), nil
}

func (s *Server) openTool(id string, data []byte, payload any) error {
	box, err := s.toolCipher()
	if err != nil {
		return err
	}
	raw, err := box.Open(nil, nil, data, []byte(id))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, payload)
}

type toolTarget struct {
	node, phase, path, user string
	revision                int64
	ready                   bool
}

func targetForTool(ctx context.Context, tx pgx.Tx, tenant, project, id string) (toolTarget, error) {
	var t toolTarget
	err := tx.QueryRow(ctx, `SELECT COALESCE(e.node_id,''),e.phase,e.revision,
		COALESCE(s.spec->>'volumePath',''),COALESCE(s.spec->>'runAs',''),
		e.revision=e.observed_revision AND e.desired_state=e.phase AND e.expires_at>now() AND
		NOT EXISTS(SELECT 1 FROM environment_copies ec WHERE ec.source_id=e.id AND ec.migrate AND ec.finished_at IS NULL) AND
		NOT EXISTS(SELECT 1 FROM operations o WHERE o.environment_id=e.id AND o.status IN ('QUEUED','RUNNING'))
		FROM environments e JOIN environment_specs s ON s.environment_id=e.id AND s.revision=e.revision
		WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3 FOR UPDATE OF e`, tenant, project, id).
		Scan(&t.node, &t.phase, &t.revision, &t.path, &t.user, &t.ready)
	return t, err
}

func (t toolTarget) allows(kind string) bool {
	if kind == "DROP_BACKUP" || kind == "VERIFY_BACKUP" {
		return true
	}
	if !t.ready || (t.phase != "RUNNING" && t.phase != "STOPPED") {
		return false
	}
	switch kind {
	case "RESTORE":
		return t.path != "" && t.phase == "STOPPED"
	case "BACKUP":
		return t.path != ""
	default:
		return t.phase == "RUNNING"
	}
}

func (s *Server) toolAudit(ctx context.Context, tx pgx.Tx, c auth.Claims, action, target, ip string) error {
	return s.store.CreateAuditLog(ctx, tx, &store.AuditLogEntry{TenantID: c.TenantID, ProjectID: c.ProjectID,
		ActorType: toolActorType(c.Subject), ActorID: c.Subject, Action: action, ResourceType: "tool", ResourceID: target,
		RequestID: requestIDFromContext(ctx), SourceIP: ip})
}

func (s *Server) createTool(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	var q model.ToolRequest
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	r.Body = http.MaxBytesReader(w, r.Body, 3<<20)
	if readJSON(w, r, &q) != nil || key == "" || len(key) > 128 || q.Digest != "" ||
		(q.EnvironmentID != "" && q.NodeID != "") || (q.Kind == "BACKUP" && q.BackupID != "") || (q.Remote && q.Kind != "BACKUP") {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	raw, _ := json.Marshal(q)
	mac := hmac.New(sha256.New, []byte(s.cfg.JWTSecret))
	mac.Write([]byte("mianyu/tool-idempotency/v1:"))
	mac.Write(raw)
	if q.Kind == "BACKUP" {
		q.BackupID = identity.New("bak")
	}
	if q.Kind == "PTY" && len(consoleDigest(r.Context())) == 0 {
		s.failure(w, r, store.ErrForbidden)
		return
	}
	if q.Validate() != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	id, err := s.enqueueTool(r.Context(), c, q, key, mac.Sum(nil), ip)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/admin/tools/"+id)
	sendJSON(w, 202, map[string]string{"id": id})
}

func (s *Server) enqueueTool(ctx context.Context, c auth.Claims, q model.ToolRequest, key string, hash []byte, ip string) (string, error) {
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	// Serialize requests sharing a key before generating any resource identifiers.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, c.ProjectID+":"+c.Subject+":"+key); err != nil {
		return "", err
	}
	var id string
	var previous []byte
	err = tx.QueryRow(ctx, `SELECT id,request_hash FROM tool_jobs WHERE tenant_id=$1 AND project_id=$2 AND actor=$3 AND idempotency_key=$4`,
		c.TenantID, c.ProjectID, c.Subject, key).Scan(&id, &previous)
	if err == nil {
		if !hmac.Equal(hash, previous) {
			return "", store.ErrKey
		}
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	var revision int64
	if q.EnvironmentID != "" {
		t, err := targetForTool(ctx, tx, c.TenantID, c.ProjectID, q.EnvironmentID)
		if err != nil {
			return "", err
		}
		if !t.allows(q.Kind) {
			return "", store.ErrConflict
		}
		if err = checkPortalTool(ctx, tx, c.Subject, c.TenantID, c.ProjectID, q); err != nil {
			return "", err
		}
		q.NodeID, revision = t.node, t.revision
		if q.Kind == "RESTORE" || q.Kind == "DROP_BACKUP" || q.Kind == "VERIFY_BACKUP" {
			var oldNode, oldPath string
			// The source can already be deleted. Only the immutable archived revision
			// and the locked, stopped destination determine restore eligibility.
			err = tx.QueryRow(ctx, `SELECT node_id,volume_path,digest,remote FROM tool_backups
				WHERE id=$1 AND tenant_id=$2 AND project_id=$3 AND environment_id=$4 FOR UPDATE`, q.BackupID, c.TenantID, c.ProjectID, q.ArchiveEnvironment()).
				Scan(&oldNode, &oldPath, &q.Digest, &q.Remote)
			if err != nil {
				return "", err
			}
			if q.Kind == "RESTORE" && ((!q.Remote && oldNode != t.node) || oldPath != t.path) {
				return "", store.ErrConflict
			}
			if q.Kind != "RESTORE" {
				q.NodeID = oldNode
			}
			var busy bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tool_jobs WHERE archive_id=$1 AND finished_at IS NULL)
				OR EXISTS(SELECT 1 FROM environment_copies WHERE backup_id=$1 AND finished_at IS NULL)`, q.BackupID).Scan(&busy); err != nil {
				return "", err
			}
			if busy {
				return "", store.ErrConflict
			}
		}
		if q.Kind == "BACKUP" {
			var count int
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM tool_backups WHERE environment_id=$1`, q.EnvironmentID).Scan(&count); err != nil {
				return "", err
			}
			if count >= 100 {
				return "", store.ErrQuota
			}
		}
	}
	var enabled bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes n LEFT JOIN fleet_nodes f ON f.id=n.id
		JOIN projects p ON p.id=$3 AND p.tenant_id=$4 AND p.status='ACTIVE'
		JOIN tenants t ON t.id=p.tenant_id AND t.status='ACTIVE'
		WHERE n.id=$1 AND (n.id=$2 OR f.token_hash IS NOT NULL) AND COALESCE(f.enabled,true)
		AND n.status IN ('READY','DRAINING') AND n.last_heartbeat_at>$5)`,
		q.NodeID, s.cfg.AgentID, c.ProjectID, c.TenantID, time.Now().Add(-s.cfg.NodeOfflineAfter)).Scan(&enabled)
	if err != nil {
		return "", err
	}
	if !enabled {
		return "", store.ErrCapacity
	}
	if q.EnvironmentID == "" {
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,1))`, q.NodeID); err != nil {
			return "", err
		}
	}
	var busy bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tool_jobs WHERE node_id=$1 AND
		COALESCE(environment_id,'')=$2 AND status IN ('RUNNING','QUEUED') AND deadline>now())`, q.NodeID, q.EnvironmentID).Scan(&busy); err != nil {
		return "", err
	}
	if busy {
		return "", store.ErrConflict
	}
	id, err = s.insertTool(ctx, tx, c, q, revision, key, hash, ip)
	if err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

func (s *Server) insertTool(ctx context.Context, tx pgx.Tx, c auth.Claims, q model.ToolRequest, revision int64, key string, hash []byte, ip string) (string, error) {
	id := identity.New("tool")
	request, err := s.sealTool(id, q)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO tool_jobs(id,tenant_id,project_id,actor,node_id,environment_id,revision,kind,idempotency_key,request_hash,request_cipher,archive_id)
		VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,$9,$10,$11,NULLIF($12,''))`,
		id, c.TenantID, c.ProjectID, c.Subject, q.NodeID, q.EnvironmentID, revision, q.Kind, key, hash, request, q.BackupID)
	if err != nil {
		return "", err
	}
	if q.Kind == "PTY" {
		_, err = tx.Exec(ctx, `UPDATE tool_jobs SET browser_session=$2,browser_seen=now() WHERE id=$1`, id, consoleDigest(ctx))
		if err != nil {
			return "", err
		}
	}
	target := q.EnvironmentID
	if target == "" {
		target = q.NodeID
	}
	return id, s.toolAudit(ctx, tx, c, "TOOL_"+q.Kind, target, ip)
}

func (s *Server) getTool(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var kind, status, code string
	var result []byte
	err := s.store.Pool.QueryRow(r.Context(), `SELECT kind,
		CASE WHEN finished_at IS NULL AND deadline<=now() THEN 'FAILED' ELSE status END,
		CASE WHEN finished_at IS NULL AND deadline<=now() THEN 'TOOL_TIMEOUT' ELSE COALESCE(error_code,'') END,
		CASE WHEN finished_at>now()-interval '10 minutes' THEN result_cipher END
		FROM tool_jobs WHERE id=$1 AND tenant_id=$2 AND project_id=$3 AND actor=$4`,
		id, c.TenantID, c.ProjectID, c.Subject).Scan(&kind, &status, &code, &result)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	out := map[string]any{"id": id, "kind": kind, "status": status}
	if code != "" {
		out["errorCode"] = code
	}
	if result != nil {
		var value model.ToolResult
		if err = s.openTool("result:"+id, result, &value); err != nil {
			s.failure(w, r, err)
			return
		}
		out["result"] = value
	} else if status == "SUCCEEDED" {
		out["resultExpired"] = true
	}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, 200, out)
}
