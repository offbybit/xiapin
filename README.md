# 虾拼 (XiaPin) 🦐 — Linux 离线 AI 双拼输入法

> 专为 **Linux 桌面**（IBus / Fcitx 4 / Fcitx 5）打造的中文双拼输入法：**有 AI 的理解力，没有云输入法的偷窥。**

[![Platform: Linux](https://img.shields.io/badge/Platform-Linux%20(IBus%20%7C%20Fcitx4%20%7C%20Fcitx5)-green.svg)](#安装方法)
[![100% Offline AI](https://img.shields.io/badge/Privacy-100%25%20Offline%20%7C%20No%20Network-brightgreen.svg)](#特点)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**虾拼（XiaPin）** 是一款专为 Linux 桌面设计的**中文双拼输入法**（内置微软、自然码、小鹤、紫光、智能 ABC、中文之星、拼音加加 7 套双拼方案），支持 Ubuntu、Debian、Linux Mint、Arch 等主流发行版。

---

## 特点

### 1. 用 AI，但绝不联网：真正的隐私安全
- **100% 离线运行**：不需要账号、不发任何网络请求，拔掉网线或防火墙全禁照样满血运行。
- **输入内容永不出机**：你的聊天记录、工作文档、代码注释和个人词库全部留在本地，零云端上传、零遥测。
- **开箱即用，无需折腾环境**：不需要安装 Python、显卡驱动或任何额外 AI 运行环境。

### 2. 看得懂上下文，选词更准、还能自动续写
- **根据上下文智能选词**：同样敲一组双拼，会根据你前面刚打完的句子自动挑对词，大幅减少翻页：

| 前文内容 | 双拼按键（微软） | 普通输入法常选 | **虾拼** |
| :--- | :---: | :---: | :---: |
| `他的死穴也恰好藏在这三条` | `gsli` | ~~公里~~ | **公理** |
| `今天跑了五` | `gsli` | 公里 | **公里** |
| `比如人的姓名，我先输入姓名然后` | `zl` | ~~在~~ | **再** |
| `比如人的姓名，我先输入姓名然后再` | `zl` | 在 | **在** |
| `比如人的姓名，我先输入` | `x;` | ~~性~~ | **姓** |
| `帮我发一封` | `ybjm` | ~~右键~~ | **邮件** |

- **像手机一样的上下文联想续写**：开启后，选完一个词浮窗不消失（带一个极小的 `✦` 标记），自动给出下一词候选（例如打完 `不好` 直接出 `意思 / 吃 / 用 / 看`，打完 `非常` 直接出 `好 / 好的 / 喜欢 / 不错`）。想选直接按数字或空格，不想选继续打双拼立即切换，按 `Esc` 随时关掉浮窗。

### 3. 兼容主流 Linux 输入法框架，平滑迁移
- **支持 IBus / Fcitx 4 / Fcitx 5**：与系统原有输入法和平共存，不破坏你原来的输入法配置。
- **内置 7 套双拼方案 + 226 万大词库**：微软（`ms`）、自然码（`ziranma`）、小鹤（`xiaohe`）、紫光（`ziguang`）、智能 ABC（`abc`）、中文之星（`zwzx`）、拼音加加（`pyjj`）。
- **无损迁移旧词库**：支持一键导入你原来在 Fcitx / SunPinyin / IBus / Rime 中积累的个人词频。

---

## 安装方法

前往 [Releases](../../releases) 页面下载最新版本的安装包、词库包和离线 AI 模型包。

### 方式一：Debian / Ubuntu / Linux Mint（推荐 `.deb`）

```bash
# 1. 安装主程序
sudo apt install ./xiapin_0.1.1_amd64.deb

# 2. 解压词库和离线 AI 模型到用户目录
mkdir -p ~/.local/share/xiapin ~/.config/xiapin
tar -xzf xiapin-data-rime-ice-v0.1.1.tar.gz --strip-components=1 -C ~/.local/share/xiapin --wildcards '*/shuangpin.dict'
tar -xzf xiapin-model-gpt2-zh-q8-v0.1.1.tar.gz --strip-components=1 -C ~/.local/share/xiapin --wildcards '*/gpt2_distil_zh_q8.bin'

# 3. 复制默认配置文件
cp /usr/share/doc/xiapin/config.example.json ~/.config/xiapin/config.json
```

安装完成后按你使用的桌面框架启用：
- **Fcitx 4**：运行 `fcitx -r`，然后打开 `fcitx-configtool`，点击左下角 `+` 添加 **「虾拼 (XiaPin)」**。
- **IBus**：运行 `ibus-daemon -drx && ibus engine xiapin`（或在系统输入源设置中添加「虾拼」）。

---

### 方式二：通用 Linux 压缩包（`.tar.gz`）

```bash
tar -xzf xiapin-v0.1.1-linux-amd64.tar.gz
cd xiapin-v0.1.1-linux-amd64

# 按你的框架选择安装：--ibus / --fcitx4 / --all
./install.sh --ibus
```
然后同样将下载的 `shuangpin.dict` 和 `gpt2_distil_zh_q8.bin` 解压放入 `~/.local/share/xiapin/` 即可。

---

## 配置与常用快捷键

配置文件位于 `~/.config/xiapin/config.json`：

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
    "base_weight": 0.75,
    "rerank_weight": 1.6,
    "model_path": "~/.local/share/xiapin/gpt2_distil_zh_q8.bin"
  },
  "predict": {
    "enabled": true,
    "max_candidates": 4,
    "commit_on_space": true,
    "select_modifier": "alt",
    "icon": "✦"
  }
}
```

- **切换双拼方案**：把 `"scheme": { "name": "ms" }` 改成 `xiaohe`（小鹤）、`ziranma`（自然码）、`ziguang`（紫光）、`abc`、`zwzx`、`pyjj`。
- **开启/关闭上屏后联想续写**：可在 Fcitx 托盘右键菜单一键开关「智能联想」，或在配置菜单 / `"predict"` 中调整 `enabled`、`max_candidates`、`commit_on_space` 和 `select_modifier`（默认 `"alt"`，即联想时按主键盘数字 `0~9` 直接输入数字，用 `Space` / `↑↓` 或 `Alt+1~4` 选联想词）。
- **常用快捷键**：
  - `左 Shift` 单击 / `Ctrl+Space`：切换中英文
  - `Space` / `1~7`：拼字选词上屏（联想浮窗时默认用 `Space` / `Alt+1~4` 选词，主键盘数字 `0~9` 直接输入数字）
  - `-` / `=` 或 `PgUp` / `PgDn`：翻页
  - `Esc`：清空当前输入或关闭联想浮窗
  - `Ctrl+Delete`：删除当前选中的用户自造词
- **迁移旧输入法个人词库**（可选，只读不修改原配置）：
  ```bash
  xiapin-migrate -out ~/.local/share/xiapin
  ```

---

## 技术文档与源码编译

如果你对底层架构、性能基准、源码编译、命令行调试或接入自定义本地模型感兴趣，请查看：

- 开发者与技术文档：[`docs/development.md`](docs/development.md)
- 本地 AI 扩展接入文档：[`docs/ai_integration.md`](docs/ai_integration.md)

## License

[MIT](LICENSE)
