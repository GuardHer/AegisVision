-- name: UpsertAgentNode :one
INSERT INTO agent_nodes (
    node_id, hostname, ip_addr, status, meta,
    arch, accelerator, gpu_model, cuda_version, runtime_api_version, runtime_status,
    vram_total_mb, vram_free_mb, max_video_streams, running_streams, last_heartbeat_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, NOW())
ON CONFLICT (node_id) DO UPDATE SET
    hostname = EXCLUDED.hostname,
    ip_addr = EXCLUDED.ip_addr,
    status = CASE WHEN agent_nodes.status = 'draining' THEN 'draining' ELSE EXCLUDED.status END,
    meta = EXCLUDED.meta,
    arch = EXCLUDED.arch,
    accelerator = EXCLUDED.accelerator,
    gpu_model = EXCLUDED.gpu_model,
    cuda_version = EXCLUDED.cuda_version,
    runtime_api_version = EXCLUDED.runtime_api_version,
    runtime_status = EXCLUDED.runtime_status,
    vram_total_mb = EXCLUDED.vram_total_mb,
    vram_free_mb = EXCLUDED.vram_free_mb,
    max_video_streams = EXCLUDED.max_video_streams,
    running_streams = EXCLUDED.running_streams,
    last_heartbeat_at = NOW(),
    updated_at = NOW()
RETURNING *;

-- name: GetAgentNodeByID :one
SELECT * FROM agent_nodes WHERE node_id = $1;

-- name: ListAgentNodes :many
SELECT * FROM agent_nodes ORDER BY node_id ASC;

-- name: UpdateAgentNodeConfig :one
UPDATE agent_nodes
SET status = COALESCE(sqlc.narg('status')::varchar, status),
    auto_deploy_operators = COALESCE(sqlc.narg('auto_deploy_operators')::boolean, auto_deploy_operators),
    updated_at = NOW()
WHERE node_id = $1
RETURNING *;

-- name: UpdateAgentNodeReservedVRAM :exec
UPDATE agent_nodes
SET vram_reserved_mb = $2,
    updated_at = NOW()
WHERE node_id = $1;

-- name: DeleteAgentNode :exec
DELETE FROM agent_nodes WHERE node_id = $1;

-- name: UpdateAgentNodeHeartbeat :exec
UPDATE agent_nodes
SET running_streams = $2,
    vram_total_mb = $3,
    vram_free_mb = $4,
    runtime_status = $5,
    meta = COALESCE(agent_nodes.meta, '{}'::jsonb) || sqlc.arg('meta')::jsonb,
    status = CASE WHEN status = 'offline' THEN 'online' ELSE status END,
    last_heartbeat_at = NOW(),
    updated_at = NOW()
WHERE node_id = $1;

-- name: CreateCameraPipelineTask :one
INSERT INTO camera_pipeline_tasks (
    id, camera_id, desired_state, actual_state, config_version
)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetCameraPipelineTaskByID :one
SELECT * FROM camera_pipeline_tasks WHERE id = $1;

-- name: GetActivePipelineTaskByCameraID :one
SELECT * FROM camera_pipeline_tasks
WHERE camera_id = $1 AND desired_state = 'running'
LIMIT 1;

-- name: ListCameraPipelineTasks :many
SELECT
    t.*,
    COALESCE(c.name, '')::text AS camera_name,
    COALESCE(p.mode, 'standard')::text AS pipeline_mode,
    COALESCE(p.dag_spec, '{}'::jsonb) AS dag_spec
FROM camera_pipeline_tasks t
LEFT JOIN cameras c ON c.id = t.camera_id
LEFT JOIN camera_pipelines p ON p.camera_id = t.camera_id
ORDER BY t.created_at DESC;

-- name: ListRunningCameraPipelineTasks :many
SELECT * FROM camera_pipeline_tasks
WHERE desired_state = 'running'
ORDER BY created_at ASC;

-- name: UpdateCameraPipelineTaskAssignment :one
UPDATE camera_pipeline_tasks
SET assigned_node_id = $2,
    ingest_instance_id = $3,
    lease_id = $4,
    lease_expires_at = $5,
    config_version = $6,
    actual_state = $7,
    error_message = $8,
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: UpdateCameraPipelineTaskState :exec
UPDATE camera_pipeline_tasks
SET actual_state = $2,
    error_message = $3,
    updated_at = NOW()
WHERE id = $1;

-- name: UpdateCameraPipelineTaskLastFrame :exec
UPDATE camera_pipeline_tasks
SET last_frame_at = $2,
    updated_at = NOW()
WHERE id = $1;

-- name: StopCameraPipelineTask :exec
UPDATE camera_pipeline_tasks
SET desired_state = 'stopped',
    actual_state = 'stopped',
    updated_at = NOW()
WHERE id = $1;

-- name: ResetCameraPipelineTaskForReschedule :one
UPDATE camera_pipeline_tasks
SET assigned_node_id = NULL,
    actual_state = 'pending',
    lease_id = NULL,
    lease_expires_at = NULL,
    error_message = '',
    updated_at = NOW()
WHERE id = $1
RETURNING *;
