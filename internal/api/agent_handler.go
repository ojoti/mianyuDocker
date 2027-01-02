package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/scheduler"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) logQueue() scheduler.LogRequests {
	return scheduler.LogRequests{DB: s.store, Seal: s.sealTool, Open: s.openTool}
}

func (s *Server) authorizeNode(w http.ResponseWriter, r *http.Request, node string) bool {
	token, err := auth.BearerToken(r.Header.Get("Authorization"))
	valid := false
	if err == nil && node != "" {
		if node == s.cfg.AgentID {
			valid = auth.SecureEqual(token, s.cfg.AgentToken)
		} else if strings.HasPrefix(token, "node_") {
			valid, err = s.store.FleetAuthenticated(r.Context(), node, token)
			if err != nil {
				s.failure(w, r, err)
				return false
			}
		}
	}
	if !valid {
		writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "invalid agent credential", false)
	}
	return valid
}

func (s *Server) agents() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/v1/agents/register", func(w http.ResponseWriter, r *http.Request) {
		var reg model.NodeRegistration
		err := readJSON(w, r, &reg)
		if !s.authorizeNode(w, r, reg.ID) {
			return
		}
		if err != nil || reg.Name == "" || len(reg.Name) > 128 || len(reg.DockerVersion) > 128 || len(reg.AdvertiseAddress) > 255 {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		if err := s.store.RegisterNode(r.Context(), reg); err != nil {
			s.failure(w, r, err)
			return
		}
		w.WriteHeader(204)
	})
	for _, path := range []string{"heartbeat", "targets", "samples", "cleanup", "tasks/lease", "tasks/{task}/progress", "tasks/{task}/result"} {
		mux.HandleFunc("POST /internal/v1/agents/{node}/"+path, func(w http.ResponseWriter, r *http.Request) {
			node, id := r.PathValue("node"), r.PathValue("task")
			if !s.authorizeNode(w, r, node) {
				return
			}
			var err error
			switch path {
			case "heartbeat":
				err = s.store.HeartbeatNode(r.Context(), node, "ONLINE")
			case "cleanup":
				var ids []string
				if readJSON(w, r, &ids) != nil || len(ids) < 1 || len(ids) > 200 {
					err = store.ErrInvalid
					break
				}
				var targets []model.CleanupTarget
				targets, err = s.store.CleanupTargets(r.Context(), node, ids, time.Now().Add(-s.cfg.NodeOfflineAfter))
				if err == nil {
					sendJSON(w, 200, targets)
					return
				}
			case "targets":
				var targets []model.FleetTarget
				targets, err = s.store.FleetTargets(r.Context(), node, time.Now().Add(-s.cfg.NodeOfflineAfter))
				if err == nil {
					sendJSON(w, 200, targets)
					return
				}
			case "samples":
				var samples []model.FleetSample
				if readJSON(w, r, &samples) != nil {
					err = store.ErrInvalid
				} else {
					err = s.store.RecordFleet(r.Context(), node, samples, s.cfg.AllowPublicPorts)
				}
			case "tasks/lease":
				var task *model.AgentTask
				lane := r.URL.Query().Get("lane")
				switch lane {
				case "logs":
					task, err = s.logQueue().Lease(r.Context(), node)
				case "work", "", "tools-first":
					if lane == "tools-first" {
						task, err = s.leaseTool(r.Context(), node)
					}
					if err == nil && task == nil {
						task, err = s.store.LeaseTask(r.Context(), node, time.Now().Add(-s.cfg.NodeOfflineAfter))
					}
					// The unqualified endpoint remains compatible with v1.4 agents.
					if err == nil && task == nil && lane == "" {
						task, err = s.logQueue().Lease(r.Context(), node)
					}
					if err == nil && task == nil && lane != "tools-first" {
						task, err = s.leaseTool(r.Context(), node)
					}
				default:
					err = store.ErrInvalid
				}
				if err == nil && task != nil {
					sendJSON(w, 200, task)
					return
				}
			case "tasks/{task}/progress":
				var p model.TaskProgress
				if readJSON(w, r, &p) != nil {
					s.failure(w, r, store.ErrInvalid)
					return
				}
				err = s.store.ReportTask(r.Context(), node, id, p.LeaseToken, &p, nil)
			case "tasks/{task}/result":
				var result model.TaskResult
				if readJSON(w, r, &result) != nil {
					s.failure(w, r, store.ErrInvalid)
					return
				}
				if strings.HasPrefix(id, "log_") {
					err = s.logQueue().Reply(r.Context(), node, id, result)
				} else if strings.HasPrefix(id, "tool_") {
					err = s.reportTool(r.Context(), node, id, result)
				} else {
					err = s.store.ReportTask(r.Context(), node, id, result.LeaseToken, nil, &result)
				}
			}
			if err != nil {
				s.failure(w, r, err)
				return
			}
			w.WriteHeader(204)
		})
	}
	return mux
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	e := s.environment(w, r, "environment:logs")
	if e == nil {
		return
	}
	if e.Status.NodeID == "" || (e.Status.Phase != "RUNNING" && e.Status.Phase != "STOPPED" && e.Status.Phase != "FAILED") {
		s.failure(w, r, store.ErrConflict)
		return
	}
	limit := 200
	var since time.Time
	var err error
	if v := r.URL.Query().Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
	}
	if err != nil || limit < 1 || limit > 1000 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	if v := r.URL.Query().Get("since"); v != "" {
		since, err = time.Parse(time.RFC3339Nano, v)
		if err != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	result, err := s.logQueue().Read(ctx, e.Status.NodeID, e.ID, limit, since)
	if err != nil || !result.Success {
		writeError(w, r, 503, CodeRuntimeUnavailable, "logs temporarily unavailable", true)
		return
	}
	if result.Logs == nil {
		result.Logs = []string{}
	}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, 200, map[string]any{"items": result.Logs})
}
