<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage, ElMessageBox } from "element-plus";
import { UploadFilled } from "@element-plus/icons-vue";
import type { UploadRequestOptions } from "element-plus";
import {
  applySystemUpgrade,
  deleteSystemUpgradeBundle,
  getSystemUpgradeStatus,
  rollbackSystemUpgrade,
  uploadSystemUpgradeBundle,
  type UpgradeBundleInfo,
  type UpgradeStatusPayload
} from "@/api/aegis";
import { useAppVersion } from "@/composables/useAppVersion";
import {
  classifyLogLine,
  extractLogTimestamp,
  parseUpgradeProgress
} from "./upgradeProgress";
import NodeUpgradePanel from "./NodeUpgradePanel.vue";

defineOptions({
  name: "AegisSystemUpgrade"
});

const { t } = useI18n();
const { webVersion, apiVersion, reloadPage } = useAppVersion();

const activeTab = ref<"platform" | "nodes">("platform");

const loading = ref(false);
const reconnecting = ref(false);
const uploading = ref(false);
const uploadProgress = ref(0);
const actionBusy = ref(false);
const status = ref<UpgradeStatusPayload>({
  configured: false,
  current_version: "",
  previous_version: "",
  available_releases: [],
  uploaded_bundles: [],
  job: null
});

// Terminal UX controls
const logBoxRef = ref<HTMLDivElement | null>(null);
const autoScroll = ref(true);
const wrapLines = ref(true);
const expandedTerminal = ref(false);
const nowTick = ref(Date.now());

let pollTimer: ReturnType<typeof setInterval> | null = null;
let clockTimer: ReturnType<typeof setInterval> | null = null;

const isRunning = computed(() => status.value.job?.status === "running");

const filteredReleases = computed(() =>
  (status.value.available_releases || []).filter(ver => ver && ver !== "init")
);

const versionChanged = computed(() => {
  const cur = status.value.current_version;
  return Boolean(
    cur && webVersion.value && cur !== webVersion.value && status.value.job?.status === "succeeded"
  );
});

const progress = computed(() => parseUpgradeProgress(status.value.job));

const formattedLogs = computed(() => {
  const lines = status.value.job?.logs || [];
  return lines.map((raw, idx) => {
    const { timestamp, message } = extractLogTimestamp(raw);
    return {
      index: idx + 1,
      raw,
      timestamp,
      message,
      tone: classifyLogLine(raw)
    };
  });
});

const elapsedText = computed(() => {
  const job = status.value.job;
  if (!job?.started_at) return "";
  const startMs = new Date(job.started_at).getTime();
  if (Number.isNaN(startMs)) return "";
  const endMs = job.finished_at ? new Date(job.finished_at).getTime() : nowTick.value;
  const totalSec = Math.max(0, Math.floor((endMs - startMs) / 1000));
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  return mins > 0 ? `${mins}m ${secs.toString().padStart(2, "0")}s` : `${secs}s`;
});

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

function scrollLogsToBottom(force = false) {
  if (!force && !autoScroll.value) return;
  nextTick(() => {
    const el = logBoxRef.value;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  });
}

function handleTerminalScroll() {
  const el = logBoxRef.value;
  if (!el) return;
  const distanceToBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
  autoScroll.value = distanceToBottom <= 28;
}

function jumpToBottom() {
  autoScroll.value = true;
  scrollLogsToBottom(true);
}

async function copyAllLogs() {
  const text = (status.value.job?.logs || []).join("\n");
  if (!text) return;
  try {
    await navigator.clipboard.writeText(text);
    ElMessage.success(t("aegis.upgrade.copySuccess"));
  } catch {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    document.body.removeChild(ta);
    ElMessage.success(t("aegis.upgrade.copySuccess"));
  }
}

function syncTimers() {
  if (isRunning.value) {
    if (!pollTimer) {
      pollTimer = setInterval(() => {
        void fetchStatus(true);
      }, 1500);
    }
    if (!clockTimer) {
      clockTimer = setInterval(() => {
        nowTick.value = Date.now();
      }, 1000);
    }
  } else {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
    if (clockTimer) {
      clearInterval(clockTimer);
      clockTimer = null;
    }
  }
}

async function fetchStatus(silent = false) {
  if (!silent) loading.value = true;
  try {
    const res = await getSystemUpgradeStatus();
    if (res?.data) {
      status.value = res.data;
      reconnecting.value = false;
      nowTick.value = Date.now();
      syncTimers();
      if (res.data.job?.logs?.length) {
        scrollLogsToBottom();
      }
    }
  } catch (err: any) {
    if (silent && isRunning.value) {
      reconnecting.value = true;
    } else if (!silent) {
      ElMessage.error(
        err?.response?.data?.message || err?.message || "Failed to fetch upgrade status"
      );
    }
  } finally {
    if (!silent) loading.value = false;
  }
}

async function handleCustomUpload(options: UploadRequestOptions) {
  const file = options.file as File;
  if (!file.name.endsWith(".tar.gz")) {
    ElMessage.warning(t("aegis.upgrade.invalidFileType"));
    return;
  }
  uploading.value = true;
  uploadProgress.value = 5;
  try {
    const res = await uploadSystemUpgradeBundle(file, pct => {
      uploadProgress.value = pct;
    });
    uploadProgress.value = 100;
    const ver = res?.data?.version || "-";
    ElMessage.success(t("aegis.upgrade.uploadSuccess", { version: ver }));
    await fetchStatus();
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

async function handleApply(bundle: UpgradeBundleInfo) {
  try {
    await ElMessageBox.confirm(
      t("aegis.upgrade.applyConfirm", { version: bundle.version }),
      t("aegis.upgrade.applyBtn"),
      { type: "warning" }
    );
  } catch {
    return;
  }
  actionBusy.value = true;
  try {
    autoScroll.value = true;
    await applySystemUpgrade(bundle.filename);
    ElMessage.success(t("aegis.upgrade.applyStarted", { version: bundle.version }));
    await fetchStatus();
  } catch (err: any) {
    ElMessage.error(err?.response?.data?.message || err?.message || "Failed to start upgrade");
  } finally {
    actionBusy.value = false;
  }
}

async function handleDelete(bundle: UpgradeBundleInfo) {
  try {
    await ElMessageBox.confirm(
      t("aegis.upgrade.deleteConfirm", { filename: bundle.filename }),
      t("aegis.upgrade.deleteBtn"),
      { type: "warning" }
    );
  } catch {
    return;
  }
  actionBusy.value = true;
  try {
    await deleteSystemUpgradeBundle(bundle.filename);
    ElMessage.success(t("aegis.upgrade.deleteSuccess"));
    await fetchStatus();
  } catch (err: any) {
    ElMessage.error(err?.response?.data?.message || err?.message || "Failed to delete bundle");
  } finally {
    actionBusy.value = false;
  }
}

async function handleRollback(targetVersion: string) {
  try {
    await ElMessageBox.confirm(
      t("aegis.upgrade.rollbackConfirm", { version: targetVersion }),
      t("aegis.upgrade.rollbackBtn"),
      { type: "warning" }
    );
  } catch {
    return;
  }
  actionBusy.value = true;
  try {
    autoScroll.value = true;
    await rollbackSystemUpgrade(targetVersion);
    ElMessage.success(t("aegis.upgrade.rollbackStarted", { version: targetVersion }));
    await fetchStatus();
  } catch (err: any) {
    ElMessage.error(err?.response?.data?.message || err?.message || "Failed to start rollback");
  } finally {
    actionBusy.value = false;
  }
}

watch(
  () => status.value.job?.logs?.length,
  () => scrollLogsToBottom()
);

onMounted(() => {
  void fetchStatus();
});

onBeforeUnmount(() => {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
  if (clockTimer) {
    clearInterval(clockTimer);
    clockTimer = null;
  }
});
</script>

<template>
  <div class="p-4">
    <el-tabs v-model="activeTab" class="mb-2">
      <el-tab-pane :label="t('aegis.upgrade.tabPlatform')" name="platform">
        <div class="space-y-4">
          <!-- Header & Version Summary -->
    <el-card shadow="never">
      <template #header>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div class="text-base font-semibold">{{ t("aegis.upgrade.title") }}</div>
            <div class="text-xs text-gray-500 mt-0.5">{{ t("aegis.upgrade.subtitle") }}</div>
          </div>
          <div class="flex items-center gap-2">
            <el-tag :type="status.configured ? 'success' : 'info'" effect="plain">
              {{ t("aegis.upgrade.updaterStatus") }}:
              {{
                status.configured
                  ? t("aegis.upgrade.connected")
                  : t("aegis.upgrade.disconnected")
              }}
            </el-tag>
            <el-button :loading="loading" @click="fetchStatus()">
              {{ t("aegis.common.refresh") }}
            </el-button>
          </div>
        </div>
      </template>

      <el-alert
        v-if="!status.configured && !loading"
        type="warning"
        show-icon
        :closable="false"
        :title="t('aegis.upgrade.notConfiguredTitle')"
        :description="t('aegis.upgrade.notConfiguredDesc')"
        class="mb-4"
      />

      <el-alert
        v-if="versionChanged"
        type="success"
        show-icon
        :closable="false"
        class="mb-4"
      >
        <template #title>
          <div class="flex items-center justify-between gap-4">
            <span>{{ t("aegis.upgrade.reloadHint") }}</span>
            <el-button type="primary" size="small" @click="reloadPage">
              {{ t("aegis.version.reloadNow") }}
            </el-button>
          </div>
        </template>
      </el-alert>

      <div class="grid grid-cols-2 md:grid-cols-4 gap-4">
        <div class="rounded-lg border border-gray-200 dark:border-gray-700 p-3">
          <div class="text-xs text-gray-500">{{ t("aegis.upgrade.webVersion") }}</div>
          <div class="text-lg font-mono font-semibold mt-1">v{{ webVersion }}</div>
        </div>
        <div class="rounded-lg border border-gray-200 dark:border-gray-700 p-3">
          <div class="text-xs text-gray-500">{{ t("aegis.upgrade.apiVersion") }}</div>
          <div class="text-lg font-mono font-semibold mt-1">
            {{ apiVersion ? `v${apiVersion}` : "-" }}
          </div>
        </div>
        <div class="rounded-lg border border-gray-200 dark:border-gray-700 p-3">
          <div class="text-xs text-gray-500">{{ t("aegis.upgrade.hostVersion") }}</div>
          <div class="text-lg font-mono font-semibold mt-1 text-primary">
            {{ status.current_version ? `v${status.current_version}` : "-" }}
          </div>
        </div>
        <div class="rounded-lg border border-gray-200 dark:border-gray-700 p-3">
          <div class="text-xs text-gray-500">{{ t("aegis.upgrade.previousVersion") }}</div>
          <div class="text-lg font-mono font-semibold mt-1">
            {{ status.previous_version ? `v${status.previous_version}` : "-" }}
          </div>
        </div>
      </div>
    </el-card>

    <!-- Upload & Local Releases -->
    <div class="grid grid-cols-1 lg:grid-cols-3 gap-4">
      <el-card shadow="never" class="lg:col-span-2">
        <template #header>
          <span class="font-medium">{{ t("aegis.upgrade.uploadTitle") }}</span>
        </template>

        <el-upload
          drag
          :show-file-list="false"
          :disabled="!status.configured || uploading || isRunning"
          :http-request="handleCustomUpload"
          accept=".tar.gz"
        >
          <div class="py-2">
            <el-icon class="el-icon--upload"><upload-filled /></el-icon>
            <div class="text-sm font-medium">{{ t("aegis.upgrade.selectFile") }}</div>
            <div class="text-xs text-gray-500 mt-1">{{ t("aegis.upgrade.uploadHint") }}</div>
          </div>
        </el-upload>

        <div v-if="uploading || uploadProgress > 0" class="mt-3">
          <div class="text-xs text-gray-500 mb-1">{{ t("aegis.upgrade.uploading") }}</div>
          <el-progress :percentage="uploadProgress" :striped="uploading" :striped-flow="uploading" />
        </div>
      </el-card>

      <el-card shadow="never">
        <template #header>
          <span class="font-medium">{{ t("aegis.upgrade.releasesTitle") }}</span>
        </template>

        <div v-if="!filteredReleases.length" class="text-sm text-gray-400 py-6 text-center">
          {{ t("aegis.upgrade.noReleases") }}
        </div>
        <div v-else class="space-y-2 max-h-56 overflow-y-auto pr-1 custom-scroll-light">
          <div
            v-for="ver in filteredReleases"
            :key="ver"
            class="flex items-center justify-between rounded-md border border-gray-200 dark:border-gray-700 px-3 py-2"
          >
            <div class="flex items-center gap-2">
              <span class="font-mono font-medium">v{{ ver }}</span>
              <el-tag
                v-if="ver === status.current_version"
                size="small"
                type="success"
                effect="dark"
              >
                {{ t("aegis.upgrade.currentBadge") }}
              </el-tag>
            </div>
            <el-button
              v-if="ver !== status.current_version"
              size="small"
              type="warning"
              plain
              :disabled="!status.configured || isRunning || actionBusy"
              @click="handleRollback(ver)"
            >
              {{ t("aegis.upgrade.rollbackBtn") }}
            </el-button>
          </div>
        </div>
      </el-card>
    </div>

    <!-- Uploaded Bundles Table -->
    <el-card shadow="never">
      <template #header>
        <span class="font-medium">{{ t("aegis.upgrade.bundlesTitle") }}</span>
      </template>

      <el-table
        :data="status.uploaded_bundles"
        :empty-text="t('aegis.upgrade.noBundles')"
        stripe
        size="small"
      >
        <el-table-column prop="version" :label="t('aegis.upgrade.colVersion')" width="120">
          <template #default="{ row }">
            <el-tag type="primary" effect="plain" class="font-mono">v{{ row.version }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="filename" :label="t('aegis.upgrade.colFilename')" min-width="240">
          <template #default="{ row }">
            <span class="font-mono text-xs">{{ row.filename }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.colSize')" width="110">
          <template #default="{ row }">{{ formatBytes(row.size_bytes) }}</template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.colSha256')" width="160">
          <template #default="{ row }">
            <el-tooltip :content="row.sha256" placement="top">
              <span class="font-mono text-xs text-gray-500">
                {{ row.sha256 ? row.sha256.slice(0, 12) + "…" : "-" }}
              </span>
            </el-tooltip>
          </template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.colUploadedAt')" width="180">
          <template #default="{ row }">{{ formatTime(row.uploaded_at) }}</template>
        </el-table-column>
        <el-table-column :label="t('aegis.upgrade.colActions')" width="220" fixed="right">
          <template #default="{ row }">
            <el-button
              type="primary"
              size="small"
              :disabled="!status.configured || isRunning || actionBusy"
              @click="handleApply(row)"
            >
              {{ t("aegis.upgrade.applyBtn") }}
            </el-button>
            <el-button
              type="danger"
              link
              size="small"
              :disabled="!status.configured || isRunning || actionBusy"
              @click="handleDelete(row)"
            >
              {{ t("aegis.upgrade.deleteBtn") }}
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <!-- Upgrade Timeline & Live Terminal -->
    <el-card shadow="never">
      <template #header>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <span class="font-medium">{{ t("aegis.upgrade.jobTitle") }}</span>
            <template v-if="status.job">
              <el-tag
                :type="
                  status.job.status === 'succeeded'
                    ? 'success'
                    : status.job.status === 'failed'
                      ? 'danger'
                      : 'warning'
                "
                size="small"
                effect="dark"
              >
                {{
                  status.job.action === "rollback"
                    ? t("aegis.upgrade.jobActionRollback")
                    : t("aegis.upgrade.jobActionUpgrade")
                }}
                ·
                {{
                  status.job.status === "running"
                    ? t("aegis.upgrade.statusRunning")
                    : status.job.status === "succeeded"
                      ? t("aegis.upgrade.statusSucceeded")
                      : t("aegis.upgrade.statusFailed")
                }}
              </el-tag>
              <span v-if="status.job.target_version" class="font-mono text-xs text-gray-500">
                → v{{ status.job.target_version }}
              </span>
            </template>
          </div>
          <div v-if="status.job" class="flex items-center gap-3 text-xs text-gray-500">
            <span v-if="elapsedText" class="font-mono">
              {{ t("aegis.upgrade.elapsed") }}: {{ elapsedText }}
            </span>
            <span>{{ formatTime(status.job.started_at) }}</span>
          </div>
        </div>
      </template>

      <el-alert
        v-if="reconnecting"
        type="info"
        show-icon
        :closable="false"
        :title="t('aegis.upgrade.reconnecting')"
        class="mb-4"
      />

      <div v-if="!status.job" class="text-sm text-gray-400 py-8 text-center">
        {{ t("aegis.upgrade.noJob") }}
      </div>

      <div v-else class="grid grid-cols-1 xl:grid-cols-12 gap-4">
        <!-- Left: Rollout Progress Timeline -->
        <div
          class="xl:col-span-4 rounded-lg border border-gray-200 dark:border-gray-700 p-4 flex flex-col justify-between bg-gray-50/60 dark:bg-gray-900/30"
        >
          <div>
            <div class="flex items-center justify-between mb-2">
              <span class="text-sm font-medium">{{ t("aegis.upgrade.timelineTitle") }}</span>
              <span class="font-mono text-xs font-semibold text-primary">
                {{ progress.percent }}%
              </span>
            </div>
            <el-progress
              :percentage="progress.percent"
              :status="
                status.job.status === 'succeeded'
                  ? 'success'
                  : status.job.status === 'failed'
                    ? 'exception'
                    : undefined
              "
              :striped="isRunning"
              :striped-flow="isRunning"
              :stroke-width="8"
              :show-text="false"
              class="mb-5"
            />

            <el-timeline class="pl-1">
              <el-timeline-item
                v-for="step in progress.steps"
                :key="step.key"
                :timestamp="step.timestamp || ''"
                placement="top"
                :type="
                  step.status === 'finish'
                    ? 'success'
                    : step.status === 'process'
                      ? 'primary'
                      : step.status === 'error'
                        ? 'danger'
                        : 'info'
                "
                :hollow="step.status === 'wait' || step.status === 'process'"
                :size="step.status === 'process' ? 'large' : 'normal'"
              >
                <div
                  class="text-sm leading-snug"
                  :class="{
                    'font-semibold text-blue-600 dark:text-blue-400': step.status === 'process',
                    'font-medium text-rose-600 dark:text-rose-400': step.status === 'error',
                    'font-medium text-gray-800 dark:text-gray-200': step.status === 'finish',
                    'text-gray-400 dark:text-gray-500': step.status === 'wait'
                  }"
                >
                  {{ t(step.labelKey) }}
                </div>
                <p
                  v-if="step.detail"
                  class="mt-0.5 text-xs text-gray-500 dark:text-gray-400 truncate"
                  :title="step.detail"
                >
                  {{ step.detail }}
                </p>
              </el-timeline-item>
            </el-timeline>
          </div>

          <el-alert
            v-if="status.job.error"
            type="error"
            :closable="false"
            show-icon
            :title="status.job.error"
            class="mt-4"
          />
        </div>

        <!-- Right: Enhanced Dark Terminal Window -->
        <div
          class="xl:col-span-8 relative rounded-lg overflow-hidden border border-slate-800 bg-[#0d1117] shadow-inner flex flex-col"
        >
          <!-- Terminal Titlebar -->
          <div
            class="flex flex-wrap items-center justify-between gap-2 px-3 py-2 bg-[#161b22] border-b border-slate-800 text-xs text-slate-300 select-none"
          >
            <div class="flex items-center gap-2">
              <span class="flex items-center gap-1.5 mr-1">
                <span class="w-2.5 h-2.5 rounded-full bg-[#ff5f56]" />
                <span class="w-2.5 h-2.5 rounded-full bg-[#ffbd2e]" />
                <span class="w-2.5 h-2.5 rounded-full bg-[#27c93f]" />
              </span>
              <span class="font-mono font-medium text-slate-200">
                {{ t("aegis.upgrade.terminalTitle") }}
              </span>
              <span class="px-1.5 py-0.5 rounded bg-slate-800 text-slate-400 font-mono text-[11px]">
                {{ t("aegis.upgrade.linesCount", { count: formattedLogs.length }) }}
              </span>
            </div>

            <div class="flex items-center gap-1.5">
              <button
                type="button"
                class="terminal-btn"
                :class="{ 'terminal-btn-active': autoScroll }"
                @click="autoScroll = !autoScroll"
              >
                {{
                  autoScroll
                    ? t("aegis.upgrade.autoScrollOn")
                    : t("aegis.upgrade.autoScrollOff")
                }}
              </button>
              <button
                type="button"
                class="terminal-btn"
                :class="{ 'terminal-btn-active': wrapLines }"
                @click="wrapLines = !wrapLines"
              >
                {{ t("aegis.upgrade.wrapLines") }}
              </button>
              <button
                type="button"
                class="terminal-btn"
                @click="expandedTerminal = !expandedTerminal"
              >
                {{
                  expandedTerminal
                    ? t("aegis.upgrade.collapseTerminal")
                    : t("aegis.upgrade.expandTerminal")
                }}
              </button>
              <button type="button" class="terminal-btn" @click="copyAllLogs">
                {{ t("aegis.upgrade.copyLogs") }}
              </button>
            </div>
          </div>

          <!-- Terminal Log Body -->
          <div
            ref="logBoxRef"
            class="upgrade-terminal-body font-mono text-xs leading-6 px-3 py-2.5 overflow-auto flex-1 transition-all duration-200"
            :class="[
              expandedTerminal ? 'h-[540px]' : 'h-[340px]',
              wrapLines ? 'whitespace-pre-wrap break-all' : 'whitespace-pre'
            ]"
            @scroll="handleTerminalScroll"
          >
            <div
              v-for="line in formattedLogs"
              :key="line.index"
              class="flex items-start gap-2.5 px-1.5 rounded hover:bg-slate-800/50"
              :class="{ 'bg-rose-950/40': line.tone === 'error' }"
            >
              <span class="w-8 shrink-0 text-right text-slate-600 select-none tabular-nums">
                {{ line.index }}
              </span>
              <span
                v-if="line.timestamp"
                class="shrink-0 text-slate-500 select-none tabular-nums"
              >
                {{ line.timestamp }}
              </span>
              <span
                class="flex-1"
                :class="{
                  'text-emerald-400': line.tone === 'success',
                  'text-rose-400 font-medium': line.tone === 'error',
                  'text-amber-300': line.tone === 'warn',
                  'text-sky-300': line.tone === 'info',
                  'text-slate-200': line.tone === 'default'
                }"
              >
                {{ line.message }}
              </span>
            </div>
          </div>

          <!-- Floating Jump-to-Bottom Pill -->
          <button
            v-if="!autoScroll && formattedLogs.length > 0"
            type="button"
            class="absolute bottom-3 right-4 px-2.5 py-1 rounded-full bg-blue-600/90 hover:bg-blue-500 text-white text-xs shadow-lg backdrop-blur transition"
            @click="jumpToBottom"
          >
            ↓ {{ t("aegis.upgrade.scrollToBottom") }}
          </button>
        </div>
      </div>
    </el-card>
        </div>
      </el-tab-pane>

      <el-tab-pane :label="t('aegis.upgrade.tabNodes')" name="nodes">
        <NodeUpgradePanel v-if="activeTab === 'nodes'" />
      </el-tab-pane>
    </el-tabs>
  </div>
</template>

<style scoped>
.terminal-btn {
  padding: 2px 8px;
  border-radius: 4px;
  border: 1px solid #30363d;
  background: #21262d;
  color: #c9d1d9;
  font-size: 11px;
  line-height: 18px;
  cursor: pointer;
  transition: all 0.15s ease;
}

.terminal-btn:hover {
  background: #30363d;
  color: #ffffff;
}

.terminal-btn-active {
  border-color: #388bfd;
  background: rgba(56, 139, 253, 0.18);
  color: #79c0ff;
}

/* Custom thin dark scrollbar for terminal */
.upgrade-terminal-body {
  scrollbar-width: thin;
  scrollbar-color: #30363d #0d1117;
}

.upgrade-terminal-body::-webkit-scrollbar {
  width: 8px;
  height: 8px;
}

.upgrade-terminal-body::-webkit-scrollbar-track {
  background: #0d1117;
}

.upgrade-terminal-body::-webkit-scrollbar-thumb {
  background-color: #30363d;
  border-radius: 9999px;
  border: 2px solid #0d1117;
}

.upgrade-terminal-body::-webkit-scrollbar-thumb:hover {
  background-color: #484f58;
}

.upgrade-terminal-body::-webkit-scrollbar-corner {
  background: #0d1117;
}

/* Subtle scrollbar for local releases list */
.custom-scroll-light {
  scrollbar-width: thin;
  scrollbar-color: rgba(148, 163, 184, 0.5) transparent;
}

.custom-scroll-light::-webkit-scrollbar {
  width: 6px;
}

.custom-scroll-light::-webkit-scrollbar-thumb {
  background-color: rgba(148, 163, 184, 0.5);
  border-radius: 9999px;
}

.custom-scroll-light::-webkit-scrollbar-thumb:hover {
  background-color: rgba(148, 163, 184, 0.8);
}
</style>
