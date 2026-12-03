<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage, ElMessageBox } from "element-plus";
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

defineOptions({
  name: "AegisSystemUpgrade"
});

const { t } = useI18n();
const { webVersion, apiVersion, reloadPage } = useAppVersion();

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
const logBoxRef = ref<HTMLPreElement | null>(null);

let pollTimer: ReturnType<typeof setInterval> | null = null;

const isRunning = computed(() => status.value.job?.status === "running");
const versionChanged = computed(() => {
  const cur = status.value.current_version;
  return Boolean(
    cur && webVersion.value && cur !== webVersion.value && status.value.job?.status === "succeeded"
  );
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

function scrollLogsToBottom() {
  nextTick(() => {
    if (logBoxRef.value) {
      logBoxRef.value.scrollTop = logBoxRef.value.scrollHeight;
    }
  });
}

function syncPolling() {
  if (isRunning.value && !pollTimer) {
    pollTimer = setInterval(() => {
      void fetchStatus(true);
    }, 1500);
  } else if (!isRunning.value && pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}

async function fetchStatus(silent = false) {
  if (!silent) loading.value = true;
  try {
    const res = await getSystemUpgradeStatus();
    if (res?.data) {
      status.value = res.data;
      reconnecting.value = false;
      syncPolling();
      if (res.data.job?.logs?.length) {
        scrollLogsToBottom();
      }
    }
  } catch (err: any) {
    if (silent && isRunning.value) {
      // Transient drop while aegis-api is rolling over; keep polling silently.
      reconnecting.value = true;
    } else if (!silent) {
      ElMessage.error(err?.response?.data?.message || err?.message || "Failed to fetch upgrade status");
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
});
</script>

<template>
  <div class="p-4 space-y-4">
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
          <div class="py-4">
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

        <div v-if="!status.available_releases.length" class="text-sm text-gray-400 py-6 text-center">
          {{ t("aegis.upgrade.noReleases") }}
        </div>
        <div v-else class="space-y-2">
          <div
            v-for="ver in status.available_releases"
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

    <!-- Live Job Progress & Terminal Log -->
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
          <span v-if="status.job" class="text-xs text-gray-400">
            {{ formatTime(status.job.started_at) }}
          </span>
        </div>
      </template>

      <el-alert
        v-if="reconnecting"
        type="info"
        show-icon
        :closable="false"
        :title="t('aegis.upgrade.reconnecting')"
        class="mb-3"
      />

      <div v-if="!status.job" class="text-sm text-gray-400 py-6 text-center">
        {{ t("aegis.upgrade.noJob") }}
      </div>
      <pre
        v-else
        ref="logBoxRef"
        class="rounded-lg bg-gray-950 text-gray-100 font-mono text-xs p-3 h-72 overflow-y-auto whitespace-pre-wrap leading-relaxed"
      >{{ status.job.logs.join("\n") }}</pre>
    </el-card>
  </div>
</template>
