package scheduler

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func TestAlertDeliveryRetry(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL for PostgreSQL")
	}
	ctx := t.Context()
	opts, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	opts.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &store.DB{Pool: pool}
	cfg := config.ControlPlane{APIProjectID: "p"}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TEMP TABLE fleet_alerts(id bigint,code text,node_id text,environment_id text,occurred_at timestamptz);
		CREATE TEMP TABLE platform_settings(project_id text,notify_email bool,notify_wecom bool,notify_dingtalk bool);
		CREATE TEMP TABLE alert_notifications(alert_id bigint,project_id text,channel text,delivered_at timestamptz,attempts integer,next_at timestamptz);
		INSERT INTO fleet_alerts VALUES(1,'NODE_OFFLINE','local',NULL,now());
		INSERT INTO platform_settings VALUES('p',true,false,false);
		INSERT INTO alert_notifications VALUES(1,'p','email',NULL,0,now()),(1,'p','wecom',NULL,0,now());`)
	count := 0
	send := func(_ context.Context, _ config.ControlPlane, ch, msg string) bool {
		count++
		if ch != "email" || !strings.Contains(msg, "NODE_OFFLINE") {
			t.Fatal("unexpected notification", ch, msg)
		}
		return count == 2
	}
	for i, want := range []bool{true, false, true, false} {
		if i == 2 {
			exec(`UPDATE pg_temp.alert_notifications SET next_at=now()`)
		}
		got, err := dispatchAlert(ctx, db, cfg, send)
		if err != nil || got != want {
			t.Fatal(i, got, err)
		}
	}
	if count != 2 {
		t.Fatal(count)
	}
}
