package main

import (
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"shuangpin/core/userdb"
)

func createFcitxUserMBFixture(t *testing.T, path string) {
	t.Helper()
	// Group 0: pyfa_idx=109 ("shuang"), hz="双", cnt=2
	//   entry 1: map="dP" ("pin")? Wait: check fcitxPYFA[109]=="shuang"!
	//   Wait: in fcitx: "p"=K, "in"=P -> "KP" is "pin"! "d"='b', "P"='in' -> "bin"!
	//   entry 2: map="KP" ("pin"), phrase="拼", idx=10, hit=15
	//   entry 3: map="KP" ("pin"), phrase="频", idx=11, hit=3
	var buf []byte
	buf = binary.LittleEndian.AppendUint32(buf, 109) // fcitxPYFA[109] == "shuang"
	buf = append(buf, byte(len("双")))
	buf = append(buf, "双"...)
	buf = binary.LittleEndian.AppendUint32(buf, 2)

	// Phrase 1: 双拼 hit=15
	buf = binary.LittleEndian.AppendUint32(buf, 2)
	buf = append(buf, "KP"...) // pin
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len("拼")))
	buf = append(buf, "拼"...)
	buf = binary.LittleEndian.AppendUint32(buf, 10)
	buf = binary.LittleEndian.AppendUint32(buf, 15)

	// Phrase 2: 双频 hit=3
	buf = binary.LittleEndian.AppendUint32(buf, 2)
	buf = append(buf, "KP"...) // pin
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len("频")))
	buf = append(buf, "频"...)
	buf = binary.LittleEndian.AppendUint32(buf, 11)
	buf = binary.LittleEndian.AppendUint32(buf, 3)

	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func createSunPinyinDictFixture(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE dict(
		id INTEGER PRIMARY KEY, len INTEGER,
		i0 INTEGER, i1 INTEGER, i2 INTEGER, i3 INTEGER, i4 INTEGER, i5 INTEGER,
		f0 INTEGER, f1 INTEGER, f2 INTEGER, f3 INTEGER, f4 INTEGER, f5 INTEGER,
		t0 INTEGER, t1 INTEGER, t2 INTEGER, t3 INTEGER, t4 INTEGER, t5 INTEGER,
		utf8str TEXT);`); err != nil {
		t.Fatal(err)
	}
	// sunInitials: sh=17, r=18, f=4; sunFinals: u=22, a=1 -> "shu ru fa" = "输入法"
	// Also test lv xing: l=8, v=31 -> "lv"; x=14, ing=21 -> "xing" -> "旅行"
	if _, err := db.Exec(`INSERT INTO dict(len,i0,f0,i1,f1,i2,f2,i3,f3,i4,f4,i5,f5,utf8str) VALUES
		(3, 17,22, 18,22, 4,1, 0,0, 0,0, 0,0, '输入法'),
		(2, 8,31, 14,21, 0,0, 0,0, 0,0, 0,0, '旅行')`); err != nil {
		t.Fatal(err)
	}
}

func createIBusUserDBFixture(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE py_phrase_1 (phrase TEXT, freq INTEGER, s0 INTEGER, y0 INTEGER, s1 INTEGER, y1 INTEGER);`); err != nil {
		t.Fatal(err)
	}
	// s=10(l), y=52(ve) -> lve; s=23(zh), y=29(e) -> zhe => "掠者"
	// s=1(b), y=30(ei) -> bei; s=8(j), y=41(ing) -> jing => "北京" freq=42
	if _, err := db.Exec(`INSERT INTO py_phrase_1 VALUES ('北京', 42, 1, 30, 8, 41), ('掠者', 7, 10, 52, 23, 29)`); err != nil {
		t.Fatal(err)
	}
}

func createRimeUserDBFixture(t *testing.T, path string) {
	t.Helper()
	content := `# Rime user dictionary
#@/db_name	luna_pinyin
#@/rime_version	1.8.5
zi ran ma 	自然码	c=28 d=12.4 t=1700000100
xiao he 	小鹤	c=19 d=9.2 t=1700000200
shan chu 	删除词	c=-3 d=0.1 t=1700000050
nv er 	女儿	c=5 d=3.1 t=1700000300
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateAllFormatsAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	fcitxPath := filepath.Join(dir, "pyusrphrase.mb")
	sunPath := filepath.Join(dir, "sun_userdict.db")
	ibusPath := filepath.Join(dir, "ibus_user.db")
	rimePath := filepath.Join(dir, "luna_pinyin.userdb.txt")

	createFcitxUserMBFixture(t, fcitxPath)
	createSunPinyinDictFixture(t, sunPath)
	createIBusUserDBFixture(t, ibusPath)
	createRimeUserDBFixture(t, rimePath)

	outDir := filepath.Join(dir, "userdb")

	// 1. Fcitx (auto-detect)
	rep, err := Migrate(Options{From: FormatAuto, Src: fcitxPath, Out: outDir})
	if err != nil {
		t.Fatalf("migrate fcitx failed: %v", err)
	}
	if rep.DetectedFormat != FormatFcitx || rep.UniqueEntries != 2 {
		t.Fatalf("unexpected fcitx report: %+v", rep)
	}

	// 2. SunPinyin (auto-detect)
	rep, err = Migrate(Options{From: FormatAuto, Src: sunPath, Out: outDir})
	if err != nil {
		t.Fatalf("migrate sunpinyin failed: %v", err)
	}
	if rep.DetectedFormat != FormatSunPinyin || rep.UniqueEntries != 2 {
		t.Fatalf("unexpected sunpinyin report: %+v", rep)
	}

	// 3. IBus (auto-detect)
	rep, err = Migrate(Options{From: FormatAuto, Src: ibusPath, Out: outDir})
	if err != nil {
		t.Fatalf("migrate ibus failed: %v", err)
	}
	if rep.DetectedFormat != FormatIBus || rep.UniqueEntries != 2 {
		t.Fatalf("unexpected ibus report: %+v", rep)
	}

	// 4. Rime (auto-detect)
	rep, err = Migrate(Options{From: FormatAuto, Src: rimePath, Out: outDir})
	if err != nil {
		t.Fatalf("migrate rime failed: %v", err)
	}
	// Note: "删除词" has c=-3 so skipped -> 3 active entries
	if rep.DetectedFormat != FormatRime || rep.UniqueEntries != 3 {
		t.Fatalf("unexpected rime report: %+v", rep)
	}

	// 5. Idempotency: re-run all 4 migrations into same outDir and verify counts & freqs unchanged!
	for _, src := range []string{fcitxPath, sunPath, ibusPath, rimePath} {
		if _, err := Migrate(Options{From: FormatAuto, Src: src, Out: outDir}); err != nil {
			t.Fatalf("repeat migrate %s failed: %v", src, err)
		}
	}

	store, err := userdb.Open(outDir)
	if err != nil {
		t.Fatalf("open userdb failed: %v", err)
	}
	defer store.Close()

	if st := store.Stats(); st.EntryCount != 9 {
		t.Fatalf("expected 9 total unique userdb entries after idempotent re-import, got %d", st.EntryCount)
	}

	// Verify exact losslessly preserved entries & frequencies.
	got := store.Lookup("shuang pin", 10, nil)
	if len(got) != 2 || got[0].Text != "双拼" || got[0].Freq != 15 || got[1].Text != "双频" || got[1].Freq != 3 {
		t.Fatalf("fcitx lookup mismatch: %+v", got)
	}
	got = store.Lookup("shu ru fa", 10, nil)
	if len(got) != 1 || got[0].Text != "输入法" {
		t.Fatalf("sunpinyin lookup mismatch: %+v", got)
	}
	got = store.Lookup("lv xing", 10, nil)
	if len(got) != 1 || got[0].Text != "旅行" {
		t.Fatalf("sunpinyin lv xing lookup mismatch: %+v", got)
	}
	got = store.Lookup("bei jing", 10, nil)
	if len(got) != 1 || got[0].Text != "北京" || got[0].Freq != 42 {
		t.Fatalf("ibus lookup mismatch: %+v", got)
	}
	got = store.Lookup("zi ran ma", 10, nil)
	if len(got) != 1 || got[0].Text != "自然码" || got[0].Freq != 28 || got[0].LastUsed != 1700000100 {
		t.Fatalf("rime lookup mismatch: %+v", got)
	}
	if got := store.Lookup("shan chu", 10, nil); len(got) != 0 {
		t.Fatalf("expected deleted rime entry c=-3 skipped, got %+v", got)
	}
}
