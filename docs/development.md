# 开发与技术文档（Development & Architecture）

本文档面向开发者，包含 **虾拼 (XiaPin)** 的整体架构、性能基准、源码编译、CLI 调试、压测与打包发布流程。

---

## 整体架构

```text
  IBus (纯 Go)        Fcitx 4 (C99 壳)        Fcitx 5 (C++17 壳)        ime-cli (终端)
       │                     └──────────────┬──────────────┘                   │
       │                              libxiapin.so                             │
       └────────────────────────────────────┼──────────────────────────────────┘
                                            ▼
                   ┌─────────────────────────────────────────────────┐
                   │             core.Engine (纯 Go 核心)             │
                   │  Shuangpin DAG → Viterbi Beam → Diversity Sort  │
                   │        │                   │              │     │
                   │   SHPBIND1 mmap        WAL UserDB   Context     │
                   │   (226.5 万词)        (个人词频)  (Surrounding) │
                   └────────────────────────┬────────────────────────┘
                                            │ FuseReranker (硬超时熔断 + 三态断路器)
                        ┌───────────────────┴───────────────────┐
                        ▼                                       ▼
          C99 直连引擎 (c_abi, 零堆分配)              本地 UDS / HTTP 服务 (uds_http)
          ├─ INT8 因果 GPT-2 (默认, 57 MiB)           └─ 外接 llama.cpp / ONNX / 自定义模型
          └─ 4 层 RoBERTa (可选, 34 MiB)
```

---

## 核心技术实现

- **纯 Go 双拼与解码核心**（[`core/`](../core/)）：
  - DAG 音节切分 + 无损上界剪枝 Viterbi Beam Search + 同词干候选去重。
  - 上下文追踪：优先读取前端 `SurroundingText`，不支持时自动降级为 96 字环形缓冲区。
  - 本地用户词库：WAL + 快照持久化，支持自动调频与热删词。
- **`SHPBIND1` `mmap` 二进制词库**（[`core/dict/`](../core/dict/)）：
  - 双数组 Trie（Double-Array Trie）+ 倒排索引 + 283 KiB Bitset 分段 Bigram 索引，零 Go 指针切片直映 `mmap`，免 GC 扫描。
- **纯 C99 本地神经网络引擎**（[`models/gpt2_c99/`](../models/gpt2_c99/)）：
  - 6 层中文单向因果 GPT-2，权重按行对称 INT8 量化（`56.88 MiB`），零 Python / PyTorch / ONNX 运行时依赖，热路径 `0` 堆分配（经 `--wrap=malloc` 校验）。
  - AVX2 INT8×INT8（`vpmaddubsw` + `vpmaddwd`）矩阵乘 + `c_mlp` 256 维分块量化 + 单并行域 8 线程 OpenMP + 最长公共前缀增量 KV-Cache。
  - 同时提供上下文候选重排（`ime_rerank`）与上屏后词级续写联想（`ime_predict_next`）。
- **防卡顿熔断机制**（[`core/reranker/fuse.go`](../core/reranker/fuse.go)）：
  - 单持久化 Worker + 非阻塞壁钟超时熔断 + 三态断路器（`Closed / Open / HalfOpen`），支持 `per_key` / `pause` 双触发模式。
- **多框架共享桥接**（[`frontend/cbridge/`](../frontend/cbridge/)）：
  - 通过 C-Shared 共享库 `libxiapin.so`（[`include/xiapin_bridge.h`](../include/xiapin_bridge.h)）驱动 Fcitx 4（C99）与 Fcitx 5（C++17）；IBus 前端为纯 Go 原生 D-Bus 实现。
- **扩展 AI 接口**：详见 [`docs/ai_integration.md`](ai_integration.md)。

---

## 实测性能基准

测试环境：AMD Ryzen 7 PRO 5850U（8 核 16 线程，Linux x86_64），226.5 万词 `rime-ice` 词库 + 56.88 MiB INT8 GPT-2：

| 评测项 | 指标 | 实测结果 |
| :--- | :--- | ---: |
| **词库冷启动**（226.5 万词，131.7 MiB） | `MmapDict.Open` | **`1.93 ms`** |
| **纯 Go 核心逐键解码**（6,520 键采样） | Mean / P50 / P99 | **`0.16 ms` / `0.11 ms` / `0.58 ms`** |
| **C99 INT8 GPT-2 推理**（单字 KV 命中） | p50 / p99 | **`0.001 ms` / `0.003 ms`** |
| **C99 INT8 GPT-2 推理**（+2 字增量前缀） | p50 | **`~0.9 ~ 1.1 ms`** |
| **C99 INT8 GPT-2 推理**（2 字 6 分支联合概率） | p50 / p99 | **`~1.8 ms` / `~2.8 ms`** |
| **C99 INT8 GPT-2 续写联想**（1~2 字词预测） | 单次耗时 | **`~3.5 ~ 5.0 ms`** |
| **端到端全链路（Go 解码 + GPT-2）** | 135 键 Mean / P99 / 熔断率 | **`1.36 ms` / `2.84 ms` / `0.00%`** |
| **上下文消歧评测集**（36 题 `rerank_eval`） | Top-1 / Top-3 准确率 | **`86.1%` (31/36) / `91.7%` (33/36)** |
| **热路径堆内存分配**（C99 推理） | `malloc` / `free` | **`0` / `0`** |

---

## 从源码编译

### 1. 编译词库（推荐融合 `iDvel/rime-ice` 现代大词库）
```bash
make build

# 下载雾凇拼音词库并融合编译（约 226.5 万词）
mkdir -p data/rime-ice
for f in 8105.dict.yaml 41448.dict.yaml base.dict.yaml ext.dict.yaml others.dict.yaml tencent.dict.yaml; do
  curl -fsSL "https://raw.githubusercontent.com/iDvel/rime-ice/main/cn_dicts/$f" -o "data/rime-ice/$f"
done
./bin/dictbuild -out data/shuangpin.dict -rime-dir data/rime-ice
```

### 2. 导出本地 INT8 GPT-2 模型（仅需 `python3 + numpy`，无需 PyTorch）
```bash
mkdir -p data/models/gpt2_distil_zh
for f in config.json vocab.txt pytorch_model.bin; do
  curl -fsSL "https://huggingface.co/uer/gpt2-distil-chinese-cluecorpussmall/resolve/main/$f" \
    -o "data/models/gpt2_distil_zh/$f"
done
python3 tools/export_gpt2.py
install -Dm644 data/models/gpt2_distil_zh_q8.bin ~/.local/share/shuangpin/gpt2_distil_zh_q8.bin
```

### 3. 按框架编译与安装
```bash
# IBus（带本地 INT8 GPT-2；纯 Go 无 AI 版用 make build）
make gpt2 && make install && ./scripts/restart-ibus.sh && ibus engine xiapin

# Fcitx 4（需先 sudo apt install fcitx-libs-dev）
make fcitx4 && make -C frontend/fcitx4 install

# Fcitx 5（需先 sudo apt install libfcitx5core-dev cmake）
make fcitx5 && sudo cmake --install frontend/fcitx5/build
install -Dm755 bin/libxiapin.so ~/.local/lib/libxiapin.so && fcitx5 -r
```

---

## 命令行调试、测试与打包

```bash
# 单次测试候选排序与得分拆解（只读不写入个人词库）
./bin/ime-cli -config ~/.config/shuangpin/config.json -userdb ~/.local/share/shuangpin \
  -context "他的死穴也恰好藏在这三条" -keys "gsli"

# 对比关闭 AI 时的基础排序
./bin/ime-cli -config ~/.config/shuangpin/config.json -rerank-mode noop \
  -context "他的死穴也恰好藏在这三条" -keys "gsli"

# 交互式 REPL（输入 "上下文|双拼按键" 连续调试）
./bin/ime-cli -config ~/.config/shuangpin/config.json

# 运行全套测试、基准压测与发布打包
make test
make -C models/gpt2_c99 test
make test-cbridge
make bench
make package
```

---

## 仓库目录结构

```text
.
├── config/               # 配置 Schema、7 套内置双拼方案与示例配置
├── core/                 # 纯 Go 零依赖核心（shuangpin / decoder / dict / userdb / context / reranker）
├── frontend/
│   ├── ibus/             # 纯 Go IBus Engine 前端
│   ├── cbridge/          # 公共 C-Shared 桥接库 (libxiapin.so)
│   ├── fcitx4/           # Fcitx 4 C99 插件壳
│   └── fcitx5/           # Fcitx 5 C++17 插件壳
├── include/              # 公共 C99 ABI 头文件 (ime_reranker.h, xiapin_bridge.h)
├── models/
│   ├── gpt2_c99/         # 纯 C99 INT8 因果 GPT-2 推理引擎（AVX2 INT8xINT8 + OpenMP + 增量 KV-Cache）
│   └── roberta_c99/      # 纯 C99 4 层 RoBERTa 推理引擎
├── tools/                # dictbuild 词库编译器 / migrate 词库迁移 / INT8 权重导出脚本
├── cmd/ime-cli/          # 终端单次 & 交互式调试工具
├── bench/                # 核心延迟压测 + rerank_eval 上下文消歧评测
├── examples/             # dummy_c99 静态库示例 & mock_server UDS/HTTP 服务示例
├── scripts/              # IBus 安装/重启/卸载脚本 & 一键发布打包脚本 (package.sh)
└── docs/                 # 开发者文档 (development.md) & AI 接入文档 (ai_integration.md)
```
