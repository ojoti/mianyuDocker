package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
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
	if mode != "check" && mode != "smoke" {
		return errors.New("usage: control-plane [check|smoke]")
	}
	base := "http://127.0.0.1:8080"
	if strings.HasPrefix(cfg.HTTPAddr, ":") {
		base = "http://127.0.0.1" + cfg.HTTPAddr
	}
	c := &checker{base: base, client: &http.Client{Timeout: 15 * time.Second}}
	return c.run(cfg, mode == "smoke")
}

func (c *checker) run(cfg config.ControlPlane, smoke bool) (retErr error) {
	if err := c.request("GET", "/readyz", "", nil, nil); err != nil {
		return err
	}
	if cfg.ConsolePassword != "" {
		for _, path := range []string{"/", "/assets/console.css", "/assets/console.js", "/assets/core.js", "/assets/views.js",
			"/assets/details.js", "/assets/forms.js", "/assets/icons.svg", "/assets/mark.png", "/assets/empty.png", "/assets/blueprint.png",
			"/assets/admin.js", "/assets/admin.css", "/assets/commerce.js", "/assets/fleet.js", "/assets/fleet.css", "/assets/tools.js", "/assets/tools.css"} {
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
	if !smoke {
		return nil
	}
	name := strings.ReplaceAll(identity.New("smoke"), "_", "-")
	data := []byte(fmt.Sprintf(`{"name":%q,"templateId":"tpl_nginx","resources":{"requests":{"cpuMilli":500,"memoryMiB":512},"limits":{"cpuMilli":500,"memoryMiB":512,"pids":256}},"lifecycle":{"ttlSeconds":600}}`, name))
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
	var env model.Environment
	if err := c.request("GET", path, "", nil, &env); err != nil {
		return err
	}
	if env.Status.Phase != "RUNNING" || len(env.Status.Endpoints) == 0 || env.Status.Endpoints[0].HostPort == 0 {
		return errors.New("expected a running environment with a published endpoint")
	}
	fmt.Println("Nginx environment running; endpoint assigned.")
	return nil
}
