package release

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	b, err := os.ReadFile("../../VERSION")
	if err != nil || strings.TrimSpace(string(b)) != Current {
		t.Fatalf("VERSION and release.Current must agree: %v", err)
	}
	for file, marker := range map[string]string{
		"../../README.md":        "# mianyuDocker v" + Current + "\n",
		"../../api/openapi.yaml": "  version: " + Current + "\n",
		"../api/web/index.html":  ">v" + Current + "</div>",
	} {
		data, err := os.ReadFile(file)
		if err != nil || !strings.Contains(strings.ReplaceAll(string(data), "\r\n", "\n"), marker) {
			t.Errorf("%s does not match release %s: %v", file, Current, err)
		}
	}
	for _, tt := range []struct {
		candidate, installed string
		want                 bool
	}{
		{"1.4", "2.0.0-rc.1", false},
		{"2.0.0", "2.0.0-rc.1", true},
		{"2.0.0", "2.0.0", false},
		{"3.0.0-rc.2", "2.0.0", false},
		{"2.10.0", "2.9.999", true},
		{"02.01.0", "1.2.3", false},
		{"2.0.1:bad", "1.9.0", false},
	} {
		if newer(tt.candidate, tt.installed) != tt.want {
			t.Errorf("unexpected comparison: %+v", tt)
		}
	}
}

func TestCheckRelease(t *testing.T) {
	for _, tt := range []struct {
		payload string
		wantErr bool
	}{
		{`{"tag_name":"v10.2.1","html_url":"https://invalid/"}`, false},
		{`{"tag_name":"v1.4"}`, false},
		{`{"tag_name":"v10.2.1","draft":true}`, true},
		{`{"tag_name":"v10.2.1","prerelease":true}`, true},
		{`{"tag_name":"v10.2.1;test"}`, true},
		{`{}`, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" {
				t.Error("unexpected credentials or query")
			}
			_, _ = w.Write([]byte(tt.payload))
		}))
		got, err := check(t.Context(), server.Client(), server.URL)
		server.Close()
		if (err != nil) != tt.wantErr || got.Current != Current || !tt.wantErr &&
			got.URL != "https://github.com/ojoti/mianyuDocker/releases/tag/v"+got.Latest {
			t.Fatalf("unexpected result: %+v %v", got, err)
		}
	}
}
