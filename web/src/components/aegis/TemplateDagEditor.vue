<script setup lang="ts">
import { computed, ref } from "vue";
import { useI18n } from "vue-i18n";
import { VueFlow, type Connection, type Edge, type Node } from "@vue-flow/core";
import { Background } from "@vue-flow/background";
import { Controls } from "@vue-flow/controls";
import "@vue-flow/core/dist/style.css";
import "@vue-flow/core/dist/theme-default.css";
import type { OperatorItem, OperatorRole } from "@/api/aegis";
import { formatOperatorRole } from "@/utils/aegisLabels";

defineOptions({ name: "TemplateDagEditor" });

export interface TemplateBlueprintNode {
  alias: string;
  operator_key: string;
  emit_output: boolean;
  position_x?: number;
  position_y?: number;
}

export interface TemplateBlueprintEdge {
  from: string;
  from_port: string;
  to: string;
  to_port: string;
  filter_labels?: string[];
}

const props = defineProps<{
  nodes: TemplateBlueprintNode[];
  edges: TemplateBlueprintEdge[];
  operators: OperatorItem[];
}>();

const emit = defineEmits<{
  (e: "update:nodes", value: TemplateBlueprintNode[]): void;
  (e: "update:edges", value: TemplateBlueprintEdge[]): void;
}>();

const { t } = useI18n();
const selectedAlias = ref<string | null>(null);
const validationError = ref("");

const operatorMap = computed(() => {
  const m = new Map<string, OperatorItem>();
  for (const op of props.operators ?? []) {
    m.set(op.operator_key, op);
  }
  return m;
});

const groupedPalette = computed(() => {
  const roles: OperatorRole[] = ["base_ai", "task_ai", "logic"];
  return roles.map(role => ({
    role,
    title: formatOperatorRole(role, t),
    items: (props.operators ?? []).filter(op => op.role === role)
  }));
});

const roleColors: Record<string, string> = {
  base_ai: "#2563eb",
  task_ai: "#16a34a",
  logic: "#d97706"
};

function defaultOutputPort(opKey: string): string {
  const op = operatorMap.value.get(opKey);
  return op?.io_spec?.outputs?.[0]?.name || "detections";
}

function defaultInputPort(opKey: string): string {
  const op = operatorMap.value.get(opKey);
  const nonImg = (op?.io_spec?.inputs ?? []).find(p => p.type !== "image");
  return nonImg?.name || "detections";
}

function outputPortsFor(alias: string): string[] {
  const n = props.nodes.find(item => item.alias === alias);
  const op = n ? operatorMap.value.get(n.operator_key) : undefined;
  const ports = (op?.io_spec?.outputs ?? []).map(p => p.name).filter(Boolean);
  return ports.length > 0 ? ports : ["detections"];
}

function inputPortsFor(alias: string): string[] {
  const n = props.nodes.find(item => item.alias === alias);
  const op = n ? operatorMap.value.get(n.operator_key) : undefined;
  const ports = (op?.io_spec?.inputs ?? [])
    .filter(p => p.type !== "image")
    .map(p => p.name)
    .filter(Boolean);
  return ports.length > 0 ? ports : ["persons", "vehicles", "detections"];
}

function hasCycle(nodes: TemplateBlueprintNode[], edges: TemplateBlueprintEdge[]): boolean {
  const adj = new Map<string, string[]>();
  for (const n of nodes) adj.set(n.alias, []);
  for (const e of edges) {
    if (adj.has(e.from)) adj.get(e.from)!.push(e.to);
  }
  const color = new Map<string, number>();
  const dfs = (u: string): boolean => {
    color.set(u, 1);
    for (const v of adj.get(u) ?? []) {
      const c = color.get(v) ?? 0;
      if (c === 1) return true;
      if (c === 0 && dfs(v)) return true;
    }
    color.set(u, 2);
    return false;
  };
  for (const n of nodes) {
    if ((color.get(n.alias) ?? 0) === 0 && dfs(n.alias)) return true;
  }
  return false;
}

const flowNodes = computed<Node[]>(() =>
  props.nodes.map((n, idx) => {
    const op = operatorMap.value.get(n.operator_key);
    const role = op?.role ?? "task_ai";
    const borderColor = roleColors[role] || "#475569";
    const posX = typeof n.position_x === "number" ? n.position_x : 60 + (idx % 3) * 230;
    const posY = typeof n.position_y === "number" ? n.position_y : 55 + Math.floor(idx / 3) * 130;
    const star = n.emit_output ? " ★" : "";
    return {
      id: n.alias,
      type: "default",
      position: { x: posX, y: posY },
      data: {
        label: `${op?.name || n.operator_key || n.alias}${star}\n[${n.alias}]`,
        role
      },
      style: {
        border: `2px solid ${selectedAlias.value === n.alias ? "#0ea5e9" : borderColor}`,
        borderRadius: "8px",
        padding: "8px 10px",
        background: "#ffffff",
        fontSize: "12px",
        whiteSpace: "pre-line",
        minWidth: "150px"
      }
    };
  })
);

const flowEdges = computed<Edge[]>(() =>
  props.edges.map((e, idx) => ({
    id: `te_${idx}_${e.from}_${e.to}`,
    source: e.from,
    target: e.to,
    label: e.from_port && e.to_port ? `${e.from_port} → ${e.to_port}` : "",
    animated: true
  }))
);

const selectedNode = computed(() =>
  props.nodes.find(n => n.alias === selectedAlias.value) ?? null
);

const selectedNodeEdges = computed(() => {
  if (!selectedAlias.value) return [];
  return props.edges
    .map((e, idx) => ({ edge: e, idx }))
    .filter(item => item.edge.from === selectedAlias.value || item.edge.to === selectedAlias.value);
});

function addNodeFromPalette(op: OperatorItem) {
  validationError.value = "";
  const existing = new Set(props.nodes.map(n => n.alias));
  let idx = props.nodes.length + 1;
  let alias = `${op.operator_key}_${idx}`;
  while (existing.has(alias)) {
    idx++;
    alias = `${op.operator_key}_${idx}`;
  }
  const newNode: TemplateBlueprintNode = {
    alias,
    operator_key: op.operator_key,
    emit_output: op.role !== "base_ai",
    position_x: 60 + (props.nodes.length % 3) * 230,
    position_y: 55 + Math.floor(props.nodes.length / 3) * 130
  };
  const nextNodes = [...props.nodes, newNode];
  emit("update:nodes", nextNodes);

  // Auto-connect from previous base_ai/task_ai node when adding a downstream node
  if (op.role !== "base_ai" && props.nodes.length > 0) {
    const prev = props.nodes[props.nodes.length - 1];
    const nextEdge: TemplateBlueprintEdge = {
      from: prev.alias,
      from_port: defaultOutputPort(prev.operator_key),
      to: alias,
      to_port: defaultInputPort(op.operator_key)
    };
    emit("update:edges", [...props.edges, nextEdge]);
  }
  selectedAlias.value = alias;
}

function onConnect(conn: Connection) {
  validationError.value = "";
  if (!conn.source || !conn.target || conn.source === conn.target) return;
  const src = props.nodes.find(n => n.alias === conn.source);
  const dst = props.nodes.find(n => n.alias === conn.target);
  if (!src || !dst) return;
  const nextEdges: TemplateBlueprintEdge[] = [
    ...props.edges,
    {
      from: src.alias,
      from_port: defaultOutputPort(src.operator_key),
      to: dst.alias,
      to_port: defaultInputPort(dst.operator_key)
    }
  ];
  if (hasCycle(props.nodes, nextEdges)) {
    validationError.value = t("aegis.pipeline.cycleDetected");
    return;
  }
  emit("update:edges", nextEdges);
}

function onNodeDragStop(ev: { node: Node }) {
  const next = props.nodes.map(n =>
    n.alias === ev.node.id
      ? {
          ...n,
          position_x: Math.round(ev.node.position.x),
          position_y: Math.round(ev.node.position.y)
        }
      : n
  );
  emit("update:nodes", next);
}

function onNodeClick(ev: { node: Node }) {
  selectedAlias.value = ev.node.id;
}

function updateSelectedNode(patch: Partial<TemplateBlueprintNode>) {
  if (!selectedAlias.value) return;
  const oldAlias = selectedAlias.value;
  const nextAlias = patch.alias?.trim();
  const nextNodes = props.nodes.map(n =>
    n.alias === oldAlias ? { ...n, ...patch, alias: nextAlias || n.alias } : n
  );
  emit("update:nodes", nextNodes);
  if (nextAlias && nextAlias !== oldAlias) {
    const nextEdges = props.edges.map(e => ({
      ...e,
      from: e.from === oldAlias ? nextAlias : e.from,
      to: e.to === oldAlias ? nextAlias : e.to
    }));
    emit("update:edges", nextEdges);
    selectedAlias.value = nextAlias;
  }
}

function removeSelectedNode() {
  if (!selectedAlias.value) return;
  const target = selectedAlias.value;
  emit(
    "update:nodes",
    props.nodes.filter(n => n.alias !== target)
  );
  emit(
    "update:edges",
    props.edges.filter(e => e.from !== target && e.to !== target)
  );
  selectedAlias.value = null;
}

function updateEdge(idx: number, patch: Partial<TemplateBlueprintEdge>) {
  const next = props.edges.map((e, i) => (i === idx ? { ...e, ...patch } : e));
  emit("update:edges", next);
}

function removeEdge(idx: number) {
  emit(
    "update:edges",
    props.edges.filter((_, i) => i !== idx)
  );
}
</script>

<template>
  <div class="w-full space-y-2" data-testid="tpl-visual-builder">
    <el-alert
      v-if="validationError"
      type="error"
      :title="validationError"
      show-icon
      closable
      @close="validationError = ''"
    />

    <div class="grid grid-cols-12 gap-2.5" style="height: 360px">
      <!-- Left Operator Palette -->
      <div class="col-span-3 border rounded p-2 overflow-y-auto bg-gray-50 dark:bg-neutral-900">
        <div class="text-xs font-semibold mb-2 text-gray-600 dark:text-gray-300">
          {{ t("aegis.pipeline.operatorPalette") }}
        </div>
        <div v-for="grp in groupedPalette" :key="grp.role" class="mb-2.5">
          <div class="text-[11px] font-medium text-gray-500 mb-1">{{ grp.title }}</div>
          <div class="space-y-1">
            <button
              v-for="op in grp.items"
              :key="op.operator_key"
              type="button"
              class="w-full text-left px-2 py-1.5 rounded border text-xs bg-white dark:bg-neutral-800 hover:border-blue-400 transition flex items-center justify-between"
              @click="addNodeFromPalette(op)"
            >
              <span class="truncate font-medium">{{ op.name }}</span>
              <span class="text-[10px] text-gray-400 ml-1">+</span>
            </button>
          </div>
          <div v-if="grp.items.length === 0" class="text-[11px] text-gray-400">—</div>
        </div>
      </div>

      <!-- Center Vue Flow Canvas -->
      <div class="col-span-6 border rounded overflow-hidden relative bg-white dark:bg-neutral-950">
        <VueFlow
          :nodes="flowNodes"
          :edges="flowEdges"
          fit-view-on-init
          @connect="onConnect"
          @node-click="onNodeClick"
          @node-drag-stop="onNodeDragStop"
        >
          <Background />
          <Controls />
        </VueFlow>
        <div
          v-if="nodes.length === 0"
          class="absolute inset-0 flex items-center justify-center pointer-events-none text-xs text-gray-400"
        >
          {{ t("aegis.pipeline.emptyCanvasHint") }}
        </div>
      </div>

      <!-- Right Node & Edge Inspector -->
      <div class="col-span-3 border rounded p-2.5 overflow-y-auto bg-gray-50 dark:bg-neutral-900">
        <template v-if="selectedNode">
          <div class="flex items-center justify-between mb-2">
            <span class="text-xs font-semibold">{{ t("aegis.pipeline.nodeInspector") }}</span>
            <el-button type="danger" link size="small" @click="removeSelectedNode">
              {{ t("aegis.common.delete") }}
            </el-button>
          </div>
          <div class="space-y-2 text-xs">
            <div>
              <div class="text-[11px] text-gray-500 mb-0.5">{{ t("aegis.operators.nodeAlias") }}</div>
              <el-input
                :model-value="selectedNode.alias"
                size="small"
                @change="(v: string) => updateSelectedNode({ alias: v })"
              />
            </div>
            <div>
              <div class="text-[11px] text-gray-500 mb-0.5">{{ t("aegis.operators.selectOperator") }}</div>
              <el-select
                :model-value="selectedNode.operator_key"
                size="small"
                filterable
                allow-create
                class="w-full"
                @change="(v: string) => updateSelectedNode({ operator_key: v })"
              >
                <el-option
                  v-for="op in operators"
                  :key="op.operator_key"
                  :label="`${op.name} (${op.operator_key})`"
                  :value="op.operator_key"
                />
              </el-select>
            </div>
            <div class="flex items-center justify-between pt-1">
              <span class="text-[11px] text-gray-600 dark:text-gray-300">
                {{ t("aegis.operators.emitOutputLabel") }}
              </span>
              <el-switch
                :model-value="selectedNode.emit_output"
                size="small"
                @change="(v: any) => updateSelectedNode({ emit_output: Boolean(v) })"
              />
            </div>

            <div v-if="selectedNodeEdges.length > 0" class="pt-2 border-t space-y-1.5">
              <div class="text-[11px] font-semibold text-gray-500">
                {{ t("aegis.operators.dagEdgesTitle") }}
              </div>
              <div
                v-for="item in selectedNodeEdges"
                :key="item.idx"
                class="p-1.5 bg-white dark:bg-neutral-800 border rounded space-y-1"
              >
                <div class="flex items-center justify-between text-[11px]">
                  <span class="font-mono truncate">{{ item.edge.from }} → {{ item.edge.to }}</span>
                  <el-button type="danger" link size="small" @click="removeEdge(item.idx)">×</el-button>
                </div>
                <div class="grid grid-cols-2 gap-1">
                  <el-select
                    :model-value="item.edge.from_port"
                    size="small"
                    filterable
                    allow-create
                    @change="(v: string) => updateEdge(item.idx, { from_port: v })"
                  >
                    <el-option v-for="p in outputPortsFor(item.edge.from)" :key="p" :label="p" :value="p" />
                  </el-select>
                  <el-select
                    :model-value="item.edge.to_port"
                    size="small"
                    filterable
                    allow-create
                    @change="(v: string) => updateEdge(item.idx, { to_port: v })"
                  >
                    <el-option v-for="p in inputPortsFor(item.edge.to)" :key="p" :label="p" :value="p" />
                  </el-select>
                </div>
              </div>
            </div>
          </div>
        </template>
        <div v-else class="text-xs text-gray-400 text-center mt-10">
          {{ t("aegis.pipeline.selectNodeHint") }}
        </div>
      </div>
    </div>
  </div>
</template>
