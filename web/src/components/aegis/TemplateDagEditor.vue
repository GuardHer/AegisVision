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
import "@vue-flow/controls/dist/style.css";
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
const { fitView } = useVueFlow(flowId);

const selectedAlias = ref<string | null>(null);
const selectedEdgeIdx = ref<number | null>(null);
const validationError = ref("");

// n8n-style right slide-over panel: either Operator Picker, Node Inspector, or Edge Inspector
const pickerOpen = ref(false);
const pickerSearch = ref("");
const pickerRole = ref<"" | OperatorRole>("");
const pickerSourceAlias = ref<string | null>(null);
const pickerInputRef = ref<any>(null);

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
  if (undoStack.value.length > MAX_HISTORY) undoStack.value.shift();
  redoStack.value = [];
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
  for (const op of props.operators ?? []) m.set(op.operator_key, op);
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

const roleColors: Record<string, string> = {
  base_ai: "#2563eb",
  task_ai: "#16a34a",
  logic: "#d97706"
};

function defaultOutputPort(opKey: string): string {
  return operatorMap.value.get(opKey)?.io_spec?.outputs?.[0]?.name || "detections";
}

function defaultInputPort(opKey: string): string {
  const nonImg = (operatorMap.value.get(opKey)?.io_spec?.inputs ?? []).find(p => p.type !== "image");
  return nonImg?.name || "detections";
}

function outputPortsFor(alias: string): string[] {
  const n = props.nodes.find(item => item.alias === alias);
  const ports = (n ? operatorMap.value.get(n.operator_key)?.io_spec?.outputs ?? [] : [])
    .map(p => p.name)
    .filter(Boolean);
  return ports.length > 0 ? ports : ["detections"];
}

function inputPortsFor(alias: string): string[] {
  const n = props.nodes.find(item => item.alias === alias);
  const ports = (n ? operatorMap.value.get(n.operator_key)?.io_spec?.inputs ?? [] : [])
    .filter(p => p.type !== "image")
    .map(p => p.name)
    .filter(Boolean);
  return ports.length > 0 ? ports : ["persons", "vehicles", "detections"];
}

function labelsForAlias(alias: string): string[] {
  const n = props.nodes.find(item => item.alias === alias);
  const out = new Set<string>();
  for (const p of n ? operatorMap.value.get(n.operator_key)?.io_spec?.outputs ?? [] : []) {
    for (const lbl of p.labels ?? []) if (lbl) out.add(lbl);
  }
  return Array.from(out);
}

const filteredPickerOperators = computed(() => {
  const q = pickerSearch.value.trim().toLowerCase();
  return (props.operators ?? []).filter(op => {
    if (pickerRole.value && op.role !== pickerRole.value) return false;
    if (!q) return true;
    return (
      op.name.toLowerCase().includes(q) ||
      op.operator_key.toLowerCase().includes(q) ||
      (op.category || "").toLowerCase().includes(q)
    );
  });
});

const groupedPicker = computed(() => {
  const roles: OperatorRole[] = pickerRole.value ? [pickerRole.value] : ["base_ai", "task_ai", "logic"];
  return roles
    .map(role => ({
      role,
      title: formatOperatorRole(role, t),
      items: filteredPickerOperators.value.filter(op => op.role === role)
    }))
    .filter(g => g.items.length > 0);
});

function hasCycle(nodes: TemplateBlueprintNode[], edges: TemplateBlueprintEdge[]): boolean {
  const adj = new Map<string, string[]>();
  for (const n of nodes) adj.set(n.alias, []);
  for (const e of edges) if (adj.has(e.from)) adj.get(e.from)!.push(e.to);
  const color = new Map<string, number>();
  const dfs = (u: string): boolean => {
    color.set(u, 1);
    for (const v of adj.get(u) ?? []) {
      const c = color.get(v) ?? 0;
      if (c === 1 || (c === 0 && dfs(v))) return true;
    }
    color.set(u, 2);
    return false;
  };
  return nodes.some(n => (color.get(n.alias) ?? 0) === 0 && dfs(n.alias));
}

const flowNodes = computed<Node[]>(() =>
  props.nodes.map((n, idx) => {
    const op = operatorMap.value.get(n.operator_key);
    const role = op?.role ?? "task_ai";
    const borderColor = roleColors[role] || "#475569";
    const posX = typeof n.position_x === "number" ? n.position_x : 60 + (idx % 3) * 340;
    const posY = typeof n.position_y === "number" ? n.position_y : 90 + Math.floor(idx / 3) * 150;
    const ver = n.operator_version || activeVersionLabel(n.operator_key);
    return {
      id: n.alias,
      type: "opNode",
      sourcePosition: Position.Right,
      targetPosition: Position.Left,
      position: { x: posX, y: posY },
      selected: selectedAlias.value === n.alias,
      data: {
        alias: n.alias,
        name: op?.name || n.operator_key || n.alias,
        role,
        roleTitle: formatOperatorRole(role, t),
        borderColor,
        version: ver,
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
    const portLabel = e.from_port && e.to_port ? `${e.from_port} → ${e.to_port}` : "";
    return {
      id: `te_${idx}_${e.from}_${e.to}`,
      source: e.from,
      target: e.to,
      label: `${portLabel}${filterSuffix}`.trim(),
      animated: true,
      selected: isSelected,
      markerEnd: MarkerType.ArrowClosed,
      style: {
        stroke: isSelected ? "#0ea5e9" : "#64748b",
        strokeWidth: isSelected ? 2.5 : 1.6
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

const rightPanelOpen = computed(() => pickerOpen.value || Boolean(selectedNode.value) || Boolean(selectedEdge.value));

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

function openNodePicker(sourceAlias?: string | null) {
  pickerSourceAlias.value = sourceAlias ?? null;
  pickerSearch.value = "";
  pickerRole.value = "";
  pickerOpen.value = true;
  selectedAlias.value = null;
  selectedEdgeIdx.value = null;
  nextTick(() => {
    pickerInputRef.value?.focus?.();
  });
}

function closeRightPanel() {
  pickerOpen.value = false;
  selectedAlias.value = null;
  selectedEdgeIdx.value = null;
}

function addOperatorNode(op: OperatorItem) {
  validationError.value = "";
  pushUndo();
  const alias = makeUniqueAlias(op.operator_key);
  const sourceNode = pickerSourceAlias.value
    ? props.nodes.find(n => n.alias === pickerSourceAlias.value) ?? null
    : null;

  let posX: number;
  let posY: number;
  if (sourceNode) {
    const siblingCount = props.edges.filter(e => e.from === sourceNode.alias).length;
    posX = (sourceNode.position_x ?? 60) + 380;
    posY = (sourceNode.position_y ?? 80) + siblingCount * 165;
  } else {
    const col = op.role === "base_ai" ? 0 : op.role === "task_ai" ? 1 : 2;
    const sameColCount = props.nodes.filter(
      n => (operatorMap.value.get(n.operator_key)?.role ?? "task_ai") === op.role
    ).length;
    posX = 60 + col * 380;
    posY = 80 + sameColCount * 165;
  }

  const newNode: TemplateBlueprintNode = {
    alias,
    operator_key: op.operator_key,
    emit_output: op.role !== "base_ai",
    position_x: Math.round(posX),
    position_y: Math.round(posY)
  };
  emit("update:nodes", [...props.nodes, newNode]);

  // Connect from explicit source node (clicked "+" on node), or smart-match depends_on
  const addedEdges: TemplateBlueprintEdge[] = [];
  if (sourceNode) {
    const dep = (op.depends_on ?? []).find(d => d.operator_key === sourceNode.operator_key);
    addedEdges.push({
      from: sourceNode.alias,
      from_port: dep?.from_port || defaultOutputPort(sourceNode.operator_key),
      to: alias,
      to_port: dep?.to_port || defaultInputPort(op.operator_key),
      filter_labels: dep?.filter_labels?.length ? [...dep.filter_labels] : undefined
    });
  } else if (op.role !== "base_ai" && props.nodes.length > 0) {
    for (const dep of op.depends_on ?? []) {
      const match = props.nodes.find(n => n.operator_key === dep.operator_key);
      if (match) {
        addedEdges.push({
          from: match.alias,
          from_port: dep.from_port || defaultOutputPort(match.operator_key),
          to: alias,
          to_port: dep.to_port || defaultInputPort(op.operator_key),
          filter_labels: dep.filter_labels?.length ? [...dep.filter_labels] : undefined
        });
      }
    }
  }
  if (addedEdges.length > 0) {
    emit("update:edges", [...props.edges, ...addedEdges]);
  }

  pickerOpen.value = false;
  pickerSourceAlias.value = null;
  selectedAlias.value = alias;
  selectedEdgeIdx.value = null;
}

function onConnect(conn: Connection) {
  validationError.value = "";
  if (!conn.source || !conn.target || conn.source === conn.target) return;
  const src = props.nodes.find(n => n.alias === conn.source);
  const dst = props.nodes.find(n => n.alias === conn.target);
  if (!src || !dst) return;
  const dep = (operatorMap.value.get(dst.operator_key)?.depends_on ?? []).find(
    d => d.operator_key === src.operator_key
  );
  const fromPort = dep?.from_port || defaultOutputPort(src.operator_key);
  const toPort = dep?.to_port || defaultInputPort(dst.operator_key);
  const duplicate = props.edges.some(
    e => e.from === src.alias && e.to === dst.alias && e.from_port === fromPort && e.to_port === toPort
  );
  if (duplicate) return;

  const nextEdges: TemplateBlueprintEdge[] = [
    ...props.edges,
    {
      from: src.alias,
      from_port: fromPort,
      to: dst.alias,
      to_port: toPort,
      filter_labels: dep?.filter_labels?.length ? [...dep.filter_labels] : undefined
    }
  ];
  if (hasCycle(props.nodes, nextEdges)) {
    validationError.value = t("aegis.pipeline.cycleDetected");
    return;
  }
  pushUndo();
  emit("update:edges", nextEdges);
  pickerOpen.value = false;
  selectedAlias.value = null;
  selectedEdgeIdx.value = nextEdges.length - 1;
}

function onNodeDragStop(ev: { node: Node }) {
  const orig = props.nodes.find(n => n.alias === ev.node.id);
  const nextX = Math.round(ev.node.position.x);
  const nextY = Math.round(ev.node.position.y);
  if (orig && orig.position_x === nextX && orig.position_y === nextY) return;
  pushUndo();
  emit(
    "update:nodes",
    props.nodes.map(n => (n.alias === ev.node.id ? { ...n, position_x: nextX, position_y: nextY } : n))
  );
}

function onNodeClick(ev: { node: Node }) {
  pickerOpen.value = false;
  selectedEdgeIdx.value = null;
  selectedAlias.value = ev.node.id;
}

function onEdgeClick(ev: { edge: Edge }) {
  const idx = typeof ev.edge.data?.idx === "number" ? ev.edge.data.idx : -1;
  if (idx >= 0 && idx < props.edges.length) {
    pickerOpen.value = false;
    selectedAlias.value = null;
    selectedEdgeIdx.value = idx;
  }
}

function updateSelectedNode(patch: Partial<TemplateBlueprintNode>) {
  if (!selectedAlias.value) return;
  pushUndo();
  const oldAlias = selectedAlias.value;
  const nextAlias = patch.alias?.trim();
  emit(
    "update:nodes",
    props.nodes.map(n => (n.alias === oldAlias ? { ...n, ...patch, alias: nextAlias || n.alias } : n))
  );
  if (nextAlias && nextAlias !== oldAlias) {
    emit(
      "update:edges",
      props.edges.map(e => ({
        ...e,
        from: e.from === oldAlias ? nextAlias : e.from,
        to: e.to === oldAlias ? nextAlias : e.to
      }))
    );
    selectedAlias.value = nextAlias;
  }
}

function removeNodeByAlias(target: string) {
  pushUndo();
  emit("update:nodes", props.nodes.filter(n => n.alias !== target));
  emit("update:edges", props.edges.filter(e => e.from !== target && e.to !== target));
  if (selectedAlias.value === target) selectedAlias.value = null;
  selectedEdgeIdx.value = null;
}

function toggleEmitOutputByAlias(target: string) {
  const src = props.nodes.find(n => n.alias === target);
  if (!src) return;
  pushUndo();
  emit(
    "update:nodes",
    props.nodes.map(n => (n.alias === target ? { ...n, emit_output: !n.emit_output } : n))
  );
}

function duplicateNodeByAlias(target: string) {
  const src = props.nodes.find(n => n.alias === target);
  if (!src) return;
  pushUndo();
  const newAlias = makeUniqueAlias(src.operator_key);
  emit("update:nodes", [
    ...props.nodes,
    {
      ...src,
      alias: newAlias,
      position_x: (src.position_x ?? 80) + 40,
      position_y: (src.position_y ?? 80) + 120
    }
  ]);
  pickerOpen.value = false;
  selectedEdgeIdx.value = null;
  selectedAlias.value = newAlias;
}

function updateEdge(idx: number, patch: Partial<TemplateBlueprintEdge>) {
  pushUndo();
  emit("update:edges", props.edges.map((e, i) => (i === idx ? { ...e, ...patch } : e)));
}

function removeEdge(idx: number) {
  pushUndo();
  emit("update:edges", props.edges.filter((_, i) => i !== idx));
  selectedEdgeIdx.value = null;
}

function deleteSelected() {
  if (selectedAlias.value) removeNodeByAlias(selectedAlias.value);
  else if (selectedEdgeIdx.value !== null) removeEdge(selectedEdgeIdx.value);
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
      posMap.set(item.alias, { x: 60 + lv * 380, y: 80 + idx * 165 });
    });
  }
  emit(
    "update:nodes",
    props.nodes.map(n => {
      const p = posMap.get(n.alias);
      return p ? { ...n, position_x: p.x, position_y: p.y } : n;
    })
  );
  nextTick(() => handleFitView());
}

function handleFitView() {
  try {
    fitView({ padding: 0.25, duration: 220 });
  } catch {
    // ignore in jsdom
  }
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName) || target.isContentEditable;
}

function onKeyDown(ev: KeyboardEvent) {
  if (ev.key === "Escape") {
    if (rightPanelOpen.value) {
      closeRightPanel();
      ev.preventDefault();
    }
    return;
  }

  if (isEditableTarget(ev.target)) return;

  const mod = ev.ctrlKey || ev.metaKey;
  if (ev.key === "Tab") {
    ev.preventDefault();
    openNodePicker(selectedAlias.value);
    return;
  }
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
  if (mod && ev.key.toLowerCase() === "d" && selectedAlias.value) {
    ev.preventDefault();
    duplicateNodeByAlias(selectedAlias.value);
    return;
  }
  if ((ev.key === "Delete" || ev.key === "Backspace") && (selectedAlias.value || selectedEdgeIdx.value !== null)) {
    ev.preventDefault();
    deleteSelected();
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

onMounted(() => window.addEventListener("keydown", onKeyDown));
onBeforeUnmount(() => window.removeEventListener("keydown", onKeyDown));
</script>

<template>
  <div
    data-testid="tpl-visual-builder"
    class="relative w-full h-full border rounded-lg bg-slate-50 dark:bg-neutral-950 overflow-hidden"
  >
    <!-- Validation Alert -->
    <div v-if="validationError" class="absolute top-3 left-1/2 -translate-x-1/2 z-30 w-[400px] max-w-[90%]">
      <el-alert type="error" :title="validationError" show-icon closable @close="validationError = ''" />
    </div>

    <!-- 100% Full-Width Vue Flow Canvas -->
    <VueFlow
      :id="flowId"
      :nodes="flowNodes"
      :edges="flowEdges"
      fit-view-on-init
      class="w-full h-full"
      @connect="onConnect"
      @node-click="onNodeClick"
      @edge-click="onEdgeClick"
      @pane-click="closeRightPanel"
      @node-drag-stop="onNodeDragStop"
    >
      <template #node-opNode="{ data }">
        <div class="group relative">
          <!-- n8n-style Hover Action Bar above Node -->
          <div
            class="absolute -top-9 left-1/2 -translate-x-1/2 pb-1.5 z-10 transition-opacity"
            :class="data.selected ? 'opacity-100' : 'opacity-0 group-hover:opacity-100 pointer-events-none group-hover:pointer-events-auto'"
          >
            <div class="flex items-center gap-0.5 px-1.5 py-0.5 rounded-md border bg-white dark:bg-neutral-900 shadow-sm text-gray-600 dark:text-gray-300">
              <button
                type="button"
                class="w-6 h-6 rounded hover:bg-gray-100 dark:hover:bg-neutral-800 hover:text-blue-600 flex items-center justify-center text-sm bg-transparent border-0 cursor-pointer"
                :title="t('aegis.operators.addDagNode')"
                @click.stop="openNodePicker(data.alias)"
              >
                +
              </button>
              <button
                type="button"
                class="w-6 h-6 rounded hover:bg-gray-100 dark:hover:bg-neutral-800 flex items-center justify-center text-xs bg-transparent border-0 cursor-pointer"
                :class="data.emit_output ? 'text-amber-500' : 'hover:text-amber-500'"
                :title="t('aegis.operators.emitOutputLabel')"
                @click.stop="toggleEmitOutputByAlias(data.alias)"
              >
                ★
              </button>
              <button
                type="button"
                class="w-6 h-6 rounded hover:bg-gray-100 dark:hover:bg-neutral-800 hover:text-blue-600 flex items-center justify-center text-xs bg-transparent border-0 cursor-pointer"
                :title="t('aegis.pipeline.duplicateNode')"
                @click.stop="duplicateNodeByAlias(data.alias)"
              >
                ⧉
              </button>
              <button
                type="button"
                class="w-6 h-6 rounded hover:bg-red-50 dark:hover:bg-red-950 hover:text-red-500 flex items-center justify-center text-sm bg-transparent border-0 cursor-pointer"
                :title="t('aegis.common.delete')"
                @click.stop="removeNodeByAlias(data.alias)"
              >
                ×
              </button>
            </div>
          </div>

          <!-- Clean White Card with Role Border -->
          <div
            class="rounded-lg bg-white dark:bg-neutral-900 px-3 py-2.5 min-w-[185px] max-w-[230px] shadow-xs"
            :style="{ border: `2px solid ${data.selected ? '#0ea5e9' : data.borderColor}` }"
          >
            <Handle v-if="data.hasInputs" type="target" :position="Position.Left" />

            <div class="flex items-center justify-between gap-2">
              <span class="text-[13px] font-semibold text-gray-800 dark:text-gray-100 truncate leading-tight">
                {{ data.name }}
              </span>
              <span
                v-if="data.emit_output"
                class="text-[10px] px-1.5 py-0.5 rounded bg-amber-50 text-amber-700 dark:bg-amber-900/40 dark:text-amber-300 shrink-0 leading-none"
              >
                ★ {{ t("aegis.operators.emitOutputLabel") }}
              </span>
            </div>

            <div class="mt-1.5 flex items-center justify-between gap-2 text-[11px] text-gray-400 leading-none">
              <span class="flex items-center gap-1 truncate">
                <span class="inline-block w-1.5 h-1.5 rounded-full shrink-0" :style="{ backgroundColor: data.borderColor }" />
                <span class="truncate">{{ data.roleTitle }}</span>
              </span>
              <span class="font-mono shrink-0">
                {{ data.alias }}<template v-if="data.version"> · {{ data.version }}</template>
              </span>
            </div>

            <Handle type="source" :position="Position.Right" />
          </div>
        </div>
      </template>

      <Background />
      <Controls position="bottom-left" />
    </VueFlow>

    <!-- n8n-style Empty Canvas "Add first step" -->
    <div
      v-if="nodes.length === 0 && !pickerOpen"
      class="absolute inset-0 flex items-center justify-center pointer-events-none"
    >
      <button
        type="button"
        class="pointer-events-auto flex flex-col items-center justify-center gap-2 px-10 py-8 rounded-xl border-2 border-dashed border-gray-300 dark:border-neutral-700 bg-white/90 dark:bg-neutral-900/90 hover:border-blue-500 hover:text-blue-600 transition shadow-sm"
        @click="openNodePicker(null)"
      >
        <span class="text-2xl leading-none">+</span>
        <span class="text-sm font-medium">{{ t("aegis.operators.addDagNode") }}</span>
        <span class="text-xs text-gray-400">Tab</span>
      </button>
    </div>

    <!-- n8n-style Floating Bottom Action Bar -->
    <div
      class="absolute bottom-4 left-1/2 -translate-x-1/2 z-20 flex items-center gap-1 px-3 py-1.5 rounded-full border shadow bg-white/95 dark:bg-neutral-900/95"
    >
      <el-button size="small" type="primary" round @click="openNodePicker(selectedAlias)">
        + {{ t("aegis.operators.addDagNode") }} (Tab)
      </el-button>
      <el-divider direction="vertical" />
      <el-button size="small" text :disabled="undoStack.length === 0" @click="undo">
        {{ t("aegis.pipeline.undo") }}
      </el-button>
      <el-button size="small" text :disabled="redoStack.length === 0" @click="redo">
        {{ t("aegis.pipeline.redo") }}
      </el-button>
      <el-divider direction="vertical" />
      <el-button size="small" text @click="autoLayout">{{ t("aegis.pipeline.autoLayout") }} (L)</el-button>
      <el-button size="small" text @click="handleFitView">{{ t("aegis.pipeline.fitView") }} (F)</el-button>
      <el-popover placement="top" :width="250" trigger="click">
        <template #reference>
          <el-button size="small" text>? {{ t("aegis.pipeline.shortcuts") }}</el-button>
        </template>
        <div class="text-xs space-y-1.5">
          <div class="flex justify-between">
            <span>{{ t("aegis.operators.addDagNode") }}</span>
            <kbd class="font-mono">Tab</kbd>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutDelete") }}</span>
            <kbd class="font-mono">Del / Backspace</kbd>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutUndo") }} / {{ t("aegis.pipeline.shortcutRedo") }}</span>
            <kbd class="font-mono">Ctrl+Z / Ctrl+Y</kbd>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutDuplicate") }}</span>
            <kbd class="font-mono">Ctrl+D</kbd>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutLayout") }} / {{ t("aegis.pipeline.shortcutFit") }}</span>
            <kbd class="font-mono">L / F</kbd>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutEsc") }}</span>
            <kbd class="font-mono">Esc</kbd>
          </div>
        </div>
      </el-popover>
    </div>

    <!-- n8n-style Right Slide-Over Panel (Picker / Node Inspector / Edge Inspector) -->
    <div
      v-if="rightPanelOpen"
      class="absolute top-3 right-3 bottom-16 z-30 w-[310px] flex flex-col rounded-lg border shadow-lg bg-white dark:bg-neutral-900 p-3.5 overflow-hidden"
    >
      <!-- Mode 1: Operator Picker -->
      <template v-if="pickerOpen">
        <div class="flex items-center justify-between mb-2.5 pb-2 border-b shrink-0">
          <span class="text-xs font-semibold truncate">
            {{
              pickerSourceAlias
                ? `${pickerSourceAlias} → ${t("aegis.operators.addDagNode")}`
                : t("aegis.pipeline.operatorPalette")
            }}
          </span>
          <el-button size="small" link @click="closeRightPanel">×</el-button>
        </div>

        <el-input
          ref="pickerInputRef"
          v-model="pickerSearch"
          size="small"
          clearable
          :placeholder="t('aegis.pipeline.searchOperatorPlaceholder')"
          class="mb-2 shrink-0"
          @keydown.enter.prevent="filteredPickerOperators[0] && addOperatorNode(filteredPickerOperators[0])"
        />

        <div class="flex flex-wrap gap-1 mb-2.5 shrink-0">
          <el-check-tag :checked="pickerRole === ''" size="small" @change="pickerRole = ''">
            {{ t("aegis.operators.allRoles") }}
          </el-check-tag>
          <el-check-tag :checked="pickerRole === 'base_ai'" size="small" @change="pickerRole = 'base_ai'">
            {{ formatOperatorRole("base_ai", t) }}
          </el-check-tag>
          <el-check-tag :checked="pickerRole === 'task_ai'" size="small" @change="pickerRole = 'task_ai'">
            {{ formatOperatorRole("task_ai", t) }}
          </el-check-tag>
          <el-check-tag :checked="pickerRole === 'logic'" size="small" @change="pickerRole = 'logic'">
            {{ formatOperatorRole("logic", t) }}
          </el-check-tag>
        </div>

        <div class="flex-1 overflow-y-auto space-y-3 pr-0.5">
          <div v-for="grp in groupedPicker" :key="grp.role">
            <div class="text-[11px] font-medium text-gray-400 mb-1">{{ grp.title }}</div>
            <div class="space-y-1.5">
              <button
                v-for="op in grp.items"
                :key="op.operator_key"
                type="button"
                class="w-full text-left px-2.5 py-2 rounded-md border text-xs hover:border-blue-400 flex items-center justify-between gap-2"
                @click="addOperatorNode(op)"
              >
                <div class="min-w-0">
                  <div class="font-medium truncate">{{ op.name }}</div>
                  <div class="text-[11px] text-gray-400 font-mono truncate">{{ op.operator_key }}</div>
                </div>
                <el-tag v-if="activeVersionLabel(op.operator_key)" size="small" effect="plain">
                  {{ activeVersionLabel(op.operator_key) }}
                </el-tag>
              </button>
            </div>
          </div>
          <div v-if="groupedPicker.length === 0" class="text-xs text-gray-400 text-center py-8">
            {{ t("aegis.pipeline.noMatchingOperators") }}
          </div>
        </div>
      </template>

      <!-- Mode 2: Node Inspector -->
      <template v-else-if="selectedNode">
        <div class="flex items-center justify-between mb-3 pb-2 border-b shrink-0">
          <span class="text-xs font-semibold">{{ t("aegis.pipeline.nodeInspector") }}</span>
          <div class="flex items-center gap-1">
            <el-button size="small" link type="primary" @click="duplicateNodeByAlias(selectedNode.alias)">
              {{ t("aegis.pipeline.duplicateNode") }}
            </el-button>
            <el-button size="small" link type="danger" @click="removeNodeByAlias(selectedNode.alias)">
              {{ t("aegis.common.delete") }}
            </el-button>
            <el-button size="small" link @click="closeRightPanel">×</el-button>
          </div>
        </div>

        <div class="flex-1 overflow-y-auto pr-0.5">
          <el-form label-position="top" size="small">
            <el-form-item :label="t('aegis.operators.selectOperator')">
              <el-select
                :model-value="selectedNode.operator_key"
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
            </el-form-item>

            <el-form-item :label="t('aegis.pipeline.operatorVersion')">
              <el-select
                :model-value="selectedNode.operator_version || '__active__'"
                class="w-full"
                @change="(v: string) => updateSelectedNode({ operator_version: v === '__active__' ? undefined : v })"
              >
                <el-option
                  value="__active__"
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
            </el-form-item>

            <el-form-item :label="t('aegis.operators.nodeAlias')">
              <el-input
                :model-value="selectedNode.alias"
                @change="(v: string) => updateSelectedNode({ alias: v })"
              />
            </el-form-item>

            <el-form-item :label="t('aegis.operators.emitOutputLabel')">
              <el-switch
                :model-value="selectedNode.emit_output"
                @change="(v: any) => updateSelectedNode({ emit_output: Boolean(v) })"
              />
            </el-form-item>

            <div v-if="selectedOperator?.io_spec" class="pt-2 border-t text-xs space-y-1 text-gray-500">
              <div class="font-medium">{{ t("aegis.pipeline.ioPortsPreview") }}</div>
              <div>
                IN:
                <span class="font-mono text-gray-700 dark:text-gray-300">
                  {{ (selectedOperator.io_spec.inputs ?? []).map(p => `${p.name}:${p.type}`).join(", ") || "—" }}
                </span>
              </div>
              <div>
                OUT:
                <span class="font-mono text-gray-700 dark:text-gray-300">
                  {{ (selectedOperator.io_spec.outputs ?? []).map(p => `${p.name}:${p.type}`).join(", ") || "—" }}
                </span>
              </div>
            </div>
          </el-form>
        </div>
      </template>

      <!-- Mode 3: Edge Inspector -->
      <template v-else-if="selectedEdge">
        <div class="flex items-center justify-between mb-3 pb-2 border-b shrink-0">
          <span class="text-xs font-semibold">{{ t("aegis.pipeline.edgeInspector") }}</span>
          <div class="flex items-center gap-1">
            <el-button size="small" link type="danger" @click="removeEdge(selectedEdge.idx)">
              {{ t("aegis.pipeline.deleteEdge") }}
            </el-button>
            <el-button size="small" link @click="closeRightPanel">×</el-button>
          </div>
        </div>

        <div class="flex-1 overflow-y-auto pr-0.5">
          <el-form label-position="top" size="small">
            <div class="mb-3 px-2.5 py-1.5 rounded bg-gray-50 dark:bg-neutral-800 font-mono text-xs">
              {{ selectedEdge.edge.from }} → {{ selectedEdge.edge.to }}
            </div>

            <el-form-item :label="t('aegis.operators.fromPort')">
              <el-select
                :model-value="selectedEdge.edge.from_port"
                filterable
                allow-create
                class="w-full"
                @change="(v: string) => updateEdge(selectedEdge!.idx, { from_port: v })"
              >
                <el-option v-for="p in outputPortsFor(selectedEdge.edge.from)" :key="p" :label="p" :value="p" />
              </el-select>
            </el-form-item>

            <el-form-item :label="t('aegis.operators.toPort')">
              <el-select
                :model-value="selectedEdge.edge.to_port"
                filterable
                allow-create
                class="w-full"
                @change="(v: string) => updateEdge(selectedEdge!.idx, { to_port: v })"
              >
                <el-option v-for="p in inputPortsFor(selectedEdge.edge.to)" :key="p" :label="p" :value="p" />
              </el-select>
            </el-form-item>

            <el-form-item :label="t('aegis.pipeline.filterLabels')">
              <el-select
                :model-value="selectedEdge.edge.filter_labels ?? []"
                multiple
                filterable
                allow-create
                default-first-option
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
            </el-form-item>
          </el-form>
        </div>
      </template>
    </div>
  </div>
</template>
