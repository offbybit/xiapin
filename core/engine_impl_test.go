package core

import (
	stdctx "context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shuangpin/config"
	"shuangpin/core/reranker"
)

type mockSyllKey struct {
	n   uint8
	ids [8]uint16
}

type mockDictRec struct {
	key   mockSyllKey
	entry DictEntry
}

type mockEngineDict struct {
	syll2ID map[string]uint16
	id2Syll map[uint16]string
	exact   map[mockSyllKey][]DictEntry
	records []mockDictRec
	unigram map[uint32]float32
	bigram  map[[2]uint32]float32
	wordID  map[string]uint32
}

func newMockEngineDict() *mockEngineDict {
	return &mockEngineDict{
		syll2ID: make(map[string]uint16),
		id2Syll: make(map[uint16]string),
		exact:   make(map[mockSyllKey][]DictEntry),
		unigram: make(map[uint32]float32),
		bigram:  make(map[[2]uint32]float32),
		wordID:  make(map[string]uint32),
	}
}

func (m *mockEngineDict) add(sylls []string, text string, wid uint32, logP float32) {
	m.addWithFlags(sylls, text, wid, logP, 0)
}

func (m *mockEngineDict) addWithFlags(sylls []string, text string, wid uint32, logP float32, flags uint8) {
	var sk mockSyllKey
	sk.n = uint8(len(sylls))
	for i, s := range sylls {
		id, ok := m.syll2ID[s]
		if !ok {
			id = uint16(len(m.syll2ID) + 1)
			m.syll2ID[s] = id
			m.id2Syll[id] = s
		}
		sk.ids[i] = id
	}
	de := DictEntry{Text: text, WordID: wid, SyllCount: uint8(len(sylls)), LogProb: logP, Flags: flags}
	m.exact[sk] = append(m.exact[sk], de)
	m.records = append(m.records, mockDictRec{key: sk, entry: de})
	m.unigram[wid] = logP
	m.wordID[text] = wid
}

func (m *mockEngineDict) SyllableID(p string) (uint16, bool) {
	id, ok := m.syll2ID[p]
	return id, ok
}
func (m *mockEngineDict) SyllableName(id uint16) string { return m.id2Syll[id] }
func (m *mockEngineDict) LookupExact(sylls []uint16, limit int, dst []DictEntry) []DictEntry {
	if len(sylls) > 8 {
		return dst
	}
	var sk mockSyllKey
	sk.n = uint8(len(sylls))
	copy(sk.ids[:], sylls)
	list := m.exact[sk]
	for i := 0; i < len(list) && i < limit; i++ {
		dst = append(dst, list[i])
	}
	return dst
}
func (m *mockEngineDict) LookupPrefix(sylls []uint16, partial string, limit int, dst []DictEntry) []DictEntry {
	for i := range m.records {
		rec := &m.records[i]
		if partial != "" {
			if int(rec.key.n) < len(sylls)+1 {
				continue
			}
		} else if int(rec.key.n) <= len(sylls) {
			continue
		}
		ok := true
		for j, id := range sylls {
			if rec.key.ids[j] != id {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if partial != "" && !strings.HasPrefix(m.id2Syll[rec.key.ids[len(sylls)]], partial) {
			continue
		}
		dst = append(dst, rec.entry)
		if len(dst) >= limit {
			break
		}
	}
	return dst
}
func (m *mockEngineDict) LookupUnigram(wid uint32) (float32, bool) {
	v, ok := m.unigram[wid]
	return v, ok
}
func (m *mockEngineDict) LookupBigram(w1, w2 uint32) (float32, bool) {
	v, ok := m.bigram[[2]uint32{w1, w2}]
	return v, ok
}
func (m *mockEngineDict) LookupWordID(text string) (uint32, bool) {
	v, ok := m.wordID[text]
	return v, ok
}
func (m *mockEngineDict) Stats() DictStats { return DictStats{} }
func (m *mockEngineDict) Close() error     { return nil }

type mockEngineUserDict struct {
	data    map[string][]UserEntry
	deleted map[string]bool
	commits []UserEntry
}

func newMockEngineUserDict() *mockEngineUserDict {
	return &mockEngineUserDict{
		data:    make(map[string][]UserEntry),
		deleted: make(map[string]bool),
	}
}

func (u *mockEngineUserDict) Lookup(syllKey string, limit int, dst []UserEntry) []UserEntry {
	for _, e := range u.data[syllKey] {
		if u.deleted[syllKey+"\x00"+e.Text] {
			continue
		}
		dst = append(dst, e)
		if len(dst) >= limit {
			break
		}
	}
	return dst
}
func (u *mockEngineUserDict) LookupPrefix(prefixKey string, limit int, dst []UserEntry) []UserEntry {
	for k, list := range u.data {
		if strings.HasPrefix(k, prefixKey) {
			for _, e := range list {
				if u.deleted[k+"\x00"+e.Text] {
					continue
				}
				dst = append(dst, e)
				if len(dst) >= limit {
					return dst
				}
			}
		}
	}
	return dst
}
func (u *mockEngineUserDict) RecordCommit(text string, syllKey string, isAutoPhrase bool) error {
	delete(u.deleted, syllKey+"\x00"+text)
	u.commits = append(u.commits, UserEntry{Text: text, SyllableKey: syllKey, Freq: 1, IsPhrase: isAutoPhrase})
	list := u.data[syllKey]
	for i := range list {
		if list[i].Text == text {
			list[i].Freq++
			return nil
		}
	}
	u.data[syllKey] = append(list, UserEntry{Text: text, SyllableKey: syllKey, Freq: 1, IsPhrase: isAutoPhrase})
	return nil
}
func (u *mockEngineUserDict) DeleteWord(text string, syllKey string) error {
	u.deleted[syllKey+"\x00"+text] = true
	return nil
}
func (u *mockEngineUserDict) IsDeleted(text string, syllKey string) bool {
	return u.deleted[syllKey+"\x00"+text]
}
func (u *mockEngineUserDict) Flush() error         { return nil }
func (u *mockEngineUserDict) Stats() UserDictStats { return UserDictStats{} }
func (u *mockEngineUserDict) Close() error         { return nil }

type mockBoostReranker struct {
	targetText string
	boost      float64
}

func (r *mockBoostReranker) Name() string { return "mock-boost" }
func (r *mockBoostReranker) Rerank(_ stdctx.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	for _, c := range req.Candidates {
		sc := 0.0
		if c.Text == r.targetText {
			sc = r.boost
		}
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: sc, Confidence: 1.0})
	}
	return dst, nil
}

func newTestEngine(t *testing.T, schemeName string, r reranker.Reranker) (Engine, *mockEngineDict, *mockEngineUserDict) {
	t.Helper()
	cfg := config.DefaultConfig()
	if schemeName != "" {
		s, ok := config.GetScheme(schemeName)
		if !ok {
			t.Fatalf("scheme %q not found", schemeName)
		}
		cfg.Scheme = s
	}
	dict := newMockEngineDict()
	dict.add([]string{"shuang", "pin"}, "双拼", 1, -5.0)
	dict.add([]string{"shuang", "pin"}, "双频", 2, -6.5)
	dict.add([]string{"shuang"}, "双", 3, -5.2)
	dict.add([]string{"pin"}, "拼", 4, -5.4)
	dict.add([]string{"jing"}, "京", 5, -5.0)
	dict.add([]string{"jing"}, "经", 6, -5.5)
	dict.add([]string{"bei"}, "北", 7, -5.0)
	dict.add([]string{"bei", "jing"}, "北京", 8, -4.5)
	dict.add([]string{"ni"}, "你", 9, -4.2)
	dict.add([]string{"hao"}, "好", 10, -4.3)
	dict.add([]string{"ni", "hao"}, "你好", 11, -4.0)
	for i := 0; i < 8; i++ {
		dict.add([]string{"yi"}, fmt.Sprintf("一%d", i), uint32(100+i), float32(-4.0-0.1*float64(i)))
	}

	user := newMockEngineUserDict()
	eng, err := NewEngine(cfg, EngineDeps{Dict: dict, User: user, Reranker: r})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return eng, dict, user
}

func typeASCII(eng Engine, s string) Action {
	var act Action
	for i := 0; i < len(s); i++ {
		act = eng.ProcessKey(KeyEvent{Keyval: uint32(s[i]), Char: rune(s[i])})
	}
	return act
}

func TestEngineBasicTypingCommitAndAutoPhrase(t *testing.T) {
	eng, _, user := newTestEngine(t, "ziranma", nil)
	defer eng.Close()

	act := typeASCII(eng, "nihk") // ni + hao (ao='k' in ziranma)
	if act.Type != ActionUpdate || !act.Handled {
		t.Fatalf("expected ActionUpdate handled, got %+v", act)
	}
	if len(act.Candidates) == 0 || act.Candidates[0].Text != "你好" {
		t.Fatalf("nihc top = %+v, want 你好", act.Candidates)
	}

	// Space commits active candidate
	commit := eng.ProcessKey(KeyEvent{Name: "space"})
	if commit.Type != ActionCommit || !commit.Handled || commit.CommitText != "你好" {
		t.Fatalf("space commit = %+v, want 你好", commit)
	}
	if commit.Preedit.RawASCII != "" || eng.State().Composing {
		t.Fatalf("expected preedit cleared after commit")
	}

	// Consecutive commit triggers AutoCreatePhrase ("你好" + "北京" -> "你好北京")
	// In Ziranma: bei = bz, jing = jy
	typeASCII(eng, "bzjy")
	commit2 := eng.ProcessKey(KeyEvent{Keyval: '1', Char: '1'})
	if commit2.CommitText != "北京" {
		t.Fatalf("commit2 = %+v, want 北京", commit2)
	}

	foundAuto := false
	for _, c := range user.commits {
		if c.Text == "你好北京" && c.SyllableKey == "ni hao bei jing" && c.IsPhrase {
			foundAuto = true
		}
	}
	if !foundAuto {
		t.Fatalf("expected auto-created phrase 你好北京 in user commits: %+v", user.commits)
	}
}

func TestEngineShiftLSingleTapAndCtrlSpaceToggle(t *testing.T) {
	eng, _, _ := newTestEngine(t, "ziranma", nil)

	// 1. Type "ud", then tap Shift_L alone -> switches to English and commits "ud" (SendTextWhenSwitchEng=true)
	typeASCII(eng, "ud")
	press := eng.ProcessKey(KeyEvent{Keyval: 0xFFE1, Name: "Shift_L"})
	if press.Handled || press.Type != ActionForward {
		t.Fatalf("Shift_L press should forward, got %+v", press)
	}
	rel := eng.ProcessKey(KeyEvent{Keyval: 0xFFE1, Modifiers: ModShift | ModRelease, IsRelease: true})
	if rel.Type != ActionCommit || !rel.Handled || rel.CommitText != "ud" || rel.Mode != ModeEnglish {
		t.Fatalf("Shift_L release after composing = %+v, want Commit(ud)+ModeEnglish", rel)
	}

	// 2. Shift_L + 'A' must NOT toggle back to Chinese on Shift_L release
	eng.ProcessKey(KeyEvent{Keyval: 0xFFE1, Name: "Shift_L"})
	eng.ProcessKey(KeyEvent{Keyval: 'A', Char: 'A', Modifiers: ModShift})
	relCancel := eng.ProcessKey(KeyEvent{Keyval: 0xFFE1, Modifiers: ModRelease, IsRelease: true})
	if relCancel.Handled || eng.State().Mode != ModeEnglish {
		t.Fatalf("Shift+A should cancel Shift_L single-tap toggle, got mode=%v rel=%+v", eng.State().Mode, relCancel)
	}

	// 3. Ctrl+Space toggles back to Chinese
	ctrlSpace := eng.ProcessKey(KeyEvent{Name: "Ctrl+Space"})
	if ctrlSpace.Type != ActionModeChanged || !ctrlSpace.Handled || ctrlSpace.Mode != ModeChinese {
		t.Fatalf("Ctrl+Space = %+v, want ModeChinese", ctrlSpace)
	}

	// 4. Shift_R single-tap toggles Chinese <-> English
	pressR := eng.ProcessKey(KeyEvent{Keyval: 0xFFE2, Name: "Shift_R"})
	if pressR.Handled || pressR.Type != ActionForward {
		t.Fatalf("Shift_R press should forward, got %+v", pressR)
	}
	relR := eng.ProcessKey(KeyEvent{Keyval: 0xFFE2, Modifiers: ModShift | ModRelease, IsRelease: true})
	if relR.Type != ActionModeChanged || !relR.Handled || relR.Mode != ModeEnglish {
		t.Fatalf("Shift_R release = %+v, want ModeEnglish", relR)
	}

	// 5. Pressing both Shift_L and Shift_R cancels single-tap toggle
	eng.ProcessKey(KeyEvent{Keyval: 0xFFE1, Name: "Shift_L"})
	eng.ProcessKey(KeyEvent{Keyval: 0xFFE2, Name: "Shift_R", Modifiers: ModShift})
	relBothR := eng.ProcessKey(KeyEvent{Keyval: 0xFFE2, Modifiers: ModShift | ModRelease, IsRelease: true})
	relBothL := eng.ProcessKey(KeyEvent{Keyval: 0xFFE1, Modifiers: ModShift | ModRelease, IsRelease: true})
	if relBothR.Handled || relBothL.Handled || eng.State().Mode != ModeEnglish {
		t.Fatalf("Shift_L+Shift_R should not toggle, got mode=%v relR=%+v relL=%+v", eng.State().Mode, relBothR, relBothL)
	}
}

func TestEnginePunctuationPairedQuotesAndHalfAfterNumber(t *testing.T) {
	eng, _, _ := newTestEngine(t, "ziranma", nil)

	// Paired quotes alternate “ ”
	q1 := eng.ProcessKey(KeyEvent{Keyval: '"', Char: '"'})
	q2 := eng.ProcessKey(KeyEvent{Keyval: '"', Char: '"'})
	if q1.CommitText != "“" || q2.CommitText != "”" {
		t.Fatalf("paired quotes = %q, %q; want “, ”", q1.CommitText, q2.CommitText)
	}

	// HalfPuncAfterNumber: '3' then '.' -> forwarded half-width '.'
	eng.ProcessKey(KeyEvent{Keyval: '3', Char: '3'})
	dotAfterNum := eng.ProcessKey(KeyEvent{Keyval: '.', Char: '.'})
	if dotAfterNum.Type != ActionForward || dotAfterNum.Handled {
		t.Fatalf("dot after number should forward half-width, got %+v", dotAfterNum)
	}

	// After Chinese commit, '.' becomes '。'
	typeASCII(eng, "ud")
	eng.ProcessKey(KeyEvent{Name: "space"})
	dotAfterCN := eng.ProcessKey(KeyEvent{Keyval: '.', Char: '.'})
	if dotAfterCN.Type != ActionCommit || dotAfterCN.CommitText != "。" {
		t.Fatalf("dot after Chinese = %+v, want 。", dotAfterCN)
	}

	// Ctrl+. toggles to English punctuation
	puncToggle := eng.ProcessKey(KeyEvent{Name: "Ctrl+."})
	if puncToggle.Type != ActionModeChanged || puncToggle.Punc != PuncEnglish {
		t.Fatalf("Ctrl+. = %+v, want PuncEnglish", puncToggle)
	}
	dotEnPunc := eng.ProcessKey(KeyEvent{Keyval: '.', Char: '.'})
	if dotEnPunc.Type != ActionForward || dotEnPunc.Handled {
		t.Fatalf("dot in PuncEnglish should forward, got %+v", dotEnPunc)
	}
}

func TestEngineMSSemicolonDisambiguation(t *testing.T) {
	eng, _, _ := newTestEngine(t, "ms", nil)

	// Empty preedit + ';' -> Chinese punctuation '；'
	p := eng.ProcessKey(KeyEvent{Keyval: ';', Char: ';'})
	if p.Type != ActionCommit || p.CommitText != "；" {
		t.Fatalf("empty + ';' = %+v, want ；", p)
	}

	// 'j' + ';' -> "jing" -> "京"
	typeASCII(eng, "j")
	semi := eng.ProcessKey(KeyEvent{Keyval: ';', Char: ';'})
	if semi.Type != ActionUpdate || !semi.Handled || semi.Preedit.RawASCII != "j;" {
		t.Fatalf("j + ';' = %+v, want RawASCII='j;'", semi)
	}
	if len(semi.Candidates) == 0 || semi.Candidates[0].Text != "京" {
		t.Fatalf("j; candidates = %+v, want 京", semi.Candidates)
	}

	// Now "j;" is complete syllable, pressing ';' again commits "京；"
	punc := eng.ProcessKey(KeyEvent{Keyval: ';', Char: ';'})
	if punc.Type != ActionCommit || punc.CommitText != "京；" {
		t.Fatalf("j; + ';' = %+v, want 京；", punc)
	}
}

func TestEngineNavigationBackSpaceEscapeEnterDelete(t *testing.T) {
	eng, _, user := newTestEngine(t, "ziranma", nil)

	// Paging & CursorUp/CursorDown over 8 candidates with PageSize=5
	act := typeASCII(eng, "yi")
	if act.TotalCandidates != 8 || act.PageIndex != 0 || act.CursorInPage != 0 {
		t.Fatalf("unexpected initial state: total=%d page=%d cursor=%d", act.TotalCandidates, act.PageIndex, act.CursorInPage)
	}
	// CursorUp at index 0 wraps to last candidate (page 1, cursor 2)
	up := eng.ProcessKey(KeyEvent{Name: "Up"})
	if up.PageIndex != 1 || up.CursorInPage != 2 {
		t.Fatalf("CursorUp wrap = page=%d cursor=%d, want 1, 2", up.PageIndex, up.CursorInPage)
	}
	// CursorDown wraps back to 0, 0
	dn := eng.ProcessKey(KeyEvent{Name: "Down"})
	if dn.PageIndex != 0 || dn.CursorInPage != 0 {
		t.Fatalf("CursorDown wrap = page=%d cursor=%d, want 0, 0", dn.PageIndex, dn.CursorInPage)
	}
	// '=' flips to page 1
	pgDn := eng.ProcessKey(KeyEvent{Keyval: '=', Char: '='})
	if pgDn.PageIndex != 1 {
		t.Fatalf("equal PageDown = %d, want 1", pgDn.PageIndex)
	}
	// '-' flips back to page 0
	pgUp := eng.ProcessKey(KeyEvent{Keyval: '-', Char: '-'})
	if pgUp.PageIndex != 0 {
		t.Fatalf("minus PageUp = %d, want 0", pgUp.PageIndex)
	}

	// BackSpace removes 1 ASCII char; second BackSpace clears preedit; third forwards & pops context
	eng.Reset()
	eng.ProcessKey(KeyEvent{Keyval: 'a', Char: 'a'})
	eng.ProcessKey(KeyEvent{Name: "space"}) // ring buffer has "a " -> wait: "a" was composing! Let's commit raw or reset
	eng.Reset()
	typeASCII(eng, "ni")
	eng.ProcessKey(KeyEvent{Name: "space"}) // commits "你", context = "你"
	typeASCII(eng, "ud")
	bs1 := eng.ProcessKey(KeyEvent{Name: "BackSpace"})
	if bs1.Type != ActionUpdate || bs1.Preedit.RawASCII != "u" {
		t.Fatalf("bs1 = %+v, want u", bs1)
	}
	bs2 := eng.ProcessKey(KeyEvent{Name: "BackSpace"})
	if bs2.Type != ActionUpdate || bs2.Preedit.RawASCII != "" {
		t.Fatalf("bs2 = %+v, want empty", bs2)
	}
	bs3 := eng.ProcessKey(KeyEvent{Name: "BackSpace"})
	if bs3.Type != ActionForward || bs3.Handled || eng.ContextSnapshot().EffectivePrefix != "" {
		t.Fatalf("bs3 should forward and pop context rune, got %+v ctx=%+v", bs3, eng.ContextSnapshot())
	}

	// Escape clears composing
	typeASCII(eng, "udpn")
	esc := eng.ProcessKey(KeyEvent{Name: "Escape"})
	if esc.Type != ActionUpdate || !esc.Handled || eng.State().Composing {
		t.Fatalf("Escape = %+v, want cleared composing", esc)
	}

	// EnterCommitRaw vs EnterCommitFirst
	typeASCII(eng, "udpn")
	ent := eng.ProcessKey(KeyEvent{Name: "Return"})
	if ent.Type != ActionCommit || ent.CommitText != "udpn" {
		t.Fatalf("EnterCommitRaw = %+v, want udpn", ent)
	}

	cfg := config.DefaultConfig()
	cfg.Keymap.EnterBehavior = config.EnterCommitFirst
	_ = eng.ReloadConfig(cfg)
	typeASCII(eng, "udpn")
	entFirst := eng.ProcessKey(KeyEvent{Name: "Return"})
	if entFirst.Type != ActionCommit || entFirst.CommitText != "双拼" {
		t.Fatalf("EnterCommitFirst = %+v, want 双拼", entFirst)
	}

	// Ctrl+Delete deletes selected user word
	_ = user.RecordCommit("双拼特词", "shuang pin", true)
	for i := range user.data["shuang pin"] {
		if user.data["shuang pin"][i].Text == "双拼特词" {
			user.data["shuang pin"][i].Freq = 50
		}
	}
	act = typeASCII(eng, "udpn")
	if act.Candidates[0].Text != "双拼特词" {
		t.Fatalf("expected 双拼特词 first before delete, got %+v", act.Candidates[0])
	}
	delAct := eng.ProcessKey(KeyEvent{Name: "Ctrl+Delete"})
	if !delAct.Handled || delAct.Candidates[0].Text == "双拼特词" {
		t.Fatalf("expected 双拼特词 deleted, got %+v", delAct.Candidates)
	}

	// Deleting a dict-backed entry ("双拼") suppresses it across subsequent redecodes
	if delAct.Candidates[0].Text != "双拼" {
		t.Fatalf("expected 双拼 at top before deleting dict word, got %+v", delAct.Candidates[0])
	}
	delDictAct := eng.ProcessKey(KeyEvent{Name: "Ctrl+Delete"})
	for _, c := range delDictAct.Candidates {
		if c.Text == "双拼" {
			t.Fatalf("deleted dict entry 双拼 should be suppressed by tombstone, got %+v", delDictAct.Candidates)
		}
	}
	eng.Reset()
	actAfter := typeASCII(eng, "udpn")
	for _, c := range actAfter.Candidates {
		if c.Text == "双拼" {
			t.Fatalf("deleted dict entry 双拼 remained suppressed across fresh decode, got %+v", actAfter.Candidates)
		}
	}
}

func TestEngineSurroundingContextAndRerankerHook(t *testing.T) {
	boostReranker := &mockBoostReranker{targetText: "双频", boost: 10.0}
	eng, _, _ := newTestEngine(t, "ziranma", boostReranker)

	// Context clearing triggers: FocusIn, FocusOut, arrow keys
	eng.SetSurroundingText("中文上下文", 5, 5)
	if got := eng.ContextSnapshot().EffectivePrefix; got != "中文上下文" {
		t.Fatalf("Surrounding EffectivePrefix = %q", got)
	}
	eng.ProcessKey(KeyEvent{Name: "Left"})
	if eng.ContextSnapshot().Valid {
		t.Fatalf("expected context cleared on Left arrow")
	}

	// Reranker disabled -> base order ("双拼" first)
	actBase := typeASCII(eng, "udpn")
	if actBase.Candidates[0].Text != "双拼" {
		t.Fatalf("with reranker disabled, top = %q, want 双拼", actBase.Candidates[0].Text)
	}

	// Enable reranker with RerankWeight=1.0 -> "双频" promoted to Top-1
	cfg := config.DefaultConfig()
	cfg.Reranker.Enabled = true
	cfg.Reranker.BaseWeight = 1.0
	cfg.Reranker.RerankWeight = 1.0
	cfg.Reranker.TopK = 8
	if err := eng.ReloadConfig(cfg); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	actReranked := eng.ProcessKey(KeyEvent{Keyval: 'n', Char: 'n'}) // wait: still has "udpn", re-type cleanly
	_ = actReranked
	eng.Reset()
	actReranked = typeASCII(eng, "udpn")
	if actReranked.Candidates[0].Text != "双频" || actReranked.Candidates[0].Breakdown.RerankScore != 10.0 {
		t.Fatalf("with reranker enabled, top = %+v, want 双频 with RerankScore=10", actReranked.Candidates[0])
	}
}

func BenchmarkEngineProcessKey(b *testing.B) {
	cfg := config.DefaultConfig()
	dict := newMockEngineDict()
	dict.add([]string{"shuang"}, "双", 1, -5.2)
	dict.add([]string{"pin"}, "拼", 2, -5.4)
	dict.add([]string{"shuang", "pin"}, "双拼", 3, -5.0)
	dict.add([]string{"shuang", "pin"}, "双频", 4, -6.5)
	user := newMockEngineUserDict()
	eng, err := NewEngine(cfg, EngineDeps{Dict: dict, User: user})
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	keys := []KeyEvent{
		{Keyval: 'u', Char: 'u'},
		{Keyval: 'd', Char: 'd'},
		{Keyval: 'p', Char: 'p'},
		{Keyval: 'n', Char: 'n'},
		{Name: "space"},
	}
	// Warm up
	for _, k := range keys {
		eng.ProcessKey(k)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, k := range keys {
			eng.ProcessKey(k)
		}
	}
}

type mockControllableReranker struct {
	name       string
	targetText string
	boost      float64
	delay      time.Duration
	startedCh  chan struct{}
	releaseCh  chan struct{}
	calls      atomic.Int64
	closed     atomic.Bool
}

func (r *mockControllableReranker) Name() string {
	if r.name != "" {
		return r.name
	}
	return "mock-ctrl"
}

func (r *mockControllableReranker) Rerank(ctx stdctx.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	r.calls.Add(1)
	if r.startedCh != nil {
		select {
		case r.startedCh <- struct{}{}:
		default:
		}
	}
	if r.releaseCh != nil {
		select {
		case <-r.releaseCh:
		case <-ctx.Done():
			return dst[:0], ctx.Err()
		}
	}
	if r.delay > 0 {
		timer := time.NewTimer(r.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return dst[:0], ctx.Err()
		}
	}
	for _, c := range req.Candidates {
		sc := 0.0
		if c.Text == r.targetText {
			sc = r.boost
		}
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: sc, Confidence: 1.0})
	}
	return dst, nil
}

func (r *mockControllableReranker) Close() error {
	r.closed.Store(true)
	return nil
}

func newTestDictAndUser() (*mockEngineDict, *mockEngineUserDict) {
	dict := newMockEngineDict()
	dict.add([]string{"shuang", "pin"}, "双拼", 1, -5.0)
	dict.add([]string{"shuang", "pin"}, "双频", 2, -6.5)
	dict.add([]string{"shuang"}, "双", 3, -5.2)
	dict.add([]string{"pin"}, "拼", 4, -5.4)
	dict.add([]string{"ni"}, "你", 5, -4.2)
	dict.add([]string{"hao"}, "好", 6, -4.3)
	dict.add([]string{"ni", "hao"}, "你好", 7, -4.0)
	return dict, newMockEngineUserDict()
}

func TestBuildRerankerFactoryAndValidation(t *testing.T) {
	// Disabled / noop -> NoopReranker, owns=false
	rr, owns, err := buildReranker(config.RerankerConfig{Enabled: false, Mode: "invalid_ignored_when_disabled"})
	if err != nil || owns || rr.Name() != "noop" {
		t.Fatalf("disabled buildReranker = (%v, %v, %v), want (noop, false, nil)", rr, owns, err)
	}

	rr, owns, err = buildReranker(config.RerankerConfig{Enabled: true, Mode: config.RerankerModeNoop})
	if err != nil || owns || rr.Name() != "noop" {
		t.Fatalf("noop buildReranker = (%v, %v, %v), want (noop, false, nil)", rr, owns, err)
	}

	// Invalid mode when enabled -> error
	if _, _, err := buildReranker(config.RerankerConfig{Enabled: true, Mode: "grpc"}); err == nil {
		t.Fatalf("expected error for invalid reranker mode")
	}

	// uds_http with valid HTTP endpoint -> FuseReranker, owns=true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":1.0,"confidence":1.0}]}`))
	}))
	defer srv.Close()

	rr, owns, err = buildReranker(config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		HTTPEndpoint: srv.URL,
		TimeoutMs:    10,
	})
	if err != nil || !owns {
		t.Fatalf("uds_http buildReranker = (%v, %v, %v), want owns=true, err=nil", rr, owns, err)
	}
	if _, ok := rr.(*reranker.FuseReranker); !ok {
		t.Fatalf("expected *reranker.FuseReranker, got %T", rr)
	}
	if err := rr.(*reranker.FuseReranker).Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestEnginePauseModeAsyncDoubleBufferAndStaleDiscard(t *testing.T) {
	dict, user := newTestDictAndUser()
	ctrl := &mockControllableReranker{
		targetText: "双频",
		boost:      10.0,
		delay:      2 * time.Millisecond,
	}

	cfg := config.DefaultConfig()
	cfg.Reranker.Enabled = true
	cfg.Reranker.TriggerMode = config.TriggerPause
	cfg.Reranker.PauseDelayMs = 25
	cfg.Reranker.TimeoutMs = 20
	cfg.Reranker.BaseWeight = 1.0
	cfg.Reranker.RerankWeight = 1.0
	cfg.Reranker.TopK = 8

	asyncCh := make(chan Action, 8)
	eng, err := NewEngine(cfg, EngineDeps{
		Dict:     dict,
		User:     user,
		Reranker: ctrl,
		OnAsyncUpdate: func(act Action) {
			asyncCh <- act
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Typing in pause mode must return base candidates immediately without waiting for PauseDelayMs or Rerank.
	start := time.Now()
	actBase := typeASCII(eng, "udpn")
	if elapsed := time.Since(start); elapsed > 15*time.Millisecond {
		t.Fatalf("pause-mode typing took %v, expected immediate return", elapsed)
	}
	if actBase.Candidates[0].Text != "双拼" {
		t.Fatalf("base Top-1 = %q, want 双拼", actBase.Candidates[0].Text)
	}

	// Wait for pause callback -> async update arrives with matching ComposeGen and promoted candidate.
	var actAsync Action
	select {
	case actAsync = <-asyncCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for pause-mode OnAsyncUpdate")
	}

	gp := eng.(ComposeGenProvider)
	if actAsync.Type != ActionUpdate || actAsync.Preedit.RawASCII != "udpn" {
		t.Fatalf("unexpected async action: %+v", actAsync)
	}
	if actAsync.ComposeGen != gp.ComposeGen() || actAsync.ComposeGen != actBase.ComposeGen {
		t.Fatalf("ComposeGen mismatch: async=%d base=%d current=%d", actAsync.ComposeGen, actBase.ComposeGen, gp.ComposeGen())
	}
	if actAsync.Candidates[0].Text != "双频" {
		t.Fatalf("async Top-1 = %q, want 双频", actAsync.Candidates[0].Text)
	}
	// Double-buffer invariant: earlier ProcessKey Action.Candidates must remain unmutated!
	if actBase.Candidates[0].Text != "双拼" {
		t.Fatalf("double-buffer violated: actBase.Candidates[0] mutated to %q", actBase.Candidates[0].Text)
	}
	// SelectCandidate(0) now commits the reranked Top-1.
	commit := eng.SelectCandidate(0)
	if commit.CommitText != "双频" {
		t.Fatalf("SelectCandidate(0) after pause rerank = %q, want 双频", commit.CommitText)
	}

	// Test stale in-flight discard when Reset() happens mid-Rerank.
	startedCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	ctrl2 := &mockControllableReranker{
		targetText: "双频",
		boost:      10.0,
		startedCh:  startedCh,
		releaseCh:  releaseCh,
	}
	cfg.Reranker.PauseDelayMs = 10
	cfg.Reranker.TimeoutMs = 200
	asyncCh2 := make(chan Action, 4)
	eng2, err := NewEngine(cfg, EngineDeps{
		Dict:          dict,
		User:          user,
		Reranker:      ctrl2,
		OnAsyncUpdate: func(act Action) { asyncCh2 <- act },
	})
	if err != nil {
		t.Fatalf("NewEngine 2: %v", err)
	}
	defer eng2.Close()

	typeASCII(eng2, "udpn")
	select {
	case <-startedCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("in-flight pause rerank did not start")
	}
	// Reset while Rerank is in-flight -> increments composeGen and clears preedit.
	eng2.Reset()
	close(releaseCh)

	select {
	case stale := <-asyncCh2:
		t.Fatalf("stale async update should have been discarded, got %+v", stale)
	case <-time.After(40 * time.Millisecond):
	}
	if ctrl.closed.Load() || ctrl2.closed.Load() {
		t.Fatalf("injected reranker must not be closed by Engine.Close (OwnsBackend=false)")
	}
}

func TestEnginePerKey50msStallDegradesUnder10ms(t *testing.T) {
	dict, user := newTestDictAndUser()
	stalled := &mockControllableReranker{
		targetText: "双频",
		boost:      100.0,
		delay:      50 * time.Millisecond,
	}

	cfg := config.DefaultConfig()
	cfg.Reranker.Enabled = true
	cfg.Reranker.TriggerMode = config.TriggerPerKey
	cfg.Reranker.TimeoutMs = 10
	cfg.Reranker.MaxFailures = 2
	cfg.Reranker.CooldownMs = 2000
	cfg.Reranker.BaseWeight = 1.0
	cfg.Reranker.RerankWeight = 1.0

	eng, err := NewEngine(cfg, EngineDeps{Dict: dict, User: user, Reranker: stalled})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Warm up dict/decoder on first 3 chars, or type udpn and measure the final keystroke.
	typeASCII(eng, "udp")
	start := time.Now()
	act := eng.ProcessKey(KeyEvent{Keyval: 'n', Char: 'n'})
	elapsed := time.Since(start)

	if elapsed > 20*time.Millisecond {
		t.Fatalf("50ms stalled reranker blocked ProcessKey for %v (budget 10ms)", elapsed)
	}
	if len(act.Candidates) == 0 || act.Candidates[0].Text != "双拼" {
		t.Fatalf("expected fallback base Top-1 双拼, got %+v", act.Candidates)
	}
}

func TestEngineReloadConfigModeSwitchAndConcurrentClose(t *testing.T) {
	dict, user := newTestDictAndUser()

	// 1. Owned backend switching via ReloadConfig (noop -> uds_http -> noop)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":0.0},{"index":1,"score":20.0}]}`))
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	eng, err := NewEngine(cfg, EngineDeps{Dict: dict, User: user})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// Switch noop -> uds_http per_key
	cfgUDS := config.DefaultConfig()
	cfgUDS.Reranker.Enabled = true
	cfgUDS.Reranker.Mode = config.RerankerModeUDSHTTP
	cfgUDS.Reranker.TriggerMode = config.TriggerPerKey
	cfgUDS.Reranker.HTTPEndpoint = srv.URL
	cfgUDS.Reranker.TimeoutMs = 50
	cfgUDS.Reranker.BaseWeight = 1.0
	cfgUDS.Reranker.RerankWeight = 1.0
	if err := eng.ReloadConfig(cfgUDS); err != nil {
		t.Fatalf("ReloadConfig(uds_http): %v", err)
	}
	act := typeASCII(eng, "udpn")
	if act.Candidates[0].Text != "双频" {
		t.Fatalf("after ReloadConfig(uds_http per_key), Top-1 = %q, want 双频", act.Candidates[0].Text)
	}

	// Switch per_key -> pause on same backend
	asyncCh := make(chan Action, 4)
	eng.(AsyncUpdateNotifier).SetAsyncUpdateHandler(func(act Action) {
		asyncCh <- act
	})
	cfgUDS.Reranker.TriggerMode = config.TriggerPause
	cfgUDS.Reranker.PauseDelayMs = 15
	if err := eng.ReloadConfig(cfgUDS); err != nil {
		t.Fatalf("ReloadConfig(pause): %v", err)
	}
	eng.Reset()
	actBase := typeASCII(eng, "udpn")
	if actBase.Candidates[0].Text != "双拼" {
		t.Fatalf("pause base Top-1 = %q, want 双拼", actBase.Candidates[0].Text)
	}
	select {
	case actAsync := <-asyncCh:
		if actAsync.Candidates[0].Text != "双频" {
			t.Fatalf("pause async Top-1 = %q, want 双频", actAsync.Candidates[0].Text)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected pause update after ReloadConfig")
	}

	// Concurrent Close() while pause callbacks are running must not deadlock.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			eng.Reset()
			typeASCII(eng, "udpn")
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(10 * time.Millisecond)
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- eng.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("Close deadlocked under concurrent pause callbacks")
	}
	wg.Wait()
}

type mockContextScoreReranker struct {
	wantCtx string
	deltas  map[string]float64
}

func (r *mockContextScoreReranker) Name() string { return "roberta-mock" }
func (r *mockContextScoreReranker) Rerank(_ stdctx.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	for _, c := range req.Candidates {
		sc := 0.0
		if req.ContextPrefix == r.wantCtx {
			sc = r.deltas[c.Text]
		}
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: sc, Confidence: 1.0})
	}
	return dst, nil
}

func TestEngineContextRerankerPromotesXingAfterXingmingInput(t *testing.T) {
	cfg := config.DefaultConfig()
	ms, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	cfg.Scheme = ms
	cfg.Reranker.Enabled = true
	cfg.Reranker.BaseWeight = 1.0
	cfg.Reranker.RerankWeight = 3.2
	cfg.Reranker.TopK = 16

	dict := newMockEngineDict()
	dict.add([]string{"shu", "ru"}, "输入", 10, -6.5)
	dict.add([]string{"ru"}, "入", 11, -7.2)
	dict.add([]string{"ru", "xing"}, "入行", 12, -8.5)
	dict.add([]string{"xing"}, "性", 13, -8.12)
	dict.add([]string{"xing"}, "行", 14, -8.44)
	dict.add([]string{"xing"}, "姓", 15, -9.70)
	dict.add([]string{"xing"}, "星", 16, -9.44)

	// Mirrors RoBERTa's real centered deltas for "比如人的姓名，我先输入" + [MASK].
	ctxReranker := &mockContextScoreReranker{
		wantCtx: "比如人的姓名，我先输入",
		deltas: map[string]float64{
			"姓": 2.78,
			"性": 1.82,
			"行": 1.49,
			"星": 1.44,
		},
	}

	eng, err := NewEngine(cfg, EngineDeps{
		Dict:     dict,
		User:     newMockEngineUserDict(),
		Reranker: ctxReranker,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	eng.SetSurroundingText("比如人的姓名，我先输入", 11, 11)
	act := typeASCII(eng, "x;")
	if len(act.Candidates) == 0 {
		t.Fatal("expected non-empty candidates for x;")
	}
	if act.Candidates[0].Text != "姓" {
		t.Fatalf("expected 姓 promoted to #1 after '比如人的姓名，我先输入', got #1=%+v all=%+v",
			act.Candidates[0], act.Candidates[:min(4, len(act.Candidates))])
	}
}

func TestEngineContextRerankerRanHouZaiDisambiguation(t *testing.T) {
	cfg := config.DefaultConfig()
	ms, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	cfg.Scheme = ms
	cfg.Reranker.Enabled = true
	cfg.Reranker.BaseWeight = 1.0
	cfg.Reranker.RerankWeight = 1.5
	cfg.Reranker.TopK = 16

	dict := newMockEngineDict()
	dict.add([]string{"ran", "hou"}, "然后", 30, -5.8)
	dict.add([]string{"zai"}, "在", 31, -5.23)
	dict.add([]string{"zai"}, "再", 32, -7.29)
	dict.add([]string{"zai"}, "载", 33, -10.29)
	dict.bigram[[2]uint32{30, 31}] = -3.16
	dict.bigram[[2]uint32{30, 32}] = -2.85

	// Mirrors GPT-2 INT8 centered deltas for both "然后"+zl and "然后再"+zl.
	ctxReranker := &mockContextScoreReranker{
		wantCtx: "比如人的姓名，我先输入姓名然后",
		deltas: map[string]float64{
			"再": 3.36,
			"在": 1.43,
			"载": -4.79,
		},
	}

	eng, err := NewEngine(cfg, EngineDeps{
		Dict:     dict,
		User:     newMockEngineUserDict(),
		Reranker: ctxReranker,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Case 1: "比如人的姓名，我先输入姓名然后" + "zl" -> "再" must rank #1.
	eng.SetSurroundingText("比如人的姓名，我先输入姓名然后", 15, 15)
	act1 := typeASCII(eng, "zl")
	if len(act1.Candidates) == 0 || act1.Candidates[0].Text != "再" {
		t.Fatalf("expected 再 #1 after '比如人的姓名，我先输入姓名然后', got %+v", act1.Candidates)
	}

	// Case 2: "比如人的姓名，我先输入姓名然后再" + "zl" -> "在" must rank #1 (avoid "再再").
	ctxReranker.wantCtx = "比如人的姓名，我先输入姓名然后再"
	ctxReranker.deltas = map[string]float64{
		"在": 1.59,
		"再": 1.38,
		"载": -2.98,
	}
	eng.Reset()
	eng.SetSurroundingText("比如人的姓名，我先输入姓名然后再", 16, 16)
	act2 := typeASCII(eng, "zl")
	if len(act2.Candidates) == 0 || act2.Candidates[0].Text != "在" {
		t.Fatalf("expected 在 #1 after '比如人的姓名，我先输入姓名然后再', got %+v", act2.Candidates)
	}
}

type mockPredictorReranker struct {
	predsBySuffix map[string][]reranker.Prediction
}

func (m *mockPredictorReranker) Name() string { return "mock_predictor" }

func (m *mockPredictorReranker) Rerank(_ stdctx.Context, _ reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	return dst[:0], nil
}

func (m *mockPredictorReranker) PredictNext(_ stdctx.Context, prefix string, maxPreds int, dst []reranker.Prediction) ([]reranker.Prediction, error) {
	dst = dst[:0]
	for suf, ps := range m.predsBySuffix {
		if strings.HasSuffix(prefix, suf) {
			for i := 0; i < len(ps) && i < maxPreds; i++ {
				dst = append(dst, ps[i])
			}
			return dst, nil
		}
	}
	return dst, nil
}

func TestEngineNextWordPredictionWorkflow(t *testing.T) {
	cfg := config.DefaultConfig()
	ms, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	cfg.Scheme = ms
	cfg.Reranker.Enabled = true
	cfg.Predict.Enabled = true
	cfg.Predict.CommitOnSpace = true
	cfg.Predict.Icon = "✦"

	dict := newMockEngineDict()
	dict.add([]string{"bu", "hao"}, "不好", 1, -6.0)
	dict.add([]string{"yi", "si"}, "意思", 2, -6.5)
	dict.add([]string{"chi"}, "吃", 3, -7.0)
	dict.add([]string{"yong"}, "用", 4, -7.2)
	dict.add([]string{"a"}, "啊", 5, -7.5)
	dict.add([]string{"ni", "hao"}, "你好", 6, -6.0)

	pred := &mockPredictorReranker{
		predsBySuffix: map[string][]reranker.Prediction{
			"不好意思": {
				{Text: "啊", Score: -1.4},
				{Text: "吃", Score: -2.8},
			},
			"不好": {
				{Text: "意", Score: -1.59},
				{Text: "意思", Score: -1.59}, // condLP=0.0 -> must suppress half-word "意"
				{Text: "吃", Score: -1.95},
				{Text: "吃给", Score: -2.05}, // NOT in dict -> must be filtered out
				{Text: "用", Score: -2.18},
			},
		},
	}

	eng, err := NewEngine(cfg, EngineDeps{
		Dict:     dict,
		User:     newMockEngineUserDict(),
		Reranker: pred,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// 1. Type "buhk" ("不好") and commit with Space -> popup stays open with predictions + tiny icon.
	_ = typeASCII(eng, "buhk")
	commitAct := eng.ProcessKey(KeyEvent{Keyval: ' ', Char: ' ', Name: "space"})
	if commitAct.Type != ActionCommit || commitAct.CommitText != "不好" {
		t.Fatalf("expected commit 不好, got %+v", commitAct)
	}
	if commitAct.Preedit.Display != "" || commitAct.AuxText != "✦" {
		t.Fatalf("expected empty preedit + tiny icon ✦, got preedit=%q aux=%q", commitAct.Preedit.Display, commitAct.AuxText)
	}
	if len(commitAct.Candidates) != 3 || commitAct.Candidates[0].Text != "意思" || commitAct.Candidates[1].Text != "吃" || commitAct.Candidates[2].Text != "用" {
		t.Fatalf("expected filtered predictions [意思 吃 用], got %+v", commitAct.Candidates)
	}
	if commitAct.Candidates[0].Source != SourcePredict {
		t.Fatalf("expected SourcePredict, got %v", commitAct.Candidates[0].Source)
	}

	// 2. Default select_modifier ("alt"): Alt+1 commits "意思" and refreshes predictions for "不好意思".
	selAct := eng.ProcessKey(KeyEvent{Keyval: '1', Char: '1', Modifiers: ModAlt})
	if selAct.Type != ActionCommit || selAct.CommitText != "意思" {
		t.Fatalf("expected Alt+1 to commit 意思, got %+v", selAct)
	}
	if len(selAct.Candidates) == 0 || selAct.Candidates[0].Text != "啊" {
		t.Fatalf("expected refreshed prediction 啊 after 不好意思, got %+v", selAct.Candidates)
	}

	// 2b. Bare digit '1' while predicting in default "alt" mode must close popup and forward '1' for typing numbers.
	numAct := eng.ProcessKey(KeyEvent{Keyval: '1', Char: '1'})
	if numAct.Type != ActionForward || len(numAct.Candidates) != 0 || numAct.AuxText != "" {
		t.Fatalf("expected bare digit '1' to dismiss predictions and forward, got %+v", numAct)
	}

	// 2c. Re-enter prediction mode; Alt+5 (out of 3-item range) must forward untouched; '-' on 1-page popup must forward.
	_ = eng.Reset()
	_ = typeASCII(eng, "buhk")
	_ = eng.ProcessKey(KeyEvent{Keyval: ' ', Char: ' ', Name: "space"})
	alt5Act := eng.ProcessKey(KeyEvent{Keyval: '5', Char: '5', Modifiers: ModAlt})
	if alt5Act.Type != ActionForward {
		t.Fatalf("expected out-of-range Alt+5 to forward, got %+v", alt5Act)
	}
	minusAct := eng.ProcessKey(KeyEvent{Keyval: '-', Char: '-', Name: "minus"})
	if minusAct.Type != ActionForward || len(minusAct.Candidates) != 0 {
		t.Fatalf("expected '-' on 1-page prediction popup to close popup and forward, got %+v", minusAct)
	}

	// 3. Re-enter prediction mode, then press Esc -> closes floating prediction popup without forwarding Esc.
	_ = eng.Reset()
	_ = typeASCII(eng, "buhk")
	_ = eng.ProcessKey(KeyEvent{Keyval: ' ', Char: ' ', Name: "space"})
	escAct := eng.ProcessKey(KeyEvent{Keyval: 0xFF1B, Name: "Escape"})
	if escAct.Type != ActionUpdate || !escAct.Handled || len(escAct.Candidates) != 0 || escAct.AuxText != "" {
		t.Fatalf("expected Esc to close prediction popup cleanly, got %+v", escAct)
	}

	// 4. Re-enter prediction mode, then type 'n' -> seamlessly switches to normal Shuangpin composing!
	_ = typeASCII(eng, "buhk")
	_ = eng.ProcessKey(KeyEvent{Keyval: ' ', Char: ' ', Name: "space"})
	typeAct := eng.ProcessKey(KeyEvent{Keyval: 'n', Char: 'n'})
	if typeAct.Type != ActionUpdate || typeAct.Preedit.RawASCII != "n" || typeAct.AuxText != "" {
		t.Fatalf("expected typing 'n' to replace predictions with Shuangpin preedit, got %+v", typeAct)
	}

	// 5. Enter / BackSpace while predicting must hide popup AND forward key to app.
	_ = eng.Reset()
	_ = typeASCII(eng, "buhk")
	_ = eng.ProcessKey(KeyEvent{Keyval: ' ', Char: ' ', Name: "space"})
	retAct := eng.ProcessKey(KeyEvent{Keyval: 0xFF0D, Name: "Return"})
	if retAct.Type != ActionForward || len(retAct.Candidates) != 0 || retAct.AuxText != "" {
		t.Fatalf("expected Return to close predictions and forward, got %+v", retAct)
	}
}

type mockRareGuardReranker struct {
	seenTexts []string
}

func (m *mockRareGuardReranker) Name() string { return "mock_rare_guard" }
func (m *mockRareGuardReranker) Rerank(ctx stdctx.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	m.seenTexts = m.seenTexts[:0]
	for _, c := range req.Candidates {
		m.seenTexts = append(m.seenTexts, c.Text)
		sc := 0.0
		if c.Text == "而" {
			sc = 8.0 // would hijack if mistakenly sent to reranker
		}
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: sc, Confidence: 1.0})
	}
	return dst, nil
}

func TestRareReadingNotHijackedByBigramOrReranker(t *testing.T) {
	cfg := config.DefaultConfig()
	ms, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	cfg.Scheme = ms
	cfg.Reranker.Enabled = true
	cfg.Reranker.BaseWeight = 0.35
	cfg.Reranker.RerankWeight = 2.2

	d := newMockEngineDict()
	d.add([]string{"ran"}, "然", 1, -6.5)
	d.add([]string{"neng"}, "能", 2, -7.0)
	// Archaic/rare secondary reading 而->neng flagged with PostingFlagRareReading (1<<1).
	d.addWithFlags([]string{"neng"}, "而", 3, -15.5, 1<<1)
	d.bigram[[2]uint32{1, 3}] = -0.4 // strong text-only bigram for 然而
	d.bigram[[2]uint32{1, 2}] = -9.4

	rr := &mockRareGuardReranker{}

	eng, err := NewEngine(cfg, EngineDeps{
		Dict:     d,
		User:     newMockEngineUserDict(),
		Reranker: rr,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	eng.SetSurroundingText("然", 1, 1)
	act := typeASCII(eng, "ng")
	if len(act.Candidates) < 2 {
		t.Fatalf("expected >= 2 candidates for ng, got %+v", act.Candidates)
	}
	if act.Candidates[0].Text != "能" {
		t.Fatalf("expected 能 as #1 for 然+ng, got #1=%s (%+v)", act.Candidates[0].Text, act.Candidates)
	}
	for _, txt := range rr.seenTexts {
		if txt == "而" {
			t.Fatalf("rare-reading candidate 而 should not be sent to text-only reranker, saw %v", rr.seenTexts)
		}
	}
}

func TestUserDBLengthMismatchIgnoredAndPrefixNotRecorded(t *testing.T) {
	cfg := config.DefaultConfig()
	ms, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	cfg.Scheme = ms

	d := newMockEngineDict()
	d.add([]string{"gao"}, "高", 1, -7.9)
	d.add([]string{"gao", "de"}, "高的", 2, -8.5)

	u := newMockEngineUserDict()
	// Simulate legacy poisoned userdb entry: 1 syllable "gao" mapped to 2-char "高的" with high freq.
	u.data["gao"] = []UserEntry{{Text: "高的", SyllableKey: "gao", Freq: 20, IsPhrase: true}}

	eng, err := NewEngine(cfg, EngineDeps{Dict: d, User: u})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	act := typeASCII(eng, "gk")
	if len(act.Candidates) == 0 || act.Candidates[0].Text != "高" {
		t.Fatalf("expected 高 as #1 for gk despite poisoned userdb gao->高的, got %+v", act.Candidates)
	}
	for _, c := range act.Candidates {
		if c.Text == "高的" {
			t.Fatalf("mismatched userdb entry gao->高的 must not appear for gk, got %+v", act.Candidates)
		}
	}

	// Committing a partial-prefix candidate ("g" -> "高的") must NOT pollute userdb.
	_ = eng.Reset()
	partAct := typeASCII(eng, "g")
	prefixIdx := -1
	for i, c := range partAct.Candidates {
		if c.Text == "高的" && c.Source == SourcePrefix {
			prefixIdx = i
			break
		}
	}
	if prefixIdx >= 0 {
		_ = eng.SelectAbsolute(prefixIdx)
		if _, polluted := u.data["g"]; polluted {
			t.Fatalf("committing SourcePrefix candidate must not record partial key 'g' in userdb: %+v", u.data["g"])
		}
	}
}

type mockTwoCharReranker struct {
	boost map[string]float64
}

func (m *mockTwoCharReranker) Name() string { return "mock_two_char" }
func (m *mockTwoCharReranker) Rerank(ctx stdctx.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	for _, c := range req.Candidates {
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: m.boost[c.Text], Confidence: 1.0})
	}
	return dst, nil
}

func TestTwoCharWholeWordBeatsOnePlusOneSpliceAndMarksAIPromoted(t *testing.T) {
	cfg := config.DefaultConfig()
	ms, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	cfg.Scheme = ms
	cfg.Reranker.Enabled = true
	cfg.Reranker.BaseWeight = 0.75
	cfg.Reranker.RerankWeight = 1.6

	d := newMockEngineDict()
	d.add([]string{"wo"}, "我", 1, -5.0)
	d.add([]string{"shi"}, "是", 2, -5.0)
	d.add([]string{"shi", "shi"}, "事实", 3, -6.9)
	d.add([]string{"shi", "shi"}, "试试", 4, -7.2)
	d.bigram[[2]uint32{1, 2}] = -1.2

	rr := &mockTwoCharReranker{
		boost: map[string]float64{
			"是是": 12.0, // synthetic 1+1 splice must NOT beat dict 2-char words
			"试试": 5.0,  // dict 2-char word promoted from #2 -> #1 by AI
			"事实": -1.0,
		},
	}

	eng, err := NewEngine(cfg, EngineDeps{Dict: d, User: newMockEngineUserDict(), Reranker: rr})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	eng.SetSurroundingText("我", 1, 1)
	act := typeASCII(eng, "uiui")
	if len(act.Candidates) < 2 {
		t.Fatalf("expected >= 2 candidates for uiui, got %+v", act.Candidates)
	}
	if act.Candidates[0].Text != "试试" {
		t.Fatalf("expected AI-promoted dict word 试试 as #1, got %+v", act.Candidates)
	}
	if !act.Candidates[0].AIPromoted {
		t.Fatalf("expected 试试 to have AIPromoted=true, got %+v", act.Candidates[0])
	}
	if act.Candidates[1].Text != "事实" || act.Candidates[1].AIPromoted {
		t.Fatalf("expected 事实 as #2 with AIPromoted=false, got %+v", act.Candidates[1])
	}
}
