package api

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

const portalCookie = "mianyu_portal"

func (s *Server) mountPortal(mux *http.ServeMux) {
	for file, mime := range map[string]string{"portal.html": "text/html; charset=utf-8", "portal.css": "text/css; charset=utf-8",
		"portal.js": "text/javascript; charset=utf-8", "mark.png": "image/png", "icons.svg": "image/svg+xml"} {
		path := file
		if path == "portal.html" {
			path = "{$}"
		}
		mux.HandleFunc("GET /portal/"+path, func(w http.ResponseWriter, r *http.Request) {
			data, err := consoleFiles.ReadFile("web/" + file)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			_, _ = w.Write(data)
		})
	}
	for _, pattern := range []string{"POST /portal/login", "POST /portal/logout", "GET /portal/orders",
		"POST /portal/environments/{environmentId}/actions/{action}"} {
		mux.HandleFunc(pattern, s.portalRequest)
	}
}

func (s *Server) portalRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scheme := "http"
	if r.TLS != nil || strings.HasPrefix(s.cfg.PublicBaseURL, "https://") {
		scheme = "https"
	}
	origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
	if r.Header.Get("X-Mianyu-Portal") != "1" || (origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host)) ||
		(site != "" && site != "same-origin") {
		s.failure(w, r, store.ErrForbidden)
		return
	}
	cookie := &http.Cookie{Name: portalCookie, Path: "/portal/", HttpOnly: true, Secure: scheme == "https", SameSite: http.SameSiteStrictMode, MaxAge: 3600}
	var session string
	if old, err := r.Cookie(portalCookie); err == nil {
		session = old.Value
	}
	c := s.commerceCommand(r, auth.Claims{})
	unauthorized := func() { writeError(w, r, 401, CodeUnauthorized, "invalid or expired portal session", false) }
	switch r.URL.Path {
	case "/portal/login":
		var body struct {
			Ticket string `json:"ticket"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if readJSON(w, r, &body) != nil || body.Ticket == "" {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		value, err := s.store.ExchangeTicket(r.Context(), c, body.Ticket, session)
		if errors.Is(err, pgx.ErrNoRows) {
			unauthorized()
			return
		}
		if err != nil {
			s.failure(w, r, err)
			return
		}
		cookie.Value = value
		http.SetCookie(w, cookie)
		w.WriteHeader(204)
		return
	case "/portal/logout":
		if session != "" {
			if err := s.store.LogoutPortal(r.Context(), session); err != nil {
				s.failure(w, r, err)
				return
			}
		}
		cookie.MaxAge = -1
		http.SetCookie(w, cookie)
		w.WriteHeader(204)
		return
	}
	if session == "" {
		unauthorized()
		return
	}
	c.EnvironmentID = r.PathValue("environmentId")
	user, err := s.store.PortalSession(r.Context(), session, c.EnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		if c.EnvironmentID != "" {
			s.failure(w, r, store.ErrForbidden)
		} else {
			unauthorized()
		}
		return
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	c.Tenant, c.Project, c.Actor = user.Tenant, user.Project, "portal:"+user.ID
	if r.Method == "GET" {
		s.sendOrders(w, r, c, user.ID, &user)
		return
	}
	switch r.PathValue("action") {
	case "start", "stop", "restart":
		c.Action = strings.ToUpper(r.PathValue("action")) + "_ENVIRONMENT"
	default:
		s.failure(w, r, store.ErrForbidden)
		return
	}
	if c.Key == "" || len(c.Key) > 128 || r.ContentLength != 0 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	c.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(c.Actor+":"+c.Action+":"+c.EnvironmentID)))
	c.AllowOperate = true
	accepted, err := s.store.Submit(r.Context(), c)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 202, accepted)
}
