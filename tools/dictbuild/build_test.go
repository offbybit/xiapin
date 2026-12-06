package main

import (
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"shuangpin/core"
	"shuangpin/core/dict"
)

func TestPyzySyllableEdgeCases(t *testing.T) {
	cases := []struct {
		s, y int
		want string
		ok   bool
	}{
		{0, 24, "a", true},
		{23, 51, "zhuang", true},
		{11, 0, "m", true},
		{12, 0, "ng", true},
		{7, 11, "hm", true},
		{10, 52, "lve", true},
		{12, 52, "nve", true},
		{8, 52, "jue", true},
		{14, 52, "que", true},
		{20, 52, "xue", true},
		{21, 52, "yue", true},
		{10, 56, "lv", true},
		{12, 56, "nv", true},
		{8, 56, "ju", true},
		{14, 56, "qu", true},
		{20, 56, "xu", true},
		{21, 56, "yu", true},
		{99, 24, "", false},
		{1, 99, "", false},
	}
	for _, tc := range cases {
		got, ok := PyzySyllable(tc.s, tc.y)
		if ok != tc.ok || got != tc.want {
			t.Errorf("PyzySyllable(%d, %d) = (%q, %v), want (%q, %v)", tc.s, tc.y, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFcitxCodeToSyllableNormalization(t *testing.T) {
	cases := []struct {
		code string
		want string
	}{
		{"AA", "zha"},
		{"dW", "bu"},
		{"i ", "a"},
		{"L ", "ou"},
		{"M ", "o"},
		{"N ", "ng"},
		{"O ", "n"},
		{"P ", "m"},
		{"Of", "nv"},
		{"Ob", "nve"},
		{"Og", "nve"},
		{"Qf", "lv"},
		{"Qb", "lve"},
		{"Qg", "lve"},
		{"CW", "yu"},
		{"Cb", "yue"},
		{"DW", "xu"},
		{"Db", "xue"},
		{"JW", "qu"},
		{"Jb", "que"},
		{"SW", "ju"},
		{"Sb", "jue"},
	}
	for _, tc := range cases {
		got, ok := FcitxCodeToSyllable(tc.code)
		if !ok || got != tc.want {
			t.Errorf("FcitxCodeToSyllable(%q) = (%q, %v), want (%q, true)", tc.code, got, ok, tc.want)
		}
	}
}

func TestHostPyBase412CodesIfPresent(t *testing.T) {
	if _, err := os.Stat(DefaultPyBasePath); err != nil {
		t.Skip("host pybase.mb not present")
	}
	pyfa, entries, err := ReadFcitxBase(DefaultPyBasePath)
	if err != nil {
		t.Fatalf("ReadFcitxBase failed: %v", err)
	}
	if len(pyfa) != 412 {
		t.Fatalf("expected 412 syllables in pybase.mb, got %d", len(pyfa))
	}
	if len(entries) < 15000 {
		t.Fatalf("expected >15000 chars in pybase.mb, got %d", len(entries))
	}
}

func createSyntheticPyzyDB(t *testing.T, path string, rows0 [][4]any, rows1 [][6]any) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE py_phrase_0 (phrase TEXT, freq INTEGER, s0 INTEGER, y0 INTEGER);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE py_phrase_1 (phrase TEXT, freq INTEGER, s0 INTEGER, y0 INTEGER, s1 INTEGER, y1 INTEGER);`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows0 {
		if _, err := db.Exec(`INSERT INTO py_phrase_0 VALUES (?, ?, ?, ?)`, r[0], r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range rows1 {
		if _, err := db.Exec(`INSERT INTO py_phrase_1 VALUES (?, ?, ?, ?, ?, ?)`, r[0], r[1], r[2], r[3], r[4], r[5]); err != nil {
			t.Fatal(err)
		}
	}
}

func createSyntheticFcitxMB(t *testing.T, basePath, phrasePath string) {
	t.Helper()
	// 2 syllables: 0="AA" (zha), 1="CE" (yao)
	var b []byte
	b = binary.LittleEndian.AppendUint32(b, 2)
	// Block 0: AA -> 炸
	b = append(b, "AA"...)
	b = binary.LittleEndian.AppendUint32(b, 1)
	b = append(b, byte(len("炸")))
	b = append(b, "炸"...)
	b = binary.LittleEndian.AppendUint32(b, 27000)
	// Block 1: CE -> 药
	b = append(b, "CE"...)
	b = binary.LittleEndian.AppendUint32(b, 1)
	b = append(b, byte(len("药")))
	b = append(b, "药"...)
	b = binary.LittleEndian.AppendUint32(b, 26000)
	if err := os.WriteFile(basePath, b, 0o644); err != nil {
		t.Fatal(err)
	}

	// Phrase: pyfa_idx=0 ("炸"), map="CE" ("yao"), phrase="药" -> "炸药"
	var p []byte
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = append(p, byte(len("炸")))
	p = append(p, "炸"...)
	p = binary.LittleEndian.AppendUint32(p, 1)
	p = binary.LittleEndian.AppendUint32(p, 2)
	p = append(p, "CE"...)
	p = binary.LittleEndian.AppendUint32(p, uint32(len("药")))
	p = append(p, "药"...)
	p = binary.LittleEndian.AppendUint32(p, 18000)
	if err := os.WriteFile(phrasePath, p, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSyntheticBuildEndToEnd(t *testing.T) {
	dir := t.TempDir()
	androidPath := filepath.Join(dir, "android.db")
	openPath := filepath.Join(dir, "open.db")
	pybasePath := filepath.Join(dir, "pybase.mb")
	pyphrasePath := filepath.Join(dir, "pyphrase.mb")
	outPath := filepath.Join(dir, "out.dict")

	// s=4(d), y=29(e) -> "de"; s=4(d), y=34(i) -> "di"; s=17(sh), y=51(uang) -> "shuang"; s=13(p), y=40(in) -> "pin"
	createSyntheticPyzyDB(t, androidPath,
		[][4]any{
			{"的", 7680, 4, 29},
			{"的", 5420, 4, 34},
			{"地", 7589, 4, 34},
		},
		[][6]any{
			{"双拼", 5000, 17, 51, 13, 40},
		},
	)
	// open-phrase has 3 entries for "shuang pin", capped at 2
	createSyntheticPyzyDB(t, openPath,
		nil,
		[][6]any{
			{"双频", 4000, 17, 51, 13, 40},
			{"双品", 3000, 17, 51, 13, 40},
			{"双聘", 1000, 17, 51, 13, 40},
		},
	)
	createSyntheticFcitxMB(t, pybasePath, pyphrasePath)

	summary, err := Build(Options{
		OutPath:             outPath,
		AndroidDBPath:       androidPath,
		OpenPhraseDBPath:    openPath,
		PyBasePath:          pybasePath,
		PyPhrasePath:        pyphrasePath,
		IncludeOpenPhrase:   true,
		MaxOpenPhrasePerKey: 2,
	})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if summary.WordCount == 0 || summary.EntryCount == 0 {
		t.Fatalf("unexpected empty summary: %+v", summary)
	}

	d, err := dict.Open(outPath)
	if err != nil {
		t.Fatalf("dict.Open failed: %v", err)
	}
	defer d.Close()

	idShuang, ok1 := d.SyllableID("shuang")
	idPin, ok2 := d.SyllableID("pin")
	if !ok1 || !ok2 {
		t.Fatal("missing shuang/pin syllables")
	}
	got := d.LookupExact([]uint16{idShuang, idPin}, 10, nil)
	if len(got) != 3 { // 双拼 (android) + top 2 from open-phrase (双频, 双品)
		t.Fatalf("expected 3 entries (capped open-phrase), got %+v", got)
	}
	if got[0].Text != "双拼" {
		t.Fatalf("expected 双拼 first, got %+v", got)
	}

	// Polyphone: under "di", 地 must rank above 的
	idDi, _ := d.SyllableID("di")
	diGot := d.LookupExact([]uint16{idDi}, 10, nil)
	if len(diGot) != 2 || diGot[0].Text != "地" || diGot[1].Text != "的" {
		t.Fatalf("expected 地 > 的 under di, got %+v", diGot)
	}

	// Fcitx pyphrase.mb entry: 炸药 (zha yao)
	idZha, _ := d.SyllableID("zha")
	idYao, _ := d.SyllableID("yao")
	zyGot := d.LookupExact([]uint16{idZha, idYao}, 10, nil)
	if len(zyGot) != 1 || zyGot[0].Text != "炸药" {
		t.Fatalf("expected 炸药 from pyphrase.mb, got %+v", zyGot)
	}
}

func TestVerifyBuiltDictIfPresent(t *testing.T) {
	dictPath := filepath.Join("..", "..", "data", "shuangpin.dict")
	if _, err := os.Stat(dictPath); err != nil {
		t.Skip("data/shuangpin.dict not built yet")
	}
	d, err := dict.Open(dictPath)
	if err != nil {
		t.Fatalf("dict.Open(%s) failed: %v", dictPath, err)
	}
	defer d.Close()

	st := d.Stats()
	loadMs := float64(st.LoadTimeNs) / 1e6
	t.Logf("Loaded %s: bytes=%d (%.2f MiB), syllables=%d, words=%d, postings=%d, bigrams=%d, load=%.3f ms",
		dictPath, st.FileBytes, float64(st.FileBytes)/(1024*1024),
		st.SyllableCount, st.WordCount, st.EntryCount, st.BigramCount, loadMs)

	if loadMs >= 50.0 {
		t.Fatalf("cold-start load time %.3f ms exceeded 50 ms budget", loadMs)
	}

	// Verify common words, phrases, polyphones, and prefix lookups.
	checkExact := func(sylls []string, wantContains string) {
		t.Helper()
		ids := make([]uint16, len(sylls))
		for i, s := range sylls {
			id, ok := d.SyllableID(s)
			if !ok {
				t.Fatalf("missing syllable %q", s)
			}
			ids[i] = id
		}
		res := d.LookupExact(ids, 10, nil)
		if len(res) == 0 {
			t.Fatalf("LookupExact(%v) returned 0 entries", sylls)
		}
		found := false
		for _, e := range res {
			if e.Text == wantContains {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("LookupExact(%v) = %+v, expected %q in top 10", sylls, res, wantContains)
		}
		t.Logf("  %v -> top3=%v", sylls, []string{res[0].Text, safeAt(res, 1), safeAt(res, 2)})
	}

	checkExact([]string{"shuang", "pin"}, "双拼")
	checkExact([]string{"shu", "ru", "fa"}, "输入法")
	checkExact([]string{"zhong", "guo"}, "中国")
	checkExact([]string{"bei", "jing"}, "北京")
	checkExact([]string{"de"}, "的")
	checkExact([]string{"di"}, "地")
	checkExact([]string{"nv"}, "女")
	checkExact([]string{"lv"}, "绿")
	checkExact([]string{"lve"}, "略")
	checkExact([]string{"nve"}, "虐")
	checkExact([]string{"ju"}, "据")
	checkExact([]string{"jue"}, "绝")
	checkExact([]string{"zhong", "hua", "ren", "min", "gong", "he", "guo"}, "中华人民共和国")

	// Assert common single chars rank #1 (not eclipsed by rare chars)
	idNv, _ := d.SyllableID("nv")
	if res := d.LookupExact([]uint16{idNv}, 3, nil); len(res) == 0 || res[0].Text != "女" {
		t.Fatalf("expected 女 #1 for nv, got %+v", res)
	}
	idNve, _ := d.SyllableID("nve")
	if res := d.LookupExact([]uint16{idNve}, 3, nil); len(res) == 0 || res[0].Text != "虐" {
		t.Fatalf("expected 虐 #1 for nve, got %+v", res)
	}
	idDi, _ := d.SyllableID("di")
	if res := d.LookupExact([]uint16{idDi}, 5, nil); len(res) < 2 || res[0].Text != "地" || res[1].Text == "的" {
		t.Fatalf("expected 地 #1 and 的 not #2 for di, got %+v", res)
	}

	// Prefix lookup: shuang + "p"
	idShuang, _ := d.SyllableID("shuang")
	prefRes := d.LookupPrefix([]uint16{idShuang}, "p", 10, nil)
	if len(prefRes) == 0 {
		t.Fatalf("LookupPrefix(shuang, p) returned 0 entries")
	}
	t.Logf("  prefix [shuang]+p -> top3=%v", []string{prefRes[0].Text, safeAt(prefRes, 1), safeAt(prefRes, 2)})

	// WordID & Bigram lookups
	widWo, ok1 := d.LookupWordID("我")
	widJuede, ok2 := d.LookupWordID("觉得")
	if !ok1 || !ok2 {
		t.Fatalf("LookupWordID failed: 我=%v 觉得=%v", ok1, ok2)
	}
	if bg, ok := d.LookupBigram(widWo, widJuede); !ok {
		t.Fatalf("expected bigram (我 -> 觉得) present")
	} else {
		t.Logf("  bigram(我 -> 觉得) = %.4f", bg)
	}

	widZG, ok3 := d.LookupWordID("中国")
	widDe, ok4 := d.LookupWordID("的")
	if !ok3 || !ok4 {
		t.Fatalf("LookupWordID failed: 中国=%v 的=%v", ok3, ok4)
	}
	if bg, ok := d.LookupBigram(widZG, widDe); !ok {
		t.Fatalf("expected bigram (中国 -> 的) present")
	} else {
		t.Logf("  bigram(中国 -> 的) = %.4f", bg)
	}
}

func safeAt(res []core.DictEntry, i int) string {
	if i < len(res) {
		return res[i].Text
	}
	return ""
}
