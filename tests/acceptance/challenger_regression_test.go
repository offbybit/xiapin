package acceptance_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
	_ "github.com/mattn/go-sqlite3"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/context"
	"shuangpin/core/decoder"
	"shuangpin/core/dict"
	"shuangpin/core/shuangpin"
	"shuangpin/core/userdb"
	"shuangpin/frontend/ibus"
)

// --- Area 1: Binary / Mmap Fuzz & Truncation Safety (core/dict) ---

func buildMinimalValidSHPBIND1(t *testing.T, wordCount, postingCount, datCount uint32) []byte {
	t.Helper()
	// Minimal SHPBIND1 layout with 1 syllable ("a"), optional wordMeta, dat, postings.
	const headerSize = 96
	syllCount := uint32(1)
	offSyll := uint64(headerSize)
	syllBytes := uint64(syllCount) * 8

	pool := []byte("啊")
	offPool := (offSyll + syllBytes + 7) &^ 7
	poolBytes := uint64(len(pool))

	offWordMeta := (offPool + poolBytes + 7) &^ 7
	wordMetaBytes := uint64(wordCount) * 12

	offDAT := (offWordMeta + wordMetaBytes + 7) &^ 7
	datBytes := uint64(datCount) * 16

	offPostings := (offDAT + datBytes + 7) &^ 7
	postingBytes := uint64(postingCount) * 12

	offBigrams := (offPostings + postingBytes + 7) &^ 7
	totalSize := offBigrams

	buf := make([]byte, totalSize)
	copy(buf[0:8], "SHPBIND1")
	binary.LittleEndian.PutUint32(buf[8:12], 1) // Version
	binary.LittleEndian.PutUint32(buf[16:20], syllCount)
	binary.LittleEndian.PutUint32(buf[20:24], wordCount)
	binary.LittleEndian.PutUint32(buf[24:28], datCount)
	binary.LittleEndian.PutUint32(buf[28:32], postingCount)
	binary.LittleEndian.PutUint32(buf[32:36], 0) // BigramCount
	binary.LittleEndian.PutUint64(buf[40:48], offSyll)
	binary.LittleEndian.PutUint64(buf[48:56], offPool)
	binary.LittleEndian.PutUint64(buf[56:64], poolBytes)
	binary.LittleEndian.PutUint64(buf[64:72], offDAT)
	binary.LittleEndian.PutUint64(buf[72:80], offPostings)
	binary.LittleEndian.PutUint64(buf[80:88], offWordMeta)
	binary.LittleEndian.PutUint64(buf[88:96], offBigrams)

	// Syllable 1: "a", len=1
	buf[offSyll] = 'a'
	buf[offSyll+7] = 1
	copy(buf[offPool:], pool)

	if wordCount > 0 {
		// WordMeta[0]: TextOff=0, TextLen=len("啊"), UnigramLogP=-2.0
		binary.LittleEndian.PutUint32(buf[offWordMeta:offWordMeta+4], 0)
		binary.LittleEndian.PutUint16(buf[offWordMeta+4:offWordMeta+6], uint16(len(pool)))
		binary.LittleEndian.PutUint32(buf[offWordMeta+8:offWordMeta+12], math.Float32bits(-2.0))
	}
	if datCount > 0 {
		// Root slot Check = -1, Base = 0
		binary.LittleEndian.PutUint32(buf[offDAT+4:offDAT+8], 0xFFFFFFFF)
	}
	return buf
}

func exerciseDictSafely(t *testing.T, d *dict.MmapDict) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("dict panicked on malformed data: %v", r)
		}
	}()
	_ = d.Stats()
	_, _ = d.SyllableID("a")
	_, _ = d.SyllableID("nonexistent")
	_ = d.SyllableName(0)
	_ = d.SyllableName(1)
	_ = d.SyllableName(65535)
	_ = d.LookupExact([]uint16{1}, 10, nil)
	_ = d.LookupExact([]uint16{1, 2, 3}, 10, nil)
	_ = d.LookupPrefix([]uint16{1}, "a", 10, nil)
	_ = d.LookupPrefix(nil, "a", 10, nil)
	_ = d.LookupPrefix(nil, "", 10, nil)
	_, _ = d.LookupUnigram(0)
	_, _ = d.LookupUnigram(999999)
	_, _ = d.LookupBigram(0, 0)
	_, _ = d.LookupBigram(1, 2)
	_, _ = d.LookupWordID("啊")
	_, _ = d.LookupWordID("")
}

func TestChallengerDictTruncationAndCorruptionSafety(t *testing.T) {
	tmp := t.TempDir()

	// 1. Non-existent path
	if _, err := dict.Open(filepath.Join(tmp, "does-not-exist.dict")); err == nil {
		t.Fatal("expected error for non-existent path")
	}

	// 2. Directory path
	if _, err := dict.Open(tmp); err == nil {
		t.Fatal("expected error when opening directory as dict")
	}

	// 3. Empty & truncated headers (0..95 bytes)
	for _, sz := range []int{0, 1, 7, 8, 12, 64, 95} {
		p := filepath.Join(tmp, "trunc.dict")
		data := make([]byte, sz)
		if sz >= 8 {
			copy(data[:8], "SHPBIND1")
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := dict.Open(p); err == nil {
			t.Fatalf("expected error for truncated %d-byte dict", sz)
		}
	}

	// 4. Bad magic & bad version
	badMagic := buildMinimalValidSHPBIND1(t, 0, 0, 0)
	copy(badMagic[:8], "BADMAGIC")
	pMagic := filepath.Join(tmp, "badmagic.dict")
	_ = os.WriteFile(pMagic, badMagic, 0o644)
	if _, err := dict.Open(pMagic); err == nil {
		t.Fatal("expected error for bad magic")
	}

	badVer := buildMinimalValidSHPBIND1(t, 0, 0, 0)
	binary.LittleEndian.PutUint32(badVer[8:12], 99)
	pVer := filepath.Join(tmp, "badver.dict")
	_ = os.WriteFile(pVer, badVer, 0o644)
	if _, err := dict.Open(pVer); err == nil {
		t.Fatal("expected error for bad version")
	}

	// 5. Zero WordCount / empty tables (valid 96-byte header)
	zeroHdr := make([]byte, 96)
	copy(zeroHdr[0:8], "SHPBIND1")
	binary.LittleEndian.PutUint32(zeroHdr[8:12], 1)
	pZero := filepath.Join(tmp, "zero.dict")
	_ = os.WriteFile(pZero, zeroHdr, 0o644)
	dZero, err := dict.Open(pZero)
	if err != nil {
		t.Fatalf("expected zero-count valid header to open cleanly, got: %v", err)
	}
	exerciseDictSafely(t, dZero)
	_ = dZero.Close()

	// 6. Out-of-range offsets & unaligned offsets
	for _, offField := range []int{40, 48, 64, 72, 80, 88} {
		corrupt := buildMinimalValidSHPBIND1(t, 1, 1, 2)
		binary.LittleEndian.PutUint64(corrupt[offField:offField+8], uint64(len(corrupt)+100))
		p := filepath.Join(tmp, "oob.dict")
		_ = os.WriteFile(p, corrupt, 0o644)
		if offField == 88 {
			// BigramCount=0 in minimal dict, so set BigramCount=1 to test OffBigrams OOB.
			binary.LittleEndian.PutUint32(corrupt[32:36], 1)
			_ = os.WriteFile(p, corrupt, 0o644)
		}
		if _, err := dict.Open(p); err == nil {
			t.Fatalf("expected error for OOB offset at header byte %d", offField)
		}
	}
	// Unaligned OffDAT
	unaligned := buildMinimalValidSHPBIND1(t, 1, 1, 2)
	offDAT := binary.LittleEndian.Uint64(unaligned[64:72])
	binary.LittleEndian.PutUint64(unaligned[64:72], offDAT+1)
	pUnalign := filepath.Join(tmp, "unalign.dict")
	_ = os.WriteFile(pUnalign, unaligned, 0o644)
	if _, err := dict.Open(pUnalign); err == nil {
		t.Fatal("expected error for unaligned OffDAT")
	}

	// 7. Invalid DAT Base/Check indices + WordMeta OOB TextOff
	badDAT := buildMinimalValidSHPBIND1(t, 1, 1, 2)
	offDAT = binary.LittleEndian.Uint64(badDAT[64:72])
	// slot 0: Base = math.MaxInt32
	binary.LittleEndian.PutUint32(badDAT[offDAT:offDAT+4], 0x7FFFFFFF)
	// slot 1: Check = 999999
	binary.LittleEndian.PutUint32(badDAT[offDAT+16+4:offDAT+16+8], 999999)
	offWM := binary.LittleEndian.Uint64(badDAT[80:88])
	binary.LittleEndian.PutUint32(badDAT[offWM:offWM+4], 0xFFFFFFFF) // TextOff OOB
	pBadDAT := filepath.Join(tmp, "baddat.dict")
	_ = os.WriteFile(pBadDAT, badDAT, 0o644)
	dBadDAT, err := dict.Open(pBadDAT)
	if err != nil {
		t.Fatalf("unexpected open error: %v", err)
	}
	exerciseDictSafely(t, dBadDAT)
	_ = dBadDAT.Close()

	// 8. Random fuzz mutations on valid minimal SHPBIND1
	rng := rand.New(rand.NewSource(42))
	base := buildMinimalValidSHPBIND1(t, 1, 1, 2)
	pFuzz := filepath.Join(tmp, "fuzz.dict")
	for iter := 0; iter < 100; iter++ {
		mut := append([]byte(nil), base...)
		nFlips := 1 + rng.Intn(6)
		for f := 0; f < nFlips; f++ {
			pos := rng.Intn(len(mut))
			mut[pos] = byte(rng.Intn(256))
		}
		if iter%5 == 0 && len(mut) > 10 {
			mut = mut[:rng.Intn(len(mut))]
		}
		_ = os.WriteFile(pFuzz, mut, 0o644)
		d, err := dict.Open(pFuzz)
		if err == nil {
			exerciseDictSafely(t, d)
			_ = d.Close()
		}
	}
}

func TestChallengerDictPostingStartOverflowPanic(t *testing.T) {
	// Regression check: DAT slot with PostStart + PostCount overflowing uint32
	// must NOT panic with slice bounds out of range.
	tmp := t.TempDir()
	buf := buildMinimalValidSHPBIND1(t, 1, 2, 2)
	offDAT := binary.LittleEndian.Uint64(buf[64:72])

	// Root slot 0: Base = 0, Check = -1, so syllable 1 moves to slot 1 (0 + 1 = 1).
	binary.LittleEndian.PutUint32(buf[offDAT:offDAT+4], 0)
	binary.LittleEndian.PutUint32(buf[offDAT+4:offDAT+8], 0xFFFFFFFF)

	// Slot 1: Check = 0, PostStart = 0xFFFFFFFF, PostCount = 2.
	// In buggy uint32 arithmetic: 0xFFFFFFFF + 2 == 1 <= len(postings) (2),
	// bypassing the bounds check and panicking on postings[0xFFFFFFFF]!
	slot1 := offDAT + 16
	binary.LittleEndian.PutUint32(buf[slot1:slot1+4], 0)              // Base
	binary.LittleEndian.PutUint32(buf[slot1+4:slot1+8], 0)            // Check = 0 (parent is root)
	binary.LittleEndian.PutUint32(buf[slot1+8:slot1+12], 0xFFFFFFFF)  // PostStart
	binary.LittleEndian.PutUint32(buf[slot1+12:slot1+16], 2)          // PostCount

	p := filepath.Join(tmp, "overflow_posting.dict")
	if err := os.WriteFile(p, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := dict.Open(p)
	if err != nil {
		t.Fatalf("dict.Open failed: %v", err)
	}
	defer d.Close()

	exerciseDictSafely(t, d)
}

// --- Area 2: UserDB Crash Recovery, Concurrency & Compaction (core/userdb) ---

func TestChallengerUserDBTruncatedTrailingWALLosesNextCommit(t *testing.T) {
	// Simulates a crash mid-write leaving a truncated trailing WAL line WITHOUT '\n'.
	// Subsequent RecordCommit must NOT get glued onto the truncated line!
	dir := t.TempDir()
	st, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCommit("你好", "ni hao", true); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	walPath := filepath.Join(dir, "userdb.wal")
	f, err := os.OpenFile(walPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	// Truncated line without trailing newline.
	if _, err := f.WriteString("ADD\tzhong wen\t中文\t1"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	st2, err := userdb.Open(dir)
	if err != nil {
		t.Fatalf("reopen after truncated WAL failed: %v", err)
	}
	got := st2.Lookup("ni hao", 10, nil)
	if len(got) != 1 || got[0].Text != "你好" {
		t.Fatalf("expected 你好 to survive truncated trailing WAL, got %+v", got)
	}
	if err := st2.RecordCommit("世界", "shi jie", true); err != nil {
		t.Fatal(err)
	}
	_ = st2.Close()

	st3, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	gotNew := st3.Lookup("shi jie", 10, nil)
	if len(gotNew) != 1 || gotNew[0].Text != "世界" {
		t.Fatalf("commit after truncated trailing WAL was lost! got=%+v", gotNew)
	}
}

func TestChallengerUserDBStaleWALAfterCompactLosesSubsequentCommits(t *testing.T) {
	// Simulates crash during Compact() right after snapshot rename (gen=2) before WAL truncation (gen=1).
	// On reopen, stale gen=1 WAL must be ignored AND replaced/truncated so future commits
	// are NOT appended under the stale #WAL\t1 header and dropped on next restart!
	dir := t.TempDir()
	st, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCommit("第一", "di yi", true); err != nil {
		t.Fatal(err)
	}
	if err := st.Compact(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// Overwrite userdb.wal with a stale generation-1 WAL (crash before WAL reset).
	walPath := filepath.Join(dir, "userdb.wal")
	staleWAL := "#WAL\t1\nADD\tstale key\t陈旧词\t99\t1700000000\t1\n"
	if err := os.WriteFile(walPath, []byte(staleWAL), 0o644); err != nil {
		t.Fatal(err)
	}

	st2, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.Lookup("stale key", 10, nil); len(got) != 0 {
		t.Fatalf("stale WAL entry should have been ignored, got %+v", got)
	}
	if err := st2.RecordCommit("新词", "xin ci", true); err != nil {
		t.Fatal(err)
	}
	_ = st2.Close()

	st3, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	gotNew := st3.Lookup("xin ci", 10, nil)
	if len(gotNew) != 1 || gotNew[0].Text != "新词" {
		t.Fatalf("commit after stale-WAL recovery was lost! got=%+v", gotNew)
	}
}

func TestChallengerUserDBConcurrencyAndSpecialChars(t *testing.T) {
	dir := t.TempDir()
	st, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Special characters in text & syllableKey
	specialText := "a\tb\nc\rd\\e\\n#comment"
	specialSyll := "  Ni \t Hao \n "
	if err := st.RecordCommit(specialText, specialSyll, true); err != nil {
		t.Fatal(err)
	}
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := st2.Lookup("ni hao", 10, nil)
	if len(got) != 1 || got[0].Text != specialText {
		t.Fatalf("special char round-trip failed: got=%+v want=%q", got, specialText)
	}
	if err := st2.Compact(); err != nil {
		t.Fatal(err)
	}
	_ = st2.Close()

	st3, err := userdb.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gotCompact := st3.Lookup("ni hao", 10, nil)
	if len(gotCompact) != 1 || gotCompact[0].Text != specialText {
		t.Fatalf("special char after Compact failed: got=%+v want=%q", gotCompact, specialText)
	}

	// Concurrent Lookup / LookupPrefix / RecordCommit / DeleteWord / Flush
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var buf []core.UserEntry
			for i := 0; i < 100; i++ {
				switch i % 5 {
				case 0:
					_ = st3.RecordCommit("并发词", "bing fa ci", true)
				case 1:
					buf = st3.Lookup("bing fa ci", 10, buf[:0])
				case 2:
					buf = st3.LookupPrefix("bing", 10, buf[:0])
				case 3:
					if i%10 == 3 {
						_ = st3.DeleteWord("并发词", "bing fa ci")
					}
				case 4:
					_ = st3.Flush()
					_ = st3.Stats()
				}
			}
		}(g)
	}
	wg.Wait()
	_ = st3.Close()
}

// --- Area 3: Parser & Decoder Edge Cases ---

func TestChallengerParserDecoderAndEngineEdgeCases(t *testing.T) {
	eng, _, _, _ := openTestEngine(t, nil)

	// 1. Long 44-char Shuangpin input
	longKeys := "womfuulujmveudpnudrffaxwuvrfgjuixkuihkyxuh" // 42 chars
	var lastAct core.Action
	for _, r := range longKeys {
		lastAct = eng.ProcessKey(core.KeyEvent{Keyval: uint32(r), Char: r})
	}
	if !lastAct.Handled || len(lastAct.Preedit.RawASCII) != len(longKeys) {
		t.Fatalf("long input raw len=%d want=%d", len(lastAct.Preedit.RawASCII), len(longKeys))
	}
	if len(lastAct.Candidates) == 0 || len(lastAct.Candidates) > 32 {
		t.Fatalf("unexpected candidate count for long input: %d", len(lastAct.Candidates))
	}
	_ = eng.Reset()

	// 2. Repeated apostrophes: idle vs composing + direct Decoder.Decode("''''")
	actIdleQuote := eng.ProcessKey(core.KeyEvent{Keyval: '\'', Char: '\''})
	if actIdleQuote.Type != core.ActionCommit || actIdleQuote.CommitText != "‘" {
		t.Fatalf("expected idle apostrophe to emit CN quote ‘, got %+v", actIdleQuote)
	}
	eng.ProcessKey(core.KeyEvent{Keyval: 'n', Char: 'n'})
	eng.ProcessKey(core.KeyEvent{Keyval: 'i', Char: 'i'})
	for i := 0; i < 4; i++ {
		act := eng.ProcessKey(core.KeyEvent{Keyval: '\'', Char: '\''})
		if act.Preedit.RawASCII != "ni'" {
			t.Fatalf("repeated apostrophe should collapse to single separator, got %q", act.Preedit.RawASCII)
		}
	}
	_ = eng.Reset()

	tbl, err := shuangpin.CompileScheme(config.DefaultConfig().Scheme)
	if err != nil {
		t.Fatal(err)
	}
	dec := decoder.NewDecoder(config.DefaultConfig().Decoder)
	resQuotes := dec.Decode("''''", "", tbl, nil, nil)
	if len(resQuotes.Candidates) != 0 || resQuotes.Display != "" {
		t.Fatalf("expected empty decode for \"''''\", got %+v", resQuotes)
	}

	// 3. Invalid / non-ASCII chars forwarded cleanly
	for _, ev := range []core.KeyEvent{
		{Keyval: 0x01004e2d, Char: '中'},
		{Keyval: 0, Char: 0},
		{Keyval: 0x01, Char: 0x01},
	} {
		act := eng.ProcessKey(ev)
		if act.Handled {
			t.Fatalf("expected non-ASCII/control event %+v to forward, got handled=true", ev)
		}
	}

	// 4. Switch across all 7 schemes mid-session + ';' disambiguation
	schemes := []string{"ziranma", "xiaohe", "ms", "ziguang", "abc", "zwzx", "pyjj"}
	for _, sc := range schemes {
		if err := eng.SetScheme(sc); err != nil {
			t.Fatalf("SetScheme(%q) failed: %v", sc, err)
		}
		if eng.State().SchemeName != sc {
			t.Fatalf("State().SchemeName=%q want=%q", eng.State().SchemeName, sc)
		}
	}
	// Test ';' in ms vs ziranma + mid-composition scheme switch from ms "b;" -> ziranma
	if err := eng.SetScheme("ms"); err != nil {
		t.Fatal(err)
	}
	eng.ProcessKey(core.KeyEvent{Keyval: 'b', Char: 'b'})
	actMS := eng.ProcessKey(core.KeyEvent{Keyval: ';', Char: ';'})
	if actMS.Preedit.RawASCII != "b;" || actMS.Preedit.Display != "bing" {
		t.Fatalf("ms 'b;' expected raw='b;' display='bing', got raw=%q display=%q", actMS.Preedit.RawASCII, actMS.Preedit.Display)
	}
	// Switch mid-composition to ziranma (where ';' is not a final) -> must not panic
	if err := eng.SetScheme("ziranma"); err != nil {
		t.Fatal(err)
	}
	actSwitched := eng.ProcessKey(core.KeyEvent{Keyval: ' ', Char: ' '})
	if actSwitched.Type != core.ActionCommit {
		t.Fatalf("expected commit after switching mid-composition, got %+v", actSwitched)
	}
	_ = eng.Reset()

	// Ziranma ';' must emit Chinese semicolon punctuation
	eng.ProcessKey(core.KeyEvent{Keyval: 'b', Char: 'b'})
	actZR := eng.ProcessKey(core.KeyEvent{Keyval: ';', Char: ';'})
	if actZR.Type != core.ActionCommit || !utf8.ValidString(actZR.CommitText) {
		t.Fatalf("ziranma 'b;' expected punctuation commit, got %+v", actZR)
	}
	_ = eng.Reset()

	// Ziguang ';' as final ("b;" -> bing)
	if err := eng.SetScheme("ziguang"); err != nil {
		t.Fatal(err)
	}
	eng.ProcessKey(core.KeyEvent{Keyval: 'b', Char: 'b'})
	actZG := eng.ProcessKey(core.KeyEvent{Keyval: ';', Char: ';'})
	if actZG.Preedit.RawASCII != "b;" || actZG.Preedit.Display != "bing" {
		t.Fatalf("ziguang 'b;' expected raw='b;' display='bing', got raw=%q display=%q", actZG.Preedit.RawASCII, actZG.Preedit.Display)
	}
	_ = eng.Reset()

	// 5. Shift_L press + other key + Shift_L release MUST NOT toggle mode
	if eng.State().Mode != core.ModeChinese {
		t.Fatalf("expected initial ModeChinese")
	}
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Name: "Shift_L", Modifiers: 0})
	eng.ProcessKey(core.KeyEvent{Keyval: 'A', Char: 'A', Modifiers: core.ModShift})
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Name: "Shift_L", Modifiers: core.ModShift | core.ModRelease, IsRelease: true})
	if eng.State().Mode != core.ModeChinese {
		t.Fatalf("Shift_L + A + Shift_L release must NOT toggle mode!")
	}
	// Shift_L press + Control_L press + Control_L release + Shift_L release MUST NOT toggle
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Name: "Shift_L"})
	eng.ProcessKey(core.KeyEvent{Keyval: 0xFFE3, Name: "Control_L", Modifiers: core.ModShift})
	eng.ProcessKey(core.KeyEvent{Keyval: 0xFFE3, Name: "Control_L", Modifiers: core.ModShift | core.ModRelease, IsRelease: true})
	eng.ProcessKey(core.KeyEvent{Keyval: keysymShiftL, Name: "Shift_L", Modifiers: core.ModShift | core.ModRelease, IsRelease: true})
	if eng.State().Mode != core.ModeChinese {
		t.Fatalf("Shift_L + Control_L + Shift_L release must NOT toggle mode!")
	}

	// 6. SurroundingText invalid UTF-8 and OOB cursorPos (-1, 99999)
	tr := context.NewTracker(config.DefaultConfig().Context)
	badUTF8 := "\xff\xfe中文\x80"
	tr.SetSurroundingText(badUTF8, -1, 0)
	if p := tr.EffectivePrefix(); p != "" {
		t.Fatalf("expected empty prefix for cursorPos=-1, got %q", p)
	}
	tr.SetSurroundingText(badUTF8, 99999, 99999)
	_ = tr.EffectivePrefix()
	tr.AppendCommitted("字")
	tr.PopRune()

	eng.SetSurroundingText(badUTF8, -1, -1)
	eng.ProcessKey(core.KeyEvent{Keyval: 'u', Char: 'u'})
	eng.SetSurroundingText(badUTF8, 99999, 99999)
	eng.ProcessKey(core.KeyEvent{Keyval: 'd', Char: 'd'})
	_ = eng.Reset()

	// 7. NewEngine with Dict: nil, User: nil
	nilEng, err := core.NewEngine(config.DefaultConfig(), core.EngineDeps{})
	if err != nil {
		t.Fatalf("NewEngine(nil, nil) failed: %v", err)
	}
	nilEng.ProcessKey(core.KeyEvent{Keyval: 'u', Char: 'u'})
	nilEng.ProcessKey(core.KeyEvent{Keyval: 'd', Char: 'd'})
	_ = nilEng.PageDown()
	_ = nilEng.PageUp()
	_ = nilEng.CursorDown()
	_ = nilEng.CursorUp()
	_ = nilEng.DeleteSelectedUserWord(0)
	actCommit := nilEng.ProcessKey(core.KeyEvent{Keyval: ' ', Char: ' '})
	if actCommit.CommitText != "ud" {
		t.Fatalf("nilEng Space commit expected 'ud', got %q", actCommit.CommitText)
	}
	_ = nilEng.Close()
}

// --- Area 4: Migration & Coexistence Safety ---

func TestChallengerMigrateMalformedInputsUntouchedSources(t *testing.T) {
	root := repoRoot(t)
	srcDir := t.TempDir()

	// 1. Truncated/malformed pyusrphrase.mb
	badMB := filepath.Join(srcDir, "pyusrphrase.mb")
	mbPayload := make([]byte, 16)
	binary.LittleEndian.PutUint32(mbPayload[0:4], 0)          // pyfaIdx=0 ("zha")
	mbPayload[4] = 3                                          // hzLen=3
	copy(mbPayload[5:8], "扎")
	binary.LittleEndian.PutUint32(mbPayload[8:12], 5)         // cnt=5 (truncated before entries)
	binary.LittleEndian.PutUint32(mbPayload[12:16], 0xFFFFFF) // mapLen=0xFFFFFF
	if err := os.WriteFile(badMB, mbPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Malformed Rime userdb.txt (invalid UTF-8, partial tabs, negative commits)
	badRime := filepath.Join(srcDir, "malformed.userdb.txt")
	rimePayload := []byte("# Rime userdb\n\xff\xfe\t坏UTF8\tc=5\nbadline_no_tabs\nni hao\t你好\tc=badnum\n")
	if err := os.WriteFile(badRime, rimePayload, 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Truncated/corrupt SQLite userdb
	badSQLite := filepath.Join(srcDir, "corrupt_ibus.db")
	if err := os.WriteFile(badSQLite, []byte("SQLite format 3\x00corrupted_payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. SQLite DB with wrong/unexpected schema
	wrongSQLite := filepath.Join(srcDir, "wrong_schema.db")
	db, err := sql.Open("sqlite3", wrongSQLite)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`CREATE TABLE py_phrase_0 (wrong_col TEXT); INSERT INTO py_phrase_0 VALUES ('x');`)
	_ = db.Close()

	// Record SHA256 before running migrate
	sources := []struct {
		format string
		path   string
		wantOK bool
	}{
		{"fcitx", badMB, false},
		{"rime", badRime, true}, // Rime skips malformed lines cleanly
		{"ibus", badSQLite, false},
		{"ibus", wrongSQLite, false},
	}

	for _, s := range sources {
		beforeBytes, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		beforeSum := sha256.Sum256(beforeBytes)

		outDir := t.TempDir()
		cmd := exec.Command("go", "run", "./tools/migrate", "-from", s.format, "-src", s.path, "-out", outDir)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOPROXY=off")
		out, err := cmd.CombinedOutput()
		if bytes.Contains(out, []byte("panic:")) {
			t.Fatalf("migrate panicked on %s:\n%s", s.path, string(out))
		}
		if s.wantOK && err != nil {
			t.Fatalf("migrate failed unexpectedly on %s: %v\n%s", s.path, err, string(out))
		}
		if !s.wantOK && err == nil {
			t.Fatalf("expected migrate error on malformed %s, got success", s.path)
		}

		afterBytes, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatalf("source file %s was modified by migrate!", s.path)
		}
	}
}

// --- Area 5: IBus Wire & Standalone Lifecycle (frontend/ibus) ---

type dummyEmitter struct {
	signals []string
}

func (d *dummyEmitter) Emit(_ dbus.ObjectPath, name string, _ ...interface{}) error {
	d.signals = append(d.signals, name)
	return nil
}

func TestChallengerIBusWireAndLifecycleEdgeCases(t *testing.T) {
	// 1. UnwrapIBusText malformed variants -> error, zero panics
	var nilPtr *ibus.IBusText
	badVariants := []dbus.Variant{
		{}, // zero Variant
		dbus.MakeVariant("plain string"),
		dbus.MakeVariant(uint32(12345)),
		dbus.MakeVariant([]interface{}{}),
		dbus.MakeVariant([]interface{}{"IBusText", map[string]dbus.Variant{}}),
		dbus.MakeVariant([]interface{}{"WrongType", map[string]dbus.Variant{}, "hello"}),
		dbus.MakeVariant([]interface{}{"IBusText", map[string]dbus.Variant{}, 999}),
		dbus.MakeVariant(nilPtr),
		dbus.MakeVariant(ibus.IBusText{TypeName: "OtherType", Text: "x"}),
		dbus.MakeVariant(dbus.MakeVariant(ibus.IBusText{TypeName: "BadNested", Text: "x"})),
	}
	for i, v := range badVariants {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("UnwrapIBusText panicked on case %d: %v", i, r)
				}
			}()
			if s, err := ibus.UnwrapIBusText(v); err == nil {
				t.Fatalf("case %d: expected error, got string %q", i, s)
			}
		}()
	}

	// 2. EngineService lifecycle edge cases
	eng, err := core.NewEngine(config.DefaultConfig(), core.EngineDeps{})
	if err != nil {
		t.Fatal(err)
	}
	em := &dummyEmitter{}
	svc := ibus.NewEngineService("/org/freedesktop/IBus/Engine/99", em, eng, false, nil)

	if derr := svc.SetSurroundingText(dbus.MakeVariant("bad"), 0, 0); derr == nil {
		t.Fatal("expected D-Bus error for malformed SetSurroundingText variant")
	}
	if derr := svc.SetSurroundingText(ibus.NewIBusTextVariant("测试文本"), math.MaxUint32, math.MaxUint32); derr != nil {
		t.Fatalf("unexpected error on MaxUint32 cursorPos: %v", derr)
	}
	_ = svc.Enable()
	_ = svc.FocusIn()
	_, _ = svc.ProcessKeyEvent('u', 0, 0)
	_, _ = svc.ProcessKeyEvent('d', 0, 0)
	_ = svc.PageDown()
	_ = svc.PageUp()
	_ = svc.CursorDown()
	_ = svc.CursorUp()
	_ = svc.CandidateClicked(math.MaxUint32, 1, 0)
	if derr := svc.PropertyActivate("ShuangpinScheme:nonexistent", ibus.IBusPropStateChecked); derr == nil {
		t.Fatal("expected error for nonexistent scheme activation")
	}
	_ = svc.FocusOut()
	_ = svc.Reset()
	_ = svc.Disable()
	_ = svc.Destroy()
	_ = svc.Destroy() // idempotent double Destroy
}
