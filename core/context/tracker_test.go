package context

import (
	"strings"
	"testing"

	"shuangpin/config"
)

func TestTrackerSurroundingPreferenceAndUTF8RuneIndexing(t *testing.T) {
	tr := NewTracker(config.ContextConfig{
		PreferSurrounding: true,
		RingBufferSize:    96,
		MaxSurroundingLen: 4,
	})

	tr.AppendCommitted("备胎文本")
	if got := tr.EffectivePrefix(); got != "备胎文本" {
		t.Fatalf("fallback prefix = %q, want %q", got, "备胎文本")
	}
	if snap := tr.Snapshot(); snap.Source != SourceRingBuffer || !snap.Valid {
		t.Fatalf("expected ContextRingBuffer valid, got %+v", snap)
	}

	// Multi-byte UTF-8 surrounding text; cursorPos=5 (in runes, not bytes!).
	tr.SetSurroundingText("今天天气真好啊", 5, 5)
	// MaxSurroundingLen = 4 -> 4 runes preceding cursor 5 ("今天天气真") -> "天气真好" ? Wait: 0:今 1:天 2:天 3:气 4:真 -> "天天气真"!
	if got := tr.EffectivePrefix(); got != "天天气真" {
		t.Fatalf("surrounding prefix = %q, want %q", got, "天天气真")
	}
	if snap := tr.Snapshot(); snap.Source != SourceSurrounding || !snap.Valid {
		t.Fatalf("expected ContextSurrounding valid, got %+v", snap)
	}

	// Out-of-bounds cursor clamped cleanly to [0, runeCount]
	tr.SetSurroundingText("你好世界", 999, 999)
	if got := tr.EffectivePrefix(); got != "你好世界" {
		t.Fatalf("clamped high cursor = %q, want %q", got, "你好世界")
	}
	tr.SetSurroundingText("你好世界", -5, -5)
	if got := tr.EffectivePrefix(); got != "" {
		t.Fatalf("clamped negative cursor = %q, want empty", got)
	}

	// PreferSurrounding=false falls back to ring buffer even when surrounding is valid
	tr.Reconfigure(config.ContextConfig{
		PreferSurrounding: false,
		RingBufferSize:    96,
		MaxSurroundingLen: 128,
	})
	if got := tr.EffectivePrefix(); got != "备胎文本" {
		t.Fatalf("PreferSurrounding=false got %q, want %q", got, "备胎文本")
	}
}

func TestTrackerRingBufferClampAndWrapAround(t *testing.T) {
	// Clamped below 64 -> 64
	trLow := NewTracker(config.ContextConfig{RingBufferSize: 10})
	if len(trLow.ring) != 64 {
		t.Fatalf("ring size = %d, want clamped 64", len(trLow.ring))
	}
	// Clamped above 128 -> 128
	trHigh := NewTracker(config.ContextConfig{RingBufferSize: 500})
	if len(trHigh.ring) != 128 {
		t.Fatalf("ring size = %d, want clamped 128", len(trHigh.ring))
	}
	// Default 0 -> 96
	trDef := NewTracker(config.ContextConfig{})
	if len(trDef.ring) != 96 {
		t.Fatalf("ring size = %d, want default 96", len(trDef.ring))
	}

	// Wrap-around on 64-rune ring buffer with 3-byte Chinese runes
	var sb strings.Builder
	for i := 0; i < 80; i++ {
		sb.WriteRune(rune('一' + i))
	}
	trLow.AppendCommitted(sb.String())
	got := []rune(trLow.EffectivePrefix())
	if len(got) != 64 {
		t.Fatalf("wrapped ring len = %d, want 64", len(got))
	}
	if got[0] != rune('一'+16) || got[63] != rune('一'+79) {
		t.Fatalf("unexpected ring bounds: first=%c last=%c", got[0], got[63])
	}
}

func TestTrackerPopAndClear(t *testing.T) {
	tr := NewTracker(config.ContextConfig{PreferSurrounding: true, RingBufferSize: 64})
	tr.AppendCommitted("我爱双拼")
	tr.PopRune()
	if got := tr.EffectivePrefix(); got != "我爱双" {
		t.Fatalf("after PopRune = %q, want %q", got, "我爱双")
	}

	tr.SetSurroundingText("中文测试", 3, 3) // "中文测"
	tr.PopRune()
	if got := tr.EffectivePrefix(); got != "中文" {
		t.Fatalf("surrounding after PopRune = %q, want %q", got, "中文")
	}

	tr.Clear()
	if got := tr.EffectivePrefix(); got != "" {
		t.Fatalf("after Clear = %q, want empty", got)
	}
	if snap := tr.Snapshot(); snap.Valid || snap.Source != SourceNone {
		t.Fatalf("expected invalid ContextNone after Clear, got %+v", snap)
	}
}

func TestTrackerEffectivePrefixZeroAllocs(t *testing.T) {
	tr := NewTracker(config.ContextConfig{
		PreferSurrounding: true,
		RingBufferSize:    96,
		MaxSurroundingLen: 32,
	})
	tr.SetSurroundingText("这是一段很长的中文上下文测试文本用来验证零分配切片", 15, 15)
	allocs := testing.AllocsPerRun(200, func() {
		_ = tr.EffectivePrefix()
	})
	if allocs > 0 {
		t.Fatalf("EffectivePrefix(surrounding) allocated %.2f, want 0", allocs)
	}

	tr.InvalidateSurrounding()
	tr.AppendCommitted("这是一段回退环形缓冲区文本")
	allocs = testing.AllocsPerRun(200, func() {
		_ = tr.EffectivePrefix()
	})
	if allocs > 0 {
		t.Fatalf("EffectivePrefix(ring) allocated %.2f, want 0", allocs)
	}
}
