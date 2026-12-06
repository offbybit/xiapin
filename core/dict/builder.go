package dict

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"unsafe"
)

// BuildWord defines a unique word/phrase entry for SHPBIND1 compilation.
type BuildWord struct {
	Text        string
	UnigramLogP float32
	Flags       uint16
}

// BuildPosting defines a syllable-sequence -> word mapping for SHPBIND1 compilation.
type BuildPosting struct {
	Syllables []string
	Text      string
	Score     float32
	Flags     uint8
}

// BuildBigram defines a word-to-word transition log-probability.
type BuildBigram struct {
	PrevText string
	NextText string
	LogProb  float32
}

// BuildInput holds the full lexicon and LM tables to compile into SHPBIND1 format.
type BuildInput struct {
	Syllables []string
	Words     []BuildWord
	Postings  []BuildPosting
	Bigrams   []BuildBigram
}

type resolvedPosting struct {
	sylls     []uint16
	wordID    uint32
	score     float32
	syllCount uint8
	flags     uint8
}

type trieItem struct {
	sylls     []uint16
	postStart uint32
	postCount uint32
}

// BuildFile compiles input into the SHPBIND1 binary format and writes it atomically to outPath.
func BuildFile(outPath string, input BuildInput) error {
	// 1. Collect and sort canonical syllables (1-indexed 1..N).
	syllSet := make(map[string]struct{}, len(input.Syllables)+420)
	for _, s := range input.Syllables {
		ns := NormalizeSyllable(s)
		if ns != "" && len(ns) <= 7 {
			syllSet[ns] = struct{}{}
		}
	}
	for _, p := range input.Postings {
		for _, s := range p.Syllables {
			ns := NormalizeSyllable(s)
			if ns != "" && len(ns) <= 7 {
				syllSet[ns] = struct{}{}
			}
		}
	}
	syllNames := make([]string, 0, len(syllSet))
	for s := range syllSet {
		syllNames = append(syllNames, s)
	}
	sort.Strings(syllNames)
	syllIDMap := make(map[string]uint16, len(syllNames))
	for i, s := range syllNames {
		syllIDMap[s] = uint16(i + 1)
	}

	// 2. Collect, deduplicate, and sort unique words strictly by UTF-8 lexicographical order.
	wordMap := make(map[string]BuildWord, len(input.Words)+len(input.Postings)/2)
	for _, w := range input.Words {
		if w.Text == "" || len(w.Text) > 65535 {
			continue
		}
		if cur, ok := wordMap[w.Text]; ok {
			if w.UnigramLogP > cur.UnigramLogP {
				cur.UnigramLogP = w.UnigramLogP
			}
			cur.Flags |= w.Flags
			wordMap[w.Text] = cur
		} else {
			wordMap[w.Text] = w
		}
	}
	for _, p := range input.Postings {
		if p.Text == "" || len(p.Text) > 65535 {
			continue
		}
		if _, ok := wordMap[p.Text]; !ok {
			wordMap[p.Text] = BuildWord{
				Text:        p.Text,
				UnigramLogP: p.Score,
			}
		}
	}

	words := make([]BuildWord, 0, len(wordMap))
	for _, w := range wordMap {
		words = append(words, w)
	}
	sort.Slice(words, func(i, j int) bool {
		return words[i].Text < words[j].Text
	})

	wordIDMap := make(map[string]uint32, len(words))
	poolLen := uint64(0)
	for i, w := range words {
		wordIDMap[w.Text] = uint32(i)
		poolLen += uint64(len(w.Text))
	}

	pool := make([]byte, 0, poolLen)
	metas := make([]wordMeta, len(words))
	for i, w := range words {
		off := uint32(len(pool))
		pool = append(pool, w.Text...)
		metas[i] = wordMeta{
			TextOff:     off,
			TextLen:     uint16(len(w.Text)),
			Flags:       w.Flags,
			UnigramLogP: w.UnigramLogP,
		}
	}

	// 3. Resolve postings, sort, deduplicate, and group by syllable sequence.
	resPostings := make([]resolvedPosting, 0, len(input.Postings))
	for _, p := range input.Postings {
		if len(p.Syllables) == 0 || len(p.Syllables) > 255 {
			continue
		}
		wid, ok := wordIDMap[p.Text]
		if !ok {
			continue
		}
		sids := make([]uint16, 0, len(p.Syllables))
		valid := true
		for _, s := range p.Syllables {
			ns := NormalizeSyllable(s)
			sid, ok := syllIDMap[ns]
			if !ok {
				valid = false
				break
			}
			sids = append(sids, sid)
		}
		if !valid {
			continue
		}
		resPostings = append(resPostings, resolvedPosting{
			sylls:     sids,
			wordID:    wid,
			score:     p.Score,
			syllCount: uint8(len(sids)),
			flags:     p.Flags,
		})
	}

	sort.Slice(resPostings, func(i, j int) bool {
		if cmp := compareSylls(resPostings[i].sylls, resPostings[j].sylls); cmp != 0 {
			return cmp < 0
		}
		if resPostings[i].wordID != resPostings[j].wordID {
			return resPostings[i].wordID < resPostings[j].wordID
		}
		return resPostings[i].score > resPostings[j].score
	})

	// Deduplicate identical (sylls, wordID), keeping highest score.
	deduped := resPostings[:0]
	for _, rp := range resPostings {
		if len(deduped) > 0 {
			last := &deduped[len(deduped)-1]
			if last.wordID == rp.wordID && compareSylls(last.sylls, rp.sylls) == 0 {
				if rp.score > last.score {
					last.score = rp.score
				}
				last.flags |= rp.flags
				continue
			}
		}
		deduped = append(deduped, rp)
	}
	resPostings = deduped

	// Group into trieItems and sort postings within each node descending by Score.
	trieItems := make([]trieItem, 0, len(resPostings)/2+1)
	postings := make([]postingEntry, 0, len(resPostings))
	for i := 0; i < len(resPostings); {
		j := i + 1
		for j < len(resPostings) && compareSylls(resPostings[i].sylls, resPostings[j].sylls) == 0 {
			j++
		}
		group := resPostings[i:j]
		sort.Slice(group, func(a, b int) bool {
			if group[a].score != group[b].score {
				return group[a].score > group[b].score
			}
			return group[a].wordID < group[b].wordID
		})
		start := uint32(len(postings))
		for _, g := range group {
			postings = append(postings, postingEntry{
				WordID:    g.wordID,
				Score:     g.score,
				SyllCount: g.syllCount,
				Flags:     g.flags,
			})
		}
		trieItems = append(trieItems, trieItem{
			sylls:     group[0].sylls,
			postStart: start,
			postCount: uint32(len(group)),
		})
		i = j
	}

	// 4. Build Double-Array Trie over trieItems.
	dat := buildDAT(trieItems, len(syllNames))

	// 5. Resolve, sort, and deduplicate bigrams.
	bigrams := make([]bigramEntry, 0, len(input.Bigrams))
	for _, bg := range input.Bigrams {
		pwid, ok1 := wordIDMap[bg.PrevText]
		nwid, ok2 := wordIDMap[bg.NextText]
		if !ok1 || !ok2 {
			continue
		}
		bigrams = append(bigrams, bigramEntry{
			PrevWordID: pwid,
			NextWordID: nwid,
			LogProb:    bg.LogProb,
		})
	}
	sort.Slice(bigrams, func(i, j int) bool {
		if bigrams[i].PrevWordID != bigrams[j].PrevWordID {
			return bigrams[i].PrevWordID < bigrams[j].PrevWordID
		}
		if bigrams[i].NextWordID != bigrams[j].NextWordID {
			return bigrams[i].NextWordID < bigrams[j].NextWordID
		}
		return bigrams[i].LogProb > bigrams[j].LogProb
	})
	dedupBg := bigrams[:0]
	for _, bg := range bigrams {
		if len(dedupBg) > 0 {
			last := &dedupBg[len(dedupBg)-1]
			if last.PrevWordID == bg.PrevWordID && last.NextWordID == bg.NextWordID {
				if bg.LogProb > last.LogProb {
					last.LogProb = bg.LogProb
				}
				continue
			}
		}
		dedupBg = append(dedupBg, bg)
	}
	bigrams = dedupBg

	// 6. Compute 8-byte aligned section offsets and write atomically.
	var hdr header
	copy(hdr.Magic[:], Magic)
	hdr.Version = Version
	hdr.SyllableCount = uint32(len(syllNames))
	hdr.WordCount = uint32(len(words))
	hdr.TrieNodeCount = uint32(len(dat))
	hdr.PostingCount = uint32(len(postings))
	hdr.BigramCount = uint32(len(bigrams))
	hdr.StringPoolBytes = uint64(len(pool))

	curOff := uint64(HeaderSize)
	hdr.OffSyllables = curOff
	curOff = align8(curOff + uint64(len(syllNames))*8)

	hdr.OffStringPool = curOff
	curOff = align8(curOff + uint64(len(pool)))

	hdr.OffWordMeta = curOff
	curOff = align8(curOff + uint64(len(metas))*12)

	hdr.OffDAT = curOff
	curOff = align8(curOff + uint64(len(dat))*16)

	hdr.OffPostings = curOff
	curOff = align8(curOff + uint64(len(postings))*12)

	hdr.OffBigrams = curOff

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("dict: mkdir: %w", err)
	}
	tmpPath := outPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("dict: create %s: %w", tmpPath, err)
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	bw := bufio.NewWriterSize(f, 1<<20)
	var hdrBuf [HeaderSize]byte
	encodeHeader(hdrBuf[:], hdr)
	if _, err := bw.Write(hdrBuf[:]); err != nil {
		cleanup()
		return err
	}
	written := uint64(HeaderSize)

	writePad := func(target uint64) error {
		if target <= written {
			return nil
		}
		var zeros [8]byte
		pad := int(target - written)
		for pad > 0 {
			n := pad
			if n > len(zeros) {
				n = len(zeros)
			}
			if _, err := bw.Write(zeros[:n]); err != nil {
				return err
			}
			written += uint64(n)
			pad -= n
		}
		return nil
	}

	// Section 1: Syllables
	if err := writePad(hdr.OffSyllables); err != nil {
		cleanup()
		return err
	}
	for _, name := range syllNames {
		var slot syllableSlot
		copy(slot[:7], name)
		slot[7] = byte(len(name))
		if _, err := bw.Write(slot[:]); err != nil {
			cleanup()
			return err
		}
		written += 8
	}

	// Section 2: StringPool
	if err := writePad(hdr.OffStringPool); err != nil {
		cleanup()
		return err
	}
	if len(pool) > 0 {
		if _, err := bw.Write(pool); err != nil {
			cleanup()
			return err
		}
		written += uint64(len(pool))
	}

	// Section 3: WordMeta
	if err := writePad(hdr.OffWordMeta); err != nil {
		cleanup()
		return err
	}
	if len(metas) > 0 {
		raw := unsafe.Slice((*byte)(unsafe.Pointer(&metas[0])), len(metas)*12)
		if _, err := bw.Write(raw); err != nil {
			cleanup()
			return err
		}
		written += uint64(len(raw))
	}

	// Section 4: DAT
	if err := writePad(hdr.OffDAT); err != nil {
		cleanup()
		return err
	}
	if len(dat) > 0 {
		raw := unsafe.Slice((*byte)(unsafe.Pointer(&dat[0])), len(dat)*16)
		if _, err := bw.Write(raw); err != nil {
			cleanup()
			return err
		}
		written += uint64(len(raw))
	}

	// Section 5: Postings
	if err := writePad(hdr.OffPostings); err != nil {
		cleanup()
		return err
	}
	if len(postings) > 0 {
		raw := unsafe.Slice((*byte)(unsafe.Pointer(&postings[0])), len(postings)*12)
		if _, err := bw.Write(raw); err != nil {
			cleanup()
			return err
		}
		written += uint64(len(raw))
	}

	// Section 6: Bigrams
	if err := writePad(hdr.OffBigrams); err != nil {
		cleanup()
		return err
	}
	if len(bigrams) > 0 {
		raw := unsafe.Slice((*byte)(unsafe.Pointer(&bigrams[0])), len(bigrams)*12)
		if _, err := bw.Write(raw); err != nil {
			cleanup()
			return err
		}
		written += uint64(len(raw))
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
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func compareSylls(a, b []uint16) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

type datBuilder struct {
	slots        []datSlot
	used         []bool
	nextCheckPos int32
	leafBase     int32
}

func newDATBuilder(initCap int, syllCount int) *datBuilder {
	if initCap < 64 {
		initCap = 64
	}
	slots := make([]datSlot, initCap)
	for i := range slots {
		slots[i].Check = -1
	}
	used := make([]bool, initCap)
	used[0] = true
	return &datBuilder{
		slots:        slots,
		used:         used,
		nextCheckPos: 1,
		leafBase:     -int32(syllCount) - 1,
	}
}

func (b *datBuilder) ensure(need int32) {
	if int(need) < len(b.slots) {
		return
	}
	newCap := len(b.slots) * 2
	for newCap <= int(need) {
		newCap *= 2
	}
	oldLen := len(b.slots)
	extra := make([]datSlot, newCap-oldLen)
	for i := range extra {
		extra[i].Check = -1
	}
	b.slots = append(b.slots, extra...)
	extraUsed := make([]bool, newCap-oldLen)
	b.used = append(b.used, extraUsed...)
}

func buildDAT(items []trieItem, syllCount int) []datSlot {
	if len(items) == 0 {
		return []datSlot{{Base: -1, Check: -1}}
	}
	est := len(items)*2 + syllCount + 64
	b := newDATBuilder(est, syllCount)
	b.insert(items, 0, 0, 0, len(items))

	// Trim trailing unused slots while keeping Check == -1 invariant.
	lastUsed := 0
	for i := len(b.used) - 1; i >= 0; i-- {
		if b.used[i] {
			lastUsed = i
			break
		}
	}
	return b.slots[:lastUsed+1]
}

type childSpan struct {
	label uint16
	start int
	end   int
}

func (b *datBuilder) insert(items []trieItem, node int32, depth int, start int, end int) {
	if start < end && len(items[start].sylls) == depth {
		b.slots[node].PostStart = items[start].postStart
		b.slots[node].PostCount = items[start].postCount
		start++
	}
	if start >= end {
		b.slots[node].Base = b.leafBase
		return
	}

	var spans []childSpan
	for i := start; i < end; {
		lbl := items[i].sylls[depth]
		j := i + 1
		for j < end && items[j].sylls[depth] == lbl {
			j++
		}
		spans = append(spans, childSpan{label: lbl, start: i, end: j})
		i = j
	}

	firstLbl := spans[0].label
	lastLbl := spans[len(spans)-1].label
	spanRange := int32(lastLbl - firstLbl)

	pos := b.nextCheckPos
	if pos < 1 {
		pos = 1
	}
	// Advance past contiguous used slots.
	for int(pos) < len(b.used) && b.used[pos] {
		pos++
	}
	b.nextCheckPos = pos

	nonzero := int32(0)
	firstChecked := pos
	for {
		b.ensure(pos + spanRange)
		if b.used[pos] {
			nonzero++
			pos++
			continue
		}
		ok := true
		for k := 1; k < len(spans); k++ {
			off := pos + int32(spans[k].label-firstLbl)
			if b.used[off] {
				ok = false
				break
			}
		}
		if ok {
			break
		}
		pos++
	}

	// Classic darts heuristic: if density in scanned window exceeds 95%, advance nextCheckPos.
	if scanned := pos - firstChecked + 1; scanned > 16 && float64(nonzero)/float64(scanned) >= 0.95 {
		b.nextCheckPos = pos
	}

	base := pos - int32(firstLbl)
	b.slots[node].Base = base

	// Reserve all child slots before recursing.
	for _, sp := range spans {
		childSlot := base + int32(sp.label)
		b.used[childSlot] = true
		b.slots[childSlot].Check = node
	}

	for _, sp := range spans {
		childSlot := base + int32(sp.label)
		b.insert(items, childSlot, depth+1, sp.start, sp.end)
	}
}

// Keep unused import check happy if binary package is only used in format.go.
var _ = binary.LittleEndian
