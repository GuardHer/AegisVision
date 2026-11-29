package postgres

import (
	"io/fs"
	"strings"
	"testing"

	"aegisvision/backend/migrations"
)

func TestMigration00003_ContainsRequiredTablesAndConstraints(t *testing.T) {
	raw, err := fs.ReadFile(migrations.FS, "00003_operator_runtime_dag.sql")
	if err != nil {
		t.Fatalf("expected 00003_operator_runtime_dag.sql in migrations.FS: %v", err)
	}
	sqlText := string(raw)

	requiredTokens := []string{
		"CREATE TABLE operators",
		"CREATE TABLE operator_versions",
		"CREATE TABLE behavior_templates",
		"CREATE TABLE node_operator_deployments",
		"CREATE TABLE camera_pipelines",
		"CREATE TABLE camera_pipeline_tasks",
		"CREATE TABLE camera_rules",
		"auto_deploy_operators",
		"uq_active_pipeline_cam",
		"DROP TABLE IF EXISTS inference_tasks",
		"DROP TABLE IF EXISTS roi_algorithm_rules",
		"DROP TABLE IF EXISTS algorithm_versions",
		"DROP TABLE IF EXISTS algorithms",
		"no_helmet_check",
		"smoking_check",
		"person_count",
		"absence_check",
		"forklift_proximity",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(sqlText, tok) {
			t.Errorf("migration 00003 missing required token %q", tok)
		}
	}
}
