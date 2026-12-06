package userdb

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shuangpin/core"
)

var _ core.UserDict = (*Store)(nil)

const (
	snapFileName = "userdb.snap"
	snapTmpName  = "userdb.snap.tmp"
	walFileName  = "userdb.wal"

	snapMagic = "#SHPUSER1"
	walMagic  = "#WAL"

	autoCompactWALBytes = 1 << 20 // 1 MiB
)

var ErrClosed = errors.New("userdb: store is closed")

// Store is a pure-Go, thread-safe UserDict backed by an append-only UTF-8 WAL
// and atomic snapshot compaction.
type Store struct {
	mu         sync.RWMutex
	dir        string
	snapPath   string
	walPath    string
	walFile    *os.File
	walWriter  *bufio.Writer
	walBytes   int64
	walGen     uint64
	bySyll     map[string][]core.UserEntry
	sortedKeys []string
	keysDirty  bool
	deleted    map[string]int64 // syllKey + "\x00" + text -> deletion unix ts
	entryCount int
	closed     bool
}

// Open opens or initializes a UserDict store inside dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("userdb: mkdir %s: %w", dir, err)
	}

	s := &Store{
		dir:      dir,
		snapPath: filepath.Join(dir, snapFileName),
		walPath:  filepath.Join(dir, walFileName),
		bySyll:   make(map[string][]core.UserEntry),
		deleted:  make(map[string]int64),
		walGen:   1,
	}

	snapGen, err := s.loadSnapshot()
	if err != nil {
		return nil, err
	}
	if snapGen > 0 {
		s.walGen = snapGen
	}

	walStale, err := s.loadWAL(snapGen)
	if err != nil {
		return nil, err
	}

	s.rebuildSortedKeysLocked()

	// Open WAL for appending (resetting stale WAL or creating with generation header if empty/missing).
	if err := s.openWALForAppend(walStale); err != nil {
		return nil, err
	}

	return s, nil
}

func (s *Store) loadSnapshot() (uint64, error) {
	f, err := os.Open(s.snapPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("userdb: open snap: %w", err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var gen uint64
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, snapMagic) {
			parts := strings.Split(line, "\t")
			if len(parts) >= 2 {
				if g, err := strconv.ParseUint(parts[1], 10, 64); err == nil {
					gen = g
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if err := s.applyLineLocked(line); err != nil {
			return 0, fmt.Errorf("userdb: parse snap line: %w", err)
		}
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("userdb: read snap: %w", err)
	}
	s.sortAllBucketsLocked()
	return gen, nil
}

func (s *Store) loadWAL(snapGen uint64) (bool, error) {
	f, err := os.Open(s.walPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("userdb: open wal: %w", err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	s.walBytes = fi.Size()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var walFileGen uint64
	sawHeader := false
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, walMagic) {
			sawHeader = true
			parts := strings.Split(line, "\t")
			if len(parts) >= 2 {
				if g, err := strconv.ParseUint(parts[1], 10, 64); err == nil {
					walFileGen = g
				}
			}
			// If snapshot generation is strictly newer than this WAL, a crash occurred
			// after snapshot rename but before WAL truncation; ignore stale WAL entries.
			if snapGen > 0 && walFileGen < snapGen {
				return true, nil
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if !sawHeader && snapGen > 1 {
			// Legacy/headerless WAL older than compacted snapGen: ignore.
			return true, nil
		}
		// Tolerate a partially written trailing line after sudden power loss.
		_ = s.applyLineLocked(line)
	}
	if err := sc.Err(); err != nil {
		return false, fmt.Errorf("userdb: read wal: %w", err)
	}
	s.sortAllBucketsLocked()
	return false, nil
}

func (s *Store) openWALForAppend(stale bool) error {
	flags := os.O_CREATE | os.O_RDWR | os.O_APPEND
	if stale {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(s.walPath, flags, 0o644)
	if err != nil {
		return fmt.Errorf("userdb: open wal append: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	s.walBytes = fi.Size()

	if !stale && s.walBytes > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], s.walBytes-1); err != nil {
			_ = f.Close()
			return fmt.Errorf("userdb: read wal tail: %w", err)
		}
		if last[0] != '\n' {
			if _, err := f.Write([]byte{'\n'}); err != nil {
				_ = f.Close()
				return fmt.Errorf("userdb: terminate partial wal line: %w", err)
			}
			if err := f.Sync(); err != nil {
				_ = f.Close()
				return fmt.Errorf("userdb: sync partial wal newline: %w", err)
			}
			s.walBytes++
		}
	}

	s.walFile = f
	s.walWriter = bufio.NewWriterSize(f, 16*1024)
	if s.walBytes == 0 {
		hdr := fmt.Sprintf("%s\t%d\n", walMagic, s.walGen)
		if _, err := s.walWriter.WriteString(hdr); err != nil {
			_ = f.Close()
			return err
		}
		if err := s.walWriter.Flush(); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
		s.walBytes = int64(len(hdr))
	}
	return nil
}

func (s *Store) applyLineLocked(line string) error {
	fields := strings.Split(line, "\t")
	if len(fields) < 4 {
		return fmt.Errorf("malformed record %q", line)
	}
	op := fields[0]
	syllKey := normalizeSyllKey(unescapeField(fields[1]))
	text := unescapeField(fields[2])
	switch op {
	case "ADD":
		if len(fields) < 6 {
			return fmt.Errorf("malformed ADD %q", line)
		}
		delta, err := strconv.ParseUint(fields[3], 10, 32)
		if err != nil {
			return err
		}
		ts, err := strconv.ParseInt(fields[4], 10, 64)
		if err != nil {
			return err
		}
		isPhrase := fields[5] == "1" || fields[5] == "true"
		s.applyAddLocked(syllKey, text, uint32(delta), ts, isPhrase, false)
		return nil
	case "SET":
		if len(fields) < 6 {
			return fmt.Errorf("malformed SET %q", line)
		}
		freq, err := strconv.ParseUint(fields[3], 10, 32)
		if err != nil {
			return err
		}
		ts, err := strconv.ParseInt(fields[4], 10, 64)
		if err != nil {
			return err
		}
		isPhrase := fields[5] == "1" || fields[5] == "true"
		s.applyAddLocked(syllKey, text, uint32(freq), ts, isPhrase, true)
		return nil
	case "DEL":
		ts, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return err
		}
		s.applyDelLocked(syllKey, text, ts)
		return nil
	default:
		return fmt.Errorf("unknown op %q", op)
	}
}

func (s *Store) applyAddLocked(syllKey, text string, freq uint32, ts int64, isPhrase bool, setMax bool) {
	if syllKey == "" || text == "" {
		return
	}
	delete(s.deleted, tombstoneKey(syllKey, text))
	bucket := s.bySyll[syllKey]
	for i := range bucket {
		if bucket[i].Text == text {
			if setMax {
				if freq > bucket[i].Freq {
					bucket[i].Freq = freq
				}
			} else {
				bucket[i].Freq += freq
			}
			if ts > bucket[i].LastUsed {
				bucket[i].LastUsed = ts
			}
			if isPhrase {
				bucket[i].IsPhrase = true
			}
			s.bySyll[syllKey] = bucket
			return
		}
	}
	if _, exists := s.bySyll[syllKey]; !exists {
		s.keysDirty = true
	}
	s.bySyll[syllKey] = append(bucket, core.UserEntry{
		Text:        text,
		SyllableKey: syllKey,
		Freq:        freq,
		LastUsed:    ts,
		IsPhrase:    isPhrase || utf8.RuneCountInString(text) > 1,
	})
	s.entryCount++
}

func (s *Store) applyDelLocked(syllKey, text string, ts int64) {
	if text == "" {
		return
	}
	if syllKey != "" {
		s.deleted[tombstoneKey(syllKey, text)] = ts
		bucket := s.bySyll[syllKey]
		for i := range bucket {
			if bucket[i].Text == text {
				bucket = append(bucket[:i], bucket[i+1:]...)
				s.entryCount--
				if len(bucket) == 0 {
					delete(s.bySyll, syllKey)
					s.keysDirty = true
				} else {
					s.bySyll[syllKey] = bucket
				}
				break
			}
		}
		return
	}
	// Wildcard delete across all syllable keys when syllKey == "".
	s.deleted[tombstoneKey("", text)] = ts
	for k, bucket := range s.bySyll {
		for i := range bucket {
			if bucket[i].Text == text {
				s.deleted[tombstoneKey(k, text)] = ts
				bucket = append(bucket[:i], bucket[i+1:]...)
				s.entryCount--
				if len(bucket) == 0 {
					delete(s.bySyll, k)
					s.keysDirty = true
				} else {
					s.bySyll[k] = bucket
				}
				break
			}
		}
	}
}

func (s *Store) sortBucketLocked(syllKey string) {
	b := s.bySyll[syllKey]
	if len(b) > 1 {
		sortUserEntries(b)
	}
}

func (s *Store) sortAllBucketsLocked() {
	for _, b := range s.bySyll {
		if len(b) > 1 {
			sortUserEntries(b)
		}
	}
}

func (s *Store) rebuildSortedKeysLocked() {
	keys := make([]string, 0, len(s.bySyll))
	for k := range s.bySyll {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	s.sortedKeys = keys
	s.keysDirty = false
}

// Lookup appends up to limit user entries matching exact syllableKey into dst.
func (s *Store) Lookup(syllableKey string, limit int, dst []core.UserEntry) []core.UserEntry {
	key := normalizeSyllKey(syllableKey)
	if key == "" {
		return dst
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return dst
	}
	bucket := s.bySyll[key]
	if len(bucket) == 0 {
		return dst
	}
	n := len(bucket)
	if limit > 0 && n > limit {
		n = limit
	}
	return append(dst, bucket[:n]...)
}

// LookupPrefix appends up to limit user entries whose SyllableKey starts with prefixKey into dst.
func (s *Store) LookupPrefix(prefixKey string, limit int, dst []core.UserEntry) []core.UserEntry {
	pref := normalizeSyllKeyPrefix(prefixKey)
	if pref == "" {
		return dst
	}

	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return dst
	}
	if s.keysDirty {
		s.mu.RUnlock()
		s.mu.Lock()
		if !s.closed && s.keysDirty {
			s.rebuildSortedKeysLocked()
		}
		s.mu.Unlock()
		s.mu.RLock()
		if s.closed {
			s.mu.RUnlock()
			return dst
		}
	}
	defer s.mu.RUnlock()

	keys := s.sortedKeys
	idx := sort.SearchStrings(keys, pref)
	base := len(dst)
	for i := idx; i < len(keys); i++ {
		k := keys[i]
		if !strings.HasPrefix(k, pref) {
			break
		}
		bucket := s.bySyll[k]
		if limit <= 0 {
			dst = append(dst, bucket...)
			continue
		}
		maxPerBucket := len(bucket)
		if maxPerBucket > limit {
			maxPerBucket = limit
		}
		for j := 0; j < maxPerBucket; j++ {
			cand := bucket[j]
			if len(dst)-base < limit {
				dst = append(dst, cand)
				continue
			}
			minIdx := base
			for m := base + 1; m < len(dst); m++ {
				if userEntryBetter(dst[minIdx], dst[m]) {
					minIdx = m
				}
			}
			if !userEntryBetter(cand, dst[minIdx]) {
				break
			}
			dst[minIdx] = cand
		}
	}
	sortUserEntries(dst[base:])
	return dst
}

// RecordCommit records a user commit, boosting frequency and learning phrases.
func (s *Store) RecordCommit(text string, syllableKey string, isAutoPhrase bool) error {
	syllKey := normalizeSyllKey(syllableKey)
	if text == "" || syllKey == "" {
		return nil
	}
	ts := time.Now().Unix()
	isPhrase := isAutoPhrase || utf8.RuneCountInString(text) > 1

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}

	s.applyAddLocked(syllKey, text, 1, ts, isPhrase, false)
	s.sortBucketLocked(syllKey)
	if s.keysDirty {
		s.rebuildSortedKeysLocked()
	}

	flag := "0"
	if isPhrase {
		flag = "1"
	}
	line := fmt.Sprintf("ADD\t%s\t%s\t1\t%d\t%s\n", escapeField(syllKey), escapeField(text), ts, flag)
	return s.appendWALLocked(line)
}

// UpsertEntry inserts or updates an entry idempotently, preserving max(Freq) and max(LastUsed).
// Used by lossless migration tools.
func (s *Store) UpsertEntry(entry core.UserEntry) error {
	syllKey := normalizeSyllKey(entry.SyllableKey)
	if entry.Text == "" || syllKey == "" {
		return nil
	}
	freq := entry.Freq
	if freq == 0 {
		freq = 1
	}
	ts := entry.LastUsed
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	isPhrase := entry.IsPhrase || utf8.RuneCountInString(entry.Text) > 1

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}

	// Check if already identical or better (makes repeated migrations zero-op).
	if bucket, ok := s.bySyll[syllKey]; ok {
		for _, cur := range bucket {
			if cur.Text == entry.Text && cur.Freq >= freq && cur.LastUsed >= ts && (cur.IsPhrase || !isPhrase) {
				if _, del := s.deleted[tombstoneKey(syllKey, entry.Text)]; !del {
					return nil
				}
			}
		}
	}

	s.applyAddLocked(syllKey, entry.Text, freq, ts, isPhrase, true)
	s.sortBucketLocked(syllKey)
	if s.keysDirty {
		s.rebuildSortedKeysLocked()
	}

	flag := "0"
	if isPhrase {
		flag = "1"
	}
	line := fmt.Sprintf("SET\t%s\t%s\t%d\t%d\t%s\n", escapeField(syllKey), escapeField(entry.Text), freq, ts, flag)
	return s.appendWALLocked(line)
}

// DeleteWord removes a word/phrase from userdb and persists a tombstone so it stays deleted.
func (s *Store) DeleteWord(text string, syllableKey string) error {
	if text == "" {
		return nil
	}
	syllKey := normalizeSyllKey(syllableKey)
	ts := time.Now().Unix()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}

	s.applyDelLocked(syllKey, text, ts)
	if s.keysDirty {
		s.rebuildSortedKeysLocked()
	}

	line := fmt.Sprintf("DEL\t%s\t%s\t%d\n", escapeField(syllKey), escapeField(text), ts)
	return s.appendWALLocked(line)
}

// IsDeleted reports whether (text, syllableKey) has an active deletion tombstone.
func (s *Store) IsDeleted(text string, syllableKey string) bool {
	if text == "" {
		return false
	}
	s.mu.RLock()
	if len(s.deleted) == 0 {
		s.mu.RUnlock()
		return false
	}
	syllKey := normalizeSyllKey(syllableKey)
	if _, ok := s.deleted[tombstoneKey(syllKey, text)]; ok {
		s.mu.RUnlock()
		return true
	}
	if syllKey != "" {
		if _, ok := s.deleted[tombstoneKey("", text)]; ok {
			s.mu.RUnlock()
			return true
		}
	}
	s.mu.RUnlock()
	return false
}

func (s *Store) appendWALLocked(line string) error {
	if s.walWriter == nil {
		return ErrClosed
	}
	n, err := s.walWriter.WriteString(line)
	if err != nil {
		return err
	}
	s.walBytes += int64(n)
	if err := s.walWriter.Flush(); err != nil {
		return err
	}
	if s.walBytes >= autoCompactWALBytes {
		return s.compactLocked()
	}
	return nil
}

// Flush flushes and syncs the WAL to durable storage.
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.walWriter != nil {
		if err := s.walWriter.Flush(); err != nil {
			return err
		}
	}
	if s.walFile != nil {
		return s.walFile.Sync()
	}
	return nil
}

// Compact atomically writes userdb.snap and truncates userdb.wal.
func (s *Store) Compact() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return s.compactLocked()
}

func (s *Store) compactLocked() error {
	nextGen := s.walGen + 1
	tmpPath := filepath.Join(s.dir, snapTmpName)
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("userdb: create snap tmp: %w", err)
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	bw := bufio.NewWriterSize(f, 64*1024)
	if _, err := fmt.Fprintf(bw, "%s\t%d\n", snapMagic, nextGen); err != nil {
		cleanup()
		return err
	}

	if s.keysDirty {
		s.rebuildSortedKeysLocked()
	}
	for _, k := range s.sortedKeys {
		for _, e := range s.bySyll[k] {
			flag := "0"
			if e.IsPhrase {
				flag = "1"
			}
			if _, err := fmt.Fprintf(bw, "SET\t%s\t%s\t%d\t%d\t%s\n",
				escapeField(e.SyllableKey), escapeField(e.Text), e.Freq, e.LastUsed, flag); err != nil {
				cleanup()
				return err
			}
		}
	}

	// Persist tombstones deterministically.
	delKeys := make([]string, 0, len(s.deleted))
	for dk := range s.deleted {
		delKeys = append(delKeys, dk)
	}
	sort.Strings(delKeys)
	for _, dk := range delKeys {
		syllKey, text := splitTombstoneKey(dk)
		if _, err := fmt.Fprintf(bw, "DEL\t%s\t%s\t%d\n",
			escapeField(syllKey), escapeField(text), s.deleted[dk]); err != nil {
			cleanup()
			return err
		}
	}

	if err := bw.Flush(); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, s.snapPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	// Reset WAL cleanly under nextGen.
	if s.walWriter != nil {
		_ = s.walWriter.Flush()
	}
	if s.walFile != nil {
		_ = s.walFile.Close()
		s.walFile = nil
		s.walWriter = nil
	}
	s.walGen = nextGen
	wf, err := os.OpenFile(s.walPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("userdb: reset wal: %w", err)
	}
	s.walFile = wf
	s.walWriter = bufio.NewWriterSize(wf, 16*1024)
	hdr := fmt.Sprintf("%s\t%d\n", walMagic, s.walGen)
	if _, err := s.walWriter.WriteString(hdr); err != nil {
		return err
	}
	if err := s.walWriter.Flush(); err != nil {
		return err
	}
	if err := wf.Sync(); err != nil {
		return err
	}
	s.walBytes = int64(len(hdr))
	return nil
}

// Stats returns entry count and current WAL size in bytes.
func (s *Store) Stats() core.UserDictStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return core.UserDictStats{
		EntryCount: s.entryCount,
		WALBytes:   s.walBytes,
	}
}

// Close flushes pending writes and closes the underlying WAL file.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var firstErr error
	if s.walWriter != nil {
		if err := s.walWriter.Flush(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.walWriter = nil
	}
	if s.walFile != nil {
		if err := s.walFile.Sync(); err != nil && firstErr == nil {
			firstErr = err
		}
		if err := s.walFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.walFile = nil
	}
	return firstErr
}

func normalizeSyllKey(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "  ") && !strings.ContainsAny(s, "\t\n") {
		return strings.ToLower(s)
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func normalizeSyllKeyPrefix(s string) string {
	hadTrailingSpace := len(s) > 0 && s[len(s)-1] == ' '
	norm := normalizeSyllKey(s)
	if norm == "" {
		return ""
	}
	if hadTrailingSpace {
		return norm + " "
	}
	return norm
}

func tombstoneKey(syllKey, text string) string {
	return syllKey + "\x00" + text
}

func splitTombstoneKey(k string) (string, string) {
	idx := strings.IndexByte(k, 0)
	if idx < 0 {
		return "", k
	}
	return k[:idx], k[idx+1:]
}

func escapeField(s string) string {
	if !strings.ContainsAny(s, "\\\t\n\r") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func unescapeField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case 'r':
				b.WriteByte('\r')
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func userEntryBetter(a, b core.UserEntry) bool {
	if a.Freq != b.Freq {
		return a.Freq > b.Freq
	}
	if a.LastUsed != b.LastUsed {
		return a.LastUsed > b.LastUsed
	}
	return a.Text < b.Text
}

func sortUserEntries(s []core.UserEntry) {
	if len(s) <= 1 {
		return
	}
	for i := 1; i < len(s); i++ {
		x := s[i]
		j := i - 1
		for j >= 0 && userEntryBetter(x, s[j]) {
			s[j+1] = s[j]
			j--
		}
		s[j+1] = x
	}
}
