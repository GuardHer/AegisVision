<script setup lang="ts">
import { computed, onMounted, reactive, ref } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage, ElMessageBox } from "element-plus";
import type { UploadRawFile } from "element-plus";
import {
  listOperators,
  listOperatorVersions,
  uploadOperatorPackage,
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

// --- Upload .aegisop.tar.gz dialog ---
const uploadDialogVisible = ref(false);
const uploading = ref(false);
const uploadedPreview = ref<{ operator: OperatorItem; version: OperatorVersionItem } | null>(null);

function openUploadDialog() {
  uploadedPreview.value = null;
  uploadDialogVisible.value = true;
}

async function handlePackageBeforeUpload(rawFile: UploadRawFile) {
  uploading.value = true;
  try {
    const res = await uploadOperatorPackage(rawFile);
    uploadedPreview.value = res.data;
    ElMessage.success(t("aegis.operators.uploadSuccess"));
    await fetchOperators();
    if (res.data?.operator?.id) {
      await refreshVersions(res.data.operator.id);
    }
  } catch (e) {
    ElMessage.error(extractErrorMessage(e, t("aegis.common.loadFailed")));
  } finally {
    uploading.value = false;
  }
  return false;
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
    nodes: (row.dag_blueprint?.nodes ?? []).map(n => ({
      alias: n.alias,
      operator_key: n.operator_key,
      emit_output: Boolean(n.emit_output)
    })),
    edges: (row.dag_blueprint?.edges ?? []).map(e => ({
      from: e.from,
      from_port: e.from_port,
      to: e.to,
      to_port: e.to_port
    })),
    enabled: row.enabled
  });
  tplDialogVisible.value = true;
}

async function saveTemplate() {
  if (!tplForm.name.trim() || (!editingTplId.value && !tplForm.template_key.trim())) {
    ElMessage.warning(t("aegis.common.validationRequired"));
    return;
  }
  const cleanNodes = tplForm.nodes
    .filter(n => n.alias.trim() && n.operator_key.trim())
    .map(n => ({
      alias: n.alias.trim(),
      operator_key: n.operator_key.trim(),
      emit_output: Boolean(n.emit_output)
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
    .map(e => ({
      from: e.from,
      from_port: e.from_port.trim() || "detections",
      to: e.to,
      to_port: e.to_port.trim() || "detections"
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

    <!-- Upload Operator Package Dialog -->
    <el-dialog
      v-model="uploadDialogVisible"
      :title="t('aegis.operators.uploadTitle')"
      width="580px"
    >
      <el-upload
        drag
        :show-file-list="false"
        :before-upload="handlePackageBeforeUpload"
        accept=".gz,.tgz,.zip"
        :disabled="uploading"
      >
        <div class="py-4">
          <div class="text-base font-medium mb-1">{{ t("aegis.operators.uploadPackage") }}</div>
          <div class="text-xs text-gray-500 px-6">{{ t("aegis.operators.uploadHint") }}</div>
        </div>
      </el-upload>

      <div v-if="uploadedPreview" class="mt-4 p-3 border rounded bg-gray-50 dark:bg-neutral-900">
        <div class="font-medium mb-2">
          {{ uploadedPreview.operator.name }} v{{ uploadedPreview.version.version }}
          <el-tag size="small" class="ml-2" :type="roleTagType(uploadedPreview.operator.role)">
            {{ formatOperatorRole(uploadedPreview.operator.role, t) }}
          </el-tag>
        </div>
        <div class="text-xs text-gray-500 mb-2">
          {{ t("aegis.operators.paramsSchema") }}:
        </div>
        <OperatorParamsForm
          :schema="uploadedPreview.version.params_schema"
          :model-value="uploadedPreview.version.default_params"
          :locale="uiLocale"
          disabled
          compact
        />
      </div>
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

    <!-- Behavior Template Dialog (Visual Zero-JSON Flow Builder) -->
    <el-dialog
      v-model="tplDialogVisible"
      :title="editingTplId ? t('aegis.operators.editTemplate') : t('aegis.operators.addTemplate')"
      width="740px"
    >
      <el-form label-width="125px" size="small">
        <div class="grid grid-cols-2 gap-x-4">
          <el-form-item :label="t('aegis.operators.templateKey')" required>
            <el-input v-model="tplForm.template_key" :disabled="Boolean(editingTplId)" placeholder="e.g. no_helmet" />
          </el-form-item>
          <el-form-item :label="t('aegis.operators.templateName')" required>
            <el-input v-model="tplForm.name" placeholder="e.g. 未佩戴安全帽检测" />
          </el-form-item>
        </div>

        <div class="grid grid-cols-2 gap-x-4">
          <el-form-item :label="t('aegis.operators.defaultRuleMode')">
            <el-select v-model="tplForm.default_rule_mode" class="w-full">
              <el-option value="anomaly_detect" :label="formatRuleMode('anomaly_detect', t)" />
              <el-option value="count_threshold" :label="formatRuleMode('count_threshold', t)" />
              <el-option value="absence_detect" :label="formatRuleMode('absence_detect', t)" />
              <el-option value="sop_sequence" :label="formatRuleMode('sop_sequence', t)" />
            </el-select>
          </el-form-item>
          <el-form-item :label="t('aegis.common.description')">
            <el-input v-model="tplForm.description" />
          </el-form-item>
        </div>

        <!-- Visual Operator Pipeline Builder -->
        <el-form-item :label="t('aegis.operators.dagTemplateJson')" required>
          <div
            data-testid="tpl-visual-builder"
            class="w-full p-3 border rounded bg-gray-50/70 dark:bg-neutral-900 space-y-3"
          >
            <!-- Flow Preview Strip -->
            <div v-if="tplForm.nodes.length > 0" class="flex flex-wrap items-center gap-1.5 text-xs pb-2 border-b">
              <span class="text-gray-500">{{ t("aegis.operators.flowPreview") }}:</span>
              <el-tag size="small" type="info" effect="plain">{{ t("aegis.operators.videoFrameSource") }}</el-tag>
              <template v-for="n in tplForm.nodes" :key="n.alias">
                <span class="text-gray-400">→</span>
                <el-tag size="small" :type="n.emit_output ? 'danger' : 'primary'">
                  {{ operatorDisplayName(n.operator_key) }}
                  <span v-if="n.emit_output"> ★</span>
                </el-tag>
              </template>
            </div>

            <!-- 1. Operator Nodes -->
            <div>
              <div class="flex items-center justify-between mb-1.5">
                <span class="text-xs font-semibold text-gray-600 dark:text-gray-300">
                  {{ t("aegis.operators.dagNodesTitle") }}
                </span>
                <el-button size="small" type="primary" plain @click="addTemplateNode()">
                  + {{ t("aegis.operators.addDagNode") }}
                </el-button>
              </div>
              <div class="space-y-1.5">
                <div
                  v-for="(node, idx) in tplForm.nodes"
                  :key="idx"
                  class="flex flex-wrap items-center gap-2 p-2 bg-white dark:bg-neutral-800 border rounded"
                >
                  <el-input
                    v-model="node.alias"
                    :placeholder="t('aegis.operators.nodeAlias')"
                    style="width: 110px"
                  />
                  <el-select
                    v-model="node.operator_key"
                    filterable
                    allow-create
                    default-first-option
                    class="flex-1"
                    style="min-width: 210px"
                    :placeholder="t('aegis.operators.selectOperator')"
                    @change="onTemplateNodeOpChange(idx)"
                  >
                    <el-option-group
                      v-for="grp in groupedOperators"
                      :key="grp.role"
                      :label="grp.label"
                    >
                      <el-option
                        v-for="op in grp.items"
                        :key="op.operator_key"
                        :label="`${op.name} (${op.operator_key})`"
                        :value="op.operator_key"
                      />
                    </el-option-group>
                  </el-select>
                  <el-switch
                    v-model="node.emit_output"
                    :active-text="t('aegis.operators.emitOutputLabel')"
                  />
                  <el-button type="danger" link size="small" @click="removeTemplateNode(idx)">
                    {{ t("aegis.common.delete") }}
                  </el-button>
                </div>
              </div>
            </div>

            <!-- 2. Data Connections -->
            <div>
              <div class="flex items-center justify-between mb-1.5">
                <span class="text-xs font-semibold text-gray-600 dark:text-gray-300">
                  {{ t("aegis.operators.dagEdgesTitle") }}
                </span>
                <el-button
                  v-if="tplForm.nodes.length >= 2"
                  size="small"
                  plain
                  @click="addTemplateEdge"
                >
                  + {{ t("aegis.operators.addDagEdge") }}
                </el-button>
              </div>
              <div v-if="tplForm.nodes.length < 2" class="text-xs text-gray-400">
                {{ t("aegis.operators.singleNodeNoEdgeHint") }}
              </div>
              <div v-else class="space-y-1.5">
                <div
                  v-for="(edge, idx) in tplForm.edges"
                  :key="idx"
                  class="flex flex-wrap items-center gap-1.5 p-2 bg-white dark:bg-neutral-800 border rounded"
                >
                  <el-select v-model="edge.from" :placeholder="t('aegis.operators.fromNode')" style="width: 110px">
                    <el-option v-for="n in tplForm.nodes" :key="n.alias" :label="n.alias" :value="n.alias" />
                  </el-select>
                  <el-select v-model="edge.from_port" filterable allow-create default-first-option style="width: 115px">
                    <el-option v-for="p in nodeOutputPorts(edge.from)" :key="p" :label="p" :value="p" />
                  </el-select>
                  <span class="text-gray-400 px-1">→</span>
                  <el-select v-model="edge.to" :placeholder="t('aegis.operators.toNode')" style="width: 110px">
                    <el-option v-for="n in tplForm.nodes" :key="n.alias" :label="n.alias" :value="n.alias" />
                  </el-select>
                  <el-select v-model="edge.to_port" filterable allow-create default-first-option style="width: 115px">
                    <el-option v-for="p in nodeInputPorts(edge.to)" :key="p" :label="p" :value="p" />
                  </el-select>
                  <el-button type="danger" link size="small" @click="removeTemplateEdge(idx)">×</el-button>
                </div>
              </div>
            </div>
          </div>
        </el-form-item>

        <el-form-item :label="t('aegis.operators.alertLabels')">
          <el-select
            v-model="tplForm.output_labels"
            multiple
            filterable
            allow-create
            default-first-option
            class="w-full"
          >
            <el-option
              v-for="lbl in availableTemplateLabels"
              :key="lbl"
              :label="formatBehaviorLabelWithCode(lbl, t)"
              :value="lbl"
            />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="tplDialogVisible = false">{{ t("aegis.common.cancel") }}</el-button>
        <el-button type="primary" @click="saveTemplate">{{ t("aegis.common.save") }}</el-button>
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
