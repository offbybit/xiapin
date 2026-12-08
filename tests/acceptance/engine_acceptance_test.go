package acceptance_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/reranker"
	"shuangpin/core/userdb"
)

const (
	keysymBackSpace uint32 = 0xFF08
	keysymReturn    uint32 = 0xFF0D
	keysymEscape    uint32 = 0xFF1B
	keysymDelete    uint32 = 0xFFFF
	keysymHome      uint32 = 0xFF50
	keysymLeft      uint32 = 0xFF51
	keysymUp        uint32 = 0xFF52
	keysymRight     uint32 = 0xFF53
	keysymDown      uint32 = 0xFF54
	keysymPageUp    uint32 = 0xFF55
	keysymPageDown  uint32 = 0xFF56
	keysymEnd       uint32 = 0xFF57
	keysymShiftL    uint32 = 0xFFE1
)

var (
	sharedDictOnce sync.Once
	sharedDictPath string
	sharedDictErr  error
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatalf("could not locate repo root from %s", wd)
	return ""
}

func ensureDictPath(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("SHUANGPIN_DICT_PATH"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	root := repoRoot(t)
	candidate := filepath.Join(root, "data", "shuangpin.dict")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}

	sharedDictOnce.Do(func() {
		tmpDir, err := os.MkdirTemp("", "shuangpin-accept-dict-*")
		if err != nil {
			sharedDictErr = err
			return
		}
		out := filepath.Join(tmpDir, "shuangpin.dict")
		cmd := exec.Command("go", "run", "./tools/dictbuild", "-out", out)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOPROXY=off")
		if raw, err := cmd.CombinedOutput(); err != nil {
			sharedDictErr = &execError{err: err, out: string(raw)}
			return
		}
		sharedDictPath = out
	})
	if sharedDictErr != nil {
		t.Fatalf("failed to obtain/build shuangpin.dict: %v", sharedDictErr)
	}
	return sharedDictPath
}

type execError struct {
	err error
	out string
}

func (e *execError) Error() string {
	return e.err.Error() + ": " + e.out
}

func openTestEngine(t *testing.T, modifyCfg func(*config.Config)) (core.Engine, *dict.MmapDict, *userdb.Store, string) {
	t.Helper()
	dictPath := ensureDictPath(t)
	userDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = userDir
	if modifyCfg != nil {
		modifyCfg(&cfg)
	}

	d, err := dict.Open(dictPath)
	if err != nil {
		t.Fatalf("dict.Open(%s): %v", dictPath, err)
	}
	u, err := userdb.Open(userDir)
	if err != nil {
		_ = d.Close()
		t.Fatalf("userdb.Open(%s): %v", userDir, err)
	}
	eng, err := core.NewEngine(cfg, core.EngineDeps{
		Dict:     d,
		User:     u,
		Reranker: &reranker.NoopReranker{},
	})
	if err != nil {
		_ = u.Close()
		_ = d.Close()
		t.Fatalf("core.NewEngine: %v", err)
	}
	t.Cleanup(func() {
		_ = eng.Close()
		_ = u.Close()
		_ = d.Close()
	})
	return eng, d, u, userDir
}

func typeASCII(eng core.Engine, s string) core.Action {
	var last core.Action
	for i := 0; i < len(s); i++ {
		b := s[i]
		last = eng.ProcessKey(core.KeyEvent{
			Keyval: uint32(b),
			Char:   rune(b),
		})
	}
	return last
}

func candidateIndex(cands []core.Candidate, target string) int {
	for i, c := range cands {
		if c.Text == target {
			return i
		}
	}
	return -1
}

func TestColdStartUnder50ms(t *testing.T) {
	dictPath := ensureDictPath(t)
	userDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = userDir

	start := time.Now()
	d, err := dict.Open(dictPath)
	if err != nil {
		t.Fatalf("dict.Open: %v", err)
	}
	defer d.Close()

	u, err := userdb.Open(userDir)
	if err != nil {
		t.Fatalf("userdb.Open: %v", err)
	}
	defer u.Close()

	eng, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u})
	if err != nil {
		t.Fatalf("core.NewEngine: %v", err)
	}
	defer eng.Close()
	elapsed := time.Since(start)

	if elapsed >= 50*time.Millisecond {
		t.Fatalf("cold start took %v, expected < 50ms", elapsed)
	}

	stats := d.Stats()
	if stats.SyllableCount < 390 || stats.WordCount < 10000 || stats.EntryCount < 10000 {
		t.Fatalf("unexpectedly small dictionary stats: %+v", stats)
	}
	if stats.FileBytes <= 0 {
		t.Fatalf("expected positive FileBytes, got %d", stats.FileBytes)
	}
	t.Logf("cold start=%v, dictStats=%+v", elapsed, stats)
}

func TestShortWordsSentencesZeroInitialJianpinAndSchemes(t *testing.T) {
	eng, _, _, _ := openTestEngine(t, nil)

	// Ziranma short words & sentences.
	cases := []struct {
		keys   string
		want   string
		maxPos int
	}{
		{"nihk", "你好", 1},
		{"udpn", "双拼", 3},
		{"vsgo", "中国", 1},
		{"bzjy", "北京", 1},
		{"jntmtmqivfhk", "今天天气真好", 3},
		{"woxihrvswfuurufa", "我喜欢中文输入法", 3},
		// Ziranma zero-initial 'o' prefix.
		{"ol", "爱", 5},
		{"oj", "安", 10},
		{"oa", "啊", 5},
		{"ob", "欧", 10},
		// Canonical u/v normalization.
		{"nv", "女", 3},
		{"lv", "绿", 5},
		{"ju", "句", 10},
		{"yt", "月", 5},
	}

	for _, tc := range cases {
		eng.Reset()
		act := typeASCII(eng, tc.keys)
		if !act.Handled || act.Type != core.ActionUpdate {
			t.Fatalf("keys %q: expected ActionUpdate & Handled, got %+v", tc.keys, act)
		}
		if len(act.Candidates) == 0 || len(act.Candidates) > 32 {
			t.Fatalf("keys %q: candidate count %d out of range 1..32", tc.keys, len(act.Candidates))
		}
		if len(act.Preedit.Segments) == 0 {
			t.Fatalf("keys %q: expected non-empty Preedit.Segments", tc.keys)
		}
		// Verify ScoreBreakdown is populated consistently.
		c0 := act.Candidates[0]
		if c0.Score != c0.Breakdown.TotalScore {
			t.Errorf("keys %q: Candidate[0].Score (%v) != Breakdown.TotalScore (%v)", tc.keys, c0.Score, c0.Breakdown.TotalScore)
		}
		idx := candidateIndex(act.Candidates, tc.want)
		if idx < 0 || idx >= tc.maxPos {
			var top []string
			for i := 0; i < len(act.Candidates) && i < 8; i++ {
				top = append(top, act.Candidates[i].Text)
			}
			t.Errorf("keys %q: %q at index %d (want < %d); top=%v", tc.keys, tc.want, idx, tc.maxPos, top)
		}
	}

	// Single-key jianpin & partial prefix ("ud" + "p" -> "双拼").
	eng.Reset()
	act := typeASCII(eng, "udp")
	if idx := candidateIndex(act.Candidates, "双拼"); idx < 0 || idx >= 10 {
		t.Errorf("partial prefix \"udp\" did not include \"双拼\" in top 10 (idx=%d)", idx)
	}
	eng.Reset()
	act = typeASCII(eng, "v")
	if len(act.Candidates) == 0 {
		t.Errorf("single-key jianpin \"v\" returned no candidates")
	}

	// Switch to Xiaohe scheme and test Xiaohe mapping + Xiaohe zero-initial rules.
	if err := eng.SetScheme("xiaohe"); err != nil {
		t.Fatalf("SetScheme(xiaohe): %v", err)
	}
	xhCases := []struct {
		keys string
		want string
	}{
		{"ulpb", "双拼"},
		{"nihc", "你好"},
		{"ai", "爱"},
		{"aa", "啊"},
		{"ah", "昂"},
	}
	for _, tc := range xhCases {
		eng.Reset()
		act := typeASCII(eng, tc.keys)
		if idx := candidateIndex(act.Candidates, tc.want); idx < 0 || idx >= 10 {
			t.Errorf("xiaohe %q: expected %q in top 10, got idx=%d", tc.keys, tc.want, idx)
		}
	}

	// Switch to MS scheme and verify v=y, ve=v.
	if err := eng.SetScheme("ms"); err != nil {
		t.Fatalf("SetScheme(ms): %v", err)
	}
	eng.Reset()
	act = typeASCII(eng, "ny")
	if idx := candidateIndex(act.Candidates, "女"); idx < 0 || idx >= 5 {
		t.Errorf("ms \"ny\" expected \"女\" in top 5, got idx=%d", idx)
	}
}

func TestSurroundingTextUTF8AndRingBufferFallback(t *testing.T) {
	eng, _, _, _ := openTestEngine(t, func(cfg *config.Config) {
		cfg.Context.PreferSurrounding = true
		cfg.Context.RingBufferSize = 64
	})

	// 1. UTF-8 multi-byte rune-based cursor slicing (NOT byte-based!).
	eng.FocusIn("gtk-app")
	eng.SetSurroundingText("我爱中文双拼输入", 4, 4) // 4 runes = "我爱中文" (12 UTF-8 bytes)
	snap := eng.ContextSnapshot()
	if !snap.Valid || snap.Source != core.ContextSurrounding {
		t.Fatalf("expected valid ContextSurrounding, got %+v", snap)
	}
	if snap.CursorRuneOffset != 4 {
		t.Errorf("CursorRuneOffset = %d, want 4", snap.CursorRuneOffset)
	}
	if snap.EffectivePrefix != "我爱中文" {
		t.Errorf("EffectivePrefix = %q, want %q", snap.EffectivePrefix, "我爱中文")
	}
	if !utf8.ValidString(snap.EffectivePrefix) {
		t.Fatalf("EffectivePrefix is invalid UTF-8: %q", snap.EffectivePrefix)
	}

	// Mixed ASCII + CJK rune cursor + out-of-bounds clamping.
	eng.SetSurroundingText("abc你好世界xyz", 7, 7)
	snap = eng.ContextSnapshot()
	if snap.EffectivePrefix != "abc你好世界" {
		t.Errorf("mixed UTF-8 EffectivePrefix = %q, want %q", snap.EffectivePrefix, "abc你好世界")
	}
	eng.SetSurroundingText("中文", 999, 999)
	if got := eng.ContextSnapshot().EffectivePrefix; got != "中文" {
		t.Errorf("clamped upper EffectivePrefix = %q, want %q", got, "中文")
	}
	eng.SetSurroundingText("中文", -5, -5)
	if got := eng.ContextSnapshot().EffectivePrefix; got != "" {
		t.Errorf("clamped lower EffectivePrefix = %q, want \"\"", got)
	}

	// FocusOut must invalidate surrounding text and clear ring buffer.
	eng.FocusOut("gtk-app")
	snap = eng.ContextSnapshot()
	if snap.Valid && snap.Source == core.ContextSurrounding {
		t.Errorf("expected SurroundingText invalidated on FocusOut, got %+v", snap)
	}

	// 2. Fallback RingBuffer behavior (when SurroundingText is not provided).
	eng.FocusIn("fallback-app")
	typeASCII(eng, "nihk")
	act := eng.SelectCandidate(0) // commits "你好"
	if act.CommitText == "" {
		t.Fatalf("expected non-empty commit")
	}
	committed1 := act.CommitText

	typeASCII(eng, "udpn")
	act = eng.SelectCandidate(0)
	committed2 := act.CommitText

	snap = eng.ContextSnapshot()
	if snap.Source != core.ContextRingBuffer || snap.EffectivePrefix != committed1+committed2 {
		t.Errorf("RingBuffer EffectivePrefix = %q (source=%v), want %q", snap.EffectivePrefix, snap.Source, committed1+committed2)
	}

	// BackSpace when NOT composing pops 1 rune from RingBuffer.
	bsAct := eng.ProcessKey(core.KeyEvent{Keyval: keysymBackSpace, Name: "BackSpace"})
	if bsAct.Handled {
		t.Errorf("BackSpace when not composing should forward (Handled=false)")
	}
	wantAfterBS := string([]rune(committed1 + committed2)[:len([]rune(committed1+committed2))-1])
	if got := eng.ContextSnapshot().EffectivePrefix; got != wantAfterBS {
		t.Errorf("RingBuffer after BackSpace = %q, want %q", got, wantAfterBS)
	}

	// RingBuffer capacity bounded to configured size (64 runes).
	for i := 0; i < 40; i++ {
		typeASCII(eng, "nihk")
		eng.SelectCandidate(0)
	}
	rbRunes := []rune(eng.ContextSnapshot().EffectivePrefix)
	if len(rbRunes) > 64 || len(rbRunes) < 32 {
		t.Errorf("expected RingBuffer rune len clamped <= 64, got %d", len(rbRunes))
	}

	// Clearing triggers: Enter, arrow keys, FocusOut.
	clearKeys := []core.KeyEvent{
		{Keyval: keysymReturn, Name: "Return"},
		{Keyval: keysymLeft, Name: "Left"},
		{Keyval: keysymRight, Name: "Right"},
		{Keyval: keysymUp, Name: "Up"},
		{Keyval: keysymDown, Name: "Down"},
		{Keyval: keysymHome, Name: "Home"},
		{Keyval: keysymEnd, Name: "End"},
		{Keyval: keysymPageUp, Name: "Page_Up"},
		{Keyval: keysymPageDown, Name: "Page_Down"},
	}
	for _, kev := range clearKeys {
		typeASCII(eng, "nihk")
		eng.SelectCandidate(0)
		if eng.ContextSnapshot().EffectivePrefix == "" {
			t.Fatalf("expected non-empty RingBuffer before %v", kev.Name)
		}
		eng.ProcessKey(kev)
		if got := eng.ContextSnapshot().EffectivePrefix; got != "" {
			t.Errorf("RingBuffer not cleared by %s: got %q", kev.Name, got)
		}
	}

	typeASCII(eng, "nihk")
	eng.SelectCandidate(0)
	eng.FocusOut("fallback-app")
	if got := eng.ContextSnapshot().EffectivePrefix; got != "" {
		t.Errorf("RingBuffer not cleared by FocusOut: got %q", got)
	}
}

func TestModePuncShiftTapAndSemicolonDisambiguation(t *testing.T) {
	eng, _, _, _ := openTestEngine(t, nil)

	// 1. Shift_L single tap toggles ModeChinese <-> ModeEnglish.
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Modifiers: core.ModShift, IsRelease: false, Name: "Shift_L"})
	act := eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Modifiers: core.ModShift | core.ModRelease, IsRelease: true, Name: "Shift_L"})
	if act.Type != core.ActionModeChanged || eng.State().Mode != core.ModeEnglish {
		t.Fatalf("Shift_L single tap did not switch to English: act=%+v state=%+v", act, eng.State())
	}

	// Typing in English mode forwards ASCII.
	enAct := eng.ProcessKey(core.KeyEvent{Keyval: 'a', Char: 'a'})
	if enAct.Handled && enAct.Type != core.ActionForward {
		t.Errorf("English mode 'a' should forward, got %+v", enAct)
	}

	// Shift_L tap back to Chinese.
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Modifiers: core.ModShift, IsRelease: false, Name: "Shift_L"})
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Modifiers: core.ModShift | core.ModRelease, IsRelease: true, Name: "Shift_L"})
	if eng.State().Mode != core.ModeChinese {
		t.Fatalf("Shift_L tap did not return to Chinese")
	}

	// Shift + 'a' chord must NOT toggle mode.
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Modifiers: core.ModShift, IsRelease: false, Name: "Shift_L"})
	eng.ProcessKey(core.KeyEvent{Keyval: 'A', Char: 'A', Modifiers: core.ModShift})
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Modifiers: core.ModShift | core.ModRelease, IsRelease: true, Name: "Shift_L"})
	if eng.State().Mode != core.ModeChinese {
		t.Errorf("Shift+A chord unexpectedly toggled mode to %v", eng.State().Mode)
	}

	// Ctrl+Space toggle while composing commits raw ASCII (SendTextWhenSwitchEng=true).
	eng.Reset()
	typeASCII(eng, "udpn")
	act = eng.ProcessKey(core.KeyEvent{Keyval: ' ', Modifiers: core.ModControl, Name: "Ctrl+Space"})
	if eng.State().Mode != core.ModeEnglish || act.CommitText != "udpn" {
		t.Errorf("Ctrl+Space while composing: mode=%v commit=%q (want English, \"udpn\")", eng.State().Mode, act.CommitText)
	}
	// Toggle back to Chinese.
	eng.ProcessKey(core.KeyEvent{Keyval: ' ', Modifiers: core.ModControl, Name: "Ctrl+Space"})
	if eng.State().Mode != core.ModeChinese {
		t.Fatalf("Ctrl+Space did not switch back to Chinese")
	}

	// 2. Chinese punctuation, paired quotes, and HalfPuncAfterNumber.
	puncDot := eng.ProcessKey(core.KeyEvent{Keyval: '.', Char: '.'})
	if puncDot.CommitText != "。" {
		t.Errorf("CN punc '.' = %q, want \"。\"", puncDot.CommitText)
	}
	q1 := eng.ProcessKey(core.KeyEvent{Keyval: '"', Char: '"'})
	q2 := eng.ProcessKey(core.KeyEvent{Keyval: '"', Char: '"'})
	if q1.CommitText != "“" || q2.CommitText != "”" {
		t.Errorf("paired quotes = %q / %q, want “ / ”", q1.CommitText, q2.CommitText)
	}

	// HalfPuncAfterNumber: '1' followed by '.' produces half-width "." (or forwards ASCII '.').
	eng.ProcessKey(core.KeyEvent{Keyval: '1', Char: '1'})
	afterNum := eng.ProcessKey(core.KeyEvent{Keyval: '.', Char: '.'})
	if afterNum.CommitText != "." && afterNum.Type != core.ActionForward {
		t.Errorf("HalfPuncAfterNumber '.' after '1' unexpected action: %+v", afterNum)
	}

	// Ctrl+. toggles punctuation mode to English.
	pToggle := eng.ProcessKey(core.KeyEvent{Keyval: '.', Modifiers: core.ModControl, Name: "Ctrl+."})
	if eng.State().Punc != core.PuncEnglish {
		t.Errorf("Ctrl+. did not toggle to PuncEnglish: act=%+v state=%+v", pToggle, eng.State())
	}
	enDot := eng.ProcessKey(core.KeyEvent{Keyval: '.', Char: '.'})
	if enDot.CommitText != "." && enDot.Type != core.ActionForward {
		t.Errorf("English punc '.' unexpected action: %+v", enDot)
	}
	// Toggle back to PuncChinese.
	eng.ProcessKey(core.KeyEvent{Keyval: '.', Modifiers: core.ModControl, Name: "Ctrl+."})

	// 3. ';' disambiguation in MS and Ziguang schemes (ing = ';').
	for _, scheme := range []string{"ms", "ziguang"} {
		if err := eng.SetScheme(scheme); err != nil {
			t.Fatalf("SetScheme(%s): %v", scheme, err)
		}
		eng.Reset()
		// Empty preedit: ';' should output Chinese semicolon '；'.
		semiEmpty := eng.ProcessKey(core.KeyEvent{Keyval: ';', Char: ';'})
		if semiEmpty.CommitText != "；" {
			t.Errorf("%s empty preedit ';' = %q, want \"；\"", scheme, semiEmpty.CommitText)
		}
		// After initial 'j' (or 'm'), ';' is final 'ing'.
		eng.Reset()
		act := typeASCII(eng, "m;")
		if act.Preedit.RawASCII != "m;" {
			t.Errorf("%s \"m;\" RawASCII = %q, want \"m;\"", scheme, act.Preedit.RawASCII)
		}
		if idx := candidateIndex(act.Candidates, "明"); idx < 0 || idx >= 10 {
			t.Errorf("%s \"m;\" expected \"明\" in top 10, got idx=%d", scheme, idx)
		}
	}
}

func TestNavigationSelectionBackspaceEscapeEnter(t *testing.T) {
	eng, _, _, _ := openTestEngine(t, func(cfg *config.Config) {
		cfg.Keymap.PageSize = 5
		cfg.Keymap.EnterBehavior = config.EnterCommitRaw
	})

	act := typeASCII(eng, "udpn")
	if len(act.Candidates) < 6 {
		t.Fatalf("expected >= 6 candidates for pagination test, got %d", len(act.Candidates))
	}
	page1Cand0 := act.Candidates[5].Text

	// PageDown via '=' and Page_Down.
	act = eng.ProcessKey(core.KeyEvent{Keyval: '=', Char: '='})
	if act.PageIndex != 1 {
		t.Errorf("'=' PageIndex = %d, want 1", act.PageIndex)
	}
	act = eng.SelectCandidate(0)
	if act.CommitText != page1Cand0 {
		t.Errorf("SelectCandidate(0) on page 1 = %q, want %q", act.CommitText, page1Cand0)
	}

	// CursorDown across page boundary.
	eng.Reset()
	typeASCII(eng, "udpn")
	for i := 0; i < 5; i++ {
		act = eng.CursorDown()
	}
	if act.PageIndex != 1 || act.CursorInPage != 0 {
		t.Errorf("CursorDown x5: PageIndex=%d CursorInPage=%d, want 1 / 0", act.PageIndex, act.CursorInPage)
	}
	act = eng.CursorUp()
	if act.PageIndex != 0 || act.CursorInPage != 4 {
		t.Errorf("CursorUp across boundary: PageIndex=%d CursorInPage=%d, want 0 / 4", act.PageIndex, act.CursorInPage)
	}

	// BackSpace pops 1 ASCII char; Escape clears preedit.
	act = eng.ProcessKey(core.KeyEvent{Keyval: keysymBackSpace, Name: "BackSpace"})
	if act.Preedit.RawASCII != "udp" {
		t.Errorf("BackSpace RawASCII = %q, want \"udp\"", act.Preedit.RawASCII)
	}
	act = eng.ProcessKey(core.KeyEvent{Keyval: keysymEscape, Name: "Escape"})
	if eng.State().Composing || act.Preedit.RawASCII != "" {
		t.Errorf("Escape did not clear preedit: state=%+v act=%+v", eng.State(), act)
	}

	// EnterCommitRaw vs EnterCommitFirst.
	typeASCII(eng, "udpn")
	act = eng.ProcessKey(core.KeyEvent{Keyval: keysymReturn, Name: "Return"})
	if act.CommitText != "udpn" {
		t.Errorf("EnterCommitRaw committed %q, want \"udpn\"", act.CommitText)
	}

	cfg := config.DefaultConfig()
	cfg.Keymap.EnterBehavior = config.EnterCommitFirst
	if err := eng.ReloadConfig(cfg); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	act = typeASCII(eng, "udpn")
	top0 := act.Candidates[0].Text
	act = eng.ProcessKey(core.KeyEvent{Keyval: keysymReturn, Name: "Return"})
	if act.CommitText != top0 {
		t.Errorf("EnterCommitFirst committed %q, want %q", act.CommitText, top0)
	}
}

func TestDynamicUserFreqAutoCreatePhraseAndDeleteTombstone(t *testing.T) {
	dictPath := ensureDictPath(t)
	userDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = userDir
	cfg.Keymap.AutoCreatePhrase = true

	d, err := dict.Open(dictPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	u, err := userdb.Open(userDir)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u})
	if err != nil {
		_ = u.Close()
		t.Fatal(err)
	}

	// 1. Dynamic user frequency learning: boost a non-Top-1 candidate to Top-1.
	act := typeASCII(eng, "udpn")
	if len(act.Candidates) < 3 {
		t.Fatalf("expected >= 3 candidates for udpn")
	}
	targetText := act.Candidates[2].Text
	if targetText == act.Candidates[0].Text {
		t.Fatalf("expected distinct candidates")
	}
	for i := 0; i < 6; i++ {
		if i > 0 {
			act = typeASCII(eng, "udpn")
		}
		idx := candidateIndex(act.Candidates, targetText)
		if idx < 0 {
			t.Fatalf("candidate %q vanished on iteration %d", targetText, i)
		}
		eng.SelectAbsolute(idx)
	}
	act = typeASCII(eng, "udpn")
	if act.Candidates[0].Text != targetText {
		t.Errorf("after repeated selection, Top-1 = %q, want %q", act.Candidates[0].Text, targetText)
	}
	eng.Reset()

	// 2. AutoCreatePhrase: commit two consecutive single-syllable words ("ku" + "wa"),
	// then verify combined phrase appears for "kuwa".
	a1 := typeASCII(eng, "ku")
	c1 := eng.SelectCandidate(0).CommitText
	if c1 == "" || len(a1.Candidates) == 0 {
		t.Fatalf("failed to commit first word for AutoCreatePhrase")
	}
	a2 := typeASCII(eng, "wa")
	c2 := eng.SelectCandidate(0).CommitText
	if c2 == "" || len(a2.Candidates) == 0 {
		t.Fatalf("failed to commit second word for AutoCreatePhrase")
	}
	autoPhrase := c1 + c2
	act = typeASCII(eng, "kuwa")
	if idx := candidateIndex(act.Candidates, autoPhrase); idx < 0 {
		t.Errorf("AutoCreatePhrase %q not found in candidates for \"kuwa\"", autoPhrase)
	}
	eng.Reset()

	// 3. DeleteSelectedUserWord (Ctrl+Delete / Ctrl+7) tombstone persistence across Close + reopen.
	for i := 0; i < 6; i++ {
		if err := u.RecordCommit("自造词条", "zi zao ci tiao", true); err != nil {
			t.Fatal(err)
		}
	}
	eng.Reset()
	act = typeASCII(eng, "zizkcitc")
	idx := candidateIndex(act.Candidates, "自造词条")
	if idx < 0 || idx >= cfg.Keymap.PageSize {
		t.Fatalf("expected \"自造词条\" on first page for \"zizkcitc\", got idx=%d", idx)
	}
	// Delete via Ctrl+Delete or DeleteSelectedUserWord.
	if idx == 0 {
		eng.ProcessKey(core.KeyEvent{Keyval: keysymDelete, Modifiers: core.ModControl, Name: "Ctrl+Delete"})
	} else {
		eng.DeleteSelectedUserWord(idx)
	}
	eng.Reset()
	act = typeASCII(eng, "zizkcitc")
	if candidateIndex(act.Candidates, "自造词条") >= 0 {
		t.Fatalf("\"自造词条\" still present immediately after deletion")
	}
	eng.Reset()

	// Also delete a pure system dictionary entry via Ctrl+7 and verify tombstone persists across restart.
	act = typeASCII(eng, "nihk")
	deletedDictWord := act.Candidates[0].Text
	eng.ProcessKey(core.KeyEvent{Keyval: '7', Modifiers: core.ModControl, Name: "Ctrl+7"})

	if err := eng.Close(); err != nil {
		t.Fatalf("eng.Close: %v", err)
	}
	if err := u.Close(); err != nil {
		t.Fatalf("u.Close: %v", err)
	}

	// Re-open userdb & engine and verify tombstones survived restart.
	u2, err := userdb.Open(userDir)
	if err != nil {
		t.Fatalf("reopen userdb: %v", err)
	}
	defer u2.Close()
	eng2, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u2})
	if err != nil {
		t.Fatalf("reopen engine: %v", err)
	}
	defer eng2.Close()

	act = typeASCII(eng2, "zizkcitc")
	if candidateIndex(act.Candidates, "自造词条") >= 0 {
		t.Errorf("deleted user phrase \"自造词条\" resurrected after reopen")
	}
	eng2.Reset()
	act = typeASCII(eng2, "nihk")
	if candidateIndex(act.Candidates, deletedDictWord) >= 0 {
		t.Errorf("deleted system word %q resurrected after reopen", deletedDictWord)
	}
}

type boostingReranker struct {
	sawContext string
	boostText  string
}

func (b *boostingReranker) Name() string { return "test-booster" }

func (b *boostingReranker) Rerank(_ context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	b.sawContext = req.ContextPrefix
	for _, c := range req.Candidates {
		score := 0.0
		if c.Text == b.boostText {
			score = 100.0
		}
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: score, Confidence: 1.0})
	}
	return dst, nil
}

func TestNoopRerankerIntegrationAndZeroAlloc(t *testing.T) {
	var nr reranker.NoopReranker
	var r reranker.Reranker = &nr
	if r.Name() == "" {
		t.Errorf("NoopReranker.Name() should be non-empty")
	}

	req := reranker.RerankRequest{
		ContextPrefix: "我想",
		RawInput:      "udpn",
		SyllableKey:   "shuang pin",
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双拼", BaseScore: -2.0},
			{Index: 1, Text: "双频", BaseScore: -5.0},
		},
		TopK: 16,
	}
	dst := make([]reranker.RerankScore, 0, 16)
	ctx := context.Background()

	allocs := testing.AllocsPerRun(100, func() {
		out, err := r.Rerank(ctx, req, dst[:0])
		if err != nil {
			t.Fatal(err)
		}
		_ = out
	})
	if allocs != 0 {
		t.Errorf("NoopReranker.Rerank allocs = %v, want 0", allocs)
	}

	fuseAllocs := testing.AllocsPerRun(100, func() {
		fused := reranker.FuseScores(req.Candidates, nil, reranker.FusionWeights{BaseWeight: 1.0, RerankWeight: 0.0}, dst[:0])
		if len(fused) != len(req.Candidates) {
			t.Fatalf("FuseScores len = %d, want %d", len(fused), len(req.Candidates))
		}
	})
	if fuseAllocs != 0 {
		t.Errorf("FuseScores allocs = %v, want 0", fuseAllocs)
	}

	// Verify custom Reranker + SurroundingText hook end-to-end when enabled.
	engBaseline, _, _, _ := openTestEngine(t, nil)
	baseAct := typeASCII(engBaseline, "udpn")
	if len(baseAct.Candidates) < 2 {
		t.Fatalf("need >= 2 candidates")
	}
	secondText := baseAct.Candidates[1].Text

	dictPath := ensureDictPath(t)
	d, err := dict.Open(dictPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	u, err := userdb.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	cfg := config.DefaultConfig()
	cfg.Reranker.Enabled = true
	cfg.Reranker.BaseWeight = 0.0
	cfg.Reranker.RerankWeight = 1.0
	booster := &boostingReranker{boostText: secondText}
	engBoosted, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u, Reranker: booster})
	if err != nil {
		t.Fatal(err)
	}
	defer engBoosted.Close()

	engBoosted.SetSurroundingText("我要用", 3, 3)
	boostedAct := typeASCII(engBoosted, "udpn")
	if !strings.Contains(booster.sawContext, "我要用") {
		t.Errorf("Reranker did not receive SurroundingText prefix: got %q", booster.sawContext)
	}
	if boostedAct.Candidates[0].Text != secondText {
		t.Errorf("Reranker boost did not promote %q to Top-1 (got %q)", secondText, boostedAct.Candidates[0].Text)
	}
}
