import { http } from "@/utils/http";
import { getToken } from "@/utils/auth";
import type { NormalizedPoint } from "@/utils/videoRect";

export interface ApiEnvelope<T> {
  code: number;
  message: string;
  data: T;
}

export type OperatorRole = "base_ai" | "task_ai" | "logic";

export interface ParamOption {
  value: string | number | boolean;
  label: string | Record<string, string>;
  label_en?: string;
}

export interface ParamSpec {
  key: string;
  label: string | Record<string, string>;
  label_en?: string;
  description?: string | Record<string, string>;
  description_en?: string;
  type: "number" | "integer" | "boolean" | "string" | "select" | "multi_select";
  default?: any;
  min?: number;
  max?: number;
  step?: number;
  unit?: string;
  options?: ParamOption[];
  merge_strategy?: "min" | "max" | "or" | "override";
  group?: "basic" | "advanced";
}

export interface OperatorPortSpec {
  name: string;
  type: "image" | "detections" | "tracks" | "events" | string;
  labels?: string[];
  required?: boolean;
}

export interface OperatorIOSpec {
  inputs?: OperatorPortSpec[];
  outputs?: OperatorPortSpec[];
}

export interface OperatorDependencySpec {
  operator_key: string;
  min_version?: string;
  from_port?: string;
  to_port?: string;
  filter_labels?: string[];
}

export interface OperatorItem {
  id: string;
  operator_key: string;
  name: string;
  role: OperatorRole;
  category: string;
  description: string;
  supported_labels: string[];
  io_spec: OperatorIOSpec;
  depends_on: OperatorDependencySpec[];
  created_at: string;
}

export interface OperatorVersionStats30d {
  total_alarms: number;
  confirmed_count: number;
  false_positive_count: number;
  false_positive_rate: number;
}

export interface OperatorVersionItem {
  id: string;
  operator_id: string;
  version: string;
  arch: string;
  accelerator: string;
  runtime_api_version: string;
  artifact_object_key: string;
  artifact_sha256: string;
  artifact_size_bytes: number;
  manifest_json: Record<string, any>;
  params_schema: ParamSpec[];
  default_params: Record<string, any>;
  base_vram_mb: number;
  per_stream_vram_mb: number;
  status: "draft" | "active" | "deprecated";
  created_at: string;
  stats_30d?: OperatorVersionStats30d;
  loaded_nodes?: number;
  // Enriched fields from /api/v1/operator-versions
  operator_key?: string;
  operator_name?: string;
  role?: OperatorRole;
  supported_labels?: string[];
  io_spec?: OperatorIOSpec;
  depends_on?: OperatorDependencySpec[];
}

export interface BlueprintNodeSpec {
  alias: string;
  operator_key: string;
  emit_output?: boolean;
  default_params?: Record<string, any>;
}

export interface BlueprintEdgeSpec {
  from: string;
  from_port: string;
  to: string;
  to_port: string;
  filter_labels?: string[];
}

export interface BehaviorTemplateItem {
  id: string;
  template_key: string;
  name: string;
  description: string;
  icon: string;
  default_rule_mode: "anomaly_detect" | "count_threshold" | "absence_detect" | "sop_sequence";
  dag_blueprint: {
    target_fps?: number;
    nodes: BlueprintNodeSpec[];
    edges: BlueprintEdgeSpec[];
  };
  exposed_params?: Array<{ node_alias: string; param_key: string; label?: string }>;
  output_labels: string[];
  enabled: boolean;
  created_at: string;
}

export interface DAGNodeSpec {
  node_id: string;
  operator_version_id: string;
  operator_key?: string;
  operator_name?: string;
  role?: OperatorRole;
  params?: Record<string, any>;
  roi_ids?: string[];
  min_confidence?: number;
  max_fps?: number;
  emit_output: boolean;
  shared?: boolean;
  position_x?: number;
  position_y?: number;
}

export interface DAGEdgeSpec {
  from_node_id: string;
  from_port: string;
  to_node_id: string;
  to_port: string;
  filter_labels?: string[];
}

export interface DAGSpec {
  target_fps: number;
  nodes: DAGNodeSpec[];
  edges: DAGEdgeSpec[];
}

export interface CameraPipelineItem {
  id?: string;
  camera_id: string;
  mode: "standard" | "advanced";
  dag_spec: DAGSpec;
  required_operator_version_ids: string[];
  schedule_mode: "auto" | "pinned";
  pinned_node_id?: string | null;
  config_version: number;
  enabled: boolean;
  updated_at?: string;
}

export interface CompilePreviewResult {
  dag_spec: DAGSpec;
  required_operator_version_ids: string[];
  dedup_saved_count: number;
  shared_operator_keys: string[];
}

export interface ZoneTreeNode {
  id: string;
  parent_id?: string | null;
  name: string;
  code: string;
  zone_type: "factory" | "workshop" | "line" | "workstation";
  sort_order: number;
  description: string;
  camera_count: number;
  online_camera_count: number;
  children: ZoneTreeNode[];
}

export interface MonitorPresetItem {
  id: string;
  owner_user_id?: string | null;
  name: string;
  is_shared: boolean;
  grid_size: 1 | 4 | 9 | 16;
  camera_ids: string[];
  tour_interval_seconds: number;
  created_at: string;
}

export interface DashboardKPIs {
  today_alarms: number;
  yesterday_alarms: number;
  unhandled_alarms: number;
  confirmed_rate: number;
  false_positive_rate: number;
  today_sop_violations: number;
  sop_compliance_rate: number;
  cameras_online: number;
  cameras_total: number;
  nodes_online: number;
  nodes_total: number;
  running_tasks: number;
}

export interface DashboardOverview {
  kpis: DashboardKPIs;
  trend_7d: Array<{ date: string; safety_count: number; sop_count: number }>;
  top_zones: Array<{ zone_id?: string | null; zone_name: string; alarm_count: number }>;
  by_rule_mode: Array<{ rule_mode: string; count: number }>;
  recent_alerts: Array<{
    id: string;
    camera_id: string;
    camera_name: string;
    zone_id?: string | null;
    zone_name: string;
    rule_mode: string;
    title: string;
    severity: "info" | "warning" | "critical";
    handle_status: string;
    image_object_key: string;
    triggered_at: string;
  }>;
}

export interface CameraItem {
  id: string;
  name: string;
  location: string;
  rtsp_url: string;
  sub_stream_url: string;
  stream_path: string;
  codec_hint: string;
  status: string;
  enabled: boolean;
  zone_id?: string | null;
  workstation_code?: string;
  tags?: string[];
  last_online_at?: string | null;
  created_at: string;
}

export interface StreamTokenResponse {
  token: string;
  stream_path: string;
  whep_url: string;
  hls_url?: string;
  expires_in: number;
}

export interface CameraROIItem {
  id: string;
  camera_id: string;
  name: string;
  roi_type: "polygon" | "full_frame";
  points: NormalizedPoint[];
  enabled: boolean;
  color?: string;
}

export interface WeeklyWindow {
  days: number[];
  start: string;
  end: string;
}

export interface IncludeDateWindow {
  date: string;
  start?: string;
  end?: string;
}

export interface ArmingScheduleItem {
  id: string;
  name: string;
  description: string;
  timezone: string;
  weekly_windows: WeeklyWindow[];
  exclude_dates: string[];
  include_dates: IncludeDateWindow[];
  enabled: boolean;
  rule_count?: number;
  created_at: string;
}

export interface SOPStepSpec {
  step_id: string;
  name: string;
  labels: string[];
  roi_id?: string;
  min_confidence: number;
  hit_point?: string;
  min_dwell_frames?: number;
  max_wait_seconds?: number;
  required: boolean;
}

export interface SOPStepTraceItem {
  step_id: string;
  name: string;
  status: "pending" | "active" | "completed" | "skipped" | "violated";
  completed_at?: string | null;
  elapsed_ms?: number;
}

export interface SOPTrace {
  trigger_mode: string;
  violation_type: string;
  violated_step_id?: string;
  violated_step_name?: string;
  started_at: string;
  ended_at: string;
  duration_ms: number;
  steps: SOPStepTraceItem[];
}

export interface SOPRuleProgress {
  rule_id: string;
  rule_name: string;
  state: "idle" | "in_progress" | "rearm";
  current_step_index: number;
  steps: SOPStepTraceItem[];
}

export interface AnalyticsSummary {
  kpis: {
    total_alarms: number;
    safety_alarms: number;
    sop_alarms: number;
    confirmed_count: number;
    false_positive_count: number;
    false_positive_rate: number;
    sop_compliant_cycles: number;
    sop_violated_cycles: number;
    sop_compliance_rate: number;
    avg_sop_duration_ms: number;
  };
  trend: Array<{ bucket: string; safety_count: number; sop_count: number }>;
  by_zone: Array<{
    zone_id?: string | null;
    zone_name: string;
    safety_count: number;
    sop_count: number;
    confirmed_count: number;
    false_positive_count: number;
  }>;
  top_sop_steps: Array<{ step_name: string; violation_type: string; count: number }>;
  operator_precision: Array<{
    operator_version_id: string;
    operator_name: string;
    version: string;
    total_alarms: number;
    confirmed_count: number;
    false_positive_count: number;
    false_positive_rate: number;
  }>;
}

export interface CameraRuleItem {
  id: string;
  camera_id: string;
  roi_id: string;
  behavior_template_id?: string | null;
  pipeline_node_id: string;
  operator_version_id?: string | null;
  name: string;
  rule_mode: "anomaly_detect" | "count_threshold" | "absence_detect" | "sop_sequence";
  params: Record<string, any>;
  node_params_override: Record<string, any>;
  schedule_id?: string | null;
  record_video: boolean;
  video_pre_seconds: number;
  video_post_seconds: number;
  enabled: boolean;
}

export interface AgentNodeItem {
  node_id: string;
  hostname: string;
  ip_addr: string;
  arch: string;
  accelerator: string;
  gpu_model: string;
  cuda_version: string;
  runtime_api_version: string;
  runtime_status?: "ready" | "offline" | "degraded" | string;
  vram_total_mb: number;
  vram_used_mb: number;
  vram_free_mb: number;
  vram_reserved_mb: number;
  max_video_streams: number;
  running_streams: number;
  auto_deploy_operators: boolean;
  status: "online" | "offline" | "draining";
  meta: Record<string, any>;
  last_heartbeat_at?: string | null;
  loaded_operator_count?: number;
}

export interface NodeOperatorDeploymentItem {
  id: string;
  node_id: string;
  operator_version_id: string;
  desired_state: string;
  actual_state: string;
  deploy_source: "manual" | "auto" | string;
  ref_count: number;
  actual_vram_mb: number;
  error_message: string;
  operator_key?: string;
  operator_name?: string;
  operator_role?: OperatorRole;
  operator_version?: string;
  base_vram_mb?: number;
  per_stream_vram_mb?: number;
  arch?: string;
  accelerator?: string;
  using_cameras?: string[];
  updated_at?: string;
}

export interface NodeCompatibilityItem {
  node_id: string;
  hostname: string;
  status: string;
  arch: string;
  accelerator: string;
  gpu_model: string;
  vram_total_mb: number;
  vram_used_mb: number;
  vram_free_mb: number;
  vram_reserved_mb: number;
  auto_deploy_operators: boolean;
  compatible: boolean;
  estimated_add_vram_mb: number;
  loaded_version_ids: string[];
  missing_operator_ids: string[];
  reason: string;
}

export interface CameraPipelineTaskItem {
  id: string;
  camera_id: string;
  camera_name?: string;
  pipeline_mode?: string;
  dag_spec?: DAGSpec;
  assigned_node_id?: string | null;
  desired_state: string;
  actual_state: string;
  config_version: number;
  lease_expires_at?: string | null;
  last_frame_at?: string | null;
  error_message: string;
}

export interface GeometryPoint {
  x: number;
  y: number;
  score?: number;
  name?: string;
}

export interface DetectionBox {
  bbox: [number, number, number, number];
  label: string;
  confidence: number;
  track_id?: string;
  is_abnormal?: boolean;
  pipeline_node_id?: string;
  operator_version_id?: string;
  geometry_type?: "bbox" | "polygon" | "obb" | "keypoints" | string;
  points?: GeometryPoint[];
}

export interface AlarmItem {
  id: string;
  camera_id: string;
  zone_id?: string | null;
  roi_id?: string | null;
  rule_id?: string | null;
  operator_version_id?: string | null;
  pipeline_node_id?: string;
  rule_mode: string;
  title: string;
  severity: "info" | "warning" | "critical";
  triggered_at: string;
  detected_count: number;
  detections_snapshot: DetectionBox[];
  roi_snapshot: { id?: string; name?: string; roi_type?: string; points?: NormalizedPoint[] };
  image_object_key: string;
  video_object_key: string;
  video_status: "none" | "recording" | "ready" | "failed";
  handle_status: "unhandled" | "confirmed" | "false_positive" | "ignored";
  false_positive_reason?: string;
  sop_trace?: SOPTrace | null;
  handled_by?: string | null;
  handled_at?: string | null;
  handle_note: string;
}

export interface AlarmDeliveryItem {
  id: string;
  alarm_id: string;
  channel_id: string;
  channel_type: string;
  status: string;
  attempts: number;
  max_attempts: number;
  last_status_code: number;
  last_latency_ms: number;
  last_error: string;
  updated_at: string;
}

export interface ChannelRoutingRules {
  auto_route?: boolean;
  severities?: string[];
  zone_ids?: string[];
  rule_modes?: string[];
}

export interface AlarmChannelItem {
  id: string;
  name: string;
  channel_type: "webhook" | "wecom" | "dingtalk" | "sound_light" | string;
  config: Record<string, any>;
  routing_rules?: ChannelRoutingRules;
  enabled: boolean;
}

export interface UserItem {
  id: string;
  username: string;
  display_name: string;
  role: "admin" | "operator" | "viewer";
  enabled: boolean;
  all_zones_access?: boolean;
  last_login_at?: string | null;
}

export interface UserZonesScope {
  user_id: string;
  all_zones_access: boolean;
  zone_ids: string[];
}

export interface FalsePositiveSampleItem {
  alarm_id: string;
  camera_id: string;
  camera_name: string;
  zone_id?: string | null;
  zone_name: string;
  operator_version_id?: string | null;
  operator_name: string;
  operator_version: string;
  rule_mode: string;
  title: string;
  severity: "info" | "warning" | "critical";
  triggered_at: string;
  handled_at?: string | null;
  false_positive_reason: string;
  handle_note: string;
  detections_snapshot: DetectionBox[];
  roi_snapshot: Record<string, any>;
  image_url: string;
}

export interface AuditLogItem {
  id: string;
  actor_user_id?: string | null;
  actor_username: string;
  action: string;
  resource_type: string;
  resource_id: string;
  summary: string;
  detail: Record<string, any>;
  client_ip: string;
  request_id: string;
  created_at: string;
}

export interface PlatformSettings {
  platform_title: string;
  default_alarm_chime: boolean;
  popup_min_severity: "info" | "warning" | "critical";
  max_export_rows: number;
  default_timezone: string;
}

export interface SystemComponentHealth {
  name: string;
  status: "healthy" | "degraded" | "not_configured" | string;
  detail?: string;
  latency_ms: number;
}

export interface SystemHealthPayload {
  checked_at: string;
  components: SystemComponentHealth[];
  cluster: {
    nodes_online: number;
    nodes_total: number;
    running_tasks: number;
    cameras_online: number;
    cameras_total: number;
  };
}

// Operators, Versions & Behavior Templates
export const listOperators = (role?: OperatorRole | "") =>
  http.request<ApiEnvelope<OperatorItem[]>>("get", "/api/v1/operators", {
    params: role ? { role } : undefined
  });
export const createOperator = (data: Record<string, any>) =>
  http.request<ApiEnvelope<OperatorItem>>("post", "/api/v1/operators", { data });
export const updateOperator = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<OperatorItem>>("put", `/api/v1/operators/${id}`, { data });
export const deleteOperator = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/operators/${id}`);
export const listOperatorVersions = (operatorId: string) =>
  http.request<ApiEnvelope<OperatorVersionItem[]>>(
    "get",
    `/api/v1/operators/${operatorId}/versions`
  );
export const listAllOperatorVersions = () =>
  http.request<ApiEnvelope<OperatorVersionItem[]>>("get", "/api/v1/operator-versions");
export interface OperatorUploadPreviewItem {
  package_key: string;
  source_filename: string;
  operator_key: string;
  operator_name: string;
  version: string;
  role: OperatorRole;
  category: string;
  arch: string;
  accelerator: string;
  base_vram_mb: number;
  per_stream_vram_mb: number;
  size_bytes: number;
  sha256: string;
  status: "new" | "exists_same" | "conflict_unused" | "conflict_in_use" | "invalid";
  can_overwrite: boolean;
  existing_version_id?: string;
  reason?: string;
  params_schema?: ParamSpec[];
  default_params?: Record<string, any>;
}

export interface OperatorUploadPreviewResponse {
  total: number;
  new_count: number;
  exists_same_count: number;
  conflict_unused_count: number;
  conflict_in_use_count: number;
  invalid_count: number;
  items: OperatorUploadPreviewItem[];
}

export interface OperatorBatchUploadResultItem {
  package_key: string;
  source_filename: string;
  operator_key: string;
  operator_name: string;
  version: string;
  role: OperatorRole;
  arch: string;
  accelerator: string;
  action: "created" | "overwritten" | "skipped_same" | "failed";
  reason?: string;
  operator?: OperatorItem;
  version_record?: OperatorVersionItem;
}

export interface OperatorBatchUploadResponse {
  total: number;
  imported_count: number;
  skipped_count: number;
  failed_count: number;
  items: OperatorBatchUploadResultItem[];
}

export const uploadOperatorPackage = (file: File) => {
  const fd = new FormData();
  fd.append("file", file);
  return http.request<
    ApiEnvelope<{ operator: OperatorItem; version: OperatorVersionItem }>
  >("post", "/api/v1/operators/upload", {
    data: fd,
    headers: { "Content-Type": "multipart/form-data" },
    timeout: 180000
  });
};

export const previewOperatorPackages = (files: File[]) => {
  const fd = new FormData();
  for (const f of files) {
    fd.append("files", f);
  }
  return http.request<ApiEnvelope<OperatorUploadPreviewResponse>>(
    "post",
    "/api/v1/operators/upload/preview",
    {
      data: fd,
      headers: { "Content-Type": "multipart/form-data" },
      timeout: 300000
    }
  );
};

export const uploadOperatorPackagesBatch = (
  files: File[],
  options: { selectedKeys?: string[]; overwriteUnused?: boolean } = {}
) => {
  const fd = new FormData();
  for (const f of files) {
    fd.append("files", f);
  }
  if (options.selectedKeys) {
    fd.append("selected_keys", JSON.stringify(options.selectedKeys));
  }
  if (options.overwriteUnused) {
    fd.append("overwrite_unused", "true");
  }
  return http.request<ApiEnvelope<OperatorBatchUploadResponse>>(
    "post",
    "/api/v1/operators/upload/batch",
    {
      data: fd,
      headers: { "Content-Type": "multipart/form-data" },
      timeout: 600000
    }
  );
};
export const updateOperatorVersion = (
  versionId: string,
  data: { status: "draft" | "active" | "deprecated"; default_params?: Record<string, any> }
) =>
  http.request<ApiEnvelope<OperatorVersionItem>>(
    "patch",
    `/api/v1/operator-versions/${versionId}`,
    { data }
  );
export const deleteOperatorVersion = (versionId: string) =>
  http.request<ApiEnvelope<{ deleted: boolean }>>(
    "delete",
    `/api/v1/operator-versions/${versionId}`
  );
export interface RolloutAffectedCamera {
  camera_id: string;
  camera_name: string;
  mode: string;
  current_version: string;
  compatible: boolean;
  issues: string[];
}

export interface RolloutPreviewResponse {
  target_version_id: string;
  target_version: string;
  operator_key: string;
  operator_name: string;
  compatible: boolean;
  breaking_reasons: string[];
  added_params: ParamSpec[];
  removed_params: string[];
  affected_cameras: RolloutAffectedCamera[];
}

export const getOperatorVersionRolloutPreview = (versionId: string) =>
  http.request<ApiEnvelope<RolloutPreviewResponse>>(
    "get",
    `/api/v1/operator-versions/${versionId}/rollout-preview`
  );
export const rolloutOperatorVersion = (
  versionId: string,
  data?: { camera_ids?: string[]; param_overrides?: Record<string, any>; force?: boolean }
) =>
  http.request<
    ApiEnvelope<{
      target_version_id: string;
      updated_cameras: number;
      updated_rules: number;
      skipped_incompatible?: number;
    }>
  >("post", `/api/v1/operator-versions/${versionId}/rollout`, { data: data ?? {} });

export const listBehaviorTemplates = () =>
  http.request<ApiEnvelope<BehaviorTemplateItem[]>>("get", "/api/v1/behavior-templates");
export const createBehaviorTemplate = (data: Record<string, any>) =>
  http.request<ApiEnvelope<BehaviorTemplateItem>>("post", "/api/v1/behavior-templates", { data });
export const updateBehaviorTemplate = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<BehaviorTemplateItem>>("put", `/api/v1/behavior-templates/${id}`, {
    data
  });
export const deleteBehaviorTemplate = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/behavior-templates/${id}`);
export const syncBehaviorTemplate = (id: string) =>
  http.request<
    ApiEnvelope<{
      template_id: string;
      synced_cameras: number;
      updated_rules: number;
      skipped_advanced_cameras: number;
    }>
  >("post", `/api/v1/behavior-templates/${id}/sync`);

// Dashboard, Analytics, Arming Schedules, Spatial Zones & Monitor Tour Presets
export const getDashboardOverview = (tz = "Asia/Shanghai") =>
  http.request<ApiEnvelope<DashboardOverview>>("get", "/api/v1/dashboard/overview", {
    params: { tz }
  });

export const getAnalyticsSummary = (params: Record<string, any>) =>
  http.request<ApiEnvelope<AnalyticsSummary>>("get", "/api/v1/analytics/summary", { params });

export const exportAnalyticsCSVBlob = (params: Record<string, any>): Promise<Blob> =>
  http.request<Blob>("get", "/api/v1/analytics/export", {
    params,
    responseType: "blob",
    timeout: 60000
  });

export const listSchedules = () =>
  http.request<ApiEnvelope<ArmingScheduleItem[]>>("get", "/api/v1/schedules");
export const createSchedule = (data: Record<string, any>) =>
  http.request<ApiEnvelope<ArmingScheduleItem>>("post", "/api/v1/schedules", { data });
export const updateSchedule = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<ArmingScheduleItem>>("put", `/api/v1/schedules/${id}`, { data });
export const deleteSchedule = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/schedules/${id}`);

export const getZonesTree = () =>
  http.request<ApiEnvelope<ZoneTreeNode[]>>("get", "/api/v1/zones/tree");
export const createZone = (data: Record<string, any>) =>
  http.request<ApiEnvelope<ZoneTreeNode>>("post", "/api/v1/zones", { data });
export const updateZone = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<ZoneTreeNode>>("put", `/api/v1/zones/${id}`, { data });
export const deleteZone = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/zones/${id}`);

export const listMonitorPresets = () =>
  http.request<ApiEnvelope<MonitorPresetItem[]>>("get", "/api/v1/monitor/presets");
export const createMonitorPreset = (data: Record<string, any>) =>
  http.request<ApiEnvelope<MonitorPresetItem>>("post", "/api/v1/monitor/presets", { data });
export const updateMonitorPreset = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<MonitorPresetItem>>("put", `/api/v1/monitor/presets/${id}`, { data });
export const deleteMonitorPreset = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/monitor/presets/${id}`);

// Cameras, Stream Token, ROIs & Rules
export const listCameras = (zoneId?: string) =>
  http.request<ApiEnvelope<CameraItem[]>>("get", "/api/v1/cameras", {
    params: zoneId ? { zone_id: zoneId } : undefined
  });
export const batchUpdateCameras = (data: {
  camera_ids: string[];
  action: "enable" | "disable" | "move_zone" | "delete";
  zone_id?: string;
}) => http.request<ApiEnvelope<{ updated_count: number }>>("post", "/api/v1/cameras/batch", { data });
export const importCamerasCSV = (csv: string) =>
  http.request<ApiEnvelope<{ created_count: number; cameras: CameraItem[]; errors: string[] }>>(
    "post",
    "/api/v1/cameras/import",
    { data: { csv } }
  );
export const getCamera = (id: string) =>
  http.request<ApiEnvelope<CameraItem>>("get", `/api/v1/cameras/${id}`);
export const createCamera = (data: Record<string, any>) =>
  http.request<ApiEnvelope<CameraItem>>("post", "/api/v1/cameras", { data });
export const updateCamera = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<CameraItem>>("put", `/api/v1/cameras/${id}`, { data });
export const deleteCamera = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/cameras/${id}`);
export const createStreamToken = (cameraId: string, stream: "main" | "sub" = "main") =>
  http.request<ApiEnvelope<StreamTokenResponse>>(
    "post",
    `/api/v1/cameras/${cameraId}/stream-token`,
    { params: { stream } }
  );

export const listROIs = (cameraId: string) =>
  http.request<ApiEnvelope<CameraROIItem[]>>("get", `/api/v1/cameras/${cameraId}/rois`);
export const createROI = (cameraId: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<CameraROIItem>>("post", `/api/v1/cameras/${cameraId}/rois`, { data });
export const updateROI = (roiId: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<CameraROIItem>>("put", `/api/v1/rois/${roiId}`, { data });
export const deleteROI = (roiId: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/rois/${roiId}`);

export const listRules = (cameraId: string) =>
  http.request<ApiEnvelope<CameraRuleItem[]>>("get", `/api/v1/cameras/${cameraId}/rules`);
export const createRule = (cameraId: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<CameraRuleItem>>("post", `/api/v1/cameras/${cameraId}/rules`, {
    data
  });
export const updateRule = (ruleId: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<CameraRuleItem>>("put", `/api/v1/rules/${ruleId}`, { data });
export const deleteRule = (ruleId: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/rules/${ruleId}`);

export const getCameraPipeline = (cameraId: string) =>
  http.request<ApiEnvelope<CameraPipelineItem>>("get", `/api/v1/cameras/${cameraId}/pipeline`);
export const saveCameraPipeline = (
  cameraId: string,
  data: {
    mode: "standard" | "advanced";
    dag_spec: DAGSpec;
    schedule_mode?: "auto" | "pinned";
    pinned_node_id?: string;
    enabled?: boolean;
  }
) =>
  http.request<ApiEnvelope<CameraPipelineItem>>(
    "put",
    `/api/v1/cameras/${cameraId}/pipeline`,
    { data }
  );
export const previewCompilePipeline = (
  cameraId: string,
  data: {
    behaviors: Array<{
      roi_id?: string;
      behavior_template_id: string;
      min_confidence?: number;
      node_params_override?: Record<string, any>;
    }>;
  }
) =>
  http.request<ApiEnvelope<CompilePreviewResult>>(
    "post",
    `/api/v1/cameras/${cameraId}/pipeline/compile-preview`,
    { data }
  );

// Nodes, Operator Deployments & Single-Camera Pipeline Tasks
export const listNodes = () =>
  http.request<ApiEnvelope<AgentNodeItem[]>>("get", "/api/v1/nodes");
export const updateNodeStatus = (nodeId: string, status: string) =>
  http.request<ApiEnvelope<AgentNodeItem>>("put", `/api/v1/nodes/${nodeId}/status`, {
    data: { status }
  });
export const deleteNode = (nodeId: string) =>
  http.request<ApiEnvelope<{ deleted: boolean; node_id: string }>>(
    "delete",
    `/api/v1/nodes/${nodeId}`
  );
export const patchNode = (
  nodeId: string,
  data: { auto_deploy_operators?: boolean; max_video_streams?: number }
) =>
  http.request<ApiEnvelope<AgentNodeItem>>("patch", `/api/v1/nodes/${nodeId}`, { data });
export const listNodeOperators = (nodeId: string) =>
  http.request<ApiEnvelope<NodeOperatorDeploymentItem[]>>(
    "get",
    `/api/v1/nodes/${nodeId}/operators`
  );
export const deployNodeOperators = (nodeId: string, operatorVersionIds: string[]) =>
  http.request<ApiEnvelope<NodeOperatorDeploymentItem[]>>(
    "post",
    `/api/v1/nodes/${nodeId}/operators/deploy`,
    { data: { operator_version_ids: operatorVersionIds } }
  );
export const unloadNodeOperator = (nodeId: string, operatorVersionId: string) =>
  http.request<ApiEnvelope<NodeOperatorDeploymentItem>>(
    "post",
    `/api/v1/nodes/${nodeId}/operators/unload`,
    { data: { operator_version_id: operatorVersionId } }
  );
export const checkNodesCompatibility = (operatorVersionIds: string[]) =>
  http.request<ApiEnvelope<NodeCompatibilityItem[]>>("get", "/api/v1/nodes/compatibility", {
    params: { operator_version_ids: operatorVersionIds.join(",") }
  });
export const listTasks = () =>
  http.request<ApiEnvelope<CameraPipelineTaskItem[]>>("get", "/api/v1/tasks");
export const rescheduleTask = (taskId: string) =>
  http.request<ApiEnvelope<any>>("post", `/api/v1/tasks/${taskId}/reschedule`);

// Alarms & Deliveries
export const listAlarms = (params: Record<string, any>) =>
  http.request<
    ApiEnvelope<{ items: AlarmItem[]; total: number; page: number; page_size: number }>
  >("get", "/api/v1/alarms", { params });
export const getAlarm = (alarmId: string) =>
  http.request<ApiEnvelope<AlarmItem>>("get", `/api/v1/alarms/${alarmId}`);
export const handleAlarm = (
  alarmId: string,
  data: { handle_status: string; false_positive_reason?: string; handle_note: string }
) => http.request<ApiEnvelope<AlarmItem>>("post", `/api/v1/alarms/${alarmId}/handle`, { data });

export const batchHandleAlarms = (data: {
  alarm_ids: string[];
  handle_status: string;
  false_positive_reason?: string;
  handle_note: string;
}) => http.request<ApiEnvelope<{ updated_count: number }>>("post", "/api/v1/alarms/batch-handle", { data });

export const exportAlarmsBlob = (payload: Record<string, any>): Promise<Blob> =>
  http.request<Blob>("post", "/api/v1/alarms/export", {
    data: payload,
    responseType: "blob",
    timeout: 120000
  });
export const listAlarmDeliveries = (alarmId: string) =>
  http.request<ApiEnvelope<AlarmDeliveryItem[]>>(
    "get",
    `/api/v1/alarms/${alarmId}/deliveries`
  );
export const retryDelivery = (deliveryId: string) =>
  http.request<ApiEnvelope<AlarmDeliveryItem>>(
    "post",
    `/api/v1/deliveries/${deliveryId}/retry`
  );

export function evidenceImageURL(alarmId: string): string {
  const token = getToken()?.accessToken ?? "";
  return `/api/v1/evidence/${alarmId}/image?token=${encodeURIComponent(token)}`;
}

export function evidenceVideoURL(alarmId: string): string {
  const token = getToken()?.accessToken ?? "";
  return `/api/v1/evidence/${alarmId}/video?token=${encodeURIComponent(token)}`;
}

export function buildRealtimeWSURL(): string {
  const token = getToken()?.accessToken ?? "";
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${window.location.host}/ws/realtime?token=${encodeURIComponent(token)}`;
}

// Channels
export const listChannels = () =>
  http.request<ApiEnvelope<AlarmChannelItem[]>>("get", "/api/v1/channels");
export const createChannel = (data: Record<string, any>) =>
  http.request<ApiEnvelope<AlarmChannelItem>>("post", "/api/v1/channels", { data });
export const updateChannel = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<AlarmChannelItem>>("put", `/api/v1/channels/${id}`, { data });
export const deleteChannel = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/channels/${id}`);
export const testChannel = (id: string) =>
  http.request<ApiEnvelope<{ status_code: number; latency_ms: number; ok: boolean }>>(
    "post",
    `/api/v1/channels/${id}/test`
  );
export const resetChannel = (id: string) =>
  http.request<ApiEnvelope<{ reset_enqueued: boolean; channel_id: string }>>(
    "post",
    `/api/v1/channels/${id}/reset`
  );

// False-Positive Training Datasets
export const listFalsePositiveDataset = (params: Record<string, any>) =>
  http.request<
    ApiEnvelope<{ items: FalsePositiveSampleItem[]; total: number; page: number; page_size: number }>
  >("get", "/api/v1/datasets/false-positives", { params });

export const exportFalsePositiveDatasetBlob = (payload: Record<string, any>): Promise<Blob> =>
  http.request<Blob>("post", "/api/v1/datasets/export", {
    data: payload,
    responseType: "blob",
    timeout: 120000
  });

// Users & Workshop Scope
export const listUsers = () =>
  http.request<ApiEnvelope<UserItem[]>>("get", "/api/v1/users");
export const createUser = (data: Record<string, any>) =>
  http.request<ApiEnvelope<UserItem>>("post", "/api/v1/users", { data });
export const updateUser = (id: string, data: Record<string, any>) =>
  http.request<ApiEnvelope<UserItem>>("put", `/api/v1/users/${id}`, { data });
export const deleteUser = (id: string) =>
  http.request<ApiEnvelope<any>>("delete", `/api/v1/users/${id}`);
export const resetUserPassword = (id: string, newPassword: string) =>
  http.request<ApiEnvelope<any>>("post", `/api/v1/users/${id}/reset-password`, {
    data: { new_password: newPassword }
  });
export const getUserZones = (id: string) =>
  http.request<ApiEnvelope<UserZonesScope>>("get", `/api/v1/users/${id}/zones`);
export const updateUserZones = (id: string, data: { all_zones_access: boolean; zone_ids: string[] }) =>
  http.request<ApiEnvelope<UserZonesScope>>("put", `/api/v1/users/${id}/zones`, { data });

// Governance: Audit Logs, Global Settings & System Health
export const listAuditLogs = (params: Record<string, any>) =>
  http.request<
    ApiEnvelope<{ items: AuditLogItem[]; total: number; page: number; page_size: number }>
  >("get", "/api/v1/audit-logs", { params });
export const getPlatformSettings = () =>
  http.request<ApiEnvelope<PlatformSettings>>("get", "/api/v1/settings");
export const updatePlatformSettings = (data: PlatformSettings) =>
  http.request<ApiEnvelope<PlatformSettings>>("put", "/api/v1/settings", { data });
export const getSystemHealth = () =>
  http.request<ApiEnvelope<SystemHealthPayload>>("get", "/api/v1/system/health");

export interface SystemVersionInfo {
  service: string;
  version: string;
  git_commit: string;
  build_time: string;
  go_version?: string;
}

export const getSystemVersion = () =>
  http.request<SystemVersionInfo>("get", "/api/v1/system/version");

export interface UpgradeBundleInfo {
  filename: string;
  version: string;
  git_commit?: string;
  built_at?: string;
  size_bytes: number;
  sha256: string;
  uploaded_at: string;
}

export interface UpgradeJobState {
  id: string;
  action: "upgrade" | "rollback" | string;
  target_version?: string;
  bundle_file?: string;
  status: "idle" | "running" | "succeeded" | "failed" | string;
  started_at: string;
  finished_at?: string;
  error?: string;
  logs: string[];
}

export interface UpgradeStatusPayload {
  configured: boolean;
  updater_version?: string;
  current_version: string;
  previous_version: string;
  available_releases: string[];
  uploaded_bundles: UpgradeBundleInfo[];
  job: UpgradeJobState | null;
}

export const getSystemUpgradeStatus = () =>
  http.request<ApiEnvelope<UpgradeStatusPayload>>("get", "/api/v1/system/upgrade/status");

export const uploadSystemUpgradeBundle = (
  file: File,
  onProgress?: (percent: number) => void
) => {
  const form = new FormData();
  form.append("file", file);
  return http.request<ApiEnvelope<UpgradeBundleInfo>>("post", "/api/v1/system/upgrade/upload", {
    data: form,
    headers: { "Content-Type": "multipart/form-data" },
    timeout: 600000,
    onUploadProgress: (evt: any) => {
      if (onProgress && evt?.total) {
        onProgress(Math.min(99, Math.round((evt.loaded * 100) / evt.total)));
      }
    }
  });
};

export const deleteSystemUpgradeBundle = (filename: string) =>
  http.request<ApiEnvelope<{ deleted: string }>>(
    "delete",
    `/api/v1/system/upgrade/bundles/${encodeURIComponent(filename)}`
  );

export const applySystemUpgrade = (bundleFile: string) =>
  http.request<ApiEnvelope<UpgradeJobState>>("post", "/api/v1/system/upgrade/apply", {
    data: { bundle_file: bundleFile }
  });

export const rollbackSystemUpgrade = (targetVersion = "") =>
  http.request<ApiEnvelope<UpgradeJobState>>("post", "/api/v1/system/upgrade/rollback", {
    data: { target_version: targetVersion }
  });

export interface NodeBundleInfo {
  filename: string;
  version: string;
  variant: "cpu" | "gpu" | string;
  git_commit?: string;
  build_time?: string;
  size_bytes: number;
  sha256: string;
  object_key: string;
  uploaded_at: string;
}

export interface NodeUpgradeTarget {
  node_id: string;
  hostname: string;
  ip_addr: string;
  from_version: string;
  current_version: string;
  runtime_version: string;
  command_id?: string;
  status: "pending" | "dispatching" | "applying" | "succeeded" | "failed" | string;
  message?: string;
  started_at?: string;
  finished_at?: string;
}

export interface NodeUpgradeBatchJob {
  id: string;
  bundle_filename: string;
  target_version: string;
  variant: string;
  strategy: "serial" | "parallel" | string;
  status: "running" | "succeeded" | "partial_failed" | "failed" | string;
  created_by?: string;
  started_at: string;
  finished_at?: string;
  targets: NodeUpgradeTarget[];
}

export const listNodeUpgradeBundles = () =>
  http.request<ApiEnvelope<NodeBundleInfo[]>>("get", "/api/v1/system/node-upgrade/bundles");

export const uploadNodeUpgradeBundle = (
  file: File,
  onProgress?: (percent: number) => void
) => {
  const form = new FormData();
  form.append("file", file);
  return http.request<ApiEnvelope<NodeBundleInfo>>("post", "/api/v1/system/node-upgrade/bundles", {
    data: form,
    headers: { "Content-Type": "multipart/form-data" },
    timeout: 600000,
    onUploadProgress: (evt: any) => {
      if (onProgress && evt?.total) {
        onProgress(Math.min(99, Math.round((evt.loaded * 100) / evt.total)));
      }
    }
  });
};

export const deleteNodeUpgradeBundle = (filename: string) =>
  http.request<ApiEnvelope<{ deleted: string }>>(
    "delete",
    `/api/v1/system/node-upgrade/bundles/${encodeURIComponent(filename)}`
  );

export const listNodeUpgradeJobs = () =>
  http.request<ApiEnvelope<NodeUpgradeBatchJob[]>>("get", "/api/v1/system/node-upgrade/jobs");

export const startNodeUpgradeBatchJob = (data: {
  bundle_filename: string;
  node_ids: string[];
  strategy: "serial" | "parallel";
}) =>
  http.request<ApiEnvelope<NodeUpgradeBatchJob>>("post", "/api/v1/system/node-upgrade/jobs", {
    data
  });

export interface HostMetricsPayload {
  hostname: string;
  cpu_cores: number;
  cpu_usage_percent: number;
  mem_total_mb: number;
  mem_used_mb: number;
  mem_usage_percent: number;
  disk_total_gb: number;
  disk_used_gb: number;
  disk_usage_percent: number;
  uptime_seconds: number;
  load_avg_1m: number;
}

export interface SwarmNodeStatusItem {
  id: string;
  hostname: string;
  addr: string;
  role: string;
  manager_status?: string;
  is_leader: boolean;
  status: string;
  availability: string;
  engine_version?: string;
  cpu_cores: number;
  memory_mb: number;
  labels?: Record<string, string>;
  host_metrics?: HostMetricsPayload;
}

export interface SwarmServiceStatusItem {
  id: string;
  name: string;
  stack: string;
  mode: string;
  replicas_running: number;
  replicas_desired: number;
  image: string;
  healthy: boolean;
}

export interface ComputeNodeBriefItem {
  node_id: string;
  hostname: string;
  status: string;
  accelerator: string;
  agent_version?: string;
  runtime_version?: string;
  cpu_usage_percent: number;
  mem_usage_percent: number;
  vram_total_mb: number;
  vram_used_mb: number;
  running_streams: number;
  max_video_streams: number;
  last_heartbeat_at?: string;
}

export interface ComputeClusterSummaryPayload {
  total_nodes: number;
  online_nodes: number;
  offline_nodes: number;
  running_streams: number;
  max_video_streams: number;
  vram_total_mb: number;
  vram_used_mb: number;
}

export interface ClusterOpsPayload {
  collected_at: string;
  updater_connected: boolean;
  updater_error?: string;
  host?: HostMetricsPayload;
  swarm_nodes: SwarmNodeStatusItem[];
  swarm_services: SwarmServiceStatusItem[];
  components: SystemHealthPayload["components"];
  compute_summary: ComputeClusterSummaryPayload;
  compute_nodes: ComputeNodeBriefItem[];
}

export const getClusterStatus = () =>
  http.request<ApiEnvelope<ClusterOpsPayload>>("get", "/api/v1/system/cluster-status");

export interface OpsSessionPayload {
  expires_at: string;
}

export interface LogPolicy {
  retention_period_days: number;
  max_disk_gb: number;
  future_retention_days: number;
  memory_allowed_percent: number;
  max_query_duration_sec: number;
  max_concurrent_queries: number;
  logger_level: "INFO" | "WARN" | "ERROR";
}

export interface LogPolicyPayload {
  updater_connected: boolean;
  policy: LogPolicy;
}

export const createOpsSession = () =>
  http.request<ApiEnvelope<OpsSessionPayload>>("post", "/api/v1/system/ops-session");

export const getLogPolicy = () =>
  http.request<ApiEnvelope<LogPolicyPayload>>("get", "/api/v1/system/log-policy");

export const updateLogPolicy = (data: LogPolicy) =>
  http.request<ApiEnvelope<LogPolicyPayload>>("put", "/api/v1/system/log-policy", {
    data,
    timeout: 60000
  });
