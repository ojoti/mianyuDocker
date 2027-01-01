package store

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

// Command and entryPoint belong to the administrative contract only.
type AdminTemplate struct {
	model.Template
	Status     string   `json:"status"`
	Command    []string `json:"command"`
	EntryPoint []string `json:"entryPoint"`
}

func (db *DB) AdminTemplates(ctx context.Context, tenant, project, id string) ([]AdminTemplate, error) {
	query := `SELECT ` + templateColumns + ` FROM environment_templates WHERE tenant_id=$1 AND project_id=$2 AND id=$3 ORDER BY version DESC`
	args := []any{tenant, project}
	if id == "" {
		query = `SELECT * FROM (SELECT DISTINCT ON (id) ` + templateColumns + ` FROM environment_templates WHERE tenant_id=$1 AND project_id=$2 ORDER BY id,version DESC) t WHERE status<>'DEPRECATED' ORDER BY status,name,id`
	} else {
		args = append(args, id)
	}
	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AdminTemplate{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, AdminTemplate{Template: t, Status: t.Status, Command: t.Command, EntryPoint: t.EntryPoint})
	}
	return items, rows.Err()
}

var safeVar = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,127}$`)

func (t *AdminTemplate) validate() error {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || len(t.Name) > 255 || len(t.Description) > 2048 || strings.ContainsRune(t.Name+t.Description, 0) ||
		!model.ToolImageValid(t.Image) || (t.PullPolicy != "IF_NOT_PRESENT" && t.PullPolicy != "ALWAYS") ||
		(t.Status != "ACTIVE" && t.Status != "DISABLED") {
		return ErrInvalid
	}
	if t.RunAs == "" {
		t.RunAs = "101:101"
	}
	ids := strings.Split(t.RunAs, ":")
	if len(ids) != 2 {
		return ErrInvalid
	}
	for _, s := range ids {
		n, err := strconv.ParseUint(s, 10, 31)
		if err != nil || n == 0 {
			return ErrInvalid
		}
	}
	if dir := t.VolumePath; dir != "" {
		parts := strings.Split(dir, "/")
		if !strings.HasPrefix(dir, "/") || !model.ToolPathValid(dir[1:]) ||
			slices.Contains([]string{"bin", "boot", "dev", "etc", "lib", "lib64", "proc", "run", "sbin", "sys", "tmp"}, parts[1]) {
			return ErrInvalid
		}
	}
	if len(t.Command)+len(t.EntryPoint) > 128 || len(t.AllowedEnv) > 128 {
		return ErrInvalid
	}
	for _, args := range [][]string{t.Command, t.EntryPoint} {
		for i, arg := range args {
			if len(arg) > 4096 || strings.ContainsRune(arg, 0) || i == 0 && strings.TrimSpace(arg) == "" {
				return ErrInvalid
			}
		}
	}
	for i, v := range t.AllowedEnv {
		key := strings.ToUpper(v)
		if !safeVar.MatchString(v) || slices.Contains(t.AllowedEnv[:i], v) || strings.HasPrefix(key, "MYSQL_") || strings.HasPrefix(key, "POSTGRES_") ||
			key == "PGDATA" || strings.Contains(key, "PASSWORD") || strings.Contains(key, "SECRET") || strings.Contains(key, "TOKEN") {
			return ErrInvalid
		}
	}
	if t.Command == nil {
		t.Command = []string{}
	}
	if t.EntryPoint == nil {
		t.EntryPoint = []string{}
	}
	if t.Ports == nil {
		t.Ports = []model.Port{}
	}
	if t.AllowedEnv == nil {
		t.AllowedEnv = []string{}
	}
	p := t.ResourcePolicy
	if p.MinCPU > p.MaxCPU || p.MaxCPU > 8000 || p.MaxCPU%100 != 0 || p.MinMemory > p.MaxMemory || p.MaxMemory > 32768 ||
		p.MinDisk < 1 || p.MaxDisk > 200 || p.MinDisk > p.MaxDisk {
		return ErrInvalid
	}
	v := model.ResourceValues{CPUMilli: p.MinCPU, MemoryMiB: p.MinMemory}
	r := model.CreateEnvironmentRequest{Name: "validation", TemplateID: "template", Ports: t.Ports, HealthCheck: t.HealthCheck,
		Resources: model.Resources{Requests: v, Limits: v}}
	r.Resources.Limits.PIDs = p.DefaultPIDs
	r.ApplyDefaults()
	if r.Validate() != nil {
		return ErrInvalid
	}
	return nil
}

func (db *DB) SaveTemplate(ctx context.Context, tx pgx.Tx, tenant, project, id string, t *AdminTemplate, remove bool) error {
	if id == "" {
		id = identity.New("tpl")
		t.Version = 0
	} else {
		var version int64
		var status string
		if err := tx.QueryRow(ctx, `SELECT version,status FROM environment_templates WHERE tenant_id=$1 AND project_id=$2 AND id=$3 ORDER BY version DESC LIMIT 1 FOR UPDATE`, tenant, project, id).Scan(&version, &status); err != nil {
			return err
		}
		if version != t.Version || status == "DEPRECATED" {
			return ErrVersion
		}
		if _, err := tx.Exec(ctx, `UPDATE environment_templates SET status='DEPRECATED' WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND status<>'DEPRECATED'`, tenant, project, id); err != nil {
			return err
		}
		if remove {
			return nil
		}
	}
	t.ID, t.ProjectID, t.Version = id, project, t.Version+1
	if err := t.validate(); err != nil {
		return err
	}
	p := t.ResourcePolicy
	security := map[string]any{"runAs": t.RunAs, "volumePath": t.VolumePath, "entryPoint": t.EntryPoint, "runAsNonRoot": true}
	_, err := tx.Exec(ctx, `INSERT INTO environment_templates(tenant_id,project_id,id,version,name,description,status,image_ref,pull_policy,command,ports,
		security_policy,parameter_schema,health_check,min_cpu_milli,max_cpu_milli,default_cpu_milli,min_memory_mib,max_memory_mib,default_memory_mib,
		min_ephemeral_disk_gib,max_ephemeral_disk_gib,default_ephemeral_disk_gib,default_pids_limit,created_by)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$15,$17,$18,$17,$19,$20,$19,$21,'console:admin')`,
		tenant, project, id, t.Version, t.Name, t.Description, t.Status, t.Image, t.PullPolicy, t.Command, t.Ports, security, map[string]any{"allowedEnv": t.AllowedEnv},
		t.HealthCheck, p.MinCPU, p.MaxCPU, p.MinMemory, p.MaxMemory, p.MinDisk, p.MaxDisk, p.DefaultPIDs)
	return err
}
