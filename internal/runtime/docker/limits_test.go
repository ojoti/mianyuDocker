package docker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/model"
)

func TestTrafficRulesAndCapabilities(t *testing.T) {
	client, err := New("http://localhost", "", false)
	if err != nil {
		t.Fatal(err)
	}
	var spec model.EnvironmentSpec
	spec.UploadMbps = 8
	if client.checkCapabilities(spec) == nil {
		t.Fatal("node without tc accepted bandwidth")
	}
	spec.UploadMbps = 0
	spec.VolumeGiB = 2
	spec.VolumePath = "/work"
	if client.checkCapabilities(spec) == nil || client.ConfigureLimits(false, "local") == nil {
		t.Fatal("local driver accepted persistent quota")
	}
	if err := client.ConfigureLimits(false, "trusted-volume:latest"); err != nil || client.checkCapabilities(spec) != nil {
		t.Fatal("quota driver not accepted", err)
	}
	both := trafficRules("vethabc", 8, 14)
	if len(both) != 3 || !slices.Contains(both[0], "14mbit") || !slices.Contains(both[0], "tbf") ||
		!slices.Contains(both[2], "8mbit") || !slices.Contains(both[2], "ingress") || !slices.Contains(both[2], "police") {
		t.Fatal("unexpected traffic policy", both)
	}
	if len(trafficRules("vethabc", 0, 14)) != 1 || len(trafficRules("vethabc", 8, 0)) != 2 || len(trafficRules("vethabc", 0, 0)) != 0 {
		t.Fatal("directional limits are not independent")
	}
	const capacity = "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vol 2097152 100 2097052 1% /work\n"
	if !volumeCapacityOK(capacity, "/work", 2) || volumeCapacityOK(capacity, "/work", 1) || volumeCapacityOK(capacity, "/other", 2) ||
		volumeCapacityOK("not df", "/work", 2) {
		t.Fatal("unexpected mount validation")
	}
}

func TestVolumeQuotaDriver(t *testing.T) {
	const env = "env_demo"
	var created bool
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch strings.TrimPrefix(r.URL.Path, "/v1.44") {
		case "/info":
			fmt.Fprint(w, `{"Plugins":{"Volume":["local","managed"]}}`)
		case "/volumes/create":
			var input struct {
				Name, Driver       string
				DriverOpts, Labels map[string]string
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Name != dataVolumeName(env) || input.Driver != "managed" ||
				len(input.DriverOpts) != 1 || input.DriverOpts["size"] != "4G" || !owns(input.Labels, env) || input.Labels["com.mianyu.volume.gib"] != "4" {
				t.Errorf("unexpected volume request %+v", input)
			}
			created = true
			fmt.Fprint(w, `{}`)
		case "/volumes/mianyu-env-demo-data":
			if !created {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"Name":"mianyu-env-demo-data","Driver":"managed","Options":{"size":"4G"},
				"Labels":{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_demo","com.mianyu.volume.gib":"4"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.ConfigureLimits(false, "managed"); err != nil {
		t.Fatal(err)
	}
	if err = client.checkDriver(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = client.ensureDataVolume(t.Context(), env, 4); err != nil {
		t.Fatal(err)
	}
	if client.ensureDataVolume(t.Context(), env, 5) == nil || client.ensureDataVolume(t.Context(), env, 0) == nil {
		t.Fatal("reused an incompatible volume")
	}
}

func TestSweepOnlyOwnedInactiveResources(t *testing.T) {
	const env = "env_0123456789abcdef0123456789abcdef"
	name := resourceName(env)
	for _, state := range []string{"running", "foreign", "exited"} {
		t.Run(state, func(t *testing.T) {
			var mu sync.Mutex
			var deleted []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := strings.TrimPrefix(r.URL.Path, "/v1.44")
				if r.Method == "DELETE" {
					if r.URL.RawQuery != "" {
						t.Error("background removal must not be forced")
					}
					deleted = append(deleted, path)
					w.WriteHeader(204)
					return
				}
				labels := map[string]string{"com.mianyu.managed": "true", "com.mianyu.environment.id": env}
				enc := json.NewEncoder(w)
				switch path {
				case "/containers/json":
					_ = enc.Encode([]managedResource{{Names: []string{"/" + name}, Labels: labels}, {Names: []string{"/foreign"}}})
				case "/networks":
					_ = enc.Encode([]managedResource{{Name: name, Labels: labels}})
				case "/volumes":
					_ = enc.Encode(map[string]any{"Volumes": []managedResource{{Name: name + "-data", Labels: labels}}})
				case "/containers/" + name + "/json":
					if state == "foreign" {
						labels["com.mianyu.environment.id"] = "another"
					}
					_ = enc.Encode(map[string]any{"Id": "container", "Name": "/" + name, "Config": map[string]any{"Labels": labels},
						"State": map[string]any{"Running": state == "running", "Status": state}})
				case "/containers/" + name + "-previous/json":
					http.NotFound(w, r)
				case "/networks/" + name:
					_ = enc.Encode(map[string]any{"Id": "network", "Labels": labels})
				default:
					t.Errorf("unexpected clean-up path %q", path)
				}
			}))
			defer server.Close()
			client, err := New(server.URL, "", false)
			if err != nil {
				t.Fatal(err)
			}
			ids, err := client.ManagedIDs(t.Context())
			if err != nil || len(ids) != 1 || ids[0] != env {
				t.Fatal("unexpected cleanup candidates", ids, err)
			}
			err = client.CleanDeleted(t.Context(), model.CleanupTarget{EnvironmentID: env})
			mu.Lock()
			defer mu.Unlock()
			if state == "exited" {
				if err != nil || !slices.Equal(deleted, []string{"/containers/container", "/networks/network"}) {
					t.Fatal("missing cleanup", deleted, err)
				}
			} else if err == nil || len(deleted) > 0 {
				t.Fatal("unsafe cleanup", deleted, err)
			}
		})
	}
}
