package api

import (
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
	"net/http"
)

// Both endpoints are outbound HTTP requests. No Docker socket or agent listener
// is exposed to a browser. Each direction has a short, bounded encrypted FIFO.
func (s *Server) terminalExchange(w http.ResponseWriter, r *http.Request) {
	ctx, id, node := r.Context(), r.PathValue("id"), r.PathValue("node")
	agent := node != ""
	var tenant, project string
	if agent {
		if !s.authorizeNode(w, r, node) {
			return
		}
	} else {
		c, ok := requireAdmin(w, r)
		if !ok {
			return
		}
		tenant, project = c.TenantID, c.ProjectID
	}
	var input model.TerminalExchange
	r.Body = http.MaxBytesReader(w, r.Body, 32768)
	if readJSON(w, r, &input) != nil || len(input.Data) > 16384 || agent != (input.Lease != "") || (agent && (input.Cols != 0 || input.Rows != 0)) ||
		((input.Cols != 0 || input.Rows != 0) && (input.Cols < 10 || input.Cols > 400 || input.Rows < 2 || input.Rows > 160)) {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var closed, done bool
	var seq int64
	err = tx.QueryRow(ctx, `SELECT terminal_closed OR browser_seen<now()-interval '15 seconds',
		status IN ('FAILED','SUCCEEDED'), CASE WHEN $2 THEN node_seq ELSE browser_seq END
		FROM tool_jobs WHERE id=$1 AND kind='PTY' AND deadline>now()
		AND (($2 AND status='RUNNING' AND node_id=$3 AND lease_token=$4)
		OR (NOT $2 AND tenant_id=$5 AND project_id=$6 AND browser_session=$7)) FOR UPDATE`,
		id, agent, node, input.Lease, tenant, project, consoleDigest(ctx)).Scan(&closed, &done, &seq)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	closed = closed || input.Close
	if !closed && !done && (len(input.Data) > 0 || input.Cols != 0) {
		seq++
		var pending int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM terminal_frames WHERE job_id=$1 AND from_node=$2`, id, agent).Scan(&pending); err != nil {
			s.failure(w, r, err)
			return
		}
		if pending >= 32 {
			s.failure(w, r, store.ErrQuota)
			return
		}
		cipher, err := s.sealTool(fmt.Sprintf("tty:%s:%t:%d", id, agent, seq), input.TerminalFrame)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		_, err = tx.Exec(ctx, `INSERT INTO terminal_frames(job_id,from_node,seq,frame) VALUES ($1,$2,$3,$4)`, id, agent, seq, cipher)
		if err != nil {
			s.failure(w, r, err)
			return
		}
	}
	var out model.TerminalFrame
	if !closed {
		var cipher []byte
		var other int64
		err = tx.QueryRow(ctx, `DELETE FROM terminal_frames WHERE job_id=$1 AND from_node<>$2 AND seq=(
			SELECT min(seq) FROM terminal_frames WHERE job_id=$1 AND from_node<>$2) RETURNING seq,frame`, id, agent).Scan(&other, &cipher)
		if err == pgx.ErrNoRows {
			closed = done
		} else if err != nil {
			s.failure(w, r, err)
			return
		} else if err = s.openTool(fmt.Sprintf("tty:%s:%t:%d", id, !agent, other), cipher, &out); err != nil {
			s.failure(w, r, err)
			return
		}
	}
	out.Close = closed
	_, err = tx.Exec(ctx, `UPDATE tool_jobs SET browser_seen=CASE WHEN $2 THEN browser_seen ELSE now() END,
		terminal_closed=$3, node_seq=CASE WHEN $2 THEN $4 ELSE node_seq END,browser_seq=CASE WHEN $2 THEN browser_seq ELSE $4 END WHERE id=$1`, id, agent, closed, seq)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, 200, out)
}
