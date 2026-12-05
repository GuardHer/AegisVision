<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { useI18n } from "vue-i18n";
import {
  getClusterStatus,
  type ClusterOpsPayload,
  type SwarmNodeStatusItem,
  type SwarmServiceStatusItem
} from "@/api/aegis";
import { showError } from "@/utils/error";
import { formatHealthComponent, formatHealthStatus } from "@/utils/aegisLabels";

defineOptions({ name: "AegisSystemOps" });

const { t } = useI18n();
const router = useRouter();

const loading = ref(false);
const autoRefresh = ref(true);
const data = ref<ClusterOpsPayload | null>(null);
const initialLoading = computed(() => loading.value && !data.value);
let pollTimer: ReturnType<typeof setInterval> | null = null;

async function loadStatus() {
  if (loading.value) return;
  loading.value = true;
  try {
    const res = await getClusterStatus();
    if (res?.data) {
      data.value = res.data;
    }
  } catch (err: any) {
    showError(err, t("aegis.common.loadFailed"));
  } finally {
    loading.value = false;
  }
}

function startPolling() {
  stopPolling();
  if (autoRefresh.value) {
    pollTimer = setInterval(() => {
      void loadStatus();
    }, 10000);
  }
}

function stopPolling() {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}

watch(autoRefresh, () => {
  startPolling();
});

onMounted(() => {
  void loadStatus();
  startPolling();
});

onBeforeUnmount(() => {
  stopPolling();
});

const readyPlatformNodes = computed(
  () => (data.value?.swarm_nodes ?? []).filter(n => n.status === "ready").length
);
const totalPlatformNodes = computed(() => (data.value?.swarm_nodes ?? []).length);

const healthyServices = computed(
  () => (data.value?.swarm_services ?? []).filter(s => s.healthy).length
);
const totalServices = computed(() => (data.value?.swarm_services ?? []).length);

const healthyComponents = computed(
  () =>
    (data.value?.components ?? []).filter(c => c.status === "healthy").length
);
const totalComponents = computed(() => (data.value?.components ?? []).length);

const appServices = computed(() =>
  (data.value?.swarm_services ?? []).filter(s => s.stack === "aegis-app")
);
const infraServices = computed(() =>
  (data.value?.swarm_services ?? []).filter(s => s.stack === "aegis-infra")
);
const otherServices = computed(() =>
  (data.value?.swarm_services ?? []).filter(
    s => s.stack !== "aegis-app" && s.stack !== "aegis-infra"
  )
);

function formatUptime(seconds?: number): string {
  if (!seconds || seconds <= 0) return "-";
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const mins = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

function formatTime(iso?: string): string {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

function formatMemoryGB(mb?: number): string {
  if (!mb || mb <= 0) return "-";
  return `${(mb / 1024).toFixed(1)} GB`;
}

function progressColor(pct: number): string {
  if (pct >= 85) return "#f56c6c";
  if (pct >= 70) return "#e6a23c";
  return "#67c23a";
}

function roleLabel(node: SwarmNodeStatusItem): string {
  if (node.is_leader) return t("aegis.systemOps.roleLeader");
  if (node.role === "manager") return t("aegis.systemOps.roleManager");
  return t("aegis.systemOps.roleWorker");
}

function replicaTagType(svc: SwarmServiceStatusItem): "success" | "warning" | "danger" {
  if (svc.healthy) return "success";
  if (svc.replicas_running > 0) return "warning";
  return "danger";
}

function componentTagType(status: string): "success" | "danger" | "info" {
  if (status === "healthy") return "success";
  if (status === "degraded") return "danger";
  return "info";
}

function goNodesPage() {
  void router.push("/nodes/index");
}
</script>

<template>
  <div class="p-4 space-y-4">
    <!-- Top Header -->
    <el-card shadow="never">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 class="text-lg font-semibold m-0">
            {{ t("aegis.systemOps.title") }}
          </h2>
          <p class="text-xs text-gray-500 mt-1 mb-0">
            {{ t("aegis.systemOps.subtitle") }}
          </p>
        </div>
        <div class="flex items-center gap-4">
          <span class="text-xs text-gray-500">
            {{ t("aegis.systemOps.lastUpdated") }}:
            {{ formatTime(data?.collected_at) }}
          </span>
          <el-switch
            v-model="autoRefresh"
            :active-text="t('aegis.systemOps.autoRefresh')"
            size="small"
          />
          <el-button
            type="primary"
            plain
            size="small"
            :loading="loading"
            @click="loadStatus"
          >
            {{ t("aegis.common.refresh") }}
          </el-button>
        </div>
      </div>

      <el-alert
        v-if="data && !data.updater_connected"
        class="mt-3"
        type="warning"
        show-icon
        :closable="false"
        :title="
          t('aegis.systemOps.updaterDisconnectedTip', {
            error: data.updater_error || 'not configured'
          })
        "
      />
    </el-card>

    <!-- KPI Cards & Tables (show smooth loading mask on initial fetch, silent refresh on polling) -->
    <div v-loading="initialLoading" class="space-y-4 min-h-[320px]">
    <!-- KPI Cards -->
    <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
      <el-card shadow="never">
        <div class="text-xs text-gray-500">
          {{ t("aegis.systemOps.kpiPlatformServers") }}
        </div>
        <div class="mt-2 flex items-baseline gap-2">
          <span
            class="text-2xl font-bold"
            :class="
              totalPlatformNodes > 0 && readyPlatformNodes === totalPlatformNodes
                ? 'text-emerald-600'
                : 'text-amber-600'
            "
          >
            {{ readyPlatformNodes }} / {{ totalPlatformNodes }}
          </span>
          <el-tag
            v-if="totalPlatformNodes >= 2"
            size="small"
            type="success"
            effect="light"
          >
            HA
          </el-tag>
        </div>
      </el-card>

      <el-card shadow="never">
        <div class="text-xs text-gray-500">
          {{ t("aegis.systemOps.kpiServiceReplicas") }}
        </div>
        <div class="mt-2 flex items-baseline gap-2">
          <span
            class="text-2xl font-bold"
            :class="
              totalServices > 0 && healthyServices === totalServices
                ? 'text-emerald-600'
                : 'text-rose-600'
            "
          >
            {{ healthyServices }} / {{ totalServices }}
          </span>
        </div>
      </el-card>

      <el-card shadow="never">
        <div class="text-xs text-gray-500">
          {{ t("aegis.systemOps.kpiComponents") }}
        </div>
        <div class="mt-2 flex items-baseline gap-2">
          <span
            class="text-2xl font-bold"
            :class="
              totalComponents > 0 && healthyComponents === totalComponents
                ? 'text-emerald-600'
                : 'text-amber-600'
            "
          >
            {{ healthyComponents }} / {{ totalComponents }}
          </span>
        </div>
      </el-card>

      <el-card
        shadow="never"
        class="cursor-pointer hover:border-blue-400 transition-colors"
        @click="goNodesPage"
      >
        <div class="text-xs text-gray-500">
          {{ t("aegis.systemOps.kpiComputeNodes") }}
        </div>
        <div class="mt-2 flex items-baseline justify-between">
          <span
            class="text-2xl font-bold"
            :class="
              (data?.compute_summary.online_nodes ?? 0) > 0
                ? 'text-emerald-600'
                : 'text-gray-500'
            "
          >
            {{ data?.compute_summary.online_nodes ?? 0 }} /
            {{ data?.compute_summary.total_nodes ?? 0 }}
          </span>
          <span class="text-xs text-blue-500">
            {{ t("aegis.systemOps.colStreams") }}:
            {{ data?.compute_summary.running_streams ?? 0 }} /
            {{ data?.compute_summary.max_video_streams ?? 0 }}
          </span>
        </div>
      </el-card>
    </div>

    <!-- Platform Servers Table (Swarm Nodes) -->
    <el-card shadow="never">
      <template #header>
        <div class="font-medium">{{ t("aegis.systemOps.swarmNodesTitle") }}</div>
      </template>

      <el-table
        v-if="data && data.swarm_nodes.length > 0"
        :data="data.swarm_nodes"
        stripe
        size="small"
      >
        <el-table-column
          :label="t('aegis.systemOps.colHostAddr')"
          min-width="180"
        >
          <template #default="{ row }">
            <div class="font-medium">{{ row.hostname }}</div>
            <div class="text-xs text-gray-500 font-mono">{{ row.addr }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colRole')" width="150">
          <template #default="{ row }">
            <el-tag
              :type="row.is_leader ? 'primary' : row.role === 'manager' ? 'warning' : 'info'"
              size="small"
            >
              {{ roleLabel(row) }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colStatus')" width="110">
          <template #default="{ row }">
            <el-tag
              :type="row.status === 'ready' ? 'success' : 'danger'"
              size="small"
            >
              {{ row.status }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colLabels')" min-width="160">
          <template #default="{ row }">
            <div
              v-if="row.labels && Object.keys(row.labels).length > 0"
              class="flex flex-wrap gap-1"
            >
              <el-tag
                v-for="(val, key) in row.labels"
                :key="key"
                size="small"
                type="info"
                effect="plain"
              >
                {{ key }}={{ val }}
              </el-tag>
            </div>
            <span v-else class="text-xs text-gray-400">-</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colCpu')" min-width="140">
          <template #default="{ row }">
            <div v-if="row.host_metrics">
              <div class="text-xs mb-1">
                {{ row.host_metrics.cpu_cores }}C ·
                {{ row.host_metrics.cpu_usage_percent }}%
              </div>
              <el-progress
                :percentage="Math.min(100, Math.round(row.host_metrics.cpu_usage_percent))"
                :color="progressColor(row.host_metrics.cpu_usage_percent)"
                :show-text="false"
                :stroke-width="6"
              />
            </div>
            <span v-else class="text-xs text-gray-500">
              {{ row.cpu_cores }}C ({{ t("aegis.systemOps.specOnly") }})
            </span>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colMem')" min-width="150">
          <template #default="{ row }">
            <div v-if="row.host_metrics && row.host_metrics.mem_total_mb > 0">
              <div class="text-xs mb-1">
                {{ formatMemoryGB(row.host_metrics.mem_used_mb) }} /
                {{ formatMemoryGB(row.host_metrics.mem_total_mb) }}
              </div>
              <el-progress
                :percentage="Math.min(100, Math.round(row.host_metrics.mem_usage_percent))"
                :color="progressColor(row.host_metrics.mem_usage_percent)"
                :show-text="false"
                :stroke-width="6"
              />
            </div>
            <span v-else class="text-xs text-gray-500">
              {{ formatMemoryGB(row.memory_mb) }}
            </span>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colDisk')" min-width="150">
          <template #default="{ row }">
            <div v-if="row.host_metrics && row.host_metrics.disk_total_gb > 0">
              <div class="text-xs mb-1">
                {{ row.host_metrics.disk_used_gb }} /
                {{ row.host_metrics.disk_total_gb }} GB
              </div>
              <el-progress
                :percentage="Math.min(100, Math.round(row.host_metrics.disk_usage_percent))"
                :color="progressColor(row.host_metrics.disk_usage_percent)"
                :show-text="false"
                :stroke-width="6"
              />
            </div>
            <span v-else class="text-xs text-gray-400">-</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('aegis.systemOps.colUptime')" width="100">
          <template #default="{ row }">
            <span class="text-xs font-mono">
              {{ formatUptime(row.host_metrics?.uptime_seconds) }}
            </span>
          </template>
        </el-table-column>
      </el-table>

      <el-empty
        v-else-if="!initialLoading"
        :image-size="60"
        :description="t('aegis.systemOps.noSwarmNodes')"
      />
    </el-card>

    <!-- Swarm Services Replica Status -->
    <el-card shadow="never">
      <template #header>
        <div class="font-medium">{{ t("aegis.systemOps.servicesTitle") }}</div>
      </template>

      <div v-if="totalServices > 0" class="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <div>
          <div class="text-xs font-medium text-gray-500 mb-2">
            {{ t("aegis.systemOps.stackApp") }}
          </div>
          <el-table :data="appServices" stripe size="small">
            <el-table-column
              prop="name"
              :label="t('aegis.systemOps.colServiceName')"
              min-width="160"
            />
            <el-table-column :label="t('aegis.systemOps.colReplicas')" width="95">
              <template #default="{ row }">
                <el-tag :type="replicaTagType(row)" size="small">
                  {{ row.replicas_running }} / {{ row.replicas_desired }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column
              prop="image"
              :label="t('aegis.systemOps.colImage')"
              min-width="180"
              show-overflow-tooltip
            />
          </el-table>
        </div>

        <div>
          <div class="text-xs font-medium text-gray-500 mb-2">
            {{ t("aegis.systemOps.stackInfra") }}
          </div>
          <el-table
            :data="[...infraServices, ...otherServices]"
            stripe
            size="small"
          >
            <el-table-column
              prop="name"
              :label="t('aegis.systemOps.colServiceName')"
              min-width="160"
            />
            <el-table-column :label="t('aegis.systemOps.colReplicas')" width="95">
              <template #default="{ row }">
                <el-tag :type="replicaTagType(row)" size="small">
                  {{ row.replicas_running }} / {{ row.replicas_desired }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column
              prop="image"
              :label="t('aegis.systemOps.colImage')"
              min-width="180"
              show-overflow-tooltip
            />
          </el-table>
        </div>
      </div>

      <el-empty
        v-else-if="!initialLoading"
        :image-size="60"
        :description="t('aegis.systemOps.noServices')"
      />
    </el-card>

    <!-- Bottom Row: Middleware Connectivity + Compute Nodes Brief -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <el-card shadow="never">
        <template #header>
          <div class="font-medium">
            {{ t("aegis.systemOps.componentsTitle") }}
          </div>
        </template>
        <el-table :data="data?.components ?? []" stripe size="small">
          <el-table-column :label="t('aegis.systemOps.colServiceName')">
            <template #default="{ row }">
              {{ formatHealthComponent(row.name, t) }}
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.systemOps.colStatus')" width="110">
            <template #default="{ row }">
              <el-tag :type="componentTagType(row.status)" size="small">
                {{ formatHealthStatus(row.status, t) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.systemOps.colLatency')" width="100">
            <template #default="{ row }">
              <span class="font-mono text-xs">{{ row.latency_ms }} ms</span>
            </template>
          </el-table-column>
          <el-table-column prop="detail" :label="t('aegis.common.description')" />
        </el-table>
      </el-card>

      <el-card shadow="never">
        <template #header>
          <div class="flex items-center justify-between">
            <span class="font-medium">
              {{ t("aegis.systemOps.computeTitle") }}
            </span>
            <el-button link type="primary" size="small" @click="goNodesPage">
              {{ t("aegis.systemOps.goComputeNodes") }}
            </el-button>
          </div>
        </template>

        <el-table
          v-if="data && data.compute_nodes.length > 0"
          :data="data.compute_nodes"
          stripe
          size="small"
        >
          <el-table-column prop="node_id" :label="t('aegis.systemOps.colNodeId')" min-width="120" />
          <el-table-column :label="t('aegis.systemOps.colStatus')" width="90">
            <template #default="{ row }">
              <el-tag
                :type="row.status === 'online' ? 'success' : 'danger'"
                size="small"
              >
                {{ row.status }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.systemOps.colStreams')" width="90">
            <template #default="{ row }">
              {{ row.running_streams }} / {{ row.max_video_streams }}
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.systemOps.colVram')" min-width="120">
            <template #default="{ row }">
              <span v-if="row.vram_total_mb > 0" class="text-xs font-mono">
                {{ row.vram_used_mb }} / {{ row.vram_total_mb }} MB
              </span>
              <span v-else class="text-xs text-gray-400">CPU</span>
            </template>
          </el-table-column>
        </el-table>

        <el-empty
          v-else-if="!initialLoading"
          :image-size="60"
          :description="t('aegis.systemOps.noComputeNodes')"
        />
      </el-card>
    </div>
    </div>
  </div>
</template>
