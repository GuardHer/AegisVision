<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import {
  BaseEdge,
  EdgeLabelRenderer,
  Handle,
  MarkerType,
  Position,
  VueFlow,
  getBezierPath,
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
import Plus from "~icons/ep/plus";
import Bell from "~icons/ep/bell";
import BellFilled from "~icons/ep/bell-filled";
import CopyDocument from "~icons/ep/copy-document";
import Delete from "~icons/ep/delete";
import Close from "~icons/ep/close";
import Search from "~icons/ep/search";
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
const hoveredAlias = ref<string | null>(null);
const hoveredEdgeIdx = ref<number | null>(null);
const validationError = ref("");

// n8n-style right slide-over panel: Operator Picker / Node Inspector / Edge Inspector
const pickerOpen = ref(false);
const pickerSearch = ref("");
const pickerRole = ref<"" | OperatorRole>("");
const pickerSourceAlias = ref<string | null>(null);
const pickerInsertEdgeIdx = ref<number | null>(null);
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

const roleShortLabels: Record<string, string> = {
  base_ai: "BASE",
  task_ai: "TASK",
  logic: "LOGIC"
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

const outgoingAliasSet = computed(() => new Set(props.edges.map(e => e.from)));

function resolvedPosition(n: TemplateBlueprintNode, idx: number): { x: number; y: number } {
  return {
    x: typeof n.position_x === "number" ? n.position_x : 80 + (idx % 3) * 280,
    y: typeof n.position_y === "number" ? n.position_y : 100 + Math.floor(idx / 3) * 180
  };
}

function findFreePosition(baseX: number, baseY: number): { x: number; y: number } {
  const occupied = props.nodes.map((n, idx) => resolvedPosition(n, idx));
  let x = Math.round(baseX);
  let y = Math.round(baseY);
  let guard = 0;
  while (occupied.some(p => Math.abs(p.x - x) < 170 && Math.abs(p.y - y) < 140) && guard < 30) {
    y += 170;
    guard++;
  }
  return { x, y };
}

const flowNodes = computed<Node[]>(() =>
  props.nodes.map((n, idx) => {
    const op = operatorMap.value.get(n.operator_key);
    const role = op?.role ?? "task_ai";
    const borderColor = roleColors[role] || "#475569";
    const pos = resolvedPosition(n, idx);
    const ver = n.operator_version || activeVersionLabel(n.operator_key);
    return {
      id: n.alias,
      type: "opNode",
      sourcePosition: Position.Right,
      targetPosition: Position.Left,
      position: pos,
      selected: selectedAlias.value === n.alias,
      data: {
        alias: n.alias,
        name: op?.name || n.operator_key || n.alias,
        role,
        roleTitle: formatOperatorRole(role, t),
        roleShort: roleShortLabels[role] || "OP",
        borderColor,
        version: ver,
        emit_output: n.emit_output,
        hasInputs: role !== "base_ai",
        hasOutgoing: outgoingAliasSet.value.has(n.alias),
        selected: selectedAlias.value === n.alias
      }
    };
  })
);

const flowEdges = computed<Edge[]>(() =>
  props.edges.map((e, idx) => {
    const isActive = selectedEdgeIdx.value === idx || hoveredEdgeIdx.value === idx;
    const filterSuffix =
      e.filter_labels && e.filter_labels.length > 0 ? ` [${e.filter_labels.join(",")}]` : "";
    const portLabel = e.from_port && e.to_port ? `${e.from_port} → ${e.to_port}` : "";
    return {
      id: `te_${idx}_${e.from}_${e.to}`,
      type: "opEdge",
      source: e.from,
      target: e.to,
      animated: true,
      selected: selectedEdgeIdx.value === idx,
      markerEnd: MarkerType.ArrowClosed,
      style: {
        stroke: isActive ? "#409eff" : "#94a3b8",
        strokeWidth: isActive ? 2.4 : 1.6
      },
      data: {
        idx,
        label: `${portLabel}${filterSuffix}`.trim()
      }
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

function openNodePicker(sourceAlias?: string | null, insertEdgeIdx?: number | null) {
  pickerSourceAlias.value = sourceAlias ?? null;
  pickerInsertEdgeIdx.value = typeof insertEdgeIdx === "number" ? insertEdgeIdx : null;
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
  pickerSourceAlias.value = null;
  pickerInsertEdgeIdx.value = null;
  selectedAlias.value = null;
  selectedEdgeIdx.value = null;
}

function addOperatorNode(op: OperatorItem) {
  validationError.value = "";
  pushUndo();
  const alias = makeUniqueAlias(op.operator_key);

  // Case A: Inserting mid-edge (split A -> B into A -> New -> B)
  if (pickerInsertEdgeIdx.value !== null && props.edges[pickerInsertEdgeIdx.value]) {
    const targetEdge = props.edges[pickerInsertEdgeIdx.value];
    const srcIdx = props.nodes.findIndex(n => n.alias === targetEdge.from);
    const dstIdx = props.nodes.findIndex(n => n.alias === targetEdge.to);
    const srcNode = srcIdx >= 0 ? props.nodes[srcIdx] : null;
    const dstNode = dstIdx >= 0 ? props.nodes[dstIdx] : null;
    const srcPos = srcNode ? resolvedPosition(srcNode, srcIdx) : { x: 80, y: 100 };
    const dstPos = dstNode ? resolvedPosition(dstNode, dstIdx) : { x: 360, y: 100 };
    const pos = findFreePosition((srcPos.x + dstPos.x) / 2, (srcPos.y + dstPos.y) / 2);

    const newNode: TemplateBlueprintNode = {
      alias,
      operator_key: op.operator_key,
      emit_output: op.role !== "base_ai",
      position_x: pos.x,
      position_y: pos.y
    };
    emit("update:nodes", [...props.nodes, newNode]);

    const nextEdges = props.edges.filter((_, i) => i !== pickerInsertEdgeIdx.value);
    nextEdges.push(
      {
        from: targetEdge.from,
        from_port: targetEdge.from_port || defaultOutputPort(srcNode?.operator_key || ""),
        to: alias,
        to_port: defaultInputPort(op.operator_key),
        filter_labels: targetEdge.filter_labels
      },
      {
        from: alias,
        from_port: defaultOutputPort(op.operator_key),
        to: targetEdge.to,
        to_port: targetEdge.to_port || defaultInputPort(dstNode?.operator_key || "")
      }
    );
    emit("update:edges", nextEdges);
    pickerOpen.value = false;
    pickerInsertEdgeIdx.value = null;
    selectedAlias.value = alias;
    return;
  }

  // Case B: Appending from source node or adding standalone
  const sourceIdx = pickerSourceAlias.value
    ? props.nodes.findIndex(n => n.alias === pickerSourceAlias.value)
    : -1;
  const sourceNode = sourceIdx >= 0 ? props.nodes[sourceIdx] : null;

  let baseX: number;
  let baseY: number;
  if (sourceNode) {
    const srcPos = resolvedPosition(sourceNode, sourceIdx);
    const siblingCount = props.edges.filter(e => e.from === sourceNode.alias).length;
    baseX = srcPos.x + 280;
    baseY = srcPos.y + siblingCount * 170;
  } else {
    const col = op.role === "base_ai" ? 0 : op.role === "task_ai" ? 1 : 2;
    const sameColCount = props.nodes.filter(
      n => (operatorMap.value.get(n.operator_key)?.role ?? "task_ai") === op.role
    ).length;
    baseX = 80 + col * 280;
    baseY = 100 + sameColCount * 170;
  }
  const freePos = findFreePosition(baseX, baseY);

  const newNode: TemplateBlueprintNode = {
    alias,
    operator_key: op.operator_key,
    emit_output: op.role !== "base_ai",
    position_x: freePos.x,
    position_y: freePos.y
  };
  emit("update:nodes", [...props.nodes, newNode]);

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

function onEdgeMouseEnter(ev: { edge: Edge }) {
  const idx = typeof ev.edge.data?.idx === "number" ? ev.edge.data.idx : -1;
  if (idx >= 0) hoveredEdgeIdx.value = idx;
}

function onEdgeMouseLeave(ev: { edge: Edge }) {
  const idx = typeof ev.edge.data?.idx === "number" ? ev.edge.data.idx : -1;
  if (hoveredEdgeIdx.value === idx) hoveredEdgeIdx.value = null;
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
  if (hoveredAlias.value === target) hoveredAlias.value = null;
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
  const srcIdx = props.nodes.findIndex(n => n.alias === target);
  if (srcIdx < 0) return;
  const src = props.nodes[srcIdx];
  const srcPos = resolvedPosition(src, srcIdx);
  const freePos = findFreePosition(srcPos.x, srcPos.y + 170);
  pushUndo();
  const newAlias = makeUniqueAlias(src.operator_key);
  emit("update:nodes", [
    ...props.nodes,
    {
      ...src,
      alias: newAlias,
      position_x: freePos.x,
      position_y: freePos.y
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
  hoveredEdgeIdx.value = null;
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
      posMap.set(item.alias, { x: 80 + lv * 280, y: 100 + idx * 175 });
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
    fitView({ padding: 0.28, duration: 220 });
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

function computeBezier(edgeProps: any) {
  return getBezierPath({
    sourceX: edgeProps.sourceX,
    sourceY: edgeProps.sourceY,
    sourcePosition: edgeProps.sourcePosition,
    targetX: edgeProps.targetX,
    targetY: edgeProps.targetY,
    targetPosition: edgeProps.targetPosition
  });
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
      @edge-mouse-enter="onEdgeMouseEnter"
      @edge-mouse-leave="onEdgeMouseLeave"
      @pane-click="closeRightPanel"
      @node-drag-stop="onNodeDragStop"
    >
      <!-- n8n-exact Square Node (136x64) + Flush Hover Toolbar + External Title Below + Leaf "+" Stub -->
      <template #node-opNode="{ data }">
        <div
          class="relative"
          style="width: 136px; height: 64px"
          @mouseenter="hoveredAlias = data.alias"
          @mouseleave="hoveredAlias = hoveredAlias === data.alias ? null : hoveredAlias"
        >
          <!-- Flush 0px-gap Hover Action Bar with 10px Invisible Hit Bridge (crisp EP SVG icons + tactile hover/press) -->
          <div
            v-show="hoveredAlias === data.alias || data.selected"
            style="position: absolute; bottom: 100%; left: -24px; right: -24px; padding-bottom: 10px; display: flex; justify-content: center; z-index: 20"
          >
            <div class="inline-flex items-center gap-0.5 p-1 rounded-md border bg-white dark:bg-neutral-900 shadow-sm">
              <button
                type="button"
                class="w-6 h-6 flex items-center justify-center rounded text-gray-500 dark:text-gray-300 hover:bg-blue-50 hover:text-blue-600 dark:hover:bg-blue-950/60 active:scale-90 transition-all bg-transparent border-0 cursor-pointer"
                :title="t('aegis.operators.addDagNode')"
                @click.stop="openNodePicker(data.alias)"
              >
                <el-icon :size="14"><Plus /></el-icon>
              </button>
              <button
                type="button"
                class="w-6 h-6 flex items-center justify-center rounded active:scale-90 transition-all bg-transparent border-0 cursor-pointer"
                :class="
                  data.emit_output
                    ? 'text-amber-500 bg-amber-50 dark:bg-amber-950/50 hover:bg-amber-100'
                    : 'text-gray-500 dark:text-gray-300 hover:bg-amber-50 hover:text-amber-500 dark:hover:bg-amber-950/50'
                "
                :title="t('aegis.operators.emitOutputLabel')"
                @click.stop="toggleEmitOutputByAlias(data.alias)"
              >
                <el-icon :size="14">
                  <BellFilled v-if="data.emit_output" />
                  <Bell v-else />
                </el-icon>
              </button>
              <button
                type="button"
                class="w-6 h-6 flex items-center justify-center rounded text-gray-500 dark:text-gray-300 hover:bg-gray-100 hover:text-blue-600 dark:hover:bg-neutral-800 active:scale-90 transition-all bg-transparent border-0 cursor-pointer"
                :title="t('aegis.pipeline.duplicateNode')"
                @click.stop="duplicateNodeByAlias(data.alias)"
              >
                <el-icon :size="13"><CopyDocument /></el-icon>
              </button>
              <button
                type="button"
                class="w-6 h-6 flex items-center justify-center rounded text-gray-500 dark:text-gray-300 hover:bg-red-50 hover:text-red-500 dark:hover:bg-red-950/60 active:scale-90 transition-all bg-transparent border-0 cursor-pointer"
                :title="t('aegis.common.delete')"
                @click.stop="removeNodeByAlias(data.alias)"
              >
                <el-icon :size="13"><Delete /></el-icon>
              </button>
            </div>
          </div>

          <!-- 136 x 64 Compact Node Body -->
          <div
            class="w-full h-full rounded-xl bg-white dark:bg-neutral-900 flex flex-col items-center justify-center gap-1 relative select-none"
            :style="{
              border: `2px solid ${data.selected ? '#409eff' : data.borderColor}`,
              boxShadow: data.selected ? '0 0 0 3px rgba(64, 158, 255, 0.18)' : '0 1px 2px rgba(0, 0, 0, 0.05)'
            }"
          >
            <Handle v-if="data.hasInputs" type="target" :position="Position.Left" />

            <!-- Top-Right Alarm Output Indicator (wrapped in absolute span so .el-icon never enters flex flow) -->
            <span
              v-if="data.emit_output"
              style="position: absolute; top: 5px; right: 7px; line-height: 1; pointer-events: none"
              class="text-amber-500"
              :title="t('aegis.operators.emitOutputLabel')"
            >
              <el-icon :size="12"><BellFilled /></el-icon>
            </span>

            <!-- Centered Role Badge -->
            <span
              class="px-2 py-0.5 rounded text-[11px] font-semibold tracking-wide"
              :style="{ color: data.borderColor, backgroundColor: `${data.borderColor}18` }"
            >
              {{ data.roleShort }}
            </span>

            <!-- Version -->
            <span v-if="data.version" class="text-[10px] font-mono text-gray-400 leading-none">
              {{ data.version }}
            </span>

            <Handle type="source" :position="Position.Right" />
          </div>

          <!-- External Title & Subtitle Below Card (centered under 136px card, no transform) -->
          <div
            style="position: absolute; top: 100%; left: -20px; width: 176px; padding-top: 6px; text-align: center; pointer-events: none"
          >
            <div class="text-xs font-medium text-gray-800 dark:text-gray-100 leading-snug truncate">
              {{ data.name }}
            </div>
            <div class="text-[10px] text-gray-400 font-mono leading-tight truncate mt-0.5">
              {{ data.alias }} · {{ data.roleTitle }}
            </div>
          </div>

          <!-- Dangling Output "+" Stub on Leaf Nodes (n8n style) -->
          <div
            v-if="!data.hasOutgoing"
            style="position: absolute; left: 100%; top: 50%; margin-top: -11px; display: flex; align-items: center"
          >
            <div class="w-5 border-t-2 border-gray-300 dark:border-neutral-600" />
            <button
              type="button"
              class="w-[22px] h-[22px] rounded border border-gray-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 text-gray-500 hover:border-blue-500 hover:bg-blue-50 hover:text-blue-600 active:scale-90 transition-all flex items-center justify-center cursor-pointer"
              :title="t('aegis.operators.addDagNode')"
              @click.stop="openNodePicker(data.alias)"
            >
              <el-icon :size="12"><Plus /></el-icon>
            </button>
          </div>
        </div>
      </template>

      <!-- n8n-style Edge with 32px Hit Path & Midpoint Hover Insert("+") / Delete("×") -->
      <template #edge-opEdge="edgeProps">
        <BaseEdge
          :id="edgeProps.id"
          :path="computeBezier(edgeProps)[0]"
          :marker-end="edgeProps.markerEnd"
          :style="edgeProps.style"
          :interaction-width="32"
        />
        <EdgeLabelRenderer>
          <div
            :style="{
              position: 'absolute',
              transform: `translate(-50%, -50%) translate(${computeBezier(edgeProps)[1]}px, ${computeBezier(edgeProps)[2]}px)`,
              pointerEvents: 'all',
              zIndex: hoveredEdgeIdx === edgeProps.data?.idx ? 25 : 10
            }"
            class="nodrag nopan"
            @mouseenter="hoveredEdgeIdx = edgeProps.data?.idx ?? null"
            @mouseleave="hoveredEdgeIdx = hoveredEdgeIdx === edgeProps.data?.idx ? null : hoveredEdgeIdx"
          >
            <div
              v-if="hoveredEdgeIdx === edgeProps.data?.idx || selectedEdgeIdx === edgeProps.data?.idx"
              class="inline-flex items-center gap-0.5 p-0.5 rounded-md border bg-white dark:bg-neutral-900 shadow-sm"
            >
              <button
                type="button"
                class="w-6 h-6 flex items-center justify-center rounded text-gray-500 hover:bg-blue-50 hover:text-blue-600 active:scale-90 transition-all bg-transparent border-0 cursor-pointer"
                :title="t('aegis.operators.addDagNode')"
                @click.stop="openNodePicker(null, edgeProps.data?.idx)"
              >
                <el-icon :size="13"><Plus /></el-icon>
              </button>
              <button
                type="button"
                class="w-6 h-6 flex items-center justify-center rounded text-gray-500 hover:bg-red-50 hover:text-red-500 active:scale-90 transition-all bg-transparent border-0 cursor-pointer"
                :title="t('aegis.pipeline.deleteEdge')"
                @click.stop="removeEdge(edgeProps.data?.idx)"
              >
                <el-icon :size="13"><Delete /></el-icon>
              </button>
            </div>
            <div
              v-else-if="edgeProps.data?.label"
              class="px-1.5 py-0.5 rounded bg-white/90 dark:bg-neutral-900/90 text-[10px] font-mono text-gray-500 cursor-pointer"
              @click.stop="
                pickerOpen = false;
                selectedAlias = null;
                selectedEdgeIdx = edgeProps.data?.idx ?? null;
              "
            >
              {{ edgeProps.data.label }}
            </div>
          </div>
        </EdgeLabelRenderer>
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
        class="pointer-events-auto flex flex-col items-center justify-center gap-2 px-10 py-8 rounded-xl border-2 border-dashed border-gray-300 dark:border-neutral-700 bg-white/90 dark:bg-neutral-900/90 hover:border-blue-500 hover:text-blue-600 cursor-pointer"
        @click="openNodePicker(null)"
      >
        <span class="text-2xl leading-none">+</span>
        <span class="text-sm font-medium">{{ t("aegis.operators.addDagNode") }}</span>
        <span class="text-xs text-gray-400">Tab</span>
      </button>
    </div>

    <!-- Bottom Action Bar -->
    <div
      class="absolute bottom-4 left-1/2 -translate-x-1/2 z-20 flex items-center gap-1 px-3 py-1.5 rounded-full border shadow-xs bg-white/95 dark:bg-neutral-900/95"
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
      <el-popover placement="top" :width="240" trigger="click">
        <template #reference>
          <el-button size="small" text>? {{ t("aegis.pipeline.shortcuts") }}</el-button>
        </template>
        <div class="text-xs space-y-1.5">
          <div class="flex justify-between">
            <span>{{ t("aegis.operators.addDagNode") }}</span>
            <span>Tab</span>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutDelete") }}</span>
            <span>Del / Backspace</span>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutUndo") }} / {{ t("aegis.pipeline.shortcutRedo") }}</span>
            <span>Ctrl+Z / Ctrl+Y</span>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutDuplicate") }}</span>
            <span>Ctrl+D</span>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutLayout") }} / {{ t("aegis.pipeline.shortcutFit") }}</span>
            <span>L / F</span>
          </div>
          <div class="flex justify-between">
            <span>{{ t("aegis.pipeline.shortcutEsc") }}</span>
            <span>Esc</span>
          </div>
        </div>
      </el-popover>
    </div>

    <!-- In-Canvas Right Panel (Element Plus native el-card + el-scrollbar, strictly bounded inside the DAG canvas) -->
    <el-card
      v-if="rightPanelOpen"
      shadow="always"
      class="absolute top-3 right-3 bottom-16 z-30 flex flex-col overflow-hidden"
      :style="{ width: pickerOpen ? '380px' : '350px' }"
      :body-style="{ padding: '0', flex: '1', minHeight: '0', display: 'flex', flexDirection: 'column', overflow: 'hidden' }"
    >
      <template #header>
        <div class="flex items-center justify-between gap-2">
          <el-text truncated tag="b">
            {{
              pickerOpen
                ? pickerSourceAlias
                  ? `${pickerSourceAlias} → ${t("aegis.operators.addDagNode")}`
                  : t("aegis.pipeline.operatorPalette")
                : selectedNode
                  ? t("aegis.pipeline.nodeInspector")
                  : t("aegis.pipeline.edgeInspector")
            }}
          </el-text>
          <el-button size="small" link @click="closeRightPanel">
            <el-icon><Close /></el-icon>
          </el-button>
        </div>
      </template>

      <el-scrollbar class="flex-1 min-h-0">
        <div class="p-3">
          <!-- Mode 1: Operator Library Picker (scales cleanly to 50+ operators) -->
          <el-space v-if="pickerOpen" direction="vertical" fill :size="10" class="w-full">
            <el-input
              ref="pickerInputRef"
              v-model="pickerSearch"
              size="small"
              clearable
              :prefix-icon="Search"
              :placeholder="t('aegis.pipeline.searchOperatorPlaceholder')"
              @keydown.enter.prevent="filteredPickerOperators[0] && addOperatorNode(filteredPickerOperators[0])"
            />

            <el-tabs v-model="pickerRole">
              <el-tab-pane :label="`${t('aegis.operators.allRoles')} (${operators.length})`" name="" />
              <el-tab-pane :label="formatOperatorRole('base_ai', t)" name="base_ai" />
              <el-tab-pane :label="formatOperatorRole('task_ai', t)" name="task_ai" />
              <el-tab-pane :label="formatOperatorRole('logic', t)" name="logic" />
            </el-tabs>

            <el-empty
              v-if="groupedPicker.length === 0"
              :image-size="60"
              :description="t('aegis.pipeline.noMatchingOperators')"
            />

            <el-collapse v-else :model-value="groupedPicker.map(g => g.role)">
              <el-collapse-item
                v-for="grp in groupedPicker"
                :key="grp.role"
                :name="grp.role"
                :title="`${grp.title} (${grp.items.length})`"
              >
                <div class="divide-y dark:divide-neutral-800">
                  <div
                    v-for="op in grp.items"
                    :key="op.operator_key"
                    :title="op.description || op.name"
                    class="py-1.5 px-2 flex items-center justify-between gap-2 cursor-pointer hover:bg-gray-50 dark:hover:bg-neutral-800 rounded"
                    @click="addOperatorNode(op)"
                  >
                    <div class="min-w-0 flex items-baseline gap-1.5">
                      <el-text size="small" truncated>{{ op.name }}</el-text>
                      <el-text size="small" type="info" truncated>{{ op.operator_key }}</el-text>
                    </div>
                    <el-tag v-if="activeVersionLabel(op.operator_key)" size="small" effect="plain" class="shrink-0">
                      {{ activeVersionLabel(op.operator_key) }}
                    </el-tag>
                  </div>
                </div>
              </el-collapse-item>
            </el-collapse>
          </el-space>

          <!-- Mode 2: Node Inspector -->
          <el-space v-else-if="selectedNode" direction="vertical" fill :size="12" class="w-full">
            <!-- Selected Operator Summary -->
            <div v-if="selectedOperator" class="space-y-1">
              <div class="flex items-center gap-2">
                <el-tag
                  size="small"
                  :type="
                    selectedOperator.role === 'base_ai'
                      ? 'primary'
                      : selectedOperator.role === 'task_ai'
                        ? 'success'
                        : 'warning'
                  "
                >
                  {{ formatOperatorRole(selectedOperator.role, t) }}
                </el-tag>
                <el-text tag="b" truncated>{{ selectedOperator.name }}</el-text>
              </div>
              <el-text v-if="selectedOperator.description" size="small" type="info" line-clamp="2">
                {{ selectedOperator.description }}
              </el-text>
            </div>

            <el-form label-position="left" label-width="76px" size="small">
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
                    :label="op.name"
                    :value="op.operator_key"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span>{{ op.name }}</span>
                      <el-text size="small" type="info">{{ op.operator_key }}</el-text>
                    </div>
                  </el-option>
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
                    :label="ver.version"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span>{{ ver.version }}</span>
                      <el-tag v-if="ver.status === 'active'" size="small" type="success" effect="plain">active</el-tag>
                    </div>
                  </el-option>
                </el-select>
              </el-form-item>

              <el-form-item :label="t('aegis.operators.nodeAlias')">
                <el-input
                  :model-value="selectedNode.alias"
                  @change="(v: string) => updateSelectedNode({ alias: v })"
                />
              </el-form-item>

              <el-form-item :label="t('aegis.operators.emitOutputLabel')" class="mb-0!">
                <el-switch
                  size="small"
                  :model-value="selectedNode.emit_output"
                  @change="(v: any) => updateSelectedNode({ emit_output: Boolean(v) })"
                />
              </el-form-item>
            </el-form>

            <el-descriptions
              v-if="selectedOperator?.io_spec"
              :column="1"
              size="small"
              border
            >
              <el-descriptions-item :label="t('aegis.operators.toPort')" label-width="76px">
                <el-space wrap :size="4">
                  <el-tag
                    v-for="p in selectedOperator.io_spec.inputs ?? []"
                    :key="p.name"
                    size="small"
                    type="info"
                    effect="plain"
                  >
                    {{ p.name }} ({{ p.type }})
                  </el-tag>
                  <el-text v-if="!(selectedOperator.io_spec.inputs?.length)" size="small" type="info">—</el-text>
                </el-space>
              </el-descriptions-item>
              <el-descriptions-item :label="t('aegis.operators.fromPort')" label-width="76px">
                <el-space wrap :size="4">
                  <el-tag
                    v-for="p in selectedOperator.io_spec.outputs ?? []"
                    :key="p.name"
                    size="small"
                    effect="plain"
                  >
                    {{ p.name }} ({{ p.type }})
                  </el-tag>
                  <el-text v-if="!(selectedOperator.io_spec.outputs?.length)" size="small" type="info">—</el-text>
                </el-space>
              </el-descriptions-item>
              <el-descriptions-item
                v-if="selectedOperator.supported_labels?.length"
                :label="t('aegis.operators.labels')"
                label-width="76px"
              >
                <el-space wrap :size="4">
                  <el-tag
                    v-for="lbl in selectedOperator.supported_labels"
                    :key="lbl"
                    size="small"
                    type="warning"
                    effect="plain"
                  >
                    {{ formatBehaviorLabelWithCode(lbl, t) }}
                  </el-tag>
                </el-space>
              </el-descriptions-item>
            </el-descriptions>
          </el-space>

          <!-- Mode 3: Edge Inspector -->
          <el-space v-else-if="selectedEdge" direction="vertical" fill :size="12" class="w-full">
            <el-descriptions :column="1" size="small" border>
              <el-descriptions-item :label="t('aegis.operators.fromNode')" label-width="76px">
                {{ selectedEdge.edge.from }}
              </el-descriptions-item>
              <el-descriptions-item :label="t('aegis.operators.toNode')" label-width="76px">
                {{ selectedEdge.edge.to }}
              </el-descriptions-item>
            </el-descriptions>

            <el-form label-position="left" label-width="76px" size="small">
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

              <el-form-item :label="t('aegis.pipeline.filterLabels')" class="mb-0!">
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
          </el-space>
        </div>
      </el-scrollbar>

      <template v-if="!pickerOpen && (selectedNode || selectedEdge)" #footer>
        <div class="flex justify-end gap-2">
          <template v-if="selectedNode">
            <el-button size="small" @click="duplicateNodeByAlias(selectedNode.alias)">
              {{ t("aegis.pipeline.duplicateNode") }}
            </el-button>
            <el-button size="small" type="danger" plain @click="removeNodeByAlias(selectedNode.alias)">
              {{ t("aegis.common.delete") }}
            </el-button>
          </template>
          <template v-else-if="selectedEdge">
            <el-button size="small" type="danger" plain @click="removeEdge(selectedEdge.idx)">
              {{ t("aegis.pipeline.deleteEdge") }}
            </el-button>
          </template>
        </div>
      </template>
    </el-card>
  </div>
</template>
