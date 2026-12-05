-- name: CreateOperator :one
INSERT INTO operators (id, operator_key, name, role, category, description, supported_labels, io_spec, depends_on)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetOperatorByID :one
SELECT * FROM operators WHERE id = $1;

-- name: GetOperatorByKey :one
SELECT * FROM operators WHERE operator_key = $1;

-- name: ListOperators :many
SELECT * FROM operators
WHERE (sqlc.narg('role')::varchar IS NULL OR role = sqlc.narg('role'))
ORDER BY CASE role WHEN 'base_ai' THEN 0 WHEN 'task_ai' THEN 1 ELSE 2 END, created_at DESC;

-- name: UpdateOperator :one
UPDATE operators
SET name = $2,
    role = $3,
    category = $4,
    description = $5,
    supported_labels = $6,
    io_spec = $7,
    depends_on = $8,
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: DeleteOperator :exec
DELETE FROM operators WHERE id = $1;

-- name: DeleteOperatorVersion :exec
DELETE FROM operator_versions WHERE id = $1;

-- name: ListCamerasUsingOperatorVersion :many
SELECT c.id AS camera_id, c.name AS camera_name
FROM camera_pipelines p
JOIN cameras c ON c.id = p.camera_id
WHERE p.required_operator_version_ids @> $1::uuid[];

-- name: CreateOperatorVersion :one
INSERT INTO operator_versions (
    id, operator_id, version, arch, accelerator, runtime_api_version,
    artifact_object_key, artifact_sha256, artifact_size_bytes,
    manifest_json, params_schema, default_params,
    base_vram_mb, per_stream_vram_mb, status
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
RETURNING *;

-- name: GetOperatorVersionByID :one
SELECT * FROM operator_versions WHERE id = $1;

-- name: GetOperatorVersionByUniqueKey :one
SELECT * FROM operator_versions
WHERE operator_id = $1 AND version = $2 AND arch = $3 AND accelerator = $4;

-- name: UpdateOperatorVersionArtifact :one
UPDATE operator_versions
SET runtime_api_version = $2,
    artifact_object_key = $3,
    artifact_sha256 = $4,
    artifact_size_bytes = $5,
    manifest_json = $6,
    params_schema = $7,
    default_params = $8,
    base_vram_mb = $9,
    per_stream_vram_mb = $10,
    status = $11,
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: ListOperatorVersionsByOperator :many
SELECT * FROM operator_versions
WHERE operator_id = $1
ORDER BY created_at DESC;

-- name: ListAllOperatorVersions :many
SELECT * FROM operator_versions
ORDER BY created_at DESC;

-- name: ListActiveOperatorVersionsByKey :many
SELECT ov.*
FROM operator_versions ov
JOIN operators o ON o.id = ov.operator_id
WHERE o.operator_key = $1 AND ov.status = 'active'
ORDER BY ov.created_at DESC;

-- name: UpdateOperatorVersion :one
UPDATE operator_versions
SET status = $2,
    default_params = $3,
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: ListOperatorVersionStats30d :many
SELECT
    ov.id AS operator_version_id,
    COUNT(a.id)::bigint AS total_alarms,
    COUNT(a.id) FILTER (WHERE a.handle_status = 'confirmed')::bigint AS confirmed_count,
    COUNT(a.id) FILTER (WHERE a.handle_status = 'false_positive')::bigint AS false_positive_count,
    COUNT(a.id) FILTER (WHERE a.handle_status IN ('confirmed', 'false_positive', 'ignored'))::bigint AS handled_count
FROM operator_versions ov
LEFT JOIN alarms a
    ON a.operator_version_id = ov.id
   AND a.triggered_at >= NOW() - INTERVAL '30 days'
WHERE ov.operator_id = $1
GROUP BY ov.id;
