package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/release"
	"github.com/ojoti/mianyuDocker/internal/store"
)

type checker struct {
	base, token string
	client      *http.Client
}

func (c *checker) request(method, path, key string, data []byte, dest any) error {
	req, err := http.NewRequest(method, c.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if path == "/oauth2/token" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var failure struct {
			Error model.APIError `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&failure)
		return fmt.Errorf("%s %s: %s %s", method, path, res.Status, failure.Error.Code)
	}
	if dest == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(dest)
}

func (c *checker) wait(id string) error {
	until := time.Now().Add(4 * time.Minute)
	for time.Now().Before(until) {
		var op model.Operation
		if err := c.request("GET", "/api/v1/operations/"+id, "", nil, &op); err != nil {
			return err
		}
		switch op.Status {
		case model.OperationSucceeded:
			return nil
		case model.OperationFailed, model.OperationCanceled:
			code := op.Status
			if op.Error != nil {
				code = op.Error.Code
			}
			return fmt.Errorf("%s: %s", id, code)
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("operation %s timed out", id)
}

func check(cfg config.ControlPlane, mode string) error {
	if mode == "check-update" {
		info, err := release.Check(context.Background())
		if err != nil {
			return err
		}
		fmt.Printf("Current: %s\nLatest stable: %s\n", info.Current, info.Latest)
		if info.Available {
			fmt.Printf("Update: v%s\n", info.Latest)
		}
		return nil
	}
	if mode != "check-ready" && mode != "check" && mode != "smoke" && mode != "smoke-host" {
		return errors.New("usage: control-plane [check-ready|check|smoke|smoke-host|check-update]")
	}
	base := "http://127.0.0.1:8080"
	if strings.HasPrefix(cfg.HTTPAddr, ":") {
		base = "http://127.0.0.1" + cfg.HTTPAddr
	}
	c := &checker{base: base, client: &http.Client{Timeout: 15 * time.Second}}
	return c.run(cfg, mode)
}

// Deployment probes must not require loopback access to the business API or
// consume a customer's request budget.
func (c *checker) ready(cfg config.ControlPlane) error {
	for _, probe := range []struct{ path, status string }{{"/healthz", "ok"}, {"/readyz", "ready"}} {
		var result struct{ Status string }
		if err := c.request("GET", probe.path, "", nil, &result); err != nil {
			return fmt.Errorf("service probe %s: %w", probe.path, err)
		}
		if result.Status != probe.status {
			return fmt.Errorf("unexpected service status from %s", probe.path)
		}
	}
	if cfg.ConsolePassword != "" {
		for _, path := range []string{"/", "/assets/console.css", "/assets/console.js", "/assets/core.js", "/assets/views.js",
			"/assets/details.js", "/assets/forms.js", "/assets/icons.svg", "/assets/mark.png", "/assets/empty.png", "/assets/blueprint.png",
			"/assets/admin.js", "/assets/admin.css", "/assets/commerce.js", "/assets/fleet.js", "/assets/fleet.css", "/assets/tools.js", "/assets/tools.css",
			"/assets/workspace.js", "/assets/workspace.css", "/assets/xterm.js", "/assets/xterm.css", "/assets/addon-fit.js",
			"/assets/highlight.min.js", "/assets/github-dark.min.css"} {
			if err := c.request("HEAD", path, "", nil, nil); err != nil {
				return fmt.Errorf("console asset check: %w", err)
			}
		}
		fmt.Println("Console assets ready.")
	}
	for _, path := range []string{"/portal/", "/portal/portal.js", "/portal/portal.css"} {
		if err := c.request("GET", path, "", nil, nil); err != nil {
			return fmt.Errorf("portal asset check: %w", err)
		}
	}
	return nil
}

func (c *checker) run(cfg config.ControlPlane, mode string) (retErr error) {
	if err := c.ready(cfg); err != nil {
		return err
	}
	if mode == "check-ready" {
		fmt.Println("Services ready. Run check separately to verify the business API using the configured client policy.")
		return nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {cfg.APIClientID}, "client_secret": {cfg.APIClientSecret}}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := c.request("POST", "/oauth2/token", "", []byte(form.Encode()), &token); err != nil {
		return err
	}
	c.token = token.AccessToken
	project := "/api/v1/projects/" + url.PathEscape(cfg.APIProjectID)
	var templates struct {
		Items []model.Template `json:"items"`
	}
	if err := c.request("GET", project+"/environment-templates", "", nil, &templates); err != nil {
		return err
	}
	if len(templates.Items) == 0 {
		return errors.New("no active templates")
	}
	var q model.QuotaResponse
	if err := c.request("GET", project+"/quota", "", nil, &q); err != nil {
		return err
	}
	var overview struct {
		ProjectID string
		Node      struct{ Status string }
	}
	if err := c.request("GET", "/api/v1/overview", "", nil, &overview); err != nil {
		return err
	}
	if overview.ProjectID != cfg.APIProjectID || overview.Node.Status != "READY" {
		return errors.New("overview reports an unavailable project or node")
	}
	if err := c.request("GET", project+"/operations?limit=1", "", nil, nil); err != nil {
		return err
	}
	if err := c.request("GET", project+"/products", "", nil, nil); err != nil {
		return err
	}
	fmt.Printf("Ready: project=%s, templates=%d, environments=%d/%d\n", cfg.APIProjectID, len(templates.Items), q.Reserved.Environments, q.Quota.Environments)
	if mode == "check" {
		return nil
	}
	name := strings.ReplaceAll(identity.New("smoke"), "_", "-")
	data, err := json.Marshal(model.CreateEnvironmentRequest{
		Name: name, NodeID: cfg.AgentID, TemplateID: "tpl_nginx",
		Ports:       []model.Port{{Name: "http", ContainerPort: 8080, Protocol: "TCP", Exposure: "PROJECT"}},
		HealthCheck: &model.HealthCheck{Type: "HTTP", PortName: "http", Path: "/", IntervalSeconds: 3, TimeoutSeconds: 2, FailureThreshold: 5},
		Resources: model.Resources{
			Requests: model.ResourceValues{CPUMilli: 500, MemoryMiB: 512},
			Limits:   model.ResourceValues{CPUMilli: 500, MemoryMiB: 512, PIDs: 256},
		},
		Lifecycle: model.Lifecycle{TTLSeconds: 600},
	})
	if err != nil {
		return err
	}
	var a store.Accepted
	if err := c.request("POST", project+"/environments", name, data, &a); err != nil {
		return err
	}
	path := "/api/v1/environments/" + a.EnvironmentID
	defer func() {
		var deletion store.Accepted
		err := c.request("DELETE", path, name+"-delete", nil, &deletion)
		if err == nil {
			err = c.wait(deletion.OperationID)
		}
		if err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("cleanup %s: %w", a.EnvironmentID, err))
			return
		}
		fmt.Println("Temporary environment deleted.")
	}()
	if err := c.wait(a.OperationID); err != nil {
		return err
	}
	for _, action := range []string{"stop", "start", "restart"} {
		var op store.Accepted
		if err := c.request("POST", path+"/actions/"+action, name+"-"+action, []byte(`{}`), &op); err != nil {
			return err
		}
		if err := c.wait(op.OperationID); err != nil {
			return err
		}
	}
	var env model.Environment
	if err := c.request("GET", path, "", nil, &env); err != nil {
		return err
	}
	if env.Status.Phase != model.PhaseRunning || env.Status.NodeID != cfg.AgentID || len(env.Status.Endpoints) != 1 {
		return errors.New("expected a local running environment with one published endpoint")
	}
	ep := env.Status.Endpoints[0]
	if ep.Host != "127.0.0.1" || ep.Exposure != "PROJECT" || ep.ContainerPort != 8080 || ep.HostPort < 1024 || ep.HostPort > 65535 {
		return errors.New("expected a loopback Nginx endpoint")
	}
	fmt.Println("Nginx passed creation, stop, start, restart and HTTP health checks.")
	if mode == "smoke-host" {
		// The published 127.0.0.1 is the host's, not the control-plane
		// container's. Have the installer request it and verify the request
		// reached this particular environment, even with multiple nodes.
		fmt.Printf("MIANYU_HTTP_PROBE %d %s\n", ep.HostPort, name)
		return c.waitForProbe(path, name, 45*time.Second)
	}
	return nil
}

func (c *checker) waitForProbe(path, name string, timeout time.Duration) error {
	until := time.Now().Add(timeout)
	for {
		var logs struct{ Items []string }
		if err := c.request("GET", path+"/logs?limit=100", "", nil, &logs); err == nil {
			for _, line := range logs.Items {
				if strings.Contains(line, `"GET /?probe=`+name+` HTTP/1.1" 200 `) {
					fmt.Println("Host HTTP probe verified in Nginx access log.")
					return nil
				}
			}
		}
		if !time.Now().Before(until) {
			return errors.New("host HTTP probe missing from Nginx access log")
		}
		time.Sleep(time.Second)
	}
}
