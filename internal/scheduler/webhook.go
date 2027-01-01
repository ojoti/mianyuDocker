package scheduler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func RegisterWebhook(ctx context.Context, db *store.DB, c config.ControlPlane) error {
	if c.WebhookID == "" {
		return nil
	}
	tag, err := db.Pool.Exec(ctx, `INSERT INTO webhooks (id,tenant_id,project_id,name,endpoint_url,secret_ref,created_by)
		VALUES ($1,$2,$3,$1,$4,'env:WEBHOOK_SECRET','control-plane')
		ON CONFLICT (id) DO UPDATE SET endpoint_url=excluded.endpoint_url
		WHERE webhooks.tenant_id=excluded.tenant_id AND webhooks.project_id=excluded.project_id
		AND webhooks.created_by='control-plane' AND webhooks.status='ACTIVE'`,
		c.WebhookID, c.APITenantID, c.APIProjectID, c.WebhookURL)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("webhook ID is unavailable")
	}
	return nil
}

func webhookRequest(ctx context.Context, c config.ControlPlane, event string, body []byte, now time.Time) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(c.WebhookSecret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Event-ID", event)
	req.Header.Set("X-Webhook-Timestamp", ts)
	req.Header.Set("X-Webhook-Signature", "v1="+hex.EncodeToString(mac.Sum(nil)))
	return req, nil
}

var backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 12 * time.Hour}

func Deliver(ctx context.Context, db *store.DB, c config.ControlPlane, client *http.Client) (bool, error) {
	// Claim first, commit before doing network I/O. Only the configured receiver
	// for this project can consume its events, including after a config change.
	var event string
	var body []byte
	var attempt int
	var started time.Time
	lease := identity.New("delivery")
	err := db.Pool.QueryRow(ctx, `UPDATE outbox_events SET status='DISPATCHING',locked_by=$4,
		lock_expires_at=clock_timestamp()+interval '30 seconds',delivery_attempts=delivery_attempts+1
		WHERE id=(SELECT o.id FROM outbox_events o JOIN environments e ON e.id=o.aggregate_id
			JOIN webhooks w ON w.id=e.webhook_id AND w.status='ACTIVE'
			WHERE o.tenant_id=$1 AND o.project_id=$2 AND w.id=$3 AND o.available_at<=clock_timestamp()
			AND (o.status='PENDING' OR (o.status='DISPATCHING' AND o.lock_expires_at<clock_timestamp()))
			ORDER BY o.available_at,o.created_at LIMIT 1 FOR UPDATE OF o SKIP LOCKED)
		RETURNING id,payload,delivery_attempts,clock_timestamp()`, c.APITenantID, c.APIProjectID, c.WebhookID, lease).Scan(&event, &body, &attempt, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	req, err := webhookRequest(ctx, c, event, body, time.Now())
	if err != nil {
		return false, err
	}
	status := 0
	resp, err := client.Do(req)
	if err == nil {
		status = resp.StatusCode
		resp.Body.Close()
	}
	outcome, delivery, problem := "PUBLISHED", "SUCCEEDED", ""
	var next *time.Time
	if status < 200 || status >= 300 {
		problem = fmt.Sprintf("delivery failed (http status %d)", status)
		outcome, delivery = "DEAD", "ABANDONED"
		if attempt <= len(backoff) {
			outcome, delivery = "PENDING", "FAILED"
			when := time.Now().Add(backoff[attempt-1])
			next = &when
		}
	}
	_, err = db.Pool.Exec(ctx, `WITH changed AS (
		UPDATE outbox_events SET status=$3,published_at=CASE WHEN $3='PUBLISHED' THEN clock_timestamp() END,
		last_error=NULLIF($4,''),available_at=COALESCE($5,available_at),locked_by=NULL,lock_expires_at=NULL
		WHERE id=$1 AND locked_by=$2 RETURNING tenant_id,project_id,id,delivery_attempts)
		INSERT INTO webhook_deliveries(id,tenant_id,project_id,outbox_event_id,webhook_id,attempt,status,response_status,error_message,created_at,started_at,finished_at,next_attempt_at)
		SELECT $2,tenant_id,project_id,id,$6,delivery_attempts,$7,NULLIF($8,0),NULLIF($4,''),$9,$9,clock_timestamp(),$5 FROM changed`,
		event, lease, outcome, problem, next, c.WebhookID, delivery, status, started)
	return true, err
}

func RunWebhooks(ctx context.Context, db *store.DB, c config.ControlPlane, logger *slog.Logger) {
	if c.WebhookID == "" {
		return
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for ctx.Err() == nil {
		found, err := Deliver(ctx, db, c, client)
		if err != nil && ctx.Err() == nil {
			logger.Error("webhook outbox", "error", err)
		}
		if err != nil || !found {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}
