<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import {
  Handle,
  MarkerType,
  Position,
  VueFlow,
  useVueFlow,
  type Connection,
  type Edge,
  type Node
} from "@vue-flow/core";
import { Background } from "@vue-flow/background";
import { Controls } from "@vue-flow/controls";
import "@vue-flow/core/dist/style.css";
import "@vue-flow/core/dist/theme-default.css";
import type { OperatorItem, OperatorRole, OperatorVersionItem } from "@/api/aegis";
import { formatBehaviorLabelWithCode, formatOperatorRole } from "@/utils/aegisLabels";

defineOptions({ name: "TemplateDagEditor" });

export interface TemplateBlueprintNode {
  alias: string;
  operator_key: string;
  operator_version?: string;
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

interface Snapshot {
  nodes: TemplateBlueprintNode[];
  edges: TemplateBlueprintEdge[];
}

const props = defineProps<{
  nodes: TemplateBlueprintNode[];
  edges: TemplateBlueprintEdge[];
  operators: OperatorItem[];
  versionsMap?: Record<string, OperatorVersionItem[]>;
}>();

const emit = defineEmits<{
  (e: "update:nodes", value: TemplateBlueprintNode[]): void;
  (e: "update:edges", value: TemplateBlueprintEdge[]): void;
}>();

const { t } = useI18n();
const flowId = `tpl-dag-${Math.random().toString(36).slice(2, 9)}`;
const { fitView, screenToFlowCoordinate } = useVueFlow(flowId);

const selectedAlias = ref<string | null>(null);
const selectedEdgeIdx = ref<number | null>(null);
const validationError = ref("");
const searchQuery = ref("");
const roleFilter = ref<"" | OperatorRole>("");
const isFullscreen = ref(false);
const canvasWrapRef = ref<HTMLElement | null>(null);

const undoStack = ref<Snapshot[]>([]);
const redoStack = ref<Snapshot[]>([]);
const MAX_HISTORY = 40;

function cloneSnapshot(): Snapshot {
  return {
    nodes: props.nodes.map(n => ({ ...n })),
    edges: props.edges.map(e => ({ ...e, filter_labels: e.filter_labels ? [...e.filter_labels] : undefined }))
  };
}

function pushUndo() {
  undoStack.value.push(cloneSnapshot());
  if (undoStack.value.length > MAX_HISTORY) {
    undoStack.value.shift();
  }
  redoStack.value = [];
}

function canUndo(): boolean {
  return undoStack.value.length > 0;
}

function canRedo(): boolean {
  return redoStack.value.length > 0;
}

function undo() {
  const prev = undoStack.value.pop();
  if (!prev) return;
  redoStack.value.push(cloneSnapshot());
  emit("update:nodes", prev.nodes);
  emit("update:edges", prev.edges);
  selectedEdgeIdx.value = null;
  if (selectedAlias.value && !prev.nodes.some(n => n.alias === selectedAlias.value)) {
    selectedAlias.value = null;
  }
}

function redo() {
  const next = redoStack.value.pop();
  if (!next) return;
  undoStack.value.push(cloneSnapshot());
  emit("update:nodes", next.nodes);
  emit("update:edges", next.edges);
  selectedEdgeIdx.value = null;
  if (selectedAlias.value && !next.nodes.some(n => n.alias === selectedAlias.value)) {
    selectedAlias.value = null;
  }
}

const operatorMap = computed(() => {
  const m = new Map<string, OperatorItem>();
  for (const op of props.operators ?? []) {
    m.set(op.operator_key, op);
  }
  return m;
});

function versionsFor(opKey: string): OperatorVersionItem[] {
  return props.versionsMap?.[opKey] ?? [];
}

function activeVersionLabel(opKey: string): string {
  const list = versionsFor(opKey);
  const active = list.find(v => v.status === "active") ?? list[0];
  return active?.version ?? "";
}

const filteredOperators = computed(() => {
  const q = searchQuery.value.trim().toLowerCase();
  return (props.operators ?? []).filter(op => {
    if (roleFilter.value && op.role !== roleFilter.value) return false;
    if (!q) return true;
    return (
      op.name.toLowerCase().includes(q) ||
      op.operator_key.toLowerCase().includes(q) ||
      (op.category || "").toLowerCase().includes(q)
    );
  });
});

const groupedPalette = computed(() => {
  const roles: OperatorRole[] = roleFilter.value ? [roleFilter.value] : ["base_ai", "task_ai", "logic"];
  return roles
    .map(role => ({
      role,
      title: formatOperatorRole(role, t),
      items: filteredOperators.value.filter(op => op.role === role)
    }))
    .filter(g => g.items.length > 0);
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

function labelsForAlias(alias: string): string[] {
  const n = props.nodes.find(item => item.alias === alias);
  const op = n ? operatorMap.value.get(n.operator_key) : undefined;
  const out = new Set<string>();
  for (const p of op?.io_spec?.outputs ?? []) {
    for (const lbl of p.labels ?? []) {
      if (lbl) out.add(lbl);
    }
  }
  return Array.from(out);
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
    const posX = typeof n.position_x === "number" ? n.position_x : 60 + (idx % 3) * 260;
    const posY = typeof n.position_y === "number" ? n.position_y : 60 + Math.floor(idx / 3) * 140;
    return {
      id: n.alias,
      type: "opNode",
      position: { x: posX, y: posY },
      selected: selectedAlias.value === n.alias,
      data: {
        alias: n.alias,
        operator_key: n.operator_key,
        name: op?.name || n.operator_key || n.alias,
        role,
        roleColor: roleColors[role] || "#475569",
        roleTitle: formatOperatorRole(role, t),
        version: n.operator_version || activeVersionLabel(n.operator_key),
        isPinnedVersion: Boolean(n.operator_version),
        emit_output: n.emit_output,
        hasInputs: role !== "base_ai",
        selected: selectedAlias.value === n.alias
      }
    };
  })
);

const flowEdges = computed<Edge[]>(() =>
  props.edges.map((e, idx) => {
    const isSelected = selectedEdgeIdx.value === idx;
    const filterSuffix =
      e.filter_labels && e.filter_labels.length > 0 ? ` [${e.filter_labels.join(",")}]` : "";
    return {
      id: `te_${idx}_${e.from}_${e.to}`,
      source: e.from,
      target: e.to,
      label: e.from_port && e.to_port ? `${e.from_port} → ${e.to_port}${filterSuffix}` : filterSuffix.trim(),
      animated: true,
      selected: isSelected,
      markerEnd: MarkerType.ArrowClosed,
      style: {
        stroke: isSelected ? "#0ea5e9" : "#64748b",
        strokeWidth: isSelected ? 2.6 : 1.6
      },
      data: { idx }
    };
  })
);

const selectedNode = computed(() =>
  props.nodes.find(n => n.alias === selectedAlias.value) ?? null
);

const selectedOperator = computed(() =>
  selectedNode.value ? operatorMap.value.get(selectedNode.value.operator_key) ?? null : null
);

const selectedEdge = computed(() => {
  if (selectedEdgeIdx.value === null) return null;
  const edge = props.edges[selectedEdgeIdx.value];
  return edge ? { idx: selectedEdgeIdx.value, edge } : null;
});

const selectedNodeEdges = computed(() => {
  if (!selectedAlias.value) return [];
  return props.edges
    .map((e, idx) => ({ edge: e, idx }))
    .filter(item => item.edge.from === selectedAlias.value || item.edge.to === selectedAlias.value);
});

function makeUniqueAlias(baseKey: string): string {
  const existing = new Set(props.nodes.map(n => n.alias));
  let idx = 1;
  let alias = `${baseKey}_${idx}`;
  while (existing.has(alias)) {
    idx++;
    alias = `${baseKey}_${idx}`;
  }
  return alias;
}

function addNodeFromPalette(op: OperatorItem, position?: { x: number; y: number }) {
  validationError.value = "";
  pushUndo();
  const alias = makeUniqueAlias(op.operator_key);

  // Place nicely to the right of existing upstream nodes when position is not specified
  let posX = position?.x;
  let posY = position?.y;
  if (typeof posX !== "number" || typeof posY !== "number") {
    const col = op.role === "base_ai" ? 0 : op.role === "task_ai" ? 1 : 2;
    const sameColCount = props.nodes.filter(n => {
      const r = operatorMap.value.get(n.operator_key)?.role ?? "task_ai";
      return r === op.role;
    }).length;
    posX = 50 + col * 290;
    posY = 50 + sameColCount * 135;
  }

  const newNode: TemplateBlueprintNode = {
    alias,
    operator_key: op.operator_key,
    emit_output: op.role !== "base_ai",
    position_x: Math.round(posX),
    position_y: Math.round(posY)
  };
  const nextNodes = [...props.nodes, newNode];
  emit("update:nodes", nextNodes);

  // Smart auto-wire: prefer matching depends_on against existing canvas nodes
  const addedEdges: TemplateBlueprintEdge[] = [];
  if (op.role !== "base_ai" && props.nodes.length > 0) {
    const deps = op.depends_on ?? [];
    if (deps.length > 0) {
      for (const dep of deps) {
        const match = props.nodes.find(n => n.operator_key === dep.operator_key);
        if (match) {
          addedEdges.push({
            from: match.alias,
            from_port: dep.from_port || defaultOutputPort(match.operator_key),
            to: alias,
            to_port: dep.to_port || defaultInputPort(op.operator_key),
            filter_labels: dep.filter_labels && dep.filter_labels.length > 0 ? [...dep.filter_labels] : undefined
          });
        }
      }
    }
    if (addedEdges.length === 0) {
      const prev = props.nodes[props.nodes.length - 1];
      addedEdges.push({
        from: prev.alias,
        from_port: defaultOutputPort(prev.operator_key),
        to: alias,
        to_port: defaultInputPort(op.operator_key)
      });
    }
    emit("update:edges", [...props.edges, ...addedEdges]);
  }
  selectedAlias.value = alias;
  selectedEdgeIdx.value = null;
}

function onPaletteDragStart(ev: DragEvent, op: OperatorItem) {
  if (!ev.dataTransfer) return;
  ev.dataTransfer.setData("application/aegis-operator-key", op.operator_key);
  ev.dataTransfer.effectAllowed = "copy";
}

function onCanvasDrop(ev: DragEvent) {
  const opKey = ev.dataTransfer?.getData("application/aegis-operator-key");
  if (!opKey) return;
  const op = operatorMap.value.get(opKey);
  if (!op) return;
  let pos: { x: number; y: number } | undefined;
  try {
    pos = screenToFlowCoordinate({ x: ev.clientX, y: ev.clientY });
  } catch {
    const rect = canvasWrapRef.value?.getBoundingClientRect();
    if (rect) {
      pos = { x: ev.clientX - rect.left - 90, y: ev.clientY - rect.top - 30 };
    }
  }
  addNodeFromPalette(op, pos);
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
  pushUndo();
  emit("update:edges", nextEdges);
  selectedEdgeIdx.value = nextEdges.length - 1;
  selectedAlias.value = null;
}

function onNodeDragStop(ev: { node: Node }) {
  const orig = props.nodes.find(n => n.alias === ev.node.id);
  const nextX = Math.round(ev.node.position.x);
  const nextY = Math.round(ev.node.position.y);
  if (orig && orig.position_x === nextX && orig.position_y === nextY) return;
  pushUndo();
  const next = props.nodes.map(n =>
    n.alias === ev.node.id ? { ...n, position_x: nextX, position_y: nextY } : n
  );
  emit("update:nodes", next);
}

function onNodeClick(ev: { node: Node }) {
  selectedAlias.value = ev.node.id;
  selectedEdgeIdx.value = null;
}

function onEdgeClick(ev: { edge: Edge }) {
  const idx = typeof ev.edge.data?.idx === "number" ? ev.edge.data.idx : -1;
  if (idx >= 0 && idx < props.edges.length) {
    selectedEdgeIdx.value = idx;
    selectedAlias.value = null;
  }
}

function onPaneClick() {
  selectedAlias.value = null;
  selectedEdgeIdx.value = null;
}

function updateSelectedNode(patch: Partial<TemplateBlueprintNode>) {
  if (!selectedAlias.value) return;
  pushUndo();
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

function removeNodeByAlias(target: string) {
  pushUndo();
  emit(
    "update:nodes",
    props.nodes.filter(n => n.alias !== target)
  );
  emit(
    "update:edges",
    props.edges.filter(e => e.from !== target && e.to !== target)
  );
  if (selectedAlias.value === target) {
    selectedAlias.value = null;
  }
  selectedEdgeIdx.value = null;
}

function removeSelectedNode() {
  if (!selectedAlias.value) return;
  removeNodeByAlias(selectedAlias.value);
}

function duplicateNodeByAlias(target: string) {
  const src = props.nodes.find(n => n.alias === target);
  if (!src) return;
  pushUndo();
  const newAlias = makeUniqueAlias(src.operator_key);
  const copy: TemplateBlueprintNode = {
    ...src,
    alias: newAlias,
    position_x: (src.position_x ?? 80) + 40,
    position_y: (src.position_y ?? 80) + 90
  };
  emit("update:nodes", [...props.nodes, copy]);
  selectedAlias.value = newAlias;
  selectedEdgeIdx.value = null;
}

function duplicateSelectedNode() {
  if (!selectedAlias.value) return;
  duplicateNodeByAlias(selectedAlias.value);
}

function updateEdge(idx: number, patch: Partial<TemplateBlueprintEdge>) {
  pushUndo();
  const next = props.edges.map((e, i) => (i === idx ? { ...e, ...patch } : e));
  emit("update:edges", next);
}

function removeEdge(idx: number) {
  pushUndo();
  emit(
    "update:edges",
    props.edges.filter((_, i) => i !== idx)
  );
  selectedEdgeIdx.value = null;
}

function deleteSelected() {
  if (selectedAlias.value) {
    removeSelectedNode();
  } else if (selectedEdgeIdx.value !== null) {
    removeEdge(selectedEdgeIdx.value);
  }
}

function clearCanvas() {
  if (props.nodes.length === 0 && props.edges.length === 0) return;
  pushUndo();
  emit("update:nodes", []);
  emit("update:edges", []);
  selectedAlias.value = null;
  selectedEdgeIdx.value = null;
}

function autoLayout() {
  if (props.nodes.length === 0) return;
  pushUndo();
  const indeg = new Map<string, number>();
  const adj = new Map<string, string[]>();
  for (const n of props.nodes) {
    indeg.set(n.alias, 0);
    adj.set(n.alias, []);
  }
  for (const e of props.edges) {
    if (adj.has(e.from) && indeg.has(e.to)) {
      adj.get(e.from)!.push(e.to);
      indeg.set(e.to, (indeg.get(e.to) ?? 0) + 1);
    }
  }
  const layer = new Map<string, number>();
  const queue: string[] = [];
  for (const n of props.nodes) {
    if ((indeg.get(n.alias) ?? 0) === 0) {
      layer.set(n.alias, 0);
      queue.push(n.alias);
    }
  }
  while (queue.length > 0) {
    const u = queue.shift()!;
    const lv = layer.get(u) ?? 0;
    for (const v of adj.get(u) ?? []) {
      layer.set(v, Math.max(layer.get(v) ?? 0, lv + 1));
      indeg.set(v, (indeg.get(v) ?? 1) - 1);
      if ((indeg.get(v) ?? 0) <= 0) queue.push(v);
    }
  }
  const buckets = new Map<number, TemplateBlueprintNode[]>();
  for (const n of props.nodes) {
    const lv = layer.get(n.alias) ?? 0;
    if (!buckets.has(lv)) buckets.set(lv, []);
    buckets.get(lv)!.push(n);
  }
  const posMap = new Map<string, { x: number; y: number }>();
  for (const [lv, items] of buckets.entries()) {
    items.forEach((item, idx) => {
      posMap.set(item.alias, {
        x: 50 + lv * 300,
        y: 50 + idx * 140
      });
    });
  }
  const next = props.nodes.map(n => {
    const p = posMap.get(n.alias);
    return p ? { ...n, position_x: p.x, position_y: p.y } : n;
  });
  emit("update:nodes", next);
  nextTick(() => {
    try {
      fitView({ padding: 0.2, duration: 250 });
    } catch {
      // ignore in jsdom
    }
  });
}

function handleFitView() {
  try {
    fitView({ padding: 0.2, duration: 250 });
  } catch {
    // ignore in jsdom
  }
}

function toggleFullscreen() {
  isFullscreen.value = !isFullscreen.value;
  nextTick(() => handleFitView());
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  return target.isContentEditable;
}

function onKeyDown(ev: KeyboardEvent) {
  if (ev.key === "Escape") {
    if (isFullscreen.value) {
      isFullscreen.value = false;
      ev.preventDefault();
      return;
    }
    if (selectedAlias.value || selectedEdgeIdx.value !== null) {
      selectedAlias.value = null;
      selectedEdgeIdx.value = null;
    }
    return;
  }

  if (isEditableTarget(ev.target)) return;

  const mod = ev.ctrlKey || ev.metaKey;
  if (mod && ev.key.toLowerCase() === "z" && !ev.shiftKey) {
    ev.preventDefault();
    undo();
    return;
  }
  if ((mod && ev.key.toLowerCase() === "y") || (mod && ev.shiftKey && ev.key.toLowerCase() === "z")) {
    ev.preventDefault();
    redo();
    return;
  }
  if (mod && ev.key.toLowerCase() === "d") {
    if (selectedAlias.value) {
      ev.preventDefault();
      duplicateSelectedNode();
    }
    return;
  }
  if (ev.key === "Delete" || ev.key === "Backspace") {
    if (selectedAlias.value || selectedEdgeIdx.value !== null) {
      ev.preventDefault();
      deleteSelected();
    }
    return;
  }
  if (!mod && ev.key.toLowerCase() === "l") {
    ev.preventDefault();
    autoLayout();
    return;
  }
  if (!mod && ev.key.toLowerCase() === "f") {
    ev.preventDefault();
    handleFitView();
  }
}

onMounted(() => {
  window.addEventListener("keydown", onKeyDown);
});

onBeforeUnmount(() => {
  window.removeEventListener("keydown", onKeyDown);
});
</script>

<template>
  <div
    data-testid="tpl-visual-builder"
    :class="
      isFullscreen
        ? 'fixed inset-0 z-[3000] bg-white dark:bg-neutral-950 p-4 flex flex-col gap-2'
        : 'w-full space-y-2'
    "
  >
    <el-alert
      v-if="validationError"
      type="error"
      :title="validationError"
      show-icon
      closable
      @close="validationError = ''"
    />

    <!-- Top Action Toolbar -->
    <div
      class="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded border bg-gray-50 dark:bg-neutral-900"
    >
      <div class="flex flex-wrap items-center gap-1.5">
        <el-button size="small" :disabled="!canUndo()" @click="undo">
          ↩ {{ t("aegis.pipeline.undo") }}
        </el-button>
        <el-button size="small" :disabled="!canRedo()" @click="redo">
          ↪ {{ t("aegis.pipeline.redo") }}
        </el-button>
        <el-divider direction="vertical" />
        <el-button size="small" @click="autoLayout">
          ⊞ {{ t("aegis.pipeline.autoLayout") }} (L)
        </el-button>
        <el-button size="small" @click="handleFitView">
          ⌖ {{ t("aegis.pipeline.fitView") }} (F)
        </el-button>
        <el-button size="small" :disabled="!selectedAlias" @click="duplicateSelectedNode">
          ⧉ {{ t("aegis.pipeline.duplicateNode") }}
        </el-button>
        <el-button
          size="small"
          type="danger"
          plain
          :disabled="!selectedAlias && selectedEdgeIdx === null"
          @click="deleteSelected"
        >
          ✕ {{ t("aegis.common.delete") }} (Del)
        </el-button>
        <el-button size="small" link type="danger" :disabled="nodes.length === 0" @click="clearCanvas">
          {{ t("aegis.pipeline.clearCanvas") }}
        </el-button>
      </div>

      <div class="flex items-center gap-2">
        <el-popover placement="bottom-end" :width="260" trigger="click">
          <template #reference>
            <el-button size="small" plain>? {{ t("aegis.pipeline.shortcuts") }}</el-button>
          </template>
          <div class="text-xs space-y-1.5">
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutDelete") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">Del / Backspace</kbd>
            </div>
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutUndo") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">Ctrl + Z</kbd>
            </div>
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutRedo") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">Ctrl + Y</kbd>
            </div>
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutDuplicate") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">Ctrl + D</kbd>
            </div>
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutLayout") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">L</kbd>
            </div>
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutFit") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">F</kbd>
            </div>
            <div class="flex justify-between">
              <span>{{ t("aegis.pipeline.shortcutEsc") }}</span>
              <kbd class="px-1.5 py-0.5 rounded bg-gray-100 dark:bg-neutral-800 font-mono">Esc</kbd>
            </div>
          </div>
        </el-popover>

        <el-button size="small" type="primary" plain @click="toggleFullscreen">
          {{ isFullscreen ? `⤓ ${t("aegis.pipeline.exitFullscreen")}` : `⤢ ${t("aegis.pipeline.fullscreen")}` }}
        </el-button>
      </div>
    </div>

    <!-- 3-Pane Workspace -->
    <div
      class="grid grid-cols-12 gap-2.5"
      :class="isFullscreen ? 'flex-1 min-h-0' : ''"
      :style="isFullscreen ? undefined : { height: '520px' }"
    >
      <!-- Left Operator Palette -->
      <div class="col-span-3 border rounded p-2.5 flex flex-col bg-gray-50 dark:bg-neutral-900 min-h-0">
        <div class="text-xs font-semibold mb-1.5 text-gray-700 dark:text-gray-200 flex items-center justify-between">
          <span>{{ t("aegis.pipeline.operatorPalette") }}</span>
          <span class="text-[11px] font-normal text-gray-400">{{ filteredOperators.length }}</span>
        </div>

        <el-input
          v-model="searchQuery"
          size="small"
          clearable
          :placeholder="t('aegis.pipeline.searchOperatorPlaceholder')"
          class="mb-2"
        />

        <div class="flex flex-wrap gap-1 mb-2">
          <el-check-tag :checked="roleFilter === ''" size="small" @change="roleFilter = ''">
            {{ t("aegis.operators.allRoles") }}
          </el-check-tag>
          <el-check-tag :checked="roleFilter === 'base_ai'" size="small" @change="roleFilter = 'base_ai'">
            {{ formatOperatorRole("base_ai", t) }}
          </el-check-tag>
          <el-check-tag :checked="roleFilter === 'task_ai'" size="small" @change="roleFilter = 'task_ai'">
            {{ formatOperatorRole("task_ai", t) }}
          </el-check-tag>
          <el-check-tag :checked="roleFilter === 'logic'" size="small" @change="roleFilter = 'logic'">
            {{ formatOperatorRole("logic", t) }}
          </el-check-tag>
        </div>

        <div class="text-[11px] text-gray-400 mb-2">{{ t("aegis.pipeline.dragOrClickHint") }}</div>

        <div class="flex-1 overflow-y-auto space-y-3 pr-0.5">
          <div v-for="grp in groupedPalette" :key="grp.role">
            <div class="text-[11px] font-semibold text-gray-500 mb-1 flex items-center gap-1.5">
              <span
                class="inline-block w-2 h-2 rounded-full"
                :style="{ backgroundColor: roleColors[grp.role] || '#64748b' }"
              />
              <span>{{ grp.title }}</span>
            </div>
            <div class="space-y-1.5">
              <div
                v-for="op in grp.items"
                :key="op.operator_key"
                draggable="true"
                class="w-full text-left px-2.5 py-2 rounded-md border text-xs bg-white dark:bg-neutral-800 hover:border-blue-400 hover:shadow-sm cursor-grab active:cursor-grabbing transition select-none"
                @dragstart="onPaletteDragStart($event, op)"
                @click="addNodeFromPalette(op)"
              >
                <div class="flex items-center justify-between gap-1">
                  <span class="font-medium truncate text-gray-800 dark:text-gray-100">{{ op.name }}</span>
                  <el-tag v-if="activeVersionLabel(op.operator_key)" size="small" effect="plain">
                    {{ activeVersionLabel(op.operator_key) }}
                  </el-tag>
                </div>
                <div class="text-[11px] text-gray-400 font-mono truncate mt-0.5">{{ op.operator_key }}</div>
              </div>
            </div>
          </div>
          <div v-if="groupedPalette.length === 0" class="text-xs text-gray-400 text-center py-6">
            {{ t("aegis.pipeline.noMatchingOperators") }}
          </div>
        </div>
      </div>

      <!-- Center Vue Flow Canvas -->
      <div
        ref="canvasWrapRef"
        class="col-span-6 border rounded overflow-hidden relative bg-white dark:bg-neutral-950 min-h-0"
        @dragover.prevent
        @drop="onCanvasDrop"
      >
        <VueFlow
          :id="flowId"
          :nodes="flowNodes"
          :edges="flowEdges"
          fit-view-on-init
          class="w-full h-full"
          @connect="onConnect"
          @node-click="onNodeClick"
          @edge-click="onEdgeClick"
          @pane-click="onPaneClick"
          @node-drag-stop="onNodeDragStop"
        >
          <template #node-opNode="{ data }">
            <div
              class="dag-op-node rounded-lg bg-white dark:bg-neutral-900 shadow-sm min-w-[185px] max-w-[230px] border-2 transition"
              :style="{
                borderColor: data.selected ? '#0ea5e9' : data.roleColor,
                boxShadow: data.selected ? '0 0 0 3px rgba(14, 165, 233, 0.2)' : undefined
              }"
            >
              <Handle
                v-if="data.hasInputs"
                type="target"
                :position="Position.Left"
                class="dag-handle dag-handle-target"
              />
              <div
                class="px-2.5 py-1 rounded-t-md text-[11px] font-medium text-white flex items-center justify-between gap-1"
                :style="{ backgroundColor: data.roleColor }"
              >
                <span class="truncate">{{ data.roleTitle }}</span>
                <div class="flex items-center gap-1 shrink-0">
                  <span
                    v-if="data.version"
                    class="px-1 rounded bg-black/20 text-[10px] font-mono"
                    :title="data.isPinnedVersion ? 'Pinned version' : 'Active version'"
                  >
                    {{ data.version }}
                  </span>
                  <button
                    type="button"
                    class="opacity-80 hover:opacity-100 px-0.5 text-[11px]"
                    :title="t('aegis.pipeline.duplicateNode')"
                    @click.stop="duplicateNodeByAlias(data.alias)"
                  >
                    ⧉
                  </button>
                  <button
                    type="button"
                    class="opacity-80 hover:opacity-100 px-0.5 text-[11px]"
                    :title="t('aegis.common.delete')"
                    @click.stop="removeNodeByAlias(data.alias)"
                  >
                    ×
                  </button>
                </div>
              </div>
              <div class="px-2.5 py-2 space-y-1">
                <div class="text-xs font-semibold text-gray-800 dark:text-gray-100 truncate">
                  {{ data.name }}
                </div>
                <div class="flex items-center justify-between gap-1 text-[11px]">
                  <span class="font-mono text-gray-400 truncate">{{ data.alias }}</span>
                  <span
                    v-if="data.emit_output"
                    class="px-1.5 py-0.2 rounded bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-300 text-[10px] shrink-0"
                  >
                    ★ {{ t("aegis.operators.emitOutputLabel") }}
                  </span>
                </div>
              </div>
              <Handle
                type="source"
                :position="Position.Right"
                class="dag-handle dag-handle-source"
              />
            </div>
          </template>

          <Background />
          <Controls />
        </VueFlow>

        <div
          v-if="nodes.length === 0"
          class="absolute inset-0 flex items-center justify-center pointer-events-none text-xs text-gray-400 px-6 text-center"
        >
          {{ t("aegis.pipeline.emptyCanvasHint") }}
        </div>
      </div>

      <!-- Right Node / Edge Inspector -->
      <div class="col-span-3 border rounded p-3 overflow-y-auto bg-gray-50 dark:bg-neutral-900 min-h-0">
        <!-- Node Inspector -->
        <template v-if="selectedNode">
          <div class="flex items-center justify-between mb-2.5 pb-1.5 border-b">
            <span class="text-xs font-semibold">{{ t("aegis.pipeline.nodeInspector") }}</span>
            <div class="flex items-center gap-1">
              <el-button type="primary" link size="small" @click="duplicateSelectedNode">
                {{ t("aegis.pipeline.duplicateNode") }}
              </el-button>
              <el-button type="danger" link size="small" @click="removeSelectedNode">
                {{ t("aegis.common.delete") }}
              </el-button>
            </div>
          </div>

          <div class="space-y-2.5 text-xs">
            <div>
              <div class="text-[11px] text-gray-500 mb-1">{{ t("aegis.operators.nodeAlias") }}</div>
              <el-input
                :model-value="selectedNode.alias"
                size="small"
                @change="(v: string) => updateSelectedNode({ alias: v })"
              />
            </div>

            <div>
              <div class="text-[11px] text-gray-500 mb-1">{{ t("aegis.operators.selectOperator") }}</div>
              <el-select
                :model-value="selectedNode.operator_key"
                size="small"
                filterable
                allow-create
                class="w-full"
                @change="(v: string) => updateSelectedNode({ operator_key: v, operator_version: '' })"
              >
                <el-option
                  v-for="op in operators"
                  :key="op.operator_key"
                  :label="`${op.name} (${op.operator_key})`"
                  :value="op.operator_key"
                />
              </el-select>
            </div>

            <div>
              <div class="text-[11px] text-gray-500 mb-1">{{ t("aegis.pipeline.operatorVersion") }}</div>
              <el-select
                :model-value="selectedNode.operator_version || ''"
                size="small"
                class="w-full"
                @change="(v: string) => updateSelectedNode({ operator_version: v || undefined })"
              >
                <el-option
                  value=""
                  :label="
                    activeVersionLabel(selectedNode.operator_key)
                      ? `${t('aegis.pipeline.followActiveVersion')} (${activeVersionLabel(selectedNode.operator_key)})`
                      : t('aegis.pipeline.followActiveVersion')
                  "
                />
                <el-option
                  v-for="ver in versionsFor(selectedNode.operator_key)"
                  :key="ver.id"
                  :value="ver.version"
                  :label="`${ver.version}${ver.status === 'active' ? ' ★' : ''} (${ver.arch}/${ver.accelerator})`"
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

            <div v-if="selectedOperator?.io_spec" class="pt-2 border-t space-y-1">
              <div class="text-[11px] font-semibold text-gray-500">
                {{ t("aegis.pipeline.ioPortsPreview") }}
              </div>
              <div class="text-[11px] text-gray-500">
                IN:
                <span class="font-mono text-gray-700 dark:text-gray-300">
                  {{ (selectedOperator.io_spec.inputs ?? []).map(p => `${p.name}:${p.type}`).join(", ") || "—" }}
                </span>
              </div>
              <div class="text-[11px] text-gray-500">
                OUT:
                <span class="font-mono text-gray-700 dark:text-gray-300">
                  {{ (selectedOperator.io_spec.outputs ?? []).map(p => `${p.name}:${p.type}`).join(", ") || "—" }}
                </span>
              </div>
            </div>

            <div v-if="selectedNodeEdges.length > 0" class="pt-2 border-t space-y-1.5">
              <div class="text-[11px] font-semibold text-gray-500">
                {{ t("aegis.operators.dagEdgesTitle") }}
              </div>
              <div
                v-for="item in selectedNodeEdges"
                :key="item.idx"
                class="p-2 bg-white dark:bg-neutral-800 border rounded space-y-1.5 cursor-pointer hover:border-blue-400"
                @click="
                  selectedEdgeIdx = item.idx;
                  selectedAlias = null;
                "
              >
                <div class="flex items-center justify-between text-[11px]">
                  <span class="font-mono truncate">{{ item.edge.from }} → {{ item.edge.to }}</span>
                  <el-button type="danger" link size="small" @click.stop="removeEdge(item.idx)">×</el-button>
                </div>
                <div class="text-[11px] text-gray-400 font-mono">
                  {{ item.edge.from_port }} → {{ item.edge.to_port }}
                </div>
              </div>
            </div>
          </div>
        </template>

        <!-- Edge Inspector -->
        <template v-else-if="selectedEdge">
          <div class="flex items-center justify-between mb-2.5 pb-1.5 border-b">
            <span class="text-xs font-semibold">{{ t("aegis.pipeline.edgeInspector") }}</span>
            <el-button type="danger" link size="small" @click="removeEdge(selectedEdge.idx)">
              {{ t("aegis.pipeline.deleteEdge") }}
            </el-button>
          </div>

          <div class="space-y-2.5 text-xs">
            <div class="px-2 py-1.5 rounded bg-white dark:bg-neutral-800 border font-mono text-[11px]">
              {{ selectedEdge.edge.from }} → {{ selectedEdge.edge.to }}
            </div>

            <div>
              <div class="text-[11px] text-gray-500 mb-1">{{ t("aegis.operators.fromPort") }}</div>
              <el-select
                :model-value="selectedEdge.edge.from_port"
                size="small"
                filterable
                allow-create
                class="w-full"
                @change="(v: string) => updateEdge(selectedEdge!.idx, { from_port: v })"
              >
                <el-option v-for="p in outputPortsFor(selectedEdge.edge.from)" :key="p" :label="p" :value="p" />
              </el-select>
            </div>

            <div>
              <div class="text-[11px] text-gray-500 mb-1">{{ t("aegis.operators.toPort") }}</div>
              <el-select
                :model-value="selectedEdge.edge.to_port"
                size="small"
                filterable
                allow-create
                class="w-full"
                @change="(v: string) => updateEdge(selectedEdge!.idx, { to_port: v })"
              >
                <el-option v-for="p in inputPortsFor(selectedEdge.edge.to)" :key="p" :label="p" :value="p" />
              </el-select>
            </div>

            <div>
              <div class="text-[11px] text-gray-500 mb-1">{{ t("aegis.pipeline.filterLabels") }}</div>
              <el-select
                :model-value="selectedEdge.edge.filter_labels ?? []"
                multiple
                filterable
                allow-create
                default-first-option
                size="small"
                class="w-full"
                :placeholder="t('aegis.pipeline.filterLabelsPlaceholder')"
                @change="(v: string[]) => updateEdge(selectedEdge!.idx, { filter_labels: v.length ? v : undefined })"
              >
                <el-option
                  v-for="lbl in labelsForAlias(selectedEdge.edge.from)"
                  :key="lbl"
                  :label="formatBehaviorLabelWithCode(lbl, t)"
                  :value="lbl"
                />
              </el-select>
            </div>
          </div>
        </template>

        <div v-else class="text-xs text-gray-400 text-center mt-16 px-2 leading-relaxed">
          {{ t("aegis.pipeline.selectNodeOrEdgeHint") }}
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.dag-handle {
  width: 11px !important;
  height: 11px !important;
  border: 2px solid #ffffff !important;
  background: #3b82f6 !important;
  transition: transform 0.12s ease, background-color 0.12s ease;
}
.dag-handle:hover {
  transform: scale(1.35);
  background: #0ea5e9 !important;
}
</style>
