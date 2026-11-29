import { describe, expect, it, vi } from "vitest";
import { flushPromises, mount } from "@vue/test-utils";
import CameraConfig from "../config.vue";

const createRuleMock = vi.fn().mockResolvedValue({ code: 0, data: { id: "rule-new" } });

vi.mock("vue-router", () => ({
  useRoute: () => ({ params: { id: "cam-1" } }),
  useRouter: () => ({ push: vi.fn() })
}));

vi.mock("vue-i18n", () => ({
  useI18n: () => ({ t: (k: string) => k, locale: { value: "zh" } })
}));

vi.mock("@/api/aegis", () => ({
  getCamera: vi.fn().mockResolvedValue({
    data: { id: "cam-1", name: "Press Cam 01", workstation_code: "WS-01" }
  }),
  listROIs: vi.fn().mockResolvedValue({
    data: [{ id: "roi-1", camera_id: "cam-1", name: "Hazard Zone", roi_type: "polygon", points: [], enabled: true }]
  }),
  listRules: vi.fn().mockResolvedValue({
    data: [
      {
        id: "r1",
        camera_id: "cam-1",
        roi_id: "roi-1",
        behavior_template_id: "tpl-1",
        pipeline_node_id: "helmet_cls",
        operator_version_id: "ver-1",
        name: "No Helmet",
        rule_mode: "anomaly_detect",
        params: { labels: ["no_helmet"], min_confidence: 0.55 },
        node_params_override: {},
        record_video: false,
        video_pre_seconds: 5,
        video_post_seconds: 5,
        enabled: true
      }
    ]
  }),
  listAllOperatorVersions: vi.fn().mockResolvedValue({
    data: [
      {
        id: "ver-1",
        operator_id: "op-1",
        operator_key: "helmet_cls",
        operator_name: "安全帽佩戴识别",
        role: "task_ai",
        version: "1.0.0",
        supported_labels: ["no_helmet", "smoking", "fall"],
        params_schema: [
          {
            key: "conf_threshold",
            label: { "zh-CN": "安全帽置信度", en: "Helmet Conf" },
            type: "number",
            default: 0.55,
            min: 0.1,
            max: 0.99
          }
        ],
        default_params: { conf_threshold: 0.55 },
        status: "active"
      }
    ]
  }),
  listBehaviorTemplates: vi.fn().mockResolvedValue({
    data: [
      {
        id: "tpl-1",
        template_key: "no_helmet",
        name: "未佩戴安全帽检测",
        category: "safety",
        description: "",
        icon: "helmet",
        default_rule_mode: "anomaly_detect",
        dag_template: { nodes: [{ node_id: "helmet_cls", operator_key: "helmet_cls" }], edges: [] },
        alert_node_id: "helmet_cls",
        alert_labels: ["no_helmet"],
        default_rule_params: { min_confidence: 0.55 },
        enabled: true
      }
    ]
  }),
  getCameraPipeline: vi.fn().mockResolvedValue({
    data: {
      camera_id: "cam-1",
      mode: "standard",
      dag_spec: { target_fps: 5, nodes: [], edges: [] },
      required_operator_version_ids: ["ver-1"],
      schedule_mode: "auto",
      config_version: 2,
      enabled: true
    }
  }),
  previewCompilePipeline: vi.fn().mockResolvedValue({
    data: {
      dag_spec: { target_fps: 5, nodes: [], edges: [] },
      required_operator_version_ids: ["ver-person", "ver-1"],
      shared_base_operators: [
        {
          operator_key: "person_det",
          operator_version_id: "ver-person",
          shared_by_count: 2,
          merged_params: { conf_threshold: 0.4 }
        }
      ],
      estimated_vram_mb: 768
    }
  }),
  saveCameraPipeline: vi.fn().mockResolvedValue({ code: 0, data: { config_version: 3 } }),
  checkNodesCompatibility: vi.fn().mockResolvedValue({ data: [] }),
  deployNodeOperators: vi.fn().mockResolvedValue({ code: 0 }),
  listChannels: vi.fn().mockResolvedValue({ data: [] }),
  listSchedules: vi.fn().mockResolvedValue({ data: [] }),
  createROI: vi.fn().mockResolvedValue({ code: 0 }),
  deleteROI: vi.fn().mockResolvedValue({ code: 0 }),
  createRule: (...args: any[]) => createRuleMock(...args),
  updateRule: vi.fn().mockResolvedValue({ code: 0 }),
  deleteRule: vi.fn().mockResolvedValue({ code: 0 })
}));

describe("CameraConfig Dual-Mode & Operator Rules", () => {
  it("shows shared base operator deduplication banner and submits operator_version_id + labels", async () => {
    const wrapper = mount(CameraConfig, {
      global: {
        stubs: {
          WhepPlayer: true,
          RoiEditor: true,
          PipelineDagEditor: true,
          OperatorParamsForm: { template: "<div data-test='op-params-form' />" },
          "el-alert": { props: ["title"], template: "<div v-bind='$attrs'>{{ title }}<slot /></div>" },
          "el-button": { template: "<button v-bind='$attrs'><slot /></button>" },
          "el-tag": { template: "<span><slot /></span>" },
          "el-input": { template: "<input />" },
          "el-input-number": { template: "<input type='number' />" },
          "el-color-picker": { template: "<input type='color' />" },
          "el-switch": { template: "<input type='checkbox' />" },
          "el-radio-group": { template: "<div><slot /></div>" },
          "el-radio-button": { template: "<button><slot /></button>" },
          "el-radio": { template: "<label><slot /></label>" },
          "el-checkbox-group": { template: "<div><slot /></div>" },
          "el-checkbox": { template: "<label><slot /></label>" },
          "el-table": { props: ["data"], template: "<div><slot /></div>" },
          "el-table-column": { template: "<div />" },
          "el-pagination": { template: "<div />" },
          "el-drawer": { props: ["modelValue"], template: "<div v-if='modelValue'><slot /></div>" },
          "el-dialog": { props: ["modelValue"], template: "<div v-if='modelValue'><slot /><slot name='footer' /></div>" },
          "el-form": { template: "<form><slot /></form>" },
          "el-form-item": { template: "<div><slot /></div>" },
          "el-select": {
            props: ["modelValue", "multiple", "allowCreate"],
            template: "<select v-bind='$attrs'><slot /></select>"
          },
          "el-option": {
            props: ["label", "value"],
            template: "<option :value='value'>{{ label }}</option>"
          }
        },
        directives: { loading: () => {} }
      }
    });

    await flushPromises();
    // Shared base operator deduplication banner appears when preview reports shared base ops
    expect(wrapper.find("[data-testid='shared-base-banner']").exists()).toBe(true);
    expect(wrapper.text()).toContain("person_det");

    const vm = wrapper.vm as any;
    vm.openCreateRule();
    await flushPromises();

    // Operator version's supported_labels & dynamic OperatorParamsForm are rendered
    expect(vm.selectedVersionLabels).toEqual(["no_helmet", "smoking", "fall"]);
    expect(wrapper.find("[data-test='op-params-form']").exists()).toBe(true);

    vm.ruleForm.name = "Smoking & Custom";
    vm.ruleForm.labels = ["smoking", "custom_behavior", "smoking"];
    await vm.saveRule();
    await flushPromises();

    expect(createRuleMock).toHaveBeenCalledWith(
      "cam-1",
      expect.objectContaining({
        roi_id: "roi-1",
        operator_version_id: "ver-1",
        params: expect.objectContaining({
          labels: ["smoking", "custom_behavior"]
        })
      })
    );
  });
});
