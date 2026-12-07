#!/usr/bin/env python3
"""
Export HuggingFace BertForMaskedLM (uer/chinese_roberta_L-4_H-256) pytorch_model.bin + vocab.txt
to a flat, 64-byte aligned mmap-friendly binary file for pure C99 inference (no PyTorch required).

Binary format ("ROBM0001"):
  Header (64 bytes, little-endian):
    0..8   : magic "ROBM0001"
    8..12  : uint32 vocab_size (21128)
    12..16 : uint32 hidden_size (256)
    16..20 : uint32 intermediate_size (1024)
    20..24 : uint32 num_layers (4)
    24..28 : uint32 num_heads (4)
    28..32 : uint32 max_pos (512)
    32..36 : uint32 cls_id (101)
    36..40 : uint32 sep_id (102)
    40..44 : uint32 mask_id (103)
    44..48 : uint32 unk_id (100)
    48..52 : uint32 char_map_count (sorted (uint32 codepoint, uint32 token_id) pairs)
    52..64 : reserved zeros

  Char lookup table (char_map_count * 8 bytes, padded to 64-byte alignment):
    sorted ascending by Unicode codepoint: struct { uint32_t cp; uint32_t id; }

  FP32 weights (contiguous, little-endian float32):
    - word_embeddings:      [V, H]   (also tied as MLM decoder weight)
    - position_embeddings:  [max_pos, H]  (with token_type_embeddings[0] pre-added!)
    - emb_ln_w, emb_ln_b:   [H], [H]
    - For layer l in 0..num_layers-1:
        q_w [H, H], q_b [H]
        k_w [H, H], k_b [H]
        v_w [H, H], v_b [H]
        o_w [H, H], o_b [H]
        attn_ln_w [H], attn_ln_b [H]
        ff1_w [I, H], ff1_b [I]
        ff2_w [H, I], ff2_b [H]
        ff_ln_w [H], ff_ln_b [H]
    - mlm_dense_w [H, H], mlm_dense_b [H]
    - mlm_ln_w [H], mlm_ln_b [H]
    - mlm_bias [V]
"""
import io
import json
import os
import pickle
import struct
import sys
import zipfile
from collections import OrderedDict
import numpy as np


class StorageRef:
    def __init__(self, key, dtype, size):
        self.key = key
        self.dtype = dtype
        self.size = size


class TensorMeta:
    def __init__(self, storage, offset, shape, stride):
        self.storage = storage
        self.offset = offset
        self.shape = shape
        self.stride = stride


def rebuild_tensor_v2(storage, offset, shape, stride, *args):
    return TensorMeta(storage, offset, shape, stride)


class TorchZipUnpickler(pickle.Unpickler):
    def persistent_load(self, saved_id):
        _, stype, key, _loc, size = saved_id
        return StorageRef(key, stype.__name__ if hasattr(stype, "__name__") else str(stype), size)

    def find_class(self, module, name):
        if name == "_rebuild_tensor_v2":
            return rebuild_tensor_v2
        if module == "collections" and name == "OrderedDict":
            return OrderedDict
        return type(name, (), {})


def load_state_dict(bin_path):
    with zipfile.ZipFile(bin_path, "r") as zf:
        names = zf.namelist()
        pkl_name = [n for n in names if n.endswith("data.pkl")][0]
        prefix = pkl_name[: -len("data.pkl")]
        sd = TorchZipUnpickler(io.BytesIO(zf.read(pkl_name))).load()
        arrays = {}
        for k, v in sd.items():
            if not isinstance(v, TensorMeta):
                continue
            if v.storage.dtype != "FloatStorage":
                continue
            raw = zf.read(f"{prefix}data/{v.storage.key}")
            arr = np.frombuffer(raw, dtype="<f4")
            n = 1
            for d in v.shape:
                n *= d
            arr = arr[v.offset : v.offset + n].reshape(v.shape).copy()
            arrays[k] = arr
    return arrays


def build_char_map(vocab_path):
    with open(vocab_path, "r", encoding="utf-8") as f:
        vocab = [line.rstrip("\r\n") for line in f]
    pairs = []
    seen = set()
    for idx, tok in enumerate(vocab):
        if len(tok) == 1:
            cp = ord(tok)
            if cp not in seen:
                seen.add(cp)
                pairs.append((cp, idx))
    pairs.sort(key=lambda x: x[0])
    specials = {
        "cls": vocab.index("[CLS]"),
        "sep": vocab.index("[SEP]"),
        "mask": vocab.index("[MASK]"),
        "unk": vocab.index("[UNK]"),
    }
    return vocab, pairs, specials


def export_model(model_dir, out_path):
    cfg = json.load(open(os.path.join(model_dir, "config.json"), "r", encoding="utf-8"))
    V = int(cfg["vocab_size"])
    H = int(cfg["hidden_size"])
    I = int(cfg["intermediate_size"])
    L = int(cfg["num_hidden_layers"])
    heads = int(cfg["num_attention_heads"])
    max_pos = int(cfg["max_position_embeddings"])

    vocab, char_pairs, specials = build_char_map(os.path.join(model_dir, "vocab.txt"))
    assert len(vocab) == V, f"vocab len {len(vocab)} != {V}"

    sd = load_state_dict(os.path.join(model_dir, "pytorch_model.bin"))

    # Pre-fold token_type_embeddings[0] into position_embeddings since IME single-segment uses segment 0.
    pos_emb = sd["bert.embeddings.position_embeddings.weight"] + sd["bert.embeddings.token_type_embeddings.weight"][0:1, :]

    tensors = [
        sd["bert.embeddings.word_embeddings.weight"],
        pos_emb.astype("<f4"),
        sd["bert.embeddings.LayerNorm.weight"],
        sd["bert.embeddings.LayerNorm.bias"],
    ]
    for l in range(L):
        p = f"bert.encoder.layer.{l}"
        tensors.extend([
            sd[f"{p}.attention.self.query.weight"],
            sd[f"{p}.attention.self.query.bias"],
            sd[f"{p}.attention.self.key.weight"],
            sd[f"{p}.attention.self.key.bias"],
            sd[f"{p}.attention.self.value.weight"],
            sd[f"{p}.attention.self.value.bias"],
            sd[f"{p}.attention.output.dense.weight"],
            sd[f"{p}.attention.output.dense.bias"],
            sd[f"{p}.attention.output.LayerNorm.weight"],
            sd[f"{p}.attention.output.LayerNorm.bias"],
            sd[f"{p}.intermediate.dense.weight"],
            sd[f"{p}.intermediate.dense.bias"],
            sd[f"{p}.output.dense.weight"],
            sd[f"{p}.output.dense.bias"],
            sd[f"{p}.output.LayerNorm.weight"],
            sd[f"{p}.output.LayerNorm.bias"],
        ])
    tensors.extend([
        sd["cls.predictions.transform.dense.weight"],
        sd["cls.predictions.transform.dense.bias"],
        sd["cls.predictions.transform.LayerNorm.weight"],
        sd["cls.predictions.transform.LayerNorm.bias"],
        sd["cls.predictions.bias"],
    ])

    header = struct.pack(
        "<8s11I12x",
        b"ROBM0001",
        V,
        H,
        I,
        L,
        heads,
        max_pos,
        specials["cls"],
        specials["sep"],
        specials["mask"],
        specials["unk"],
        len(char_pairs),
    )
    assert len(header) == 64

    with open(out_path, "wb") as f:
        f.write(header)
        for cp, tid in char_pairs:
            f.write(struct.pack("<II", cp, tid))
        cur = f.tell()
        pad = (64 - (cur % 64)) % 64
        if pad:
            f.write(b"\x00" * pad)
        for t in tensors:
            f.write(np.ascontiguousarray(t, dtype="<f4").tobytes())

    size_mb = os.path.getsize(out_path) / (1024 * 1024)
    print(f"Exported {out_path} ({size_mb:.2f} MiB, char_map={len(char_pairs)}, layers={L}, H={H}, I={I}, V={V})")
    return sd, vocab, specials


def gelu(x):
    return 0.5 * x * (1.0 + np.vectorize(lambda v: __import__("math").erf(v / 1.4142135623730951))(x))


def layer_norm(x, w, b, eps=1e-12):
    mean = x.mean(axis=-1, keepdims=True)
    var = ((x - mean) ** 2).mean(axis=-1, keepdims=True)
    return (x - mean) / np.sqrt(var + eps) * w + b


def softmax(x, axis=-1):
    m = x.max(axis=axis, keepdims=True)
    e = np.exp(x - m)
    return e / e.sum(axis=axis, keepdims=True)


def quick_verify_numpy(sd, vocab, specials):
    char2id = {tok: i for i, tok in enumerate(vocab) if len(tok) == 1}
    import math
    erf_vec = np.vectorize(math.erf)

    def gelu_fast(x):
        return 0.5 * x * (1.0 + erf_vec(x * 0.7071067811865475))

    def score_candidates(prefix, cands):
        L_c = len(cands[0])
        ids = [specials["cls"]]
        for ch in prefix[-32:]:
            ids.append(char2id.get(ch.lower(), specials["unk"]))
        mask_start = len(ids)
        ids.extend([specials["mask"]] * L_c)
        ids.append(specials["sep"])

        seq = len(ids)
        x = sd["bert.embeddings.word_embeddings.weight"][ids] + sd["bert.embeddings.position_embeddings.weight"][:seq] + sd["bert.embeddings.token_type_embeddings.weight"][0:1]
        x = layer_norm(x, sd["bert.embeddings.LayerNorm.weight"], sd["bert.embeddings.LayerNorm.bias"])

        for l in range(4):
            p = f"bert.encoder.layer.{l}"
            q = x @ sd[f"{p}.attention.self.query.weight"].T + sd[f"{p}.attention.self.query.bias"]
            k = x @ sd[f"{p}.attention.self.key.weight"].T + sd[f"{p}.attention.self.key.bias"]
            v = x @ sd[f"{p}.attention.self.value.weight"].T + sd[f"{p}.attention.self.value.bias"]
            q = q.reshape(seq, 4, 64).transpose(1, 0, 2)
            k = k.reshape(seq, 4, 64).transpose(1, 0, 2)
            v = v.reshape(seq, 4, 64).transpose(1, 0, 2)
            att = softmax((q @ k.transpose(0, 2, 1)) / 8.0, axis=-1)
            ctx = (att @ v).transpose(1, 0, 2).reshape(seq, 256)
            ctx = ctx @ sd[f"{p}.attention.output.dense.weight"].T + sd[f"{p}.attention.output.dense.bias"]
            x = layer_norm(x + ctx, sd[f"{p}.attention.output.LayerNorm.weight"], sd[f"{p}.attention.output.LayerNorm.bias"])

            h = gelu_fast(x @ sd[f"{p}.intermediate.dense.weight"].T + sd[f"{p}.intermediate.dense.bias"])
            h = h @ sd[f"{p}.output.dense.weight"].T + sd[f"{p}.output.dense.bias"]
            x = layer_norm(x + h, sd[f"{p}.output.LayerNorm.weight"], sd[f"{p}.output.LayerNorm.bias"])

        # MLM head only at mask positions!
        xm = x[mask_start : mask_start + L_c]
        xm = gelu_fast(xm @ sd["cls.predictions.transform.dense.weight"].T + sd["cls.predictions.transform.dense.bias"])
        xm = layer_norm(xm, sd["cls.predictions.transform.LayerNorm.weight"], sd["cls.predictions.transform.LayerNorm.bias"])
        logits = xm @ sd["bert.embeddings.word_embeddings.weight"].T + sd["cls.predictions.bias"]
        # log-softmax per mask position
        m = logits.max(axis=-1, keepdims=True)
        logp = logits - m - np.log(np.exp(logits - m).sum(axis=-1, keepdims=True))

        out = []
        for c in cands:
            s = 0.0
            for i, ch in enumerate(c):
                tid = char2id.get(ch.lower(), specials["unk"])
                s += float(logp[i, tid])
            out.append((c, s / len(c)))
        return out

    tests = [
        ("今天天气", ["真好", "正好", "针号"]),
        ("帮我发一封", ["邮件", "右肩", "油煎"]),
        ("我想喝一杯", ["奶茶", "乃查", "耐插"]),
        ("打开一个", ["文件", "稳健", "问卷"]),
        ("这个系统出现", ["问题", "温题", "文体"]),
        ("明天去北京", ["出差", "除茶", "初查"]),
        ("人工智能", ["模型", "模拟", "魔性"]),
        ("把这行代码", ["提交", "体教", "踢脚"]),
    ]
    print("\n=== Numpy Real Neural Reranking Sanity Check ===")
    for ctx, cands in tests:
        scored = score_candidates(ctx, cands)
        best = max(scored, key=lambda x: x[1])[0]
        detail = ", ".join(f"{c}:{sc:.2f}" for c, sc in scored)
        print(f"  ctx={ctx!r:10s} -> best={best} | {detail}")


if __name__ == "__main__":
    model_dir = sys.argv[1] if len(sys.argv) > 1 else "data/models/roberta_l4_h256"
    out_path = sys.argv[2] if len(sys.argv) > 2 else "data/models/roberta_zh_l4_h256.bin"
    sd, vocab, specials = export_model(model_dir, out_path)
    quick_verify_numpy(sd, vocab, specials)
