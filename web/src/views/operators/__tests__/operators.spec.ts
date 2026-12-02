import { describe, it, expect, vi, beforeEach } from "vitest";
import { mount, flushPromises } from "@vue/test-utils";
import ElementPlus from "element-plus";

if (typeof globalThis.ResizeObserver === "undefined") {
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as any;
}
if (typeof SVGElement !== "undefined" && !(SVGElement.prototype as any).getBBox) {
  (SVGElement.prototype as any).getBBox = () => ({ x: 0, y: 0, width: 100, height: 40 });
}

const zhDict: Record<string, string> = {
  "aegis.enums.operatorRole.base_ai": "基础算法",
  "aegis.enums.operatorRole.task_ai": "专项识别",
  "aegis.enums.operatorRole.logic": "逻辑融合",
  "aegis.labels.person": "人员",
  "aegis.labels.helmet": "佩戴安全帽",
  "aegis.labels.no_helmet": "未佩戴安全帽"
};

vi.mock("vue-i18n", () => ({
  useI18n: () => ({
    t: (k: string) => zhDict[k] ?? k,
    locale: { value: "zh" }
  })
}));

const apiMocks = vi.hoisted(() => ({
  listOperators: vi.fn(),
  listOperatorVersions: vi.fn(),
  uploadOperatorPackage: vi.fn(),
  updateOperatorVersion: vi.fn(),
  deleteOperatorVersion: vi.fn(),
  getOperatorVersionRolloutPreview: vi.fn(),
  rolloutOperatorVersion: vi.fn(),
  deleteOperator: vi.fn(),
  listBehaviorTemplates: vi.fn(),
  createBehaviorTemplate: vi.fn(),
  updateBehaviorTemplate: vi.fn(),
  deleteBehaviorTemplate: vi.fn(),
  syncBehaviorTemplate: vi.fn(),
  checkNodesCompatibility: vi.fn(),
  deployNodeOperators: vi.fn()
}));

vi.mock("@/api/aegis", () => apiMocks);

import OperatorsView from "../index.vue";

describe("Operators & Behavior Templates View", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    apiMocks.listOperators.mockResolvedValue({
      code: 0,
      data: [
        {
          id: "op-person",
          operator_key: "person_det",
          name: "基础人员检测",
          role: "base_ai",
          category: "general",
          description: "共享人员基础检测算子",
          supported_labels: ["person"],
          io_spec: {},
          depends_on: [],
          created_at: "2026-11-29T00:00:00Z"
        },
        {
          id: "op-helmet",
          operator_key: "helmet_cls",
          name: "安全帽佩戴识别",
          role: "task_ai",
          category: "safety",
          description: "基于人员框识别是否佩戴安全帽",
          supported_labels: ["helmet", "no_helmet"],
          io_spec: {},
          depends_on: [{ operator_key: "person_det", min_version: "1.0.0" }],
          created_at: "2026-11-29T00:00:00Z"
        }
      ]
    });
    apiMocks.listBehaviorTemplates.mockResolvedValue({
      code: 0,
      data: [
        {
          id: "tpl-1",
          template_key: "no_helmet",
          name: "未佩戴安全帽检测",
          category: "safety",
          description: "自动串联 person_det -> helmet_cls",
          icon: "helmet",
          default_rule_mode: "anomaly_detect",
          dag_blueprint: {
            nodes: [
              { alias: "base_person", operator_key: "person_det", emit_output: false },
              { alias: "cls_helmet", operator_key: "helmet_cls", emit_output: true }
            ],
            edges: [
              {
                from: "base_person",
                from_port: "persons",
                to: "cls_helmet",
                to_port: "persons"
              }
            ]
          },
          output_labels: ["no_helmet"],
          enabled: true,
          created_at: "2026-11-29T00:00:00Z"
        }
      ]
    });
    apiMocks.listOperatorVersions.mockResolvedValue({
      code: 0,
      data: [
        {
          id: "ver-helmet-1",
          operator_id: "op-helmet",
          version: "1.0.0",
          arch: "amd64",
          accelerator: "cuda",
          runtime_api_version: "1",
          artifact_object_key: "operators/helmet_cls/1.0.0/pkg.aegisop.tar.gz",
          artifact_sha256: "abc123",
          artifact_size_bytes: 1024,
          manifest_json: {},
          params_schema: [],
          default_params: { conf_threshold: 0.55 },
          base_vram_mb: 320,
          per_stream_vram_mb: 24,
          status: "active",
          loaded_nodes: 1,
          stats_30d: {
            total_alarms: 10,
            confirmed_count: 8,
            false_positive_count: 2,
            false_positive_rate: 20
          },
          created_at: "2026-11-29T00:00:00Z"
        }
      ]
    });
    apiMocks.checkNodesCompatibility.mockResolvedValue({
      code: 0,
      data: [
        {
          node_id: "gpu-node-01",
          hostname: "edge-01",
          status: "online",
          arch: "amd64",
          accelerator: "cuda",
          gpu_model: "NVIDIA L4",
          vram_total_mb: 24576,
          vram_used_mb: 2048,
          vram_free_mb: 22528,
          vram_reserved_mb: 0,
          auto_deploy_operators: false,
          compatible: true,
          reason: "",
          loaded_version_ids: [],
          missing_operator_ids: ["ver-helmet-1"],
          estimated_add_vram_mb: 368
        }
      ]
    });
    apiMocks.deployNodeOperators.mockResolvedValue({ code: 0, data: [] });
  });

  it("renders operators with role tags, base dependencies, and readable Chinese labels", async () => {
    const wrapper = mount(OperatorsView, {
      global: { plugins: [ElementPlus] }
    });
    await flushPromises();

    const txt = wrapper.text();
    expect(txt).toContain("基础人员检测");
    expect(txt).toContain("安全帽佩戴识别");
    expect(txt).toContain("基础算法");
    expect(txt).toContain("专项识别");
    expect(txt).toContain("person_det");
    expect(txt).toContain("未佩戴安全帽");
  });

  it("filters operators by role chip and displays behavior templates tab", async () => {
    const wrapper = mount(OperatorsView, {
      global: { plugins: [ElementPlus] }
    });
    await flushPromises();

    const baseBtn = wrapper.find("[data-testid='role-filter-base_ai']");
    expect(baseBtn.exists()).toBe(true);
    await baseBtn.trigger("click");
    await flushPromises();

    expect(wrapper.text()).toContain("基础人员检测");
    expect(wrapper.text()).not.toContain("安全帽佩戴识别");
  });
});


describe("Behavior Template Visual Flow Builder", () => {
  it("builds dag_blueprint visually without raw JSON textarea and auto-wires compatible ports", async () => {
    apiMocks.listOperators.mockResolvedValue({
      code: 0,
      data: [
        {
          id: "op-person",
          operator_key: "person_det",
          name: "基础人员检测",
          role: "base_ai",
          category: "general",
          description: "",
          supported_labels: ["person"],
          io_spec: {
            inputs: [{ name: "frame", type: "image" }],
            outputs: [{ name: "detections", type: "detections", labels: ["person"] }]
          },
          depends_on: [],
          created_at: ""
        },
        {
          id: "op-helmet",
          operator_key: "helmet_cls",
          name: "安全帽佩戴识别",
          role: "task_ai",
          category: "safety",
          description: "",
          supported_labels: ["helmet", "no_helmet"],
          io_spec: {
            inputs: [
              { name: "frame", type: "image" },
              { name: "persons", type: "detections" }
            ],
            outputs: [{ name: "detections", type: "detections", labels: ["no_helmet"] }]
          },
          depends_on: [{ operator_key: "person_det" }],
          created_at: ""
        }
      ]
    });
    apiMocks.listBehaviorTemplates.mockResolvedValue({ code: 0, data: [] });
    apiMocks.createBehaviorTemplate.mockResolvedValue({ code: 0, data: { id: "tpl-new" } });

    const wrapper = mount(OperatorsView, {
      global: { plugins: [ElementPlus] }
    });
    await flushPromises();

    const vm = wrapper.vm as any;
    vm.openCreateTemplate();
    await flushPromises();

    // Must NOT render any raw JSON textarea for dag_blueprint
    expect(wrapper.find("[data-testid='tpl-visual-builder']").exists()).toBe(true);
    expect(wrapper.find("textarea").exists()).toBe(false);

    // Add two operator nodes visually and submit
    vm.tplForm.template_key = "helmet_check";
    vm.tplForm.name = "安全帽合规检查";
    vm.addTemplateNode("person_det");
    vm.addTemplateNode("helmet_cls");
    await flushPromises();

    // Auto-wired edge from person_det -> helmet_cls using compatible ports
    expect(vm.tplForm.nodes).toHaveLength(2);
    expect(vm.tplForm.edges).toHaveLength(1);
    expect(vm.tplForm.edges[0]).toMatchObject({
      from_port: "detections",
      to_port: "persons"
    });

    await vm.saveTemplate();
    await flushPromises();
    expect(apiMocks.createBehaviorTemplate).toHaveBeenCalledWith(
      expect.objectContaining({
        template_key: "helmet_check",
        name: "安全帽合规检查",
        dag_blueprint: expect.objectContaining({
          nodes: expect.arrayContaining([
            expect.objectContaining({ operator_key: "person_det", emit_output: false }),
            expect.objectContaining({ operator_key: "helmet_cls", emit_output: true })
          ]),
          edges: [
            expect.objectContaining({
              from_port: "detections",
              to_port: "persons"
            })
          ]
        })
      })
    );
  });
});
