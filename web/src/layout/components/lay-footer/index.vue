<script setup lang="ts">
import { computed } from "vue";
import { useI18n } from "vue-i18n";
import { getConfig } from "@/config";
import { useAppVersion } from "@/composables/useAppVersion";

const { t } = useI18n();
const TITLE = getConfig("Title") || "AegisVision";

const {
  webVersion,
  webCommit,
  webBuildTime,
  apiVersion,
  apiCommit,
  updateAvailable,
  latestWebVersion,
  reloadPage
} = useAppVersion({
  notifyTitle: t("aegis.version.updateAvailableTitle"),
  notifyMessage: ver => t("aegis.version.updateAvailableMsg", { version: ver }),
  reloadLabel: t("aegis.version.reloadNow")
});

const versionTooltip = computed(() => {
  const parts = [`Web v${webVersion.value} (${webCommit.value})`];
  if (webBuildTime.value) parts.push(`Built ${webBuildTime.value}`);
  if (apiVersion.value) {
    parts.push(
      `API v${apiVersion.value}${apiCommit.value ? ` (${apiCommit.value})` : ""}`
    );
  }
  return parts.join(" · ");
});
</script>

<template>
  <footer
    class="layout-footer text-[rgba(0,0,0,0.6)] dark:text-[rgba(220,220,242,0.8)]"
  >
    <span>{{ TITLE }}</span>
    <span class="mx-2 opacity-40">|</span>
    <span class="text-xs opacity-80" :title="versionTooltip">
      Web v{{ webVersion }}
      <template v-if="apiVersion"> · API v{{ apiVersion }}</template>
    </span>
    <el-button
      v-if="updateAvailable"
      type="primary"
      link
      size="small"
      class="ml-2"
      @click="reloadPage"
    >
      {{ t("aegis.version.newVersionBadge", { version: latestWebVersion }) }}
    </el-button>
  </footer>
</template>

<style lang="scss" scoped>
.layout-footer {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  padding: 0 0 8px;
  font-size: 13px;
}
</style>
