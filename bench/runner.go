package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/reranker"
	"shuangpin/core/userdb"
)

const (
	ColdStartBudgetMs  = 50.0
	P99LatencyBudgetUs = 5000.0
)

type BenchConfig struct {
	DictPath     string
	Scheme       string
	LatencyIters int
}

type AccuracyStats struct {
	Category string   `json:"category"`
	Total    int      `json:"total"`
	Top1Hits int      `json:"top1_hits"`
	Top3Hits int      `json:"top3_hits"`
	Top1Rate float64  `json:"top1_rate"`
	Top3Rate float64  `json:"top3_rate"`
	Misses   []string `json:"misses,omitempty"`
}

type LatencyStats struct {
	Samples int     `json:"samples"`
	MinUs   float64 `json:"min_us"`
	MeanUs  float64 `json:"mean_us"`
	P50Us   float64 `json:"p50_us"`
	P95Us   float64 `json:"p95_us"`
	P99Us   float64 `json:"p99_us"`
	MaxUs   float64 `json:"max_us"`
}

type AllocStats struct {
	SequenceKeys int     `json:"sequence_keys"`
	AllocsPerKey float64 `json:"allocs_per_key"`
	BytesPerKey  float64 `json:"bytes_per_key"`
}

type UserMigrationResult struct {
	Total             int      `json:"total"`
	BaselineTop1      int      `json:"baseline_top1"`
	PostMigrationTop1 int      `json:"post_migration_top1"`
	PostReopenTop1    int      `json:"post_reopen_top1"`
	Details           []string `json:"details"`
	Passed            bool     `json:"passed"`
}

type HookVerification struct {
	RerankerNoopPassed    bool     `json:"reranker_noop_passed"`
	RerankerHookInvoked   bool     `json:"reranker_hook_invoked"`
	RerankerSawContext    string   `json:"reranker_saw_context"`
	SurroundingTextPassed bool     `json:"surrounding_text_passed"`
	Notes                 []string `json:"notes,omitempty"`
}

type Phase1Report struct {
	Scheme        string              `json:"scheme"`
	DictPath      string              `json:"dict_path"`
	DictStats     core.DictStats      `json:"dict_stats"`
	ColdStartMs   float64             `json:"cold_start_ms"`
	ColdStartPass bool                `json:"cold_start_pass"`
	Latency       LatencyStats        `json:"latency"`
	LatencyPass   bool                `json:"latency_pass"`
	Allocs        AllocStats          `json:"allocs"`
	Accuracy      []AccuracyStats     `json:"accuracy"`
	OverallTop1   float64             `json:"overall_top1"`
	OverallTop3   float64             `json:"overall_top3"`
	UserMigration UserMigrationResult `json:"user_migration"`
	Hooks         HookVerification    `json:"hooks"`
	AllPassed     bool                `json:"all_passed"`
}

func makeConfig(schemeName string) (config.Config, error) {
	cfg := config.DefaultConfig()
	if schemeName != "" {
		s, ok := config.GetScheme(schemeName)
		if !ok {
			return cfg, fmt.Errorf("unknown scheme %q", schemeName)
		}
		cfg.Scheme = s
	}
	return cfg, nil
}

func feedSequence(engine core.Engine, ctxStr string, keys string) core.Action {
	engine.Reset()
	if ctxStr != "" {
		n := len([]rune(ctxStr))
		engine.SetSurroundingText(ctxStr, n, n)
	}
	var last core.Action
	for i := 0; i < len(keys); i++ {
		b := keys[i]
		last = engine.ProcessKey(core.KeyEvent{
			Keyval: uint32(b),
			Char:   rune(b),
		})
	}
	return last
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	idx := (p / 100.0) * float64(len(sorted)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func measureColdStart(dictPath, userdbDir, scheme string) (core.Dictionary, core.UserDict, core.Engine, float64, error) {
	cfg, err := makeConfig(scheme)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = userdbDir

	start := time.Now()
	d, err := dict.Open(dictPath)
	if err != nil {
		return nil, nil, nil, 0, fmt.Errorf("dict.Open: %w", err)
	}
	u, err := userdb.Open(userdbDir)
	if err != nil {
		_ = d.Close()
		return nil, nil, nil, 0, fmt.Errorf("userdb.Open: %w", err)
	}
	eng, err := core.NewEngine(cfg, core.EngineDeps{
		Dict: d,
		User: u,
	})
	if err != nil {
		_ = u.Close()
		_ = d.Close()
		return nil, nil, nil, 0, fmt.Errorf("core.NewEngine: %w", err)
	}
	elapsedMs := float64(time.Since(start).Nanoseconds()) / 1e6
	return d, u, eng, elapsedMs, nil
}

func measurePerKeyLatency(engine core.Engine, sequences []string, iters int) LatencyStats {
	if iters < 1 {
		iters = 1
	}
	// Warmup pass
	for _, seq := range sequences {
		feedSequence(engine, "", seq)
	}

	totalKeys := 0
	for _, seq := range sequences {
		totalKeys += len(seq)
	}
	samples := make([]float64, 0, totalKeys*iters)
	var sumUs float64

	for it := 0; it < iters; it++ {
		for _, seq := range sequences {
			engine.Reset()
			for i := 0; i < len(seq); i++ {
				b := seq[i]
				ev := core.KeyEvent{Keyval: uint32(b), Char: rune(b)}
				t0 := time.Now()
				_ = engine.ProcessKey(ev)
				us := float64(time.Since(t0).Nanoseconds()) / 1000.0
				samples = append(samples, us)
				sumUs += us
			}
		}
	}

	sort.Float64s(samples)
	if len(samples) == 0 {
		return LatencyStats{}
	}
	return LatencyStats{
		Samples: len(samples),
		MinUs:   samples[0],
		MeanUs:  sumUs / float64(len(samples)),
		P50Us:   percentile(samples, 50),
		P95Us:   percentile(samples, 95),
		P99Us:   percentile(samples, 99),
		MaxUs:   samples[len(samples)-1],
	}
}

func measurePerKeyAllocs(engine core.Engine, seq string) AllocStats {
	if seq == "" {
		return AllocStats{}
	}
	events := make([]core.KeyEvent, len(seq))
	for i := 0; i < len(seq); i++ {
		events[i] = core.KeyEvent{Keyval: uint32(seq[i]), Char: rune(seq[i])}
	}
	// Warmup
	for i := 0; i < 5; i++ {
		engine.Reset()
		for _, ev := range events {
			_ = engine.ProcessKey(ev)
		}
	}

	allocs := testing.AllocsPerRun(50, func() {
		engine.Reset()
		for _, ev := range events {
			_ = engine.ProcessKey(ev)
		}
	})

	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)
	const byteRuns = 50
	for r := 0; r < byteRuns; r++ {
		engine.Reset()
		for _, ev := range events {
			_ = engine.ProcessKey(ev)
		}
	}
	runtime.ReadMemStats(&mAfter)

	totalKeys := float64(len(events))
	bytesPerSeq := float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / float64(byteRuns)

	return AllocStats{
		SequenceKeys: len(events),
		AllocsPerKey: allocs / totalKeys,
		BytesPerKey:  bytesPerSeq / totalKeys,
	}
}

func matchesCase(text string, tc EvalCase) bool {
	if text == tc.Expected {
		return true
	}
	for _, alt := range tc.Acceptable {
		if text == alt {
			return true
		}
	}
	return false
}

func evaluateAccuracy(engine core.Engine, category string, cases []EvalCase) AccuracyStats {
	stats := AccuracyStats{
		Category: category,
		Total:    len(cases),
	}
	for _, tc := range cases {
		act := feedSequence(engine, tc.Context, tc.Keys)
		top1Hit := false
		top3Hit := false
		limit := len(act.Candidates)
		if limit > 3 {
			limit = 3
		}
		for i := 0; i < limit; i++ {
			if matchesCase(act.Candidates[i].Text, tc) {
				if i == 0 {
					top1Hit = true
				}
				top3Hit = true
				break
			}
		}
		if top1Hit {
			stats.Top1Hits++
		}
		if top3Hit {
			stats.Top3Hits++
		}
		if !top3Hit {
			got := "(none)"
			if len(act.Candidates) > 0 {
				var top []string
				for i := 0; i < limit; i++ {
					top = append(top, act.Candidates[i].Text)
				}
				got = strings.Join(top, "/")
			}
			stats.Misses = append(stats.Misses, fmt.Sprintf("%s(%s): want=%s got=%s", tc.Name, tc.Keys, tc.Expected, got))
		}
	}
	if stats.Total > 0 {
		stats.Top1Rate = float64(stats.Top1Hits) / float64(stats.Total)
		stats.Top3Rate = float64(stats.Top3Hits) / float64(stats.Total)
	}
	return stats
}

func isTop1(act core.Action, want string) bool {
	return len(act.Candidates) > 0 && act.Candidates[0].Text == want
}

func verifyUserMigration(d core.Dictionary, scheme string, cases []UserBoostCase) (UserMigrationResult, error) {
	res := UserMigrationResult{Total: len(cases)}
	if len(cases) == 0 {
		res.Passed = true
		return res, nil
	}

	tmpDir, err := os.MkdirTemp("", "shuangpin-bench-userdb-*")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmpDir)

	cfg, err := makeConfig(scheme)
	if err != nil {
		return res, err
	}

	// Phase A: Baseline before userdb entries
	u1, err := userdb.Open(tmpDir)
	if err != nil {
		return res, fmt.Errorf("open userdb baseline: %w", err)
	}
	eng1, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u1})
	if err != nil {
		_ = u1.Close()
		return res, err
	}

	baselineHit := make([]bool, len(cases))
	for i, c := range cases {
		act := feedSequence(eng1, c.Context, c.Keys)
		if isTop1(act, c.Text) {
			res.BaselineTop1++
			baselineHit[i] = true
		}
	}

	// Phase B: Simulate lossless migration / frequency boost
	for _, c := range cases {
		count := c.BoostCount
		if count < 1 {
			count = 1
		}
		for k := 0; k < count; k++ {
			if err := u1.RecordCommit(c.Text, c.SyllableKey, true); err != nil {
				_ = eng1.Close()
				_ = u1.Close()
				return res, fmt.Errorf("RecordCommit(%s): %w", c.Text, err)
			}
		}
	}
	if err := u1.Flush(); err != nil {
		_ = eng1.Close()
		_ = u1.Close()
		return res, fmt.Errorf("userdb Flush: %w", err)
	}

	for _, c := range cases {
		act := feedSequence(eng1, c.Context, c.Keys)
		if isTop1(act, c.Text) {
			res.PostMigrationTop1++
		}
	}
	_ = eng1.Close()
	if err := u1.Close(); err != nil {
		return res, fmt.Errorf("userdb Close: %w", err)
	}

	// Phase C: Reopen persisted userdb to verify durability across restarts
	u2, err := userdb.Open(tmpDir)
	if err != nil {
		return res, fmt.Errorf("reopen userdb: %w", err)
	}
	defer u2.Close()
	eng2, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u2})
	if err != nil {
		return res, err
	}
	defer eng2.Close()

	for i, c := range cases {
		act := feedSequence(eng2, c.Context, c.Keys)
		top1 := ""
		var userScore float64
		var src string
		if len(act.Candidates) > 0 {
			top1 = act.Candidates[0].Text
			userScore = act.Candidates[0].Breakdown.UserFreqScore
			src = fmt.Sprintf("%d", act.Candidates[0].Source)
		}
		hit := top1 == c.Text
		if hit {
			res.PostReopenTop1++
		}
		res.Details = append(res.Details, fmt.Sprintf("%s(%s): baseline_top1=%v -> after_reopen=%q (hit=%v, user_score=%.2f, src=%s)",
			c.Text, c.Keys, baselineHit[i], top1, hit, userScore, src))
	}

	res.Passed = res.PostMigrationTop1 == res.Total && res.PostReopenTop1 == res.Total
	return res, nil
}

type probeReranker struct {
	invoked       bool
	lastCtxPrefix string
	lastRawInput  string
	lastTopK      int
}

func (p *probeReranker) Name() string { return "noop-probe" }

func (p *probeReranker) Rerank(_ context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	p.invoked = true
	p.lastCtxPrefix = req.ContextPrefix
	p.lastRawInput = req.RawInput
	p.lastTopK = req.TopK
	return dst[:0], nil
}

func verifyHooks(d core.Dictionary, scheme string) (HookVerification, error) {
	var hv HookVerification

	tmpDir, err := os.MkdirTemp("", "shuangpin-bench-hooks-*")
	if err != nil {
		return hv, err
	}
	defer os.RemoveAll(tmpDir)

	u, err := userdb.Open(tmpDir)
	if err != nil {
		return hv, err
	}
	defer u.Close()

	cfg, err := makeConfig(scheme)
	if err != nil {
		return hv, err
	}

	// 1. Verify default nil Reranker (noop) leaves RerankScore == 0
	engDefault, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u, Reranker: nil})
	if err != nil {
		return hv, err
	}
	actDefault := feedSequence(engDefault, "我想用", "udpn")
	noopScoreZero := len(actDefault.Candidates) > 0
	for _, c := range actDefault.Candidates {
		if c.Breakdown.RerankScore != 0 {
			noopScoreZero = false
			hv.Notes = append(hv.Notes, fmt.Sprintf("expected RerankScore=0 on noop, got %v for %s", c.Breakdown.RerankScore, c.Text))
			break
		}
	}
	snapDefault := engDefault.ContextSnapshot()
	_ = engDefault.Close()

	// 2. Verify SurroundingText rune-indexed slicing (cursor in middle of multi-byte UTF-8 string)
	engSurr, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u})
	if err != nil {
		return hv, err
	}
	engSurr.Reset()
	engSurr.SetSurroundingText("今天天气真不错", 4, 4) // 4 runes -> "今天天气"
	snap := engSurr.ContextSnapshot()
	surrOK := snap.Valid &&
		snap.Source == core.ContextSurrounding &&
		snap.CursorRuneOffset == 4 &&
		snap.EffectivePrefix == "今天天气" &&
		snapDefault.Valid &&
		snapDefault.EffectivePrefix == "我想用"
	if !surrOK {
		hv.Notes = append(hv.Notes, fmt.Sprintf("surrounding check failed: snap=%+v defaultSnap=%+v", snap, snapDefault))
	}
	_ = engSurr.Close()

	// 3. Verify custom Reranker hook receives ContextPrefix & TopK cleanly when enabled
	probe := &probeReranker{}
	cfgProbe := cfg
	cfgProbe.Reranker.Enabled = true
	cfgProbe.Reranker.RerankWeight = 0.0
	engProbe, err := core.NewEngine(cfgProbe, core.EngineDeps{Dict: d, User: u, Reranker: probe})
	if err != nil {
		return hv, err
	}
	_ = feedSequence(engProbe, "我想用", "udpn")
	_ = engProbe.Close()

	hv.RerankerNoopPassed = noopScoreZero
	hv.RerankerHookInvoked = probe.invoked
	hv.RerankerSawContext = probe.lastCtxPrefix
	hv.SurroundingTextPassed = surrOK
	if !probe.invoked {
		hv.Notes = append(hv.Notes, "probe Reranker was not invoked when Reranker.Enabled=true")
	} else if probe.lastCtxPrefix != "我想用" {
		hv.Notes = append(hv.Notes, fmt.Sprintf("probe Reranker saw ContextPrefix=%q, want %q", probe.lastCtxPrefix, "我想用"))
	}

	return hv, nil
}

func runPhase1Suite(cfg BenchConfig) (Phase1Report, error) {
	if cfg.Scheme == "" {
		cfg.Scheme = "ziranma"
	}
	if cfg.LatencyIters <= 0 {
		cfg.LatencyIters = 20
	}

	tmpUserDir, err := os.MkdirTemp("", "shuangpin-bench-main-userdb-*")
	if err != nil {
		return Phase1Report{}, err
	}
	defer os.RemoveAll(tmpUserDir)

	d, u, eng, coldStartMs, err := measureColdStart(cfg.DictPath, tmpUserDir, cfg.Scheme)
	if err != nil {
		return Phase1Report{}, err
	}
	defer d.Close()
	defer u.Close()
	defer eng.Close()

	report := Phase1Report{
		Scheme:        cfg.Scheme,
		DictPath:      cfg.DictPath,
		DictStats:     d.Stats(),
		ColdStartMs:   coldStartMs,
		ColdStartPass: coldStartMs < ColdStartBudgetMs,
	}

	report.Latency = measurePerKeyLatency(eng, LatencyCorpusSequences(), cfg.LatencyIters)
	report.LatencyPass = report.Latency.Samples > 0 && report.Latency.P99Us < P99LatencyBudgetUs

	report.Allocs = measurePerKeyAllocs(eng, "woxdysudpnuurufadazi")

	shortStats := evaluateAccuracy(eng, "short_words", ShortWordCases())
	zeroStats := evaluateAccuracy(eng, "zero_initial_and_jianpin", ZeroInitialAndJianpinCases())
	sentStats := evaluateAccuracy(eng, "full_sentences", SentenceCases())
	ctxStats := evaluateAccuracy(eng, "context_disambiguation", ContextCases())
	report.Accuracy = []AccuracyStats{shortStats, zeroStats, sentStats, ctxStats}

	var totalCases, totalTop1, totalTop3 int
	for _, st := range report.Accuracy {
		totalCases += st.Total
		totalTop1 += st.Top1Hits
		totalTop3 += st.Top3Hits
	}
	if totalCases > 0 {
		report.OverallTop1 = float64(totalTop1) / float64(totalCases)
		report.OverallTop3 = float64(totalTop3) / float64(totalCases)
	}

	migRes, err := verifyUserMigration(d, cfg.Scheme, UserMigrationCases())
	if err != nil {
		return report, fmt.Errorf("verifyUserMigration: %w", err)
	}
	report.UserMigration = migRes

	hooks, err := verifyHooks(d, cfg.Scheme)
	if err != nil {
		return report, fmt.Errorf("verifyHooks: %w", err)
	}
	report.Hooks = hooks

	report.AllPassed = report.ColdStartPass &&
		report.LatencyPass &&
		report.UserMigration.Passed &&
		report.Hooks.RerankerNoopPassed &&
		report.Hooks.RerankerHookInvoked &&
		report.Hooks.SurroundingTextPassed &&
		report.OverallTop3 >= 0.60

	return report, nil
}

func passLabel(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

func formatPhase1Report(r Phase1Report) string {
	var b strings.Builder
	b.WriteString("=== Shuangpin Phase 1 Acceptance & Benchmark Report ===\n")
	fmt.Fprintf(&b, "Scheme: %s | Dict: %s\n", r.Scheme, r.DictPath)
	fmt.Fprintf(&b, "DictStats: syllables=%d words=%d entries=%d bigrams=%d bytes=%.2fMB\n\n",
		r.DictStats.SyllableCount, r.DictStats.WordCount, r.DictStats.EntryCount, r.DictStats.BigramCount,
		float64(r.DictStats.FileBytes)/(1024.0*1024.0))

	fmt.Fprintf(&b, "1. Cold Start Latency: %.2f ms (budget < %.1f ms) [%s]\n\n",
		r.ColdStartMs, ColdStartBudgetMs, passLabel(r.ColdStartPass))

	fmt.Fprintf(&b, "2. Per-Key Decode Latency (%d key samples) [%s]:\n", r.Latency.Samples, passLabel(r.LatencyPass))
	fmt.Fprintf(&b, "   Min: %.1f µs | Mean: %.1f µs | P50: %.1f µs (%.3f ms) | P95: %.1f µs (%.3f ms) | P99: %.1f µs (%.3f ms, budget < 5.000 ms) | Max: %.1f µs\n\n",
		r.Latency.MinUs, r.Latency.MeanUs,
		r.Latency.P50Us, r.Latency.P50Us/1000.0,
		r.Latency.P95Us, r.Latency.P95Us/1000.0,
		r.Latency.P99Us, r.Latency.P99Us/1000.0,
		r.Latency.MaxUs)

	fmt.Fprintf(&b, "3. Per-Key Heap Allocations (%d-key sentence steady state):\n", r.Allocs.SequenceKeys)
	fmt.Fprintf(&b, "   %.2f allocs/key | %.1f B/key\n\n", r.Allocs.AllocsPerKey, r.Allocs.BytesPerKey)

	fmt.Fprintf(&b, "4. Accuracy Breakdown (Overall Top-1: %.1f%%, Top-3: %.1f%%):\n",
		r.OverallTop1*100, r.OverallTop3*100)
	for _, a := range r.Accuracy {
		fmt.Fprintf(&b, "   %-26s Top-1: %2d/%-2d (%5.1f%%) | Top-3: %2d/%-2d (%5.1f%%)\n",
			a.Category, a.Top1Hits, a.Total, a.Top1Rate*100, a.Top3Hits, a.Total, a.Top3Rate*100)
		for _, m := range a.Misses {
			fmt.Fprintf(&b, "     miss: %s\n", m)
		}
	}
	b.WriteByte('\n')

	fmt.Fprintf(&b, "5. UserDB Migration & Frequency Boost [%s]:\n", passLabel(r.UserMigration.Passed))
	fmt.Fprintf(&b, "   Baseline Top-1: %d/%d -> Post-Migration Top-1: %d/%d -> Post-Reopen Top-1: %d/%d\n",
		r.UserMigration.BaselineTop1, r.UserMigration.Total,
		r.UserMigration.PostMigrationTop1, r.UserMigration.Total,
		r.UserMigration.PostReopenTop1, r.UserMigration.Total)
	for _, d := range r.UserMigration.Details {
		fmt.Fprintf(&b, "   - %s\n", d)
	}
	b.WriteByte('\n')

	fmt.Fprintf(&b, "6. Hooks Verification:\n")
	fmt.Fprintf(&b, "   Reranker (noop default, zero delta): [%s]\n", passLabel(r.Hooks.RerankerNoopPassed))
	fmt.Fprintf(&b, "   Reranker (hook invoked, ctx=%q): [%s]\n", r.Hooks.RerankerSawContext, passLabel(r.Hooks.RerankerHookInvoked))
	fmt.Fprintf(&b, "   SurroundingText (UTF-8 rune slicing): [%s]\n", passLabel(r.Hooks.SurroundingTextPassed))
	for _, n := range r.Hooks.Notes {
		fmt.Fprintf(&b, "   note: %s\n", n)
	}
	b.WriteByte('\n')

	fmt.Fprintf(&b, "OVERALL PHASE 1 RESULT: %s\n", passLabel(r.AllPassed))
	return b.String()
}
