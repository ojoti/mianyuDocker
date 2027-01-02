package api

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/pquerna/otp/totp"
)

//go:embed web/*
var consoleFiles embed.FS

const consoleCookie = "mianyu_console"

// Local fallback for isolated HTTP handlers without a database.
type consoleSessions struct {
	mu       sync.Mutex
	active   map[string]time.Time
	window   time.Time
	failures int
	usedOTP  map[string]time.Time
}

func (s *consoleSessions) login(ok bool, now time.Time) (string, int) {
	return s.loginOTP(ok, now, "")
}

func (s *consoleSessions) loginOTP(ok bool, now time.Time, otp string) (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.window) >= time.Minute {
		s.window = now
		s.failures = 0
	}
	if s.failures >= 10 {
		return "", 429
	}
	for code, expiry := range s.usedOTP {
		if !now.Before(expiry) {
			delete(s.usedOTP, code)
		}
	}
	if !ok || otp != "" && now.Before(s.usedOTP[otp]) {
		s.failures++
		return "", 401
	}
	for id, expiry := range s.active {
		if !now.Before(expiry) {
			delete(s.active, id)
		}
	}
	if len(s.active) >= 64 {
		return "", 429
	}
	id := identity.New("session")
	if otp != "" {
		if s.usedOTP == nil {
			s.usedOTP = make(map[string]time.Time)
		}
		s.usedOTP[otp] = now.Add(90 * time.Second)
	}
	s.active[id] = now.Add(time.Hour)
	return id, 204
}

func (s *consoleSessions) check(id string, logout bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	valid := time.Now().Before(s.active[id])
	if logout || !valid {
		delete(s.active, id)
	}
	return valid
}

func (s *Server) mountConsole(mux *http.ServeMux, api http.Handler) {
	if s.cfg.ConsolePassword == "" {
		return
	}
	assets, _ := fs.Sub(consoleFiles, "web")
	files := http.FileServerFS(assets)
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		// Windows registry associations can otherwise make module scripts fail with nosniff.
		switch path.Ext(r.URL.Path) {
		case ".js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case ".css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case ".svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		}
		files.ServeHTTP(w, r)
	}
	mux.HandleFunc("GET /{$}", page)
	mux.Handle("GET /assets/{file}", http.StripPrefix("/assets", http.HandlerFunc(page)))
	sessions := consoleSessions{active: make(map[string]time.Time)}
	browserAPI := http.StripPrefix("/console", api)
	mux.HandleFunc("/console/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		scheme := "http"
		if r.TLS != nil || strings.HasPrefix(s.cfg.PublicBaseURL, "https://") {
			scheme = "https"
		}
		origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
		if r.Header.Get("X-Mianyu-Console") != "1" || (origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host)) ||
			(site != "" && site != "same-origin") {
			writeError(w, r, 403, CodeForbidden, "same-origin console request required", false)
			return
		}
		cookie := &http.Cookie{Name: consoleCookie, Path: "/console/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
			Secure: scheme == "https", MaxAge: 3600}
		if r.Method == "POST" && r.URL.Path == "/console/login" {
			var input struct {
				Username string `json:"username"`
				Password string `json:"password"`
				OTP      string `json:"otp,omitempty"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if readJSON(w, r, &input) != nil {
				writeError(w, r, 400, CodeValidationError, "invalid login", false)
				return
			}
			valid := input.Username == "admin" && auth.SecureEqual(input.Password, s.cfg.ConsolePassword)
			otp := ""
			if s.cfg.ConsoleTOTP != "" {
				otp = strings.TrimSpace(input.OTP)
				valid = valid && totp.Validate(otp, s.cfg.ConsoleTOTP)
			}
			old, _ := r.Cookie(consoleCookie)
			var id string
			var code int
			if s.store != nil {
				var oldID string
				if old != nil {
					oldID = old.Value
				}
				var err error
				id, code, err = s.sharedLogin(r.Context(), valid, otp, oldID)
				if err != nil {
					s.failure(w, r, err)
					return
				}
			} else {
				id, code = sessions.loginOTP(valid, time.Now(), otp)
			}
			if code == 429 {
				w.Header().Set("Retry-After", "60")
				writeError(w, r, 429, CodeRateLimited, "too many login attempts", true)
				return
			}
			if code != 204 {
				writeError(w, r, 401, CodeUnauthorized, "invalid credentials", false)
				return
			}
			if old != nil && s.store == nil {
				sessions.check(old.Value, true)
			}
			cookie.Value = id
			http.SetCookie(w, cookie)
			w.WriteHeader(204)
			return
		}
		current, _ := r.Cookie(consoleCookie)
		logout := r.Method == "POST" && r.URL.Path == "/console/logout"
		var valid bool
		if current != nil {
			if s.store == nil {
				valid = sessions.check(current.Value, logout)
			} else {
				var err error
				valid, err = s.sharedCheck(r.Context(), current.Value, logout)
				if err != nil {
					s.failure(w, r, err)
					return
				}
			}
		}
		if logout {
			cookie.MaxAge = -1
			http.SetCookie(w, cookie)
			w.WriteHeader(204)
			return
		}
		if !valid {
			writeError(w, r, 401, CodeUnauthorized, "console session expired", false)
			return
		}
		scopes, _ := auth.AllowedScopes("")
		claims := auth.Claims{Subject: "console:admin", TenantID: s.cfg.APITenantID, ProjectID: s.cfg.APIProjectID, Scope: strings.Join(scopes, " ")}
		if project := r.Header.Get("X-Mianyu-Project"); project != "" && project != claims.ProjectID {
			if s.store == nil || s.store.Pool.QueryRow(r.Context(), `SELECT tenant_id,project_id FROM commerce_partners WHERE project_id=$1`, project).Scan(&claims.TenantID, &claims.ProjectID) != nil {
				writeError(w, r, 403, CodeForbidden, "unknown project", false)
				return
			}
		}
		ctx := context.WithValue(r.Context(), ctxAdmin, true)
		ctx = context.WithValue(ctx, ctxConsoleSession, s.sessionKey(current.Value))
		browserAPI.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxClaims, claims)))
	})
}
