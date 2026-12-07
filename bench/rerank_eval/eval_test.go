package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDatasetLoadsAtLeast30ValidCases(t *testing.T) {
	cases, err := loadDataset("dataset.json")
	if err != nil {
		t.Fatalf("loadDataset failed: %v", err)
	}
	if len(cases) < 30 {
		t.Fatalf("len(cases) = %d, want >= 30", len(cases))
	}

	seenIDs := make(map[string]bool, len(cases))
	var hasShuangpin, hasZhenhao bool
	for _, tc := range cases {
		if seenIDs[tc.ID] {
			t.Fatalf("duplicate case id %q", tc.ID)
		}
		seenIDs[tc.ID] = true
		if tc.Keys == "" || tc.Expected == "" {
			t.Fatalf("case %q missing keys or expected", tc.ID)
		}
		if len(tc.Candidates) < 2 {
			t.Fatalf("case %q has %d candidates, want >= 2", tc.ID, len(tc.Candidates))
		}
		if tc.Context == "我想用" && tc.Expected == "双拼" {
			hasShuangpin = true
		}
		if tc.Context == "今天天气" && tc.Expected == "真好" {
			hasZhenhao = true
		}
	}
	if !hasShuangpin || !hasZhenhao {
		t.Fatalf("expected core homophone disambiguation cases (双拼/真好), got shuangpin=%v zhenhao=%v",
			hasShuangpin, hasZhenhao)
	}
}

func TestNoopVsUDSHTTPPoolAndHTTPEndpoint(t *testing.T) {
	report, err := runEvaluation(EvalConfig{
		DatasetPath:  "dataset.json",
		Mode:         "all",
		TimeoutMs:    10,
		RerankWeight: 2.0,
		Iters:        2,
		PoolOnly:     true,
	})
	if err != nil {
		t.Fatalf("runEvaluation(all, pool-only) failed: %v", err)
	}

	var noopRes, udsRes, cabiRes *ModeReport
	for i := range report.Modes {
		switch report.Modes[i].Mode {
		case "noop":
			noopRes = &report.Modes[i]
		case "uds_http":
			udsRes = &report.Modes[i]
		case "c_abi":
			cabiRes = &report.Modes[i]
		}
	}
	if noopRes == nil || !noopRes.Available {
		t.Fatalf("missing available noop result: %+v", report.Modes)
	}
	if udsRes == nil || !udsRes.Available {
		t.Fatalf("missing available uds_http result: %+v", report.Modes)
	}
	if cabiRes == nil {
		t.Fatalf("expected c_abi entry in -mode all report")
	}

	if udsRes.Top1AccPct <= noopRes.Top1AccPct {
		t.Fatalf("expected uds_http Top1 (%.1f%%) > noop Top1 (%.1f%%)", udsRes.Top1AccPct, noopRes.Top1AccPct)
	}
	if udsRes.Top3AccPct <= noopRes.Top3AccPct {
		t.Fatalf("expected uds_http Top3 (%.1f%%) > noop Top3 (%.1f%%)", udsRes.Top3AccPct, noopRes.Top3AccPct)
	}
	if udsRes.Top1DeltaPct <= 0 || udsRes.Top3DeltaPct <= 0 {
		t.Fatalf("expected positive accuracy deltas, got top1=%.1f%% top3=%.1f%%", udsRes.Top1DeltaPct, udsRes.Top3DeltaPct)
	}
	if udsRes.Degradation.DegradationRatePct != 0 {
		t.Fatalf("expected 0%% degradation on healthy server, got %.2f%%", udsRes.Degradation.DegradationRatePct)
	}
	if cabiRes.Available && cabiRes.Top1AccPct <= noopRes.Top1AccPct {
		t.Fatalf("expected c_abi Top1 (%.1f%%) > noop Top1 (%.1f%%)", cabiRes.Top1AccPct, noopRes.Top1AccPct)
	}

	// Verify explicit HTTP endpoint via httptest.NewServer
	srv := httptest.NewServer(newLocalMockHandler(mockServerOptions{ModelName: "httptest-mock"}))
	defer srv.Close()

	httpReport, err := runEvaluation(EvalConfig{
		DatasetPath:  "dataset.json",
		Mode:         "uds_http",
		HTTPEndpoint: srv.URL + "/rerank",
		TimeoutMs:    20,
		RerankWeight: 2.0,
		Iters:        1,
		PoolOnly:     true,
	})
	if err != nil {
		t.Fatalf("runEvaluation(http endpoint) failed: %v", err)
	}
	if len(httpReport.Modes) != 1 || httpReport.Modes[0].Top1AccPct < 99.0 {
		t.Fatalf("unexpected httptest report: %+v", httpReport)
	}
}

func TestNoopVsUDSHTTPFullDecoderIfDictPresent(t *testing.T) {
	dictPath := "../../data/shuangpin.dict"
	if _, err := os.Stat(dictPath); err != nil {
		t.Skip("data/shuangpin.dict not built")
	}

	report, err := runEvaluation(EvalConfig{
		DictPath:     dictPath,
		DatasetPath:  "dataset.json",
		Mode:         "all",
		TimeoutMs:    10,
		RerankWeight: 2.0,
		Iters:        1,
		PoolOnly:     false,
	})
	if err != nil {
		t.Fatalf("runEvaluation(full-decoder) failed: %v", err)
	}

	var noopRes, udsRes *ModeReport
	for i := range report.Modes {
		if report.Modes[i].Mode == "noop" {
			noopRes = &report.Modes[i]
		} else if report.Modes[i].Mode == "uds_http" {
			udsRes = &report.Modes[i]
		}
	}
	if noopRes == nil || udsRes == nil {
		t.Fatalf("missing noop/uds_http modes: %+v", report.Modes)
	}
	if udsRes.Top1AccPct <= noopRes.Top1AccPct {
		t.Fatalf("full-decoder uds_http Top1 (%.1f%%) <= noop Top1 (%.1f%%)", udsRes.Top1AccPct, noopRes.Top1AccPct)
	}
	if udsRes.Top3AccPct <= noopRes.Top3AccPct {
		t.Fatalf("full-decoder uds_http Top3 (%.1f%%) <= noop Top3 (%.1f%%)", udsRes.Top3AccPct, noopRes.Top3AccPct)
	}
}

func TestInjectDelayFaultDegradationAndP99Bound(t *testing.T) {
	report, err := runEvaluation(EvalConfig{
		DatasetPath:  "dataset.json",
		Mode:         "uds_http",
		TimeoutMs:    10,
		RerankWeight: 2.0,
		Iters:        2,
		InjectDelay:  50 * time.Millisecond,
		PoolOnly:     true,
	})
	if err != nil {
		t.Fatalf("runEvaluation(inject-delay) failed: %v", err)
	}
	if len(report.Modes) != 1 {
		t.Fatalf("expected 1 mode report, got %d", len(report.Modes))
	}
	m := report.Modes[0]
	if m.Degradation.DegradationRatePct <= 0 {
		t.Fatalf("expected degradation rate > 0%%, got %.2f%%", m.Degradation.DegradationRatePct)
	}
	if m.Degradation.TimeoutCalls == 0 {
		t.Fatalf("expected timeout calls > 0, got 0")
	}
	if m.Degradation.CircuitOpenTrips == 0 {
		t.Fatalf("expected circuit_open_trips >= 1, got 0")
	}
	if m.Latency.P99Ms > 15.0 {
		t.Fatalf("expected P99 <= 15.0 ms under 10ms fuse and 50ms delay, got %.3f ms", m.Latency.P99Ms)
	}
}

func TestJSONAndTextReportFormatting(t *testing.T) {
	report, err := runEvaluation(EvalConfig{
		DatasetPath:  "dataset.json",
		Mode:         "all",
		TimeoutMs:    10,
		RerankWeight: 2.0,
		Iters:        1,
		PoolOnly:     true,
	})
	if err != nil {
		t.Fatalf("runEvaluation failed: %v", err)
	}

	rawJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("json.MarshalIndent failed: %v", err)
	}
	var decoded EvalReport
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if decoded.CaseCount != report.CaseCount || len(decoded.Modes) != len(report.Modes) {
		t.Fatalf("JSON round-trip mismatch: got %+v, want %+v", decoded, report)
	}

	text := formatEvalReport(report)
	for _, needle := range []string{
		"Accuracy Comparison",
		"End-to-End Latency",
		"Timeout & Circuit Breaker Degradation",
		"noop",
		"uds_http",
		"Top-1",
		"Top-3",
		"P99",
		"DegRate",
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("formatted report missing %q:\n%s", needle, text)
		}
	}
}
