package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"github.com/ojoti/mianyuDocker/internal/identity"
)

const ctxConsoleSession contextKey = "console-session"

func consoleDigest(ctx context.Context) []byte {
	d, _ := ctx.Value(ctxConsoleSession).([]byte)
	return d
}

func (s *Server) sessionKey(id string) []byte {
	m := hmac.New(sha256.New, []byte(s.cfg.JWTSecret))
	m.Write([]byte("admin-session:" + s.cfg.ConsolePassword + ":" + s.cfg.ConsoleTOTP + ":" + id))
	return m.Sum(nil)
}

func (s *Server) sharedLogin(ctx context.Context, valid bool, otp, old string) (string, int, error) {
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(734598003); DELETE FROM console_logins WHERE expires_at<=now()`); err != nil {
		return "", 0, err
	}
	var sessions, failures int
	var reused bool
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE purpose='session'),count(*) FILTER (WHERE purpose='failure'),
		COALESCE(bool_or(digest=$1 AND purpose='otp'),false) FROM console_logins`, s.sessionKey("otp:"+otp)).Scan(&sessions, &failures, &reused)
	if err != nil {
		return "", 0, err
	}
	id := identity.New("session")
	code := 204
	switch {
	case failures >= 10 || sessions >= 64:
		code = 429
	case !valid || reused:
		code = 401
		_, err = tx.Exec(ctx, `INSERT INTO console_logins VALUES($1,'failure',now()+interval '1 minute')`, s.sessionKey(id))
	default:
		if otp != "" {
			_, err = tx.Exec(ctx, `INSERT INTO console_logins VALUES($1,'otp',now()+interval '90 seconds')`, s.sessionKey("otp:"+otp))
		}
		if err == nil && old != "" {
			_, err = tx.Exec(ctx, `DELETE FROM console_logins WHERE digest=$1 AND purpose='session'`, s.sessionKey(old))
		}
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO console_logins VALUES($1,'session',now()+interval '1 hour')`, s.sessionKey(id))
		}
	}
	if err != nil {
		return "", 0, err
	}
	return id, code, tx.Commit(ctx)
}

func (s *Server) sharedCheck(ctx context.Context, id string, logout bool) (bool, error) {
	digest := s.sessionKey(id)
	if logout {
		_, err := s.store.Pool.Exec(ctx, `WITH expired AS (DELETE FROM console_logins WHERE digest=$1 AND purpose='session')
			UPDATE tool_jobs SET terminal_closed=true WHERE browser_session=$1 AND kind='PTY' AND finished_at IS NULL`, digest)
		return false, err
	}
	var valid bool
	err := s.store.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM console_logins WHERE digest=$1 AND purpose='session' AND expires_at>now())`, digest).Scan(&valid)
	return valid, err
}
