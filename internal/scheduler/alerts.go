package scheduler

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func sendMail(ctx context.Context, c config.ControlPlane, text string) error {
	dialer := tls.Dialer{Config: &tls.Config{ServerName: c.SMTPHost, MinVersion: tls.VersionTLS12}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.SMTPHost, "465"))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, c.SMTPHost)
	if err != nil {
		return err
	}
	defer client.Close()
	if c.SMTPUser != "" {
		if err = client.Auth(smtp.PlainAuth("", c.SMTPUser, c.SMTPPassword, c.SMTPHost)); err != nil {
			return err
		}
	}
	if err = client.Mail(c.AlertFrom); err != nil {
		return err
	}
	if err = client.Rcpt(c.AlertTo); err != nil {
		return err
	}
	body, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(body, "From: %s\r\nTo: %s\r\nSubject: mianyuDocker alert\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", c.AlertFrom, c.AlertTo, text); err != nil {
		return err
	}
	return body.Close()
}

func sendAlert(ctx context.Context, c config.ControlPlane, channel, text string) bool {
	var endpoint string
	switch channel {
	case "email":
		return c.SMTPHost != "" && sendMail(ctx, c, text) == nil
	case "wecom":
		if c.WecomKey == "" {
			return false
		}
		endpoint = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + url.QueryEscape(c.WecomKey)
	case "dingtalk":
		if c.DingTalkKey == "" {
			return false
		}
		endpoint = "https://oapi.dingtalk.com/robot/send?access_token=" + url.QueryEscape(c.DingTalkKey)
	default:
		return false
	}
	body, _ := json.Marshal(map[string]any{"msgtype": "text", "text": map[string]string{"content": text}})
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var result struct {
		Error *int `json:"errcode"`
	}
	return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&result) == nil && result.Error != nil && *result.Error == 0
}

type alertSender func(context.Context, config.ControlPlane, string, string) bool

func dispatchAlert(ctx context.Context, db *store.DB, c config.ControlPlane, send alertSender) (bool, error) {
	var id int64
	var channel, code, node, env string
	var attempt int
	var occurred time.Time
	// Claim before doing network I/O, reserving a retry if the worker exits.
	err := db.Pool.QueryRow(ctx, `WITH candidate AS (
		SELECT n.alert_id,n.channel FROM alert_notifications n JOIN platform_settings s USING(project_id)
		WHERE n.project_id=$1 AND n.delivered_at IS NULL AND n.attempts<6 AND n.next_at<=now()
		AND CASE n.channel WHEN 'wecom' THEN s.notify_wecom WHEN 'email' THEN s.notify_email WHEN 'dingtalk' THEN s.notify_dingtalk ELSE false END
		ORDER BY n.next_at LIMIT 1 FOR UPDATE OF n SKIP LOCKED)
		UPDATE alert_notifications n SET attempts=n.attempts+1,next_at=now()+interval '1 minute'
		FROM candidate c JOIN fleet_alerts a ON a.id=c.alert_id WHERE n.project_id=$1 AND n.alert_id=c.alert_id AND n.channel=c.channel
		RETURNING a.id,n.channel,n.attempts,a.code,a.node_id,COALESCE(a.environment_id,'-'),a.occurred_at`, c.APIProjectID).
		Scan(&id, &channel, &attempt, &code, &node, &env, &occurred)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	message := fmt.Sprintf("mianyuDocker #%d %s\nProject: %s\nNode: %s\nEnvironment: %s\nUTC: %s", id, code, c.APIProjectID, node, env, occurred.UTC().Format(time.RFC3339))
	delivery, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ok := send(delivery, c, channel, message)
	delay := backoff[min(attempt, len(backoff))-1]
	_, err = db.Pool.Exec(ctx, `UPDATE alert_notifications SET delivered_at=CASE WHEN $5 THEN now() END,next_at=$6
		WHERE project_id=$1 AND alert_id=$2 AND channel=$3 AND attempts=$4`, c.APIProjectID, id, channel, attempt, ok, time.Now().Add(delay))
	return true, err
}

func RunAlerts(ctx context.Context, db *store.DB, c config.ControlPlane, logger *slog.Logger) {
	if c.SMTPHost == "" && c.WecomKey == "" && c.DingTalkKey == "" {
		return
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := dispatchAlert(ctx, db, c, sendAlert); err != nil && ctx.Err() == nil {
				logger.Error("alert queue", "error", err)
			}
		}
	}
}
