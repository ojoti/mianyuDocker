package store

import (
	"context"
	"fmt"

	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

const templateColumns = `id, project_id, name, COALESCE(description,''), version,
	CASE WHEN image_digest IS NULL THEN image_ref ELSE split_part(image_ref,'@',1)||'@'||image_digest END,
	ports,health_check,COALESCE(parameter_schema->'allowedEnv','[]'::jsonb),pull_policy,
	min_cpu_milli,max_cpu_milli,min_memory_mib,max_memory_mib,min_ephemeral_disk_gib,max_ephemeral_disk_gib,default_pids_limit,command,
	COALESCE(security_policy->>'volumePath',''),COALESCE(security_policy->>'runAs','101:101'),COALESCE(security_policy->'entryPoint','[]'::jsonb),status`

func scanTemplate(row scanner) (model.Template, error) {
	var t model.Template
	p := &t.ResourcePolicy
	err := row.Scan(&t.ID, &t.ProjectID, &t.Name, &t.Description, &t.Version, &t.Image, &t.Ports, &t.HealthCheck,
		&t.AllowedEnv, &t.PullPolicy, &p.MinCPU, &p.MaxCPU, &p.MinMemory, &p.MaxMemory, &p.MinDisk, &p.MaxDisk, &p.DefaultPIDs, &t.Command,
		&t.VolumePath, &t.RunAs, &t.EntryPoint, &t.Status)
	return t, err
}

func (db *DB) ListTemplates(ctx context.Context, tenantID, projectID string) ([]model.Template, error) {
	rows, err := db.Pool.Query(ctx, `SELECT DISTINCT ON (id) `+templateColumns+` FROM environment_templates
		WHERE tenant_id=$1 AND project_id=$2 AND status='ACTIVE' ORDER BY id,version DESC`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []model.Template{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, t)
	}
	return items, rows.Err()
}

func resolveTemplate(ctx context.Context, q queryer, tenant, project string, req model.CreateEnvironmentRequest, existing bool) (model.EnvironmentSpec, error) {
	t, err := scanTemplate(q.QueryRow(ctx, `SELECT `+templateColumns+` FROM environment_templates
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND (status='ACTIVE' OR ($5 AND version=$4)) AND ($4::bigint=0 OR version=$4)
		ORDER BY version DESC LIMIT 1 FOR SHARE`, tenant, project, req.TemplateID, req.TemplateVersion, existing))
	if err != nil {
		return model.EnvironmentSpec{}, fmt.Errorf("template: %w", err)
	}
	spec, err := t.Resolve(req)
	if err != nil {
		return spec, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	return spec, nil
}
