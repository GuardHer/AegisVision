# AegisVision 单常驻算子 Runtime 与单摄像头 DAG 管道全栈设计方案（定稿）

> **状态**：已对齐核心决策，待最终确认后直接进入编码实施
> **改造原则**：当前处于开发阶段，**直接替换旧的 `runtime_key` / 多独立 Runtime / 摄像头×算法拆任务方案，不保留双轨兼容包袱**，保持代码库、数据库与协议干净纯粹。
> **已敲定关键决策**：
> - **算子部署策略（C）**：默认管理员手动部署到指定节点；每个节点提供独立开关 `auto_deploy_operators`（开启后，调度器在派发摄像头管道时可自动下发该节点缺失的算子包并热加载）。
> - **SOP 规则归属（方式 A）**：平台侧 `aegis-ingest`（`internal/rules`）继续负责线性 SOP 状态机、布防排班、离岗停表、冷却去重、告警存证与合规统计；Runtime 逻辑算子负责帧级/跨模型视觉与空间融合。
> - **前端高级编排画布**：采用 **`@vue-flow/core`**（纯本地 npm 打包，零外网 CDN）。
> - **算子参数动态化**：每个算子包通过 `params_schema` 自描述支持哪些参数，前端自动渲染友好表单（零手写 JSON），支持每个摄像头、每个节点独立调参。
> - **基础算法体系**：明确区分**基础算法 / 专项识别 / 逻辑融合**三层算子，并在实施中同步交付开箱即用的基础算子包、打包校验工具与预置行为模板。

---

## 1. 总体架构与核心原则

### 1.1 系统拓扑

```mermaid
flowchart LR
    subgraph Platform["平台控制与数据面 (纯 Go 无 CGO)"]
        WEB["Web 前端 (Vue Pure Admin + @vue-flow/core)"]
        API["aegis-api (REST)"]
        SCH["aegis-scheduler (两阶段协调器)"]
        ING["aegis-ingest (接入 + 规则/SOP 引擎)"]
        DSP["aegis-dispatcher (通知与异步录像)"]
        PG[("PostgreSQL")]
        S3[("MinIO / S3 算子包 + 证据")]
        REDIS[("Redis Pub/Sub")]
        MQ[("RabbitMQ")]
    end

    subgraph EdgeNode["计算节点 (1 Agent + 1 常驻统一 Runtime)"]
        AGENT["aegis-agent (Go: 下载/校验/缓存/守护/断网缓冲)"]
        CACHE[("本地算子缓存目录")]
        subgraph RT["Unified Operator Runtime (统一 CUDA/推理环境)"]
            SP["Stream Pool (每路摄像头 1 次解码)"]
            OP["Operator Pool (全机共享模型权重 + 引用计数)"]
            DAG["Camera DAG Runners (按 camera_id 隔离 + 不断流热更新)"]
        end
    end

    MTX["MediaMTX (内部 RTSP / WHEP)"]

    WEB --> API
    API --> PG
    API --> S3
    SCH <--> PG
    SCH -->|"算子部署 / 单摄像头 DAG / 租约"| ING
    ING <-->|"gRPC ControlStream / LiveFrames / BufferedEvents"| AGENT
    AGENT -->|"预签名 URL 下载 + SHA256 校验"| S3
    AGENT --> CACHE
    AGENT <-->|"本机 gRPC (127.0.0.1 / UDS)"| RT
    MTX -->|"授权内部 RTSP (1 路摄像头仅拉 1 次)"| SP
    SP --> DAG
    OP <--> DAG
    ING --> REDIS
    ING --> MQ
    MQ --> DSP
```

### 1.2 架构红线检查（完全符合 `AGENTS.md`）

- **纯 Go 无 CGO**：`aegis-agent` 与平台侧全纯 Go，视频解码与推理全部收敛在本机唯一常驻 Runtime 内。
- **前后端严格分离，离线零 CDN**：`@vue-flow/core` 随 Vite 本地打包，不引入任何外网脚本或字体。
- **低延迟内部 RTSP & 流/队列分离**：实时检测框走内存直发 → Redis Pub/Sub → `aegis-ws`；异常告警走 Agent 本地 SQLite WAL → PostgreSQL + S3 → RabbitMQ；视频证据由 `aegis-dispatcher` 异步录制。

---

## 2. 基础算法体系、算子参数自描述与 DAG 合并复用

### 2.1 三层算子分类（明确“基础算法”定位）

算子在仓库中明确标记角色 `role`，既让平台懂依赖关系，也让用户一眼看懂每个算子是干什么的：

| 算子角色 (`role`) | 中文展示名 | 定位与职责 | 典型算子示例 |
| :--- | :--- | :--- | :--- |
| **`base_ai`** | **基础算法** | 通用底层视觉检测/追踪/姿态模型，作为多个业务行为的**公共前置算子**，同摄像头多行为自动共享、只推理 1 次 | `person_det`（人体检测与追踪）、`vehicle_det`（叉车/车辆检测）、`pose_est`（人体关键点）、`object_base_det`（通用目标基础检测） |
| **`task_ai`** | **专项识别** | 面向具体业务行为的二级分类/检测模型；可声明 `depends_on` 依赖某个基础算法（接收裁剪人框/物框），也可独立直接吃原始帧 | `helmet_cls`（安全帽佩戴识别，依赖 `person_det`）、`smoking_cls`（违规抽烟识别，依赖 `person_det`）、`vest_cls`（反光衣识别，依赖 `person_det`）、`fire_smoke_det`（明火烟雾检测，独立吃原帧） |
| **`logic`** | **逻辑融合** | 纯计算/空间/跨模型融合逻辑算子，消费一个或多个上游输出，输出规范化检测结果供平台规则引擎判定 | `person_vehicle_dist`（人车安全距离判定，依赖 `person_det` + `vehicle_det`）、`ppe_zone_filter`（护具区域过滤）、`hand_tool_interact`（手部与工具交互判定） |

### 2.2 算子包目录规范与自描述参数体系（`.aegisop.tar.gz`）

#### (1) 标准算子包压缩格式与目录树

每个算子版本发布为一个标准 gzip 归档包：`<operator_key>-<version>-<arch>-<accelerator>.aegisop.tar.gz`（例如 `helmet_cls-v1.0.0-amd64-nvidia_cuda.aegisop.tar.gz`）。

解压到节点本地目录 `<cache_dir>/<operator_version_id>/` 后，**根目录**必须严格遵循如下规范（禁止套多余的顶层目录，禁止 `../` 路径穿越或符号链接）：

```text
<operator_version_id>/
├── operator.yaml              # 【必填】算子元信息、硬件约束、端口定义、依赖声明、params_schema
├── op.py                      # 【必填】默认算子入口文件（或由 manifest.entrypoint 指定的相对模块）
├── src/                       # 【可选】拆分的前后处理/追踪/辅助模块（只能通过相对导入或包内导入引用）
│   ├── __init__.py
│   ├── preprocess.py
│   └── postprocess.py
├── weights/                   # 【AI 算子必填，逻辑算子可省略】模型权重与词表文件
│   ├── model.onnx             # 或 model.pt / model.engine / model.rknn（按统一环境约定）
│   └── labels.txt             # 可选：类别映射文件
├── assets/                    # 【可选】校准表、模板图像、默认配置等静态只读资源
├── tests/                     # 【可选，打包时默认排除】本地单元测试，供 aegis-op validate 运行
└── README.md                  # 【可选】算子使用说明与调参建议
```

#### (2) 目录与打包硬性校验规则（`aegis-op validate` 与服务端上传共用同一套规则）

| 校验项 | 硬性要求 | 原因 |
| :--- | :--- | :--- |
| **归档安全** | 仅允许普通文件与目录；严禁绝对路径、`".."` 路径穿越、软/硬链接；单包解压上限默认 `2 GB`（可配置） | 防止恶意或错误打包覆盖宿主机文件 |
| **根目录结构** | `operator.yaml` 必须直接位于压缩包根目录；`entrypoint`（如 `op:HelmetClassifier` 或 `src.detector:PersonDetector`）指向的 `.py` 文件必须存在 | 统一加载路径，服务端与节点解析一致 |
| **权限与只读约定** | 算子运行时**严禁向自身包目录写入任何文件**；如需本地缓存（如首次 ONNX 转 TRT Engine 缓存），只能写入 Runtime 传入的 `work_dir` | 保证包目录 SHA-256 不可变，多版本互不污染 |
| **文件相对路径** | 代码里读取权重必须基于 `load(ctx: OperatorLoadContext)` 传入的 `ctx.package_dir / "weights/model.onnx"`，禁止写死相对当前工作目录路径 | 防止多算子共存时 `cwd` 冲突 |
| **禁止自带第三方库** | 不允许打包 `.so`/wheel 覆盖基础镜像核心库（CUDA / PyTorch / ORT / OpenCV 均由统一常驻 Runtime 基础环境提供） | 保证全节点环境一致、可控、体积精简 |
| **`params_schema` 合法性** | `key` 唯一且匹配 `^[a-z][a-z0-9_]{1,48}$`；`default` 必须符合 `type` 与 `min`/`max`/`options` 范围；基础算子须声明 `merge_strategy` | 保证前端自动渲染表单不报错、DAG 合并确定性 |
| **端口与依赖合法性** | `io_spec.inputs` / `outputs` 端口名唯一，类型仅限标准集合：`image`、`detections`、`keypoints`、`regions`、`attributes`、`metrics`；`depends_on` 不可自依赖 | 保证前端画布连线校验与 Runtime 执行校验完全一致 |

#### (3) `operator.yaml` 全字段规范

**核心原则**：每个算子用到不同摄像头上时参数可以不同；**有哪些参数、默认值、范围、中文名称、合并方式，全部由 `operator.yaml` 声明**，平台与前端零硬编码。

#### 标准 `operator.yaml` 示例（基础算法 vs 专项识别）

```yaml
schema_version: "1.0"
operator_key: "person_det"
version: "v1.0.0"
role: "base_ai"                     # base_ai | task_ai | logic
name: "人体检测基础算法"
description: "识别画面中的人员位置并输出跟踪编号，供安全帽、抽烟、离岗、人数统计等行为共用"
arch: "amd64"                       # amd64 | arm64 | any
accelerator: "nvidia_cuda"          # nvidia_cuda | cpu | ascend_npu | rknn | any
runtime_api_version: "1.0"
entrypoint: "op:PersonDetector"
resources:
  base_vram_mb: 380                 # 节点加载 1 份权重的固定显存 (MB)
  per_stream_vram_mb: 24            # 每增加 1 路摄像头的增量显存 (MB)
  base_ram_mb: 256
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["person"]
params_schema:
  - key: "conf_threshold"
    label: "检测灵敏度（置信度阈值）"
    label_en: "Confidence Threshold"
    description: "数值越低越灵敏（不易漏检），数值越高越严格（减少误报）"
    type: "number"                  # number | integer | boolean | string | select | multi_select
    default: 0.45
    min: 0.1
    max: 0.95
    step: 0.05
    merge_strategy: "min"           # 多行为共享该基础算子时：取最宽松阈值 min(...)
  - key: "min_box_height_px"
    label: "最小人体像素高度"
    label_en: "Min Person Height (px)"
    description: "忽略画面远处过小的人体目标"
    type: "integer"
    default: 40
    min: 10
    max: 400
    step: 5
    unit: "px"
    merge_strategy: "min"
  - key: "enable_tracker"
    label: "启用目标跟踪（Track ID）"
    label_en: "Enable Object Tracking"
    type: "boolean"
    default: true
    merge_strategy: "or"            # 任一下游需要跟踪即开启
  - key: "target_fps"
    label: "分析帧率"
    label_en: "Target FPS"
    type: "integer"
    default: 5
    min: 1
    max: 25
    unit: "FPS"
    merge_strategy: "max"           # 多行为共享时取较高帧率，低频分支独立节流
```

再看一个下游专项识别算子 `helmet_cls` 的 `operator.yaml` 片段（声明前置依赖 `depends_on` 和自有参数）：

```yaml
operator_key: "helmet_cls"
version: "v1.0.0"
role: "task_ai"
name: "安全帽佩戴识别"
depends_on:
  - operator_key: "person_det"
    from_port: "detections"
    to_port: "persons"
    filter_labels: ["person"]
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
    - name: "persons"
      type: "detections"
      filter_labels: ["person"]
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["helmet", "no_helmet"]
params_schema:
  - key: "conf_threshold"
    label: "未戴安全帽置信度"
    label_en: "No-Helmet Confidence"
    type: "number"
    default: 0.55
    min: 0.1
    max: 0.95
    step: 0.05
  - key: "head_crop_ratio"
    label: "头部裁剪区域比例"
    label_en: "Head Crop Ratio"
    description: "从人体框顶部向下裁剪的比例，用于精准定位头部"
    type: "number"
    default: 0.35
    min: 0.2
    max: 0.6
    step: 0.05
```

### 2.3 同摄像头多行为共享基础算法的 DAG 自动编译规则

当 1 号摄像头同时配置了“未佩戴安全帽”（ROI-A，人员阈值 `0.5`，5 FPS）和“违规抽烟”（ROI-B，人员阈值 `0.3`，2 FPS）：

```mermaid
flowchart LR
    SRC["1号摄像头 RTSP 解码 (1次拉流解码, 5 FPS)"] --> P["基础算法: person_det@v1 (合并共享: conf>=0.3, 全图仅推理1次)"]
    P -->|"ROI-A & conf>=0.5"| H["专项识别: helmet_cls@v1 (头部裁剪比例=0.35)"]
    P -->|"ROI-B & conf>=0.3 & 节流2FPS"| S["专项识别: smoking_cls@v1 (抽烟置信度=0.60)"]
    H --> OUT["FrameResult -> aegis-ingest 规则/排班/SOP 引擎"]
    S --> OUT
```

1. **自动依赖补全**：用户只选“未佩戴安全帽”和“违规抽烟”，编译器根据 `depends_on` 自动带出基础算法 `person_det`。
2. **公共节点合并**：两个行为都指向 `person_det@v1`，自动合并成 1 个共享节点 `n_base_person_det`。
3. **按 `merge_strategy` 自动合并共享节点参数**：
   - `min`：如 `conf_threshold` 取 `min(0.5, 0.3) = 0.3`；各下游输入边保留各自严格阈值（`0.5` / `0.3`）与 ROI 做毫秒级过滤；
   - `max`：如 `target_fps` 取 `max(5, 2) = 5`；下游 `smoking_cls` 节点设置 `max_fps = 2` 按帧间隔节流；
   - `or`：如 `enable_tracker` 只要任一分支需要即开启。
4. **单摄像头独立参数隔离**：摄像头 1 的 `helmet_cls` 可以设 `head_crop_ratio = 0.35`，摄像头 2（俯拍角度不同）可以设 `head_crop_ratio = 0.45`，互不干扰；两路摄像头在同节点上依然**共享同一份 `helmet_cls` GPU 模型权重**（`infer(ctx, inputs, node_cfg)` 每次推理传入该摄像头自己的 `node_cfg`）。

### 2.4 预置基础算法与开箱即用算子包（纳入开发交付清单）

为了保证新架构上线即可端到端运行与演示，实施计划中直接交付一套标准算子体系：

1. **算子打包与校验 CLI（`runtime/operator-cli`）**：
   - `aegis-op validate <dir>`：校验 `operator.yaml` 结构、`params_schema` 合法性、端口类型与 Python 入口类签名；
   - `aegis-op pack <dir> -o <name>.aegisop.tar.gz`：打包并生成 SHA-256 摘要，方便研发和 CI 产出标准算子包。
2. **4 个内置开箱即用算子包（支持真实 ONNX/YOLO 推理，同时支持 `mock_mode` 无 GPU 本地完整跑通验证）**：
   - **基础算法 `person_det@v1.0.0`**（`role: base_ai`）：人体检测 + 轻量 IOU Tracker（输出 `person` + `track_id`）；
   - **基础算法 `vehicle_det@v1.0.0`**（`role: base_ai`）：叉车/车辆检测（输出 `forklift`、`vehicle`）；
   - **专项识别 `helmet_cls@v1.0.0`**（`role: task_ai`，依赖 `person_det`）：人框头部裁剪 + 安全帽分类（输出 `helmet`、`no_helmet`）；
   - **专项识别 `smoking_cls@v1.0.0`**（`role: task_ai`，依赖 `person_det`）：人框上半身裁剪 + 抽烟识别（输出 `smoking`）；
   - **逻辑融合 `person_vehicle_dist@v1.0.0`**（`role: logic`，依赖 `person_det` + `vehicle_det`）：计算人与叉车归一化像素/安全距离，过近则输出 `forklift_proximity` 异常框。
3. **预置 Seed 行为模板**：平台初始化自动写入常用行为模板（未佩戴安全帽、违规抽烟、区域人数统计、人员离岗、人车近距预警），新装环境开箱即可用。

---

## 3. 数据库与对象存储设计（Clean-Slate 直接替换）

### 3.1 MinIO / S3 存储目录

```text
s3://<bucket>/
  ├── evidence/                          # 现有报警抓拍图与 MP4 证据（保持不变）
  └── operators/
        └── <operator_key>/<version>/<arch>-<accelerator>/<sha256_12>.aegisop.tar.gz
```

### 3.2 PostgreSQL 表结构（直接替换旧算法与旧任务表）

> [!NOTE]
> 由于仍在开发期不做旧方案兼容，通过一次干净的 `goose` 迁移移除旧的 `algorithms`、`algorithm_versions`、`inference_tasks` 表及 `agent_nodes.runtime_keys` 列，建立新模型；其余业务表（`zones`、`cameras`、`camera_rois`、`arming_schedules`、`alarms`、`alarm_channels`、`alarm_deliveries`、`sop_sessions`、`users`、`audit_logs`、`system_settings`）完整保留。

```mermaid
erDiagram
    operators ||--o{ operator_versions : has
    operator_versions ||--o{ node_operator_deployments : deployed_to
    agent_nodes ||--o{ node_operator_deployments : hosts
    behavior_templates ||--o{ camera_rules : instantiates
    cameras ||--|| camera_pipelines : has_one
    cameras ||--o{ camera_rois : owns
    cameras ||--o{ camera_rules : owns
    camera_rois ||--o{ camera_rules : scopes
    cameras ||--o{ camera_pipeline_tasks : scheduled_as
    agent_nodes ||--o{ camera_pipeline_tasks : runs
```

#### 核心新表设计

1. **`operators`**（算子目录）
   - `id (UUID PK)`、`operator_key (VARCHAR 64 UNIQUE)`、`name (VARCHAR 128)`、`role (VARCHAR 16 CHECK IN ('base_ai','task_ai','logic'))`、`category (VARCHAR 64)`、`description (TEXT)`、`supported_labels (JSONB)`、`io_spec (JSONB)`、`depends_on (JSONB)`、`created_at`、`updated_at`
2. **`operator_versions`**（算子版本包）
   - `id (UUID PK)`、`operator_id (UUID FK)`、`version (VARCHAR 64)`、`arch (VARCHAR 32)`、`accelerator (VARCHAR 32)`、`runtime_api_version (VARCHAR 32)`、`artifact_object_key (TEXT)`、`artifact_sha256 (CHAR 64)`、`artifact_size_bytes (BIGINT)`、`manifest_json (JSONB)`、`params_schema (JSONB)`、`default_params (JSONB)`、`base_vram_mb (INT)`、`per_stream_vram_mb (INT)`、`status ('draft'|'active'|'deprecated')`、`created_at`、`updated_at`
   - 约束：`UNIQUE (operator_id, version, arch, accelerator)`
3. **`behavior_templates`**（业务行为模板，面向普通用户）
   - `id (UUID PK)`、`template_key (VARCHAR 64 UNIQUE)`、`name (VARCHAR 128)`、`description (TEXT)`、`icon (VARCHAR 64)`、`dag_blueprint (JSONB)`、`exposed_params (JSONB)`（指定哪些底层算子参数透出给普通用户调参）、`default_rule_mode (VARCHAR 32)`、`output_labels (JSONB)`、`enabled (BOOLEAN)`、`created_at`、`updated_at`
4. **`agent_nodes`**（扩展硬件画像与自动拉取开关）
   - 保留 `node_id`、`hostname`、`ip_addr`、`status`、`meta`、`last_heartbeat_at`
   - 移除 `runtime_keys`、`max_tasks`、`running_tasks`
   - 新增：`arch`、`accelerator`、`gpu_model`、`cuda_version`、`runtime_api_version`、`runtime_status`、`vram_total_mb`、`vram_free_mb`、`vram_reserved_mb`、`max_video_streams`、`running_streams`、**`auto_deploy_operators (BOOLEAN NOT NULL DEFAULT FALSE)`**
5. **`node_operator_deployments`**（节点算子部署状态与引用计数）
   - `id (UUID PK)`、`node_id (FK)`、`operator_version_id (FK)`、`desired_state ('loaded'|'unloaded')`、`actual_state ('pending'|'downloading'|'loading'|'loaded'|'unloading'|'unloaded'|'failed')`、`deploy_source ('manual'|'auto')`、`ref_count (INT DEFAULT 0)`、`actual_vram_mb (INT DEFAULT 0)`、`error_message (TEXT)`、`updated_at`
   - 约束：`UNIQUE (node_id, operator_version_id)`
6. **`camera_pipelines`**（每路摄像头唯一一份生效 DAG 配置）
   - `camera_id (UUID PK FK)`、`mode ('standard'|'advanced')`、`dag_spec (JSONB)`、`required_operator_version_ids (UUID[])`、`schedule_mode ('auto'|'pinned')`、`pinned_node_id (VARCHAR 128 NULL)`、`config_version (BIGINT DEFAULT 1)`、`enabled (BOOLEAN DEFAULT TRUE)`、`updated_at`
7. **`camera_pipeline_tasks`**（每路摄像头唯一一条调度执行任务）
   - `id (UUID PK)`、`camera_id (UUID FK)`、`assigned_node_id (FK)`、`ingest_instance_id`、`desired_state ('running'|'stopped')`、`actual_state ('pending'|'waiting_operators'|'running'|'reconnecting'|'failed'|'stopped')`、`lease_id`、`lease_expires_at`、`config_version`、`last_frame_at`、`error_message`、`created_at`、`updated_at`
   - 部分唯一索引：`CREATE UNIQUE INDEX uq_active_pipeline_cam ON camera_pipeline_tasks (camera_id) WHERE desired_state = 'running';`
8. **`camera_rules`**（由原 `roi_algorithm_rules` 精简升级）
   - 将 `algorithm_version_id` 替换为 `behavior_template_id (UUID NULL FK)` + `pipeline_node_id (VARCHAR 64)` + `operator_version_id (UUID NULL FK)` + `node_params_override (JSONB)`；
   - 完整保留 `roi_id`、`rule_mode`（`anomaly_detect` / `count_threshold` / `absence_detect` / `sop_sequence`）、`params`、`arming_schedule_id`、`record_video`、`rule_alarm_channels` 关联，无缝复用现有 `aegis-ingest` 规则与 SOP 状态机！
9. **`alarms` & `sop_sessions` 适配**
   - 将 `algorithm_version_id` 替换为 `operator_version_id (UUID NULL FK ON DELETE SET NULL)` + `pipeline_node_id (VARCHAR 64 DEFAULT '')`，保留全部统计分析能力（近 30 日各算子版本误报率对比依然可用）。

---

## 4. 协议与 REST API 设计

### 4.1 `agent.proto`（干净替换，无历史冗余字段）

- **上行 `AgentUpstream`**：
  - `RegisterRequest`：上报 `NodeHardwareProfile`（`arch`、`accelerator`、`gpu_model`、`cuda_version`、`runtime_api_version`、`vram_total_mb`、`vram_free_mb`、`max_video_streams`）与当前本机 `repeated LoadedOperatorStatus`。
  - `Heartbeat`：上报主机监控 `HostMetrics`、本机所有算子最新状态与实际显存/引用计数 `repeated LoadedOperatorStatus`、本机所有摄像头管道运行状态 `repeated RunningPipelineStatus`。
  - `CommandAck`：统一确认算子部署/卸载或管道变更结果。
- **下行 `PlatformDownstream`**：
  - `DeployOperatorCommand`（含预签名 `download_url`、`sha256`、`estimated_vram_mb`）
  - `UnloadOperatorCommand`（含 `operator_version_id`）
  - `UpsertPipelineCommand`（含 `camera_id`、`stream_url`、`PipelineDAGSpec`、`lease_id`、`lease_ttl_seconds`、`config_version`）
  - `RemovePipelineCommand`
  - `RenewLeaseCommand`（按 `camera_id` / `task_id` 续期并刷新内部 RTSP Token）
- **帧与事件上报**：
  - `Detection` 增加 `pipeline_node_id` 与 `operator_version_id`；`DetectionFrame` 不再绑定单个 `algorithm_version_id`，而是代表该摄像头某一帧的聚合推理输出（或 1s 空帧心跳）。

### 4.2 `runtime.proto`（Agent ↔ 本机唯一常驻 Runtime）

```protobuf
service UnifiedOperatorRuntime {
  rpc Health(HealthRequest) returns (RuntimeHealthResponse);
  rpc LoadOperator(LoadOperatorRequest) returns (OperatorReply);
  rpc UnloadOperator(UnloadOperatorRequest) returns (OperatorReply);
  rpc ListOperators(ListOperatorsRequest) returns (ListOperatorsResponse);

  rpc UpsertPipeline(UpsertPipelineRequest) returns (PipelineReply);
  rpc RemovePipeline(RemovePipelineRequest) returns (PipelineReply);
  rpc RenewLease(RenewLeaseRequest) returns (PipelineReply);

  rpc StreamResults(StreamResultsRequest) returns (stream PipelineFrameResult);
}
```

### 4.3 核心 REST API 清单

- **算子仓库**：
  - `GET/POST/PUT/DELETE /api/v1/operators`
  - `POST /api/v1/operators/:id/versions/upload`（上传 `.aegisop.tar.gz`，自动校验 `operator.yaml` & `params_schema` 并存 MinIO）
  - `PATCH /api/v1/operator-versions/:verId`（上架/停用/更新默认参数）
  - `GET/POST/PUT/DELETE /api/v1/behavior-templates`
- **节点与算子部署**：
  - `GET /api/v1/nodes` / `PATCH /api/v1/nodes/:nodeId`（更新节点状态 `online`/`draining` 及 **`auto_deploy_operators` 开关**）
  - `GET /api/v1/nodes/:nodeId/operators`（查节点已加载算子、实际显存、引用摄像头列表）
  - `POST /api/v1/nodes/:nodeId/operators/deploy` / `POST /api/v1/nodes/:nodeId/operators/unload`
  - `GET /api/v1/nodes/compatibility?operator_version_ids=...`（一键查询哪些节点兼容、缺哪些算子、显存够不够）
- **摄像头管道与规则**：
  - `GET /api/v1/cameras/:id/pipeline` / `PUT /api/v1/cameras/:id/pipeline`（保存并递增 `config_version` 触发不断流热更新）
  - `POST /api/v1/cameras/:id/pipeline/compile-preview`（标准模式勾选多行为时实时返回去重合并后的 DAG 拓扑与节省统计）
  - `GET/POST/PUT/DELETE /api/v1/cameras/:id/rules`（标准模式增删行为规则时自动重编摄像头 `camera_pipelines`）

---

## 5. 后端服务与统一常驻 Runtime 内核设计

### 5.1 `aegis-scheduler` 两阶段协调器

1. **算子部署协调器（Operator Deployment Reconciler）**：
   - 核对 `node_operator_deployments` 的期望态与实际态；
   - 准入校验：硬件架构/加速器匹配 + `vram_free_mb - vram_reserved_mb >= base_vram_mb * 1.15`；
   - 通过 S3 签发 10 分钟有效的预签名 URL 下发 `DeployOperatorCommand`；
   - 卸载校验：`ref_count == 0` 才允许下发 `UnloadOperatorCommand`。
2. **摄像头管道协调器（Camera Pipeline Reconciler）**：
   - 按 `camera_id` 规划唯一运行任务；
   - **调度策略（体现决策 1-C）**：
     - 候选节点必须在线、未排水、解码路数未满；
     - 优先匹配**已完整加载所需算子**的节点（命中率 100% 直接秒级下发）；
     - 若无全命中节点，仅在 **`auto_deploy_operators == true`** 且架构/显存达标的节点中挑选缺失算子最少的节点，自动创建 `deploy_source = 'auto'` 的部署记录，将管道标记为 `waiting_operators`，待算子就绪后自动派发管道；
     - 若所有节点均未加载缺失算子且未开启自动拉取，任务明确显示可读原因：`缺少算子 [人体检测 v1.0, 安全帽识别 v1.0]，请前往部署或开启节点自动拉取`。
   - **配置热更新**：`camera_pipelines.config_version` 变更时，直接向当前节点发 `UpsertPipelineCommand`，不迁移节点、不断开 RTSP。

### 5.2 统一常驻 Runtime（Python）详细内核设计

延续现有 `runtime/python-sdk` 清晰分层理念，新目录收敛为 **`runtime/unified-runtime/`**（干净替换旧多进程 SDK），严格区分 **“给算子开发者看的契约层 (`contract/`)”** 与 **“Runtime 托管的基础服务层 (`core/`)”**。

#### (1) 代码目录结构

```text
runtime/
├── unified-runtime/
│   ├── pyproject.toml
│   ├── aegis_runtime/
│   │   ├── contract/                  # 【面向算子开发者】所有结构体与抽象基类（完整中文注释）
│   │   │   ├── __init__.py
│   │   │   ├── models.py              # Point, ROI, Detection, Frame, FrameContext, NodeConfig, OperatorLoadContext
│   │   │   ├── manifest.py            # OperatorManifest, ParamSchema, PortSpec, ResourceSpec 解析与校验
│   │   │   └── operator.py            # BaseAIOperator（共享权重单例）& BaseLogicOperator（管道级实例）
│   │   ├── core/                      # 【Runtime 基础服务，算子开发者无需关心】
│   │   │   ├── config.py              # 启动配置（监听地址、GPU 设备、work_dir、心跳间隔、租约扫描间隔）
│   │   │   ├── stream_pool.py         # 单摄像头唯一拉流解码池（OpenCV/FFmpeg RTSP + 环形最新帧缓冲）
│   │   │   ├── operator_pool.py       # 动态命名空间热加载、实例单例池、引用计数、显存度量与安全卸载
│   │   │   ├── dag_compiler.py        # DAG 合法性校验、端口检查、Kahn 拓扑排序、边级过滤编译
│   │   │   ├── pipeline_runner.py     # 单摄像头执行器（FrameContext 驱动、分支节流、不断流原子热更新）
│   │   │   ├── pipeline_manager.py    # 多摄像头管道生命周期管理（Upsert/Remove/RenewLease）
│   │   │   ├── result_bus.py          # 有界结果队列（慢消费丢旧保新 + 1s 空帧心跳 + 按需单次 JPEG 抓拍）
│   │   │   ├── lease_watchdog.py      # 租约看门狗（超时自动停流并扣减算子引用计数）
│   │   │   ├── gpu_monitor.py         # 进程级与设备级显存采集（pynvml / torch.cuda 兜底）
│   │   │   └── server.py              # gRPC UnifiedOperatorRuntime 服务端入口与优雅停机
│   │   ├── pb/                        # buf 生成的 runtime_pb2.py / runtime_pb2_grpc.py（禁止手改）
│   │   └── cli/
│   │       └── aegis_op.py            # aegis-op validate / pack / dry-run 命令行工具
│   └── tests/                         # 完整 pytest 单元测试与端到端并发/热更新测试
└── builtin-operators/                 # 预置开箱即用标准算子包源码（直接遵循 2.2 节目录规范）
    ├── person_det/                    # 基础算法：人体检测 + 轻量 IOU Tracker
    ├── vehicle_det/                   # 基础算法：叉车/车辆检测
    ├── helmet_cls/                    # 专项识别：安全帽佩戴分类（依赖 person_det）
    ├── smoking_cls/                   # 专项识别：违规抽烟分类（依赖 person_det）
    └── person_vehicle_dist/           # 逻辑融合：人车安全距离判定（依赖 person_det + vehicle_det）
```

#### (2) 算子开发契约（`contract/`：明确区分两类基类）

| 基类 | 适用角色 | 实例化粒度 | 线程安全与状态约定 |
| :--- | :--- | :--- | :--- |
| **`BaseAIOperator`** | `base_ai`、`task_ai` | **节点级单例**：同一 `operator_version_id` 在整台机器上只加载 **1 份** 模型权重 | 多路摄像头并发调用 `infer(ctx, inputs, node_cfg)`；**严禁在 `self` 上存单路摄像头状态**；若底层推理引擎非线程安全，可通过类属性 `thread_safe = False` 让 `OperatorPool` 自动加推理锁（默认 `False` 安全优先） |
| **`BaseLogicOperator`** | `logic`（以及需要保存单路短时序追踪状态的计算算子） | **管道节点级实例**：按 `(camera_id, node_id)` 独立实例化，热更新时重建、停流时销毁 | 仅被当前摄像头 `CameraDAGRunner` 线程串行调用，**天然线程安全**，可在 `self` 中安全保存该路摄像头的短时序缓存/滑动窗口 |

核心上下文对象：
- **`OperatorLoadContext`**（传给 `BaseAIOperator.load(load_ctx)`）：包含 `operator_version_id`、`package_dir: Path`（只读包目录）、`work_dir: Path`（可写引擎缓存目录，如 TRT 缓存）、`device: str`（如 `"cuda:0"` / `"cpu"`）、`default_params: dict`。
- **`NodeConfig`**（每次推理传给算子，实现**同一算子在不同摄像头上参数独立**）：包含 `camera_id`、`node_id`、`params: dict[str, Any]`（已合并该算子默认值与该摄像头专属覆盖值）、`rois: tuple[ROI, ...]`（该节点绑定的 ROI 列表）、`min_confidence: float`、`get_param(key, default)`。
- **`FrameContext`**（单帧共享总线，每解码 1 帧创建一次，帧结束即回收）：
  - `camera_id`、`task_id`、`frame: Frame`（原始图像 + `width`/`height`/`timestamp_ms`/`frame_index` + 懒加载 `crop_bbox(bbox)` 辅助裁剪工具与单次缓存 `encode_jpeg()`）
  - `outputs: dict[str, dict[str, Any]]`：按 `outputs[node_id][port_name]` 保存本帧所有已执行节点的输出
  - `timings_ms: dict[str, float]`：记录每个节点本帧耗时，便于性能诊断与超预算告警

#### (3) 四大核心基础服务内部机制

##### ① `StreamPool`（单摄像头唯一拉流解码池）
- **数据结构**：`dict[camera_id, _StreamSlot]`，每个 `_StreamSlot` 持有 1 条守护拉流线程 + 1 个容量为 1 的**最新帧槽位**（新帧覆盖旧帧，保证端到端低延迟，绝不因推理慢而越积越久）。
- **连接策略**：OpenCV/FFmpeg 强制 `RTSP over TCP`；断流后指数退避重连（`0.5s → 1s → 2s → 5s` 封顶）；重连期间 `read_latest()` 返回 `None`，确保 `ResultBus` **不发空帧心跳**，让平台离岗检测自动暂停计时。
- **Token 无缝刷新**：收到 `RenewLease(refreshed_stream_url)` 时，仅当 URL 变化才通知 `_StreamSlot` 在下一次读帧间隙平滑切流，**不销毁 `CameraDAGRunner`**。
- **与 DAG 解耦**：`UpsertPipeline` 修改某路摄像头的 DAG 编排时，只要 `stream_url` 没变，`_StreamSlot` 保持连接不动，彻底实现**不断流热更新**。

##### ② `OperatorPool`（动态隔离加载、显存监控与引用计数卸载）
- **模块命名空间隔离（解决同名 `op.py` 互相覆盖的经典坑）**：
  - 节点上同时加载 10 个算子包，每个包里都有 `op.py` 和 `src/utils.py`。如果直接 `sys.path.append()` + `import op`，后加载的会覆盖先加载的！
  - **解法**：`OperatorPool` 按 `pkg_ns = f"aegis_op_{operator_version_id.replace('-', '_')}"` 构造独立合成包命名空间，使用 `importlib.util.spec_from_file_location` 递归加载包内模块，全部挂在 `sys.modules[f"{pkg_ns}.*"]` 下；支持包内相对导入（`from .src.preprocess import ...`），不同算子/不同版本完全隔离、零串扰。
- **强一致引用计数（防热卸载打崩在线摄像头）**：
  - 每个已加载算子条目 `_LoadedOperator` 维护：`instance`、`manifest`、`lock`、`ref_count: int`、`actual_vram_mb: int`、`state`、`sys_module_keys: list[str]`。
  - `acquire_refs(version_ids)`：按字典序加锁校验全部算子处于 `loaded` 状态并原子递增 `ref_count`（任一缺失则全部回滚）。
  - `release_refs(version_ids)`：原子递减 `ref_count`。
  - `unload(operator_version_id)`：
    1. 持池锁检查 `ref_count == 0`（若 `> 0` 直接返回 `accepted=False, error="operator in use by N pipelines"`）；
    2. 标记状态为 `unloading`（阻止新管道再引用）；
    3. 调用 `instance.unload()`，删除对象引用，弹出所有 `sys_module_keys`；
    4. 执行 `gc.collect()` +（若使用 CUDA）`torch.cuda.empty_cache()`，重新采样显存并更新上报给 Agent。
- **实际显存测量**：`load()` 前后采样进程/GPU 显存差值作为 `actual_vram_mb`（无 GPU 时取 `0` 或按 RSS 增量上报）。

##### ③ `CameraDAGRunner`（单帧拓扑执行 + 不断流 6 步原子热更新）

```mermaid
sequenceDiagram
    participant PM as PipelineManager
    participant OP as OperatorPool
    participant CR as CameraDAGRunner (camera-1)
    participant SP as StreamPool

    PM->>PM: 1. 校验 DAG 无环 & 端口类型匹配 & Kahn 拓扑排序
    PM->>OP: 2. acquire_refs(新 DAG 所需算子集)
    Note over PM,OP: 若任一算子未加载，立即拒绝并保持旧图继续运行
    PM->>PM: 3. 实例化新 DAG 的 BaseLogicOperator 节点
    PM->>CR: 4. 原子指针交换 active_graph = new_graph (微秒级锁)
    Note over CR,SP: RTSP 解码不断流！下一帧立即按新 DAG 执行
    PM->>PM: 5. 调用旧图 BaseLogicOperator.reset()/teardown()
    PM->>OP: 6. release_refs(旧 DAG 算子集)
```

单帧执行主循环（每路摄像头独立线程，严格异常隔离）：
1. 按 `graph.target_fps` 节拍从 `StreamPool` 取最新帧（无新帧或断流中则短暂休眠并跳过本轮）；
2. 构造 `FrameContext(frame)`；
3. 按拓扑顺序遍历 `graph.ordered_nodes`：
   - **分支独立节流**：若节点配置了 `max_fps > 0` 且距上次执行不足 `1 / max_fps`，跳过该节点（下游依赖其输出的节点同步跳过）；
   - **边级输入装配与过滤**：从 `ctx.outputs` 按 `edges` 收集各输入端口数据；对 `detections` 类型端口自动执行 `filter_labels`、`min_confidence` 与 `roi_ids`（射线法）毫秒级过滤；
   - **执行推理/逻辑**：
     - `BaseAIOperator`：从 `OperatorPool` 获取单例，按需持推理锁执行 `op.infer(ctx, inputs, node_cfg)`；
     - `BaseLogicOperator`：执行本管道独占实例的 `logic_op.process(ctx, inputs)`；
   - 将输出字典写入 `ctx.outputs[node.node_id]`；
   - **单节点异常捕获**：若某节点抛出异常，记录限频错误日志并更新该路管道的 `last_error`，**不中断同帧其余无关分支、绝不影响同机其他摄像头**。
4. 汇总所有 `emit_output = True` 节点的 `detections`（每条自动打上 `pipeline_node_id` 与 `operator_version_id`）；
5. 送入 `ResultBus`：
   - 若有任意异常检测框（`is_abnormal=True`）或配置了检测即抓拍，**同一帧只编码 1 次 JPEG** 附带在 `PipelineFrameResult.snapshot_jpeg` 上；
   - 若本帧有效但无检测输出，由 `ResultBus` 按 `1.0s` 节拍补发 `is_heartbeat=True` 空帧心跳。

##### ④ `LeaseWatchdog`（租约看门狗与显存防泄漏）
- 后台定时线程每 `2s` 扫描所有活跃摄像头管道；
- 若某摄像头超过 `lease_ttl_seconds` 未收到平台经由 Agent 转发的 `RenewLease`，立即触发 `RemovePipeline(reason="lease_expired")`：停止该路 `CameraDAGRunner` → 释放 `StreamPool` 解码器 → `release_refs()` 扣减算子引用计数，确保断网失联或平台异常时算力机绝不出现僵尸拉流和显存泄漏。

#### (4) 算子开发极简示例（`builtin-operators/helmet_cls/op.py`）

算子开发者只需专注几十行核心业务代码，无需碰 gRPC、RTSP、租约、热更新或多线程：

```python
from aegis_runtime.contract import (
    BaseAIOperator,
    Detection,
    FrameContext,
    NodeConfig,
    OperatorLoadContext,
)


class HelmetClassifier(BaseAIOperator):
    """安全帽佩戴分类算子（消费上游 person_det 的人框，按头部裁剪比例二次识别）。"""

    thread_safe = False  # 由 OperatorPool 自动保护并发推理安全

    def load(self, load_ctx: OperatorLoadContext) -> None:
        model_path = load_ctx.package_dir / "weights" / "helmet_cls.onnx"
        self.session = load_onnx_or_mock(model_path, device=load_ctx.device)

    def infer(
        self,
        ctx: FrameContext,
        inputs: dict,
        node_cfg: NodeConfig,
    ) -> dict:
        conf_th = float(node_cfg.get_param("conf_threshold", 0.55))
        head_ratio = float(node_cfg.get_param("head_crop_ratio", 0.35))
        persons: list[Detection] = inputs.get("persons", [])

        results: list[Detection] = []
        for person in persons:
            x1, y1, x2, y2 = person.clamped_bbox()
            head_bbox = (x1, y1, x2, y1 + (y2 - y1) * head_ratio)
            crop = ctx.frame.crop_bbox(head_bbox)
            label, score = self.session.classify(crop)
            if score >= conf_th:
                results.append(
                    Detection(
                        bbox=head_bbox,
                        label=label,                        # "helmet" | "no_helmet"
                        confidence=score,
                        track_id=person.track_id,           # 继承上游人员追踪 ID
                        is_abnormal=(label == "no_helmet"),
                    )
                )
        return {"detections": results}

    def unload(self) -> None:
        self.session = None
```

---

## 6. 前端页面与极简 UX 设计（让用户看得懂、用得顺手）

**三大用户体验铁律**：
1. **全程讲业务人话**：用“基础算法 / 专项识别 / 逻辑融合”、“检测灵敏度”、“最小人体高度”代替晦涩字段名和英文枚举；
2. **彻底告别手写 JSON**：所有算子参数按 `params_schema` 自动渲染为中文表单（滑块、数字框、开关、下拉选择、单位与提示气泡）；
3. **默认极简 + 进阶强大**：现场运维人员点勾选框就能配完一个摄像头；算法/集成工程师切到“高级编排模式”即可用 `@vue-flow/core` 自由连线。

### 6.1 算子仓库页（`views/operators/index.vue`）

- **清晰分层视图**：顶部一键筛选 `全部` / `基础算法` / `专项识别` / `逻辑融合`，每张卡片/行直观展示：
  - 角色徽章（蓝色 `基础算法`、绿色 `专项识别`、紫色 `逻辑融合`）
  - **前置依赖提示**（例如安全帽算子下方标注：`依赖基础算法：人体检测`）
  - **识别能力标签**（显示可读中文名如 `未佩戴安全帽`、`违规抽烟`）
  - **部署概览**（如 `已部署 2/3 台算力节点`）
- **傻瓜式上传算子包弹窗**：
  - 拖入 `.aegisop.tar.gz` 后自动解析回显：算子名称、角色、适用硬件、预估显存、可调参数清单预览（列表展示该算子支持调哪些参数），点确定直接入库。
- **一键部署抽屉**：
  - 列出所有算力节点，直观显示每台机器的 **GPU 型号、架构匹配状态、显存变化预览条**（现有占用 + 本算子预估 vs 总显存）；
  - 不兼容或显存不足的节点直接标红说明原因（如 `显存不足：需 440MB，当前剩余 210MB`），兼容节点勾选后一键热部署并实时显示进度（`下载中 → 加载中 → 已就绪`）。
- **行为模板 Tab**：
  - 管理面向现场用户的“检测行为模板”（如“未佩戴安全帽检测”、“违规抽烟检测”、“人车近距预警”），把底层算子链包装成普通人秒懂的业务检测项。

### 6.2 算力节点与管道页（`views/nodes/index.vue`）

- **Tab 1：算力主机与算子部署**
  - 每台节点直接展示：硬件规格（`amd64 · NVIDIA L4`）、视频路数（`6 / 16 路`）、显存占用条（`已用 / 预留 / 剩余`）、**“允许自动按需拉取算子”开关**（策略 C）；
  - 点击 **“已加载算子 (4)”** 打开侧边抽屉：清晰列出每个算子的角色、版本、实际显存占用、**正在使用的摄像头数**；被占用时卸载按钮自动禁用并悬浮显示具体摄像头列表，防误操作。
- **Tab 2：摄像头管道任务**
  - 一行对应 **1 路摄像头**（告别过去一路摄像头拆出三四行任务的混乱感）；
  - 展示调度节点、配置版本（如 `v4`）、本路启用的算子链路摘要（如 `人体检测(共享) → 安全帽识别、抽烟识别`）、实时帧率、租约状态；
  - 若任务因缺少算子处于等待态，直接显示可读告警条并提供 **“一键部署缺失算子”** 快捷入口。

### 6.3 摄像头配置页（`views/cameras/config.vue`）

上半区保留现有 **WHEP 实时画面 + 定格画框 + `RoiEditor` 区域绘制**；下半区采用清晰的双模式切换：

- **默认模式：标准检测配置（给现场运维/EHS 人员用）**
  1. 点 **“添加检测行为”** → 选检测区域（ROI）→ 选业务行为模板（如“未佩戴安全帽”）；
  2. **动态参数区**：系统自动按 `params_schema` 渲染该行为对应的参数表单（例如滑块调“检测灵敏度”、数字框调“头部裁剪比例”），每个摄像头独立保存；
  3. 配置告警条件（持续时长、冷却时间、布防排班、关联告警通道）→ 点 **“保存并热更新”**；
  4. **共享复用提示条（可视化收益）**：页面自动展示本摄像头已合并的共享执行链路，例如：
     > 当前共配置 2 项行为，系统已自动合并共享基础算法：**1 次视频拉流解码 → 人体检测（仅算 1 次）→ [安全帽识别, 抽烟识别]**（已节省 1 路解码与 50% 基础检测算力）。

- **切换开关：高级 DAG 编排模式（基于 `@vue-flow/core`，给算法/集成工程师用）**
  - **左侧算子面板**：按 `基础算法` / `专项识别` / `逻辑融合` 分组，拖拽到画布即可添加节点；
  - **中间 `@vue-flow/core` 画布**：
    - 起点固定为本摄像头视频源节点；
    - 每个节点显示中文名、版本、角色色条及带颜色的输入/输出端口（图像口 / 检测框口）；
    - 自动拦截非法连线（成环、类型不匹配）并给出中文提示；
  - **右侧属性面板**：点击画布上任意节点，直接用动态生成的中文表单调节该节点在此摄像头上的专属参数、绑定 ROI、独立节流帧率及告警规则；
  - **顶部工具栏**：提供 **“一键自动排版”**、**“节点兼容性检查”**（检查集群是否有可用节点/缺什么算子）、**“保存并热更新管道”**。

---

## 7. 端到端实施阶段计划（干净替换，TDD 驱动）

| 阶段 | 模块范围 | 核心交付物与验收目标 |
| :--- | :--- | :--- |
| **Phase 1：数据库、S3 算子仓库与基础算子包规范** | `backend/migrations`、`sqlc`、`internal/domain`、`internal/storage`、`runtime/operator-cli`、`runtime/operators/*` | 1. 干净迁移替换表结构（`operators`/`operator_versions`/`behavior_templates`/`node_operator_deployments`/`camera_pipelines`/`camera_pipeline_tasks`/`camera_rules`）<br>2. 实现 `operator.yaml` + `params_schema` 校验与 MinIO 上传下载<br>3. 交付 `aegis-op` 打包工具与 5 个预置基础/专项/逻辑算子包（`person_det`、`vehicle_det`、`helmet_cls`、`smoking_cls`、`person_vehicle_dist`）及 Seed 模板 |
| **Phase 2：gRPC 协议与统一常驻 Runtime 内核** | `backend/api/proto/*`、`runtime/unified-runtime` | 1. 重写 `agent.proto` 与 `runtime.proto`（`buf lint` + `buf generate`）<br>2. 实现统一常驻 Runtime：`StreamPool`、`OperatorPool`（热加载/显存统计/引用计数安全卸载）、`CameraDAGRunner`（`FrameContext` 共享 + 每摄像头独立参数 + 不断流原子热更新）、`ResultBus` & `LeaseWatchdog`<br>3. 编写 pytest 单测验证：同摄像头“安全帽+抽烟”只调用 `person_det` 1 次、同节点多摄像头权重单例共享、单路热更新不影响其他路 |
| **Phase 3：Agent、两阶段调度器、Ingest 与 REST API** | `backend/internal/{agent,scheduler,ingest,api}` | 1. `aegis-agent` 升级：硬件画像采集、S3 预签名下载+SHA256 校验+本地缓存 GC、本机单 Runtime 代理与重放恢复<br>2. `aegis-scheduler` 升级：算子部署协调器 + 单摄像头 DAG 调度器（支持节点 `auto_deploy_operators` 开关）+ DAG 公共前缀合并编译器<br>3. `aegis-ingest` 按 `pipeline_node_id` 路由至现有规则与 SOP 状态机<br>4. `aegis-api` 补齐算子仓库、部署、兼容性检查、管道编排与预览 API，`go test -race ./...` 全通过 |
| **Phase 4：Vue Pure Admin 前端全量升级** | `web/`（含 `@vue-flow/core`、`zh-CN.yaml`、`en.yaml`） | 1. 新增通用动态参数表单组件 `OperatorParamsForm.vue`（按 `params_schema` 渲染中文表单，零手写 JSON）<br>2. 新建算子仓库页 `views/operators/index.vue`（分层筛选、算子包拖拽上传预览、显存可视化一键部署、行为模板管理）<br>3. 升级 `views/nodes/index.vue`（硬件画像、显存条、自动拉取开关、已加载算子抽屉与防误卸载、单摄像头管道任务表）<br>4. 升级 `views/cameras/config.vue`（标准模式极简配置 + 自动合并复用提示 + `@vue-flow/core` 高级 DAG 画布）<br>5. 同步更新 `DESIGN.md`、`docs/design/01~04` 及全部前后端测试门禁 |
