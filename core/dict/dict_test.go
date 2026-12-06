package dict

import (
	"os"
	"path/filepath"
	"testing"

	"shuangpin/core"
)

func buildTestDict(t *testing.T) (string, *MmapDict) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.dict")

	input := BuildInput{
		Syllables: []string{
			"ai", "an", "bei", "de", "di", "jing", "lv", "lve", "nve", "pin", "ping", "shuang", "wo", "xiang", "zhong", "guo",
		},
		Words: []BuildWord{
			{Text: "我", UnigramLogP: -4.9},
			{Text: "想", UnigramLogP: -7.3},
			{Text: "双拼", UnigramLogP: -10.2},
			{Text: "北京", UnigramLogP: -8.5},
			{Text: "中国", UnigramLogP: -7.2},
			{Text: "的", UnigramLogP: -3.3},
			{Text: "地", UnigramLogP: -5.5},
			{Text: "第", UnigramLogP: -5.8},
			{Text: "品", UnigramLogP: -7.0},
			{Text: "拼", UnigramLogP: -7.4},
			{Text: "平", UnigramLogP: -6.5},
			{Text: "绿", UnigramLogP: -8.0},
			{Text: "略", UnigramLogP: -8.6},
			{Text: "虐", UnigramLogP: -9.8},
			{Text: "双频", UnigramLogP: -12.0},
		},
		Postings: []BuildPosting{
			{Syllables: []string{"wo"}, Text: "我", Score: -4.9},
			{Syllables: []string{"xiang"}, Text: "想", Score: -7.3},
			{Syllables: []string{"shuang", "pin"}, Text: "双拼", Score: -10.2},
			{Syllables: []string{"shuang", "pin"}, Text: "双频", Score: -12.0},
			{Syllables: []string{"shuang", "ping"}, Text: "双屏", Score: -11.0},
			{Syllables: []string{"bei", "jing"}, Text: "北京", Score: -8.5},
			{Syllables: []string{"zhong", "guo"}, Text: "中国", Score: -7.2},
			{Syllables: []string{"de"}, Text: "的", Score: -3.3},
			{Syllables: []string{"di"}, Text: "地", Score: -5.5},
			{Syllables: []string{"di"}, Text: "第", Score: -5.8},
			{Syllables: []string{"di"}, Text: "的", Score: -7.8},
			{Syllables: []string{"pin"}, Text: "品", Score: -7.0},
			{Syllables: []string{"pin"}, Text: "拼", Score: -7.4},
			{Syllables: []string{"ping"}, Text: "平", Score: -6.5},
			{Syllables: []string{"lv"}, Text: "绿", Score: -8.0},
			{Syllables: []string{"lue"}, Text: "略", Score: -8.6},
			{Syllables: []string{"nue"}, Text: "虐", Score: -9.8},
		},
		Bigrams: []BuildBigram{
			{PrevText: "我", NextText: "想", LogProb: -4.2},
			{PrevText: "中国", NextText: "北京", LogProb: -5.1},
			{PrevText: "的", NextText: "双拼", LogProb: -8.4},
		},
	}
	if err := BuildFile(path, input); err != nil {
		t.Fatalf("BuildFile failed: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	return path, d
}

func TestOpenInvalidAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(filepath.Join(dir, "missing.dict")); err == nil {
		t.Fatal("expected error for missing file")
	}

	shortPath := filepath.Join(dir, "short.dict")
	if err := os.WriteFile(shortPath, []byte("SHPBIND1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(shortPath); err == nil {
		t.Fatal("expected error for truncated file")
	}

	badMagic := make([]byte, HeaderSize)
	copy(badMagic, "NOTMAGIC")
	badPath := filepath.Join(dir, "badmagic.dict")
	if err := os.WriteFile(badPath, badMagic, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badPath); err != ErrInvalidMagic {
		t.Fatalf("expected ErrInvalidMagic, got %v", err)
	}
}

func TestDictionaryLookups(t *testing.T) {
	_, d := buildTestDict(t)
	defer d.Close()

	st := d.Stats()
	if st.SyllableCount == 0 || st.WordCount == 0 || st.EntryCount == 0 || st.BigramCount != 3 {
		t.Fatalf("unexpected stats: %+v", st)
	}

	// Syllable ID & Name
	idShuang, ok := d.SyllableID("shuang")
	if !ok || idShuang == 0 {
		t.Fatalf("missing syllable shuang")
	}
	if got := d.SyllableName(idShuang); got != "shuang" {
		t.Fatalf("SyllableName(%d) = %q, want shuang", idShuang, got)
	}
	if d.SyllableName(0) != "" || d.SyllableName(65000) != "" {
		t.Fatal("expected empty string for invalid syllable IDs")
	}
	// Normalization check: lue -> lve, nue -> nve
	idLve, ok := d.SyllableID("lue")
	if !ok || d.SyllableName(idLve) != "lve" {
		t.Fatalf("expected lue->lve normalization, got (%d, %v, %q)", idLve, ok, d.SyllableName(idLve))
	}

	idPin, ok := d.SyllableID("pin")
	if !ok {
		t.Fatal("missing syllable pin")
	}

	// Exact lookup sorted descending by Score
	var dst []core.DictEntry
	dst = d.LookupExact([]uint16{idShuang, idPin}, 10, dst[:0])
	if len(dst) != 2 || dst[0].Text != "双拼" || dst[1].Text != "双频" {
		t.Fatalf("LookupExact(shuang pin) = %+v", dst)
	}
	// Limit honored
	dst = d.LookupExact([]uint16{idShuang, idPin}, 1, dst[:0])
	if len(dst) != 1 || dst[0].Text != "双拼" {
		t.Fatalf("LookupExact limit=1 = %+v", dst)
	}

	// Polyphone ordering check: di -> 地, 第, 的
	idDi, _ := d.SyllableID("di")
	dst = d.LookupExact([]uint16{idDi}, 10, dst[:0])
	if len(dst) != 3 || dst[0].Text != "地" || dst[1].Text != "第" || dst[2].Text != "的" {
		t.Fatalf("LookupExact(di) = %+v", dst)
	}

	// Prefix lookup: shuang + "p" should include 双拼 (-10.2), 双屏 (-11.0), 双频 (-12.0)
	dst = d.LookupPrefix([]uint16{idShuang}, "p", 10, dst[:0])
	if len(dst) != 3 || dst[0].Text != "双拼" || dst[1].Text != "双屏" || dst[2].Text != "双频" {
		t.Fatalf("LookupPrefix(shuang, p) = %+v", dst)
	}
	// Prefix lookup with trailing wildcard 0 in syllables slice + limit=2
	dst = d.LookupPrefix([]uint16{idShuang, 0}, "p", 2, dst[:0])
	if len(dst) != 2 || dst[0].Text != "双拼" || dst[1].Text != "双屏" {
		t.Fatalf("LookupPrefix(shuang+0, p, limit=2) = %+v", dst)
	}
	// Single-key prefix at root: "" + "p" -> 平 (-6.5), 品 (-7.0), 拼 (-7.4)
	dst = d.LookupPrefix(nil, "p", 10, dst[:0])
	if len(dst) != 3 || dst[0].Text != "平" || dst[1].Text != "品" || dst[2].Text != "拼" {
		t.Fatalf("LookupPrefix(nil, p) = %+v", dst)
	}

	// WordID & Unigram & Bigram
	widWo, ok := d.LookupWordID("我")
	if !ok {
		t.Fatal("LookupWordID(我) failed")
	}
	widXiang, ok := d.LookupWordID("想")
	if !ok {
		t.Fatal("LookupWordID(想) failed")
	}
	if _, ok := d.LookupWordID("不存在词"); ok {
		t.Fatal("expected false for missing word")
	}
	if lp, ok := d.LookupUnigram(widWo); !ok || lp > -4.8 || lp < -5.0 {
		t.Fatalf("LookupUnigram(我) = (%v, %v)", lp, ok)
	}
	if _, ok := d.LookupUnigram(999999); ok {
		t.Fatal("expected false for out-of-range wordID")
	}
	if bg, ok := d.LookupBigram(widWo, widXiang); !ok || bg > -4.1 || bg < -4.3 {
		t.Fatalf("LookupBigram(我, 想) = (%v, %v)", bg, ok)
	}
	if _, ok := d.LookupBigram(widXiang, widWo); ok {
		t.Fatal("expected false for absent bigram")
	}
}

func TestZeroAllocHotPaths(t *testing.T) {
	_, d := buildTestDict(t)
	defer d.Close()

	idShuang, _ := d.SyllableID("shuang")
	idPin, _ := d.SyllableID("pin")
	widWo, _ := d.LookupWordID("我")
	widXiang, _ := d.LookupWordID("想")

	dst := make([]core.DictEntry, 0, 64)
	syllExact := []uint16{idShuang, idPin}
	syllPref := []uint16{idShuang}

	allocExact := testing.AllocsPerRun(100, func() {
		dst = d.LookupExact(syllExact, 10, dst[:0])
	})
	if allocExact != 0 {
		t.Fatalf("LookupExact allocs = %v, want 0", allocExact)
	}

	allocPref := testing.AllocsPerRun(100, func() {
		dst = d.LookupPrefix(syllPref, "p", 10, dst[:0])
	})
	if allocPref != 0 {
		t.Fatalf("LookupPrefix allocs = %v, want 0", allocPref)
	}

	allocUni := testing.AllocsPerRun(100, func() {
		_, _ = d.LookupUnigram(widWo)
	})
	if allocUni != 0 {
		t.Fatalf("LookupUnigram allocs = %v, want 0", allocUni)
	}

	allocBi := testing.AllocsPerRun(100, func() {
		_, _ = d.LookupBigram(widWo, widXiang)
	})
	if allocBi != 0 {
		t.Fatalf("LookupBigram allocs = %v, want 0", allocBi)
	}

	allocWID := testing.AllocsPerRun(100, func() {
		_, _ = d.LookupWordID("双拼")
	})
	if allocWID != 0 {
		t.Fatalf("LookupWordID allocs = %v, want 0", allocWID)
	}
}

func BenchmarkDictLookups(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "bench.dict")
	input := BuildInput{
		Syllables: []string{"shuang", "pin", "ping", "wo", "xiang"},
		Words: []BuildWord{
			{Text: "我", UnigramLogP: -4.9},
			{Text: "想", UnigramLogP: -7.3},
			{Text: "双拼", UnigramLogP: -10.2},
			{Text: "双屏", UnigramLogP: -11.0},
		},
		Postings: []BuildPosting{
			{Syllables: []string{"wo"}, Text: "我", Score: -4.9},
			{Syllables: []string{"xiang"}, Text: "想", Score: -7.3},
			{Syllables: []string{"shuang", "pin"}, Text: "双拼", Score: -10.2},
			{Syllables: []string{"shuang", "ping"}, Text: "双屏", Score: -11.0},
		},
		Bigrams: []BuildBigram{
			{PrevText: "我", NextText: "想", LogProb: -4.2},
		},
	}
	if err := BuildFile(path, input); err != nil {
		b.Fatal(err)
	}
	d, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer d.Close()

	idShuang, _ := d.SyllableID("shuang")
	idPin, _ := d.SyllableID("pin")
	widWo, _ := d.LookupWordID("我")
	widXiang, _ := d.LookupWordID("想")
	dst := make([]core.DictEntry, 0, 32)
	syllExact := []uint16{idShuang, idPin}
	syllPref := []uint16{idShuang}

	b.Run("LookupExact", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			dst = d.LookupExact(syllExact, 16, dst[:0])
		}
	})
	b.Run("LookupPrefix", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			dst = d.LookupPrefix(syllPref, "p", 16, dst[:0])
		}
	})
	b.Run("LookupBigram", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = d.LookupBigram(widWo, widXiang)
		}
	})
	b.Run("LookupWordID", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = d.LookupWordID("双拼")
		}
	})
}
