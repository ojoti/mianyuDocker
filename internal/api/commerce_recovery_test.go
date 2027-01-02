package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

const (
	orderChanges = "projects/prj_demo/orders/invoice-1/adjust"
	freezeOrder  = `{"action":"freeze"}`
	thawOrder    = `{"action":"unfreeze"}`
	upgradeOrder = `{"action":"change-plan","productId":"large"}`
)

func recoveryOrder(t *testing.T) (*workspaceFixture, string) {
	t.Helper()
	f := workspaceSetup(t)
	f.call("POST", "admin/customers", sampleCustomer, 201, nil)
	f.call("POST", "admin/products", sampleProduct, 201, nil)
	f.call("POST", "admin/products", strings.NewReplacer(`"small"`, `"large"`, `"cpu":0.5`, `"cpu":1`).Replace(sampleProduct), 201, nil)
	var order store.Accepted
	f.call("POST", "projects/prj_demo/orders", sampleOrder, 202, &order)
	return f, order.EnvironmentID
}

func (f *workspaceFixture) reconcileOrder() {
	f.t.Helper()
	if err := f.s.store.ReconcileCommerce(f.t.Context(), f.s.cfg.AllowPublicPorts); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workspaceFixture) noWork() {
	f.t.Helper()
	task, err := f.s.store.LeaseTask(f.t.Context(), f.s.cfg.AgentID, time.Now().Add(-time.Minute))
	if err != nil || task != nil {
		f.t.Fatalf("unexpected task: %+v, err=%v", task, err)
	}
}

func (f *workspaceFixture) checkPlan(env, product, phase string, observed, pending, reserved int64) {
	f.t.Helper()
	var matches bool
	err := f.s.store.Pool.QueryRow(f.t.Context(), `SELECT s.product_id=$2 AND e.phase=$3 AND e.observed_revision=$4
		AND COALESCE(s.pending_revision,0)=$5 AND r.cpu_milli=$6 AND n.reserved_cpu_milli=$6
		FROM commerce_status s JOIN environments e ON s.environment_id=e.id
		JOIN resource_reservations r ON r.environment_id=e.id AND r.state='ACTIVE'
		JOIN nodes n ON n.id=e.node_id WHERE e.id=$1`, env, product, phase, observed, pending, reserved).Scan(&matches)
	if err != nil || !matches {
		f.t.Fatalf("expected product=%s phase=%s observed=%d pending=%d cpu=%d: %v", product, phase, observed, pending, reserved, err)
	}
}

func TestCommerceSuspendedLease(t *testing.T) {
	for _, policy := range []string{"frozen", "disabled", "traffic", "expired", "project"} {
		t.Run(policy, func(t *testing.T) {
			f, env := recoveryOrder(t)
			node := f.s.cfg.AgentID
			f.finish(f.lease(node, "CREATE"), "RUNNING")
			f.call("POST", orderChanges, freezeOrder, 200, nil)
			f.reconcileOrder()
			f.finish(f.lease(node, "STOP"), "STOPPED")
			f.call("POST", orderChanges, thawOrder, 200, nil)
			f.reconcileOrder()
			switch policy {
			case "frozen":
				f.call("POST", orderChanges, freezeOrder, 200, nil)
			case "disabled":
				f.call("PUT", "admin/customers/alex", strings.Replace(sampleCustomer, "true", "false", 1), 200, nil)
			case "traffic":
				f.exec(`INSERT INTO environment_traffic(environment_id,month,rx_bytes) VALUES($1,date_trunc('month',now())::date,1073741824)`, env)
			case "expired":
				f.exec(`UPDATE environments SET created_at=now()-interval '2 days',expires_at=now()-interval '1 day' WHERE id=$1`, env)
			case "project":
				f.exec(`UPDATE projects SET status='SUSPENDED' WHERE id='prj_demo'`)
			}
			f.noWork()
			// An unrelated task must not be blocked by the suspended queue head.
			if policy == "frozen" {
				other := f.create("unrelated")
				task := f.lease(node, "CREATE")
				if task.EnvironmentID != other {
					t.Fatal("wrong environment dispatched")
				}
				f.finish(task, "RUNNING")
			}
			f.reconcileOrder()
			f.finish(f.lease(node, "STOP"), "STOPPED")
			f.noWork()
			if policy == "frozen" {
				f.call("POST", orderChanges, thawOrder, 200, nil)
				f.reconcileOrder()
				f.finish(f.lease(node, "START"), "RUNNING")
				f.noWork()
			}
		})
	}
}

func TestCommerceSuspendedCreate(t *testing.T) {
	f, env := recoveryOrder(t)
	node := f.s.cfg.AgentID
	f.call("POST", orderChanges, freezeOrder, 200, nil)
	f.noWork()
	f.call("POST", orderChanges, thawOrder, 200, nil)
	create := f.lease(node, "CREATE")
	f.call("POST", orderChanges, freezeOrder, 200, nil)
	f.exec(`UPDATE operations SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, create.ID)
	f.noWork()
	f.reconcileOrder()
	f.finish(f.lease(node, "STOP"), "STOPPED")
	f.checkPlan(env, "small", "STOPPED", 0, 0, 500)
	f.call("POST", orderChanges, thawOrder, 200, nil)
	f.reconcileOrder()
	replay := f.lease(node, "CREATE")
	if replay.EnvironmentID != env || replay.Revision != create.Revision {
		t.Fatal("create replay changed identity")
	}
	f.finish(replay, "RUNNING")
	f.checkPlan(env, "small", "RUNNING", 1, 0, 500)
}

func TestCommerceLeaseDuringCustomerChange(t *testing.T) {
	f, _ := recoveryOrder(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := f.s.store.BeginTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(ctx, `UPDATE commerce_customers SET enabled=false WHERE id='alex'`); err != nil {
		t.Fatal(err)
	}
	task, err := f.s.store.LeaseTask(ctx, f.s.cfg.AgentID, time.Now().Add(-time.Minute))
	if err != nil || task != nil {
		t.Fatalf("issued or blocked a lease during policy change: %+v %v", task, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	f.finish(f.lease(f.s.cfg.AgentID, "CREATE"), "RUNNING")
}

func TestCommerceExpiredHold(t *testing.T) {
	f, env := recoveryOrder(t)
	f.call("POST", orderChanges, freezeOrder, 200, nil)
	f.exec(`UPDATE resource_reservations SET lease_expires_at=now()-interval '1 second' WHERE environment_id=$1`, env)
	f.exec(`UPDATE environments SET created_at=now()-interval '2 days',expires_at=now()-interval '1 day' WHERE id=$1`, env)
	if err := f.s.store.Reconcile(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := f.s.store.Pool.QueryRow(t.Context(), `SELECT o.id FROM operations o JOIN commerce_status s USING (environment_id)
		JOIN resource_reservations r USING (environment_id) WHERE o.environment_id=$1 AND r.state='RELEASED'
		AND s.suspension='EXPIRED' AND s.phase='FAILED' AND o.error_code='CAPACITY_UNAVAILABLE' AND o.error_retryable`, env).Scan(&id); err != nil {
		t.Fatal("order was not retained after hold expired", err)
	}
	f.call("POST", "projects/prj_demo/orders/invoice-1/renew", `{"days":30}`, 200, nil)
	f.call("POST", "operations/"+id+"/actions/retry", "{}", 409, nil)
	f.call("POST", orderChanges, thawOrder, 200, nil)
	f.call("POST", "operations/"+id+"/actions/retry", "{}", 202, nil)
	f.finish(f.lease(f.s.cfg.AgentID, "CREATE"), "RUNNING")
	f.checkPlan(env, "small", "RUNNING", 1, 0, 500)
}

func TestCommercePlanRecovery(t *testing.T) {
	for _, mode := range []string{"failed", "queued", "manual-stop", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			f, env := recoveryOrder(t)
			node := f.s.cfg.AgentID
			f.finish(f.lease(node, "CREATE"), "RUNNING")
			if mode == "manual-stop" {
				f.call("POST", "environments/"+env+"/actions/stop", "{}", 202, nil)
				f.finish(f.lease(node, "STOP"), "STOPPED")
			}
			f.call("POST", orderChanges, upgradeOrder, 202, nil)
			if mode != "queued" {
				task := f.lease(node, "UPDATE")
				if err := f.s.store.ReportTask(t.Context(), node, task.ID, task.LeaseToken, nil,
					&model.TaskResult{Phase: "FAILED", Error: &model.OperationError{Code: "RUNTIME_ERROR", Retryable: true}}); err != nil {
					t.Fatal(err)
				}
				// Age just this disposable schema's failed row past the five-minute delay.
				f.exec(`ALTER TABLE environments DISABLE TRIGGER environments_set_updated_at;
					UPDATE environments SET updated_at=now()-interval '6 minutes' WHERE phase='FAILED';
					ALTER TABLE environments ENABLE TRIGGER environments_set_updated_at`)
			}
			f.call("POST", orderChanges, freezeOrder, 200, nil)
			f.noWork()
			f.reconcileOrder()
			f.finish(f.lease(node, "STOP"), "STOPPED")
			f.checkPlan(env, "small", "STOPPED", 1, 2, 1000)
			f.call("POST", orderChanges, thawOrder, 200, nil)
			f.call("POST", "environments/"+env+"/actions/start", "{}", 409, nil)
			if mode == "legacy" {
				f.exec(`UPDATE environments SET observed_revision=revision WHERE id=$1`, env)
			}
			f.reconcileOrder()
			f.reconcileOrder()
			reapply := f.lease(node, "UPDATE")
			if reapply.DesiredState != "STOPPED" || reapply.Revision != 2 || reapply.Spec.Resources.Limits.CPUMilli != 1000 {
				t.Fatal("wrong recovery specification")
			}
			f.finish(reapply, "STOPPED")
			f.finish(reapply, "STOPPED")
			f.checkPlan(env, "large", "STOPPED", 2, 0, 1000)
			f.reconcileOrder()
			phase := "STOPPED"
			if mode != "manual-stop" {
				f.finish(f.lease(node, "START"), "RUNNING")
				phase = "RUNNING"
			}
			f.noWork()
			f.call("POST", orderChanges, `{"action":"change-plan","productId":"small"}`, 202, nil)
			f.checkPlan(env, "large", "UPDATING", 2, 3, 1000)
			f.finish(f.lease(node, "UPDATE"), phase)
			f.checkPlan(env, "small", phase, 3, 0, 500)
		})
	}
}

func TestCommerceUpdateFailure(t *testing.T) {
	for _, code := range []string{"UPDATE_CONTAINER_EXITED", "UPDATE_LEASE_EXHAUSTED"} {
		t.Run(code, func(t *testing.T) {
			f, env := recoveryOrder(t)
			node := f.s.cfg.AgentID
			f.finish(f.lease(node, "CREATE"), "RUNNING")
			f.call("POST", orderChanges, upgradeOrder, 202, nil)
			task := f.lease(node, "UPDATE")
			phase := "RUNNING"
			if code == "UPDATE_CONTAINER_EXITED" {
				f.finish(task, "STOPPED")
				f.finish(task, "STOPPED")
				phase = "STOPPED"
			} else {
				for i := 1; i <= 3; i++ {
					f.exec(`UPDATE operations SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, task.ID)
					if i < 3 {
						task = f.lease(node, "UPDATE")
					}
				}
			}
			f.noWork()
			if code == "UPDATE_LEASE_EXHAUSTED" {
				var expired bool
				if err := f.s.store.Pool.QueryRow(t.Context(), `SELECT attempt_count=3 AND lease_token IS NULL FROM operations WHERE id=$1`, task.ID).Scan(&expired); err != nil || !expired {
					t.Fatal("incorrect lease count or stale token still valid", err)
				}
			}
			f.checkPlan(env, "small", "FAILED", 1, 2, 1000)
			var op model.Operation
			f.call("GET", "operations/"+task.ID, "", 200, &op)
			if op.Status != "FAILED" || op.Error == nil || op.Error.Code != code || !op.Error.Retryable {
				t.Fatalf("not recoverable: %+v", op)
			}
			var alerts int
			if err := f.s.store.Pool.QueryRow(t.Context(), `SELECT count(*) FROM fleet_alerts WHERE environment_id=$1 AND code=$2`, env, code).Scan(&alerts); err != nil || alerts != 1 {
				t.Fatal("incorrect alert count", alerts, err)
			}
			f.call("POST", "operations/"+task.ID+"/actions/retry", "{}", 202, nil)
			retry := f.lease(node, "UPDATE")
			if retry.DesiredState != phase {
				t.Fatal("retry lost the actual runtime state")
			}
			f.finish(retry, phase)
			f.checkPlan(env, "large", phase, 2, 0, 1000)
		})
	}
}

func TestPortalLimitAcrossReplicas(t *testing.T) {
	f, env := recoveryOrder(t)
	db, ctx, cfg := f.s.store, t.Context(), f.s.cfg
	f.finish(f.lease(cfg.AgentID, "CREATE"), "RUNNING")
	c := store.Command{Tenant: cfg.APITenantID, Project: cfg.APIProjectID, Actor: cfg.APIClientID}
	ticket, _, err := db.IssueTicket(ctx, c, "alex")
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.ExchangeTicket(ctx, c, ticket, "")
	if err != nil {
		t.Fatal(err)
	}
	replicas := []http.Handler{f.h, consoleHandler(cfg, db)}
	attempt := func(h http.Handler) int {
		r := httptest.NewRequest("POST", "/portal/environments/"+env+"/actions/stop", nil)
		r.AddCookie(&http.Cookie{Name: portalCookie, Value: session})
		r.Header.Set("X-Mianyu-Portal", "1")
		r.Header.Set("Idempotency-Key", "same-stop")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	// If the requests straddle a minute boundary, repeat in the new window.
	for round := 0; round < 2; round++ {
		var start, end time.Time
		window := func(dst *time.Time) {
			if err := db.Pool.QueryRow(ctx, `SELECT date_trunc('minute',now())`).Scan(dst); err != nil {
				t.Fatal(err)
			}
		}
		window(&start)
		var wg sync.WaitGroup
		var codes [40]int
		for i := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i] = attempt(replicas[i%2])
			}()
		}
		wg.Wait()
		window(&end)
		if !start.Equal(end) && round == 0 {
			f.exec(`UPDATE commerce_portal_limits SET minute_start=now()-interval '2 minutes'`)
			continue
		}
		counts := map[int]int{}
		for _, code := range codes {
			counts[code]++
		}
		if counts[202] != 30 || counts[429] != 10 {
			t.Fatalf("shared quota not enforced: %v", counts)
		}
		break
	}
	f.exec(`UPDATE commerce_portal_limits SET minute_start=now()-interval '2 minutes'`)
	if attempt(replicas[1]) != 202 {
		t.Fatal("next window did not regain capacity")
	}
}
