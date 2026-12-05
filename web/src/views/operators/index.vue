<script setup lang="ts">
import { computed, onMounted, reactive, ref } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage, ElMessageBox } from "element-plus";
import type { UploadFile } from "element-plus";
import {
  listOperators,
  listOperatorVersions,
  previewOperatorPackages,
  uploadOperatorPackagesBatch,
  updateOperatorVersion,
  deleteOperatorVersion,
  getOperatorVersionRolloutPreview,
  rolloutOperatorVersion,
  deleteOperator,
  listBehaviorTemplates,
  createBehaviorTemplate,
  updateBehaviorTemplate,
  deleteBehaviorTemplate,
  syncBehaviorTemplate,
  checkNodesCompatibility,
  deployNodeOperators,
  type OperatorItem,
  type OperatorRole,
  type OperatorVersionItem,
  type OperatorUploadPreviewItem,
  type OperatorUploadPreviewResponse,
  type OperatorBatchUploadResponse,
  type BehaviorTemplateItem,
  type NodeCompatibilityItem,
  type RolloutPreviewResponse
} from "@/api/aegis";
import {
  formatAccelerator,
  formatBehaviorLabel,
  formatBehaviorLabelWithCode,
  formatOperatorRole,
  formatRuleMode,
  formatVersionStatus
} from "@/utils/aegisLabels";
import { extractErrorMessage } from "@/utils/error";
import OperatorParamsForm from "@/components/aegis/OperatorParamsForm.vue";
import TemplateDagEditor from "@/components/aegis/TemplateDagEditor.vue";

defineOptions({ name: "AegisOperators" });

const { t, locale } = useI18n();
const uiLocale = computed(() => (locale.value.startsWith("zh") ? "zh-CN" : "en"));

const activeTab = ref<"operators" | "templates">("operators");
const roleFilter = ref<OperatorRole | "">("");
const loading = ref(false);
const operators = ref<OperatorItem[]>([]);
const templates = ref<BehaviorTemplateItem[]>([]);
const versionsMap = reactive<Record<string, OperatorVersionItem[]>>({});

const filteredOperators = computed(() => {
  if (!roleFilter.value) return operators.value;
  return operators.value.filter(op => op.role === roleFilter.value);
});

function roleTagType(role: OperatorRole): "primary" | "success" | "warning" {
  if (role === "base_ai") return "primary";
  if (role === "task_ai") return "success";
  return "warning";
}

function statusTagType(status: string): "success" | "info" | "danger" {
  if (status === "active") return "success";
  if (status === "deprecated") return "danger";
  return "info";
}

async function fetchOperators() {
  loading.value = true;
  try {
    const [opRes, tplRes] = await Promise.all([listOperators(), listBehaviorTemplates()]);
    operators.value = opRes.data ?? [];
    templates.value = tplRes.data ?? [];
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  } finally {
    loading.value = false;
  }
}

async function handleExpand(row: OperatorItem, expandedRows: OperatorItem[]) {
  if (expandedRows.some(r => r.id === row.id)) {
    try {
      const res = await listOperatorVersions(row.id);
      versionsMap[row.id] = res.data ?? [];
    } catch (e) {
      ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    }
  }
}

async function refreshVersions(operatorId: string) {
  try {
    const res = await listOperatorVersions(operatorId);
    versionsMap[operatorId] = res.data ?? [];
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  }
}

async function toggleVersionStatus(opId: string, ver: OperatorVersionItem) {
  const nextStatus = ver.status === "active" ? "deprecated" : "active";
  try {
    await updateOperatorVersion(ver.id, {
      status: nextStatus,
      default_params: ver.default_params
    });
    ElMessage.success(t("aegis.common.saveSuccess"));
    await refreshVersions(opId);
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  }
}

async function handleDeleteOperator(op: OperatorItem) {
  try {
    await ElMessageBox.confirm(t("aegis.common.confirmDelete"), t("aegis.common.confirmTitle"), {
      type: "warning"
    });
    await deleteOperator(op.id);
    ElMessage.success(t("aegis.common.deleteSuccess"));
    await fetchOperators();
  } catch (e) {
    if (e !== "cancel") {
      ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    }
  }
}

// --- Rollout Preview & Canary Upgrade Dialog ---
const rolloutDialogVisible = ref(false);
const rolloutLoading = ref(false);
const rolloutSubmitting = ref(false);
const rolloutTargetOpId = ref<string>("");
const rolloutPreview = ref<RolloutPreviewResponse | null>(null);
const rolloutSelectedCameraIds = ref<string[]>([]);
const rolloutParamOverrides = ref<Record<string, any>>({});

async function handleRolloutVersion(op: OperatorItem, ver: OperatorVersionItem) {
  rolloutTargetOpId.value = op.id;
  rolloutPreview.value = null;
  rolloutSelectedCameraIds.value = [];
  rolloutParamOverrides.value = {};
  rolloutDialogVisible.value = true;
  rolloutLoading.value = true;
  try {
    const res = await getOperatorVersionRolloutPreview(ver.id);
    const data = res.data;
    rolloutPreview.value = data;
    rolloutSelectedCameraIds.value = (data?.affected_cameras ?? [])
      .filter(c => c.compatible)
      .map(c => c.camera_id);
    const defaults: Record<string, any> = {};
    for (const p of data?.added_params ?? []) {
      defaults[p.key] = p.default;
    }
    rolloutParamOverrides.value = defaults;
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    rolloutDialogVisible.value = false;
  } finally {
    rolloutLoading.value = false;
  }
}

async function confirmRolloutVersion() {
  if (!rolloutPreview.value || rolloutSelectedCameraIds.value.length === 0) return;
  rolloutSubmitting.value = true;
  try {
    const res = await rolloutOperatorVersion(rolloutPreview.value.target_version_id, {
      camera_ids: rolloutSelectedCameraIds.value,
      param_overrides:
        (rolloutPreview.value.added_params?.length ?? 0) > 0
          ? rolloutParamOverrides.value
          : undefined
    });
    const cams = res.data?.updated_cameras ?? 0;
    const rules = res.data?.updated_rules ?? 0;
    if (cams === 0 && rules === 0) {
      ElMessage.info(t("aegis.operators.rolloutNoChanges"));
    } else {
      ElMessage.success(
        `${t("aegis.operators.rolloutSuccess")} (${t("aegis.operators.rolloutResult", { cameras: cams, rules })})`
      );
    }
    rolloutDialogVisible.value = false;
    if (rolloutTargetOpId.value) {
      await refreshVersions(rolloutTargetOpId.value);
    }
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  } finally {
    rolloutSubmitting.value = false;
  }
}

async function handleSyncTemplate(tpl: BehaviorTemplateItem) {
  try {
    await ElMessageBox.confirm(
      `${tpl.name} — ${t("aegis.operators.confirmSyncTemplate")}`,
      t("aegis.common.confirmTitle"),
      { type: "warning" }
    );
    const res = await syncBehaviorTemplate(tpl.id);
    ElMessage.success(
      `${t("aegis.operators.syncTemplateSuccess")} (${t("aegis.operators.syncTemplateResult", {
        cameras: res.data?.synced_cameras ?? 0,
        rules: res.data?.updated_rules ?? 0,
        skipped: res.data?.skipped_advanced_cameras ?? 0
      })})`
    );
  } catch (e) {
    if (e !== "cancel") {
      ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    }
  }
}

async function handleDeleteVersion(opId: string, ver: OperatorVersionItem) {
  try {
    await ElMessageBox.confirm(t("aegis.common.confirmDelete"), t("aegis.common.confirmTitle"), {
      type: "warning"
    });
    await deleteOperatorVersion(ver.id);
    ElMessage.success(t("aegis.common.deleteSuccess"));
    await refreshVersions(opId);
  } catch (e) {
    if (e !== "cancel") {
      ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    }
  }
}

// --- Batch / Bundle Upload with Checklist Confirmation Dialog ---
const uploadDialogVisible = ref(false);
const uploadPreviewing = ref(false);
const uploadCommitting = ref(false);
const selectedUploadFiles = ref<File[]>([]);
const uploadPreview = ref<OperatorUploadPreviewResponse | null>(null);
const uploadSelectedKeys = ref<string[]>([]);
const uploadOverwriteUnused = ref(false);
const uploadBatchResult = ref<OperatorBatchUploadResponse | null>(null);
let uploadBatchCollectTimer: ReturnType<typeof setTimeout> | null = null;
let pendingRawFiles: File[] = [];

function resetUploadState() {
  if (uploadBatchCollectTimer) {
    clearTimeout(uploadBatchCollectTimer);
    uploadBatchCollectTimer = null;
  }
  pendingRawFiles = [];
  selectedUploadFiles.value = [];
  uploadPreview.value = null;
  uploadSelectedKeys.value = [];
  uploadOverwriteUnused.value = false;
  uploadBatchResult.value = null;
  uploadPreviewing.value = false;
  uploadCommitting.value = false;
}

function openUploadDialog() {
  resetUploadState();
  uploadDialogVisible.value = true;
}

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "-";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function isPreviewItemSelectable(item: OperatorUploadPreviewItem): boolean {
  if (item.status === "new") return true;
  if (item.status === "conflict_unused" && uploadOverwriteUnused.value) return true;
  return false;
}

function previewStatusTagType(
  status: OperatorUploadPreviewItem["status"]
): "success" | "info" | "warning" | "danger" {
  switch (status) {
    case "new":
      return "success";
    case "exists_same":
      return "info";
    case "conflict_unused":
      return "warning";
    default:
      return "danger";
  }
}

function previewStatusLabel(status: OperatorUploadPreviewItem["status"]): string {
  switch (status) {
    case "new":
      return t("aegis.operators.uploadStatusNew");
    case "exists_same":
      return t("aegis.operators.uploadStatusSame");
    case "conflict_unused":
      return t("aegis.operators.uploadStatusConflictUnused");
    case "conflict_in_use":
      return t("aegis.operators.uploadStatusConflictInUse");
    default:
      return t("aegis.operators.uploadStatusInvalid");
  }
}

function batchActionTagType(
  action: "created" | "overwritten" | "skipped_same" | "failed"
): "success" | "warning" | "info" | "danger" {
  switch (action) {
    case "created":
      return "success";
    case "overwritten":
      return "warning";
    case "skipped_same":
      return "info";
    default:
      return "danger";
  }
}

function batchActionLabel(action: "created" | "overwritten" | "skipped_same" | "failed"): string {
  switch (action) {
    case "created":
      return t("aegis.operators.uploadActionCreated");
    case "overwritten":
      return t("aegis.operators.uploadActionOverwritten");
    case "skipped_same":
      return t("aegis.operators.uploadActionSkipped");
    default:
      return t("aegis.operators.uploadActionFailed");
  }
}

function handleUploadFileChange(file: UploadFile) {
  if (!file.raw) return;
  pendingRawFiles.push(file.raw);
  if (uploadBatchCollectTimer) {
    clearTimeout(uploadBatchCollectTimer);
  }
  uploadBatchCollectTimer = setTimeout(() => {
    const batch = [...pendingRawFiles];
    pendingRawFiles = [];
    uploadBatchCollectTimer = null;
    void runUploadPreview(batch);
  }, 60);
}

async function runUploadPreview(files: File[]) {
  if (files.length === 0) return;
  selectedUploadFiles.value = files;
  uploadPreview.value = null;
  uploadBatchResult.value = null;
  uploadSelectedKeys.value = [];
  uploadOverwriteUnused.value = false;
  uploadPreviewing.value = true;
  try {
    const res = await previewOperatorPackages(files);
    const data = res.data;
    uploadPreview.value = data;
    uploadSelectedKeys.value = (data?.items ?? [])
      .filter(it => it.status === "new")
      .map(it => it.package_key);
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    selectedUploadFiles.value = [];
  } finally {
    uploadPreviewing.value = false;
  }
}

function handleOverwriteUnusedToggle(val: boolean | string | number) {
  const enabled = Boolean(val);
  uploadOverwriteUnused.value = enabled;
  if (!uploadPreview.value) return;
  const unusedKeys = uploadPreview.value.items
    .filter(it => it.status === "conflict_unused")
    .map(it => it.package_key);
  if (enabled) {
    const merged = new Set([...uploadSelectedKeys.value, ...unusedKeys]);
    uploadSelectedKeys.value = Array.from(merged);
  } else {
    const removeSet = new Set(unusedKeys);
    uploadSelectedKeys.value = uploadSelectedKeys.value.filter(k => !removeSet.has(k));
  }
}

function togglePreviewItemSelection(item: OperatorUploadPreviewItem, checked: boolean | string | number) {
  const isChecked = Boolean(checked);
  if (isChecked) {
    if (!uploadSelectedKeys.value.includes(item.package_key)) {
      uploadSelectedKeys.value = [...uploadSelectedKeys.value, item.package_key];
    }
  } else {
    uploadSelectedKeys.value = uploadSelectedKeys.value.filter(k => k !== item.package_key);
  }
}

async function confirmBatchImport() {
  if (selectedUploadFiles.value.length === 0 || uploadSelectedKeys.value.length === 0) return;
  uploadCommitting.value = true;
  try {
    const res = await uploadOperatorPackagesBatch(selectedUploadFiles.value, {
      selectedKeys: uploadSelectedKeys.value,
      overwriteUnused: uploadOverwriteUnused.value
    });
    const result = res.data;
    uploadBatchResult.value = result;
    if (result.failed_count === 0) {
      ElMessage.success(
        t("aegis.operators.uploadBatchSummary", {
          imported: result.imported_count,
          skipped: result.skipped_count,
          failed: result.failed_count
        })
      );
    } else {
      ElMessage.warning(
        t("aegis.operators.uploadBatchSummary", {
          imported: result.imported_count,
          skipped: result.skipped_count,
          failed: result.failed_count
        })
      );
    }
    await fetchOperators();
    const touchedOpIds = new Set<string>();
    for (const item of result.items ?? []) {
      if (item.operator?.id) touchedOpIds.add(item.operator.id);
    }
    await Promise.all(Array.from(touchedOpIds).map(id => refreshVersions(id)));
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  } finally {
    uploadCommitting.value = false;
  }
}

// --- Deploy to Nodes Drawer ---
const deployDrawerVisible = ref(false);
const deployLoading = ref(false);
const deploySubmitting = ref(false);
const deployTargetVersion = ref<{ op: OperatorItem; ver: OperatorVersionItem } | null>(null);
const compatNodes = ref<NodeCompatibilityItem[]>([]);
const selectedNodeIds = ref<string[]>([]);

async function openDeployDrawer(op: OperatorItem, ver: OperatorVersionItem) {
  deployTargetVersion.value = { op, ver };
  selectedNodeIds.value = [];
  deployDrawerVisible.value = true;
  deployLoading.value = true;
  try {
    const res = await checkNodesCompatibility([ver.id]);
    compatNodes.value = res.data ?? [];
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  } finally {
    deployLoading.value = false;
  }
}

async function submitDeploy() {
  if (!deployTargetVersion.value || selectedNodeIds.value.length === 0) {
    ElMessage.warning(t("aegis.operators.selectTargetNodes"));
    return;
  }
  deploySubmitting.value = true;
  try {
    const verId = deployTargetVersion.value.ver.id;
    await Promise.all(selectedNodeIds.value.map(nid => deployNodeOperators(nid, [verId])));
    ElMessage.success(t("aegis.operators.deploySuccess"));
    deployDrawerVisible.value = false;
    await refreshVersions(deployTargetVersion.value.op.id);
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  } finally {
    deploySubmitting.value = false;
  }
}

// --- Behavior Template Create / Edit Dialog (Visual Zero-JSON Flow Builder) ---
interface DraftBlueprintNode {
  alias: string;
  operator_key: string;
  emit_output: boolean;
}

interface DraftBlueprintEdge {
  from: string;
  from_port: string;
  to: string;
  to_port: string;
}

const tplDialogVisible = ref(false);
const editingTplId = ref<string | null>(null);
const tplForm = reactive({
  template_key: "",
  name: "",
  description: "",
  icon: "shield",
  default_rule_mode: "anomaly_detect" as BehaviorTemplateItem["default_rule_mode"],
  output_labels: [] as string[],
  nodes: [] as DraftBlueprintNode[],
  edges: [] as DraftBlueprintEdge[],
  enabled: true
});

const operatorByKey = computed(() => {
  const m = new Map<string, OperatorItem>();
  for (const op of operators.value) m.set(op.operator_key, op);
  return m;
});

const groupedOperators = computed(() => {
  const roles: OperatorRole[] = ["base_ai", "task_ai", "logic"];
  return roles
    .map(r => ({
      role: r,
      label: formatOperatorRole(r, t),
      items: operators.value.filter(o => o.role === r)
    }))
    .filter(g => g.items.length > 0);
});

const availableTemplateLabels = computed<string[]>(() => {
  const set = new Set<string>();
  const emittingNodes = tplForm.nodes.filter(n => n.emit_output);
  const targetNodes = emittingNodes.length > 0 ? emittingNodes : tplForm.nodes;
  for (const n of targetNodes) {
    const op = operatorByKey.value.get(n.operator_key);
    for (const lbl of op?.supported_labels ?? []) {
      if (lbl.trim()) set.add(lbl.trim());
    }
  }
  for (const lbl of tplForm.output_labels) {
    if (lbl.trim()) set.add(lbl.trim());
  }
  return Array.from(set);
});

function operatorDisplayName(operatorKey: string): string {
  const op = operatorByKey.value.get(operatorKey);
  return op ? `${op.name} (${op.operator_key})` : operatorKey;
}

function nodeOutputPorts(alias: string): string[] {
  const node = tplForm.nodes.find(n => n.alias === alias);
  const op = node ? operatorByKey.value.get(node.operator_key) : undefined;
  const ports = (op?.io_spec?.outputs ?? []).map(p => p.name);
  return ports.length > 0 ? ports : ["detections"];
}

function nodeInputPorts(alias: string): string[] {
  const node = tplForm.nodes.find(n => n.alias === alias);
  const op = node ? operatorByKey.value.get(node.operator_key) : undefined;
  const ports = (op?.io_spec?.inputs ?? []).filter(p => p.type !== "image").map(p => p.name);
  return ports.length > 0 ? ports : ["detections"];
}

function findAutoWirePorts(
  srcKey: string,
  dstKey: string
): { from_port: string; to_port: string } | null {
  const srcOp = operatorByKey.value.get(srcKey);
  const dstOp = operatorByKey.value.get(dstKey);
  const srcOuts = srcOp?.io_spec?.outputs ?? [];
  const dstIns = (dstOp?.io_spec?.inputs ?? []).filter(p => p.type !== "image");
  for (const outP of srcOuts) {
    for (const inP of dstIns) {
      if (outP.type === inP.type) {
        return { from_port: outP.name, to_port: inP.name };
      }
    }
  }
  if (dstIns.length > 0 && srcOuts.length > 0) {
    return { from_port: srcOuts[0].name, to_port: dstIns[0].name };
  }
  return null;
}

function addTemplateNode(defaultOpKey?: string) {
  const opKey = defaultOpKey ?? operators.value[0]?.operator_key ?? "";
  const op = operatorByKey.value.get(opKey);
  const baseAlias = (opKey || "step").replace(/_(det|cls|dist)$/i, "") || "step";
  let alias = baseAlias;
  let seq = 2;
  while (tplForm.nodes.some(n => n.alias === alias)) {
    alias = `${baseAlias}_${seq++}`;
  }

  const prevNode = tplForm.nodes[tplForm.nodes.length - 1];
  const isBase = op?.role === "base_ai";
  const newNode: DraftBlueprintNode = {
    alias,
    operator_key: opKey,
    emit_output: tplForm.nodes.length === 0 ? true : !isBase
  };

  // If adding a downstream task_ai/logic after a single base_ai, turn off base_ai emit_output by default
  if (prevNode && !isBase && operatorByKey.value.get(prevNode.operator_key)?.role === "base_ai") {
    prevNode.emit_output = false;
  }

  tplForm.nodes.push(newNode);

  // Auto-wire compatible ports from upstream nodes
  if (prevNode && opKey) {
    const matched = findAutoWirePorts(prevNode.operator_key, opKey);
    if (matched) {
      tplForm.edges.push({
        from: prevNode.alias,
        from_port: matched.from_port,
        to: newNode.alias,
        to_port: matched.to_port
      });
    }
  }

  // Suggest default output_labels if currently empty
  if (tplForm.output_labels.length === 0 && newNode.emit_output && op?.supported_labels?.length) {
    tplForm.output_labels = [...op.supported_labels];
  }
}

function onTemplateNodeOpChange(idx: number) {
  const node = tplForm.nodes[idx];
  if (!node) return;
  const op = operatorByKey.value.get(node.operator_key);
  if (idx > 0 && op && op.role !== "base_ai") {
    const prev = tplForm.nodes[idx - 1];
    const hasEdge = tplForm.edges.some(e => e.to === node.alias);
    if (prev && !hasEdge) {
      const matched = findAutoWirePorts(prev.operator_key, node.operator_key);
      if (matched) {
        tplForm.edges.push({
          from: prev.alias,
          from_port: matched.from_port,
          to: node.alias,
          to_port: matched.to_port
        });
      }
    }
  }
}

function removeTemplateNode(idx: number) {
  const removed = tplForm.nodes[idx];
  if (!removed) return;
  tplForm.nodes.splice(idx, 1);
  tplForm.edges = tplForm.edges.filter(e => e.from !== removed.alias && e.to !== removed.alias);
}

function addTemplateEdge() {
  if (tplForm.nodes.length < 2) return;
  const src = tplForm.nodes[0];
  const dst = tplForm.nodes[tplForm.nodes.length - 1];
  const matched = findAutoWirePorts(src.operator_key, dst.operator_key);
  tplForm.edges.push({
    from: src.alias,
    from_port: matched?.from_port ?? nodeOutputPorts(src.alias)[0] ?? "detections",
    to: dst.alias,
    to_port: matched?.to_port ?? nodeInputPorts(dst.alias)[0] ?? "detections"
  });
}

function removeTemplateEdge(idx: number) {
  tplForm.edges.splice(idx, 1);
}

const versionsByKey = computed<Record<string, OperatorVersionItem[]>>(() => {
  const out: Record<string, OperatorVersionItem[]> = {};
  for (const op of operators.value) {
    out[op.operator_key] = versionsMap[op.id] ?? [];
  }
  return out;
});

async function ensureAllOperatorVersionsLoaded() {
  const missing = operators.value.filter(op => !versionsMap[op.id]);
  if (missing.length === 0) return;
  await Promise.all(
    missing.map(async op => {
      try {
        const res = await listOperatorVersions(op.id);
        versionsMap[op.id] = res.data ?? [];
      } catch {
        versionsMap[op.id] = [];
      }
    })
  );
}

function openCreateTemplate() {
  editingTplId.value = null;
  Object.assign(tplForm, {
    template_key: "",
    name: "",
    description: "",
    icon: "shield",
    default_rule_mode: "anomaly_detect",
    output_labels: [],
    nodes: [],
    edges: [],
    enabled: true
  });
  tplDialogVisible.value = true;
  void ensureAllOperatorVersionsLoaded();
}

function openEditTemplate(row: BehaviorTemplateItem) {
  editingTplId.value = row.id;
  Object.assign(tplForm, {
    template_key: row.template_key,
    name: row.name,
    description: row.description,
    icon: row.icon,
    default_rule_mode: row.default_rule_mode,
    output_labels: [...(row.output_labels ?? [])],
    nodes: (row.dag_blueprint?.nodes ?? []).map((n: any) => ({
      alias: n.alias,
      operator_key: n.operator_key,
      operator_version: n.operator_version || undefined,
      emit_output: Boolean(n.emit_output),
      position_x: typeof n.position_x === "number" ? n.position_x : undefined,
      position_y: typeof n.position_y === "number" ? n.position_y : undefined
    })),
    edges: (row.dag_blueprint?.edges ?? []).map((e: any) => ({
      from: e.from,
      from_port: e.from_port,
      to: e.to,
      to_port: e.to_port,
      filter_labels: Array.isArray(e.filter_labels) && e.filter_labels.length ? [...e.filter_labels] : undefined
    })),
    enabled: row.enabled
  });
  tplDialogVisible.value = true;
  void ensureAllOperatorVersionsLoaded();
}

async function saveTemplate() {
  if (!tplForm.name.trim() || (!editingTplId.value && !tplForm.template_key.trim())) {
    ElMessage.warning(t("aegis.common.validationRequired"));
    return;
  }
  const cleanNodes = tplForm.nodes
    .filter(n => n.alias.trim() && n.operator_key.trim())
    .map((n: any) => ({
      alias: n.alias.trim(),
      operator_key: n.operator_key.trim(),
      ...(n.operator_version ? { operator_version: String(n.operator_version).trim() } : {}),
      emit_output: Boolean(n.emit_output),
      ...(typeof n.position_x === "number" ? { position_x: Math.round(n.position_x) } : {}),
      ...(typeof n.position_y === "number" ? { position_y: Math.round(n.position_y) } : {})
    }));
  if (cleanNodes.length === 0) {
    ElMessage.warning(t("aegis.operators.atLeastOneNodeRequired"));
    return;
  }
  if (!cleanNodes.some(n => n.emit_output)) {
    cleanNodes[cleanNodes.length - 1].emit_output = true;
  }
  const aliasSet = new Set(cleanNodes.map(n => n.alias));
  const cleanEdges = tplForm.edges
    .filter(e => aliasSet.has(e.from) && aliasSet.has(e.to) && e.from !== e.to)
    .map((e: any) => ({
      from: e.from,
      from_port: e.from_port.trim() || "detections",
      to: e.to,
      to_port: e.to_port.trim() || "detections",
      ...(Array.isArray(e.filter_labels) && e.filter_labels.length ? { filter_labels: e.filter_labels } : {})
    }));

  const payload = {
    template_key: tplForm.template_key.trim(),
    name: tplForm.name.trim(),
    description: tplForm.description.trim(),
    icon: tplForm.icon.trim(),
    default_rule_mode: tplForm.default_rule_mode,
    output_labels: Array.from(new Set(tplForm.output_labels.map(s => s.trim()).filter(Boolean))),
    dag_blueprint: {
      nodes: cleanNodes,
      edges: cleanEdges
    },
    exposed_params: [],
    enabled: tplForm.enabled
  };
  try {
    if (editingTplId.value) {
      await updateBehaviorTemplate(editingTplId.value, payload);
    } else {
      await createBehaviorTemplate(payload);
    }
    ElMessage.success(t("aegis.common.saveSuccess"));
    tplDialogVisible.value = false;
    await fetchOperators();
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  }
}

async function handleDeleteTemplate(row: BehaviorTemplateItem) {
  try {
    await ElMessageBox.confirm(t("aegis.common.confirmDelete"), t("aegis.common.confirmTitle"), {
      type: "warning"
    });
    await deleteBehaviorTemplate(row.id);
    ElMessage.success(t("aegis.common.deleteSuccess"));
    await fetchOperators();
  } catch (e) {
    if (e !== "cancel") {
      ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
    }
  }
}

onMounted(fetchOperators);
</script>

<template>
  <div class="p-4">
    <el-card shadow="never">
      <div class="flex flex-wrap items-center justify-between gap-2 mb-3">
        <el-tabs v-model="activeTab" class="flex-1">
          <el-tab-pane :label="t('aegis.operators.operatorsTab')" name="operators" />
          <el-tab-pane :label="t('aegis.operators.templatesTab')" name="templates" />
        </el-tabs>
        <div class="flex items-center gap-2">
          <el-button @click="fetchOperators">{{ t("aegis.common.refresh") }}</el-button>
          <el-button v-if="activeTab === 'operators'" type="primary" @click="openUploadDialog">
            {{ t("aegis.operators.uploadPackage") }}
          </el-button>
          <el-button v-else type="primary" @click="openCreateTemplate">
            {{ t("aegis.operators.addTemplate") }}
          </el-button>
        </div>
      </div>

      <!-- TAB 1: Operator Registry -->
      <div v-if="activeTab === 'operators'">
        <div class="flex flex-wrap items-center gap-2 mb-4">
          <el-button
            :type="roleFilter === '' ? 'primary' : 'default'"
            size="small"
            data-testid="role-filter-all"
            @click="roleFilter = ''"
          >
            {{ t("aegis.operators.allRoles") }} ({{ operators.length }})
          </el-button>
          <el-button
            v-for="r in (['base_ai', 'task_ai', 'logic'] as OperatorRole[])"
            :key="r"
            :type="roleFilter === r ? 'primary' : 'default'"
            size="small"
            :data-testid="`role-filter-${r}`"
            @click="roleFilter = r"
          >
            {{ formatOperatorRole(r, t) }}
            ({{ operators.filter(o => o.role === r).length }})
          </el-button>
        </div>

        <el-table
          v-loading="loading"
          :data="filteredOperators"
          row-key="id"
          border
          @expand-change="handleExpand"
        >
          <el-table-column type="expand">
            <template #default="{ row }">
              <div class="p-3 bg-gray-50 dark:bg-neutral-900 rounded">
                <el-table :data="versionsMap[row.id] ?? []" size="small" border>
                  <el-table-column prop="version" :label="t('aegis.operators.version')" width="100" />
                  <el-table-column :label="t('aegis.operators.arch')" width="160">
                    <template #default="{ row: v }">
                      <el-tag size="small" effect="plain">{{ v.arch }}</el-tag>
                      <el-tag size="small" type="info" class="ml-1">
                        {{ formatAccelerator(v.accelerator, t) }}
                      </el-tag>
                    </template>
                  </el-table-column>
                  <el-table-column :label="t('aegis.operators.vramBudget')" width="170">
                    <template #default="{ row: v }">
                      <span>{{ v.base_vram_mb }} MB</span>
                      <span class="text-xs text-gray-400 ml-1">(+{{ v.per_stream_vram_mb }} MB/路)</span>
                    </template>
                  </el-table-column>
                  <el-table-column :label="t('aegis.operators.loadedNodes')" width="110" align="center">
                    <template #default="{ row: v }">
                      <el-tag :type="(v.loaded_nodes ?? 0) > 0 ? 'success' : 'info'" size="small">
                        {{ v.loaded_nodes ?? 0 }}
                      </el-tag>
                    </template>
                  </el-table-column>
                  <el-table-column :label="t('aegis.algorithms.fpRate30d')" width="150">
                    <template #default="{ row: v }">
                      <span v-if="v.stats_30d && v.stats_30d.total_alarms > 0">
                        {{ v.stats_30d.false_positive_rate.toFixed(1) }}%
                        <span class="text-xs text-gray-400">({{ v.stats_30d.total_alarms }})</span>
                      </span>
                      <span v-else class="text-gray-400">—</span>
                    </template>
                  </el-table-column>
                  <el-table-column :label="t('aegis.common.status')" width="100">
                    <template #default="{ row: v }">
                      <el-tag :type="statusTagType(v.status)" size="small">
                        {{ formatVersionStatus(v.status, t) }}
                      </el-tag>
                    </template>
                  </el-table-column>
                  <el-table-column :label="t('aegis.common.actions')" min-width="290">
                    <template #default="{ row: v }">
                      <el-button
                        type="primary"
                        size="small"
                        link
                        @click="openDeployDrawer(row, v)"
                      >
                        {{ t("aegis.operators.deployToNodes") }}
                      </el-button>
                      <el-button
                        v-if="v.status === 'active'"
                        type="success"
                        size="small"
                        link
                        :data-testid="`rollout-ver-${v.id}`"
                        @click="handleRolloutVersion(row, v)"
                      >
                        {{ t("aegis.operators.rolloutToCameras") }}
                      </el-button>
                      <el-button
                        size="small"
                        link
                        @click="toggleVersionStatus(row.id, v)"
                      >
                        {{ v.status === "active" ? t("aegis.algorithms.deprecate") : t("aegis.algorithms.activate") }}
                      </el-button>
                      <el-button
                        type="danger"
                        size="small"
                        link
                        @click="handleDeleteVersion(row.id, v)"
                      >
                        {{ t("aegis.common.delete") }}
                      </el-button>
                    </template>
                  </el-table-column>
                </el-table>
              </div>
            </template>
          </el-table-column>

          <el-table-column :label="t('aegis.operators.name')" min-width="180">
            <template #default="{ row }">
              <div class="font-medium">{{ row.name }}</div>
              <div class="text-xs text-gray-400">{{ row.operator_key }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.role')" width="120">
            <template #default="{ row }">
              <el-tag :type="roleTagType(row.role)" size="small">
                {{ formatOperatorRole(row.role, t) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.dependencies')" min-width="170">
            <template #default="{ row }">
              <div v-if="row.depends_on && row.depends_on.length > 0" class="flex flex-wrap gap-1">
                <el-tag
                  v-for="dep in row.depends_on"
                  :key="dep.operator_key"
                  size="small"
                  type="info"
                >
                  {{ dep.operator_key }}
                </el-tag>
              </div>
              <span v-else class="text-xs text-gray-400">
                {{ t("aegis.operators.noDependencies") }}
              </span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.labels')" min-width="200">
            <template #default="{ row }">
              <div class="flex flex-wrap gap-1">
                <el-tag
                  v-for="lbl in row.supported_labels ?? []"
                  :key="lbl"
                  size="small"
                  effect="plain"
                >
                  {{ formatBehaviorLabel(lbl, t) }}
                </el-tag>
              </div>
            </template>
          </el-table-column>
          <el-table-column prop="description" :label="t('aegis.common.description')" min-width="200" show-overflow-tooltip />
          <el-table-column :label="t('aegis.common.actions')" width="90" fixed="right">
            <template #default="{ row }">
              <el-button type="danger" link size="small" @click="handleDeleteOperator(row)">
                {{ t("aegis.common.delete") }}
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <!-- TAB 2: Behavior Templates -->
      <div v-else>
        <el-table v-loading="loading" :data="templates" row-key="id" border>
          <el-table-column :label="t('aegis.operators.templateName')" min-width="180">
            <template #default="{ row }">
              <div class="font-medium">{{ row.name }}</div>
              <div class="text-xs text-gray-400">{{ row.template_key }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.defaultRuleMode')" width="150">
            <template #default="{ row }">
              <el-tag size="small">{{ formatRuleMode(row.default_rule_mode, t) }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.operatorChain')" min-width="220">
            <template #default="{ row }">
              <div class="flex flex-wrap items-center gap-1">
                <template v-for="(n, idx) in row.dag_blueprint?.nodes ?? []" :key="n.alias">
                  <el-tag size="small" type="info">{{ n.operator_key }}</el-tag>
                  <span v-if="idx < (row.dag_blueprint?.nodes?.length ?? 0) - 1" class="text-gray-400">→</span>
                </template>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.alertLabels')" min-width="160">
            <template #default="{ row }">
              <div class="flex flex-wrap gap-1">
                <el-tag
                  v-for="lbl in row.output_labels ?? []"
                  :key="lbl"
                  size="small"
                  type="danger"
                  effect="plain"
                >
                  {{ formatBehaviorLabel(lbl, t) }}
                </el-tag>
              </div>
            </template>
          </el-table-column>
          <el-table-column prop="description" :label="t('aegis.common.description')" min-width="200" show-overflow-tooltip />
          <el-table-column :label="t('aegis.common.actions')" width="235" fixed="right">
            <template #default="{ row }">
              <el-button type="success" link size="small" @click="handleSyncTemplate(row)">
                {{ t("aegis.operators.syncTemplate") }}
              </el-button>
              <el-button type="primary" link size="small" @click="openEditTemplate(row)">
                {{ t("aegis.common.edit") }}
              </el-button>
              <el-button type="danger" link size="small" @click="handleDeleteTemplate(row)">
                {{ t("aegis.common.delete") }}
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </el-card>

    <!-- Upload Operator Package Dialog (Batch / Bundle with Checklist Confirmation) -->
    <el-dialog
      v-model="uploadDialogVisible"
      :title="t('aegis.operators.uploadTitle')"
      width="860px"
      :close-on-click-modal="false"
    >
      <!-- Step 1: Dropzone (shown before preview or when re-selecting) -->
      <div v-if="!uploadPreview && !uploadBatchResult" v-loading="uploadPreviewing" :element-loading-text="t('aegis.operators.uploadPreviewLoading')">
        <el-upload
          drag
          multiple
          :auto-upload="false"
          :show-file-list="false"
          :on-change="handleUploadFileChange"
          accept=".gz,.tgz,.zip"
          :disabled="uploadPreviewing"
        >
          <div class="py-6">
            <div class="text-base font-medium mb-1">{{ t("aegis.operators.uploadPackage") }}</div>
            <div class="text-xs text-gray-500 px-8">{{ t("aegis.operators.uploadHint") }}</div>
          </div>
        </el-upload>
      </div>

      <!-- Step 2: Checklist Confirmation -->
      <div v-else-if="uploadPreview && !uploadBatchResult" class="space-y-3">
        <el-alert
          :type="uploadPreview.invalid_count > 0 || uploadPreview.conflict_in_use_count > 0 ? 'warning' : 'info'"
          :title="
            t('aegis.operators.uploadSummary', {
              total: uploadPreview.total,
              newCount: uploadPreview.new_count,
              sameCount: uploadPreview.exists_same_count,
              conflictCount: uploadPreview.conflict_unused_count + uploadPreview.conflict_in_use_count,
              invalidCount: uploadPreview.invalid_count
            })
          "
          show-icon
          :closable="false"
        />

        <div v-if="uploadPreview.conflict_unused_count > 0" class="px-1">
          <el-checkbox
            :model-value="uploadOverwriteUnused"
            @change="handleOverwriteUnusedToggle"
          >
            <span class="text-xs text-amber-600 dark:text-amber-400">
              {{ t("aegis.operators.uploadOverwriteUnused") }}
            </span>
          </el-checkbox>
        </div>

        <el-table :data="uploadPreview.items" border size="small" max-height="380">
          <el-table-column width="48" align="center">
            <template #default="{ row }">
              <el-checkbox
                :model-value="uploadSelectedKeys.includes(row.package_key)"
                :disabled="!isPreviewItemSelectable(row)"
                @change="val => togglePreviewItemSelection(row, val)"
              />
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.name')" min-width="180">
            <template #default="{ row }">
              <div v-if="row.operator_key">
                <div class="font-medium">{{ row.operator_name || row.operator_key }}</div>
                <div class="text-xs text-gray-400 font-mono">{{ row.operator_key }}</div>
              </div>
              <div v-else class="text-xs text-gray-400 font-mono">{{ row.source_filename }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.version')" width="110">
            <template #default="{ row }">
              <span v-if="row.version" class="font-mono">v{{ row.version }}</span>
              <span v-else>-</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.role')" width="105">
            <template #default="{ row }">
              <el-tag v-if="row.role" size="small" :type="roleTagType(row.role)">
                {{ formatOperatorRole(row.role, t) }}
              </el-tag>
              <span v-else>-</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.arch')" width="130">
            <template #default="{ row }">
              <span v-if="row.arch" class="text-xs font-mono">
                {{ row.arch }} / {{ formatAccelerator(row.accelerator, t) }}
              </span>
              <span v-else>-</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.uploadColSize')" width="85">
            <template #default="{ row }">
              <span class="text-xs">{{ formatBytes(row.size_bytes) }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.uploadColStatus')" width="145">
            <template #default="{ row }">
              <el-tag size="small" :type="previewStatusTagType(row.status)">
                {{ previewStatusLabel(row.status) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.uploadColReason')" min-width="180" show-overflow-tooltip>
            <template #default="{ row }">
              <span class="text-xs text-gray-500">{{ row.reason || "-" }}</span>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <!-- Step 3: Batch Import Result -->
      <div v-else-if="uploadBatchResult" class="space-y-3">
        <el-alert
          :type="uploadBatchResult.failed_count > 0 ? 'warning' : 'success'"
          :title="
            t('aegis.operators.uploadBatchSummary', {
              imported: uploadBatchResult.imported_count,
              skipped: uploadBatchResult.skipped_count,
              failed: uploadBatchResult.failed_count
            })
          "
          show-icon
          :closable="false"
        />

        <el-table :data="uploadBatchResult.items" border size="small" max-height="380">
          <el-table-column :label="t('aegis.operators.name')" min-width="180">
            <template #default="{ row }">
              <div v-if="row.operator_key">
                <div class="font-medium">{{ row.operator_name || row.operator_key }}</div>
                <div class="text-xs text-gray-400 font-mono">{{ row.operator_key }}</div>
              </div>
              <div v-else class="text-xs text-gray-400 font-mono">{{ row.source_filename }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.version')" width="110">
            <template #default="{ row }">
              <span v-if="row.version" class="font-mono">v{{ row.version }}</span>
              <span v-else>-</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.uploadColSource')" min-width="160" show-overflow-tooltip>
            <template #default="{ row }">
              <span class="text-xs font-mono">{{ row.source_filename }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.uploadColStatus')" width="110">
            <template #default="{ row }">
              <el-tag size="small" :type="batchActionTagType(row.action)">
                {{ batchActionLabel(row.action) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.uploadColReason')" min-width="180" show-overflow-tooltip>
            <template #default="{ row }">
              <span class="text-xs text-gray-500">{{ row.reason || "-" }}</span>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <template #footer>
        <div class="flex items-center justify-between w-full">
          <div>
            <el-button
              v-if="uploadPreview || uploadBatchResult"
              :disabled="uploadCommitting"
              @click="resetUploadState"
            >
              {{ t("aegis.operators.uploadReselect") }}
            </el-button>
          </div>
          <div class="flex items-center gap-2">
            <el-button :disabled="uploadCommitting" @click="uploadDialogVisible = false">
              {{ t("aegis.common.cancel") }}
            </el-button>
            <el-button
              v-if="uploadPreview && !uploadBatchResult"
              type="primary"
              :loading="uploadCommitting"
              :disabled="uploadSelectedKeys.length === 0"
              @click="confirmBatchImport"
            >
              {{ t("aegis.operators.uploadConfirmImport", { count: uploadSelectedKeys.length }) }}
            </el-button>
          </div>
        </div>
      </template>
    </el-dialog>

    <!-- Deploy to Nodes Drawer -->
    <el-drawer
      v-model="deployDrawerVisible"
      :title="t('aegis.operators.deployDrawerTitle')"
      size="540px"
    >
      <div v-if="deployTargetVersion" class="mb-4 p-3 rounded bg-gray-50 dark:bg-neutral-900">
        <div class="font-medium">
          {{ deployTargetVersion.op.name }} ({{ deployTargetVersion.op.operator_key }}) v{{ deployTargetVersion.ver.version }}
        </div>
        <div class="text-xs text-gray-500 mt-1">
          {{ deployTargetVersion.ver.arch }} / {{ formatAccelerator(deployTargetVersion.ver.accelerator, t) }} ·
          {{ t("aegis.operators.baseVram") }}: {{ deployTargetVersion.ver.base_vram_mb }} MB
        </div>
      </div>

      <el-checkbox-group v-model="selectedNodeIds" v-loading="deployLoading" class="w-full space-y-2">
        <div
          v-for="node in compatNodes"
          :key="node.node_id"
          class="p-3 border rounded flex flex-col gap-1"
          :class="{ 'opacity-60': !node.compatible }"
        >
          <div class="flex items-center justify-between">
            <el-checkbox
              :value="node.node_id"
              :disabled="!node.compatible || (node.loaded_version_ids ?? []).length > 0"
            >
              <span class="font-medium">{{ node.hostname || node.node_id }}</span>
              <span class="text-xs text-gray-400 ml-1">({{ node.gpu_model || node.accelerator }})</span>
            </el-checkbox>
            <div>
              <el-tag
                v-if="(node.loaded_version_ids ?? []).length > 0"
                size="small"
                type="success"
              >
                {{ t("aegis.operators.alreadyLoaded") }}
              </el-tag>
              <el-tag v-else-if="node.compatible" size="small" type="primary">
                {{ t("aegis.operators.compatible") }}
              </el-tag>
              <el-tag v-else size="small" type="danger">
                {{ t("aegis.operators.incompatible") }}
              </el-tag>
            </div>
          </div>
          <div v-if="node.vram_total_mb > 0" class="text-xs text-gray-500">
            {{ t("aegis.operators.vramPreview") }}:
            {{ node.vram_used_mb + node.vram_reserved_mb + node.estimated_add_vram_mb }} / {{ node.vram_total_mb }} MB
          </div>
          <div v-if="node.reason" class="text-xs text-red-500">
            {{ node.reason }}
          </div>
        </div>
      </el-checkbox-group>

      <template #footer>
        <el-button @click="deployDrawerVisible = false">{{ t("aegis.common.cancel") }}</el-button>
        <el-button type="primary" :loading="deploySubmitting" @click="submitDeploy">
          {{ t("aegis.operators.deployToNodes") }}
        </el-button>
      </template>
    </el-drawer>

    <!-- Behavior Template Dialog (86vw x 82vh, n8n-style DAG Editor) -->
    <el-dialog
      v-model="tplDialogVisible"
      :title="editingTplId ? t('aegis.operators.editTemplate') : t('aegis.operators.addTemplate')"
      width="86vw"
      top="5vh"
      destroy-on-close
      :close-on-click-modal="false"
    >
      <div class="flex flex-col gap-3" style="height: calc(82vh - 120px); min-height: 520px">
        <!-- Compact Single-Row Metadata Bar -->
        <div class="grid grid-cols-12 gap-2.5 items-center shrink-0">
          <div class="col-span-3">
            <el-input
              v-model="tplForm.name"
              size="small"
              :placeholder="`${t('aegis.operators.templateName')} *`"
            />
          </div>
          <div class="col-span-2">
            <el-input
              v-model="tplForm.template_key"
              size="small"
              :disabled="Boolean(editingTplId)"
              :placeholder="`${t('aegis.operators.templateKey')} *`"
            />
          </div>
          <div class="col-span-2">
            <el-select v-model="tplForm.default_rule_mode" size="small" class="w-full">
              <el-option value="anomaly_detect" :label="formatRuleMode('anomaly_detect', t)" />
              <el-option value="count_threshold" :label="formatRuleMode('count_threshold', t)" />
              <el-option value="absence_detect" :label="formatRuleMode('absence_detect', t)" />
              <el-option value="sop_sequence" :label="formatRuleMode('sop_sequence', t)" />
            </el-select>
          </div>
          <div class="col-span-3">
            <el-select
              v-model="tplForm.output_labels"
              size="small"
              multiple
              filterable
              allow-create
              default-first-option
              collapse-tags
              collapse-tags-tooltip
              class="w-full"
              :placeholder="t('aegis.operators.alertLabels')"
            >
              <el-option
                v-for="lbl in availableTemplateLabels"
                :key="lbl"
                :label="formatBehaviorLabelWithCode(lbl, t)"
                :value="lbl"
              />
            </el-select>
          </div>
          <div class="col-span-2">
            <el-input
              v-model="tplForm.description"
              size="small"
              :placeholder="t('aegis.common.description')"
            />
          </div>
        </div>

        <!-- Full-Area n8n-Style DAG Canvas -->
        <div class="flex-1 min-h-0">
          <TemplateDagEditor
            v-model:nodes="tplForm.nodes"
            v-model:edges="tplForm.edges"
            :operators="operators"
            :versions-map="versionsByKey"
          />
        </div>
      </div>

      <template #footer>
        <div class="flex items-center justify-between">
          <span class="text-xs text-gray-400">
            {{ tplForm.nodes.length }} Nodes · {{ tplForm.edges.length }} Edges
          </span>
          <div class="flex items-center gap-2">
            <el-button @click="tplDialogVisible = false">{{ t("aegis.common.cancel") }}</el-button>
            <el-button type="primary" @click="saveTemplate">{{ t("aegis.common.save") }}</el-button>
          </div>
        </div>
      </template>
    </el-dialog>

    <!-- Rollout Preview & Canary Selection Dialog -->
    <el-dialog
      v-model="rolloutDialogVisible"
      :title="t('aegis.operators.rolloutDialogTitle')"
      width="680px"
    >
      <div v-loading="rolloutLoading" class="space-y-4">
        <template v-if="rolloutPreview">
          <div class="p-3 rounded bg-gray-50 dark:bg-neutral-900 flex items-center justify-between">
            <div>
              <div class="font-medium">
                {{ rolloutPreview.operator_name }} ({{ rolloutPreview.operator_key }})
              </div>
              <div class="text-xs text-gray-500 mt-0.5">
                {{ t("aegis.operators.version") }}：<span class="font-mono font-semibold">{{ rolloutPreview.target_version }}</span>
              </div>
            </div>
            <el-tag :type="rolloutPreview.compatible ? 'success' : 'danger'" size="small">
              {{ rolloutPreview.compatible ? t("aegis.operators.compatible") : t("aegis.operators.incompatible") }}
            </el-tag>
          </div>

          <el-alert
            v-if="rolloutPreview.affected_cameras.length === 0"
            type="info"
            :title="t('aegis.operators.rolloutNoChanges')"
            show-icon
            :closable="false"
          />
          <el-alert
            v-else-if="rolloutPreview.compatible"
            type="success"
            :title="t('aegis.operators.rolloutCompatPass')"
            show-icon
            :closable="false"
          />
          <el-alert
            v-else
            type="warning"
            :title="t('aegis.operators.rolloutCompatWarn')"
            show-icon
            :closable="false"
          >
            <ul class="list-disc pl-4 mt-1 text-xs space-y-0.5">
              <li v-for="(reason, idx) in rolloutPreview.breaking_reasons" :key="idx">{{ reason }}</li>
            </ul>
          </el-alert>

          <div v-if="rolloutPreview.added_params.length > 0" class="p-3 border rounded space-y-2">
            <div class="text-xs font-medium text-gray-600 dark:text-gray-300">
              {{ t("aegis.operators.rolloutAddedParams") }}
            </div>
            <OperatorParamsForm
              v-model="rolloutParamOverrides"
              :schema="rolloutPreview.added_params"
              :locale="uiLocale"
              compact
            />
          </div>

          <div v-if="rolloutPreview.affected_cameras.length > 0" class="space-y-2">
            <div class="text-xs font-medium text-gray-600 dark:text-gray-300">
              {{ t("aegis.operators.rolloutSelectCameras") }}
              ({{ rolloutSelectedCameraIds.length }} / {{ rolloutPreview.affected_cameras.length }})
            </div>
            <el-checkbox-group v-model="rolloutSelectedCameraIds" class="w-full space-y-1.5 max-h-60 overflow-y-auto">
              <div
                v-for="cam in rolloutPreview.affected_cameras"
                :key="cam.camera_id"
                class="p-2.5 border rounded flex items-start justify-between gap-2"
                :class="{ 'opacity-60': !cam.compatible }"
              >
                <el-checkbox :value="cam.camera_id" :disabled="!cam.compatible">
                  <span class="font-medium">{{ cam.camera_name }}</span>
                  <span class="text-xs text-gray-400 ml-1.5 font-mono">
                    {{ cam.current_version }} → {{ rolloutPreview.target_version }}
                  </span>
                </el-checkbox>
                <div class="flex flex-col items-end gap-1">
                  <el-tag size="small" effect="plain">{{ cam.mode }}</el-tag>
                  <span v-if="!cam.compatible" class="text-xs text-red-500">
                    {{ cam.issues.join("；") }}
                  </span>
                </div>
              </div>
            </el-checkbox-group>
          </div>
        </template>
      </div>

      <template #footer>
        <el-button @click="rolloutDialogVisible = false">{{ t("aegis.common.cancel") }}</el-button>
        <el-button
          type="primary"
          :loading="rolloutSubmitting"
          :disabled="rolloutSelectedCameraIds.length === 0"
          @click="confirmRolloutVersion"
        >
          {{ t("aegis.operators.rolloutConfirmBtn") }} ({{ rolloutSelectedCameraIds.length }})
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>
