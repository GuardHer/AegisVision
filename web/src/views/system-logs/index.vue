<script setup lang="ts">
import { onMounted, reactive, ref } from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage } from "element-plus";
import {
  createOpsSession,
  getLogPolicy,
  updateLogPolicy,
  type LogPolicy
} from "@/api/aegis";
import { showError } from "@/utils/error";

defineOptions({ name: "AegisSystemLogs" });

const { t } = useI18n();

const sessionReady = ref(false);
const sessionLoading = ref(false);
const sessionError = ref("");
const iframeKey = ref(0);
const vmuiUrl = "/ops-logs/select/vmui/";

const updaterConnected = ref(true);
const policyDialogVisible = ref(false);
const savingPolicy = ref(false);

const policy = reactive<LogPolicy>({
  retention_period_days: 30,
  max_disk_gb: 10,
  future_retention_days: 2,
  memory_allowed_percent: 30,
  max_query_duration_sec: 30,
  max_concurrent_queries: 4,
  logger_level: "INFO"
});

const editForm = reactive<LogPolicy>({ ...policy });

async function initSession() {
  sessionLoading.value = true;
  sessionError.value = "";
  try {
    await createOpsSession();
    sessionReady.value = true;
    iframeKey.value += 1;
  } catch (err: any) {
    sessionReady.value = false;
    sessionError.value = err?.message || t("aegis.systemLogs.sessionFailed");
    showError(err, t("aegis.systemLogs.sessionFailed"));
  } finally {
    sessionLoading.value = false;
  }
}

async function loadPolicy() {
  try {
    const res = await getLogPolicy();
    if (res?.data) {
      updaterConnected.value = res.data.updater_connected;
      if (res.data.policy) {
        Object.assign(policy, res.data.policy);
      }
    }
  } catch {
    updaterConnected.value = false;
  }
}

function openPolicyDialog() {
  Object.assign(editForm, policy);
  policyDialogVisible.value = true;
}

async function submitPolicy() {
  savingPolicy.value = true;
  try {
    const res = await updateLogPolicy({ ...editForm });
    if (res?.data?.policy) {
      Object.assign(policy, res.data.policy);
    } else {
      Object.assign(policy, editForm);
    }
    policyDialogVisible.value = false;
    ElMessage.success(t("aegis.systemLogs.policySaved"));
    setTimeout(() => {
      iframeKey.value += 1;
    }, 1500);
  } catch (err: any) {
    showError(err, t("aegis.systemLogs.policySaveFailed"));
  } finally {
    savingPolicy.value = false;
  }
}

function openInNewTab() {
  window.open(vmuiUrl, "_blank", "noopener,noreferrer");
}

onMounted(() => {
  void Promise.all([initSession(), loadPolicy()]);
});
</script>

<template>
  <div class="p-4 flex flex-col gap-3 h-[calc(100vh-110px)]">
    <el-card shadow="never" class="shrink-0">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 class="text-lg font-semibold m-0">
            {{ t("aegis.systemLogs.title") }}
          </h2>
          <p class="text-xs text-gray-500 mt-1 mb-0">
            {{ t("aegis.systemLogs.subtitle") }}
          </p>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <el-tag size="small" type="info" effect="plain">
            {{ t("aegis.systemLogs.badgeRetention", { days: policy.retention_period_days }) }}
          </el-tag>
          <el-tag size="small" type="info" effect="plain">
            {{ t("aegis.systemLogs.badgeMaxDisk", { gb: policy.max_disk_gb }) }}
          </el-tag>
          <el-tag size="small" type="info" effect="plain">
            {{ t("aegis.systemLogs.badgeMemory", { pct: policy.memory_allowed_percent }) }}
          </el-tag>
          <el-button
            size="small"
            type="primary"
            plain
            :disabled="!updaterConnected"
            @click="openPolicyDialog"
          >
            {{ t("aegis.systemLogs.policyBtn") }}
          </el-button>
          <el-button
            size="small"
            :loading="sessionLoading"
            @click="initSession"
          >
            {{ t("aegis.systemLogs.refreshSession") }}
          </el-button>
          <el-button
            size="small"
            :disabled="!sessionReady"
            @click="openInNewTab"
          >
            {{ t("aegis.systemLogs.openNewTab") }}
          </el-button>
        </div>
      </div>

      <el-alert
        v-if="sessionError"
        class="mt-3"
        type="error"
        show-icon
        :closable="false"
        :title="sessionError"
      />
    </el-card>

    <div
      v-loading="sessionLoading && !sessionReady"
      class="flex-1 min-h-[420px] rounded border border-gray-200 dark:border-gray-700 overflow-hidden bg-white dark:bg-gray-900"
    >
      <iframe
        v-if="sessionReady"
        :key="iframeKey"
        :src="vmuiUrl"
        class="w-full h-full border-0"
        title="VictoriaLogs vmui"
      />
    </div>

    <el-dialog
      v-model="policyDialogVisible"
      :title="t('aegis.systemLogs.policyDialogTitle')"
      width="560px"
    >
      <el-alert
        type="info"
        show-icon
        :closable="false"
        class="mb-4"
        :title="t('aegis.systemLogs.policyRestartNotice')"
      />
      <el-form label-width="190px" size="small">
        <el-form-item :label="t('aegis.systemLogs.fieldRetentionDays')">
          <el-input-number
            v-model="editForm.retention_period_days"
            :min="1"
            :max="365"
          />
        </el-form-item>
        <el-form-item :label="t('aegis.systemLogs.fieldMaxDiskGB')">
          <el-input-number
            v-model="editForm.max_disk_gb"
            :min="1"
            :max="500"
          />
        </el-form-item>
        <el-form-item :label="t('aegis.systemLogs.fieldFutureRetentionDays')">
          <el-input-number
            v-model="editForm.future_retention_days"
            :min="1"
            :max="30"
          />
        </el-form-item>
        <el-form-item :label="t('aegis.systemLogs.fieldMemoryPercent')">
          <el-input-number
            v-model="editForm.memory_allowed_percent"
            :min="10"
            :max="60"
          />
        </el-form-item>
        <el-form-item :label="t('aegis.systemLogs.fieldMaxQueryDurationSec')">
          <el-input-number
            v-model="editForm.max_query_duration_sec"
            :min="5"
            :max="300"
          />
        </el-form-item>
        <el-form-item :label="t('aegis.systemLogs.fieldMaxConcurrentQueries')">
          <el-input-number
            v-model="editForm.max_concurrent_queries"
            :min="1"
            :max="16"
          />
        </el-form-item>
        <el-form-item :label="t('aegis.systemLogs.fieldLoggerLevel')">
          <el-select v-model="editForm.logger_level" class="w-40">
            <el-option label="INFO" value="INFO" />
            <el-option label="WARN" value="WARN" />
            <el-option label="ERROR" value="ERROR" />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="policyDialogVisible = false">
          {{ t("aegis.common.cancel") }}
        </el-button>
        <el-button
          type="primary"
          :loading="savingPolicy"
          @click="submitPolicy"
        >
          {{ t("aegis.common.save") }}
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>
