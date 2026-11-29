import { describe, it, expect, vi } from "vitest";
import { mount, flushPromises } from "@vue/test-utils";
import ElementPlus from "element-plus";
import type { OperatorVersionItem, DAGSpec } from "@/api/aegis";

const zhDict: Record<string, string> = {
  "aegis.enums.operatorRole.base_ai": "基础算法",
  "aegis.enums.operatorRole.task_ai": "专项识别",
  "aegis.enums.operatorRole.logic": "逻辑融合",
  "aegis.pipeline.addNodePalette": "算子组件库",
  "aegis.pipeline.savePipeline": "保存并热更新管道",
  "aegis.pipeline.cycleError": "检测到循环依赖，DAG 必须为有向无环图",
  "aegis.pipeline.portTypeError": "端口类型不匹配，无法连接"
};

vi.mock("vue-i18n", () => ({
  useI18n: () => ({
    t: (k: string) => zhDict[k] ?? k,
    locale: { value: "zh" }
  })
}));

vi.mock("@vue-flow/core", () => ({
  VueFlow: {
    name: "VueFlow",
    props: ["nodes", "edges"],
    template: "<div class='mock-vue-flow'><slot /></div>"
  },
  Handle: { name: "Handle", template: "<div />" },
  Position: { Left: "left", Right: "right" }
}));
vi.mock("@vue-flow/background", () => ({
  Background: { name: "Background", template: "<div />" }
}));
vi.mock("@vue-flow/controls", () => ({
  Controls: { name: "Controls", template: "<div />" }
}));

import PipelineDagEditor from "../PipelineDagEditor.vue";

const VERSIONS: OperatorVersionItem[] = [
  {
    id: "ver-person",
    operator_id: "op-person",
    operator_key: "person_det",
    operator_name: "基础人员检测",
    role: "base_ai",
    version: "1.0.0",
    arch: "amd64",
    accelerator: "cuda",
    runtime_api_version: "1",
    artifact_object_key: "",
    artifact_sha256: "",
    artifact_size_bytes: 0,
    manifest_json: {},
    io_spec: {
      inputs: [{ name: "frame", type: "image" }],
      outputs: [{ name: "persons", type: "detections", labels: ["person"] }]
    },
    params_schema: [
      {
        key: "conf_threshold",
        label: "人员置信度",
        label_en: "Person Conf",
        type: "number",
        default: 0.45,
        min: 0.1,
        max: 0.99
      }
    ],
    default_params: { conf_threshold: 0.45 },
    base_vram_mb: 512,
    per_stream_vram_mb: 32,
    status: "active",
    created_at: ""
  },
  {
    id: "ver-helmet",
    operator_id: "op-helmet",
    operator_key: "helmet_cls",
    operator_name: "安全帽佩戴识别",
    role: "task_ai",
    version: "1.0.0",
    arch: "amd64",
    accelerator: "cuda",
    runtime_api_version: "1",
    artifact_object_key: "",
    artifact_sha256: "",
    artifact_size_bytes: 0,
    manifest_json: {},
    io_spec: {
      inputs: [
        { name: "frame", type: "image" },
        { name: "persons", type: "detections" }
      ],
      outputs: [{ name: "events", type: "events" }]
    },
    params_schema: [],
    default_params: {},
    base_vram_mb: 256,
    per_stream_vram_mb: 16,
    status: "active",
    created_at: ""
  }
];

describe("PipelineDagEditor", () => {
  it("groups operator palette by role and adds node + renders its OperatorParamsForm in inspector", async () => {
    const dag: DAGSpec = { target_fps: 5, nodes: [], edges: [] };
    const wrapper = mount(PipelineDagEditor, {
      props: {
        modelValue: dag,
        operatorVersions: VERSIONS
      },
      global: { plugins: [ElementPlus] }
    });

    expect(wrapper.text()).toContain("基础算法");
    expect(wrapper.text()).toContain("专项识别");
    expect(wrapper.text()).toContain("基础人员检测");

    const addBtn = wrapper.find("[data-testid='palette-add-ver-person']");
    expect(addBtn.exists()).toBe(true);
    await addBtn.trigger("click");
    await flushPromises();

    // Selecting newly added node shows its params_schema in right inspector
    expect(wrapper.text()).toContain("人员置信度");
    const emitted = wrapper.emitted("update:modelValue");
    expect(emitted).toBeTruthy();
    const updatedDag = emitted![emitted!.length - 1][0] as DAGSpec;
    expect(updatedDag.nodes.length).toBe(1);
    expect(updatedDag.nodes[0].operator_version_id).toBe("ver-person");
  });

  it("detects cyclic DAG and incompatible port types instead of emitting save", async () => {
    const cyclicDag: DAGSpec = {
      target_fps: 5,
      nodes: [
        { node_id: "n1", operator_version_id: "ver-person", operator_key: "person_det", emit_output: false },
        { node_id: "n2", operator_version_id: "ver-helmet", operator_key: "helmet_cls", emit_output: true }
      ],
      edges: [
        { from_node_id: "n1", from_port: "persons", to_node_id: "n2", to_port: "persons" },
        { from_node_id: "n2", from_port: "events", to_node_id: "n1", to_port: "frame" }
      ]
    };
    const wrapper = mount(PipelineDagEditor, {
      props: {
        modelValue: cyclicDag,
        operatorVersions: VERSIONS
      },
      global: { plugins: [ElementPlus] }
    });

    const saveBtn = wrapper.find("[data-testid='dag-save-btn']");
    await saveBtn.trigger("click");
    await flushPromises();

    expect(wrapper.emitted("save")).toBeFalsy();
    expect(wrapper.text()).toContain("循环依赖");

    // Acyclic DAG with mismatched port types (detections -> image) must also be rejected
    const badPortDag: DAGSpec = {
      target_fps: 5,
      nodes: [
        { node_id: "n1", operator_version_id: "ver-person", operator_key: "person_det", emit_output: false },
        { node_id: "n2", operator_version_id: "ver-helmet", operator_key: "helmet_cls", emit_output: true }
      ],
      edges: [
        { from_node_id: "n1", from_port: "persons", to_node_id: "n2", to_port: "frame" }
      ]
    };
    const w2 = mount(PipelineDagEditor, {
      props: { modelValue: badPortDag, operatorVersions: VERSIONS },
      global: { plugins: [ElementPlus] }
    });
    await w2.find("[data-testid='dag-save-btn']").trigger("click");
    await flushPromises();
    expect(w2.emitted("save")).toBeFalsy();
    expect(w2.text()).toContain("端口类型不匹配");
  });
});
