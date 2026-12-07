#!/usr/bin/env python3
"""
Export HuggingFace GPT2LMHeadModel (uer/gpt2-distil-chinese-cluecorpussmall)
to a compact, 64-byte aligned, per-row INT8-quantized binary ("GPT2Q801")
for pure C99 AVX2 + KV-Cache inference (~57 MiB).

Binary layout ("GPT2Q801"):
  Header (64 bytes, little-endian):
    0..8   : magic "GPT2Q801"
    8..12  : uint32 vocab_size (21128)
    12..16 : uint32 hidden_size (768)
    16..20 : uint32 inter_size (3072)
    20..24 : uint32 num_layers (6)
    24..28 : uint32 num_heads (12)
    28..32 : uint32 max_pos (128)
    32..36 : uint32 bos_id (101 = [CLS])
    36..40 : uint32 unk_id (100 = [UNK])
    40..44 : uint32 char_map_count
    44..64 : reserved zeros

  Char lookup table (char_map_count * 8 bytes, padded to 64B):
    sorted ascending by Unicode codepoint: struct { uint32_t cp; uint32_t id; }

  Quantized Matrix Block helper (each padded to 64B):
    - scales: float32[rows]
    - data:   int8[rows * cols]

  Payload sections (each section starts 64-byte aligned):
    - wte_q8: Q8Mat(V, H)       (tied with lm_head.weight)
    - wpe_f32: float32[max_pos, H]
    - For layer l = 0..num_layers-1:
        ln1_w[H], ln1_b[H]       (float32)
        c_attn_b[3*H]            (float32)
        c_attn_q8: Q8Mat(3*H, H)
        c_proj_b[H]              (float32)
        c_proj_q8: Q8Mat(H, H)
        ln2_w[H], ln2_b[H]       (float32)
        c_fc_b[I]                (float32)
        c_fc_q8:   Q8Mat(I, H)
        c_mlp_b[H]               (float32)
        c_mlp_q8:  Q8Mat(H, I)
    - ln_f_w[H], ln_f_b[H]       (float32)
"""
import json
import math
import os
import struct
import sys
import numpy as np

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import export_roberta as er


def quantize_rowwise_q8(mat_2d):
    """Symmetric per-row INT8 quantization: row ≈ scale * q8."""
    mat = np.ascontiguousarray(mat_2d, dtype=np.float32)
    max_abs = np.max(np.abs(mat), axis=1)
    scales = np.where(max_abs > 1e-12, max_abs / 127.0, 1.0).astype("<f4")
    q = np.rint(mat / scales[:, None]).clip(-127, 127).astype(np.int8)
    return scales, q


def pad64(f):
    cur = f.tell()
    pad = (64 - (cur % 64)) % 64
    if pad:
        f.write(b"\x00" * pad)


def write_f32(f, *arrs):
    pad64(f)
    for a in arrs:
        f.write(np.ascontiguousarray(a, dtype="<f4").tobytes())


def write_q8(f, mat_2d):
    scales, q = quantize_rowwise_q8(mat_2d)
    pad64(f)
    f.write(scales.tobytes())
    pad64(f)
    f.write(q.tobytes())
    return scales, q


def export_gpt2(model_dir, out_path, max_pos=128):
    cfg = json.load(open(os.path.join(model_dir, "config.json"), "r", encoding="utf-8"))
    V = int(cfg["vocab_size"])
    H = int(cfg["n_embd"])
    I = int(cfg["n_inner"] or (4 * H))
    L = int(cfg["n_layer"])
    heads = int(cfg["n_head"])
    bos_id = int(cfg.get("bos_token_id", 101))

    vocab, char_pairs, specials = er.build_char_map(os.path.join(model_dir, "vocab.txt"))
    assert len(vocab) == V
    unk_id = specials["unk"]

    sd = er.load_state_dict(os.path.join(model_dir, "pytorch_model.bin"))

    header = struct.pack(
        "<8s9I20x",
        b"GPT2Q801",
        V,
        H,
        I,
        L,
        heads,
        max_pos,
        bos_id,
        unk_id,
        len(char_pairs),
    )
    assert len(header) == 64

    deq = {}
    with open(out_path, "wb") as f:
        f.write(header)
        for cp, tid in char_pairs:
            f.write(struct.pack("<II", cp, tid))

        s, q = write_q8(f, sd["transformer.wte.weight"])
        deq["wte"] = q.astype(np.float32) * s[:, None]

        wpe = sd["transformer.wpe.weight"][:max_pos].astype("<f4")
        write_f32(f, wpe)
        deq["wpe"] = wpe

        for l in range(L):
            p = f"transformer.h.{l}"
            write_f32(f, sd[f"{p}.ln_1.weight"], sd[f"{p}.ln_1.bias"], sd[f"{p}.attn.c_attn.bias"])
            s, q = write_q8(f, sd[f"{p}.attn.c_attn.weight"].T)
            deq[f"h.{l}.c_attn_w"] = q.astype(np.float32) * s[:, None]

            write_f32(f, sd[f"{p}.attn.c_proj.bias"])
            s, q = write_q8(f, sd[f"{p}.attn.c_proj.weight"].T)
            deq[f"h.{l}.c_proj_w"] = q.astype(np.float32) * s[:, None]

            write_f32(f, sd[f"{p}.ln_2.weight"], sd[f"{p}.ln_2.bias"], sd[f"{p}.mlp.c_fc.bias"])
            s, q = write_q8(f, sd[f"{p}.mlp.c_fc.weight"].T)
            deq[f"h.{l}.c_fc_w"] = q.astype(np.float32) * s[:, None]

            write_f32(f, sd[f"{p}.mlp.c_proj.bias"])
            s, q = write_q8(f, sd[f"{p}.mlp.c_proj.weight"].T)
            deq[f"h.{l}.c_mlp_w"] = q.astype(np.float32) * s[:, None]

        write_f32(f, sd["transformer.ln_f.weight"], sd["transformer.ln_f.bias"])

    size_mb = os.path.getsize(out_path) / (1024 * 1024)
    print(f"Exported {out_path} ({size_mb:.2f} MiB, char_map={len(char_pairs)}, L={L}, H={H}, I={I}, V={V})")
    return sd, deq, vocab, bos_id, unk_id


def gelu_new(x):
    return 0.5 * x * (1.0 + np.tanh(0.7978845608028654 * (x + 0.044715 * (x ** 3))))


def layer_norm(x, w, b, eps=1e-5):
    mean = x.mean(axis=-1, keepdims=True)
    var = ((x - mean) ** 2).mean(axis=-1, keepdims=True)
    return (x - mean) / np.sqrt(var + eps) * w + b


def verify_q8_numpy(sd, deq, vocab, bos_id, unk_id):
    char2id = {tok: i for i, tok in enumerate(vocab) if len(tok) == 1}

    def forward_last_logp(ids):
        seq = len(ids)
        x = deq["wte"][ids] + deq["wpe"][:seq]
        mask = np.triu(np.full((seq, seq), -1e9, dtype=np.float32), k=1)
        for l in range(6):
            p = f"transformer.h.{l}"
            h = layer_norm(x, sd[f"{p}.ln_1.weight"], sd[f"{p}.ln_1.bias"])
            qkv = h @ deq[f"h.{l}.c_attn_w"].T + sd[f"{p}.attn.c_attn.bias"]
            q, k, v = np.split(qkv, 3, axis=-1)
            q = q.reshape(seq, 12, 64).transpose(1, 0, 2)
            k = k.reshape(seq, 12, 64).transpose(1, 0, 2)
            v = v.reshape(seq, 12, 64).transpose(1, 0, 2)
            att = er.softmax((q @ k.transpose(0, 2, 1)) / 8.0 + mask, axis=-1)
            ctx = (att @ v).transpose(1, 0, 2).reshape(seq, 768)
            x = x + (ctx @ deq[f"h.{l}.c_proj_w"].T + sd[f"{p}.attn.c_proj.bias"])

            h2 = layer_norm(x, sd[f"{p}.ln_2.weight"], sd[f"{p}.ln_2.bias"])
            ff = gelu_new(h2 @ deq[f"h.{l}.c_fc_w"].T + sd[f"{p}.mlp.c_fc.bias"])
            x = x + (ff @ deq[f"h.{l}.c_mlp_w"].T + sd[f"{p}.mlp.c_proj.bias"])
        h_last = layer_norm(x[-1:], sd["transformer.ln_f.weight"], sd["transformer.ln_f.bias"])[0]
        logits = deq["wte"] @ h_last
        m = logits.max()
        logp = logits - m - np.log(np.exp(logits - m).sum())
        return logp

    def score_cands(prefix, cands):
        base_ids = [bos_id] + [char2id.get(ch.lower(), unk_id) for ch in prefix[-48:]]
        lp0 = forward_last_logp(base_ids)
        step1_cache = {}
        out = []
        for c in cands:
            cids = [char2id.get(ch.lower(), unk_id) for ch in c]
            s = float(lp0[cids[0]])
            if len(cids) >= 2:
                if cids[0] not in step1_cache:
                    step1_cache[cids[0]] = forward_last_logp(base_ids + [cids[0]])
                s += float(step1_cache[cids[0]][cids[1]])
            out.append((c, s / min(len(cids), 2)))
        return out

    tests = [
        ("比如人的姓名，我先输入姓名然后", ["再", "在", "载"]),
        ("比如人的姓名，我先输入姓名然后再", ["在", "再", "载"]),
        ("比如人的姓名，我先输入", ["姓", "性", "行", "星"]),
        ("帮我发一封", ["邮件", "右键", "右肩", "油煎"]),
        ("我想喝一杯", ["奶茶", "乃查", "耐插"]),
        ("打开一个", ["文件", "稳健", "问卷"]),
        ("人工智能", ["模型", "模拟", "魔性"]),
        ("把这行代码", ["提交", "体教", "踢脚"]),
        ("今天天气", ["真好", "正好", "针号"]),
        ("服务器没有", ["响应", "响声", "香影"]),
    ]
    print("\n=== Q8 GPT-2-Distil-Chinese Exact Autoregressive Log-Prob Check ===")
    for ctx, cands in tests:
        scored = score_cands(ctx, cands)
        best = max(scored, key=lambda x: x[1])[0]
        detail = ", ".join(f"{c}:{sc:.2f}" for c, sc in scored)
        print(f"  ctx={ctx!r:18s} -> best={best:2s} | {detail}")


if __name__ == "__main__":
    model_dir = sys.argv[1] if len(sys.argv) > 1 else "data/models/gpt2_distil_zh"
    out_path = sys.argv[2] if len(sys.argv) > 2 else "data/models/gpt2_distil_zh_q8.bin"
    sd, deq, vocab, bos_id, unk_id = export_gpt2(model_dir, out_path)
    verify_q8_numpy(sd, deq, vocab, bos_id, unk_id)
