package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shuangpin/core"
)

func findBenchDict() string {
	if env := os.Getenv("SHUANGPIN_DICT"); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env
		}
	}
	for _, p := range []string{"data/shuangpin.dict", filepath.Join("..", "data", "shuangpin.dict")} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func TestCorpusValidity(t *testing.T) {
	allGroups := [][]EvalCase{
		ShortWordCases(),
		ZeroInitialAndJianpinCases(),
		SentenceCases(),
		ContextCases(),
	}
	total := 0
	for _, grp := range allGroups {
		if len(grp) == 0 {
			t.Fatal("expected non-empty corpus group")
		}
		for _, tc := range grp {
			total++
			if tc.Name == "" || tc.Keys == "" || tc.Expected == "" {
				t.Fatalf("invalid eval case: %+v", tc)
			}
			for i := 0; i < len(tc.Keys); i++ {
				b := tc.Keys[i]
				if (b < 'a' || b > 'z') && b != ';' {
					t.Fatalf("unexpected non-shuangpin key %q in case %s", b, tc.Name)
				}
			}
		}
	}
	if total < 55 {
		t.Fatalf("expected rich corpus >= 55 cases, got %d", total)
	}
	mig := UserMigrationCases()
	if len(mig) < 4 {
		t.Fatalf("expected >= 4 user migration cases, got %d", len(mig))
	}
	for _, mc := range mig {
		if mc.Text == "" || mc.SyllableKey == "" || mc.Keys == "" || mc.BoostCount < 1 {
			t.Fatalf("invalid user migration case: %+v", mc)
		}
	}
}

func TestPercentileAndReportFormatting(t *testing.T) {
	vals := []float64{10, 20, 30, 40, 50}
	if got := percentile(vals, 0); got != 10 {
		t.Fatalf("p0 = %v, want 10", got)
	}
	if got := percentile(vals, 50); got != 30 {
		t.Fatalf("p50 = %v, want 30", got)
	}
	if got := percentile(vals, 100); got != 50 {
		t.Fatalf("p100 = %v, want 50", got)
	}

	sample := Phase1Report{
		Scheme:        "ziranma",
		DictPath:      "data/shuangpin.dict",
		ColdStartMs:   4.2,
		ColdStartPass: true,
		Latency:       LatencyStats{Samples: 100, MinUs: 10, MeanUs: 25, P50Us: 22, P95Us: 45, P99Us: 80, MaxUs: 120},
		LatencyPass:   true,
		Allocs:        AllocStats{SequenceKeys: 20, AllocsPerKey: 0, BytesPerKey: 0},
		Accuracy: []AccuracyStats{
			{Category: "short_words", Total: 25, Top1Hits: 24, Top3Hits: 25, Top1Rate: 0.96, Top3Rate: 1.0},
		},
		OverallTop1: 0.96,
		OverallTop3: 1.0,
		UserMigration: UserMigrationResult{
			Total:             5,
			BaselineTop1:      1,
			PostMigrationTop1: 5,
			PostReopenTop1:    5,
			Passed:            true,
		},
		Hooks: HookVerification{
			RerankerNoopPassed:    true,
			RerankerHookInvoked:   true,
			RerankerSawContext:    "我想用",
			SurroundingTextPassed: true,
		},
		AllPassed: true,
	}
	out := formatPhase1Report(sample)
	for _, want := range []string{
		"1. Cold Start Latency:",
		"2. Per-Key Decode Latency",
		"3. Per-Key Heap Allocations",
		"4. Accuracy Breakdown",
		"5. UserDB Migration & Frequency Boost",
		"6. Hooks Verification",
		"OVERALL PHASE 1 RESULT: PASS",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("formatted report missing %q:\n%s", want, out)
		}
	}
}

func TestPhase1Acceptance(t *testing.T) {
	dictPath := findBenchDict()
	if dictPath == "" {
		t.Skip("data/shuangpin.dict not found; run 'make dict' to run integrated Phase 1 acceptance test")
	}

	report, err := runPhase1Suite(BenchConfig{
		DictPath:     dictPath,
		Scheme:       "ziranma",
		LatencyIters: 10,
	})
	if err != nil {
		t.Fatalf("runPhase1Suite failed: %v", err)
	}
	t.Log("\n" + formatPhase1Report(report))

	if !report.ColdStartPass {
		t.Errorf("ColdStart %.2fms exceeded budget %.1fms", report.ColdStartMs, ColdStartBudgetMs)
	}
	if !report.LatencyPass {
		t.Errorf("Per-key P99 %.1fµs exceeded budget %.1fµs", report.Latency.P99Us, P99LatencyBudgetUs)
	}
	if !report.UserMigration.Passed {
		t.Errorf("UserDB migration boost failed: %+v", report.UserMigration)
	}
	if !report.Hooks.RerankerNoopPassed || !report.Hooks.RerankerHookInvoked {
		t.Errorf("Reranker hook verification failed: %+v", report.Hooks)
	}
	if !report.Hooks.SurroundingTextPassed {
		t.Errorf("SurroundingText verification failed: %+v", report.Hooks)
	}
	if !report.AllPassed {
		t.Errorf("Phase 1 overall acceptance failed (Top3=%.1f%%)", report.OverallTop3*100)
	}
}

func setupBenchEngine(b *testing.B) (core.Dictionary, core.UserDict, core.Engine, string) {
	b.Helper()
	dictPath := findBenchDict()
	if dictPath == "" {
		b.Skip("data/shuangpin.dict not found; run 'make dict' first")
	}
	tmpDir := b.TempDir()
	d, u, eng, _, err := measureColdStart(dictPath, tmpDir, "ziranma")
	if err != nil {
		b.Fatalf("setupBenchEngine: %v", err)
	}
	return d, u, eng, dictPath
}

func BenchmarkColdStart(b *testing.B) {
	dictPath := findBenchDict()
	if dictPath == "" {
		b.Skip("data/shuangpin.dict not found; run 'make dict' first")
	}
	tmpDir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d, u, eng, _, err := measureColdStart(dictPath, tmpDir, "ziranma")
		if err != nil {
			b.Fatalf("cold start: %v", err)
		}
		_ = eng.Close()
		_ = u.Close()
		_ = d.Close()
	}
}

func BenchmarkProcessKeyShort(b *testing.B) {
	d, u, eng, _ := setupBenchEngine(b)
	defer d.Close()
	defer u.Close()
	defer eng.Close()

	keys := "udpn"
	events := make([]core.KeyEvent, len(keys))
	for i := 0; i < len(keys); i++ {
		events[i] = core.KeyEvent{Keyval: uint32(keys[i]), Char: rune(keys[i])}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		eng.Reset()
		for _, ev := range events {
			_ = eng.ProcessKey(ev)
		}
	}
}

func BenchmarkProcessKeySentence(b *testing.B) {
	d, u, eng, _ := setupBenchEngine(b)
	defer d.Close()
	defer u.Close()
	defer eng.Close()

	keys := "woxdysudpnuurufadazi"
	events := make([]core.KeyEvent, len(keys))
	for i := 0; i < len(keys); i++ {
		events[i] = core.KeyEvent{Keyval: uint32(keys[i]), Char: rune(keys[i])}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		eng.Reset()
		for _, ev := range events {
			_ = eng.ProcessKey(ev)
		}
	}
}

func BenchmarkDecodeWithSurroundingContext(b *testing.B) {
	d, u, eng, _ := setupBenchEngine(b)
	defer d.Close()
	defer u.Close()
	defer eng.Close()

	keys := "udpn"
	events := make([]core.KeyEvent, len(keys))
	for i := 0; i < len(keys); i++ {
		events[i] = core.KeyEvent{Keyval: uint32(keys[i]), Char: rune(keys[i])}
	}
	ctx := "我想用"
	ctxRunes := len([]rune(ctx))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		eng.Reset()
		eng.SetSurroundingText(ctx, ctxRunes, ctxRunes)
		for _, ev := range events {
			_ = eng.ProcessKey(ev)
		}
	}
}
