import { describe, it, expect, vi, beforeEach } from "vitest";
import { mount, flushPromises } from "@vue/test-utils";
import SystemLogsView from "../index.vue";

const createOpsSessionMock = vi.fn();
const getLogPolicyMock = vi.fn();
const updateLogPolicyMock = vi.fn();

vi.mock("@/api/aegis", () => ({
  createOpsSession: () => createOpsSessionMock(),
  getLogPolicy: () => getLogPolicyMock(),
  updateLogPolicy: (payload: any) => updateLogPolicyMock(payload)
}));

vi.mock("vue-i18n", () => ({
  useI18n: () => ({ t: (k: string) => k })
}));

vi.mock("element-plus", () => ({
  ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() }
}));

describe("SystemLogsView (VictoriaLogs vmui + Policy Dialog)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    createOpsSessionMock.mockResolvedValue({
      code: 0,
      data: { expires_at: "2026-12-05T15:00:00Z" }
    });
    getLogPolicyMock.mockResolvedValue({
      code: 0,
      data: {
        updater_connected: true,
        policy: {
          retention_period_days: 30,
          max_disk_gb: 10,
          future_retention_days: 2,
          memory_allowed_percent: 30,
          max_query_duration_sec: 30,
          max_concurrent_queries: 4,
          logger_level: "INFO"
        }
      }
    });
    updateLogPolicyMock.mockResolvedValue({
      code: 0,
      data: {
        updater_connected: true,
        policy: {
          retention_period_days: 60,
          max_disk_gb: 20,
          future_retention_days: 3,
          memory_allowed_percent: 35,
          max_query_duration_sec: 45,
          max_concurrent_queries: 6,
          logger_level: "WARN"
        }
      }
    });
  });

  it("initializes ops session and renders embedded VictoriaLogs vmui iframe", async () => {
    const wrapper = mount(SystemLogsView, {
      global: {
        directives: { loading: () => {} },
        stubs: {
          "el-card": { template: "<div><slot /></div>" },
          "el-tag": { template: "<span><slot /></span>" },
          "el-button": {
            props: ["disabled", "loading"],
            emits: ["click"],
            template: "<button @click=\"$emit('click')\"><slot /></button>"
          },
          "el-alert": { template: "<div class='alert'><slot /></div>" },
          "el-dialog": {
            props: ["modelValue"],
            template: "<div v-if='modelValue' class='policy-dialog'><slot /><slot name='footer' /></div>"
          },
          "el-form": { template: "<form><slot /></form>" },
          "el-form-item": { template: "<div><slot /></div>" },
          "el-input-number": {
            props: ["modelValue"],
            emits: ["update:modelValue"],
            template: "<input />"
          },
          "el-select": {
            props: ["modelValue"],
            emits: ["update:modelValue"],
            template: "<select><slot /></select>"
          },
          "el-option": { template: "<option />" }
        }
      }
    });

    await flushPromises();
    expect(createOpsSessionMock).toHaveBeenCalledTimes(1);
    expect(getLogPolicyMock).toHaveBeenCalledTimes(1);

    const iframe = wrapper.find("iframe");
    expect(iframe.exists()).toBe(true);
    expect(iframe.attributes("src")).toContain("/ops-logs/select/vmui/");
  });
});
