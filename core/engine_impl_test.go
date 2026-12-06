package core

import (
	stdctx "context"
	"fmt"
	"strings"
	"testing"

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
	de := DictEntry{Text: text, WordID: wid, SyllCount: uint8(len(sylls)), LogProb: logP}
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
