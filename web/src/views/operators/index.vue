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
  deleteOperator,
  listBehaviorTemplates,
  createBehaviorTemplate,
  updateBehaviorTemplate,
  deleteBehaviorTemplate,
  checkNodesCompatibility,
  deployNodeOperators,
  type OperatorItem,
  type OperatorRole,
  type OperatorVersionItem,
  type BehaviorTemplateItem,
  type NodeCompatibilityItem
} from "@/api/aegis";
import {
  formatAccelerator,
  formatBehaviorLabel,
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

// --- Behavior Template Create / Edit Dialog ---
const tplDialogVisible = ref(false);
const editingTplId = ref<string | null>(null);
const tplForm = reactive({
  template_key: "",
  name: "",
  category: "safety",
  description: "",
  icon: "shield",
  default_rule_mode: "anomaly_detect" as BehaviorTemplateItem["default_rule_mode"],
  alert_node_id: "",
  alert_labels_csv: "",
  dag_template_text: JSON.stringify({ target_fps: 5, nodes: [], edges: [] }, null, 2),
  enabled: true
});

function openCreateTemplate() {
  editingTplId.value = null;
  Object.assign(tplForm, {
    template_key: "",
    name: "",
    category: "safety",
    description: "",
    icon: "shield",
    default_rule_mode: "anomaly_detect",
    alert_node_id: "",
    alert_labels_csv: "",
    dag_template_text: JSON.stringify({ target_fps: 5, nodes: [], edges: [] }, null, 2),
    enabled: true
  });
  tplDialogVisible.value = true;
}

function openEditTemplate(row: BehaviorTemplateItem) {
  editingTplId.value = row.id;
  Object.assign(tplForm, {
    template_key: row.template_key,
    name: row.name,
    category: row.category,
    description: row.description,
    icon: row.icon,
    default_rule_mode: row.default_rule_mode,
    alert_node_id: row.alert_node_id,
    alert_labels_csv: (row.alert_labels ?? []).join(","),
    dag_template_text: JSON.stringify(row.dag_template ?? { nodes: [], edges: [] }, null, 2),
    enabled: row.enabled
  });
  tplDialogVisible.value = true;
}

async function saveTemplate() {
  if (!tplForm.name.trim() || (!editingTplId.value && !tplForm.template_key.trim())) {
    ElMessage.warning(t("aegis.common.validationRequired"));
    return;
  }
  let dagObj: any = { nodes: [], edges: [] };
  try {
    dagObj = JSON.parse(tplForm.dag_template_text || "{}");
  } catch {
    ElMessage.error("Invalid JSON in DAG template");
    return;
  }
  const payload = {
    template_key: tplForm.template_key.trim(),
    name: tplForm.name.trim(),
    category: tplForm.category.trim(),
    description: tplForm.description.trim(),
    icon: tplForm.icon.trim(),
    default_rule_mode: tplForm.default_rule_mode,
    alert_node_id: tplForm.alert_node_id.trim(),
    alert_labels: tplForm.alert_labels_csv
      .split(",")
      .map(s => s.trim())
      .filter(Boolean),
    dag_template: dagObj,
    default_rule_params: { min_confidence: 0.55 },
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
                  <el-table-column :label="t('aegis.common.actions')" min-width="210">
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
                        size="small"
                        link
                        @click="toggleVersionStatus(row.id, v)"
                      >
                        {{ v.status === "active" ? t("aegis.algorithms.deprecate") : t("aegis.algorithms.activate") }}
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
                <template v-for="(n, idx) in row.dag_template?.nodes ?? []" :key="n.node_id">
                  <el-tag size="small" type="info">{{ n.operator_key }}</el-tag>
                  <span v-if="idx < (row.dag_template?.nodes?.length ?? 0) - 1" class="text-gray-400">→</span>
                </template>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.operators.alertLabels')" min-width="160">
            <template #default="{ row }">
              <div class="flex flex-wrap gap-1">
                <el-tag
                  v-for="lbl in row.alert_labels ?? []"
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
          <el-table-column :label="t('aegis.common.actions')" width="140" fixed="right">
            <template #default="{ row }">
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
        accept=".gz,.tgz"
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
            {{ node.vram_used_mb + node.vram_reserved_mb + node.missing_vram_mb }} / {{ node.vram_total_mb }} MB
          </div>
          <div v-if="node.reasons && node.reasons.length > 0" class="text-xs text-red-500">
            {{ node.reasons.join("; ") }}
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

    <!-- Behavior Template Dialog -->
    <el-dialog
      v-model="tplDialogVisible"
      :title="editingTplId ? t('aegis.operators.editTemplate') : t('aegis.operators.addTemplate')"
      width="600px"
    >
      <el-form label-width="130px" size="small">
        <el-form-item :label="t('aegis.operators.templateKey')" required>
          <el-input v-model="tplForm.template_key" :disabled="Boolean(editingTplId)" />
        </el-form-item>
        <el-form-item :label="t('aegis.operators.templateName')" required>
          <el-input v-model="tplForm.name" />
        </el-form-item>
        <el-form-item :label="t('aegis.operators.defaultRuleMode')">
          <el-select v-model="tplForm.default_rule_mode" class="w-full">
            <el-option value="anomaly_detect" :label="formatRuleMode('anomaly_detect', t)" />
            <el-option value="count_threshold" :label="formatRuleMode('count_threshold', t)" />
            <el-option value="absence_detect" :label="formatRuleMode('absence_detect', t)" />
            <el-option value="sop_sequence" :label="formatRuleMode('sop_sequence', t)" />
          </el-select>
        </el-form-item>
        <el-form-item :label="t('aegis.operators.alertLabels')">
          <el-input v-model="tplForm.alert_labels_csv" placeholder="no_helmet,smoking" />
        </el-form-item>
        <el-form-item :label="t('aegis.common.description')">
          <el-input v-model="tplForm.description" />
        </el-form-item>
        <el-form-item :label="t('aegis.operators.dagTemplateJson')">
          <el-input v-model="tplForm.dag_template_text" type="textarea" :rows="6" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="tplDialogVisible = false">{{ t("aegis.common.cancel") }}</el-button>
        <el-button type="primary" @click="saveTemplate">{{ t("aegis.common.save") }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>
