package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) mountCommerce(api, mux *http.ServeMux) {
	const project = "/api/v1/projects/{projectId}"
	api.HandleFunc("GET "+project+"/products", s.listPublicProducts)
	api.HandleFunc("GET "+project+"/orders", s.commerceOrders)
	api.HandleFunc("POST "+project+"/orders", s.commerceOrders)
	api.HandleFunc("GET "+project+"/orders/{orderId}", s.commerceOrders)
	api.HandleFunc("POST "+project+"/orders/{orderId}/renew", s.commerceOrders)
	api.HandleFunc("POST "+project+"/orders/{orderId}/adjust", s.adjustOrder)
	api.HandleFunc("POST "+project+"/orders/batch-renew", s.batchRenew)
	api.HandleFunc("GET /api/v1/environments/{environmentId}/usage", s.hourlyUsage)
	for _, pattern := range []string{"GET /api/v1/admin/partners", "POST /api/v1/admin/partners",
		"PUT /api/v1/admin/partners/{partner}", "POST /api/v1/admin/partners/{partner}/rotate"} {
		api.HandleFunc(pattern, s.partners)
	}
	for _, pattern := range []string{"GET " + project + "/customers", "POST " + project + "/customers",
		"GET " + project + "/customers/{id}", "PUT " + project + "/customers/{id}", "DELETE " + project + "/customers/{id}"} {
		api.HandleFunc(pattern, s.partnerCustomers)
	}
	api.HandleFunc("POST "+project+"/sso", s.commerceSSO)
	for _, kind := range []string{"products", "customers"} {
		base := "/api/v1/admin/" + kind
		for _, pattern := range []string{"GET " + base, "POST " + base, "GET " + base + "/{id}", "PUT " + base + "/{id}", "DELETE " + base + "/{id}"} {
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { s.commerceCatalog(w, r, kind) })
		}
	}
	s.mountPortal(mux)
}

func (s *Server) commerceCommand(r *http.Request, a auth.Claims) store.Command {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return store.Command{Tenant: a.TenantID, Project: a.ProjectID, Actor: a.Subject, RequestID: requestIDFromContext(r.Context()), SourceIP: ip,
		Method: r.Method, Path: r.URL.Path, Key: strings.TrimSpace(r.Header.Get("Idempotency-Key")),
		AgentID: s.cfg.AgentID, OfflineAfter: s.cfg.NodeOfflineAfter, AllowPublicPorts: s.cfg.AllowPublicPorts}
}

func (s *Server) listPublicProducts(w http.ResponseWriter, r *http.Request) {
	a, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	items, err := s.store.Products(r.Context(), s.commerceCommand(r, a), "", false)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items})
}

func catalogResult[T any](w http.ResponseWriter, id string, items []T, err error) error {
	if err != nil {
		return err
	}
	if id != "" {
		if len(items) == 0 {
			return pgx.ErrNoRows
		}
		sendJSON(w, 200, items[0])
	} else {
		sendJSON(w, 200, map[string]any{"items": items})
	}
	return nil
}

func (s *Server) commerceCatalog(w http.ResponseWriter, r *http.Request, kind string) {
	a, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	s.serveCatalog(w, r, kind, a)
}

func (s *Server) serveCatalog(w http.ResponseWriter, r *http.Request, kind string, a auth.Claims) {
	c := s.commerceCommand(r, a)
	id := r.PathValue("id")
	if id != "" && !model.CommerceID(id) {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	var err error
	if r.Method == "GET" {
		if kind == "products" {
			items, e := s.store.Products(r.Context(), c, id, true)
			err = catalogResult(w, id, items, e)
		} else {
			items, e := s.store.Customers(r.Context(), c, id)
			err = catalogResult(w, id, items, e)
		}
		if err != nil {
			s.failure(w, r, err)
		}
		return
	}
	var result any
	if kind == "products" {
		p := model.Product{ProductID: id, Enabled: true}
		if r.Method != "DELETE" && (readJSON(w, r, &p) != nil || (id != "" && p.ProductID != id)) {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		err = s.store.ChangeProduct(r.Context(), c, p)
		result = p
	} else {
		u := model.Customer{UserID: id, Enabled: true}
		if r.Method != "DELETE" && (readJSON(w, r, &u) != nil || (id != "" && u.UserID != id)) {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		err = s.store.ChangeCustomer(r.Context(), c, u)
		result = u
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	switch r.Method {
	case "DELETE":
		w.WriteHeader(204)
	case "POST":
		sendJSON(w, 201, result)
	default:
		sendJSON(w, 200, result)
	}
}

func (s *Server) sendOrders(w http.ResponseWriter, r *http.Request, c store.Command, user string, portal *store.PortalUser) {
	orderID := r.PathValue("orderId")
	q := r.URL.Query()
	limit := 50
	if q.Has("limit") {
		limit, _ = strconv.Atoi(q.Get("limit"))
	}
	if q.Get("sort") != "" && q.Get("sort") != "latest" {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	filter := store.OrderFilter{Query: strings.TrimSpace(q.Get("q")), State: q.Get("state"), Newest: q.Get("sort") == "latest", LiveOnly: portal != nil}
	items, next, err := s.store.Orders(r.Context(), c, user, orderID, q.Get("cursor"), limit, filter)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	if orderID != "" {
		sendJSON(w, 200, items[0])
		return
	}
	response := map[string]any{"items": items, "nextCursor": next}
	if portal != nil {
		for i := range items {
			items[i].NodeID = ""
		}
		response["customer"] = portal
		used, err := s.store.CustomerUsage(r.Context(), *portal)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		response["used"] = used
	}
	sendJSON(w, 200, response)
}

func (s *Server) batchRenew(w http.ResponseWriter, r *http.Request) {
	a, ok := requireScope(w, r, "commerce:write")
	if !ok {
		return
	}
	var body struct {
		OrderIDs []string `json:"orderIds"`
		Days     int      `json:"days"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if readJSON(w, r, &body) != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	result, err := s.store.RenewBatch(r.Context(), s.commerceCommand(r, a), body.OrderIDs, body.Days)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"expiries": result})
}

func (s *Server) adjustOrder(w http.ResponseWriter, r *http.Request) {
	a, ok := requireScope(w, r, "commerce:write")
	if !ok {
		return
	}
	var change store.OrderChange
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if readJSON(w, r, &change) != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	result, err := s.store.AdjustOrder(r.Context(), s.commerceCommand(r, a), r.PathValue("orderId"), change)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	if result.OperationID != "" {
		w.Header().Set("Operation-Location", "/api/v1/operations/"+result.OperationID)
		sendJSON(w, 202, result)
		return
	}
	sendJSON(w, 200, result)
}

func (s *Server) hourlyUsage(w http.ResponseWriter, r *http.Request) {
	e := s.environment(w, r, "environment:read")
	if e == nil {
		return
	}
	limit := 24
	if r.URL.Query().Has("limit") {
		limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	}
	items, err := s.store.HourlyUsage(r.Context(), e.TenantID, e.ProjectID, e.ID, limit)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) commerceOrders(w http.ResponseWriter, r *http.Request) {
	a, ok := requireScope(w, r, "commerce:write")
	if !ok {
		return
	}
	c := s.commerceCommand(r, a)
	if r.Method == "GET" {
		s.sendOrders(w, r, c, r.URL.Query().Get("userId"), nil)
		return
	}
	if c.Key == "" || len(c.Key) > 128 {
		writeError(w, r, 400, CodeValidationError, "Idempotency-Key required (1-128 characters)", false)
		return
	}
	if id := r.PathValue("orderId"); id != "" {
		var body struct {
			Days int `json:"days"`
		}
		if readJSON(w, r, &body) != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		expiry, err := s.store.RenewOrder(r.Context(), c, id, body.Days)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, map[string]any{"orderId": id, "expiresAt": expiry})
		return
	}
	c.Order = &store.OrderInput{}
	if readJSON(w, r, c.Order) != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	data, _ := json.Marshal(c.Order)
	c.Hash = fmt.Sprintf("%x", sha256.Sum256(data))
	c.Action = "CREATE_ENVIRONMENT"
	c.AllowWrite = true
	accepted, err := s.store.Submit(r.Context(), c)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	w.Header().Set("Location", c.Path+"/"+c.Order.OrderID)
	w.Header().Set("Operation-Location", "/api/v1/operations/"+accepted.OperationID)
	sendJSON(w, 202, struct {
		store.Accepted
		OrderID string `json:"orderId"`
	}{accepted, c.Order.OrderID})
}

func (s *Server) commerceSSO(w http.ResponseWriter, r *http.Request) {
	a, ok := requireScope(w, r, "commerce:write")
	if !ok {
		return
	}
	var body struct {
		UserID string `json:"userId"`
	}
	if readJSON(w, r, &body) != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	ticket, expiry, err := s.store.IssueTicket(r.Context(), s.commerceCommand(r, a), body.UserID)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, 200, map[string]any{"url": strings.TrimRight(s.cfg.PublicBaseURL, "/") + "/portal/#ticket=" + ticket, "expiresAt": expiry})
}
