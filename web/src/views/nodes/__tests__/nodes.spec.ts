import { describe, it, expect, vi, beforeEach } from "vitest";
import { mount, flushPromises } from "@vue/test-utils";
import ElementPlus from "element-plus";

const zhDict: Record<string, string> = {
  "aegis.enums.nodeStatus.online": "在线",
  "aegis.enums.runtimeStatus.ready": "就绪",
  "aegis.enums.runtimeStatus.offline": "离线",
  "aegis.enums.accelerator.cuda": "NVIDIA CUDA",
  "aegis.enums.deployState.loaded": "已就绪",
  "aegis.enums.pipelineState.running": "运行中",
  "aegis.enums.pipelineState.waiting_operators": "等待部署算子",
  "aegis.nodes.autoDeploy": "自动按需部署算子",
  "aegis.nodes.viewOperators": "管理已加载算子",
  "aegis.nodes.unloadOperator": "卸载"
};

vi.mock("vue-i18n", () => ({
  useI18n: () => ({
    t: (k: string) => zhDict[k] ?? k,
    locale: { value: "zh" }
  })
}));

const apiMocks = vi.hoisted(() => ({
  listNodes: vi.fn(),
  updateNodeStatus: vi.fn(),
  deleteNode: vi.fn(),
  patchNode: vi.fn(),
  listNodeOperators: vi.fn(),
  deployNodeOperators: vi.fn(),
  unloadNodeOperator: vi.fn(),
  listAllOperatorVersions: vi.fn(),
  listTasks: vi.fn(),
  rescheduleTask: vi.fn(),
  listCameras: vi.fn()
}));

vi.mock("@/api/aegis", () => apiMocks);

import NodesView from "../index.vue";

describe("Nodes & Single-Camera Pipeline Tasks View", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    apiMocks.listNodes.mockResolvedValue({
      code: 0,
      data: [
        {
          node_id: "gpu-node-01",
          hostname: "edge-gpu-01",
          ip_addr: "10.0.0.11",
          arch: "amd64",
          accelerator: "cuda",
          gpu_model: "NVIDIA L4",
          cuda_version: "12.4",
          runtime_api_version: "1.0",
          runtime_status: "ready",
          vram_total_mb: 24576,
          vram_used_mb: 4096,
          vram_free_mb: 20480,
          vram_reserved_mb: 512,
          max_video_streams: 16,
          running_streams: 3,
          auto_deploy_operators: false,
          status: "online",
          meta: { cpu_pct: 32, mem_pct: 48 },
          loaded_operator_count: 2
        }
      ]
    });
    apiMocks.listNodeOperators.mockResolvedValue({
      code: 0,
      data: [
        {
          id: "dep-1",
          node_id: "gpu-node-01",
          operator_version_id: "ver-person",
          desired_state: "loaded",
          actual_state: "loaded",
          deploy_source: "manual",
          ref_count: 2,
          actual_vram_mb: 512,
          error_message: "",
          operator_key: "person_det",
          operator_name: "基础人员检测",
          operator_role: "base_ai",
          operator_version: "1.0.0",
          using_cameras: ["入口摄像头A", "车间2号机位"]
        }
      ]
    });
    apiMocks.listAllOperatorVersions.mockResolvedValue({ code: 0, data: [] });
    apiMocks.listCameras.mockResolvedValue({
      code: 0,
      data: [{ id: "cam-1", name: "入口摄像头A" }]
    });
    apiMocks.listTasks.mockResolvedValue({
      code: 0,
      data: [
        {
          id: "task-1",
          camera_id: "cam-1",
          camera_name: "入口摄像头A",
          pipeline_id: "pipe-1",
          assigned_node_id: "gpu-node-01",
          desired_state: "running",
          actual_state: "waiting_operators",
          config_version: 3,
          error_message: "missing operator helmet_cls",
          dag_spec: {
            target_fps: 5,
            nodes: [
              { node_id: "n1", operator_version_id: "v1", operator_key: "person_det", emit_output: false },
              { node_id: "n2", operator_version_id: "v2", operator_key: "helmet_cls", emit_output: true }
            ],
            edges: []
          }
        }
      ]
    });
    apiMocks.patchNode.mockResolvedValue({ code: 0, data: {} });
  });

  it("renders node hardware profile, VRAM ledger, stream load, and toggles auto_deploy_operators", async () => {
    const wrapper = mount(NodesView, {
      global: { plugins: [ElementPlus] }
    });
    await flushPromises();

    const text = wrapper.text();
    expect(text).toContain("edge-gpu-01");
    expect(text).toContain("NVIDIA L4");
    expect(text).toContain("3 / 16");
    expect(text).toContain("4096");
    expect(text).toContain("v1.0");
    expect(text).toContain("32%");
    expect(text).toContain("48%");
    const rtBadge = wrapper.find("[data-testid='runtime-status-gpu-node-01']");
    expect(rtBadge.exists()).toBe(true);
    expect(rtBadge.text()).toContain("就绪");

    const sw = wrapper.findComponent({ name: "ElSwitch" });
    expect(sw.exists()).toBe(true);
    await sw.vm.$emit("change", true);
    await flushPromises();
    expect(apiMocks.patchNode).toHaveBeenCalledWith("gpu-node-01", {
      auto_deploy_operators: true
    });
  });

  it("opens loaded operators drawer and disables unload when ref_count > 0", async () => {
    const wrapper = mount(NodesView, {
      global: { plugins: [ElementPlus] }
    });
    await flushPromises();

    const btn = wrapper.find("[data-testid='manage-ops-gpu-node-01']");
    expect(btn.exists()).toBe(true);
    await btn.trigger("click");
    await flushPromises();

    expect(apiMocks.listNodeOperators).toHaveBeenCalledWith("gpu-node-01");
    const unloadBtn = wrapper.find("[data-testid='unload-ver-person']");
    expect(unloadBtn.exists()).toBe(true);
    expect(unloadBtn.attributes("disabled")).toBeDefined();
  });
});
