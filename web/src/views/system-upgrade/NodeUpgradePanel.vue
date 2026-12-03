<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage, ElMessageBox } from "element-plus";
import { UploadFilled } from "@element-plus/icons-vue";
import type { UploadRequestOptions } from "element-plus";
import {
  deleteNodeUpgradeBundle,
  listNodes,
  listNodeUpgradeBundles,
  listNodeUpgradeJobs,
  startNodeUpgradeBatchJob,
  uploadNodeUpgradeBundle,
  type AgentNodeItem,
  type NodeBundleInfo,
  type NodeUpgradeBatchJob,
  type NodeUpgradeTarget
} from "@/api/aegis";

const { t } = useI18n();

const loading = ref(false);
const uploading = ref(false);
const uploadProgress = ref(0);
const submitting = ref(false);

const bundles = ref<NodeBundleInfo[]>([]);
const nodes = ref<AgentNodeItem[]>([]);
const jobs = ref<NodeUpgradeBatchJob[]>([]);

const selectedBundle = ref("");
const selectedNodeIds = ref<string[]>([]);
const strategy = ref<"serial" | "parallel">("serial");

let pollTimer: ReturnType<typeof setInterval> | null = null;

const hasRunningJob = computed(() => jobs.value.some(j => j.status === "running"));

const selectedBundleObj = computed(() =>
  bundles.value.find(b => b.filename === selectedBundle.value) || null
);

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let idx = 0;
  let val = bytes;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
}

function formatTime(iso?: string): string {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

function targetStatusTagType(status: string): "success" | "warning" | "danger" | "info" | "primary" {
  switch (status) {
    case "succeeded":
      return "success";
    case "failed":
      return "danger";
    case "dispatching":
    case "applying":
      return "primary";
    default:
      return "info";
  }
}

function targetStatusLabel(status: string): string {
  switch (status) {
    case "pending":
      return t("aegis.upgrade.statusPending");
    case "dispatching":
      return t("aegis.upgrade.statusDispatching");
    case "applying":
      return t("aegis.upgrade.statusApplying");
    case "succeeded":
      return t("aegis.upgrade.statusSucceeded");
    case "failed":
      return t("aegis.upgrade.statusFailed");
    default:
      return status;
  }
}

function jobStatusTagType(status: string): "success" | "warning" | "danger" | "info" {
  switch (status) {
    case "succeeded":
      return "success";
    case "failed":
      return "danger";
    case "partial_failed":
    case "running":
      return "warning";
    default:
      return "info";
  }
}

function jobStatusLabel(status: string): string {
  switch (status) {
    case "running":
      return t("aegis.upgrade.statusRunning");
    case "succeeded":
      return t("aegis.upgrade.statusSucceeded");
    case "partial_failed":
      return t("aegis.upgrade.statusPartialFailed");
    case "failed":
      return t("aegis.upgrade.statusFailed");
    default:
      return status;
  }
}

function jobProgressPercent(job: NodeUpgradeBatchJob): number {
  if (!job.targets?.length) return 0;
  let score = 0;
  for (const tgt of job.targets) {
    if (tgt.status === "succeeded" || tgt.status === "failed") score += 1;
    else if (tgt.status === "applying") score += 0.65;
    else if (tgt.status === "dispatching") score += 0.25;
  }
  return Math.round((score / job.targets.length) * 100);
}

function syncPolling() {
  if (hasRunningJob.value && !pollTimer) {
    pollTimer = setInterval(() => {
      void fetchAll(true);
    }, 2000);
  } else if (!hasRunningJob.value && pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}

async function fetchAll(silent = false) {
  if (!silent) loading.value = true;
  try {
    const [bRes, nRes, jRes] = await Promise.all([
      listNodeUpgradeBundles(),
      listNodes(),
      listNodeUpgradeJobs()
    ]);
    bundles.value = bRes?.data || [];
    nodes.value = nRes?.data || [];
    jobs.value = jRes?.data || [];
    if (!selectedBundle.value && bundles.value.length > 0) {
      selectedBundle.value = bundles.value[0].filename;
    } else if (
      selectedBundle.value &&
      !bundles.value.some(b => b.filename === selectedBundle.value)
    ) {
      selectedBundle.value = bundles.value[0]?.filename || "";
    }
    syncPolling();
  } catch (err: any) {
    if (!silent) {
      ElMessage.error(err?.response?.data?.message || err?.message || "Failed to load node upgrade data");
    }
  } finally {
    if (!silent) loading.value = false;
  }
}

async function handleUpload(options: UploadRequestOptions) {
  const file = options.file as File;
  if (!file.name.endsWith(".tar.gz")) {
    ElMessage.warning(t("aegis.upgrade.invalidFileType"));
    return;
  }
  uploading.value = true;
  uploadProgress.value = 5;
  try {
    const res = await uploadNodeUpgradeBundle(file, pct => {
      uploadProgress.value = pct;
    });
    uploadProgress.value = 100;
    const data = res?.data;
    ElMessage.success(
      t("aegis.upgrade.nodeUploadSuccess", {
        version: data?.version || "-",
        variant: data?.variant || "cpu"
      })
    );
    if (data?.filename) {
      selectedBundle.value = data.filename;
    }
    await fetchAll();
  } catch (err: any) {
    ElMessage.error(
      err?.response?.data?.message || err?.message || t("aegis.upgrade.uploadFailed")
    );
  } finally {
    uploading.value = false;
    setTimeout(() => {
      uploadProgress.value = 0;
    }, 800);
  }
}

async function handleDeleteBundle(bundle: NodeBundleInfo) {
  try {
    await ElMessageBox.confirm(
      t("aegis.upgrade.deleteConfirm", { filename: bundle.filename }),
      t("aegis.upgrade.deleteBtn"),
      { type: "warning" }
    );
  } catch {
    return;
  }
  try {
    await deleteNodeUpgradeBundle(bundle.filename);
    ElMessage.success(t("aegis.upgrade.deleteSuccess"));
    await fetchAll();
  } catch (err: any) {
    ElMessage.error(err?.response?.data?.message || err?.message || "Failed to delete bundle");
  }
}

function handleNodeSelectionChange(selection: AgentNodeItem[]) {
  selectedNodeIds.value = selection.map(n => n.node_id);
}

function isNodeSelectable(row: AgentNodeItem): boolean {
  return row.status === "online";
}

async function handleStartBatch() {
  if (!selectedBundleObj.value || selectedNodeIds.value.length === 0) return;
  const strategyText =
    strategy.value === "serial"
      ? t("aegis.upgrade.strategySerial")
      : t("aegis.upgrade.strategyParallel");
  try {
    await ElMessageBox.confirm(
      t("aegis.upgrade.batchConfirm", {
        count: selectedNodeIds.value.length,
        version: selectedBundleObj.value.version,
        strategy: strategyText
      }),
      t("aegis.upgrade.tabNodes"),
      { type: "warning" }
    );
  } catch {
    return;
  }
  submitting.value = true;
  try {
    await startNodeUpgradeBatchJob({
      bundle_filename: selectedBundleObj.value.filename,
      node_ids: selectedNodeIds.value,
      strategy: strategy.value
    });
    ElMessage.success(t("aegis.upgrade.batchStarted"));
    await fetchAll();
  } catch (err: any) {
    ElMessage.error(err?.response?.data?.message || err?.message || "Failed to start batch upgrade");
  } finally {
    submitting.value = false;
  }
}

function timelineItemType(tgt: NodeUpgradeTarget): "success" | "primary" | "danger" | "info" {
  if (tgt.status === "succeeded") return "success";
  if (tgt.status === "failed") return "danger";
  if (tgt.status === "dispatching" || tgt.status === "applying") return "primary";
  return "info";
}

onMounted(() => {
  void fetchAll();
});

onBeforeUnmount(() => {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
});
</script>

<template>
  <div class="space-y-4">
    <!-- Upload + Uploaded Bundles -->
    <div class="grid grid-cols-1 lg:grid-cols-3 gap-4">
      <el-card shadow="never">
        <template #header>
          <span class="font-medium">{{ t("aegis.upgrade.nodeUploadTitle") }}</span>
        </template>
        <el-upload
          drag
          :show-file-list="false"
          :disabled="uploading"
          :http-request="handleUpload"
          accept=".tar.gz"
        >
          <div class="py-2">
            <el-icon class="el-icon--upload"><upload-filled /></el-icon>
            <div class="text-sm font-medium">{{ t("aegis.upgrade.selectFile") }}</div>
            <div class="text-xs text-gray-500 mt-1">{{ t("aegis.upgrade.nodeUploadHint") }}</div>
          </div>
        </el-upload>
        <div v-if="uploading || uploadProgress > 0" class="mt-3">
          <div class="text-xs text-gray-500 mb-1">{{ t("aegis.upgrade.uploading") }}</div>
          <el-progress :percentage="uploadProgress" :striped="uploading" :striped-flow="uploading" />
        </div>
      </el-card>

      <el-card shadow="never" class="lg:col-span-2">
        <template #header>
          <div class="flex items-center justify-between">
            <span class="font-medium">{{ t("aegis.upgrade.nodeBundlesTitle") }}</span>
            <el-button size="small" :loading="loading" @click="fetchAll()">
              {{ t("aegis.common.refresh") }}
            </el-button>
          </div>
        </template>

        <el-table
          :data="bundles"
          :empty-text="t('aegis.upgrade.nodeNoBundles')"
          stripe
          size="small"
        >
          <el-table-column :label="t('aegis.upgrade.colVersion')" width="110">
            <template #default="{ row }">
              <el-tag type="primary" effect="plain" class="font-mono">v{{ row.version }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.upgrade.colVariant')" width="90">
            <template #default="{ row }">
              <el-tag :type="row.variant === 'gpu' ? 'warning' : 'info'" size="small">
                {{ String(row.variant || "cpu").toUpperCase() }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column prop="filename" :label="t('aegis.upgrade.colFilename')" min-width="210">
            <template #default="{ row }">
              <span class="font-mono text-xs">{{ row.filename }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('aegis.upgrade.colSize')" width="100">
            <template #default="{ row }">{{ formatBytes(row.size_bytes) }}</template>
          </el-table-column>
          <el-table-column :label="t('aegis.upgrade.colActions')" width="100" fixed="right">
            <template #default="{ row }">
              <el-button type="danger" link size="small" @click="handleDeleteBundle(row)">
                {{ t("aegis.upgrade.deleteBtn") }}
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </el-card>
    </div>

    <!-- Target Node Selection & Batch Launch -->
    <el-card shadow="never">
      <template #header>
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div class="font-medium">{{ t("aegis.upgrade.selectNodesTitle") }}</div>
            <div class="text-xs text-gray-500 mt-0.5">{{ t("aegis.upgrade.nodeSubtitle") }}</div>
          </div>
          <div class="flex flex-wrap items-center gap-3">
            <el-select
              v-model="selectedBundle"
              :placeholder="t('aegis.upgrade.selectTargetBundle')"
              style="width: 280px"
              size="small"
            >
              <el-option
                v-for="b in bundles"
                :key="b.filename"
                :label="`v${b.version} (${b.variant.toUpperCase()}) · ${b.filename}`"
                :value="b.filename"
              />
            </el-select>

            <el-radio-group v-model="strategy" size="small">
              <el-radio-button value="serial">
                {{ t("aegis.upgrade.strategySerial") }}
              </el-radio-button>
              <el-radio-button value="parallel">
                {{ t("aegis.upgrade.strategyParallel") }}
              </el-radio-button>
            </el-radio-group>

            <el-button
              type="primary"
              size="small"
              :loading="submitting"
              :disabled="!selectedBundle || selectedNodeIds.length === 0"
              @click="handleStartBatch"
            >
              {{ t("aegis.upgrade.startBatchBtn", { count: selectedNodeIds.length }) }}
            </el-button>
          </div>
        </div>
      </template>

      <el-table
        :data="nodes"
        stripe
        size="small"
        @selection-change="handleNodeSelectionChange"
      >
        <el-table-column type="selection" width="46" :selectable="isNodeSelectable" />
        <el-table-column prop="node_id" :label="t('aegis.upgrade.nodeColId')" min-width="160">
          <template #default="{ row }">
            <span class="font-mono font-medium">{{ row.node_id }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.nodeColAddr')" min-width="180">
          <template #default="{ row }">
            <span class="text-xs">{{ row.hostname }} ({{ row.ip_addr }})</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.nodeColStatus')" width="110">
          <template #default="{ row }">
            <el-tag :type="row.status === 'online' ? 'success' : 'info'" size="small">
              {{ row.status }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.nodeColVersions')" min-width="220">
          <template #default="{ row }">
            <div class="flex items-center gap-1.5 flex-wrap">
              <el-tag size="small" effect="plain" class="font-mono">
                Agent v{{ row.meta?.agent_version || "-" }}
              </el-tag>
              <el-tag size="small" type="success" effect="plain" class="font-mono">
                Runtime v{{ row.meta?.runtime_version || "-" }}
              </el-tag>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <!-- Batch Jobs Timeline & Status -->
    <el-card shadow="never">
      <template #header>
        <span class="font-medium">{{ t("aegis.upgrade.batchJobsTitle") }}</span>
      </template>

      <div v-if="!jobs.length" class="text-sm text-gray-400 py-8 text-center">
        {{ t("aegis.upgrade.noBatchJobs") }}
      </div>

      <div v-else class="space-y-4">
        <div
          v-for="job in jobs"
          :key="job.id"
          class="rounded-lg border border-gray-200 dark:border-gray-700 p-4 space-y-3"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 flex-wrap">
              <el-tag :type="jobStatusTagType(job.status)" size="small" effect="dark">
                {{ jobStatusLabel(job.status) }}
              </el-tag>
              <span class="font-mono text-sm font-semibold">
                v{{ job.target_version }} ({{ String(job.variant || "cpu").toUpperCase() }})
              </span>
              <span class="text-xs text-gray-500 font-mono">{{ job.bundle_filename }}</span>
            </div>
            <span class="text-xs text-gray-400">{{ formatTime(job.started_at) }}</span>
          </div>

          <el-progress
            :percentage="jobProgressPercent(job)"
            :status="
              job.status === 'succeeded'
                ? 'success'
                : job.status === 'failed'
                  ? 'exception'
                  : undefined
            "
            :striped="job.status === 'running'"
            :striped-flow="job.status === 'running'"
            :stroke-width="8"
          />

          <el-timeline class="pl-1 pt-2">
            <el-timeline-item
              v-for="tgt in job.targets"
              :key="tgt.node_id"
              :type="timelineItemType(tgt)"
              :hollow="tgt.status === 'pending' || tgt.status === 'dispatching' || tgt.status === 'applying'"
              :timestamp="tgt.finished_at ? formatTime(tgt.finished_at) : tgt.started_at ? formatTime(tgt.started_at) : ''"
              placement="top"
            >
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-mono text-sm font-medium">{{ tgt.node_id }}</span>
                <el-tag :type="targetStatusTagType(tgt.status)" size="small" effect="plain">
                  {{ targetStatusLabel(tgt.status) }}
                </el-tag>
                <span class="font-mono text-xs text-gray-500">
                  v{{ tgt.from_version || "-" }} → v{{ tgt.current_version || "-" }}
                </span>
              </div>
              <p v-if="tgt.message" class="text-xs text-gray-500 mt-1">{{ tgt.message }}</p>
            </el-timeline-item>
          </el-timeline>
        </div>
      </div>
    </el-card>
  </div>
</template>
