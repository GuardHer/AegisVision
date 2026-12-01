-- name: UpsertNodeOperatorDeployment :one
INSERT INTO node_operator_deployments (
    id, node_id, operator_version_id, desired_state, actual_state, deploy_source, error_message
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (node_id, operator_version_id) DO UPDATE SET
    desired_state = EXCLUDED.desired_state,
    deploy_source = CASE
        WHEN EXCLUDED.deploy_source = 'manual' THEN 'manual'
        ELSE node_operator_deployments.deploy_source
    END,
    actual_state = CASE
        WHEN EXCLUDED.desired_state = 'loaded' AND node_operator_deployments.actual_state = 'loaded' THEN 'loaded'
        WHEN EXCLUDED.desired_state = 'unloaded' AND node_operator_deployments.actual_state = 'unloaded' THEN 'unloaded'
        ELSE EXCLUDED.actual_state
    END,
    error_message = EXCLUDED.error_message,
    updated_at = NOW()
RETURNING *;

-- name: GetNodeOperatorDeployment :one
SELECT * FROM node_operator_deployments
WHERE node_id = $1 AND operator_version_id = $2;

-- name: ListNodeOperatorDeploymentsByNode :many
SELECT
    d.*,
    o.operator_key,
    o.name AS operator_name,
    o.role AS operator_role,
    ov.version AS operator_version,
    ov.base_vram_mb,
    ov.per_stream_vram_mb,
    ov.arch,
    ov.accelerator
FROM node_operator_deployments d
JOIN operator_versions ov ON ov.id = d.operator_version_id
JOIN operators o ON o.id = ov.operator_id
WHERE d.node_id = $1
ORDER BY d.updated_at DESC;

-- name: ListAllNodeOperatorDeployments :many
SELECT * FROM node_operator_deployments
ORDER BY node_id, updated_at DESC;

-- name: UpdateNodeOperatorActualState :exec
UPDATE node_operator_deployments
SET actual_state = $3,
    ref_count = $4,
    actual_vram_mb = $5,
    error_message = $6,
    updated_at = NOW()
WHERE node_id = $1 AND operator_version_id = $2;

-- name: RequestNodeOperatorUnload :one
UPDATE node_operator_deployments
SET desired_state = 'unloaded',
    actual_state = CASE WHEN actual_state = 'unloaded' THEN 'unloaded' ELSE 'unloading' END,
    updated_at = NOW()
WHERE node_id = $1 AND operator_version_id = $2
RETURNING *;

-- name: CountLoadedNodesByOperatorVersion :many
SELECT
    operator_version_id,
    COUNT(*) FILTER (WHERE actual_state = 'loaded')::bigint AS loaded_nodes,
    COUNT(*) FILTER (WHERE desired_state = 'loaded')::bigint AS desired_nodes
FROM node_operator_deployments
GROUP BY operator_version_id;

-- name: DeleteNodeOperatorDeployment :exec
DELETE FROM node_operator_deployments
WHERE node_id = $1 AND operator_version_id = $2;

-- name: ListDeploymentsByOperatorVersion :many
SELECT
    d.*,
    n.status AS node_status,
    n.runtime_status AS node_runtime_status
FROM node_operator_deployments d
JOIN agent_nodes n ON n.node_id = d.node_id
WHERE d.operator_version_id = $1;

-- name: DeleteDeploymentsByOperatorVersion :exec
DELETE FROM node_operator_deployments
WHERE operator_version_id = $1;

-- name: ReconcileMissingUnloadedOperators :exec
UPDATE node_operator_deployments
SET actual_state = 'unloaded',
    ref_count = 0,
    actual_vram_mb = 0,
    error_message = '',
    updated_at = NOW()
WHERE node_id = $1
  AND desired_state = 'unloaded'
  AND actual_state != 'unloaded'
  AND NOT (operator_version_id = ANY($2::uuid[]));

-- name: ReconcileMissingLoadedOperators :exec
UPDATE node_operator_deployments
SET actual_state = 'pending',
    ref_count = 0,
    actual_vram_mb = 0,
    error_message = 'runtime restarted; pending re-deploy',
    updated_at = NOW()
WHERE node_id = $1
  AND desired_state = 'loaded'
  AND actual_state = 'loaded'
  AND NOT (operator_version_id = ANY($2::uuid[]));
