<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessageBox } from "element-plus";
import {
  listNodes,
  listTasks,
  listCameras,
  listNodeOperators,
  listAllOperatorVersions,
  deployNodeOperators,
  deleteNode,
  unloadNodeOperator,
  patchNode,
  rescheduleTask,
  updateNodeStatus,
  type AgentNodeItem,
  type CameraPipelineTaskItem,
  type NodeOperatorDeploymentItem,
  type OperatorVersionItem
} from "@/api/aegis";
import { formatDateTime } from "@/utils/format";
import { showError, showSuccess } from "@/utils/error";
import {
  formatAccelerator,
  formatDeployState,
  formatNodeStatus,
  formatOperatorRole,
  formatPipelineState,
  formatRuntimeStatus
} from "@/utils/aegisLabels";

defineOptions({ name: "AegisNodes" });

const { t } = useI18n();
const activeTab = ref("nodes");
const loading = ref(false);
const loadError = ref("");
const nodes = ref<AgentNodeItem[]>([]);
const tasks = ref<CameraPipelineTaskItem[]>([]);
const cameraNameMap = ref<Record<string, string>>({});
const allOpVersions = ref<OperatorVersionItem[]>([]);

const failedTaskCount = computed(
  () =>
    tasks.value.filter(
      item =>
        item.actual_state === "failed" ||
        item.actual_state === "waiting_operators" ||
        Boolean(item.error_message)
    ).length
);

const nodesPage = ref(1);
const nodesPageSize = ref(20);
const tasksPage = ref(1);
const tasksPageSize = ref(20);

const pagedNodes = computed(() => {
  const start = (nodesPage.value - 1) * nodesPageSize.value;
  return nodes.value.slice(start, start + nodesPageSize.value);
});

const pagedTasks = computed(() => {
  const start = (tasksPage.value - 1) * tasksPageSize.value;
  return tasks.value.slice(start, start + tasksPageSize.value);
});

function nodeStatusType(status: string): "success" | "warning" | "danger" | "info" {
  if (status === "online") return "success";
  if (status === "draining") return "warning";
  if (status === "offline") return "danger";
  return "info";
}

function runtimeStatusType(status?: string): "success" | "warning" | "danger" | "info" {
  if (status === "ready") return "success";
  if (status === "degraded") return "warning";
  return "danger";
}

function pipelineStateType(state: string): "success" | "warning" | "danger" | "info" {
  if (state === "running") return "success";
  if (state === "starting" || state === "pending" || state === "waiting_operators" || state === "degraded") {
    return "warning";
  }
  if (state === "failed") return "danger";
  return "info";
}

function deployStateType(state: string): "success" | "warning" | "danger" | "info" {
  if (state === "loaded") return "success";
  if (state === "failed") return "danger";
  if (state === "downloading" || state === "loading" || state === "unloading") return "warning";
  return "info";
}

function vramPct(part: number, total: number): number {
  if (!total || total <= 0) return 0;
  return Math.min(100, Math.max(0, Math.round((part / total) * 100)));
}

function readMetricPct(meta: Record<string, any> | undefined, ...keys: string[]): number | null {
  if (!meta) return null;
  for (const k of keys) {
    const v = meta[k];
    if (typeof v === "number" && Number.isFinite(v)) {
      return Math.min(100, Math.max(0, Math.round(v)));
    }
  }
  return null;
}

function metricBarClass(pct: number): string {
  if (pct >= 85) return "bg-red-500";
  if (pct >= 65) return "bg-amber-400";
  return "bg-emerald-500";
}

function taskOperatorKeys(task: CameraPipelineTaskItem): string[] {
  const nodes = task.dag_spec?.nodes ?? [];
  return Array.from(new Set(nodes.map(n => n.operator_key || n.node_id).filter(Boolean)));
}

function cameraDisplayName(task: CameraPipelineTaskItem): string {
  return task.camera_name || cameraNameMap.value[task.camera_id] || task.camera_id;
}

async function loadData() {
  loading.value = true;
  try {
    const [nRes, tRes, cRes, vRes] = await Promise.all([
      listNodes(),
      listTasks(),
      listCameras().catch(() => ({ data: [] })),
      listAllOperatorVersions().catch(() => ({ data: [] }))
    ]);
    nodes.value = nRes?.data ?? [];
    tasks.value = tRes?.data ?? [];
    const cmap: Record<string, string> = {};
    for (const c of cRes?.data ?? []) {
      cmap[c.id] = c.name;
    }
    cameraNameMap.value = cmap;
    allOpVersions.value = (vRes?.data ?? []).filter(v => v.status === "active");
    loadError.value = "";
  } catch (err: any) {
    loadError.value = showError(err, t("aegis.common.loadFailed"));
  } finally {
    loading.value = false;
  }
}

async function toggleAutoDeploy(node: AgentNodeItem, nextVal: boolean) {
  try {
    await patchNode(node.node_id, { auto_deploy_operators: nextVal });
    node.auto_deploy_operators = nextVal;
    showSuccess(t("aegis.common.saveSuccess"));
  } catch (err: any) {
    showError(err);
    await loadData();
  }
}

async function toggleDrain(node: AgentNodeItem) {
  try {
    const next = node.status === "draining" ? "online" : "draining";
    await updateNodeStatus(node.node_id, next);
    showSuccess(`${node.node_id} → ${formatNodeStatus(next, t)}`);
    await loadData();
  } catch (err: any) {
    showError(err);
  }
}

async function onDeleteNode(node: AgentNodeItem) {
  try {
    await deleteNode(node.node_id);
    showSuccess(t("aegis.common.deleteSuccess"));
    await loadData();
  } catch (err: any) {
    showError(err);
  }
}

async function onReschedule(taskId: string) {
  try {
    await rescheduleTask(taskId);
    showSuccess(t("aegis.nodes.rescheduleSuccess"));
    await loadData();
  } catch (err: any) {
    showError(err);
  }
}

// --- Node Loaded Operators Drawer ---
const opsDrawerVisible = ref(false);
const opsDrawerLoading = ref(false);
const selectedNode = ref<AgentNodeItem | null>(null);
const nodeOperators = ref<NodeOperatorDeploymentItem[]>([]);
const deployPickVersionIds = ref<string[]>([]);
const deploying = ref(false);

async function openOperatorsDrawer(node: AgentNodeItem) {
  selectedNode.value = node;
  deployPickVersionIds.value = [];
  opsDrawerVisible.value = true;
  await refreshNodeOperators(node.node_id);
}

async function refreshNodeOperators(nodeId: string) {
  opsDrawerLoading.value = true;
  try {
    const res = await listNodeOperators(nodeId);
    nodeOperators.value = res?.data ?? [];
  } catch (err: any) {
    showError(err);
  } finally {
    opsDrawerLoading.value = false;
  }
}

async function handleDeployOnNode() {
  if (!selectedNode.value || deployPickVersionIds.value.length === 0) return;
  deploying.value = true;
  try {
    await deployNodeOperators(selectedNode.value.node_id, deployPickVersionIds.value);
    showSuccess(t("aegis.operators.deploySuccess"));
    deployPickVersionIds.value = [];
    await refreshNodeOperators(selectedNode.value.node_id);
    await loadData();
  } catch (err: any) {
    showError(err);
  } finally {
    deploying.value = false;
  }
}

async function handleUnloadOperator(dep: NodeOperatorDeploymentItem) {
  if (!selectedNode.value || dep.ref_count > 0) return;
  try {
    await ElMessageBox.confirm(t("aegis.nodes.confirmUnload"), t("aegis.common.confirmTitle"), {
      type: "warning"
    });
    await unloadNodeOperator(selectedNode.value.node_id, dep.operator_version_id);
    showSuccess(t("aegis.nodes.unloadSuccess"));
    await refreshNodeOperators(selectedNode.value.node_id);
    await loadData();
  } catch (err: any) {
    if (err !== "cancel") showError(err);
  }
}

function openDeployForTask(task: CameraPipelineTaskItem) {
  const target =
    nodes.value.find(n => n.node_id === task.assigned_node_id) ??
    nodes.value.find(n => n.status === "online") ??
    nodes.value[0];
  if (target) {
    openOperatorsDrawer(target);
  }
}

onMounted(loadData);
</script>

<template>
  <div class="aegis-page aegis-page--fixed p-4">
    <el-card shadow="never">
      <div class="flex items-center justify-between mb-3">
        <h2 class="text-base font-semibold m-0">{{ t("menus.aegisNodes") }}</h2>
        <el-button @click="loadData">{{ t("aegis.common.refresh") }}</el-button>
      </div>

      <el-alert
        v-if="loadError"
        type="error"
        :title="loadError"
        show-icon
        :closable="false"
        class="mb-3"
      />
      <el-alert
        v-if="failedTaskCount > 0"
        type="warning"
        :title="`${t('aegis.nodes.failedTasksBanner')} (${failedTaskCount})`"
        show-icon
        :closable="false"
        class="mb-3"
      />

      <el-tabs v-model="activeTab">
        <!-- TAB 1: Compute Nodes -->
        <el-tab-pane :label="`${t('aegis.nodes.nodesTab')} (${nodes.length})`" name="nodes">
          <el-alert
            v-if="!loading && nodes.length === 0"
            type="info"
            :title="t('aegis.nodes.noNodesHint')"
            show-icon
            :closable="false"
            class="mb-3"
          />
          <el-table v-loading="loading" :data="pagedNodes" border row-key="node_id">
            <el-table-column :label="t('aegis.nodes.hostname')" min-width="170">
              <template #default="{ row }">
                <div class="font-medium">{{ row.hostname || row.node_id }}</div>
                <div class="text-xs text-gray-400">{{ row.node_id }} · {{ row.ip_addr }}</div>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.hardwareProfile')" min-width="190">
              <template #default="{ row }">
                <div class="text-sm font-medium">{{ row.gpu_model || formatAccelerator(row.accelerator, t) }}</div>
                <div class="flex flex-wrap gap-1 mt-1">
                  <el-tag size="small" effect="plain">{{ row.arch || "amd64" }}</el-tag>
                  <el-tag size="small" type="info">{{ formatAccelerator(row.accelerator, t) }}</el-tag>
                  <el-tag v-if="row.cuda_version" size="small" type="success">
                    CUDA {{ row.cuda_version }}
                  </el-tag>
                  <el-tag v-if="row.meta?.agent_version" size="small" effect="plain" type="info">
                    Agent v{{ row.meta.agent_version }}
                  </el-tag>
                  <el-tag v-if="row.meta?.runtime_version" size="small" effect="plain" type="info">
                    Runtime v{{ row.meta.runtime_version }}
                  </el-tag>
                </div>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.telemetry')" min-width="175">
              <template #default="{ row }">
                <div class="flex flex-col gap-1 text-xs">
                  <div v-if="readMetricPct(row.meta, 'cpu_percent', 'cpu_pct') !== null">
                    <div class="flex justify-between">
                      <span class="text-gray-500">{{ t("aegis.nodes.cpu") }}</span>
                      <span>{{ readMetricPct(row.meta, "cpu_percent", "cpu_pct") }}%</span>
                    </div>
                    <div class="h-1.5 w-full bg-gray-200 dark:bg-neutral-700 rounded overflow-hidden">
                      <div
                        class="h-full"
                        :class="metricBarClass(readMetricPct(row.meta, 'cpu_percent', 'cpu_pct') ?? 0)"
                        :style="{ width: `${readMetricPct(row.meta, 'cpu_percent', 'cpu_pct') ?? 0}%` }"
                      />
                    </div>
                  </div>
                  <div v-if="readMetricPct(row.meta, 'memory_percent', 'mem_pct') !== null">
                    <div class="flex justify-between">
                      <span class="text-gray-500">{{ t("aegis.nodes.memory") }}</span>
                      <span>{{ readMetricPct(row.meta, "memory_percent", "mem_pct") }}%</span>
                    </div>
                    <div class="h-1.5 w-full bg-gray-200 dark:bg-neutral-700 rounded overflow-hidden">
                      <div
                        class="h-full"
                        :class="metricBarClass(readMetricPct(row.meta, 'memory_percent', 'mem_pct') ?? 0)"
                        :style="{ width: `${readMetricPct(row.meta, 'memory_percent', 'mem_pct') ?? 0}%` }"
                      />
                    </div>
                  </div>
                  <div v-if="row.meta?.has_gpu && readMetricPct(row.meta, 'gpu_percent') !== null">
                    <div class="flex justify-between">
                      <span class="text-gray-500">
                        {{ t("aegis.nodes.gpu") }}
                        <template v-if="typeof row.meta?.gpu_temp_c === 'number' && row.meta.gpu_temp_c > 0">
                          ({{ Math.round(row.meta.gpu_temp_c) }}°C)
                        </template>
                      </span>
                      <span>{{ readMetricPct(row.meta, "gpu_percent") }}%</span>
                    </div>
                    <div class="h-1.5 w-full bg-gray-200 dark:bg-neutral-700 rounded overflow-hidden">
                      <div
                        class="h-full"
                        :class="metricBarClass(readMetricPct(row.meta, 'gpu_percent') ?? 0)"
                        :style="{ width: `${readMetricPct(row.meta, 'gpu_percent') ?? 0}%` }"
                      />
                    </div>
                  </div>
                  <span
                    v-if="
                      readMetricPct(row.meta, 'cpu_percent', 'cpu_pct') === null &&
                      readMetricPct(row.meta, 'memory_percent', 'mem_pct') === null
                    "
                    class="text-gray-400"
                  >
                    —
                  </span>
                </div>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.vramLedger')" min-width="200">
              <template #default="{ row }">
                <div v-if="row.vram_total_mb > 0">
                  <div class="flex justify-between text-xs mb-1">
                    <span>{{ row.vram_used_mb }} MB + {{ row.vram_reserved_mb }} MB</span>
                    <span class="text-gray-400">/ {{ row.vram_total_mb }} MB</span>
                  </div>
                  <div class="h-2.5 w-full bg-gray-200 dark:bg-neutral-700 rounded overflow-hidden flex">
                    <div
                      class="bg-blue-500 h-full"
                      :style="{ width: `${vramPct(row.vram_used_mb, row.vram_total_mb)}%` }"
                    />
                    <div
                      class="bg-amber-400 h-full"
                      :style="{ width: `${vramPct(row.vram_reserved_mb, row.vram_total_mb)}%` }"
                    />
                  </div>
                </div>
                <span v-else class="text-xs text-gray-400">{{ t("aegis.nodes.noGpuMetrics") }}</span>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.streamLoad')" width="110" align="center">
              <template #default="{ row }">
                <span class="font-medium">{{ row.running_streams ?? 0 }} / {{ row.max_video_streams ?? 0 }}</span>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.autoDeploy')" width="140" align="center">
              <template #default="{ row }">
                <el-tooltip :content="t('aegis.nodes.autoDeployHint')" placement="top">
                  <el-switch
                    :model-value="Boolean(row.auto_deploy_operators)"
                    @change="(v: any) => toggleAutoDeploy(row, Boolean(v))"
                  />
                </el-tooltip>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.agentStatus')" width="110" align="center">
              <template #default="{ row }">
                <el-tag :type="nodeStatusType(row.status)" size="small">
                  {{ formatNodeStatus(row.status, t) }}
                </el-tag>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.runtimeStatus')" width="115" align="center">
              <template #default="{ row }">
                <el-tooltip
                  v-if="row.status === 'online' && row.runtime_status !== 'ready'"
                  :content="t('aegis.nodes.runtimeOfflineHint')"
                  placement="top"
                >
                  <el-tag
                    :type="runtimeStatusType(row.runtime_status)"
                    size="small"
                    :data-testid="`runtime-status-${row.node_id}`"
                  >
                    {{ formatRuntimeStatus(row.runtime_status, t) }}
                  </el-tag>
                </el-tooltip>
                <el-tag
                  v-else
                  :type="runtimeStatusType(row.runtime_status)"
                  size="small"
                  :data-testid="`runtime-status-${row.node_id}`"
                >
                  {{ formatRuntimeStatus(row.runtime_status, t) }}
                </el-tag>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.apiVersion')" width="96" align="center">
              <template #default="{ row }">
                <span class="text-xs font-mono text-gray-500">
                  {{ row.runtime_api_version ? `v${row.runtime_api_version}` : "—" }}
                </span>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.lastHeartbeat')" width="165">
              <template #default="{ row }">{{ formatDateTime(row.last_heartbeat_at) }}</template>
            </el-table-column>

            <el-table-column :label="t('aegis.common.actions')" min-width="245" fixed="right">
              <template #default="{ row }">
                <el-button
                  type="primary"
                  size="small"
                  link
                  :data-testid="`manage-ops-${row.node_id}`"
                  @click="openOperatorsDrawer(row)"
                >
                  {{ t("aegis.nodes.viewOperators") }} ({{ row.loaded_operator_count ?? 0 }})
                </el-button>
                <el-popconfirm
                  :title="row.status === 'draining' ? t('aegis.nodes.confirmResume') : t('aegis.nodes.confirmDrain')"
                  @confirm="toggleDrain(row)"
                >
                  <template #reference>
                    <el-button
                      size="small"
                      link
                      :type="row.status === 'draining' ? 'success' : 'warning'"
                    >
                      {{ row.status === "draining" ? t("aegis.nodes.resume") : t("aegis.nodes.drain") }}
                    </el-button>
                  </template>
                </el-popconfirm>
                <el-tooltip
                  v-if="row.status === 'online'"
                  :content="t('aegis.nodes.deleteNodeOnlineHint')"
                  placement="top"
                >
                  <span>
                    <el-button size="small" link type="danger" disabled>
                      {{ t("aegis.common.delete") }}
                    </el-button>
                  </span>
                </el-tooltip>
                <el-popconfirm
                  v-else
                  :title="t('aegis.nodes.confirmDeleteNode')"
                  @confirm="onDeleteNode(row)"
                >
                  <template #reference>
                    <el-button size="small" link type="danger" :data-testid="`delete-node-${row.node_id}`">
                      {{ t("aegis.common.delete") }}
                    </el-button>
                  </template>
                </el-popconfirm>
              </template>
            </el-table-column>
          </el-table>

          <div class="mt-3 flex justify-end">
            <el-pagination
              v-model:current-page="nodesPage"
              v-model:page-size="nodesPageSize"
              layout="total, sizes, prev, pager, next"
              :total="nodes.length"
            />
          </div>
        </el-tab-pane>

        <!-- TAB 2: Single-Camera Pipeline Tasks -->
        <el-tab-pane :label="`${t('aegis.nodes.tasksTab')} (${tasks.length})`" name="tasks">
          <el-table v-loading="loading" :data="pagedTasks" border row-key="id">
            <el-table-column :label="t('aegis.cameras.name')" min-width="170">
              <template #default="{ row }">
                <div class="font-medium">{{ cameraDisplayName(row) }}</div>
                <div class="text-xs text-gray-400">v{{ row.config_version ?? 1 }}</div>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.operatorChainCol')" min-width="200">
              <template #default="{ row }">
                <div v-if="taskOperatorKeys(row).length > 0" class="flex flex-wrap gap-1">
                  <el-tag v-for="k in taskOperatorKeys(row)" :key="k" size="small" type="info">{{ k }}</el-tag>
                </div>
                <span v-else class="text-xs text-gray-400">—</span>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.assignedNode')" width="150">
              <template #default="{ row }">{{ row.assigned_node_id || "—" }}</template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.actualState')" width="150">
              <template #default="{ row }">
                <el-tag :type="pipelineStateType(row.actual_state)" size="small">
                  {{ formatPipelineState(row.actual_state, t) }}
                </el-tag>
              </template>
            </el-table-column>

            <el-table-column :label="t('aegis.nodes.lastFrame')" width="165">
              <template #default="{ row }">{{ formatDateTime(row.last_frame_at) }}</template>
            </el-table-column>

            <el-table-column prop="error_message" :label="t('aegis.nodes.errorMessage')" min-width="180" show-overflow-tooltip />

            <el-table-column :label="t('aegis.common.actions')" width="190" fixed="right">
              <template #default="{ row }">
                <el-button
                  v-if="row.actual_state === 'waiting_operators'"
                  type="warning"
                  link
                  size="small"
                  @click="openDeployForTask(row)"
                >
                  {{ t("aegis.nodes.goDeployOperators") }}
                </el-button>
                <el-popconfirm
                  :title="t('aegis.nodes.confirmReschedule')"
                  @confirm="onReschedule(row.id)"
                >
                  <template #reference>
                    <el-button type="primary" link size="small">
                      {{ t("aegis.nodes.reschedule") }}
                    </el-button>
                  </template>
                </el-popconfirm>
              </template>
            </el-table-column>
          </el-table>

          <div class="mt-3 flex justify-end">
            <el-pagination
              v-model:current-page="tasksPage"
              v-model:page-size="tasksPageSize"
              layout="total, sizes, prev, pager, next"
              :total="tasks.length"
            />
          </div>
        </el-tab-pane>
      </el-tabs>
    </el-card>

    <!-- Node Loaded Operators Drawer -->
    <el-drawer
      v-model="opsDrawerVisible"
      :title="`${selectedNode?.hostname || selectedNode?.node_id || ''} — ${t('aegis.nodes.loadedOperators')}`"
      size="820px"
    >
      <div class="flex items-center gap-2 mb-4">
        <el-select
          v-model="deployPickVersionIds"
          multiple
          filterable
          class="flex-1"
          :placeholder="t('aegis.nodes.deployOperator')"
        >
          <el-option
            v-for="v in allOpVersions"
            :key="v.id"
            :label="`${v.operator_name || v.operator_key} v${v.version} (${v.base_vram_mb} MB)`"
            :value="v.id"
          />
        </el-select>
        <el-button
          type="primary"
          :loading="deploying"
          :disabled="deployPickVersionIds.length === 0"
          @click="handleDeployOnNode"
        >
          {{ t("aegis.nodes.deployOperator") }}
        </el-button>
      </div>

      <el-table v-loading="opsDrawerLoading" :data="nodeOperators" border size="small">
        <el-table-column :label="t('aegis.operators.name')" min-width="150">
          <template #default="{ row }">
            <div class="font-medium">{{ row.operator_name || row.operator_key }}</div>
            <div v-if="row.operator_name && row.operator_key" class="text-xs text-gray-400 font-mono">
              {{ row.operator_key }}
            </div>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.operators.version')" width="95" align="center">
          <template #default="{ row }">
            <span class="font-mono text-xs">{{ row.operator_version }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.operators.role')" width="115" align="center">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">
              {{ formatOperatorRole(row.operator_role, t) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.common.status')" width="110">
          <template #default="{ row }">
            <el-tag :type="deployStateType(row.actual_state)" size="small">
              {{ formatDeployState(row.actual_state, t) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.nodes.vram')" width="95" align="right">
          <template #default="{ row }">{{ row.actual_vram_mb || row.base_vram_mb || 0 }} MB</template>
        </el-table-column>
        <el-table-column :label="t('aegis.nodes.refCount')" width="90" align="center">
          <template #default="{ row }">
            <el-tag :type="row.ref_count > 0 ? 'primary' : 'info'" size="small">
              {{ row.ref_count }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.common.actions')" width="90" align="center">
          <template #default="{ row }">
            <el-tooltip
              v-if="row.ref_count > 0"
              :content="`${t('aegis.nodes.unloadBlockedTooltip')} ${(row.using_cameras ?? []).join(', ')}`"
              placement="left"
            >
              <span>
                <el-button
                  type="danger"
                  link
                  size="small"
                  disabled
                  :data-testid="`unload-${row.operator_version_id}`"
                >
                  {{ t("aegis.nodes.unloadOperator") }}
                </el-button>
              </span>
            </el-tooltip>
            <el-button
              v-else
              type="danger"
              link
              size="small"
              :data-testid="`unload-${row.operator_version_id}`"
              @click="handleUnloadOperator(row)"
            >
              {{ t("aegis.nodes.unloadOperator") }}
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </el-drawer>
  </div>
</template>
