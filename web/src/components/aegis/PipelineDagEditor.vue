<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { useI18n } from "vue-i18n";
import { VueFlow, type Connection, type Edge, type Node } from "@vue-flow/core";
import { Background } from "@vue-flow/background";
import { Controls } from "@vue-flow/controls";
import "@vue-flow/core/dist/style.css";
import "@vue-flow/core/dist/theme-default.css";
import type {
  DAGNodeSpec,
  DAGEdgeSpec,
  DAGSpec,
  OperatorRole,
  OperatorVersionItem
} from "@/api/aegis";
import { formatOperatorRole } from "@/utils/aegisLabels";
import OperatorParamsForm from "@/components/aegis/OperatorParamsForm.vue";

defineOptions({ name: "PipelineDagEditor" });

const props = withDefaults(
  defineProps<{
    modelValue: DAGSpec;
    operatorVersions: OperatorVersionItem[];
    saving?: boolean;
  }>(),
  {
    saving: false
  }
);

const emit = defineEmits<{
  (e: "update:modelValue", value: DAGSpec): void;
  (e: "save", value: DAGSpec): void;
  (e: "check-nodes", operatorVersionIds: string[]): void;
}>();

const { t, locale } = useI18n();
const uiLocale = computed(() => (locale.value.startsWith("zh") ? "zh-CN" : "en"));

const localDag = ref<DAGSpec>({
  target_fps: props.modelValue?.target_fps || 5,
  nodes: [...(props.modelValue?.nodes ?? [])],
  edges: [...(props.modelValue?.edges ?? [])]
});
const selectedNodeId = ref<string | null>(null);
const validationError = ref("");

watch(
  () => props.modelValue,
  val => {
    if (!val) return;
    localDag.value = {
      target_fps: val.target_fps || 5,
      nodes: [...(val.nodes ?? [])],
      edges: [...(val.edges ?? [])]
    };
  },
  { deep: true }
);

const versionMap = computed(() => {
  const m = new Map<string, OperatorVersionItem>();
  for (const v of props.operatorVersions ?? []) {
    m.set(v.id, v);
  }
  return m;
});

const groupedPalette = computed(() => {
  const roles: OperatorRole[] = ["base_ai", "task_ai", "logic"];
  return roles.map(role => ({
    role,
    title: formatOperatorRole(role, t),
    items: (props.operatorVersions ?? []).filter(v => (v.role ?? "task_ai") === role)
  }));
});

const roleColors: Record<string, string> = {
  base_ai: "#2563eb",
  task_ai: "#16a34a",
  logic: "#d97706"
};

const flowNodes = computed<Node[]>(() =>
  localDag.value.nodes.map((n, idx) => {
    const ver = versionMap.value.get(n.operator_version_id);
    const role = ver?.role ?? n.role ?? "task_ai";
    const borderColor = roleColors[role] || "#475569";
    const posX = typeof n.position_x === "number" ? n.position_x : 80 + (idx % 3) * 260;
    const posY = typeof n.position_y === "number" ? n.position_y : 70 + Math.floor(idx / 3) * 140;
    return {
      id: n.node_id,
      type: "default",
      position: { x: posX, y: posY },
      data: {
        label: `${ver?.operator_name || n.operator_key || n.node_id}\n(${n.node_id})`,
        role
      },
      style: {
        border: `2px solid ${selectedNodeId.value === n.node_id ? "#0ea5e9" : borderColor}`,
        borderRadius: "8px",
        padding: "8px 12px",
        background: "#ffffff",
        fontSize: "12px",
        whiteSpace: "pre-line",
        minWidth: "160px"
      }
    };
  })
);

const flowEdges = computed<Edge[]>(() =>
  localDag.value.edges.map((e, i) => ({
    id: `e_${i}_${e.from_node_id}_${e.to_node_id}`,
    source: e.from_node_id,
    target: e.to_node_id,
    label: e.from_port && e.to_port ? `${e.from_port} → ${e.to_port}` : "",
    animated: true
  }))
);

const selectedNode = computed<DAGNodeSpec | null>(
  () => localDag.value.nodes.find(n => n.node_id === selectedNodeId.value) ?? null
);
const selectedVersion = computed<OperatorVersionItem | null>(() =>
  selectedNode.value ? (versionMap.value.get(selectedNode.value.operator_version_id) ?? null) : null
);

function emitDag() {
  validationError.value = "";
  emit("update:modelValue", {
    target_fps: localDag.value.target_fps,
    nodes: [...localDag.value.nodes],
    edges: [...localDag.value.edges]
  });
}

function addNodeFromVersion(ver: OperatorVersionItem) {
  const baseId = ver.operator_key || "node";
  let seq = 1;
  let candidate = `${baseId}_${seq}`;
  while (localDag.value.nodes.some(n => n.node_id === candidate)) {
    seq++;
    candidate = `${baseId}_${seq}`;
  }
  const idx = localDag.value.nodes.length;
  const col = ver.role === "base_ai" ? 0 : ver.role === "task_ai" ? 1 : 2;
  const newNode: DAGNodeSpec = {
    node_id: candidate,
    operator_version_id: ver.id,
    operator_key: ver.operator_key,
    operator_name: ver.operator_name,
    role: ver.role,
    params: { ...(ver.default_params ?? {}) },
    max_fps: 0,
    emit_output: ver.role !== "base_ai",
    position_x: 60 + col * 260,
    position_y: 60 + (idx % 4) * 120
  };
  localDag.value.nodes.push(newNode);
  selectedNodeId.value = newNode.node_id;
  emitDag();
}

function removeSelectedNode() {
  if (!selectedNodeId.value) return;
  const nid = selectedNodeId.value;
  localDag.value.nodes = localDag.value.nodes.filter(n => n.node_id !== nid);
  localDag.value.edges = localDag.value.edges.filter(
    e => e.from_node_id !== nid && e.to_node_id !== nid
  );
  selectedNodeId.value = null;
  emitDag();
}

function handleNodeClick(evt: { node: Node }) {
  selectedNodeId.value = evt.node.id;
}

function handleNodeDragStop(evt: { node: Node }) {
  const target = localDag.value.nodes.find(n => n.node_id === evt.node.id);
  if (target) {
    target.position_x = Math.round(evt.node.position.x);
    target.position_y = Math.round(evt.node.position.y);
    emitDag();
  }
}

function findCompatiblePorts(
  srcVer: OperatorVersionItem | undefined,
  dstVer: OperatorVersionItem | undefined
): { fromPort: string; toPort: string } | null {
  const srcOuts = srcVer?.io_spec?.outputs ?? [];
  const dstIns = (dstVer?.io_spec?.inputs ?? []).filter(p => p.type !== "image");
  if (srcOuts.length === 0 || dstIns.length === 0) {
    // Allow fallback only when io_spec metadata was not declared on either side
    if (srcOuts.length === 0 && (dstVer?.io_spec?.inputs ?? []).length === 0) {
      return { fromPort: "detections", toPort: "detections" };
    }
    return null;
  }
  for (const outP of srcOuts) {
    for (const inP of dstIns) {
      if (outP.type === inP.type) {
        return { fromPort: outP.name, toPort: inP.name };
      }
    }
  }
  return null;
}

function handleConnect(conn: Connection) {
  if (!conn.source || !conn.target || conn.source === conn.target) return;
  const srcNode = localDag.value.nodes.find(n => n.node_id === conn.source);
  const dstNode = localDag.value.nodes.find(n => n.node_id === conn.target);
  const srcVer = srcNode ? versionMap.value.get(srcNode.operator_version_id) : undefined;
  const dstVer = dstNode ? versionMap.value.get(dstNode.operator_version_id) : undefined;

  const matched = findCompatiblePorts(srcVer, dstVer);
  if (!matched) {
    validationError.value = t("aegis.pipeline.portTypeError");
    return;
  }

  const exists = localDag.value.edges.some(
    e =>
      e.from_node_id === conn.source &&
      e.to_node_id === conn.target &&
      e.from_port === matched.fromPort &&
      e.to_port === matched.toPort
  );
  if (!exists) {
    localDag.value.edges.push({
      from_node_id: conn.source,
      from_port: matched.fromPort,
      to_node_id: conn.target,
      to_port: matched.toPort
    });
    emitDag();
  }
}

function removeEdge(idx: number) {
  localDag.value.edges.splice(idx, 1);
  emitDag();
}

function autoLayout() {
  const roleCol: Record<string, number> = { base_ai: 0, task_ai: 1, logic: 2 };
  const colCounters: Record<number, number> = { 0: 0, 1: 0, 2: 0 };
  for (const n of localDag.value.nodes) {
    const ver = versionMap.value.get(n.operator_version_id);
    const col = roleCol[ver?.role ?? n.role ?? "task_ai"] ?? 1;
    const row = colCounters[col]++;
    n.position_x = 60 + col * 270;
    n.position_y = 60 + row * 130;
  }
  emitDag();
}

function hasCycle(dag: DAGSpec): boolean {
  const indeg = new Map<string, number>();
  const adj = new Map<string, string[]>();
  for (const n of dag.nodes) {
    indeg.set(n.node_id, 0);
    adj.set(n.node_id, []);
  }
  for (const e of dag.edges) {
    if (!indeg.has(e.from_node_id) || !indeg.has(e.to_node_id)) continue;
    adj.get(e.from_node_id)!.push(e.to_node_id);
    indeg.set(e.to_node_id, (indeg.get(e.to_node_id) ?? 0) + 1);
  }
  const q: string[] = [];
  for (const [id, d] of indeg.entries()) {
    if (d === 0) q.push(id);
  }
  let visited = 0;
  while (q.length > 0) {
    const u = q.shift()!;
    visited++;
    for (const v of adj.get(u) ?? []) {
      const next = (indeg.get(v) ?? 0) - 1;
      indeg.set(v, next);
      if (next === 0) q.push(v);
    }
  }
  return visited !== dag.nodes.length;
}

function hasIncompatibleEdgePorts(dag: DAGSpec): boolean {
  const nodeById = new Map(dag.nodes.map(n => [n.node_id, n]));
  for (const e of dag.edges) {
    const srcNode = nodeById.get(e.from_node_id);
    const dstNode = nodeById.get(e.to_node_id);
    if (!srcNode || !dstNode) return true;
    const srcVer = versionMap.value.get(srcNode.operator_version_id);
    const dstVer = versionMap.value.get(dstNode.operator_version_id);
    const srcOuts = srcVer?.io_spec?.outputs ?? [];
    const dstIns = dstVer?.io_spec?.inputs ?? [];
    if (srcOuts.length === 0 || dstIns.length === 0) continue;
    const sp = srcOuts.find(p => p.name === e.from_port);
    const dp = dstIns.find(p => p.name === e.to_port);
    if (!sp || !dp || sp.type !== dp.type) {
      return true;
    }
  }
  return false;
}

function validateDag(): boolean {
  if (hasCycle(localDag.value)) {
    validationError.value = t("aegis.pipeline.cycleError");
    return false;
  }
  if (hasIncompatibleEdgePorts(localDag.value)) {
    validationError.value = t("aegis.pipeline.portTypeError");
    return false;
  }
  validationError.value = "";
  return true;
}

function handleSave() {
  if (!validateDag()) return;
  emit("save", {
    target_fps: localDag.value.target_fps,
    nodes: [...localDag.value.nodes],
    edges: [...localDag.value.edges]
  });
}

function handleCheckNodes() {
  const verIds = Array.from(new Set(localDag.value.nodes.map(n => n.operator_version_id)));
  emit("check-nodes", verIds);
}

function updateSelectedParams(nextParams: Record<string, any>) {
  if (!selectedNode.value) return;
  selectedNode.value.params = nextParams;
  emitDag();
}

function updateSelectedFps(val: number | undefined) {
  if (!selectedNode.value) return;
  selectedNode.value.max_fps = Number(val ?? 0);
  emitDag();
}
</script>

<template>
  <div class="pipeline-dag-editor flex flex-col gap-3">
    <!-- Toolbar -->
    <div class="flex flex-wrap items-center justify-between gap-2 p-2.5 border rounded bg-gray-50 dark:bg-neutral-900">
      <div class="flex items-center gap-3">
        <span class="text-xs text-gray-500">{{ t("aegis.pipeline.targetFps") }}</span>
        <el-input-number
          v-model="localDag.target_fps"
          :min="1"
          :max="30"
          size="small"
          style="width: 96px"
          @change="emitDag"
        />
        <el-button size="small" @click="autoLayout">
          {{ t("aegis.pipeline.autoLayout") }}
        </el-button>
        <el-button size="small" @click="validateDag">
          {{ t("aegis.pipeline.validateDag") }}
        </el-button>
        <el-button size="small" @click="handleCheckNodes">
          {{ t("aegis.pipeline.checkNodes") }}
        </el-button>
      </div>
      <el-button
        type="primary"
        size="small"
        :loading="saving"
        data-testid="dag-save-btn"
        @click="handleSave"
      >
        {{ t("aegis.pipeline.savePipeline") }}
      </el-button>
    </div>

    <el-alert
      v-if="validationError"
      type="error"
      :title="validationError"
      show-icon
      :closable="false"
    />

    <!-- 3-Column Editor Layout -->
    <div class="grid grid-cols-12 gap-3" style="min-height: 520px">
      <!-- Left Palette -->
      <div class="col-span-3 border rounded p-3 overflow-y-auto max-h-[560px]">
        <div class="text-sm font-semibold mb-2">{{ t("aegis.pipeline.addNodePalette") }}</div>
        <div v-for="grp in groupedPalette" :key="grp.role" class="mb-3">
          <div class="text-xs font-medium text-gray-500 mb-1.5">{{ grp.title }}</div>
          <div class="space-y-1.5">
            <div
              v-for="ver in grp.items"
              :key="ver.id"
              class="p-2 border rounded flex items-center justify-between hover:border-blue-400 transition"
            >
              <div class="min-w-0 pr-1">
                <div class="text-xs font-medium truncate">
                  {{ ver.operator_name || ver.operator_key }}
                </div>
                <div class="text-[11px] text-gray-400">
                  v{{ ver.version }} · {{ ver.base_vram_mb }} MB
                </div>
              </div>
              <el-button
                size="small"
                type="primary"
                plain
                :data-testid="`palette-add-${ver.id}`"
                @click="addNodeFromVersion(ver)"
              >
                +
              </el-button>
            </div>
          </div>
        </div>
      </div>

      <!-- Center @vue-flow/core Canvas -->
      <div class="col-span-6 border rounded relative overflow-hidden bg-slate-50 dark:bg-neutral-950" style="height: 560px">
        <div
          v-if="localDag.nodes.length === 0"
          class="absolute inset-0 flex items-center justify-center text-xs text-gray-400 pointer-events-none z-10"
        >
          {{ t("aegis.pipeline.emptyPipelineHint") }}
        </div>
        <VueFlow
          :nodes="flowNodes"
          :edges="flowEdges"
          fit-view-on-init
          @node-click="handleNodeClick"
          @node-drag-stop="handleNodeDragStop"
          @connect="handleConnect"
        >
          <Background />
          <Controls />
        </VueFlow>
      </div>

      <!-- Right Inspector -->
      <div class="col-span-3 border rounded p-3 overflow-y-auto max-h-[560px]">
        <div class="text-sm font-semibold mb-2">{{ t("aegis.pipeline.inspectorTitle") }}</div>

        <div v-if="!selectedNode" class="text-xs text-gray-400 py-4">
          {{ t("aegis.pipeline.selectNodeHint") }}
        </div>

        <div v-else class="space-y-3">
          <div class="flex items-center justify-between">
            <div>
              <div class="font-medium text-sm">
                {{ selectedVersion?.operator_name || selectedNode.operator_key }}
              </div>
              <div class="text-xs text-gray-400">{{ selectedNode.node_id }}</div>
            </div>
            <el-button type="danger" link size="small" @click="removeSelectedNode">
              {{ t("aegis.common.delete") }}
            </el-button>
          </div>

          <div class="flex items-center justify-between gap-2">
            <span class="text-xs text-gray-500">{{ t("aegis.pipeline.outputFpsLimit") }}</span>
            <el-input-number
              :model-value="selectedNode.max_fps ?? 0"
              :min="0"
              :max="30"
              size="small"
              style="width: 96px"
              @update:model-value="updateSelectedFps"
            />
          </div>

          <el-divider class="!my-2" />

          <OperatorParamsForm
            :schema="selectedVersion?.params_schema ?? []"
            :model-value="selectedNode.params ?? {}"
            :locale="uiLocale"
            compact
            @update:model-value="updateSelectedParams"
          />
        </div>

        <!-- Edge list quick delete -->
        <div v-if="localDag.edges.length > 0" class="mt-4 pt-3 border-t">
          <div class="text-xs font-medium text-gray-500 mb-1.5">
            Edges ({{ localDag.edges.length }})
          </div>
          <div
            v-for="(edge, idx) in localDag.edges"
            :key="`${edge.from_node_id}-${edge.to_node_id}-${idx}`"
            class="flex items-center justify-between text-xs py-1"
          >
            <span class="truncate">{{ edge.from_node_id }} → {{ edge.to_node_id }}</span>
            <el-button type="danger" link size="small" @click="removeEdge(idx)">×</el-button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
