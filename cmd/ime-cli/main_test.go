package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"shuangpin/config"
	"shuangpin/core"
)

type mockEngine struct {
	state      core.EngineState
	snapshot   core.ContextSnapshot
	raw        string
	events     []string
	resetCount int
}

func newMockEngine() *mockEngine {
	return &mockEngine{
		state: core.EngineState{
			Mode:       core.ModeChinese,
			Width:      core.WidthHalf,
			Punc:       core.PuncChinese,
			SchemeName: "ziranma",
			PageSize:   5,
		},
	}
}

func (m *mockEngine) ProcessKey(ev core.KeyEvent) core.Action {
	if ev.Char != 0 {
		m.raw += string(ev.Char)
	}
	m.events = append(m.events, fmt.Sprintf("key:%c", ev.Char))

	segs := []core.Segment{
		{
			RawCode:    [2]byte{'u', 'd'},
			RawLen:     2,
			SyllableID: 298,
			Syllable:   "shuang",
			Start:      0,
			End:        2,
		},
		{
			RawCode:    [2]byte{'p', 'n'},
			RawLen:     2,
			SyllableID: 243,
			Syllable:   "pin",
			Start:      2,
			End:        4,
		},
	}

	cands := make([]core.Candidate, 0, 12)
	for i := 0; i < 12; i++ {
		cands = append(cands, core.Candidate{
			Text:        fmt.Sprintf("候选%d", i+1),
			SyllableKey: "shuang pin",
			WordID:      uint32(100 + i),
			Length:      2,
			Source:      core.CandidateSource(i % 4),
			Score:       10.0 - float64(i)*0.5,
			Breakdown: core.ScoreBreakdown{
				LMScore:         -2.1,
				WordFreqScore:   3.4,
				UserFreqScore:   0.5,
				BigramScore:     1.2,
				LengthPenalty:   0.35,
				ExactMatchBonus: 0.5,
				RerankScore:     0.0,
				TotalScore:      10.0 - float64(i)*0.5,
			},
		})
	}

	m.state.Composing = len(m.raw) > 0
	return core.Action{
		Type:            core.ActionUpdate,
		Handled:         true,
		Preedit:         core.Preedit{RawASCII: m.raw, Display: "shuang'pin", CursorPos: len(m.raw), Segments: segs},
		Candidates:      cands,
		TotalCandidates: len(cands),
		PageSize:        m.state.PageSize,
		Mode:            m.state.Mode,
		Width:           m.state.Width,
		Punc:            m.state.Punc,
	}
}

func (m *mockEngine) SelectCandidate(index int) core.Action        { return core.Action{} }
func (m *mockEngine) SelectAbsolute(index int) core.Action         { return core.Action{} }
func (m *mockEngine) PageUp() core.Action                          { return core.Action{} }
func (m *mockEngine) PageDown() core.Action                        { return core.Action{} }
func (m *mockEngine) CursorUp() core.Action                        { return core.Action{} }
func (m *mockEngine) CursorDown() core.Action                      { return core.Action{} }
func (m *mockEngine) DeleteSelectedUserWord(index int) core.Action { return core.Action{} }
func (m *mockEngine) CommitRaw() core.Action                       { return core.Action{} }

func (m *mockEngine) Reset() core.Action {
	m.resetCount++
	m.raw = ""
	m.state.Composing = false
	m.snapshot = core.ContextSnapshot{}
	m.events = append(m.events, "reset")
	return core.Action{Type: core.ActionNone, Handled: true}
}

func (m *mockEngine) FocusIn(clientID string)  {}
func (m *mockEngine) FocusOut(clientID string) {}

func (m *mockEngine) SetSurroundingText(text string, cursorPos int, anchorPos int) {
	runes := []rune(text)
	if cursorPos < 0 {
		cursorPos = 0
	}
	if cursorPos > len(runes) {
		cursorPos = len(runes)
	}
	m.snapshot = core.ContextSnapshot{
		SurroundingText:  text,
		CursorRuneOffset: cursorPos,
		EffectivePrefix:  string(runes[:cursorPos]),
		Source:           core.ContextSurrounding,
		Valid:            true,
	}
	m.events = append(m.events, "surrounding:"+text)
}

func (m *mockEngine) SetMode(mode core.InputMode) core.Action {
	m.state.Mode = mode
	return core.Action{Type: core.ActionModeChanged, Mode: m.state.Mode}
}

func (m *mockEngine) ToggleMode() core.Action {
	if m.state.Mode == core.ModeChinese {
		m.state.Mode = core.ModeEnglish
	} else {
		m.state.Mode = core.ModeChinese
	}
	return core.Action{Type: core.ActionModeChanged, Mode: m.state.Mode}
}

func (m *mockEngine) TogglePunc() core.Action {
	if m.state.Punc == core.PuncChinese {
		m.state.Punc = core.PuncEnglish
	} else {
		m.state.Punc = core.PuncChinese
	}
	return core.Action{Type: core.ActionModeChanged, Punc: m.state.Punc}
}

func (m *mockEngine) ToggleWidth() core.Action {
	if m.state.Width == core.WidthHalf {
		m.state.Width = core.WidthFull
	} else {
		m.state.Width = core.WidthHalf
	}
	return core.Action{Type: core.ActionModeChanged, Width: m.state.Width}
}

func (m *mockEngine) SetScheme(schemeName string) error {
	if _, ok := config.GetScheme(schemeName); !ok {
		return fmt.Errorf("unknown scheme: %s", schemeName)
	}
	m.state.SchemeName = schemeName
	return nil
}

func (m *mockEngine) ReloadConfig(cfg config.Config) error  { return nil }
func (m *mockEngine) ContextSnapshot() core.ContextSnapshot { return m.snapshot }
func (m *mockEngine) State() core.EngineState               { return m.state }
func (m *mockEngine) Close() error                          { return nil }

func TestEvalSequenceAndFormatReport(t *testing.T) {
	eng := newMockEngine()
	res := evalSequence(eng, "我想", "udpn")

	if eng.resetCount != 1 {
		t.Fatalf("expected 1 reset call, got %d", eng.resetCount)
	}
	if len(eng.events) < 2 || eng.events[0] != "reset" || eng.events[1] != "surrounding:我想" {
		t.Fatalf("expected Reset before SetSurroundingText, got events=%v", eng.events)
	}
	if res.ContextSnapshot.CursorRuneOffset != 2 {
		t.Fatalf("expected rune offset 2 for \"我想\", got %d", res.ContextSnapshot.CursorRuneOffset)
	}
	if len(res.Candidates) != 10 {
		t.Fatalf("expected top-10 candidate truncation from 12, got %d", len(res.Candidates))
	}
	if res.TotalCandidates != 12 {
		t.Fatalf("expected TotalCandidates=12, got %d", res.TotalCandidates)
	}
	if len(res.PerKeyLatency) != 4 {
		t.Fatalf("expected 4 per-key latency samples, got %d", len(res.PerKeyLatency))
	}

	report := formatReport(res)
	for _, want := range []string{
		"Scheme: ziranma",
		`Context: "我想" (source=surrounding, valid=true, effective="我想")`,
		`Preedit: display="shuang'pin" raw="udpn"`,
		`Segments: [0:"ud"->"shuang"`,
		`[1:"pn"->"pin"`,
		"WordFreq", "User", "Bigram", "LenPen", "Exact", "Rerank", "Total",
		"候选1", "候选10",
		"Latency (µs):",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "候选11") {
		t.Errorf("report should truncate to top 10 candidates, found 候选11")
	}
}

func TestParseREPLInput(t *testing.T) {
	cases := []struct {
		line    string
		wantCmd bool
		cmd     string
		arg     string
		ctx     string
		keys    string
	}{
		{":scheme xiaohe\n", true, "scheme", "xiaohe", "", ""},
		{":mode", true, "mode", "", "", ""},
		{":punc", true, "punc", "", "", ""},
		{":reset", true, "reset", "", "", ""},
		{":quit", true, "quit", "", "", ""},
		{"我想|udpn\n", false, "", "", "我想", "udpn"},
		{"udpn", false, "", "", "", "udpn"},
	}

	for _, tc := range cases {
		got := parseREPLInput(tc.line)
		if got.IsCommand != tc.wantCmd || got.Command != tc.cmd || got.Arg != tc.arg || got.Context != tc.ctx || got.Keys != tc.keys {
			t.Errorf("parseREPLInput(%q) = %+v, want cmd=%v/%q arg=%q ctx=%q keys=%q",
				tc.line, got, tc.wantCmd, tc.cmd, tc.arg, tc.ctx, tc.keys)
		}
	}
}

func TestRunREPLCommandsAndJSON(t *testing.T) {
	eng := newMockEngine()
	input := strings.Join([]string{
		":scheme xiaohe",
		":mode",
		":mode",
		":punc",
		":reset",
		"我想|udpn",
		":quit",
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := runREPL(eng, strings.NewReader(input), &out, false, false); err != nil {
		t.Fatalf("runREPL failed: %v", err)
	}
	text := out.String()
	for _, want := range []string{
		"Scheme switched to xiaohe",
		"Mode: EN",
		"Mode: CN",
		"Punctuation: EN",
		"Engine reset.",
		"Scheme: xiaohe",
		"候选1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("REPL output missing %q:\n%s", want, text)
		}
	}

	// JSON output test
	eng2 := newMockEngine()
	var jsonOut bytes.Buffer
	if err := runREPL(eng2, strings.NewReader("我想|udpn\n:quit\n"), &jsonOut, true, false); err != nil {
		t.Fatalf("runREPL JSON failed: %v", err)
	}
	var decoded EvalResult
	if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, jsonOut.String())
	}
	if decoded.Context != "我想" || decoded.Keys != "udpn" || len(decoded.Candidates) != 10 {
		t.Fatalf("unexpected JSON decoded result: %+v", decoded)
	}
}

func TestKeyEventFromRune(t *testing.T) {
	if ev := keyEventFromRune('a'); ev.Keyval != 'a' || ev.Char != 'a' {
		t.Fatalf("unexpected key event for 'a': %+v", ev)
	}
	if ev := keyEventFromRune(';'); ev.Keyval != ';' || ev.Char != ';' {
		t.Fatalf("unexpected key event for ';': %+v", ev)
	}
	if ev := keyEventFromRune('\b'); ev.Keyval != 0xFF08 || ev.Name != "BackSpace" {
		t.Fatalf("unexpected key event for BackSpace: %+v", ev)
	}
	if ev := keyEventFromRune('\n'); ev.Keyval != 0xFF0D || ev.Name != "Return" {
		t.Fatalf("unexpected key event for Return: %+v", ev)
	}
}
