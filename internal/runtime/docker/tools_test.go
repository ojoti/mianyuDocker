package docker

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/model"
)

func TestToolContainerSpec(t *testing.T) {
	spec := model.EnvironmentSpec{
		CreateEnvironmentRequest: model.CreateEnvironmentRequest{Ports: []model.Port{{Name: "web", ContainerPort: 8080, Protocol: "TCP", Exposure: "PROJECT"}}},
		ResolvedImage:            "registry.test:5000/project/web:1.0", VolumePath: "/work", RunAs: "1000:1000",
		HostPorts: map[string]int{"web": 12080}, EntryPoint: []string{"/app/start"},
	}
	request, err := buildCreateRequest("env_test", 1, "testnet", spec, false)
	if err != nil {
		t.Fatal(err)
	}
	host := request["HostConfig"].(map[string]any)
	mount := host["Mounts"].([]map[string]string)[0]
	binding := host["PortBindings"].(map[string][]map[string]string)["8080/tcp"][0]
	if mount["Source"] != "mianyu-env-test-data" || mount["Target"] != "/work" || mount["Type"] != "volume" ||
		request["User"] != "1000:1000" || request["Entrypoint"].([]string)[0] != "/app/start" ||
		binding["HostIp"] != "127.0.0.1" || binding["HostPort"] != "12080" {
		t.Fatal("container configuration not applied")
	}
	for _, dir := range []string{"/", "relative", "/etc", "/proc/self", "/x/../tmp", "/work//dir", "/sys", "/a:b"} {
		if volumePathValid(dir) {
			t.Fatal("invalid mount", dir)
		}
	}
	for _, user := range []string{"root", "0:100", "100:0", "-1:1", "101:101:101"} {
		if _, err := runAs(model.EnvironmentSpec{RunAs: user}); err == nil {
			t.Fatal("invalid user", user)
		}
	}
	spec.HostPorts["web"] = 80
	if _, err = buildCreateRequest("env_test", 1, "testnet", spec, false); err == nil {
		t.Fatal("privileged host port accepted")
	}
}

func TestToolZIP(t *testing.T) {
	for _, tt := range []struct {
		name  string
		mode  os.FileMode
		size  int
		valid bool
	}{
		{"dir/ok.txt", 0600, 8, true}, {"../bad", 0600, 1, false}, {"/bad", 0600, 1, false},
		{"link", os.ModeSymlink | 0777, 1, false}, {"large", 0600, model.ToolFileLimit + 1, false},
	} {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		h := zip.FileHeader{Name: tt.name, Method: zip.Deflate}
		h.SetMode(tt.mode)
		f, err := w.CreateHeader(&h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(make([]byte, tt.size)); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		entries, err := unpack(b.Bytes(), "dest")
		if (err == nil) != tt.valid || (tt.valid && entries[0].Path != "dest/"+tt.name) {
			t.Fatalf("unpack %s: %v", tt.name, err)
		}
	}
}

func sourceArchive(t *testing.T, name string, kind byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := w.WriteHeader(&tar.Header{Name: "work/", Typeflag: tar.TypeDir, Mode: 0755}); err != nil {
		t.Fatal(err)
	}
	h := tar.Header{Name: name, Typeflag: kind, Mode: 04755, Uid: 0, Gid: 0}
	if kind == tar.TypeReg {
		h.Size = 4
	} else {
		h.Linkname = "target"
	}
	if err := w.WriteHeader(&h); err != nil {
		t.Fatal(err)
	}
	if kind == tar.TypeReg {
		if _, err := w.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestToolBackup(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind byte
	}{
		{"work/../secret", tar.TypeReg}, {"other/file", tar.TypeReg}, {"work/link", tar.TypeSymlink}, {"work/link", tar.TypeLink},
	} {
		if filterArchive(bytes.NewReader(sourceArchive(t, tt.name, tt.kind)), io.Discard, "/work", "101:101") == nil {
			t.Fatal("accepted invalid archive", tt)
		}
	}
	raw := sourceArchive(t, "work/file", tar.TypeReg)
	var filtered bytes.Buffer
	if err := filterArchive(bytes.NewReader(raw), &filtered, "/work", "101:102"); err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(bytes.NewReader(filtered.Bytes()))
	entry, err := r.Next()
	if err != nil || entry.Uid != 101 || entry.Gid != 102 || entry.Mode != 0755 || entry.Name != "file" {
		t.Fatal("unexpected backup header", entry, err)
	}
	local := filepath.Join(t.TempDir(), "backup.tar")
	if err = os.WriteFile(local, filtered.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") != "/work" {
			t.Error("wrong workspace")
		}
		if r.Method == "GET" {
			w.Write(raw)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(data, filtered.Bytes()) || r.Method != "PUT" || r.URL.Query().Get("copyUIDGID") != "true" {
			t.Error("wrong restore archive", err)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "", false)
	if err != nil {
		t.Fatal(err)
	}
	q := model.ToolRequest{Digest: strings.Repeat("0", 64)}
	const endpoint = "/containers/one/archive?path=/work"
	if _, err = client.restore(t.Context(), endpoint, local, "/work", "101:102", q); err == nil {
		t.Fatal("incorrect digest accepted")
	}
	digest := sha256.Sum256(filtered.Bytes())
	q.Digest = hex.EncodeToString(digest[:])
	if _, err = client.restore(t.Context(), endpoint, local, "/work", "101:102", q); err != nil {
		t.Fatal(err)
	}
}

func TestToolColdBackupEvidence(t *testing.T) {
	const stopped = `{"Status":"exited","Running":false,"StartedAt":"2026-01-01T00:00:00Z"}`
	const running = `{"Status":"running","Running":true,"StartedAt":"2026-01-01T00:00:00Z"}`
	const unknown = `{"Status":"exited","Running":false}`
	const labels = `{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_test"}`
	raw := sourceArchive(t, "work/file", tar.TypeReg)
	for _, tc := range []struct {
		name, before, after, afterID string
		cold                         bool
	}{
		{"stable", stopped, stopped, "one", true},
		{"running-before", running, stopped, "one", false},
		{"running-after", stopped, running, "one", false},
		{"restarted-and-stopped", stopped, strings.Replace(stopped, "00Z", "01Z", 1), "one", false},
		{"missing-start-history", unknown, unknown, "one", false},
		{"unknown-state", stopped, strings.Replace(stopped, "exited", "dead", 1), "one", false},
		{"replaced", stopped, stopped, "two", false},
		{"missing-after", stopped, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var archived atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1.44") {
				case "GET /containers/mianyu-env-test/json":
					id, state := "one", tc.before
					if archived.Load() {
						id, state = tc.afterID, tc.after
						if id == "" {
							http.NotFound(w, r)
							return
						}
					}
					fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":%s},"State":%s,
						"Mounts":[{"Name":"mianyu-env-test-data","Type":"volume","Destination":"/work"}]}`, id, labels, state)
				case "GET /volumes/mianyu-env-test-data":
					fmt.Fprintf(w, `{"Name":"mianyu-env-test-data","Driver":"local","Labels":%s}`, labels)
				case "GET /containers/one/archive":
					archived.Store(true)
					w.Write(raw)
				default:
					t.Errorf("unexpected Docker API: %s", r.URL.Path)
				}
			}))
			defer server.Close()
			c, err := New(server.URL, "", false)
			if err != nil {
				t.Fatal(err)
			}
			c.archiveDir = t.TempDir()
			q := model.ToolRequest{Kind: "BACKUP", EnvironmentID: "env_test", NodeID: "node", BackupID: "bak_" + strings.Repeat("a", 32)}
			result, err := c.RunTool(t.Context(), model.AgentTask{NodeID: q.NodeID, EnvironmentID: q.EnvironmentID,
				Tool: &q, Spec: model.EnvironmentSpec{VolumePath: "/work"}})
			if err != nil || result == nil || result.Cold != tc.cold || result.BackupID != q.BackupID || result.Digest == "" {
				t.Fatalf("want cold=%t; got %+v, %v", tc.cold, result, err)
			}
		})
	}
}

func TestToolExec(t *testing.T) {
	t.Setenv("MIANYU_TERMINAL_ENABLED", "false")
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1.44") {
		case "/containers/mianyu-env-test/json":
			fmt.Fprint(w, `{"Id":"one","Config":{"Labels":{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_test"}},"State":{"Running":true}}`)
		case "/containers/one/exec":
			var input struct {
				User, WorkingDir string
				Privileged       bool
				Cmd              []string
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.User != "101:101" || input.WorkingDir != "/tmp" || input.Privileged ||
				!strings.Contains(strings.Join(input.Cmd, " "), "READ") {
				t.Errorf("unexpected exec arguments: %+v", input)
			}
			fmt.Fprint(w, `{"Id":"exec1"}`)
		case "/exec/exec1/start":
			var header [8]byte
			header[0] = 1
			binary.BigEndian.PutUint32(header[4:], 4)
			w.Write(header[:])
			w.Write([]byte{0, 1, 2, 255})
		case "/exec/exec1/json":
			fmt.Fprint(w, `{"Running":false,"ContainerID":"one","ExitCode":0}`)
		default:
			t.Errorf("unexpected exec API: %s", r.URL.Path)
		}
	}))
	defer stub.Close()
	client, err := New(stub.URL, "", false)
	if err != nil {
		t.Fatal(err)
	}
	task := model.AgentTask{NodeID: "n", EnvironmentID: "env_test", Tool: &model.ToolRequest{NodeID: "n", EnvironmentID: "env_test", Kind: "READ", Path: "a/b"}}
	result, err := client.RunTool(t.Context(), task)
	if err != nil || !bytes.Equal(result.Data, []byte{0, 1, 2, 255}) {
		t.Fatal("binary response changed", err)
	}
	task.Tool.Kind, task.Tool.Path, task.Tool.Command = "TERMINAL", "", "true"
	if _, err = client.RunTool(t.Context(), task); err != ErrTerminalDisabled {
		t.Fatal("terminal should be disabled", err)
	}
}

func TestToolRegistry(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("user:example-test-pass"))
	file := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"auths":{"registry.test:5000":{"auth":%q}}}`, key)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MIANYU_REGISTRY_CONFIG", file)
	for _, image := range []string{"registry.test:5000/a:latest", "registry.test/a:latest", "nginx", "other.test/a"} {
		headers, err := registryHeaders(image)
		if err != nil || (headers["X-Registry-Auth"] != "") != strings.HasPrefix(image, "registry.test:5000/") {
			t.Fatalf("unexpected auth for %s: %v", image, err)
		}
	}
}
