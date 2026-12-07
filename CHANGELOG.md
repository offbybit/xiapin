# Changelog

All notable changes to **虾拼 (XiaPin)** are documented in this file.

## [v0.1.1] - 2026-12-07

### Changes
- Unified IME display name across IBus, Fcitx 4, Fcitx 5, and install/packaging scripts to **虾拼 (XiaPin)**.
- Refined `README.md` to highlight Linux desktop focus, built-in 7 Shuangpin schemes, and 100% offline zero-network local AI privacy.
- Dynamic version injection in portable tarball `install.sh`.

## [v0.1.0] - 2026-12-07

### Highlights
- **Pure-Go Shuangpin Core**: Built-in support for 7 Shuangpin schemes (`ms`, `ziranma`, `xiaohe`, `ziguang`, `abc`, `zwzx`, `pyjj`), DAG syllable segmentation, branch-and-bound Viterbi Beam Search, SurroundingText + 96-char ring-buffer context tracking, and WAL+snapshot local UserDB.
- **2.26M-Word `SHPBIND1` Mmap Dictionary**: Double-Array Trie + bitset-indexed Bigram lookup (`cold start ~1.9 ms`, `mean 160.6 µs/key`, `P99 0.58 ms/key`), supporting `iDvel/rime-ice` compilation and lossless Fcitx / SunPinyin / IBus / Rime personal phrase migration.
- **Pure-C99 INT8 Causal GPT-2 Local Reranker**: Zero-Python, zero-PyTorch, zero-ONNX, zero-heap-alloc AVX2 INT8×INT8 + OpenMP inference engine with incremental longest-common-prefix KV-Cache (`1-char KV hit 0.001 ms`, `+2 char inc ~1.0 ms`, `2-char 6-branch ~1.8 ms`, `86.1%` Top-1 on context disambiguation benchmark) and non-blocking timeout fuse / 3-state circuit breaker.
- **Multi-Framework Linux Support**:
  - Pure-Go **IBus** engine (`org.freedesktop.IBus.XiaPin`, engine ID `xiapin`)
  - Thin C99 **Fcitx 4** addon (`fcitx-xiapin.so`) via shared `libxiapin.so`
  - Thin C++17 **Fcitx 5** addon (`libxiapin-fcitx5.so`) via shared `libxiapin.so`
- **Clean Candidate Diversity**: Suppresses unrequested longer lookahead words on complete & multi-syllable input and deduplicates near-identical synthetic Viterbi tail variants.
- **Release Packaging**: Added portable `linux-amd64` `.tar.gz` bundle, Debian/Ubuntu/Mint `.deb` package, separate dictionary/model packs, and `SHA256SUMS.txt`.
