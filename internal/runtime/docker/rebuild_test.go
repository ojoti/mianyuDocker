package docker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/model"
)

func TestRecoverableRebuild(t *testing.T) {
	for _, tc := range []struct {
		name, target, active string
		rollback             bool
	}{
		{"healthy", "RUNNING", "new", false},
		{"unhealthy", "RUNNING", "old", true},
		{"pull-failed", "RUNNING", "old", true},
		{"stopped", "STOPPED", "old", true},
		{"resume-parked", "RUNNING", "new", false},
		{"resume-created", "RUNNING", "old", true},
		{"already-complete", "RUNNING", "new", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "env_demo"
			const mainName = "mianyu-env-demo"
			const backupName = mainName + "-previous"
			names := map[string]string{"old": mainName}
			running := map[string]bool{"old": tc.target == "RUNNING"}
			switch tc.name {
			case "resume-parked", "resume-created":
				names["old"], running["old"] = backupName, false
				if tc.name == "resume-created" {
					names["new"], running["new"] = mainName, true
				}
			case "already-complete":
				delete(names, "old")
				names["new"], running["new"] = mainName, true
			}
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := strings.TrimPrefix(r.URL.Path, "/v1.44")
				switch path {
				case "/images/nginx:alpine/json":
					if tc.name == "pull-failed" {
						http.Error(w, "pull failed", 500)
					} else {
						fmt.Fprint(w, `{}`)
					}
					return
				case "/networks/" + mainName:
					fmt.Fprintf(w, `{"Id":"network","Labels":{"com.mianyu.managed":"true","com.mianyu.environment.id":%q}}`, id)
					return
				case "/containers/create":
					if names["old"] != backupName || running["old"] {
						t.Error("original not parked before creating candidate")
					}
					names["new"] = mainName
					fmt.Fprint(w, `{"Id":"new"}`)
					return
				}
				key, action, _ := strings.Cut(strings.TrimPrefix(path, "/containers/"), "/")
				for cid, name := range names {
					if key != name && key != cid {
						continue
					}
					switch action {
					case "json":
						var cur containerInspect
						cur.ID = cid
						cur.Config.Labels = map[string]string{"com.mianyu.managed": "true", "com.mianyu.environment.id": id,
							revisionLabel: map[string]string{"old": "1", "new": "3"}[cid]}
						cur.State.Running = running[cid]
						if cid == "new" && tc.rollback {
							cur.State.Health = &struct {
								Status string `json:"Status"`
							}{Status: "unhealthy"}
						}
						_ = json.NewEncoder(w).Encode(cur)
						return
					case "rename":
						names[cid] = r.URL.Query().Get("name")
					case "stop":
						running[cid] = false
					case "start":
						running[cid] = true
					case "":
						if r.Method != "DELETE" {
							t.Error("unexpected method", r.Method)
						}
						delete(names, cid)
					default:
						t.Error("unexpected action", action)
					}
					w.WriteHeader(204)
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			client, err := New(server.URL, "localhost", false)
			if err != nil {
				t.Fatal(err)
			}
			spec := model.EnvironmentSpec{ResolvedImage: "nginx:alpine", PullPolicy: "IF_NOT_PRESENT"}
			task := model.AgentTask{EnvironmentID: id, Revision: 3, DesiredState: tc.target, Spec: spec, PreviousSpec: &spec}
			_, restored, err := client.Rebuild(t.Context(), task)
			mu.Lock()
			defer mu.Unlock()
			if restored != tc.rollback || (err != nil) != tc.rollback || len(names) != 1 || names[tc.active] != mainName ||
				running[tc.active] != (tc.target == "RUNNING") {
				t.Fatalf("rebuild: names=%v running=%v rollback=%v err=%v", names, running, restored, err)
			}
		})
	}
}
