# 虾拼 (XiaPin) 🦐

> 你只管“虾拼”，选词交给 **226 万词库** 和 **100% 离线本地 AI** 救场 —— **有 AI 的理解力，没有云输入法的偷窥。**

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![100% Offline AI](https://img.shields.io/badge/Privacy-100%25%20Offline%20%7C%20No%20Network-brightgreen.svg)](#1-用-ai但绝不联网真正意义上的隐私安全)
[![Go](https://img.shields.io/badge/Core-Pure%20Go-00ADD8.svg)](core/)
[![C99](https://img.shields.io/badge/AI%20Engine-Pure%20C99%20AVX2%20INT8-orange.svg)](models/gpt2_c99/)
[![Linux](https://img.shields.io/badge/Linux-IBus%20%7C%20Fcitx4%20%7C%20Fcitx5-green.svg)](#安装指南)

**虾拼（XiaPin）** 是一款从零使用 **Golang + 纯 C99** 打造的 Linux 高性能中文双拼输入法。**全程零联网、零云端上传、零遥测**，也不需要安装 Python、PyTorch 或 ONNX Runtime —— 仅靠进程内嵌的 **57 MiB 纯 C99 INT8 因果 GPT-2** 与 **226 万词 `mmap` 词库**，断网状态下也能在 **1~3 毫秒内** 完成精准上下文选词。

---

## 为什么做「虾拼」？

传统 Linux 双拼输入法往往卡在两个极端：要么**纯静态词频**，上下文稍微换个语境就选错字；要么外挂 Python/大模型服务，**内存暴涨、按键掉帧、配置地狱**。

虾拼的做法很直接：**把 6 层中文 GPT-2 直接写进纯 C99（AVX2 INT8×INT8 + 增量 KV-Cache），编译进输入法进程里，并加上硬性超时熔断器。**

### 看几个真实上下文消歧效果（微软双拼，100% 本地离线）

| 光标前上下文（SurroundingText / 历史缓冲） | 按键 | 无 AI（纯词频） | **虾拼 + 本地 INT8 GPT-2** | 端到端耗时 |
| :--- | :---: | :---: | :---: | ---: |
| `他的死穴也恰好藏在这三条` | `gsli` | ~~公里~~ | **公理** ✅ | ~3.0 ms |
| `今天跑了五` | `gsli` | 公里 | **公里** ✅ | ~3.0 ms |
| `比如人的姓名，我先输入姓名然后` | `zl` | ~~在~~ | **再** ✅ | ~0.9 ms |
| `比如人的姓名，我先输入姓名然后再` | `zl` | 在 | **在** ✅ | ~0.9 ms |
| `比如人的姓名，我先输入` | `x;` | ~~性~~ | **姓** ✅ | ~0.9 ms |
| `帮我发一封` | `ybjm` | 右键 / 邮件 | **邮件** ✅ | ~3.1 ms |

---

## 核心优势

### 1. 用 AI，但绝不联网：真正意义上的隐私安全
- **零网络权限、断网满血运行**：默认 `c_abi` 模式直接将纯 C99 推理引擎编译进输入法进程，**不发任何 HTTP/DNS 请求、甚至不开任何本地端口**；拔掉网线或防火墙全禁，AI 重排体验分毫不减。
- **输入数据永不出机**：你的聊天内容、工作文档、代码注释、内部术语和光标前上下文（`SurroundingText`）全部只在本地内存走一遍前向推理即释放，零云端日志、零遥测、零账号绑定。
- **本地专属记忆**：个人词频以明文可控的 WAL + 快照保存在本机 `~/.local/share/shuangpin/`，支持从 Fcitx / SunPinyin / IBus / Rime 无损迁移，且绝不改动旧输入法配置。

### 2. 极致性能：226 万词库亚毫秒解码，AI 重排热路径 0 堆分配
- **自研 `SHPBIND1` `mmap` 二进制词库**：双数组 Trie + 倒排索引 + 283 KiB Bitset 分段 Bigram 索引 + 无损上界剪枝 Viterbi Beam Search。
  - **226.5 万词冷启动仅 `1.93 ms`**，逐键解码 **Mean `0.16 ms` / P99 `0.58 ms`**。
- **纯 C99 INT8 因果 GPT-2 推理引擎**（[`models/gpt2_c99/`](models/gpt2_c99/)）：
  - **零 Python / 零 PyTorch / 零 ONNX / 零热路径 `malloc`**（经 `--wrap=malloc` 实测 `0 allocs / 0 frees`）。
  - 手写 **AVX2 INT8×INT8（`vpmaddubsw` + `vpmaddwd`）** 矩阵乘 + `c_mlp` 256 维分块量化 + 单并行域 8 线程 OpenMP + **最长公共前缀增量 KV-Cache**。
  - 相比 Masked-LM（BERT/RoBERTa），单向因果 GPT-2 天然贴合输入法“已知上文预测下文”的分布，彻底消除 `[SEP]` 句尾偏置。

### 3. 硬性防卡顿保护：永远不卡键盘
- 内置非阻塞 **超时熔断 + 三态断路器（`Closed / Open / HalfOpen`）**，支持逐键（`per_key`）与停顿（`pause`）两种触发模式。
- 即便后台编译跑满 CPU、AI 推理超过预算（默认 `25 ms`），立即无感降级回纯 Go 基础排序，**绝不阻塞按键输入**。

### 4. 克制干净的候选体验
- **拒绝刷屏**：完整输入 N 个音节只出 N 字词与前字回退，不会把 `问题是 / 问题吗 / 问题吧 / 问题请` 塞满第一页；合成句候选自动按词干去重，常用首字无需狂翻页。
- **内置 7 套双拼方案**：微软（`ms`）、自然码（`ziranma`）、小鹤（`xiaohe`）、紫光（`ziguang`）、智能 ABC（`abc`）、中文之星（`zwzx`）、拼音加加（`pyjj`），完整支持零声母与分号韵母（`ing`）。

### 5. 一核三吃：IBus / Fcitx 4 / Fcitx 5 全支持 + 可插拔 AI 生态
- 核心引擎通过统一 C-Shared 桥接库 `libxiapin.so`（[`include/xiapin_bridge.h`](include/xiapin_bridge.h)）同时服务三大框架：
  - **IBus**：纯 Go 原生实现 `org.freedesktop.IBus.Engine`（[`frontend/ibus/`](frontend/ibus/)），共存式安装零侵入。
  - **Fcitx 4**：极薄 C99 插件（[`frontend/fcitx4/`](frontend/fcitx4/)），进程内直调 `libxiapin.so`。
  - **Fcitx 5**：极薄 C++17 `InputMethodEngineV2` 插件（[`frontend/fcitx5/`](frontend/fcitx5/)）。
- **开放 AI 接入接口**：除内置 C99 GPT-2 / RoBERTa 引擎外，还开放 C99 ABI（[`include/ime_reranker.h`](include/ime_reranker.h)）与本地 UDS/HTTP JSON 协议，方便接入 `llama.cpp`、ONNX Runtime 或自定义模型，详见 [`docs/ai_integration.md`](docs/ai_integration.md)。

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
| **端到端全链路（Go 解码 + GPT-2）** | 135 键 Mean / P99 / 熔断率 | **`1.36 ms` / `2.84 ms` / `0.00%`** |
| **上下文消歧评测集**（36 题 `rerank_eval`） | Top-1 / Top-3 准确率 | **`86.1%` (31/36) / `91.7%` (33/36)** |
| **热路径堆内存分配**（C99 推理） | `malloc` / `free` | **`0` / `0`** |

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

## 安装指南

### 方式一：下载预编译发行包（推荐，免装 Go/GCC）

从 GitHub Releases 下载对应版本（或本地运行 `make package` 生成至 `dist/v0.1.0/`）：

#### Debian / Ubuntu / Linux Mint（`.deb`）
```bash
sudo apt install ./xiapin_0.1.0_amd64.deb

# 解压 226 万词库与本地 INT8 GPT-2 模型（也支持自行从源码编译/导出）
mkdir -p ~/.local/share/shuangpin ~/.config/shuangpin
tar -xzf xiapin-data-rime-ice-v0.1.0.tar.gz --strip-components=1 -C ~/.local/share/shuangpin --wildcards '*/shuangpin.dict'
tar -xzf xiapin-model-gpt2-zh-q8-v0.1.0.tar.gz --strip-components=1 -C ~/.local/share/shuangpin --wildcards '*/gpt2_distil_zh_q8.bin'
cp /usr/share/doc/xiapin/config.example.json ~/.config/shuangpin/config.json
```
- **Fcitx 4 用户**：执行 `fcitx -r`，在 `fcitx-configtool` 中添加 **「虾拼双拼 (XiaPin)」**。
- **IBus 用户**：执行 `ibus-daemon -drx && ibus engine xiapin`。

#### 通用 Linux 便携包（`.tar.gz`）
```bash
tar -xzf xiapin-v0.1.0-linux-amd64.tar.gz
cd xiapin-v0.1.0-linux-amd64
./install.sh --ibus     # 或 --fcitx4 / --all
```

---

### 方式二：从源码编译

#### 1. 编译词库（推荐融合 `iDvel/rime-ice` 现代大词库）
```bash
make build

# 下载雾凇拼音词库并融合编译（约 226.5 万词）
mkdir -p data/rime-ice
for f in 8105.dict.yaml 41448.dict.yaml base.dict.yaml ext.dict.yaml others.dict.yaml tencent.dict.yaml; do
  curl -fsSL "https://raw.githubusercontent.com/iDvel/rime-ice/main/cn_dicts/$f" -o "data/rime-ice/$f"
done
./bin/dictbuild -out data/shuangpin.dict -rime-dir data/rime-ice
```

#### 2. 导出本地 INT8 GPT-2 模型（仅需 `python3 + numpy`，无需 PyTorch）
```bash
mkdir -p data/models/gpt2_distil_zh
for f in config.json vocab.txt pytorch_model.bin; do
  curl -fsSL "https://huggingface.co/uer/gpt2-distil-chinese-cluecorpussmall/resolve/main/$f" \
    -o "data/models/gpt2_distil_zh/$f"
done
python3 tools/export_gpt2.py
install -Dm644 data/models/gpt2_distil_zh_q8.bin ~/.local/share/shuangpin/gpt2_distil_zh_q8.bin
```

#### 3. 按框架编译与安装
```bash
# IBus（带本地 INT8 GPT-2；纯 Go 无 AI 版用 make build）
make gpt2 && make install && ./scripts/restart-ibus.sh && ibus engine xiapin

# Fcitx 4（需先 sudo apt install fcitx-libs-dev）
make fcitx4 && make -C frontend/fcitx4 install

# Fcitx 5（需先 sudo apt install libfcitx5core-dev cmake）
make fcitx5 && sudo cmake --install frontend/fcitx5/build
install -Dm755 bin/libxiapin.so ~/.local/lib/libxiapin.so && fcitx5 -r
```

#### 4. 一键迁移旧输入法个人词库（可选，只读不破坏原配置）
```bash
./bin/migrate -out ~/.local/share/shuangpin
```

---

## 配置说明（`~/.config/shuangpin/config.json`）

完整示例见 [`config/config.example.json`](config/config.example.json)：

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

- **可选双拼方案**：`ms`（微软）、`ziranma`（自然码）、`xiaohe`（小鹤）、`ziguang`（紫光）、`abc`（智能 ABC）、`zwzx`（中文之星）、`pyjj`（拼音加加）。
- **常用快捷键**：左 `Shift` 单击或 `Ctrl+Space` 切中/英，`-` / `=` 翻页，`Ctrl+Delete` 删除当前选中用户词条。

---

## 命令行调试与压测

无需切桌面输入法，直接在终端即可验证候选排序、得分拆解（词频 / Bigram / 用户词频 / AI Rerank）与微秒耗时：

```bash
# 单次测试（加载真实配置与个人词库，单次只读不写入）
./bin/ime-cli -config ~/.config/shuangpin/config.json -userdb ~/.local/share/shuangpin \
  -context "他的死穴也恰好藏在这三条" -keys "gsli"

# 对比关闭 AI 时的基础排序
./bin/ime-cli -config ~/.config/shuangpin/config.json -rerank-mode noop \
  -context "他的死穴也恰好藏在这三条" -keys "gsli"

# 交互式 REPL（输入 "上下文|双拼按键" 连续调试）
./bin/ime-cli -config ~/.config/shuangpin/config.json

# 运行全套测试、基准压测与打包
make test
make -C models/gpt2_c99 test
make test-cbridge
make bench
make package
```

---

## 目录结构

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
└── docs/                 # AI 接入架构文档 (ai_integration.md)
```

## License

[MIT](LICENSE)
