package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpgradeFromV14(t *testing.T) {
	t.Run("direct", func(t *testing.T) { checkV14Upgrade(t, false) })
	t.Run("via-phase-only-cold-backups", func(t *testing.T) { checkV14Upgrade(t, true) })
}

func checkV14Upgrade(t *testing.T, viaRC bool) {
	db := emptyTestDatabase(t)
	ctx := t.Context()
	const migrations = "../../migrations"
	apply := func(pattern string, count int) {
		t.Helper()
		old := t.TempDir()
		files, err := filepath.Glob(filepath.Join(migrations, pattern))
		if err != nil || len(files) != count {
			t.Fatalf("expected %d migrations for %s: %v", count, pattern, err)
		}
		for _, path := range files {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(old, filepath.Base(path)), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.RunMigrations(ctx, old); err != nil {
			t.Fatal(err)
		}
	}
	apply("00[1-8]_*.sql", 8)
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO nodes(id,hostname,architecture,allocatable_cpu_milli,allocatable_memory_mib,
			allocatable_ephemeral_disk_gib,allocatable_environments) VALUES ('legacy','legacy','amd64',4000,8192,20,8);
		INSERT INTO environments(id,tenant_id,project_id,name,desired_state,phase,node_id,cpu_milli,memory_mib,
			ephemeral_disk_gib,pids_limit,expires_at)
			VALUES ('env_old','tnt_demo','prj_demo','old','STOPPED','STOPPED','legacy',750,768,0,256,now()+interval '1 day');
		INSERT INTO environment_specs(environment_id,revision,tenant_id,project_id,spec,spec_sha256,created_by)
			VALUES ('env_old',1,'tnt_demo','prj_demo','{"volumePath":"/data"}',repeat('a',64),'test');
		INSERT INTO commerce_customers(tenant_id,project_id,id,name,enabled,quota)
			VALUES ('tnt_demo','prj_demo','alex','Alex',true,'{}');
		INSERT INTO commerce_products(tenant_id,project_id,id,spec)
			VALUES ('tnt_demo','prj_demo','small','{"productId":"small","trafficGiB":100,"graceDays":3}');
		INSERT INTO commerce_orders(tenant_id,project_id,id,customer_id,product_id,product,environment_id)
			SELECT tenant_id,project_id,'invoice-old','alex',id,spec,'env_old' FROM commerce_products WHERE id='small';
		INSERT INTO tool_backups(id,tenant_id,project_id,environment_id,node_id,volume_path,digest,size_bytes,remote,scheduled)
			VALUES ('bak_'||repeat('b',32),'tnt_demo','prj_demo','env_old','legacy','/data',repeat('c',64),4096,true,true);
		INSERT INTO tool_schedules(environment_id,tenant_id,project_id,every_hours,remote,next_run)
			VALUES ('env_old','tnt_demo','prj_demo',24,true,now()+interval '1 day');`)
	if err != nil {
		t.Fatal(err)
	}
	if viaRC {
		apply("01[0-3]_*.sql", 4)
		if _, err := db.Pool.Exec(ctx, `UPDATE tool_backups SET cold=true WHERE environment_id='env_old'`); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.RunMigrations(ctx, migrations); err != nil {
			t.Fatal(err)
		}
	}
	// A pre-upgrade backup has no proof of a cold snapshot or consent to prune.
	var preserved bool
	err = db.Pool.QueryRow(ctx, `SELECT e.cpu_milli=750 AND e.memory_mib=768 AND e.phase='STOPPED'
		AND o.customer_id='alex' AND o.limit_gib=100 AND o.suspension='' AND NOT o.frozen AND o.pending_product IS NULL
		AND b.digest=repeat('c',64) AND b.remote AND NOT b.cold AND b.source_stopped_at IS NULL AND b.verified_at IS NULL
		AND s.every_hours=24 AND s.keep_last=0
		FROM commerce_status o JOIN environments e ON e.id=o.environment_id
		JOIN tool_backups b ON b.environment_id=e.id JOIN tool_schedules s ON s.environment_id=e.id
		WHERE o.id='invoice-old' AND e.id='env_old'`).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("legacy order, resources or backup policy changed: %v", err)
	}
}
