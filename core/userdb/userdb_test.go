package userdb

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"shuangpin/core"
)

func TestUserDBRecordLookupAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	if err := s.RecordCommit("双频", "shuang pin", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCommit("双拼", "shuang pin", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCommit("双拼", "shuang pin", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCommit("双屏", "shuang ping", true); err != nil {
		t.Fatal(err)
	}

	var dst []core.UserEntry
	dst = s.Lookup("shuang pin", 10, dst[:0])
	if len(dst) != 2 || dst[0].Text != "双拼" || dst[0].Freq != 2 || dst[1].Text != "双频" || dst[1].Freq != 1 {
		t.Fatalf("Lookup(shuang pin) = %+v", dst)
	}
	if !dst[0].IsPhrase {
		t.Fatal("expected IsPhrase=true")
	}

	dst = s.LookupPrefix("shuang p", 10, dst[:0])
	if len(dst) != 3 || dst[0].Text != "双拼" {
		t.Fatalf("LookupPrefix(shuang p) = %+v", dst)
	}

	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen from WAL and verify exact state.
	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer s2.Close()

	dst = s2.Lookup("shuang pin", 10, dst[:0])
	if len(dst) != 2 || dst[0].Text != "双拼" || dst[0].Freq != 2 {
		t.Fatalf("after reopen Lookup = %+v", dst)
	}
	if st := s2.Stats(); st.EntryCount != 3 || st.WALBytes == 0 {
		t.Fatalf("unexpected stats after reopen: %+v", st)
	}
}

func TestUserDBDeleteTombstoneAndCompaction(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.RecordCommit("错误词", "cuo wu ci", true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWord("错误词", "cuo wu ci"); err != nil {
		t.Fatal(err)
	}
	// Deleting a system-only word (not in userdb) must also persist tombstone.
	if err := s.DeleteWord("系统词", "xi tong ci"); err != nil {
		t.Fatal(err)
	}

	var dst []core.UserEntry
	if got := s.Lookup("cuo wu ci", 10, dst[:0]); len(got) != 0 {
		t.Fatalf("expected deleted entry absent, got %+v", got)
	}
	if !s.IsDeleted("系统词", "xi tong ci") {
		t.Fatal("expected 系统词 tombstone active")
	}
	if !s.IsDeleted("错误词", "cuo wu ci") {
		t.Fatal("expected 错误词 tombstone active")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen from WAL before compaction and verify IsDeleted persists.
	sWAL, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen from WAL failed: %v", err)
	}
	if !sWAL.IsDeleted("错误词", "cuo wu ci") || !sWAL.IsDeleted("系统词", "xi tong ci") {
		t.Fatal("expected tombstones preserved across WAL reopen")
	}
	s = sWAL

	// Compact and verify WAL truncated + snapshot persists tombstones across restart.
	if err := s.Compact(); err != nil {
		t.Fatalf("Compact failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, snapFileName)); err != nil {
		t.Fatalf("snapshot file missing: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen after compact failed: %v", err)
	}
	if got := s2.Lookup("cuo wu ci", 10, dst[:0]); len(got) != 0 {
		t.Fatalf("expected deleted entry absent after compact+reopen, got %+v", got)
	}
	if !s2.IsDeleted("系统词", "xi tong ci") || !s2.IsDeleted("错误词", "cuo wu ci") {
		t.Fatal("expected tombstones preserved across compact+reopen")
	}

	// Re-committing revives the entry and clears tombstone.
	if err := s2.RecordCommit("错误词", "cuo wu ci", true); err != nil {
		t.Fatal(err)
	}
	if s2.IsDeleted("错误词", "cuo wu ci") {
		t.Fatal("expected tombstone cleared after explicit RecordCommit")
	}
	if got := s2.Lookup("cuo wu ci", 10, dst[:0]); len(got) != 1 || got[0].Freq != 1 {
		t.Fatalf("expected revived entry with freq 1, got %+v", got)
	}
	_ = s2.Close()
}

func TestUserDBCrashRecoveryStaleWAL(t *testing.T) {
	dir := t.TempDir()
	// Simulate crash after snap rename (gen=2) while WAL still contains stale gen=1 ADDs.
	snapContent := "#SHPUSER1\t2\nSET\tni hao\t你好\t5\t1700000000\t1\n"
	walContent := "#WAL\t1\nADD\tni hao\t你好\t5\t1700000000\t1\n"
	if err := os.WriteFile(filepath.Join(dir, snapFileName), []byte(snapContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, walFileName), []byte(walContent), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	got := s.Lookup("ni hao", 10, nil)
	if len(got) != 1 || got[0].Freq != 5 {
		t.Fatalf("expected freq=5 without double-counting stale WAL, got %+v", got)
	}
}

func TestUserDBConcurrencyAndZeroAllocLookup(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.UpsertEntry(core.UserEntry{
		Text:        "输入法",
		SyllableKey: "shu ru fa",
		Freq:        10,
		LastUsed:    1700000000,
		IsPhrase:    true,
	}); err != nil {
		t.Fatal(err)
	}

	dst := make([]core.UserEntry, 0, 16)
	allocs := testing.AllocsPerRun(100, func() {
		dst = s.Lookup("shu ru fa", 8, dst[:0])
	})
	if allocs != 0 {
		t.Fatalf("Lookup allocs = %v, want 0", allocs)
	}

	delAllocs := testing.AllocsPerRun(100, func() {
		if s.IsDeleted("输入法", "shu ru fa") {
			t.Fatal("unexpected deleted")
		}
	})
	if delAllocs != 0 {
		t.Fatalf("IsDeleted fast-path allocs = %v, want 0", delAllocs)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			buf := make([]core.UserEntry, 0, 16)
			for i := 0; i < 50; i++ {
				_ = s.RecordCommit("并发词", "bing fa ci", true)
				buf = s.Lookup("bing fa ci", 5, buf[:0])
				buf = s.LookupPrefix("bing ", 5, buf[:0])
			}
		}(g)
	}
	wg.Wait()
}
