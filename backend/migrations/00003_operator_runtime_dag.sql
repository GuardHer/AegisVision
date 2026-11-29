-- +goose Up
-- +goose StatementBegin

-- 1. 算子目录（基础算法 base_ai / 专项识别 task_ai / 逻辑融合 logic）
CREATE TABLE operators (
    id UUID PRIMARY KEY,
    operator_key VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    role VARCHAR(16) NOT NULL CHECK (role IN ('base_ai', 'task_ai', 'logic')),
    category VARCHAR(64) NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    supported_labels JSONB NOT NULL DEFAULT '[]'::jsonb,
    io_spec JSONB NOT NULL DEFAULT '{"inputs":[],"outputs":[]}'::jsonb,
    depends_on JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_operators_role ON operators (role);

-- 2. 算子版本包（存 MinIO/S3，含硬件约束、显存预估与自描述 params_schema）
CREATE TABLE operator_versions (
    id UUID PRIMARY KEY,
    operator_id UUID NOT NULL REFERENCES operators(id) ON DELETE RESTRICT,
    version VARCHAR(64) NOT NULL,
    arch VARCHAR(32) NOT NULL DEFAULT 'any' CHECK (arch IN ('amd64', 'arm64', 'any')),
    accelerator VARCHAR(32) NOT NULL DEFAULT 'any' CHECK (accelerator IN ('nvidia_cuda', 'cpu', 'ascend_npu', 'rknn', 'any')),
    runtime_api_version VARCHAR(32) NOT NULL DEFAULT '1.0',
    artifact_object_key TEXT NOT NULL DEFAULT '',
    artifact_sha256 VARCHAR(64) NOT NULL DEFAULT '',
    artifact_size_bytes BIGINT NOT NULL DEFAULT 0,
    manifest_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    params_schema JSONB NOT NULL DEFAULT '[]'::jsonb,
    default_params JSONB NOT NULL DEFAULT '{}'::jsonb,
    base_vram_mb INT NOT NULL DEFAULT 0,
    per_stream_vram_mb INT NOT NULL DEFAULT 0,
    status VARCHAR(32) NOT NULL DEFAULT 'active' CHECK (status IN ('draft', 'active', 'deprecated')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (operator_id, version, arch, accelerator)
);

CREATE INDEX idx_operator_versions_operator_id ON operator_versions (operator_id);
CREATE INDEX idx_operator_versions_status ON operator_versions (status);

-- 3. 业务行为模板（供摄像头标准模式一键勾选，自动编译共享基础算子 DAG）
CREATE TABLE behavior_templates (
    id UUID PRIMARY KEY,
    template_key VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    icon VARCHAR(64) NOT NULL DEFAULT 'shield',
    dag_blueprint JSONB NOT NULL DEFAULT '{}'::jsonb,
    exposed_params JSONB NOT NULL DEFAULT '[]'::jsonb,
    default_rule_mode VARCHAR(32) NOT NULL DEFAULT 'anomaly_detect'
        CHECK (default_rule_mode IN ('anomaly_detect', 'count_threshold', 'absence_detect', 'sop_sequence')),
    output_labels JSONB NOT NULL DEFAULT '[]'::jsonb,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 4. 升级算力节点表：硬件画像、显存账本与自动按需拉取算子开关
ALTER TABLE agent_nodes
    DROP COLUMN IF EXISTS runtime_keys,
    DROP COLUMN IF EXISTS max_tasks,
    DROP COLUMN IF EXISTS running_tasks,
    ADD COLUMN arch VARCHAR(32) NOT NULL DEFAULT 'amd64',
    ADD COLUMN accelerator VARCHAR(32) NOT NULL DEFAULT 'cpu',
    ADD COLUMN gpu_model VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN cuda_version VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN runtime_api_version VARCHAR(32) NOT NULL DEFAULT '1.0',
    ADD COLUMN runtime_status VARCHAR(32) NOT NULL DEFAULT 'offline',
    ADD COLUMN vram_total_mb INT NOT NULL DEFAULT 0,
    ADD COLUMN vram_free_mb INT NOT NULL DEFAULT 0,
    ADD COLUMN vram_reserved_mb INT NOT NULL DEFAULT 0,
    ADD COLUMN max_video_streams INT NOT NULL DEFAULT 8,
    ADD COLUMN running_streams INT NOT NULL DEFAULT 0,
    ADD COLUMN auto_deploy_operators BOOLEAN NOT NULL DEFAULT FALSE;

-- 5. 节点算子部署期望态与实际态（带引用计数防误卸载）
CREATE TABLE node_operator_deployments (
    id UUID PRIMARY KEY,
    node_id VARCHAR(128) NOT NULL REFERENCES agent_nodes(node_id) ON DELETE CASCADE,
    operator_version_id UUID NOT NULL REFERENCES operator_versions(id) ON DELETE RESTRICT,
    desired_state VARCHAR(32) NOT NULL DEFAULT 'loaded' CHECK (desired_state IN ('loaded', 'unloaded')),
    actual_state VARCHAR(32) NOT NULL DEFAULT 'pending'
        CHECK (actual_state IN ('pending', 'downloading', 'loading', 'loaded', 'unloading', 'unloaded', 'failed')),
    deploy_source VARCHAR(16) NOT NULL DEFAULT 'manual' CHECK (deploy_source IN ('manual', 'auto')),
    ref_count INT NOT NULL DEFAULT 0,
    actual_vram_mb INT NOT NULL DEFAULT 0,
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (node_id, operator_version_id)
);

CREATE INDEX idx_node_op_deployments_node ON node_operator_deployments (node_id, actual_state);
CREATE INDEX idx_node_op_deployments_ver ON node_operator_deployments (operator_version_id);

-- 6. 单摄像头 DAG 管道配置（每路摄像头至多 1 条）
CREATE TABLE camera_pipelines (
    camera_id UUID PRIMARY KEY REFERENCES cameras(id) ON DELETE CASCADE,
    mode VARCHAR(16) NOT NULL DEFAULT 'standard' CHECK (mode IN ('standard', 'advanced')),
    dag_spec JSONB NOT NULL DEFAULT '{"target_fps":5,"nodes":[],"edges":[]}'::jsonb,
    required_operator_version_ids UUID[] NOT NULL DEFAULT ARRAY[]::uuid[],
    schedule_mode VARCHAR(32) NOT NULL DEFAULT 'auto' CHECK (schedule_mode IN ('auto', 'pinned')),
    pinned_node_id VARCHAR(128) NULL,
    config_version BIGINT NOT NULL DEFAULT 1,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 7. 单摄像头 DAG 调度执行任务（全局每路摄像头至多 1 个活跃运行任务）
CREATE TABLE camera_pipeline_tasks (
    id UUID PRIMARY KEY,
    camera_id UUID NOT NULL REFERENCES cameras(id) ON DELETE CASCADE,
    assigned_node_id VARCHAR(128) NULL REFERENCES agent_nodes(node_id) ON DELETE SET NULL,
    ingest_instance_id VARCHAR(128) NOT NULL DEFAULT '',
    desired_state VARCHAR(32) NOT NULL DEFAULT 'running' CHECK (desired_state IN ('running', 'stopped')),
    actual_state VARCHAR(32) NOT NULL DEFAULT 'pending'
        CHECK (actual_state IN ('pending', 'waiting_operators', 'running', 'reconnecting', 'failed', 'stopped')),
    lease_id UUID NULL,
    lease_expires_at TIMESTAMPTZ NULL,
    config_version BIGINT NOT NULL DEFAULT 1,
    last_frame_at TIMESTAMPTZ NULL,
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX uq_active_pipeline_cam
    ON camera_pipeline_tasks (camera_id)
    WHERE desired_state = 'running';

CREATE INDEX idx_pipeline_tasks_node ON camera_pipeline_tasks (assigned_node_id, actual_state);

-- 8. 摄像头业务规则表（对接平台侧 aegis-ingest 规则引擎/排班/SOP 状态机）
CREATE TABLE camera_rules (
    id UUID PRIMARY KEY,
    camera_id UUID NOT NULL REFERENCES cameras(id) ON DELETE CASCADE,
    roi_id UUID NOT NULL REFERENCES camera_rois(id) ON DELETE CASCADE,
    behavior_template_id UUID NULL REFERENCES behavior_templates(id) ON DELETE SET NULL,
    pipeline_node_id VARCHAR(64) NOT NULL DEFAULT '',
    operator_version_id UUID NULL REFERENCES operator_versions(id) ON DELETE SET NULL,
    name VARCHAR(128) NOT NULL,
    rule_mode VARCHAR(32) NOT NULL
        CHECK (rule_mode IN ('anomaly_detect', 'count_threshold', 'absence_detect', 'sop_sequence')),
    params JSONB NOT NULL DEFAULT '{}'::jsonb,
    node_params_override JSONB NOT NULL DEFAULT '{}'::jsonb,
    schedule_id UUID NULL REFERENCES arming_schedules(id) ON DELETE SET NULL,
    record_video BOOLEAN NOT NULL DEFAULT FALSE,
    video_pre_seconds INT NOT NULL DEFAULT 5,
    video_post_seconds INT NOT NULL DEFAULT 5,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_camera_rules_cam_enabled ON camera_rules (camera_id, enabled);
CREATE INDEX idx_camera_rules_op_ver ON camera_rules (operator_version_id);

-- 9. 重建 rule_alarm_channels、更新 alarms 与 sop_cycles 外键至 camera_rules / operator_versions
DROP TABLE IF EXISTS rule_alarm_channels;
CREATE TABLE rule_alarm_channels (
    rule_id UUID NOT NULL REFERENCES camera_rules(id) ON DELETE CASCADE,
    channel_id UUID NOT NULL REFERENCES alarm_channels(id) ON DELETE CASCADE,
    PRIMARY KEY (rule_id, channel_id)
);

DROP INDEX IF EXISTS idx_alarms_algo_handle;
ALTER TABLE alarms
    DROP COLUMN IF EXISTS rule_id,
    DROP COLUMN IF EXISTS algorithm_version_id,
    ADD COLUMN rule_id UUID NULL REFERENCES camera_rules(id) ON DELETE SET NULL,
    ADD COLUMN operator_version_id UUID NULL REFERENCES operator_versions(id) ON DELETE SET NULL,
    ADD COLUMN pipeline_node_id VARCHAR(64) NOT NULL DEFAULT '';

CREATE INDEX idx_alarms_op_ver_handle ON alarms (operator_version_id, handle_status, triggered_at DESC);

DROP INDEX IF EXISTS idx_sop_cycles_rule_time;
ALTER TABLE sop_cycles
    DROP COLUMN IF EXISTS rule_id,
    DROP COLUMN IF EXISTS algorithm_version_id,
    ADD COLUMN rule_id UUID NULL REFERENCES camera_rules(id) ON DELETE CASCADE,
    ADD COLUMN operator_version_id UUID NULL REFERENCES operator_versions(id) ON DELETE SET NULL;

CREATE INDEX idx_sop_cycles_rule_time ON sop_cycles (rule_id, ended_at DESC);

-- 10. 清理旧方案表
DROP TABLE IF EXISTS inference_tasks;
DROP TABLE IF EXISTS roi_algorithm_rules;
DROP TABLE IF EXISTS algorithm_versions;
DROP TABLE IF EXISTS algorithms;

-- 11. 预置 5 个常用行为模板（开箱即用）
INSERT INTO behavior_templates (id, template_key, name, description, icon, dag_blueprint, exposed_params, default_rule_mode, output_labels, enabled)
VALUES
    (
        '00000000-0000-7000-8000-000000000101',
        'no_helmet_check',
        '未佩戴安全帽检测',
        '自动复用人体检测基础算法，对区域内人员头部进行安全帽佩戴识别',
        'helmet',
        '{"nodes":[{"alias":"person","operator_key":"person_det"},{"alias":"helmet","operator_key":"helmet_cls","emit_output":true}],"edges":[{"from":"person","from_port":"detections","to":"helmet","to_port":"persons","filter_labels":["person"]}]}'::jsonb,
        '["conf_threshold","head_crop_ratio","target_fps"]'::jsonb,
        'anomaly_detect',
        '["no_helmet"]'::jsonb,
        TRUE
    ),
    (
        '00000000-0000-7000-8000-000000000102',
        'smoking_check',
        '违规抽烟检测',
        '自动复用人体检测基础算法，对人员上半身区域进行抽烟行为识别',
        'smoking',
        '{"nodes":[{"alias":"person","operator_key":"person_det"},{"alias":"smoking","operator_key":"smoking_cls","emit_output":true}],"edges":[{"from":"person","from_port":"detections","to":"smoking","to_port":"persons","filter_labels":["person"]}]}'::jsonb,
        '["conf_threshold","upper_body_ratio","target_fps"]'::jsonb,
        'anomaly_detect',
        '["smoking"]'::jsonb,
        TRUE
    ),
    (
        '00000000-0000-7000-8000-000000000103',
        'person_count',
        '区域人数统计与超员告警',
        '基于人体检测基础算法实时统计指定区域内人员数量，支持超员/少员告警',
        'users',
        '{"nodes":[{"alias":"person","operator_key":"person_det","emit_output":true}],"edges":[]}'::jsonb,
        '["conf_threshold","min_box_height_px","target_fps"]'::jsonb,
        'count_threshold',
        '["person"]'::jsonb,
        TRUE
    ),
    (
        '00000000-0000-7000-8000-000000000104',
        'absence_check',
        '关键工位人员离岗检测',
        '基于人体检测基础算法监控工位是否在岗，断流自动停表防止误报',
        'clock',
        '{"nodes":[{"alias":"person","operator_key":"person_det","emit_output":true}],"edges":[]}'::jsonb,
        '["conf_threshold","target_fps"]'::jsonb,
        'absence_detect',
        '["person"]'::jsonb,
        TRUE
    ),
    (
        '00000000-0000-7000-8000-000000000105',
        'forklift_proximity',
        '人车近距安全预警',
        '联合人体检测与叉车检测基础算法，由空间距离逻辑算子判定人车过近风险',
        'warning',
        '{"nodes":[{"alias":"person","operator_key":"person_det"},{"alias":"vehicle","operator_key":"vehicle_det"},{"alias":"dist","operator_key":"person_vehicle_dist","emit_output":true}],"edges":[{"from":"person","from_port":"detections","to":"dist","to_port":"persons","filter_labels":["person"]},{"from":"vehicle","from_port":"detections","to":"dist","to_port":"vehicles","filter_labels":["forklift","vehicle"]}]}'::jsonb,
        '["min_distance_norm","target_fps"]'::jsonb,
        'anomaly_detect',
        '["forklift_proximity"]'::jsonb,
        TRUE
    )
ON CONFLICT (template_key) DO NOTHING;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS rule_alarm_channels;
DROP TABLE IF EXISTS camera_rules;
DROP TABLE IF EXISTS camera_pipeline_tasks;
DROP TABLE IF EXISTS camera_pipelines;
DROP TABLE IF EXISTS node_operator_deployments;
DROP TABLE IF EXISTS behavior_templates;
DROP TABLE IF EXISTS operator_versions;
DROP TABLE IF EXISTS operators;
-- +goose StatementEnd
