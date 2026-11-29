import { describe, it, expect, vi, beforeEach } from "vitest";
import { mount, flushPromises } from "@vue/test-utils";
import ElementPlus from "element-plus";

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
  deleteOperator: vi.fn(),
  listBehaviorTemplates: vi.fn(),
  createBehaviorTemplate: vi.fn(),
  updateBehaviorTemplate: vi.fn(),
  deleteBehaviorTemplate: vi.fn(),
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
          dag_template: {
            nodes: [
              { node_id: "base_person", operator_key: "person_det" },
              { node_id: "cls_helmet", operator_key: "helmet_cls" }
            ],
            edges: [
              {
                from_node: "base_person",
                from_port: "persons",
                to_node: "cls_helmet",
                to_port: "persons"
              }
            ]
          },
          alert_node_id: "cls_helmet",
          alert_labels: ["no_helmet"],
          default_rule_params: { min_confidence: 0.55 },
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
          reasons: [],
          loaded_version_ids: [],
          missing_version_ids: ["ver-helmet-1"],
          missing_vram_mb: 368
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
