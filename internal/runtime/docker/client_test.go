package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/model"
)

func TestBuildCreateRequestAppliesLimitsAndLabels(t *testing.T) {
	value := "dev"
	spec := model.EnvironmentSpec{
		CreateEnvironmentRequest: model.CreateEnvironmentRequest{
			Resources: model.Resources{
				Requests: model.ResourceValues{CPUMilli: 500, MemoryMiB: 512},
				Limits:   model.ResourceValues{CPUMilli: 500, MemoryMiB: 512, PIDs: 256},
			},
			Env:   []model.EnvironmentVariable{{Name: "APP_ENV", Value: &value}},
			Ports: []model.Port{{Name: "http", ContainerPort: 8080, Protocol: "TCP", Exposure: "PUBLIC"}},
		},
		ResolvedImage: "nginx:alpine",
	}
	request, err := buildCreateRequest("env_123", 2, "mianyu-env-123", spec, false)
	if err != nil {
		t.Fatal(err)
	}
	host := request["HostConfig"].(map[string]any)
	if host["NanoCpus"] != int64(500_000_000) || host["Memory"] != int64(512*1024*1024) {
		t.Fatalf("limits not mapped correctly: %#v", host)
	}
	labels := request["Labels"].(map[string]string)
	if labels["com.mianyu.environment.id"] != "env_123" || labels["com.mianyu.environment.revision"] != "2" {
		t.Fatalf("managed labels missing: %#v", labels)
	}
}

func TestPingAndVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/_ping":
			_, _ = response.Write([]byte("OK"))
		case "/version":
			_ = json.NewEncoder(response).Encode(Version{Version: "27.0.0", APIVersion: "1.46"})
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "localhost", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	version, err := client.Version(context.Background())
	if err != nil || version.Version != "27.0.0" {
		t.Fatalf("unexpected version %#v, err %v", version, err)
	}
}

func TestDeleteRefusesOtherResources(t *testing.T) {
	for _, kind := range []string{"container", "network"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("unexpected mutation: %s", r.Method)
				}
				if r.URL.Path == "/v1.43/version" {
					t.Error("version discovery must be unversioned")
				}
				if r.URL.Path == "/version" {
					json.NewEncoder(w).Encode(Version{APIVersion: "1.43"})
					return
				}
				if r.URL.Path == "/v1.43/containers/mianyu-env-123/json" || r.URL.Path == "/v1.43/containers/mianyu-env-123-previous/json" {
					if kind == "network" {
						http.NotFound(w, r)
						return
					}
				} else if r.URL.Path != "/v1.43/networks/mianyu-env-123" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.Write([]byte(`{"Id":"other","Config":{"Labels":{}},"Labels":{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_456"}}`))
			}))
			defer server.Close()
			client, err := New(server.URL, "localhost", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Version(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := client.Delete(t.Context(), "env_123"); err == nil {
				t.Fatal("expected ownership error")
			}
		})
	}
}
