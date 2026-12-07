package decoder

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"shuangpin/config"
	"shuangpin/core/shuangpin"
)

type syllKey struct {
	n   uint8
	ids [8]uint16
}

type dictRecord struct {
	key   syllKey
	entry DictEntry
}

type mockDict struct {
	syll2ID map[string]uint16
	id2Syll map[uint16]string
	exact   map[syllKey][]DictEntry
	records []dictRecord
	unigram map[uint32]float32
	bigram  map[[2]uint32]float32
	wordID  map[string]uint32
}

func newMockDict() *mockDict {
	return &mockDict{
		syll2ID: make(map[string]uint16),
		id2Syll: make(map[uint16]string),
		exact:   make(map[syllKey][]DictEntry),
		unigram: make(map[uint32]float32),
		bigram:  make(map[[2]uint32]float32),
		wordID:  make(map[string]uint32),
	}
}

func (m *mockDict) addWord(sylls []string, text string, wid uint32, logP float32) {
	var sk syllKey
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
	de := DictEntry{
		Text:      text,
		WordID:    wid,
		SyllCount: uint8(len(sylls)),
		LogProb:   logP,
	}
	m.exact[sk] = append(m.exact[sk], de)
	m.records = append(m.records, dictRecord{key: sk, entry: de})
	m.unigram[wid] = logP
	m.wordID[text] = wid
}

func (m *mockDict) addBigram(w1, w2 uint32, logP float32) {
	m.bigram[[2]uint32{w1, w2}] = logP
}

func (m *mockDict) SyllableID(pinyin string) (uint16, bool) {
	id, ok := m.syll2ID[pinyin]
	return id, ok
}
func (m *mockDict) LookupExact(syllables []uint16, limit int, dst []DictEntry) []DictEntry {
	if len(syllables) > 8 {
		return dst
	}
	var sk syllKey
	sk.n = uint8(len(syllables))
	copy(sk.ids[:], syllables)
	entries := m.exact[sk]
	for i := 0; i < len(entries) && i < limit; i++ {
		dst = append(dst, entries[i])
	}
	return dst
}
func (m *mockDict) LookupPrefix(syllables []uint16, partialPrefix string, limit int, dst []DictEntry) []DictEntry {
	for i := range m.records {
		rec := &m.records[i]
		if partialPrefix != "" {
			if int(rec.key.n) < len(syllables)+1 {
				continue
			}
		} else {
			if int(rec.key.n) <= len(syllables) {
				continue
			}
		}
		match := true
		for j, id := range syllables {
			if rec.key.ids[j] != id {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if partialPrefix != "" {
			lastSyll := m.id2Syll[rec.key.ids[len(syllables)]]
			if !strings.HasPrefix(lastSyll, partialPrefix) {
				continue
			}
		}
		dst = append(dst, rec.entry)
		if len(dst) >= limit {
			return dst
		}
	}
	return dst
}
func (m *mockDict) LookupUnigram(wordID uint32) (float32, bool) {
	lp, ok := m.unigram[wordID]
	return lp, ok
}
func (m *mockDict) LookupBigram(prevWordID, wordID uint32) (float32, bool) {
	lp, ok := m.bigram[[2]uint32{prevWordID, wordID}]
	return lp, ok
}
func (m *mockDict) LookupWordID(text string) (uint32, bool) {
	wid, ok := m.wordID[text]
	return wid, ok
}

type mockUserDict struct {
	entries map[string][]UserEntry
}

func newMockUserDict() *mockUserDict {
	return &mockUserDict{entries: make(map[string][]UserEntry)}
}

func (u *mockUserDict) Lookup(syllableKey string, limit int, dst []UserEntry) []UserEntry {
	for i, e := range u.entries[syllableKey] {
		if i >= limit {
			break
		}
		dst = append(dst, e)
	}
	return dst
}
func (u *mockUserDict) LookupPrefix(prefixKey string, limit int, dst []UserEntry) []UserEntry {
	for k, list := range u.entries {
		if strings.HasPrefix(k, prefixKey) {
			for _, e := range list {
				dst = append(dst, e)
				if len(dst) >= limit {
					return dst
				}
			}
		}
	}
	return dst
}

func buildTestEnv(t *testing.T) (*Decoder, *shuangpin.SchemeTable, *mockDict, *mockUserDict) {
	t.Helper()
	s, _ := config.GetScheme("ziranma")
	tbl, err := shuangpin.CompileScheme(s)
	if err != nil {
		t.Fatalf("CompileScheme: %v", err)
	}
	cfg := config.DefaultConfig().Decoder
	dec := NewDecoder(cfg)

	dict := newMockDict()
	dict.addWord([]string{"wo"}, "我", 1, -4.0)
	dict.addWord([]string{"xiang"}, "想", 2, -4.5)
	dict.addWord([]string{"xi"}, "洗", 3, -6.0)
	dict.addWord([]string{"shuang"}, "双", 4, -5.2)
	dict.addWord([]string{"shuang"}, "爽", 5, -6.0)
	dict.addWord([]string{"pin"}, "拼", 6, -5.5)
	dict.addWord([]string{"pin"}, "品", 7, -5.6)
	dict.addWord([]string{"shuang", "pin"}, "双拼", 8, -5.0)
	dict.addWord([]string{"shuang", "pin"}, "双频", 9, -7.0)
	dict.addWord([]string{"shu", "ru", "fa"}, "输入法", 10, -5.8)
	dict.addWord([]string{"shuang", "pin", "fa"}, "双拼法", 11, -8.5)
	dict.addWord([]string{"yi"}, "意", 12, -5.5)
	dict.addWord([]string{"yi"}, "义", 13, -5.5)
	dict.addWord([]string{"tong"}, "同", 14, -5.0)
	dict.addWord([]string{"zhu"}, "注", 15, -5.0)
	dict.addBigram(1, 2, -1.5)   // 我 -> 想
	dict.addBigram(2, 8, -1.8)   // 想 -> 双拼
	dict.addBigram(8, 10, -1.6)  // 双拼 -> 输入法
	dict.addBigram(14, 12, -1.2) // 同 -> 意
	dict.addBigram(15, 12, -5.0) // 注 -> 意
	dict.addBigram(15, 13, -1.2) // 注 -> 义

	user := newMockUserDict()
	return dec, tbl, dict, user
}

func TestDecoderPhraseSentenceAndContextBigram(t *testing.T) {
	dec, tbl, dict, user := buildTestEnv(t)

	// 1. Exact phrase "udpn" -> "双拼"
	res := dec.Decode("udpn", "", tbl, dict, user)
	if len(res.Candidates) == 0 || res.Candidates[0].Text != "双拼" {
		t.Fatalf("udpn top candidate = %+v, want 双拼", res.Candidates)
	}
	if res.Display != "shuang'pin" {
		t.Fatalf("Display = %q, want shuang'pin", res.Display)
	}
	bd := res.Candidates[0].Breakdown
	expectedTotal := bd.LMScore + bd.BigramScore + bd.UserFreqScore + bd.LengthPenalty + bd.ExactMatchBonus + bd.RerankScore
	if math.Abs(bd.TotalScore-expectedTotal) > 1e-9 {
		t.Fatalf("Breakdown TotalScore %v != sum of terms %v (%+v)", bd.TotalScore, expectedTotal, bd)
	}

	// 2. Full sentence "udpnuurufa" (shuang pin shu ru fa) -> "双拼输入法" (SourceSentence)
	res = dec.Decode("udpnuurufa", "", tbl, dict, user)
	if len(res.Candidates) == 0 || res.Candidates[0].Text != "双拼输入法" {
		t.Fatalf("udpnuurufa top candidate = %+v, want 双拼输入法", res.Candidates)
	}
	if res.Candidates[0].Source != SourceSentence {
		t.Fatalf("udpnuurufa top source = %v, want SourceSentence", res.Candidates[0].Source)
	}

	// 3. Context-aware first-syllable bigram: "同" + "yi" -> "意", "注" + "yi" -> "义"
	res1 := dec.Decode("yi", "我同", tbl, dict, user)
	if len(res1.Candidates) == 0 || res1.Candidates[0].Text != "意" {
		t.Fatalf("context 我同 + yi = %+v, want 意", res1.Candidates)
	}
	res2 := dec.Decode("yi", "关注", tbl, dict, user)
	if len(res2.Candidates) == 0 || res2.Candidates[0].Text != "义" {
		t.Fatalf("context 关注 + yi = %+v, want 义", res2.Candidates)
	}

	// 4. Exact match must beat SourcePrefix even with contextPrefix != ""
	dict.addWord([]string{"shuang", "pin", "fa"}, "双拼法", 11, -3.5) // high unigram prefix
	resExact := dec.Decode("udpn", "我想", tbl, dict, user)
	if len(resExact.Candidates) == 0 || resExact.Candidates[0].Text != "双拼" {
		t.Fatalf("with contextPrefix, exact 双拼 must beat prefix 双拼法, got %+v", resExact.Candidates)
	}

	// 5. Statistical 2-char compound context bigram ("飞" + "ji" -> "机" via "飞机", beating "鸡" & prefix "继续")
	dict.addWord([]string{"fei"}, "飞", 30, -5.5)
	dict.addWord([]string{"ji"}, "鸡", 31, -5.2) // higher standalone unigram than 机
	dict.addWord([]string{"ji"}, "机", 32, -5.4)
	dict.addWord([]string{"fei", "ji"}, "飞机", 33, -6.2)
	dict.addWord([]string{"ji", "xu"}, "继续", 34, -4.5) // high unigram prefix
	resComp := dec.Decode("ji", "飞", tbl, dict, user)
	if len(resComp.Candidates) == 0 || resComp.Candidates[0].Text != "机" {
		t.Fatalf("compound context 飞 + ji = %+v, want 机", resComp.Candidates)
	}
}

func TestDecoderUserBoostDedupAndPrefix(t *testing.T) {
	dec, tbl, dict, user := buildTestEnv(t)

	// User frequent entry boosts "双频" above "双拼" without duplicating "双频"
	user.entries["shuang pin"] = []UserEntry{
		{Text: "双频", SyllableKey: "shuang pin", Freq: 15, IsPhrase: true},
		{Text: "双拼造词", SyllableKey: "shuang pin", Freq: 2, IsPhrase: true},
	}
	res := dec.Decode("udpn", "", tbl, dict, user)
	if len(res.Candidates) == 0 || res.Candidates[0].Text != "双频" {
		t.Fatalf("expected user-boosted 双频 at top, got %+v", res.Candidates)
	}
	count := 0
	for _, c := range res.Candidates {
		if c.Text == "双频" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected deduplicated 双频 count=1, got %d", count)
	}

	// Partial trailing key "udp" -> LookupPrefix([shuang], "p") -> "双拼" / "双频"
	resPrefix := dec.Decode("udp", "", tbl, dict, user)
	if len(resPrefix.Candidates) == 0 {
		t.Fatalf("expected prefix candidates for udp, got 0")
	}
	found := false
	for _, c := range resPrefix.Candidates {
		if c.Text == "双拼" || c.Text == "双频" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected 双拼 or 双频 in prefix results for udp, got %+v", resPrefix.Candidates)
	}

	// Regression: multi-syllable prefix match on first jianpin key ("b" -> "北京" / user "北京用户词")
	// must emit on "b" but must NOT chain into subsequent keys ("bjjy" must not produce "北京京" or "北京用户词京").
	dict.addWord([]string{"bei", "jing"}, "北京", 20, -4.5)
	dict.addWord([]string{"jing"}, "京", 21, -5.0)
	user.entries["bei jing"] = []UserEntry{
		{Text: "北京用户词", SyllableKey: "bei jing", Freq: 20, IsPhrase: true},
	}
	resSingleB := dec.Decode("b", "", tbl, dict, user)
	foundUserPrefix := false
	for _, c := range resSingleB.Candidates {
		if c.Text == "北京用户词" {
			foundUserPrefix = true
			break
		}
	}
	if !foundUserPrefix {
		t.Fatalf("expected user prefix extension 北京用户词 on 'b', got %+v", resSingleB.Candidates)
	}
	resChain := dec.Decode("bjjy", "", tbl, dict, user)
	for _, c := range resChain.Candidates {
		if strings.Contains(c.Text, "北京京") || strings.Contains(c.Text, "北京用户词京") {
			t.Fatalf("prefix extension leaked into Viterbi chaining: %+v", c)
		}
	}
}

func TestDecoderMaxCandidatesLimit(t *testing.T) {
	s, _ := config.GetScheme("ziranma")
	tbl, _ := shuangpin.CompileScheme(s)
	cfg := config.DefaultConfig().Decoder
	cfg.MaxCandidates = 32
	dec := NewDecoder(cfg)

	dict := newMockDict()
	for i := 0; i < 50; i++ {
		dict.addWord([]string{"yi"}, fmt.Sprintf("字%02d", i), uint32(i+1), float32(-4.0-0.05*float64(i)))
	}
	res := dec.Decode("yi", "", tbl, dict, nil)
	if len(res.Candidates) != 32 {
		t.Fatalf("len(Candidates) = %d, want 32", len(res.Candidates))
	}
	for i := 1; i < len(res.Candidates); i++ {
		if res.Candidates[i].Score > res.Candidates[i-1].Score {
			t.Fatalf("candidates not sorted descending at %d: %v > %v", i, res.Candidates[i].Score, res.Candidates[i-1].Score)
		}
	}
}

func TestDecoderAllocsSteadyState(t *testing.T) {
	dec, tbl, dict, user := buildTestEnv(t)
	// 1. Single-syllable lookup: 0 allocs/op in steady state
	_ = dec.Decode("yi", "我同", tbl, dict, user)
	allocsSingle := testing.AllocsPerRun(200, func() {
		res := dec.Decode("yi", "我同", tbl, dict, user)
		if len(res.Candidates) == 0 {
			t.Fatal("empty candidates")
		}
	})
	t.Logf("Decode(yi) steady-state allocs/op: %.2f", allocsSingle)
	if allocsSingle > 0 {
		t.Fatalf("expected 0 allocs/op for single-syllable Decode, got %.2f", allocsSingle)
	}

	// 2. Multi-syllable with beam sentence combinations: near-0 allocs/op
	_ = dec.Decode("udpn", "我想", tbl, dict, user)
	allocsPhrase := testing.AllocsPerRun(200, func() {
		res := dec.Decode("udpn", "我想", tbl, dict, user)
		if len(res.Candidates) == 0 {
			t.Fatal("empty candidates")
		}
	})
	t.Logf("Decode(udpn) steady-state allocs/op: %.2f", allocsPhrase)
	if allocsPhrase > 4 {
		t.Fatalf("expected <= 4 allocs/op in steady-state multi-path Decode, got %.2f", allocsPhrase)
	}
}

func TestDecoderNoCrossWordCompoundBigramFalseBoost(t *testing.T) {
	s, ok := config.GetScheme("ms")
	if !ok {
		t.Fatal("missing ms scheme")
	}
	tbl, err := shuangpin.CompileScheme(s)
	if err != nil {
		t.Fatalf("CompileScheme(ms): %v", err)
	}
	dec := NewDecoder(config.DefaultConfig().Decoder)

	dict := newMockDict()
	dict.addWord([]string{"shu", "ru"}, "输入", 10, -6.5)
	dict.addWord([]string{"ru"}, "入", 11, -7.2)
	dict.addWord([]string{"ru", "xing"}, "入行", 12, -8.5)
	dict.addWord([]string{"xing"}, "行", 13, -8.4)
	dict.addWord([]string{"xing"}, "性", 14, -8.1)
	dict.addWord([]string{"xing"}, "姓", 15, -9.7)
	dict.addWord([]string{"fei"}, "飞", 20, -6.5)
	dict.addWord([]string{"ji"}, "机", 21, -8.2)
	dict.addWord([]string{"ji"}, "及", 22, -6.8)
	dict.addWord([]string{"fei", "ji"}, "飞机", 23, -7.2)

	// Context ends with complete 2-char word "输入": must NOT splice "入"+"行"="入行".
	res := dec.Decode("x;", "比如人的姓名，我先输入", tbl, dict, nil)
	if len(res.Candidates) < 3 {
		t.Fatalf("expected >= 3 candidates for x;, got %+v", res.Candidates)
	}
	if res.Candidates[0].Text != "性" {
		t.Fatalf("expected 性 above 行 without false 入行 compound boost; got top=%+v", res.Candidates[0])
	}
	for _, c := range res.Candidates {
		if c.Text == "行" && c.Breakdown.BigramScore > -5.0 {
			t.Fatalf("行 received false cross-word 入行 compound bigram boost: %+v", c.Breakdown)
		}
	}

	// Single-char context "飞" + "ji" MUST still receive the 2-char compound boost for "飞机".
	resSingle := dec.Decode("ji", "飞", tbl, dict, nil)
	if len(resSingle.Candidates) == 0 || resSingle.Candidates[0].Text != "机" {
		t.Fatalf("expected 机 top-1 after single-char context 飞, got %+v", resSingle.Candidates)
	}
}

func TestDecoderCandidateDiversityNoPrefixFlood(t *testing.T) {
	s, ok := config.GetScheme("ms")
	if !ok {
		t.Fatalf("ms scheme missing")
	}
	tbl, err := shuangpin.CompileScheme(s)
	if err != nil {
		t.Fatalf("compile ms scheme: %v", err)
	}
	dec := NewDecoder(config.DefaultConfig().Decoder)
	dict := newMockDict()

	dict.addWord([]string{"wen"}, "问", 1, -8.0)
	dict.addWord([]string{"wen"}, "文", 2, -8.2)
	dict.addWord([]string{"ti"}, "题", 3, -8.5)
	dict.addWord([]string{"ti"}, "体", 4, -8.7)
	dict.addWord([]string{"wen", "ti"}, "问题", 10, -6.9)
	dict.addWord([]string{"wen", "ti"}, "文体", 11, -8.5)
	dict.addWord([]string{"wen", "ti"}, "问提", 12, -13.9)
	// Many same-stem 3-char lookahead suffixes that used to flood Page 1:
	dict.addWord([]string{"wen", "ti", "shi"}, "问题是", 20, -7.3)
	dict.addWord([]string{"wen", "ti", "ma"}, "问题吗", 21, -9.8)
	dict.addWord([]string{"wen", "ti", "ba"}, "问题吧", 22, -10.0)
	dict.addWord([]string{"wen", "ti", "qing"}, "问题请", 23, -10.3)
	dict.addWord([]string{"wen", "ti", "le"}, "问题了", 24, -10.5)

	res := dec.Decode("wfti", "现在还有一个", tbl, dict, nil)
	if len(res.Candidates) < 6 {
		t.Fatalf("expected >= 6 candidates for wfti, got %+v", res.Candidates)
	}
	// All 3 exact dict matches must rank in top-3 ahead of lookahead prefix extensions.
	if res.Candidates[0].Text != "问题" || res.Candidates[1].Text != "文体" || res.Candidates[2].Text != "问提" {
		t.Fatalf("expected exact dict words 问题/文体/问提 in top-3, got %+v", res.Candidates[:4])
	}
	// Complete 2-syllable input must NOT emit unrequested 3-char lookahead words (问题是/问题吗/...).
	for _, c := range res.Candidates {
		if c.Length > 2 {
			t.Fatalf("complete 2-syllable input must not emit longer lookahead candidate %q: %+v", c.Text, res.Candidates)
		}
	}
	topN := 7
	if len(res.Candidates) < topN {
		topN = len(res.Candidates)
	}
	foundWen := false
	for i := 0; i < topN; i++ {
		if res.Candidates[i].Text == "问" || res.Candidates[i].Text == "文" {
			foundWen = true
		}
	}
	if !foundWen {
		t.Fatalf("expected 1st-syllable fallback (问/文) reachable in top-7, got %+v", res.Candidates[:topN])
	}

	// Partial 2nd-syllable input ("zot" = zuo + t*) must NOT emit 3/4/5-char UserDB lookahead phrases
	// like "昨天我" / "昨天今天" / "昨天那份" / "昨天我说过".
	dict.addWord([]string{"zuo", "tian"}, "昨天", 30, -6.9)
	dict.addWord([]string{"zuo", "tan"}, "座谈", 31, -8.2)
	user := newMockUserDict()
	user.entries["zuo tian wo"] = []UserEntry{{Text: "昨天我", SyllableKey: "zuo tian wo", Freq: 10, IsPhrase: true}}
	user.entries["zuo tian jin tian"] = []UserEntry{{Text: "昨天今天", SyllableKey: "zuo tian jin tian", Freq: 10, IsPhrase: true}}
	user.entries["zuo tian na fen"] = []UserEntry{{Text: "昨天那份", SyllableKey: "zuo tian na fen", Freq: 10, IsPhrase: true}}
	user.entries["zuo tian wo shuo guo"] = []UserEntry{{Text: "昨天我说过", SyllableKey: "zuo tian wo shuo guo", Freq: 10, IsPhrase: true}}

	resZot := dec.Decode("zot", "", tbl, dict, user)
	if len(resZot.Candidates) == 0 || resZot.Candidates[0].Text != "昨天" {
		t.Fatalf("expected 昨天 top-1 for zot, got %+v", resZot.Candidates)
	}
	for _, c := range resZot.Candidates {
		if c.Length > 2 {
			t.Fatalf("partial 2-syllable input zot must not emit >2-char phrase %q: %+v", c.Text, resZot.Candidates)
		}
	}
}

func BenchmarkDecodeSentence(b *testing.B) {
	s, _ := config.GetScheme("ziranma")
	tbl, _ := shuangpin.CompileScheme(s)
	dec := NewDecoder(config.DefaultConfig().Decoder)
	dict := newMockDict()
	dict.addWord([]string{"wo"}, "我", 1, -4.0)
	dict.addWord([]string{"xiang"}, "想", 2, -4.5)
	dict.addWord([]string{"shuang", "pin"}, "双拼", 3, -5.0)
	dict.addWord([]string{"shu", "ru", "fa"}, "输入法", 4, -5.8)
	dict.addBigram(1, 2, -1.5)
	dict.addBigram(2, 3, -1.8)
	dict.addBigram(3, 4, -1.6)
	user := newMockUserDict()

	_ = dec.Decode("woxdudpnuurufa", "我", tbl, dict, user)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = dec.Decode("woxdudpnuurufa", "我", tbl, dict, user)
	}
}
