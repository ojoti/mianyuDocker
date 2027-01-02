package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

func coldRestoreFixture(t *testing.T, client *Client, id string) (model.AgentTask, []byte) {
	t.Helper()
	var buf bytes.Buffer
	raw := sourceArchive(t, "work/file", tar.TypeReg)
	if err := filterArchive(bytes.NewReader(raw), &buf, "/work", "101:101"); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	q := model.ToolRequest{
		Kind: "RESTORE", NodeID: "node", EnvironmentID: id,
		SourceEnvironmentID: identity.New("env"), BackupID: identity.New("bak"), Digest: hex.EncodeToString(sum[:]),
	}
	client.archiveDir = t.TempDir()
	source := filepath.Join(client.archiveDir, q.SourceEnvironmentID)
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, q.BackupID+".tar"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return model.AgentTask{
		NodeID: q.NodeID, EnvironmentID: id, Revision: 1, InitialRestore: &q,
		Spec: model.EnvironmentSpec{
			ResolvedImage: "alpine:3.22", Command: []string{"sleep", "120"}, VolumePath: "/work",
			RunAs: "101:101", ReadOnlyRootFilesystem: true,
		},
	}, buf.Bytes()
}

func TestRestoreAndStart(t *testing.T) {
	for _, tc := range []struct {
		name, status         string
		restore, start, fail bool
	}{
		{"new", "", true, true, false},
		{"retry-created", "created", true, true, false},
		{"retry-running", "running", false, false, false},
		{"retry-exited", "exited", false, true, false},
		{"unconfirmed-exit", "exited", false, false, true},
		{"wrong-revision", "exited", false, false, true},
		{"foreign-container", "exited", false, false, true},
		{"orphan-volume", "", false, false, true},
		{"concurrent-volume", "", false, false, true},
		{"bad-checksum", "", false, false, true},
		{"wrong-volume", "", false, false, true},
		{"unsafe-workspace", "", false, false, true},
		{"same-environment", "", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := New("http://docker", "localhost", false)
			if err != nil {
				t.Fatal(err)
			}
			task, archive := coldRestoreFixture(t, client, "env_target")
			if tc.name == "bad-checksum" {
				task.InitialRestore.Digest = strings.Repeat("0", 64)
			}
			if tc.name == "same-environment" {
				task.InitialRestore.SourceEnvironmentID = task.EnvironmentID
			}
			raw := sourceArchive(t, "work/file", tar.TypeReg)
			if tc.name == "unsafe-workspace" {
				raw = sourceArchive(t, "work/link", tar.TypeSymlink)
			}
			const labels = `{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_target","com.mianyu.environment.revision":"1"}`
			var mu sync.Mutex
			status := tc.status
			volumeCreated := status != "" || tc.name == "orphan-volume"
			var restored, started bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if tc.name == "same-environment" {
					t.Error("invalid task reached Docker")
				}
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1.44") {
				case "GET /networks/mianyu-env-target":
					fmt.Fprintf(w, `{"Id":"network","Labels":%s}`, labels)
				case "GET /volumes/mianyu-env-target-data":
					if !volumeCreated {
						http.NotFound(w, r)
						return
					}
					fmt.Fprintf(w, `{"Name":"mianyu-env-target-data","Driver":"local","Labels":%s}`, labels)
				case "POST /volumes/create":
					if volumeCreated {
						t.Error("unexpected volume creation")
					}
					volumeCreated = true
					if tc.name == "concurrent-volume" {
						fmt.Fprintf(w, `{"Labels":%s}`, labels)
						return
					}
					var req struct{ Labels map[string]string }
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !owns(req.Labels, task.EnvironmentID) {
						t.Error("invalid volume request", err)
					}
					_ = json.NewEncoder(w).Encode(req)
				case "POST /containers/create":
					if status != "" || r.URL.Query().Get("name") != "mianyu-env-target" || tc.name == "orphan-volume" || tc.name == "concurrent-volume" {
						t.Error("unexpected create")
					}
					status = "created"
					fmt.Fprint(w, `{"Id":"target"}`)
				case "GET /containers/mianyu-env-target/json", "GET /containers/target/json":
					if status == "" {
						http.NotFound(w, r)
						return
					}
					volume := "mianyu-env-target-data"
					if tc.name == "wrong-volume" {
						volume = "other"
					}
					current := labels
					start := "0001-01-01T00:00:00Z"
					if status != "created" && tc.name != "unconfirmed-exit" {
						start = "2026-01-01T01:23:45Z"
					}
					switch tc.name {
					case "wrong-revision":
						current = strings.Replace(current, `"1"`, `"2"`, 1)
					case "foreign-container":
						current = strings.Replace(current, "env_target", "env_other", 1)
					}
					fmt.Fprintf(w, `{"Id":"target","Config":{"Labels":%s},"State":{"Status":%q,"Running":%t,"StartedAt":%q},
						"Mounts":[{"Name":%q,"Type":"volume","Destination":"/work"}]}`, current, status, status == "running", start, volume)
				case "GET /containers/target/archive", "PUT /containers/target/archive":
					if status != "created" || r.URL.Query().Get("path") != "/work" {
						t.Error("archive accessed outside unstarted workspace")
					}
					if r.Method == "GET" {
						w.Write(raw)
						return
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(body, archive) || restored || r.URL.Query().Get("copyUIDGID") != "true" {
						t.Error("invalid restore", err)
					}
					restored = true
				case "POST /containers/target/start":
					if (!restored && tc.name != "retry-exited") || started {
						t.Error("unexpected start")
					}
					started, status = true, "running"
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected API %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client.baseURL = server.URL
			_, err = client.RestoreAndStart(t.Context(), task)
			mu.Lock()
			defer mu.Unlock()
			if (err != nil) != tc.fail || restored != tc.restore || started != tc.start {
				t.Fatalf("restore=%v start=%v err=%v", restored, started, err)
			}
		})
	}
}

func TestDockerColdRestore(t *testing.T) {
	if os.Getenv("MIANYU_TEST_DOCKER") != "1" {
		t.Skip("set MIANYU_TEST_DOCKER=1 on a dedicated Linux Docker host")
	}
	client, err := New("unix:///var/run/docker.sock", "localhost", false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	if _, err = client.Version(ctx); err != nil {
		t.Fatal(err)
	}
	id := identity.New("env")
	task, _ := coldRestoreFixture(t, client, id)
	task.Spec.Resources.Limits = model.ResourceValues{CPUMilli: 500, MemoryMiB: 64, PIDs: 64}
	if err = client.PullImage(ctx, task.Spec.ResolvedImage, "IF_NOT_PRESENT"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := client.Delete(cleanup, id); err != nil {
			t.Error(err)
		}
		err := client.checkDataVolume(cleanup, id, 0)
		if err == nil {
			err = client.doJSON(cleanup, "DELETE", "/volumes/"+dataVolumeName(id), nil, nil)
		}
		if err != nil && !isNotFound(err) {
			t.Error(err)
		}
	})
	if _, err = client.RestoreAndStart(ctx, task); err != nil {
		t.Fatal(err)
	}
	task.Tool = &model.ToolRequest{Kind: "READ", NodeID: task.NodeID, EnvironmentID: id, Path: "file"}
	got, err := client.RunTool(ctx, task)
	if err != nil || string(got.Data) != "data" {
		t.Fatalf("unexpected file in restored workspace: %+v err=%v", got, err)
	}
}

func TestVerifyBackup(t *testing.T) {
	for _, tc := range []struct {
		name         string
		remote, fail bool
	}{
		{"local", false, false},
		{"missing", false, true},
		{"bad-digest", false, true},
		{"empty-digest", false, true},
		{"invalid-content", false, true},
		{"remote", true, false},
		{"unavailable", true, true},
		{"corrupt", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("verification must not contact Docker")
				http.NotFound(w, r)
			}))
			defer server.Close()
			client, err := New(server.URL, "", false)
			if err != nil {
				t.Fatal(err)
			}
			seed, archive := coldRestoreFixture(t, client, "env_target")
			q := *seed.InitialRestore
			q.Kind, q.Remote = "VERIFY_BACKUP", tc.remote
			q.EnvironmentID, q.SourceEnvironmentID = q.SourceEnvironmentID, ""
			file := client.backupFile(q)
			switch tc.name {
			case "bad-digest":
				q.Digest = strings.Repeat("0", 64)
			case "empty-digest":
				q.Digest = ""
				if err := q.Validate(); err != nil {
					t.Fatal("API request must allow catalog-supplied digest:", err)
				}
			case "invalid-content":
				archive = sourceArchive(t, "work/link", tar.TypeSymlink)
				sum := sha256.Sum256(archive)
				q.Digest = hex.EncodeToString(sum[:])
				if err := os.WriteFile(file, archive, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.remote || tc.name == "missing" {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
			var fetched bool
			client.transfer = func(_ context.Context, request model.ToolRequest, op, filename string, out io.Writer) error {
				if !tc.remote || op != "download" || filename != "" || request.BackupID != q.BackupID || request.ArchiveEnvironment() != q.EnvironmentID {
					t.Fatal("unexpected storage operation")
				}
				fetched = true
				if tc.name == "unavailable" {
					return errors.New("storage unavailable")
				}
				if tc.name == "corrupt" {
					archive[512] ^= 1
				}
				_, err := out.Write(archive)
				return err
			}
			result, err := client.RunTool(t.Context(), model.AgentTask{Tool: &q, NodeID: q.NodeID, EnvironmentID: q.EnvironmentID})
			if fetched != tc.remote || (err != nil) != tc.fail {
				t.Fatalf("fetched=%v err=%v", fetched, err)
			}
			if err == nil && (result.BackupID != q.BackupID || result.Size != int64(len(archive)) || result.Digest != q.Digest) {
				t.Fatalf("unexpected result: %+v", result)
			}
			if tc.remote || tc.name == "missing" {
				files, err := os.ReadDir(filepath.Dir(file))
				if err != nil || len(files) != 0 {
					t.Fatal("temporary files remain", files, err)
				}
			} else if current, err := os.ReadFile(file); err != nil || !bytes.Equal(current, archive) {
				t.Fatal("local archive changed", err)
			}
		})
	}
}
