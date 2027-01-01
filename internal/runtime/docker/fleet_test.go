package docker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

func TestFleetDockerSample(t *testing.T) {
	for _, test := range []struct {
		name            string
		code            int
		id, state, want string
	}{
		{"running", 200, "env_1", `"Running":true`, "RUNNING"},
		{"unhealthy", 200, "env_1", `"Running":true,"Health":{"Status":"unhealthy"}`, "UNHEALTHY"},
		{"exited", 200, "env_1", `"Status":"exited"`, "STOPPED"},
		{"foreign", 200, "env_2", `"Running":true`, ""},
		{"missing", 404, "", "", "MISSING"},
		{"unavailable", 503, "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/v1.44/containers/mianyu-env-1/json?size=true":
					w.WriteHeader(test.code)
					if test.code == 200 {
						fmt.Fprintf(w, `{"Id":"abc","SizeRw":48,"State":{%s},"Config":{"Labels":{
							"com.mianyu.managed":"true","com.mianyu.environment.id":%q}}}`, test.state, test.id)
					}
				case "/v1.44/containers/abc/stats?stream=false":
					if test.want != "RUNNING" && test.want != "UNHEALTHY" {
						t.Error("unexpected stats read")
					}
					fmt.Fprint(w, `{"cpu_stats":{"cpu_usage":{"total_usage":120},"system_cpu_usage":1000,"online_cpus":4},
						"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":900},
						"memory_stats":{"usage":8192},"networks":{"eth0":{"rx_bytes":17,"tx_bytes":22},"eth1":{"rx_bytes":5,"tx_bytes":11}}}`)
				default:
					t.Errorf("unexpected path: %s", r.URL)
					w.WriteHeader(501)
				}
			}))
			defer engine.Close()
			client, err := New(engine.URL, "localhost", false)
			if err != nil {
				t.Fatal(err)
			}
			s, err := client.FleetSample(context.Background(), model.FleetTarget{EnvironmentID: "env_1", ResourceVersion: 7})
			if (err != nil) != (test.want == "") || s.State != test.want || s.ResourceVersion != 7 {
				t.Fatalf("sample %+v, error %v", s, err)
			}
			if test.want == "RUNNING" && (s.CPUPercent != 80 || s.MemoryBytes != 8192 || s.DiskBytes == nil || *s.DiskBytes != 48 || s.RXBytes != 22 || s.TXBytes != 33) {
				t.Fatalf("sample %+v", s)
			}
		})
	}
}
