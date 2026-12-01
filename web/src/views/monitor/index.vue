<script setup lang="ts">
import {
  computed,
  onActivated,
  onBeforeUnmount,
  onMounted,
  reactive,
  ref,
  watch
} from "vue";
import { useI18n } from "vue-i18n";
import { ElMessage, ElMessageBox, ElNotification } from "element-plus";
import {
  buildRealtimeWSURL,
  createMonitorPreset,
  deleteMonitorPreset,
  evidenceImageURL,
  getZonesTree,
  handleAlarm,
  listCameras,
  listMonitorPresets,
  listROIs,
  type CameraItem,
  type CameraROIItem,
  type DetectionBox,
  type MonitorPresetItem,
  type SOPRuleProgress,
  type ZoneTreeNode
} from "@/api/aegis";
import { useUserStoreHook } from "@/store/modules/user";
import { canHandleAlarms } from "@/utils/permissions";
import { playDutyAlertChime } from "@/utils/alertSound";
import { computeContainedVideoRect } from "@/utils/videoRect";
import { formatDateTime } from "@/utils/format";
import { extractErrorMessage, isCancelError, showError, showSuccess } from "@/utils/error";
import { formatRuleMode, formatSeverity } from "@/utils/aegisLabels";
import WhepPlayer from "@/components/aegis/WhepPlayer.vue";
import CanvasOverlay from "@/components/aegis/CanvasOverlay.vue";

defineOptions({ name: "AegisMonitor" });

const { t } = useI18n();
const userStore = useUserStoreHook();
const isAdmin = computed(() => (userStore.roles ?? []).includes("admin"));
const allowHandle = computed(() =>
  (userStore.roles ?? []).some(r => canHandleAlarms(r))
);

const gridSize = ref<1 | 4 | 9 | 16>(4);
const soloSlotIdx = ref<number | null>(null);
const showOverlay = ref(true);
const soundEnabled = ref(true);
const streamMode = ref<"main" | "sub">("main");
const slotStreamOverride = reactive<Record<number, "main" | "sub">>({});
const slotOverlayOverride = reactive<Record<number, boolean>>({});
const leftCollapsed = ref(false);
const rightCollapsed = ref(false);
const leftTab = ref<"zones" | "presets">("zones");
const treeSearch = ref("");
const alertSeverityFilter = ref<"all" | "critical" | "warning">("all");
const activeSlotIdx = ref(0);

const zonesTree = ref<ZoneTreeNode[]>([]);
const cameras = ref<CameraItem[]>([]);
const presets = ref<MonitorPresetItem[]>([]);
const selectedSlots = ref<string[]>(Array(16).fill(""));
const roisByCamera = reactive<Record<string, CameraROIItem[]>>({});
const videoDims = reactive<Record<string, { width: number; height: number }>>({});
const slotDims = reactive<Record<number, { width: number; height: number }>>({});
const slotElements = new Map<number, HTMLElement>();
const wallContainerRef = ref<HTMLElement | null>(null);
let slotResizeObserver: ResizeObserver | null = null;

// Tour state
const activeTourPreset = ref<MonitorPresetItem | null>(null);
const tourPage = ref(0);
let tourTimer: ReturnType<typeof setInterval> | null = null;

// Save preset dialog
const presetDialogVisible = ref(false);
const savingPreset = ref(false);
const loadError = ref("");
const presetForm = reactive({
  name: "",
  is_shared: false,
  tour_interval_seconds: 0,
  camera_ids: [] as string[]
});

const liveFrames = reactive<
  Record<
    string,
    {
      seq: number;
      detections: DetectionBox[];
      roiCounts: Record<string, number>;
      sopProgress: SOPRuleProgress[];
    }
  >
>({});

interface RealtimeAlert {
  alarm_id: string;
  camera_id: string;
  camera_name: string;
  rule_mode: string;
  title: string;
  severity: string;
  triggered_at: string;
  handled?: boolean;
}

const recentAlerts = ref<RealtimeAlert[]>([]);
const wsConnected = ref(false);
const wsDisconnectedAlert = ref(false);
let wsEverConnected = false;
let ws: WebSocket | null = null;
let wsReconnectTimer: ReturnType<typeof setTimeout> | null = null;
let unmounted = false;

const cameraMap = computed(() => {
  const m = new Map<string, CameraItem>();
  for (const c of cameras.value) m.set(c.id, c);
  return m;
});

interface TreeItem {
  id: string;
  label: string;
  isCamera: boolean;
  camera?: CameraItem;
  status?: string;
  children?: TreeItem[];
}

const combinedTree = computed<TreeItem[]>(() => {
  const q = treeSearch.value.trim().toLowerCase();
  const allCamsByZone = new Map<string, CameraItem[]>();
  const unassigned: CameraItem[] = [];

  const camMatches = (cam: CameraItem) =>
    !q ||
    cam.name.toLowerCase().includes(q) ||
    (cam.workstation_code || "").toLowerCase().includes(q) ||
    (cam.location || "").toLowerCase().includes(q);

  for (const cam of cameras.value) {
    if (cam.zone_id) {
      const list = allCamsByZone.get(cam.zone_id) ?? [];
      list.push(cam);
      allCamsByZone.set(cam.zone_id, list);
    } else if (camMatches(cam)) {
      unassigned.push(cam);
    }
  }

  const mapZone = (node: ZoneTreeNode, ancestorMatched: boolean): TreeItem | null => {
    const selfMatch = Boolean(q && node.name.toLowerCase().includes(q));
    const branchMatched = ancestorMatched || selfMatch;
    const childZones = (node.children ?? [])
      .map(ch => mapZone(ch, branchMatched))
      .filter((x): x is TreeItem => x !== null);
    const zoneCams: TreeItem[] = (allCamsByZone.get(node.id) ?? [])
      .filter(cam => branchMatched || camMatches(cam))
      .map(cam => ({
        id: `cam:${cam.id}`,
        label: cam.workstation_code
          ? `${cam.name} [${cam.workstation_code}]`
          : cam.name,
        isCamera: true,
        camera: cam,
        status: cam.status
      }));
    const children = [...childZones, ...zoneCams];
    if (q && !branchMatched && children.length === 0) return null;
    return {
      id: `zone:${node.id}`,
      label: `${node.name} (${node.online_camera_count}/${node.camera_count})`,
      isCamera: false,
      children
    };
  };

  const roots = zonesTree.value
    .map(z => mapZone(z, false))
    .filter((x): x is TreeItem => x !== null);

  if (unassigned.length > 0) {
    roots.push({
      id: "zone:unassigned",
      label: `${t("aegis.common.unassigned")} (${unassigned.length})`,
      isCamera: false,
      children: unassigned.map(cam => ({
        id: `cam:${cam.id}`,
        label: cam.workstation_code
          ? `${cam.name} [${cam.workstation_code}]`
          : cam.name,
        isCamera: true,
        camera: cam,
        status: cam.status
      }))
    });
  }
  return roots;
});

const visibleSlotEntries = computed(() => {
  if (soloSlotIdx.value !== null) {
    const idx = soloSlotIdx.value;
    return [{ idx, camId: selectedSlots.value[idx] || "" }];
  }
  return selectedSlots.value
    .slice(0, gridSize.value)
    .map((camId, idx) => ({ idx, camId }));
});

const gridTemplateStyle = computed(() => {
  const count = soloSlotIdx.value !== null ? 1 : gridSize.value;
  const cols = count === 1 ? 1 : count === 4 ? 2 : count === 9 ? 3 : 4;
  return {
    gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))`,
    gridTemplateRows: `repeat(${cols}, minmax(0, 1fr))`
  };
});

const subscribedCameraIds = computed(() =>
  Array.from(new Set(visibleSlotEntries.value.map(s => s.camId).filter(Boolean)))
);

const filteredAlerts = computed(() => {
  if (alertSeverityFilter.value === "all") return recentAlerts.value;
  return recentAlerts.value.filter(a => a.severity === alertSeverityFilter.value);
});

function effectiveStreamFor(idx: number): "main" | "sub" {
  return slotStreamOverride[idx] ?? streamMode.value;
}

function effectiveOverlayFor(idx: number): boolean {
  return slotOverlayOverride[idx] ?? showOverlay.value;
}

function setSlotRef(idx: number, el: unknown) {
  const prev = slotElements.get(idx);
  if (el === prev) return;
  if (prev && slotResizeObserver) {
    slotResizeObserver.unobserve(prev);
  }
  if (el instanceof HTMLElement) {
    slotElements.set(idx, el);
    const rect = el.getBoundingClientRect();
    if (rect.width > 0 && rect.height > 0) {
      const cur = slotDims[idx];
      if (!cur || Math.abs(cur.width - rect.width) > 0.5 || Math.abs(cur.height - rect.height) > 0.5) {
        slotDims[idx] = { width: rect.width, height: rect.height };
      }
    }
    if (slotResizeObserver) {
      slotResizeObserver.observe(el);
    }
  } else {
    slotElements.delete(idx);
  }
}

async function loadInitialData() {
  loadError.value = "";
  const [zoneRes, camRes, presetRes] = await Promise.allSettled([
    getZonesTree(),
    listCameras(),
    listMonitorPresets()
  ]);

  const errors: string[] = [];
  if (zoneRes.status === "fulfilled") {
    zonesTree.value = zoneRes.value?.data ?? [];
  } else {
    zonesTree.value = [];
    errors.push(extractErrorMessage(zoneRes.reason, t("aegis.common.loadFailed")));
  }

  if (camRes.status === "fulfilled") {
    cameras.value = camRes.value?.data ?? [];
  } else {
    cameras.value = [];
    errors.push(extractErrorMessage(camRes.reason, t("aegis.common.loadFailed")));
  }

  if (presetRes.status === "fulfilled") {
    presets.value = presetRes.value?.data ?? [];
  } else {
    presets.value = [];
    errors.push(extractErrorMessage(presetRes.reason, t("aegis.common.loadFailed")));
  }

  if (errors.length > 0) {
    loadError.value = errors[0];
    if (camRes.status === "rejected") {
      showError(camRes.reason, t("aegis.common.loadFailed"));
    } else {
      ElMessage.warning({
        message: `${t("aegis.common.partialLoadWarning")}: ${errors[0]}`,
        grouping: true,
        showClose: true
      });
    }
  }

  const validCamIds = new Set(cameras.value.map(c => c.id));
  selectedSlots.value = selectedSlots.value.map(id => (id && validCamIds.has(id) ? id : ""));

  cameras.value.slice(0, 16).forEach((cam, idx) => {
    if (!selectedSlots.value[idx]) {
      selectedSlots.value[idx] = cam.id;
    }
  });
  await Promise.all(subscribedCameraIds.value.map(loadCameraROIs));
  sendSubscribe();
}

async function loadCameraROIs(camId: string) {
  if (!camId || roisByCamera[camId]) return;
  try {
    const res = await listROIs(camId);
    roisByCamera[camId] = res?.data ?? [];
  } catch {
    roisByCamera[camId] = [];
  }
}

function onTreeNodeClick(item: TreeItem) {
  if (!item.isCamera || !item.camera) return;
  if (soloSlotIdx.value !== null) {
    selectedSlots.value[soloSlotIdx.value] = item.camera.id;
    return;
  }
  const idx = activeSlotIdx.value < gridSize.value ? activeSlotIdx.value : 0;
  selectedSlots.value[idx] = item.camera.id;
  activeSlotIdx.value = (idx + 1) % gridSize.value;
}

function clearSlot(idx: number) {
  selectedSlots.value[idx] = "";
  delete slotStreamOverride[idx];
  delete slotOverlayOverride[idx];
  if (soloSlotIdx.value === idx) {
    soloSlotIdx.value = null;
  }
}

function toggleSolo(idx: number) {
  if (gridSize.value === 1) return;
  soloSlotIdx.value = soloSlotIdx.value === idx ? null : idx;
}

function applyPreset(preset: MonitorPresetItem) {
  stopTour();
  soloSlotIdx.value = null;
  gridSize.value = preset.grid_size;
  const next = Array(16).fill("");
  (preset.camera_ids ?? []).slice(0, 16).forEach((id, idx) => {
    next[idx] = id;
  });
  selectedSlots.value = next;

  if (preset.tour_interval_seconds > 0 && (preset.camera_ids?.length ?? 0) > preset.grid_size) {
    startTour(preset);
  }
}

function startTour(preset: MonitorPresetItem) {
  stopTour();
  activeTourPreset.value = preset;
  tourPage.value = 0;
  const intervalMs = Math.max(5, preset.tour_interval_seconds || 15) * 1000;
  tourTimer = setInterval(() => {
    const list = preset.camera_ids ?? [];
    if (list.length === 0) return;
    const totalPages = Math.max(1, Math.ceil(list.length / preset.grid_size));
    tourPage.value = (tourPage.value + 1) % totalPages;
    const start = tourPage.value * preset.grid_size;
    const next = Array(16).fill("");
    list.slice(start, start + preset.grid_size).forEach((id, idx) => {
      next[idx] = id;
    });
    selectedSlots.value = next;
  }, intervalMs);
}

function stopTour() {
  if (tourTimer) {
    clearInterval(tourTimer);
    tourTimer = null;
  }
  activeTourPreset.value = null;
}

function openSavePreset() {
  presetForm.name = "";
  presetForm.is_shared = false;
  presetForm.tour_interval_seconds = 0;
  presetForm.camera_ids = Array.from(new Set(selectedSlots.value.filter(Boolean)));
  presetDialogVisible.value = true;
}

async function submitPreset() {
  if (!presetForm.name.trim()) {
    ElMessage.warning(t("aegis.monitor.presetName"));
    return;
  }
  savingPreset.value = true;
  try {
    await createMonitorPreset({
      name: presetForm.name.trim(),
      is_shared: isAdmin.value ? presetForm.is_shared : false,
      grid_size: gridSize.value,
      camera_ids: presetForm.camera_ids,
      tour_interval_seconds: presetForm.tour_interval_seconds
    });
    presetDialogVisible.value = false;
    showSuccess(t("aegis.common.saveSuccess"));
    const res = await listMonitorPresets();
    presets.value = res?.data ?? [];
  } catch (err: any) {
    showError(err);
  } finally {
    savingPreset.value = false;
  }
}

async function removePreset(id: string) {
  try {
    await ElMessageBox.confirm(
      t("aegis.common.confirmDelete"),
      t("aegis.common.confirmTitle"),
      { type: "warning" }
    );
    await deleteMonitorPreset(id);
    if (activeTourPreset.value?.id === id) stopTour();
    const res = await listMonitorPresets();
    presets.value = res?.data ?? [];
    showSuccess(t("aegis.common.deleteSuccess"));
  } catch (err: any) {
    if (isCancelError(err)) return;
    showError(err);
  }
}

function toggleFullscreen() {
  const el = wallContainerRef.value;
  if (!el) return;
  if (document.fullscreenElement) {
    void document.exitFullscreen();
  } else {
    void el.requestFullscreen?.();
  }
}

function captureSlotSnapshot(idx: number, camId: string, videoEl?: HTMLVideoElement | null) {
  const container = slotElements.get(idx);
  if (!container) return;
  const video = videoEl || (container.querySelector("video") as HTMLVideoElement | null);
  const overlay = container.querySelector("canvas") as HTMLCanvasElement | null;
  if (!video || video.readyState < 2 || video.videoWidth === 0) {
    ElMessage.warning(t("aegis.monitor.snapshotNotReady"));
    return;
  }
  const w = video.videoWidth || container.clientWidth || 640;
  const h = video.videoHeight || container.clientHeight || 360;
  const out = document.createElement("canvas");
  out.width = w;
  out.height = h;
  const ctx = out.getContext("2d");
  if (!ctx) return;
  ctx.fillStyle = "#000";
  ctx.fillRect(0, 0, w, h);
  ctx.drawImage(video, 0, 0, w, h);
  if (overlay && effectiveOverlayFor(idx) && overlay.width > 0 && overlay.height > 0) {
    const crop = computeContainedVideoRect(overlay.width, overlay.height, w, h);
    ctx.drawImage(overlay, crop.x, crop.y, crop.width, crop.height, 0, 0, w, h);
  }
  const link = document.createElement("a");
  const camName = cameraMap.value.get(camId)?.name || camId;
  link.download = `${camName}-${Date.now()}.png`;
  link.href = out.toDataURL("image/png");
  link.click();
  showSuccess(t("aegis.monitor.snapshotSaved"));
}

async function quickHandleAlert(
  alert: RealtimeAlert,
  status: "confirmed" | "false_positive"
) {
  try {
    await handleAlarm(alert.alarm_id, {
      handle_status: status,
      handle_note: t("aegis.monitor.quickHandleNote")
    });
    alert.handled = true;
    showSuccess(t("aegis.common.actionSuccess"));
  } catch (err: any) {
    showError(err);
  }
}

function sendSubscribe() {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(
      JSON.stringify({
        type: "subscribe",
        camera_ids: subscribedCameraIds.value
      })
    );
  }
}

function closeWS() {
  if (wsReconnectTimer) {
    clearTimeout(wsReconnectTimer);
    wsReconnectTimer = null;
  }
  if (ws) {
    ws.onopen = null;
    ws.onmessage = null;
    ws.onclose = null;
    ws.close();
    ws = null;
  }
}

function connectWS() {
  if (unmounted) return;
  closeWS();
  const socket = new WebSocket(buildRealtimeWSURL());
  ws = socket;

  socket.onopen = () => {
    const reconnected = wsEverConnected && wsDisconnectedAlert.value;
    wsEverConnected = true;
    wsConnected.value = true;
    wsDisconnectedAlert.value = false;
    sendSubscribe();
    if (reconnected) {
      showSuccess(t("aegis.monitor.wsReconnected"));
    }
  };

  socket.onmessage = evt => {
    try {
      const msg = JSON.parse(evt.data);
      if (msg.type === "frame_detections" && msg.camera_id) {
        const prevSeq = liveFrames[msg.camera_id]?.seq ?? 0;
        liveFrames[msg.camera_id] = {
          seq: prevSeq + 1,
          detections: msg.detections ?? [],
          roiCounts: msg.roi_counts ?? {},
          sopProgress: Array.isArray(msg.sop_progress) ? msg.sop_progress : []
        };
      } else if (msg.type === "alarm_alert") {
        recentAlerts.value = [msg, ...recentAlerts.value].slice(0, 80);
        if (msg.severity === "critical") {
          if (soundEnabled.value) {
            playDutyAlertChime();
          }
          ElNotification({
            title: msg.title,
            message: `${msg.camera_name} · ${formatRuleMode(msg.rule_mode, t)}`,
            type: "error",
            duration: 5000
          });
        }
      }
    } catch {
      // Ignore malformed WS payloads
    }
  };

  socket.onclose = () => {
    wsConnected.value = false;
    wsDisconnectedAlert.value = true;
    if (unmounted) return;
    wsReconnectTimer = setTimeout(connectWS, 3000);
  };
}

function onVideoResize(camId: string, size: { width: number; height: number }) {
  videoDims[camId] = size;
}

watch(gridSize, () => {
  soloSlotIdx.value = null;
});

watch(streamMode, () => {
  for (const key of Object.keys(slotStreamOverride)) {
    delete slotStreamOverride[Number(key)];
  }
});

watch(showOverlay, () => {
  for (const key of Object.keys(slotOverlayOverride)) {
    delete slotOverlayOverride[Number(key)];
  }
});

watch(subscribedCameraIds, ids => {
  ids.forEach(id => void loadCameraROIs(id));
  sendSubscribe();
});

onMounted(() => {
  unmounted = false;
  if (typeof ResizeObserver !== "undefined") {
    slotResizeObserver = new ResizeObserver(entries => {
      for (const entry of entries) {
        const el = entry.target as HTMLElement;
        for (const [idx, mapped] of slotElements.entries()) {
          if (mapped === el) {
            const w = entry.contentRect.width;
            const h = entry.contentRect.height;
            const cur = slotDims[idx];
            if (!cur || Math.abs(cur.width - w) > 0.5 || Math.abs(cur.height - h) > 0.5) {
              slotDims[idx] = { width: w, height: h };
            }
            break;
          }
        }
      }
    });
    for (const el of slotElements.values()) {
      slotResizeObserver.observe(el);
    }
  }
  void loadInitialData();
  connectWS();
});

onActivated(() => {
  void loadInitialData();
});

onBeforeUnmount(() => {
  unmounted = true;
  stopTour();
  if (slotResizeObserver) {
    slotResizeObserver.disconnect();
    slotResizeObserver = null;
  }
  closeWS();
});
</script>

<template>
  <div ref="wallContainerRef" class="monitor-shell">
    <!-- Top Duty Control Bar -->
    <div class="monitor-toolbar">
      <div class="monitor-toolbar__group">
        <el-button size="small" :type="leftCollapsed ? 'default' : 'primary'" plain @click="leftCollapsed = !leftCollapsed">
          {{ t("aegis.monitor.zoneTree") }}
        </el-button>

        <el-radio-group v-model="gridSize" size="small" data-test="grid-selector">
          <el-radio-button :value="1">{{ t("aegis.monitor.grid1") }}</el-radio-button>
          <el-radio-button :value="4">{{ t("aegis.monitor.grid4") }}</el-radio-button>
          <el-radio-button :value="9">{{ t("aegis.monitor.grid9") }}</el-radio-button>
          <el-radio-button :value="16">{{ t("aegis.monitor.grid16") }}</el-radio-button>
        </el-radio-group>

        <el-button v-if="soloSlotIdx !== null" size="small" type="primary" @click="soloSlotIdx = null">
          {{ t("aegis.monitor.exitSolo") }}
        </el-button>

        <el-radio-group v-model="streamMode" size="small">
          <el-radio-button value="main">{{ t("aegis.monitor.mainStream") }}</el-radio-button>
          <el-radio-button value="sub">{{ t("aegis.monitor.subStream") }}</el-radio-button>
        </el-radio-group>

        <el-button
          size="small"
          :type="showOverlay ? 'primary' : 'default'"
          plain
          @click="showOverlay = !showOverlay"
        >
          {{ showOverlay ? t("aegis.monitor.overlayOn") : t("aegis.monitor.overlayOff") }}
        </el-button>

        <el-button
          size="small"
          :type="soundEnabled ? 'warning' : 'default'"
          plain
          data-test="sound-toggle"
          @click="soundEnabled = !soundEnabled"
        >
          {{ soundEnabled ? t("aegis.monitor.soundOn") : t("aegis.monitor.soundOff") }}
        </el-button>

        <el-button size="small" @click="openSavePreset">
          {{ t("aegis.monitor.savePreset") }}
        </el-button>

        <el-button
          v-if="activeTourPreset"
          size="small"
          type="danger"
          plain
          @click="stopTour"
        >
          {{ t("aegis.monitor.stopTour") }} ({{ activeTourPreset.name }})
        </el-button>

        <el-button size="small" @click="toggleFullscreen">
          {{ t("aegis.monitor.fullscreen") }}
        </el-button>
      </div>

      <div class="monitor-toolbar__group">
        <span class="hidden xl:inline text-xs text-zinc-400">
          {{ t("aegis.monitor.doubleClickSolo") }}
        </span>
        <el-tag :type="wsConnected ? 'success' : 'danger'" size="small" effect="light">
          {{ wsConnected ? t("aegis.monitor.wsConnected") : t("aegis.monitor.wsDisconnected") }}
        </el-tag>
        <el-button size="small" :type="rightCollapsed ? 'default' : 'primary'" plain @click="rightCollapsed = !rightCollapsed">
          {{ t("aegis.monitor.realtimeAlarms") }} ({{ filteredAlerts.length }})
        </el-button>
      </div>
    </div>

    <el-alert
      v-if="loadError"
      type="error"
      show-icon
      closable
      :title="t('aegis.common.loadFailed')"
      class="shrink-0"
      @close="loadError = ''"
    >
      <template #default>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span>{{ loadError }}</span>
          <el-button size="small" type="danger" plain @click="loadInitialData">
            {{ t("aegis.common.retry") }}
          </el-button>
        </div>
      </template>
    </el-alert>

    <el-alert
      v-else-if="wsDisconnectedAlert && !wsConnected"
      type="warning"
      show-icon
      :closable="false"
      class="shrink-0"
    >
      <template #title>
        <div class="flex flex-wrap items-center justify-between gap-2 w-full">
          <span>{{ t("aegis.monitor.wsDisconnectedBanner") }}</span>
          <el-button size="small" type="warning" plain @click="connectWS">
            {{ t("aegis.monitor.wsReconnectNow") }}
          </el-button>
        </div>
      </template>
    </el-alert>

    <!-- 3-Column Duty Workspace -->
    <div class="monitor-workspace">
      <!-- Left Collapsible Sidebar: Zone Tree + Tour Presets -->
      <aside v-show="!leftCollapsed" class="monitor-sidebar monitor-sidebar--left">
        <el-tabs v-model="leftTab" stretch class="monitor-tabs">
          <el-tab-pane :label="t('aegis.monitor.zoneTree')" name="zones">
            <div class="monitor-tab-body">
              <el-input
                v-model="treeSearch"
                size="small"
                clearable
                :placeholder="t('aegis.monitor.searchCamera')"
                class="mb-2 shrink-0"
                data-test="zone-tree-search"
              />
              <el-scrollbar class="monitor-sidebar__scroll">
                <el-tree
                  :data="combinedTree"
                  node-key="id"
                  default-expand-all
                  :expand-on-click-node="false"
                  @node-click="onTreeNodeClick"
                >
                  <template #default="{ data }">
                    <div class="flex items-center gap-1.5 text-xs truncate">
                      <span
                        v-if="data.isCamera"
                        class="w-2 h-2 rounded-full inline-block shrink-0"
                        :class="data.status === 'online' ? 'bg-emerald-500' : 'bg-zinc-400'"
                      />
                      <span class="truncate">{{ data.label }}</span>
                    </div>
                  </template>
                </el-tree>
              </el-scrollbar>
            </div>
          </el-tab-pane>

          <el-tab-pane :label="t('aegis.monitor.presets')" name="presets">
            <el-scrollbar class="monitor-sidebar__scroll">
              <el-empty
                v-if="presets.length === 0"
                :image-size="56"
                :description="t('aegis.monitor.noPresets')"
              />
              <div v-else class="flex flex-col gap-2 pr-1">
                <div
                  v-for="p in presets"
                  :key="p.id"
                  class="p-2 rounded border text-xs flex flex-col gap-1 hover:border-blue-400 cursor-pointer"
                  @click="applyPreset(p)"
                >
                  <div class="flex items-center justify-between font-medium">
                    <span class="truncate">{{ p.name }}</span>
                    <el-tag size="small" type="info">{{ p.grid_size }}G</el-tag>
                  </div>
                  <div class="flex items-center justify-between text-zinc-400">
                    <span>{{ p.is_shared ? t("aegis.monitor.shared") : t("aegis.monitor.private") }}</span>
                    <el-button
                      v-if="!p.is_shared || isAdmin"
                      link
                      type="danger"
                      size="small"
                      @click.stop="removePreset(p.id)"
                    >
                      {{ t("aegis.common.delete") }}
                    </el-button>
                  </div>
                </div>
              </div>
            </el-scrollbar>
          </el-tab-pane>
        </el-tabs>
      </aside>

      <!-- Center Video Wall -->
      <section
        class="monitor-wall"
        :style="gridTemplateStyle"
        data-test="video-wall"
      >
        <div
          v-for="{ idx, camId } in visibleSlotEntries"
          :key="idx"
          :ref="el => setSlotRef(idx, el)"
          data-test="video-tile"
          class="monitor-tile"
          :class="{ 'is-active': activeSlotIdx === idx }"
          @click="activeSlotIdx = idx"
        >
          <template v-if="camId">
            <WhepPlayer
              class="monitor-tile__player"
              :camera-id="camId"
              :camera-name="cameraMap.get(camId)?.name || camId"
              :workstation-code="cameraMap.get(camId)?.workstation_code || ''"
              :stream="effectiveStreamFor(idx)"
              :show-overlay="effectiveOverlayFor(idx)"
              :closable="true"
              :fullscreen-target="slotElements.get(idx) ?? null"
              @video-resize="sz => onVideoResize(camId, sz)"
              @update:stream="val => (slotStreamOverride[idx] = val)"
              @update:show-overlay="val => (slotOverlayOverride[idx] = val)"
              @snapshot="video => captureSlotSnapshot(idx, camId, video)"
              @close="clearSlot(idx)"
              @toggle-solo="toggleSolo(idx)"
            />
            <CanvasOverlay
              :container-width="slotDims[idx]?.width || 640"
              :container-height="slotDims[idx]?.height || 360"
              :video-width="videoDims[camId]?.width ?? 1920"
              :video-height="videoDims[camId]?.height ?? 1080"
              :visible="effectiveOverlayFor(idx)"
              :frame-seq="liveFrames[camId]?.seq ?? 0"
              :detections="liveFrames[camId]?.detections ?? []"
              :rois="roisByCamera[camId] ?? []"
              :roi-counts="liveFrames[camId]?.roiCounts ?? {}"
            />
            <!-- Live Workstation SOP Step Progress Bar -->
            <div
              v-if="(liveFrames[camId]?.sopProgress?.length ?? 0) > 0"
              data-test="sop-progress-bar"
              class="monitor-sop-bar"
            >
              <div
                v-for="sop in liveFrames[camId].sopProgress"
                :key="sop.rule_id"
                class="bg-black/80 text-white rounded px-2 py-1 text-[11px] flex flex-wrap items-center gap-1.5 border border-white/15"
              >
                <span class="font-semibold text-amber-300 shrink-0">{{ sop.rule_name }}</span>
                <span
                  v-for="(step, sIdx) in sop.steps"
                  :key="step.step_id"
                  class="px-1.5 py-0.5 rounded text-[10px]"
                  :class="{
                    'bg-emerald-600/90 text-white': step.status === 'completed',
                    'bg-blue-600/95 text-white ring-1 ring-blue-300': step.status === 'active',
                    'bg-red-600/95 text-white': step.status === 'violated',
                    'bg-zinc-700/80 text-zinc-300 line-through': step.status === 'skipped',
                    'bg-zinc-800/90 text-zinc-400': step.status === 'pending'
                  }"
                >
                  {{ sIdx + 1 }}. {{ step.name }}
                </span>
              </div>
            </div>
          </template>

          <!-- Clean Empty Slot Picker -->
          <div v-else class="monitor-empty-slot">
            <div class="text-xs text-slate-400 mb-2">
              #{{ idx + 1 }} · {{ t("aegis.monitor.clickTreeToAdd") }}
            </div>
            <el-select
              v-model="selectedSlots[idx]"
              size="small"
              filterable
              clearable
              :placeholder="t('aegis.monitor.selectCamera')"
              class="w-48"
              @click.stop
            >
              <el-option
                v-for="c in cameras"
                :key="c.id"
                :label="c.workstation_code ? `${c.name} [${c.workstation_code}]` : c.name"
                :value="c.id"
              />
            </el-select>
          </div>
        </div>
      </section>

      <!-- Right Collapsible Sidebar: Realtime Alert Stream + Quick Handle -->
      <aside v-show="!rightCollapsed" class="monitor-sidebar monitor-sidebar--right">
        <div class="flex items-center justify-between mb-2">
          <span class="font-semibold text-sm">{{ t("aegis.monitor.realtimeAlarms") }}</span>
          <el-select v-model="alertSeverityFilter" size="small" class="w-28">
            <el-option :label="t('aegis.monitor.allSeverities')" value="all" />
            <el-option :label="formatSeverity('critical', t)" value="critical" />
            <el-option :label="formatSeverity('warning', t)" value="warning" />
          </el-select>
        </div>

        <el-scrollbar class="monitor-sidebar__scroll">
          <div class="flex flex-col gap-2 pr-1">
            <div
              v-for="alert in filteredAlerts"
              :key="alert.alarm_id"
              class="p-2.5 rounded-md border text-xs flex flex-col gap-1.5"
              :class="
                alert.severity === 'critical'
                  ? 'border-red-300 bg-red-50/40 dark:bg-red-950/30'
                  : 'border-amber-200 bg-amber-50/40 dark:bg-amber-950/20'
              "
            >
              <div class="flex items-center justify-between font-medium gap-1">
                <span class="truncate">{{ alert.title }}</span>
                <el-tag size="small" :type="alert.severity === 'critical' ? 'danger' : 'warning'">
                  {{ formatSeverity(alert.severity, t) }}
                </el-tag>
              </div>
              <div class="text-zinc-500 truncate">{{ alert.camera_name }} · {{ formatRuleMode(alert.rule_mode, t) }}</div>
              <img
                :src="evidenceImageURL(alert.alarm_id)"
                :alt="alert.title"
                class="w-full aspect-video object-cover rounded bg-black/80"
                loading="lazy"
                @error="e => { (e.target as HTMLImageElement).style.display = 'none'; }"
              />
              <div class="flex items-center justify-between text-zinc-400 aegis-tabular">
                <span>{{ formatDateTime(alert.triggered_at) }}</span>
                <div v-if="allowHandle && !alert.handled" class="flex gap-1">
                  <el-button size="small" type="success" link @click="quickHandleAlert(alert, 'confirmed')">
                    {{ t("aegis.alarms.confirm") }}
                  </el-button>
                  <el-button size="small" type="warning" link @click="quickHandleAlert(alert, 'false_positive')">
                    {{ t("aegis.alarms.falsePositive") }}
                  </el-button>
                </div>
                <el-tag v-else-if="alert.handled" size="small" type="success">{{ t("aegis.monitor.handledOk") }}</el-tag>
              </div>
            </div>
            <el-empty
              v-if="filteredAlerts.length === 0"
              :image-size="56"
              :description="t('aegis.dashboard.noRecentAlerts')"
            />
          </div>
        </el-scrollbar>
      </aside>
    </div>

    <!-- Save Tour Preset Dialog -->
    <el-dialog v-model="presetDialogVisible" :title="t('aegis.monitor.savePreset')" width="480px">
      <el-form label-width="120px" size="small">
        <el-form-item :label="t('aegis.monitor.presetName')">
          <el-input v-model="presetForm.name" />
        </el-form-item>
        <el-form-item :label="t('aegis.monitor.selectCamera')">
          <el-select
            v-model="presetForm.camera_ids"
            multiple
            filterable
            collapse-tags
            collapse-tags-tooltip
            class="w-full"
          >
            <el-option
              v-for="c in cameras"
              :key="c.id"
              :label="c.workstation_code ? `${c.name} [${c.workstation_code}]` : c.name"
              :value="c.id"
            />
          </el-select>
        </el-form-item>
        <el-form-item :label="t('aegis.monitor.tourInterval')">
          <el-input-number v-model="presetForm.tour_interval_seconds" :min="0" :max="600" />
        </el-form-item>
        <el-form-item v-if="isAdmin" :label="t('aegis.monitor.sharedPreset')">
          <el-switch v-model="presetForm.is_shared" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="presetDialogVisible = false">{{ t("aegis.common.cancel") }}</el-button>
        <el-button type="primary" :loading="savingPreset" @click="submitPreset">{{ t("aegis.common.save") }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.monitor-shell {
  display: flex;
  flex-direction: column;
  gap: 10px;
  height: calc(100vh - 166px);
  min-height: 480px;
  overflow: hidden;
}

.monitor-toolbar {
  display: flex;
  flex-wrap: wrap;
  flex-shrink: 0;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  background: var(--el-card-bg-color, var(--el-bg-color-overlay));
  border: 1px solid var(--el-card-border-color, var(--el-border-color-light));
  border-radius: var(--el-card-border-radius, 4px);
}

.monitor-toolbar__group {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.monitor-workspace {
  display: flex;
  gap: 10px;
  flex: 1 1 auto;
  min-height: 0;
  overflow: hidden;
}

.monitor-sidebar {
  display: flex;
  flex-direction: column;
  flex-shrink: 0;
  background: var(--el-card-bg-color, var(--el-bg-color-overlay));
  border: 1px solid var(--el-card-border-color, var(--el-border-color-light));
  border-radius: var(--el-card-border-radius, 4px);
  padding: 10px;
  min-height: 0;
  overflow: hidden;
}

.monitor-sidebar--left {
  width: 256px;
}

.monitor-sidebar--right {
  width: 300px;
}

.monitor-tabs {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
}

.monitor-tabs :deep(.el-tabs__content) {
  flex: 1 1 auto;
  min-height: 0;
}

.monitor-tabs :deep(.el-tab-pane) {
  height: 100%;
  display: flex;
  flex-direction: column;
  min-height: 0;
}

.monitor-tab-body {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

.monitor-sidebar__scroll {
  flex: 1 1 auto;
  min-height: 0;
}

.monitor-wall {
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  display: grid;
  gap: 8px;
  overflow: hidden;
}

.monitor-tile {
  position: relative;
  width: 100%;
  height: 100%;
  min-height: 0;
  background: #090d16;
  border-radius: 6px;
  overflow: hidden;
  border: 1px solid rgb(51 65 85 / 80%);
  transition: border-color 150ms ease;
}

.monitor-tile__player {
  position: absolute;
  inset: 0;
}

.monitor-tile.is-active {
  border-color: var(--el-color-primary);
  box-shadow: 0 0 0 1px var(--el-color-primary);
}

.monitor-sop-bar {
  position: absolute;
  right: 8px;
  bottom: 42px;
  left: 8px;
  z-index: 15;
  display: flex;
  flex-direction: column;
  gap: 4px;
  pointer-events: none;
}

.monitor-empty-slot {
  width: 100%;
  height: 100%;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 12px;
  background: radial-gradient(circle at center, #111827 0%, #090d16 100%);
}
</style>
