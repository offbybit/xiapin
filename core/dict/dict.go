package dict

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"shuangpin/core"
)

var _ core.Dictionary = (*MmapDict)(nil)

type syllRange struct {
	lo uint16 // inclusive 1-based syllable ID; 0 means empty
	hi uint16 // inclusive 1-based syllable ID
}

// MmapDict is a zero-CGO read-only memory-mapped SHPBIND1 dictionary.
// All table slices point directly into mmapData and contain zero Go pointers,
// avoiding GC heap scanning and achieving <5ms cold start.
type MmapDict struct {
	file       *os.File
	mmapData   []byte
	hdr        header
	syllNames  []string          // 1-indexed: syllNames[id] for id in 1..SyllableCount
	syllMap    map[string]uint16 // normalized pinyin -> 1-based syllable ID
	alphaRange [26]syllRange     // precomputed [lo, hi] ID range per initial 'a'..'z' when sorted
	syllSorted bool
	pool       []byte
	wordMeta   []wordMeta
	dat        []datSlot
	postings   []postingEntry
	bigrams    []bigramEntry
	bigramOnce sync.Once
	bigramHas  []uint64          // 1 bit per wordID: whether prevWordID has any outgoing bigrams
	bigramSpan map[uint32]uint64 // prevWordID -> (uint64(start)<<32 | uint64(end)) in d.bigrams
	fileBytes  int64
	loadTimeNs int64
}

// Open memory-maps a SHPBIND1 binary dictionary read-only.
func Open(path string) (*MmapDict, error) {
	start := time.Now()

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	size := fi.Size()
	if size < HeaderSize {
		_ = f.Close()
		return nil, ErrCorruptFile
	}

	data, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("dict: mmap %s: %w", path, err)
	}

	hdr, err := decodeHeader(data)
	if err != nil {
		_ = syscall.Munmap(data)
		_ = f.Close()
		return nil, err
	}

	if err := validateLayout(hdr, uint64(size)); err != nil {
		_ = syscall.Munmap(data)
		_ = f.Close()
		return nil, err
	}

	d := &MmapDict{
		file:      f,
		mmapData:  data,
		hdr:       hdr,
		fileBytes: size,
	}

	// Bind zero-pointer slices onto mmapData.
	if hdr.StringPoolBytes > 0 {
		d.pool = data[hdr.OffStringPool : hdr.OffStringPool+hdr.StringPoolBytes]
	}
	if hdr.WordCount > 0 {
		d.wordMeta = unsafe.Slice((*wordMeta)(unsafe.Pointer(&data[hdr.OffWordMeta])), hdr.WordCount)
	}
	if hdr.TrieNodeCount > 0 {
		d.dat = unsafe.Slice((*datSlot)(unsafe.Pointer(&data[hdr.OffDAT])), hdr.TrieNodeCount)
	}
	if hdr.PostingCount > 0 {
		d.postings = unsafe.Slice((*postingEntry)(unsafe.Pointer(&data[hdr.OffPostings])), hdr.PostingCount)
	}
	if hdr.BigramCount > 0 {
		d.bigrams = unsafe.Slice((*bigramEntry)(unsafe.Pointer(&data[hdr.OffBigrams])), hdr.BigramCount)
	}

	// Build 1-indexed syllable table and O(1) lookup structures (~412 entries).
	if hdr.SyllableCount > 65535 {
		_ = syscall.Munmap(data)
		_ = f.Close()
		return nil, ErrCorruptFile
	}
	d.syllNames = make([]string, int(hdr.SyllableCount)+1)
	d.syllMap = make(map[string]uint16, hdr.SyllableCount)
	if hdr.SyllableCount > 0 {
		slots := unsafe.Slice((*syllableSlot)(unsafe.Pointer(&data[hdr.OffSyllables])), hdr.SyllableCount)
		d.syllSorted = true
		prev := ""
		for i := range slots {
			id := uint16(i + 1)
			n := int(slots[i][7])
			if n == 0 || n > 7 {
				// Fallback to null-terminated length scan.
				n = 0
				for n < 7 && slots[i][n] != 0 {
					n++
				}
			}
			var name string
			if n > 0 {
				raw := &data[hdr.OffSyllables+uint64(i)*8]
				name = unsafe.String(raw, n)
			}
			d.syllNames[id] = name
			if name != "" {
				d.syllMap[name] = id
				if prev != "" && name < prev {
					d.syllSorted = false
				}
				prev = name
			}
		}
		if d.syllSorted {
			for i := uint32(1); i <= hdr.SyllableCount; i++ {
				name := d.syllNames[i]
				if len(name) == 0 {
					continue
				}
				c := name[0]
				if c >= 'a' && c <= 'z' {
					idx := c - 'a'
					if d.alphaRange[idx].lo == 0 {
						d.alphaRange[idx].lo = uint16(i)
					}
					d.alphaRange[idx].hi = uint16(i)
				}
			}
		}
	}

	d.loadTimeNs = time.Since(start).Nanoseconds()
	return d, nil
}

func validateLayout(h header, fileSize uint64) error {
	checkSection := func(off, bytes uint64, alignReq uint64) error {
		if bytes == 0 {
			return nil
		}
		if off < HeaderSize || off > fileSize || bytes > fileSize-off {
			return ErrCorruptFile
		}
		if alignReq > 1 && off%alignReq != 0 {
			return ErrCorruptFile
		}
		return nil
	}
	if err := checkSection(h.OffSyllables, uint64(h.SyllableCount)*8, 4); err != nil {
		return err
	}
	if h.SyllableCount > 65535 {
		return ErrCorruptFile
	}
	if err := checkSection(h.OffStringPool, h.StringPoolBytes, 1); err != nil {
		return err
	}
	if err := checkSection(h.OffWordMeta, uint64(h.WordCount)*12, 4); err != nil {
		return err
	}
	if err := checkSection(h.OffDAT, uint64(h.TrieNodeCount)*16, 4); err != nil {
		return err
	}
	if err := checkSection(h.OffPostings, uint64(h.PostingCount)*12, 4); err != nil {
		return err
	}
	if err := checkSection(h.OffBigrams, uint64(h.BigramCount)*12, 4); err != nil {
		return err
	}
	return nil
}

func (d *MmapDict) wordText(wordID uint32) string {
	if int(wordID) >= len(d.wordMeta) {
		return ""
	}
	m := d.wordMeta[wordID]
	if m.TextLen == 0 {
		return ""
	}
	end := uint64(m.TextOff) + uint64(m.TextLen)
	if end > uint64(len(d.pool)) {
		return ""
	}
	return unsafe.String(&d.pool[m.TextOff], int(m.TextLen))
}

// SyllableID returns the 1-based syllable ID for a canonical or unnormalized pinyin syllable.
func (d *MmapDict) SyllableID(pinyin string) (uint16, bool) {
	if id, ok := d.syllMap[pinyin]; ok {
		return id, true
	}
	norm := NormalizeSyllable(pinyin)
	if norm == "" {
		return 0, false
	}
	id, ok := d.syllMap[norm]
	return id, ok
}

// SyllableName returns the canonical pinyin string for a 1-based syllable ID.
func (d *MmapDict) SyllableName(id uint16) string {
	if int(id) >= len(d.syllNames) {
		return ""
	}
	return d.syllNames[id]
}

// LookupExact appends up to limit matches for an exact syllable ID sequence into dst.
// Zero heap allocations when cap(dst) >= len(dst)+min(PostCount, limit).
func (d *MmapDict) LookupExact(syllables []uint16, limit int, dst []core.DictEntry) []core.DictEntry {
	if len(syllables) == 0 || len(d.dat) == 0 {
		return dst
	}
	cur := int32(0)
	datLen := int64(len(d.dat))
	for _, s := range syllables {
		if s == 0 {
			return dst
		}
		next := int64(d.dat[cur].Base) + int64(s)
		if next <= 0 || next >= datLen || d.dat[next].Check != cur {
			return dst
		}
		cur = int32(next)
	}
	slot := d.dat[cur]
	if slot.PostCount == 0 {
		return dst
	}
	start := uint64(slot.PostStart)
	end := start + uint64(slot.PostCount)
	if end > uint64(len(d.postings)) {
		return dst
	}
	count := int(slot.PostCount)
	if limit > 0 && count > limit {
		count = limit
	}
	for i := 0; i < count; i++ {
		p := d.postings[start+uint64(i)]
		dst = append(dst, core.DictEntry{
			Text:      d.wordText(p.WordID),
			WordID:    p.WordID,
			SyllCount: p.SyllCount,
			LogProb:   p.Score,
			Flags:     p.Flags,
		})
	}
	return dst
}

// LookupPrefix appends up to limit matches where the last syllable matches partialPrefix
// (or single-key initial) into dst, globally ranked descending by LogProb.
// Zero heap allocations when cap(dst) >= len(dst)+limit.
func (d *MmapDict) LookupPrefix(syllables []uint16, partialPrefix string, limit int, dst []core.DictEntry) []core.DictEntry {
	if len(d.dat) == 0 {
		return dst
	}
	for len(syllables) > 0 && syllables[len(syllables)-1] == 0 {
		syllables = syllables[:len(syllables)-1]
	}
	cur := int32(0)
	datLen := int64(len(d.dat))
	for _, s := range syllables {
		if s == 0 {
			return dst
		}
		next := int64(d.dat[cur].Base) + int64(s)
		if next <= 0 || next >= datLen || d.dat[next].Check != cur {
			return dst
		}
		cur = int32(next)
	}

	base := len(dst)
	var tr topKTracker
	if partialPrefix == "" {
		// Include exact node postings (if any) and 1-syllable extensions.
		dst = d.collectTopNode(cur, base, limit, &tr, dst)
		for s := 1; s < len(d.syllNames); s++ {
			next := int64(d.dat[cur].Base) + int64(s)
			if next <= 0 || next >= datLen || d.dat[next].Check != cur {
				continue
			}
			dst = d.collectTopNode(int32(next), base, limit, &tr, dst)
		}
		sortEntriesDesc(dst[base:])
		return dst
	}

	lo, hi := d.prefixSyllableRange(partialPrefix)
	if lo == 0 {
		return dst
	}

	for s := int(lo); s <= int(hi); s++ {
		if !d.syllSorted && !strings.HasPrefix(d.syllNames[s], partialPrefix) {
			continue
		}
		next := int64(d.dat[cur].Base) + int64(s)
		if next <= 0 || next >= datLen || d.dat[next].Check != cur {
			continue
		}
		dst = d.collectTopNode(int32(next), base, limit, &tr, dst)
	}

	sortEntriesDesc(dst[base:])
	return dst
}

func (d *MmapDict) prefixSyllableRange(prefix string) (uint16, uint16) {
	n := int(d.hdr.SyllableCount)
	if n == 0 || prefix == "" {
		return 0, 0
	}
	if !d.syllSorted {
		return 1, uint16(n)
	}
	if len(prefix) == 1 {
		c := prefix[0]
		if c >= 'a' && c <= 'z' {
			r := d.alphaRange[c-'a']
			return r.lo, r.hi
		}
	}
	// Binary search lower bound in d.syllNames[1..n].
	lo, hi := 1, n+1
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if d.syllNames[mid] < prefix {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	start := lo
	if start > n || !strings.HasPrefix(d.syllNames[start], prefix) {
		return 0, 0
	}
	// Binary search upper bound.
	lo, hi = start, n+1
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if strings.HasPrefix(d.syllNames[mid], prefix) {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return uint16(start), uint16(lo - 1)
}

type topKTracker struct {
	minIdx   int
	minScore float32
	minWord  uint32
	full     bool
}

func (t *topKTracker) recomputeMin(dst []core.DictEntry, base int) {
	minIdx := base
	minScore := dst[base].LogProb
	minWord := dst[base].WordID
	for k := base + 1; k < len(dst); k++ {
		if dst[k].LogProb < minScore || (dst[k].LogProb == minScore && dst[k].WordID > minWord) {
			minScore = dst[k].LogProb
			minWord = dst[k].WordID
			minIdx = k
		}
	}
	t.minIdx = minIdx
	t.minScore = minScore
	t.minWord = minWord
}

func (d *MmapDict) collectTopNode(node int32, base int, limit int, tr *topKTracker, dst []core.DictEntry) []core.DictEntry {
	slot := d.dat[node]
	if slot.PostCount == 0 {
		return dst
	}
	start := uint64(slot.PostStart)
	end := start + uint64(slot.PostCount)
	if end > uint64(len(d.postings)) {
		return dst
	}
	if limit <= 0 {
		for i := uint64(0); i < uint64(slot.PostCount); i++ {
			p := d.postings[start+i]
			dst = append(dst, core.DictEntry{
				Text:      d.wordText(p.WordID),
				WordID:    p.WordID,
				SyllCount: p.SyllCount,
				LogProb:   p.Score,
				Flags:     p.Flags,
			})
		}
		return dst
	}

	// Fast O(1) rejection when heap is already full and the best posting of this node cannot beat minScore.
	if tr.full {
		p0 := d.postings[start]
		if p0.Score < tr.minScore || (p0.Score == tr.minScore && p0.WordID >= tr.minWord) {
			return dst
		}
	}

	maxItems := int(slot.PostCount)
	if maxItems > limit {
		maxItems = limit
	}
	for i := 0; i < maxItems; i++ {
		p := d.postings[start+uint64(i)]
		if !tr.full {
			dst = append(dst, core.DictEntry{
				Text:      d.wordText(p.WordID),
				WordID:    p.WordID,
				SyllCount: p.SyllCount,
				LogProb:   p.Score,
				Flags:     p.Flags,
			})
			if len(dst)-base >= limit {
				tr.full = true
				tr.recomputeMin(dst, base)
			}
			continue
		}
		if p.Score < tr.minScore || (p.Score == tr.minScore && p.WordID >= tr.minWord) {
			// Postings within a node are sorted descending, so no remaining item can beat minScore.
			break
		}
		dst[tr.minIdx] = core.DictEntry{
			Text:      d.wordText(p.WordID),
			WordID:    p.WordID,
			SyllCount: p.SyllCount,
			LogProb:   p.Score,
			Flags:     p.Flags,
		}
		tr.recomputeMin(dst, base)
	}
	return dst
}

func sortEntriesDesc(s []core.DictEntry) {
	if len(s) <= 1 {
		return
	}
	if len(s) <= 32 {
		for i := 1; i < len(s); i++ {
			x := s[i]
			j := i - 1
			for j >= 0 && entryBetter(x, s[j]) {
				s[j+1] = s[j]
				j--
			}
			s[j+1] = x
		}
		return
	}
	// In-place allocation-free heapsort.
	n := len(s)
	for i := n/2 - 1; i >= 0; i-- {
		siftDownWorst(s, i, n)
	}
	for i := n - 1; i > 0; i-- {
		s[0], s[i] = s[i], s[0]
		siftDownWorst(s, 0, i)
	}
}

func entryBetter(a, b core.DictEntry) bool {
	if a.LogProb != b.LogProb {
		return a.LogProb > b.LogProb
	}
	return a.WordID < b.WordID
}

// siftDownWorst builds a min-heap (by entryBetter, so root is the worst element)
// so popping into s[i] leaves s sorted descending by entryBetter.
func siftDownWorst(s []core.DictEntry, i, n int) {
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		worst := left
		right := left + 1
		if right < n && entryBetter(s[worst], s[right]) {
			worst = right
		}
		if !entryBetter(s[i], s[worst]) {
			break
		}
		s[i], s[worst] = s[worst], s[i]
		i = worst
	}
}

// LookupUnigram returns the unigram log-probability for wordID in O(1) with 0 allocations.
func (d *MmapDict) LookupUnigram(wordID uint32) (float32, bool) {
	if int(wordID) >= len(d.wordMeta) {
		return 0, false
	}
	return d.wordMeta[wordID].UnigramLogP, true
}

func (d *MmapDict) initBigramIndex() {
	n := len(d.bigrams)
	if n == 0 {
		return
	}
	maxPrev := d.bigrams[n-1].PrevWordID
	bitsLen := int(maxPrev>>6) + 1
	has := make([]uint64, bitsLen)
	// Count unique prevWordIDs to pre-size map cleanly without rehashing.
	uniquePrev := 0
	for i := 0; i < n; {
		prev := d.bigrams[i].PrevWordID
		uniquePrev++
		i++
		for i < n && d.bigrams[i].PrevWordID == prev {
			i++
		}
	}
	span := make(map[uint32]uint64, uniquePrev)
	for i := 0; i < n; {
		prev := d.bigrams[i].PrevWordID
		start := i
		i++
		for i < n && d.bigrams[i].PrevWordID == prev {
			i++
		}
		has[prev>>6] |= 1 << (prev & 63)
		span[prev] = (uint64(start) << 32) | uint64(i)
	}
	d.bigramHas = has
	d.bigramSpan = span
}

// LookupBigram returns the bigram log-probability for (prevWordID, wordID) with O(1) miss filtering
// and bounded per-prevWordID binary search, with 0 hot-path allocations.
func (d *MmapDict) LookupBigram(prevWordID, wordID uint32) (float32, bool) {
	n := len(d.bigrams)
	if n == 0 {
		return 0, false
	}
	d.bigramOnce.Do(d.initBigramIndex)
	idx := int(prevWordID >> 6)
	if idx >= len(d.bigramHas) || (d.bigramHas[idx]&(1<<(prevWordID&63))) == 0 {
		return 0, false
	}
	sp, ok := d.bigramSpan[prevWordID]
	if !ok {
		return 0, false
	}
	lo := int(sp >> 32)
	hi := int(uint32(sp))
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		nextID := d.bigrams[mid].NextWordID
		if nextID < wordID {
			lo = mid + 1
		} else if nextID > wordID {
			hi = mid
		} else {
			return d.bigrams[mid].LogProb, true
		}
	}
	return 0, false
}

// LookupWordID returns the wordID for text via zero-alloc O(log W) binary search over WordMeta.
func (d *MmapDict) LookupWordID(text string) (uint32, bool) {
	n := len(d.wordMeta)
	if n == 0 || text == "" {
		return 0, false
	}
	lo, hi := 0, n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		w := d.wordText(uint32(mid))
		if w < text {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < n && d.wordText(uint32(lo)) == text {
		return uint32(lo), true
	}
	return 0, false
}

// Stats returns dictionary metadata and load timing.
func (d *MmapDict) Stats() core.DictStats {
	return core.DictStats{
		SyllableCount: d.hdr.SyllableCount,
		WordCount:     d.hdr.WordCount,
		EntryCount:    d.hdr.PostingCount,
		BigramCount:   d.hdr.BigramCount,
		FileBytes:     d.fileBytes,
		LoadTimeNs:    d.loadTimeNs,
	}
}

// Close unmaps the dictionary memory and closes the backing file.
func (d *MmapDict) Close() error {
	var firstErr error
	if d.mmapData != nil {
		if err := syscall.Munmap(d.mmapData); err != nil && firstErr == nil {
			firstErr = err
		}
		d.mmapData = nil
		d.pool = nil
		d.wordMeta = nil
		d.dat = nil
		d.postings = nil
		d.bigrams = nil
	}
	if d.file != nil {
		if err := d.file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		d.file = nil
	}
	return firstErr
}
