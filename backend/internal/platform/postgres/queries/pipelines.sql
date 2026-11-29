-- name: UpsertCameraPipeline :one
INSERT INTO camera_pipelines (
    camera_id, mode, dag_spec, required_operator_version_ids,
    schedule_mode, pinned_node_id, config_version, enabled
)
VALUES ($1, $2, $3, $4, $5, $6, 1, $7)
ON CONFLICT (camera_id) DO UPDATE SET
    mode = EXCLUDED.mode,
    dag_spec = EXCLUDED.dag_spec,
    required_operator_version_ids = EXCLUDED.required_operator_version_ids,
    schedule_mode = EXCLUDED.schedule_mode,
    pinned_node_id = EXCLUDED.pinned_node_id,
    config_version = camera_pipelines.config_version + 1,
    enabled = EXCLUDED.enabled,
    updated_at = NOW()
RETURNING *;

-- name: GetCameraPipelineByCameraID :one
SELECT * FROM camera_pipelines WHERE camera_id = $1;

-- name: ListEnabledCameraPipelines :many
SELECT * FROM camera_pipelines
WHERE enabled = TRUE
ORDER BY camera_id ASC;

-- name: ListAllCameraPipelines :many
SELECT * FROM camera_pipelines
ORDER BY updated_at DESC;

-- name: DeleteCameraPipeline :exec
DELETE FROM camera_pipelines WHERE camera_id = $1;

-- name: ListCamerasUsingOperatorOnNode :many
SELECT
    c.id AS camera_id,
    c.name AS camera_name
FROM camera_pipeline_tasks t
JOIN camera_pipelines p ON p.camera_id = t.camera_id
JOIN cameras c ON c.id = t.camera_id
WHERE t.assigned_node_id = $1
  AND t.desired_state = 'running'
  AND $2 = ANY(p.required_operator_version_ids)
ORDER BY c.name ASC;
