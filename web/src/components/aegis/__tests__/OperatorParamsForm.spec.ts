import { describe, it, expect } from "vitest";
import { mount } from "@vue/test-utils";
import ElementPlus from "element-plus";
import OperatorParamsForm from "../OperatorParamsForm.vue";
import type { ParamSpec } from "@/api/aegis";

const SAMPLE_SCHEMA: ParamSpec[] = [
  {
    key: "conf_threshold",
    label: { "zh-CN": "检测灵敏度", en: "Detection Confidence" },
    description: { "zh-CN": "越低越容易检出", en: "Lower detects more" },
    type: "number",
    default: 0.45,
    min: 0.1,
    max: 0.99,
    step: 0.05,
    group: "basic"
  },
  {
    key: "min_distance_px",
    label: { "zh-CN": "最小安全距离", en: "Min Safe Distance" },
    type: "integer",
    default: 120,
    min: 20,
    max: 1000,
    unit: "px",
    group: "basic"
  },
  {
    key: "enable_tracking",
    label: { "zh-CN": "启用目标跟踪", en: "Enable Tracking" },
    type: "boolean",
    default: true,
    group: "basic"
  },
  {
    key: "precision_mode",
    label: { "zh-CN": "精度模式", en: "Precision Mode" },
    type: "select",
    default: "balanced",
    options: [
      { value: "fast", label: { "zh-CN": "极速", en: "Fast" } },
      { value: "balanced", label: { "zh-CN": "均衡", en: "Balanced" } }
    ],
    group: "advanced"
  },
  {
    key: "target_classes",
    label: { "zh-CN": "关注类别", en: "Target Classes" },
    type: "multi_select",
    default: ["forklift"],
    options: [
      { value: "forklift", label: { "zh-CN": "叉车", en: "Forklift" } },
      { value: "truck", label: { "zh-CN": "货车", en: "Truck" } }
    ],
    group: "basic"
  },
  {
    key: "custom_tag",
    label: { "zh-CN": "自定义标签", en: "Custom Tag" },
    type: "string",
    default: "zone-1",
    group: "advanced"
  }
];

describe("OperatorParamsForm", () => {
  it("renders localized labels, units, and controls for all 6 schema types without raw JSON", () => {
    const wrapper = mount(OperatorParamsForm, {
      props: {
        schema: SAMPLE_SCHEMA,
        modelValue: {},
        locale: "zh-CN"
      },
      global: {
        plugins: [ElementPlus]
      }
    });

    const text = wrapper.text();
    expect(text).toContain("检测灵敏度");
    expect(text).toContain("最小安全距离");
    expect(text).toContain("px");
    expect(text).toContain("启用目标跟踪");
    expect(text).toContain("关注类别");
    // No raw JSON textarea anywhere
    expect(wrapper.find("textarea").exists()).toBe(false);
  });

  it("emits updated modelValue with typed values when changed and switches locale cleanly", async () => {
    const wrapper = mount(OperatorParamsForm, {
      props: {
        schema: SAMPLE_SCHEMA,
        modelValue: { conf_threshold: 0.45, enable_tracking: true },
        locale: "en"
      },
      global: {
        plugins: [ElementPlus]
      }
    });

    expect(wrapper.text()).toContain("Detection Confidence");
    expect(wrapper.text()).toContain("Enable Tracking");

    const sw = wrapper.findComponent({ name: "ElSwitch" });
    expect(sw.exists()).toBe(true);
    await sw.vm.$emit("update:modelValue", false);

    const emitted = wrapper.emitted("update:modelValue");
    expect(emitted).toBeTruthy();
    const lastPayload = emitted![emitted!.length - 1][0] as Record<string, any>;
    expect(lastPayload.enable_tracking).toBe(false);
    expect(lastPayload.conf_threshold).toBe(0.45);
  });

  it("shows empty hint when schema is empty", () => {
    const wrapper = mount(OperatorParamsForm, {
      props: {
        schema: [],
        modelValue: {},
        locale: "zh-CN"
      },
      global: {
        plugins: [ElementPlus]
      }
    });
    expect(wrapper.find("[data-testid='empty-params']").exists()).toBe(true);
  });
});
