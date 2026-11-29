-- name: CreateBehaviorTemplate :one
INSERT INTO behavior_templates (
    id, template_key, name, description, icon,
    dag_blueprint, exposed_params, default_rule_mode, output_labels, enabled
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetBehaviorTemplateByID :one
SELECT * FROM behavior_templates WHERE id = $1;

-- name: GetBehaviorTemplateByKey :one
SELECT * FROM behavior_templates WHERE template_key = $1;

-- name: ListBehaviorTemplates :many
SELECT * FROM behavior_templates ORDER BY created_at ASC;

-- name: UpdateBehaviorTemplate :one
UPDATE behavior_templates
SET name = $2,
    description = $3,
    icon = $4,
    dag_blueprint = $5,
    exposed_params = $6,
    default_rule_mode = $7,
    output_labels = $8,
    enabled = $9,
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: DeleteBehaviorTemplate :exec
DELETE FROM behavior_templates WHERE id = $1;
