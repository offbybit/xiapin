# 本地 AI 重排模型接入指南（第二阶段）

本文档说明如何在双拼输入法项目（`shuangpin`）中配置、接入和评测本地 AI 候选重排（Reranker）后端。

---

## 1. 架构概览与防卡顿机制

第二阶段围绕 `core/reranker.Reranker` 契约构建了三种可切换的后端模式与统一防卡顿调度层：

```text
  按键输入 (ProcessKey)
         │
         ▼
  纯 Go 解码器 (core/decoder) ──► 基础候选列表 (BaseScore)
         │
         ├─── enabled=false / mode="noop" ──► 零额外堆分配，直接返回基础候选
         │
         └─── enabled=true ("c_abi" / "uds_http")
                   │
                   ├── trigger_mode = "per_key" ──► 逐键同步调用 FuseReranker
                   │
                   └── trigger_mode = "pause"   ──► 立即返回基础候选 (<1ms)
                                                     停顿 >= pause_delay_ms 后由 PauseScheduler
                                                     异步调用 FuseReranker ──► OnAsyncUpdate / UpdateLookupTable
```

### 核心组件

- **`core/reranker/interface.go`**：定义 `Reranker` 契约与 `FuseScores` 线性融合公式：`Score = BaseWeight * BaseScore + RerankWeight * RerankScore`。
- **`core/reranker/fuse.go` (`FuseReranker` & `PauseScheduler`)**：
  - **单 Worker + 硬超时熔断**：通过单一常驻 Worker 执行后端重排，主线程通过 `select` 严格等待 `timeout_ms`（默认 `10ms`）。超时后立即返回 `ErrTimeout` 并无缝降级回基础候选排序，绝不阻塞前台打字。
  - **三态熔断器**：`closed` -> 连续失败 `max_failures`（默认 `3`）次后切为 `open`（冷却期 `cooldown_ms` 默认 `2000ms` 内在 `<1µs` 快速降级）-> 到期后切为 `half_open` 放行单次探测。
  - **停顿防抖调度 (`PauseScheduler`)**：在 `trigger_mode = "pause"` 下仅复用单个 `time.Timer`，连续敲键自动重置计时，配合 `composeGen` 代次校验丢弃过期异步结果。
- **`core/reranker/cabi/`**：基于 CGO 与预分配 C 堆内存池（`cArena`/`cPtrs`/`cScores`）直连 C99 ABI（`include/ime_reranker.h`），热路径无逐键 `malloc`/`free` 且稳态零 Go 堆分配。
- **`core/reranker/uds/`**：基于 Unix Domain Socket 或本地 HTTP/1.1 Keep-Alive 连接池的极简 JSON 客户端，用于连接 ONNX Runtime、`llama.cpp` 或 Python 推理 Sidecar。

---

## 2. `config.json` 配置与三种模式一键切换

在配置文件的 `"reranker"` 节点中即可一键切换 `noop` / `c_abi` / `uds_http` 模式（默认值保持第一阶段兼容：`enabled: false`、`mode: "noop"`）：

```json
{
  "reranker": {
    "enabled": true,
    "mode": "c_abi",
    "trigger_mode": "per_key",
    "pause_delay_ms": 80,
    "timeout_ms": 10,
    "top_k": 16,
    "base_weight": 1.0,
    "rerank_weight": 2.0,
    "model_path": "",
    "uds_socket": "~/.local/share/shuangpin/rerank.sock",
    "http_endpoint": "http://127.0.0.1:18080/rerank",
    "max_failures": 3,
    "cooldown_ms": 2000
  }
}
```

### 字段说明

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | `bool` | `false` | 是否启用重排；`false` 时退化为第一阶段纯 Go `noop` 路径 |
| `mode` | `string` | `"noop"` | 后端模式：`"noop"`（关闭 AI）、`"c_abi"`（C99 静态库直连）、`"uds_http"`（UDS / 本地 HTTP） |
| `trigger_mode` | `string` | `"per_key"` | 触发方式：`"per_key"`（逐键实时重排）或 `"pause"`（停顿异步重排） |
| `pause_delay_ms` | `int` | `80` | `pause` 模式停顿防抖阈值（ms） |
| `timeout_ms` | `int` | `10` | 硬性熔断超时阈值（ms），`<= 0` 时自动归一化为 `10` |
| `top_k` | `int` | `16` | 送入 AI 模型的最大候选词数 |
| `base_weight` | `float64` | `1.0` | 解码器基础分权重 |
| `rerank_weight` | `float64` | `0.0` | AI 重排分权重（开启 AI 时建议设为 `1.0 ~ 2.0`） |
| `model_path` | `string` | `""` | `c_abi` 模式透传给 `ime_rerank_init(model_path)` 的路径（支持 `~/` 展开） |
| `uds_socket` | `string` | `""` | `uds_http` 模式的 Unix Socket 路径（非空时优先于 `http_endpoint`，支持 `~/` 展开） |
| `http_endpoint` | `string` | `""` | `uds_http` 模式的本地 HTTP 地址，如 `"http://127.0.0.1:18080/rerank"` |
| `max_failures` | `int` | `3` | 连续超时/错误触发熔断打开（`open`）的阈值 |
| `cooldown_ms` | `int` | `2000` | 熔断打开后的冷却时间（ms） |

### 一键切换示例

- **纯 Go 无 AI 模式（`noop`）**：`enabled: false, mode: "noop"`，使用 `GOPROXY=off make build` 构建即可（`CGO_ENABLED=0`）。
- **C99 直连模式（`c_abi`）**：`enabled: true, mode: "c_abi", rerank_weight: 2.0`，使用 `GOPROXY=off make cabi` 构建支持 CGO 的 `bin/ime-cli` 与 `bin/ibus-engine-shuangpin`。
- **本地服务模式（`uds_http`）**：`enabled: true, mode: "uds_http", uds_socket: "/tmp/shuangpin_rerank.sock", rerank_weight: 2.0`，无需 CGO，纯 Go 二进制即可运行。

---

## 3. 接入自定义 C99 模型静态库（`c_abi`）

### 3.1 实现 `include/ime_reranker.h` 契约

任何 C/C++ 模型只需编译为位置无关（`-fPIC`）静态库 `.a`，并实现以下三个符号：

```c
int  ime_rerank_init(const char* model_path);
int  ime_rerank(const char* prefix_utf8,
                const char** candidates_utf8,
                int num_candidates,
                float* out_scores);
void ime_rerank_free(void);
```

实现要求：
- `num_candidates == 0` 时立即返回 `IME_RERANK_OK (0)`。
- `num_candidates < 0` 或 `candidates_utf8 == NULL` / `out_scores == NULL`（`num_candidates > 0`）时返回 `IME_RERANK_ERR_INVALID (-1)`。
- `prefix_utf8 == NULL` 视作空串 `""`。
- 热路径 `ime_rerank` 内禁止使用 `malloc`/`calloc`/`realloc`/`free`（可在 `ime_rerank_init` 阶段一次性预分配推理上下文与张量缓冲）。

### 3.2 打包与链接

1. 编译示例桩或自定义静态库（必须带 `-fPIC` 以兼容 `-race` 与 PIE 链接）：

```bash
# 示例桩构建与零分配校验
make -C examples/dummy_c99 test

# 若编译自定义 C99 模型为 libcustom_reranker.a：
cc -std=c99 -O2 -fPIC -Iinclude -c my_reranker.c -o my_reranker.o
ar rcs /path/to/libcustom_reranker.a my_reranker.o
```

2. 使用默认示例桩构建输入法二进制：

```bash
GOPROXY=off make cabi
```

3. 挂入自定义静态库构建（通过 `cabi_custom` 标签屏蔽默认桩链接）：

```bash
CGO_ENABLED=1 CGO_LDFLAGS="/path/to/libcustom_reranker.a -lm" \
  GOPROXY=off go build -tags "cabi cabi_custom" -o bin/ime-cli ./cmd/ime-cli

CGO_ENABLED=1 CGO_LDFLAGS="/path/to/libcustom_reranker.a -lm" \
  GOPROXY=off go build -tags "cabi cabi_custom" -o bin/ibus-engine-shuangpin ./frontend/ibus/cmd/ibus-engine-shuangpin
```

若模型内部还依赖 ONNX Runtime C API 或 `llama.cpp` 静态/动态库，只需将对应 `-lonnxruntime` / `-lllama -lstdc++` 追加到 `CGO_LDFLAGS` 即可。

---

## 4. 接入 ONNX Runtime / `llama.cpp` / Python Sidecar（`uds_http`）

对于需要独立进程、Python 生态或 GPU/NPU 加速的模型，推荐以 Unix Domain Socket（优先，低开销）或本地 HTTP 进程方式运行，通过 `POST /rerank` 与 `GET /healthz` 暴露服务。

### 4.1 协议格式

- **健康检查**：`GET /healthz` -> `200 OK`

```json
{"status": "ok"}
```

- **重排请求**：`POST /rerank`（`Content-Type: application/json`）

```json
{
  "context_prefix": "我想用",
  "raw_input": "udpn",
  "syllable_key": "shuang pin",
  "top_k": 16,
  "candidates": [
    {
      "index": 0,
      "text": "双频",
      "syllable_key": "shuang pin",
      "base_score": -10.94,
      "lm_score": -10.94,
      "user_score": 0.0
    },
    {
      "index": 1,
      "text": "双拼",
      "syllable_key": "shuang pin",
      "base_score": -10.76,
      "lm_score": -10.76,
      "user_score": 0.0
    }
  ]
}
```

- **重排响应**：`200 OK`（返回各候选对应的 `index` 与 `score`；禁止返回 `NaN`/`Inf`）

```json
{
  "scores": [
    {"index": 0, "score": -1.0, "confidence": 0.95},
    {"index": 1, "score": 4.5, "confidence": 0.95}
  ],
  "model": "my-onnx-reranker",
  "latency_us": 420.0
}
```

### 4.2 使用本地 Mock 服务联调

```bash
# 编译 mock-server
GOPROXY=off make mock-server

# 启动 UDS 服务（可选注入 -delay 50ms 验证熔断）
./bin/mock-server -uds /tmp/shuangpin_rerank.sock
```

在 `config.json` 中设置 `"mode": "uds_http"` 与 `"uds_socket": "/tmp/shuangpin_rerank.sock"`，即可使用 `ime-cli` 或评测工具联调：

```bash
GOPROXY=off go run ./bench/rerank_eval -mode uds_http -uds /tmp/shuangpin_rerank.sock -dict data/shuangpin.dict
```

同理，可将 `examples/mock_server` 替换为包装了 ONNX Runtime（`onnxruntime` Python/C++）、`llama.cpp`（`llama-server` 适配器）或小参数交叉编码器（Cross-Encoder）的本地 UDS/HTTP 服务，只需保持上述 `/rerank` JSON 协议即可零改动接入。

---

## 5. 实测评测与故障注入结果

以下数据均在 `/home/liujie/workspace/shuangpin` 仓库内实测获得（离线模式 `GOPROXY=off`，数据集 `bench/rerank_eval/dataset.json` 共 36 条上下文消歧用例，`timeout_ms=10`，`rerank_weight=2.0`）。

### 5.1 C99 示例桩零堆分配与直连延迟（`make -C examples/dummy_c99 test`）

通过链接器 `--wrap=malloc/calloc/realloc/free` 拦截统计，在预热 1,000 次后连续调用 20,000 次 `ime_rerank`（每次 16 候选）：

- `alloc_calls = 0`，`free_calls = 0`（严格零堆分配）
- 延迟分布（µs）：`min = 9.106 µs`，`mean = 9.726 µs`，`p99 = 15.289 µs`，`max = 43.039 µs`

### 5.2 完整解码器对比评测（`data/shuangpin.dict`，36 用例 × 3 轮 = 405 次按键样本）

执行命令：
- 纯 Go：`GOPROXY=off make rerank-eval`
- 含 C99 ABI：`CGO_ENABLED=1 GOPROXY=off go run -tags cabi ./bench/rerank_eval -mode all -dict data/shuangpin.dict`

| 模式 | Top-1 准确率 | Top-3 准确率 | Top-1 提升 | Mean 延迟 | P99 延迟 | 降级率 |
|---|---|---|---|---|---|---|
| `noop`（AI OFF） | 20/36 (55.6%) | 31/36 (86.1%) | - | 195.0 µs | 592.2 µs | 0.00% |
| `c_abi`（AI ON） | 36/36 (100.0%) | 36/36 (100.0%) | **+44.4%** | 210.9 µs | 553.1 µs | 0.00% |
| `uds_http`（AI ON） | 36/36 (100.0%) | 36/36 (100.0%) | **+44.4%** | 428.8 µs | 912.4 µs | 0.00% |

（纯 Go 构建 `make rerank-eval` 不包含 `c_abi` 时，`noop` Mean `211.8 µs` / P99 `613.8 µs`，`uds_http` Mean `574.2 µs` / P99 `1.174 ms`，Top-1 同样由 `55.6%` 提升至 `100.0%`。）

### 5.3 显式候选池对比评测（`-pool-only`，36 用例 × 3 轮 = 108 样本）

执行命令：`CGO_ENABLED=1 GOPROXY=off go run -tags cabi ./bench/rerank_eval -mode all -pool-only`

| 模式 | Top-1 准确率 | Top-3 准确率 | Top-1 提升 | Mean 延迟 | P99 延迟 |
|---|---|---|---|---|---|
| `noop`（AI OFF） | 9/36 (25.0%) | 31/36 (86.1%) | - | 0.1 µs | 0.2 µs |
| `c_abi`（AI ON） | 36/36 (100.0%) | 36/36 (100.0%) | **+75.0%** | 6.9 µs | 38.6 µs |
| `uds_http`（AI ON） | 36/36 (100.0%) | 36/36 (100.0%) | **+75.0%** | 120.0 µs | 183.0 µs |

### 5.4 50ms 延迟故障注入与 10ms 硬熔断验证

执行命令：`GOPROXY=off go run ./bench/rerank_eval -mode uds_http -timeout-ms 10 -inject-delay 50ms -pool-only`

- 总重排调用：`108` 次
- 超时触发：`3` 次（连续 3 次超时触发 `CircuitOpenTrips = 1`，熔断器进入 `open` 状态，后续 `105` 次在 `< 1 µs` 内直接降级）
- 降级回数：`108` 次（降级率 `100.00%`，准确率无缝回落到基础排序 `25.0%` Top-1 / `86.1%` Top-3）
- 端到端延迟：`Min = 0.5 µs`，`P50 = 0.6 µs`，`Mean = 291.5 µs`，**`P99 = 10.383 ms`**，`Max = 10.628 ms`（始终受 `10ms` 熔断保护，绝不出现 `50ms` 卡顿）
