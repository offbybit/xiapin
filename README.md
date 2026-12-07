# 虾拼 (XiaPin) 🦐

> 你只管“虾拼”，选词交给 226 万词库和本地 AI 救场。

一款从零用 **Golang + 纯 C99** 打造的高性能 Linux 中文双拼输入法，支持 **IBus / Fcitx4 / Fcitx5** 三大框架，内置 **226 万词 `mmap` 现代大词库** 与 **纯 C99 INT8 本地单向因果 GPT-2 候选重排引擎（带增量 KV-Cache，零 Python / 零 PyTorch / 零 ONNX 依赖）**。

---

## 核心特性

- **高性能纯 Go 双拼核心**：
  - 内置 7 套双拼方案（微软 `ms`、自然码 `ziranma`、小鹤 `xiaohe`、紫光 `ziguang`、智能 ABC `abc`、中文之星 `zwzx`、拼音加加 `pyjj`），完整支持零声母、分号韵母（`ing`）与单键简拼。
  - DAG 音节切分 + Viterbi Beam Search 整句解码 + 上下文追踪（优先抓取前端 `SurroundingText`，不支持时自动降级为 96 字环形缓冲区）。
- **紧凑 `mmap` 二进制大词库（`SHPBIND1`）**：
  - 双数组 Trie + 倒排索引 + Bitset 分段索引二元语法，支持融合本地系统词库与 [`iDvel/rime-ice`](https://github.com/iDvel/rime-ice)（雾凇拼音，含 `tencent.dict.yaml` 自动注音），**226.5 万词冷启动仅 `1.93 ms`**，逐键解码 **Mean `0.16 ms` / P99 `0.58 ms`**。
  - 支持从 Fcitx / SunPinyin / IBus / Rime 无损迁移个人词频，内置 WAL+快照本地用户词库（动态调频、自动记忆、快捷键 `Ctrl+Delete` 删词）。
- **本地 AI 上下文候选重排（防卡顿强制熔断）**：
  - **C99 直连后端（`c_abi`）**：零堆分配 C99 ABI（[`include/ime_reranker.h`](include/ime_reranker.h)），内置两套纯 C99 神经网络推理静态库：
    - **INT8 中文因果 GPT-2**（[`models/gpt2_c99/`](models/gpt2_c99/)，`56.88 MiB`，AVX2 INT8×INT8 + 8 线程单并行域 OpenMP + 增量最长公共前缀 KV-Cache，单字 KV 命中 **`0.001 ms`**，增量 +2 字 **`~1.0 ms`**，2 字 6 路联合概率 **`~1.8 ms`**，36 题上下文消歧评测 **Top-1 `86.1%`**，无 `[SEP]` 句尾偏置）。
    - **4 层中文 RoBERTa**（[`models/roberta_c99/`](models/roberta_c99/)，`33.58 MiB`，纯 C99 AVX2，P50 `2.11 ms`）。
  - **本地 UDS/HTTP 服务后端（`uds_http`）**：极简 JSON 协议，方便外接 ONNX Runtime / `llama.cpp` / 自定义推理进程，详见 [`docs/ai_integration.md`](docs/ai_integration.md)。
  - **硬性防卡顿保护**：支持逐键（`per_key`）与停顿（`pause`）两种触发模式，内置超时熔断与三态断路器（`Closed / Open / HalfOpen`），故障或超时瞬间无感降级回基础排序。
- **三大 Linux 输入法框架全支持**：
  - **IBus**：纯 Go 直接实现 `org.freedesktop.IBus.Engine`（[`frontend/ibus/`](frontend/ibus/)），支持共存式一键安装。
  - **Fcitx 4**：极薄 C99 插件（[`frontend/fcitx4/`](frontend/fcitx4/)）进程内直调 `libxiapin.so`。
  - **Fcitx 5**：极薄 C++17 `InputMethodEngineV2` 插件（[`frontend/fcitx5/`](frontend/fcitx5/)）进程内直调 `libxiapin.so`。

---

## 目录结构

```text
.
├── config/               # 配置 Schema 与 7 套内置双拼方案
├── core/                 # 纯 Go 零依赖核心（shuangpin / decoder / dict / userdb / context / reranker）
├── frontend/
│   ├── ibus/             # 纯 Go IBus Engine 前端
│   ├── cbridge/          # 公共 C-Shared 桥接库 (libxiapin.so)
│   ├── fcitx4/           # Fcitx 4 C99 插件壳
│   └── fcitx5/           # Fcitx 5 C++17 插件壳
├── include/              # 公共 C99 ABI 头文件 (ime_reranker.h, xiapin_bridge.h)
├── models/
│   ├── gpt2_c99/         # 纯 C99 INT8 GPT-2 推理引擎（AVX2 + OpenMP + 增量 KV-Cache）
│   └── roberta_c99/      # 纯 C99 4 层 RoBERTa 推理引擎
├── tools/
│   ├── dictbuild/        # SHPBIND1 二进制词库编译器（支持 rime-ice .dict.yaml）
│   ├── migrate/          # 旧输入法个人词库无损迁移工具
│   ├── export_gpt2.py    # 导出 INT8 GPT-2 扁平权重（无需 PyTorch）
│   └── export_roberta.py # 导出 RoBERTa 扁平权重（无需 PyTorch）
├── cmd/ime-cli/          # 无 GUI 终端交互调试工具
├── bench/                # 延迟/内存分配压测 + rerank_eval 离线 AI 对比评测
├── examples/             # dummy_c99 示例静态库 & mock_server 本地 UDS/HTTP 桩
├── scripts/              # IBus 共存安装、卸载与热重启脚本
└── docs/                 # AI 接入文档 (ai_integration.md)
```

---

## 发布包安装（推荐）

从 GitHub Releases 下载对应产物（或本地执行 `make package` 生成到 `dist/v0.1.0/`）：

### 方式 1：Debian / Ubuntu / Linux Mint（`.deb`）
```bash
sudo apt install ./xiapin_0.1.0_amd64.deb

# 解压词库与 INT8 GPT-2 模型（也可自行源码编译/导出）
mkdir -p ~/.local/share/shuangpin ~/.config/shuangpin
tar -xzf xiapin-data-rime-ice-v0.1.0.tar.gz --strip-components=1 -C ~/.local/share/shuangpin --wildcards '*/shuangpin.dict'
tar -xzf xiapin-model-gpt2-zh-q8-v0.1.0.tar.gz --strip-components=1 -C ~/.local/share/shuangpin --wildcards '*/gpt2_distil_zh_q8.bin'
cp /usr/share/doc/xiapin/config.example.json ~/.config/shuangpin/config.json

# Fcitx 4 用户重启：fcitx -r（在 fcitx-configtool 添加「虾拼双拼 (XiaPin)」）
# IBus 用户重启：ibus-daemon -drx && ibus engine xiapin
```

### 方式 2：通用便携压缩包（`.tar.gz`）
```bash
tar -xzf xiapin-v0.1.0-linux-amd64.tar.gz
cd xiapin-v0.1.0-linux-amd64
./install.sh --ibus     # 或 --fcitx4 / --all
```

---

## 从源码编译与开发

### 1. 编译词库（可选融入 `rime-ice` 现代大词库）

```bash
# 仅使用本机已有词库编译
make dict

# （推荐）下载 iDvel/rime-ice 现代词库后融合编译（~226 万词）
mkdir -p data/rime-ice
for f in 8105.dict.yaml 41448.dict.yaml base.dict.yaml ext.dict.yaml others.dict.yaml tencent.dict.yaml; do
  curl -fsSL "https://raw.githubusercontent.com/iDvel/rime-ice/main/cn_dicts/$f" -o "data/rime-ice/$f"
done
./bin/dictbuild -out data/shuangpin.dict -rime-dir data/rime-ice
```

### 2. 导出本地 INT8 GPT-2 重排模型（仅需 `python3 + numpy`，约 57 MiB）

```bash
mkdir -p data/models/gpt2_distil_zh
for f in config.json vocab.txt pytorch_model.bin; do
  curl -fsSL "https://huggingface.co/uer/gpt2-distil-chinese-cluecorpussmall/resolve/main/$f" \
    -o "data/models/gpt2_distil_zh/$f"
done
python3 tools/export_gpt2.py
install -Dm644 data/models/gpt2_distil_zh_q8.bin ~/.local/share/shuangpin/gpt2_distil_zh_q8.bin
```

### 3. 按你的输入法框架编译安装

#### A. IBus（开箱即用，推荐）
```bash
# 纯 Go 无 AI 版：make build
# 带纯 C99 INT8 GPT-2 本地 AI 重排版：
make gpt2
make install
./scripts/restart-ibus.sh
ibus engine xiapin
```

#### B. Fcitx 4
```bash
# 安装 Fcitx 4 开发头文件（Debian / Ubuntu / Linux Mint）
sudo apt install fcitx-libs-dev

make fcitx4
make -C frontend/fcitx4 install
```

#### C. Fcitx 5
```bash
# 安装 Fcitx 5 开发头文件
sudo apt install libfcitx5core-dev cmake

make fcitx5
sudo cmake --install frontend/fcitx5/build
install -Dm755 bin/libxiapin.so ~/.local/lib/libxiapin.so
fcitx5 -r
```

---

## 配置示例（`~/.config/shuangpin/config.json`）

```json
{
  "scheme": {
    "name": "ms"
  },
  "keymap": {
    "page_size": 7
  },
  "reranker": {
    "enabled": true,
    "mode": "c_abi",
    "trigger_mode": "per_key",
    "timeout_ms": 25,
    "top_k": 16,
    "base_weight": 0.35,
    "rerank_weight": 2.2,
    "model_path": "~/.local/share/shuangpin/gpt2_distil_zh_q8.bin",
    "max_failures": 3,
    "cooldown_ms": 2000
  }
}
```

---

## CLI 调试与测试

```bash
# 终端查看候选得分拆解（词频 / Bigram / 用户词频 / AI Rerank / 微秒耗时）
./bin/ime-cli -config ~/.config/shuangpin/config.json -context "比如人的姓名，我先输入姓名然后" -keys "zl"

# 运行全量 Go 测试、C99 GPT-2 基准与 C-Shared 桥接测试
make test
make -C models/gpt2_c99 test
make test-cbridge
make bench
```

## License

[MIT](LICENSE)
