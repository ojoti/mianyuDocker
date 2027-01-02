// Package mianyu provides a small, standard-library client for the v1 API.
package mianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type JSON = map[string]any

type Client struct {
	base, project, id, secret string
	http                      http.Client
	mu                        sync.Mutex
	token                     string
	refresh                   time.Time
}

type APIError struct {
	Status    int
	Code      string
	RequestID string
	Retryable bool
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mianyu: HTTP %d %s (request %s)", e.Status, e.Code, e.RequestID)
}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var validKey = regexp.MustCompile(`^[!-~]{1,128}$`)

func New(origin, project, id, secret string) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(origin, "#") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"))) ||
		!validID.MatchString(project) || id == "" || secret == "" {
		return nil, errors.New("expected HTTPS origin (HTTP only on loopback), project and credentials")
	}
	return &Client{base: strings.TrimSuffix(origin, "/"), project: "/projects/" + project, id: id, secret: secret,
		http: http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}}, nil
}

func (c *Client) send(req *http.Request, dest any) error {
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	reader := io.LimitReader(res.Body, 8<<20)
	dec := json.NewDecoder(reader)
	if res.StatusCode/100 != 2 {
		var failure struct {
			Error struct {
				Code      string
				Retryable bool
			}
			RequestID string
		}
		_ = dec.Decode(&failure)
		return &APIError{res.StatusCode, failure.Error.Code, failure.RequestID, failure.Error.Retryable}
	}
	if res.StatusCode == http.StatusNoContent {
		return nil
	}
	dec.UseNumber()
	return dec.Decode(dest)
}

func (c *Client) access(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if now.Before(c.refresh) {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.id}, "client_secret": {c.secret}}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var result struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if err := c.send(req, &result); err != nil {
		return "", err
	}
	if result.Token == "" || result.Expires < 1 {
		return "", errors.New("invalid OAuth response")
	}
	c.token, c.refresh = result.Token, now.Add(time.Duration(result.Expires-30)*time.Second)
	return result.Token, nil
}

func (c *Client) call(ctx context.Context, method, path string, data JSON, key string, revision int64) (JSON, error) {
	if method != "GET" && !strings.HasSuffix(path, "/sso") && !validKey.MatchString(key) {
		return nil, errors.New("idempotency key must be 1-128 printable ASCII characters without spaces")
	}
	var body []byte
	if data != nil {
		var err error
		body, err = json.Marshal(data)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	token, err := c.access(ctx)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if revision > 0 {
		req.Header.Set("If-Match", fmt.Sprintf(`"revision-%d"`, revision))
	}
	var result JSON
	if err := c.send(req, &result); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 401 {
			c.mu.Lock()
			if c.token == token {
				c.refresh = time.Time{}
			}
			c.mu.Unlock()
		}
		return nil, err
	}
	return result, nil
}

func (c *Client) Create(ctx context.Context, payload JSON, key string) (JSON, error) {
	return c.call(ctx, "POST", c.project+"/environments", payload, key, 0)
}

func (c *Client) Environment(ctx context.Context, id string) (JSON, error) {
	if !validID.MatchString(id) {
		return nil, errors.New("invalid environment ID")
	}
	return c.call(ctx, "GET", "/environments/"+id, nil, "", 0)
}

// Change accepts start, stop, restart, reinstall, ports, update or delete.
func (c *Client) Change(ctx context.Context, id, action string, payload JSON, key string, revision int64) (JSON, error) {
	if !validID.MatchString(id) {
		return nil, errors.New("invalid environment ID")
	}
	path := "/environments/" + id
	switch action {
	case "start", "stop", "restart":
		return c.call(ctx, "POST", path+"/actions/"+action, payload, key, 0)
	case "delete":
		return c.call(ctx, "DELETE", path, nil, key, 0)
	case "update", "reinstall", "ports":
		if revision < 1 {
			return nil, errors.New("positive revision required")
		}
		if action == "update" {
			return c.call(ctx, "PATCH", path, payload, key, revision)
		}
		return c.call(ctx, "POST", path+"/actions/"+action, payload, key, revision)
	default:
		return nil, errors.New("invalid action")
	}
}

func (c *Client) Operation(ctx context.Context, id string) (JSON, error) {
	if !validID.MatchString(id) {
		return nil, errors.New("invalid operation ID")
	}
	return c.call(ctx, "GET", "/operations/"+id, nil, "", 0)
}

// Wait returns the final operation, including failures or cancellations.
func (c *Client) Wait(ctx context.Context, id string) (JSON, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		op, err := c.Operation(ctx, id)
		if err != nil {
			return nil, err
		}
		switch op["status"] {
		case "SUCCEEDED", "FAILED", "CANCELED":
			return op, nil
		case "QUEUED", "RUNNING":
		default:
			return nil, errors.New("unknown operation status")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Client) Provision(ctx context.Context, payload JSON, key string) (JSON, error) {
	return c.call(ctx, "POST", c.project+"/orders", payload, key, 0)
}

func (c *Client) Order(ctx context.Context, id string) (JSON, error) {
	if !validID.MatchString(id) {
		return nil, errors.New("invalid order ID")
	}
	return c.call(ctx, "GET", c.project+"/orders/"+id, nil, "", 0)
}

func (c *Client) Renew(ctx context.Context, id string, days int, key string) (JSON, error) {
	if !validID.MatchString(id) || days < 1 || days > 3650 {
		return nil, errors.New("invalid order ID or days")
	}
	return c.call(ctx, "POST", c.project+"/orders/"+id+"/renew", JSON{"days": days}, key, 0)
}

func (c *Client) Adjust(ctx context.Context, id string, change JSON, key string) (JSON, error) {
	if !validID.MatchString(id) {
		return nil, errors.New("invalid order ID")
	}
	return c.call(ctx, "POST", c.project+"/orders/"+id+"/adjust", change, key, 0)
}

func (c *Client) SSO(ctx context.Context, user string) (JSON, error) {
	if !validID.MatchString(user) {
		return nil, errors.New("invalid user ID")
	}
	return c.call(ctx, "POST", c.project+"/sso", JSON{"userId": user}, "", 0)
}
