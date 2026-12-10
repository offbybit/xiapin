package decoder

import (
	"math"
	"slices"
	"unicode/utf8"
	"unsafe"

	"shuangpin/config"
	"shuangpin/core/shuangpin"
)

const (
	defaultMaxCandidates = 32
	defaultBeamWidth     = 16
	defaultMaxWordLen    = 8
	maxSyllKeyCacheSize  = 4096
	dictFlagExtended     = uint8(1 << 0)
	dictFlagRareReading  = uint8(1 << 1)
)

type CandidateSource uint8

const (
	SourceDict CandidateSource = iota
	SourceUser
	SourceSentence
	SourcePrefix
)

type DictEntry struct {
	Text      string
	WordID    uint32
	SyllCount uint8
	LogProb   float32
	Flags     uint8
}

type UserEntry struct {
	Text        string
	SyllableKey string
	Freq        uint32
	LastUsed    int64
	IsPhrase    bool
}

type ScoreBreakdown struct {
	LMScore         float64
	WordFreqScore   float64
	UserFreqScore   float64
	BigramScore     float64
	LengthPenalty   float64
	ExactMatchBonus float64
	RerankScore     float64
	TotalScore      float64
}

type Candidate struct {
	Text        string
	SyllableKey string
	WordID      uint32
	Length      uint8
	Source      CandidateSource
	Score       float64
	Breakdown   ScoreBreakdown
}

type Segment struct {
	RawCode    [2]byte
	RawLen     uint8
	SyllableID uint16
	Syllable   string
	Start      int
	End        int
	IsPartial  bool
}

type DictSource interface {
	SyllableID(pinyin string) (uint16, bool)
	LookupExact(syllables []uint16, limit int, dst []DictEntry) []DictEntry
	LookupPrefix(syllables []uint16, partialPrefix string, limit int, dst []DictEntry) []DictEntry
	LookupUnigram(wordID uint32) (logProb float32, ok bool)
	LookupBigram(prevWordID, wordID uint32) (logProb float32, ok bool)
	LookupWordID(text string) (uint32, bool)
}

type UserSource interface {
	Lookup(syllableKey string, limit int, dst []UserEntry) []UserEntry
	LookupPrefix(prefixKey string, limit int, dst []UserEntry) []UserEntry
}

type latticeEdge struct {
	start              int
	end                int
	nextPos            int
	text               string
	wordID             uint32
	syllCount          uint8
	unigramLogP        float64
	lmDelta            float64
	userDelta          float64
	lenDelta           float64
	bonusDelta         float64
	baseDelta          float64
	backoffBigramDelta float64
	userFreq           uint32
	isPhrase           bool
	source             CandidateSource
	isPartial          bool
	isTrailingPartial  bool
	rareReading        bool
	syllKey            string
	sylls              [defaultMaxWordLen]string
	syllIDs            [defaultMaxWordLen]uint16
	numSylls           uint8
}

type beamNode struct {
	score       float64
	lmScore     float64
	wordFreq    float64
	bigramScore float64
	userScore   float64
	lenPenalty  float64
	exactBonus  float64
	lastWordID  uint32
	wordCount   uint8
	hasPartial  bool
	prevNodeIdx int32
	edgeIdx     int32
}

// CandidateMeta stores internal byte-span metadata parallel to []Candidate.
type CandidateMeta struct {
	RawEnd      int
	RareReading bool
}

// DecodeResult holds the decoded candidates, metadata, and winning syllable segmentation.
type DecodeResult struct {
	Candidates []Candidate
	Meta       []CandidateMeta
	Segments   []Segment
	Display    string
}

type syllCacheKey struct {
	count uint8
	ids   [defaultMaxWordLen]uint16
}

const (
	candFlagLookahead uint8 = 1 << 0
)

// Decoder performs zero/near-zero-allocation word-lattice construction and
// N-best beam search over a Shuangpin syllable DAG.
type Decoder struct {
	cfg config.DecoderConfig

	dagEdges       []shuangpin.DAGEdge
	edgeBuckets    [][]int32
	lattice        []latticeEdge
	latticeBuckets [][]int32

	dictBuf   []DictEntry
	userBuf   []UserEntry
	syllIDBuf [defaultMaxWordLen]uint16
	syllNmBuf [defaultMaxWordLen]string
	keyBuf    []byte

	beamBuckets    [][]int32
	beamWorstScore []float64
	beamWorstIdx   []int
	beamPool       []beamNode
	pathScratch    []int32

	candBuf       []Candidate
	metaBuf       []CandidateMeta
	candSpan      []int
	candFlags     []uint8
	candRank      []int
	primaryFull   []int
	primaryPart   []int
	deferredRank  []int
	seenText      map[string]int
	stemSeen      map[string]int
	segBuf        []Segment
	rawSegScratch []shuangpin.Segment
	textBuf       []byte
	displayBuf    []byte
	syllKeyBuf    []byte
	syllCache     map[syllCacheKey]string
	syllStrCache  map[string]string

	// Per-Decode context state for prefix extensions and compound bigrams
	curDict             DictSource
	curPrevCtxWordID    uint32
	curCtxPrevLen       int
	curCtxLastChar      string
	curCtxLastCharLogP  float32
	hasCtxLastCharLogP  bool
	compBuf             [32]byte
}

func normalizeDecoderConfig(cfg config.DecoderConfig) config.DecoderConfig {
	if cfg.MaxCandidates <= 0 {
		cfg.MaxCandidates = defaultMaxCandidates
	}
	if cfg.BeamWidth <= 0 {
		cfg.BeamWidth = defaultBeamWidth
	}
	if cfg.MaxWordLen <= 0 {
		cfg.MaxWordLen = defaultMaxWordLen
	} else if cfg.MaxWordLen > defaultMaxWordLen {
		cfg.MaxWordLen = defaultMaxWordLen
	}
	if cfg.LMWeight == 0 {
		cfg.LMWeight = 1.0
	}
	if cfg.OOVUnigramLogP == 0 {
		cfg.OOVUnigramLogP = -14.0
	}
	return cfg
}

// NewDecoder allocates a reusable Decoder with pre-sized scratch buffers.
func NewDecoder(cfg config.DecoderConfig) *Decoder {
	cfg = normalizeDecoderConfig(cfg)
	const initMaxLen = 64
	d := &Decoder{
		cfg:            cfg,
		dagEdges:       make([]shuangpin.DAGEdge, 0, 128),
		edgeBuckets:    make([][]int32, initMaxLen),
		lattice:        make([]latticeEdge, 0, 512),
		latticeBuckets: make([][]int32, initMaxLen),
		dictBuf:        make([]DictEntry, 0, 64),
		userBuf:        make([]UserEntry, 0, 32),
		keyBuf:         make([]byte, 0, 128),
		beamBuckets:    make([][]int32, initMaxLen+1),
		beamWorstScore: make([]float64, initMaxLen+1),
		beamWorstIdx:   make([]int, initMaxLen+1),
		beamPool:       make([]beamNode, 0, 512),
		pathScratch:    make([]int32, 0, 32),
		candBuf:        make([]Candidate, 0, cfg.MaxCandidates*2),
		metaBuf:        make([]CandidateMeta, 0, cfg.MaxCandidates*2),
		candSpan:       make([]int, 0, cfg.MaxCandidates*2),
		candFlags:      make([]uint8, 0, cfg.MaxCandidates*2),
		candRank:       make([]int, 0, cfg.MaxCandidates*2),
		primaryFull:    make([]int, 0, cfg.MaxCandidates),
		primaryPart:    make([]int, 0, cfg.MaxCandidates),
		deferredRank:   make([]int, 0, cfg.MaxCandidates*2),
		seenText:       make(map[string]int, cfg.MaxCandidates*2),
		stemSeen:       make(map[string]int, cfg.MaxCandidates),
		segBuf:         make([]Segment, 0, 32),
		rawSegScratch:  make([]shuangpin.Segment, 0, 32),
		textBuf:        make([]byte, 0, 128),
		displayBuf:     make([]byte, 0, 128),
		syllKeyBuf:     make([]byte, 0, 128),
		syllCache:      make(map[syllCacheKey]string, 256),
		syllStrCache:   make(map[string]string, 256),
	}
	for i := range d.edgeBuckets {
		d.edgeBuckets[i] = make([]int32, 0, 8)
		d.latticeBuckets[i] = make([]int32, 0, 32)
	}
	for i := range d.beamBuckets {
		d.beamBuckets[i] = make([]int32, 0, cfg.BeamWidth+4)
	}
	return d
}

// Reconfigure updates decoder weights and limits.
func (d *Decoder) Reconfigure(cfg config.DecoderConfig) {
	d.cfg = normalizeDecoderConfig(cfg)
}

func (d *Decoder) ensureCapacity(n int) {
	if len(d.edgeBuckets) < n {
		old := len(d.edgeBuckets)
		for i := old; i < n; i++ {
			d.edgeBuckets = append(d.edgeBuckets, make([]int32, 0, 8))
			d.latticeBuckets = append(d.latticeBuckets, make([]int32, 0, 32))
		}
	}
	if len(d.beamBuckets) < n+1 {
		old := len(d.beamBuckets)
		for i := old; i <= n; i++ {
			d.beamBuckets = append(d.beamBuckets, make([]int32, 0, d.cfg.BeamWidth+4))
			d.beamWorstScore = append(d.beamWorstScore, 0)
			d.beamWorstIdx = append(d.beamWorstIdx, 0)
		}
	}
}

// Decode runs syllable DAG construction, dictionary/user lattice expansion,
// and N-best Viterbi beam search. The returned slices alias Decoder's internal
// buffers until the next Decode call.
func (d *Decoder) Decode(
	rawASCII string,
	contextPrefix string,
	scheme *shuangpin.SchemeTable,
	dict DictSource,
	user UserSource,
) DecodeResult {
	d.candBuf = d.candBuf[:0]
	d.metaBuf = d.metaBuf[:0]
	d.candSpan = d.candSpan[:0]
	d.candFlags = d.candFlags[:0]
	d.segBuf = d.segBuf[:0]

	n := len(rawASCII)
	if n == 0 || scheme == nil {
		return DecodeResult{}
	}

	d.dagEdges = scheme.BuildDAG(rawASCII, dict, d.dagEdges[:0])
	d.ensureCapacity(n)
	for i := 0; i < n; i++ {
		d.edgeBuckets[i] = d.edgeBuckets[i][:0]
		d.latticeBuckets[i] = d.latticeBuckets[i][:0]
	}
	for i := 0; i <= n; i++ {
		d.beamBuckets[i] = d.beamBuckets[i][:0]
	}
	for i := range d.dagEdges {
		pos := d.dagEdges[i].Start
		if pos >= 0 && pos < n {
			d.edgeBuckets[pos] = append(d.edgeBuckets[pos], int32(i))
		}
	}

	prevCtxWordID := d.resolveContextInfo(contextPrefix, dict)
	d.curDict = dict
	d.curPrevCtxWordID = prevCtxWordID

	// 1. Build word lattice over the syllable DAG.
	clear(d.seenText)
	d.lattice = d.lattice[:0]
	perLookupLimit := d.cfg.MaxCandidates
	if perLookupLimit < 24 {
		perLookupLimit = 24
	}
	endTarget := skipSep(rawASCII, n)
	for startPos := 0; startPos < n; startPos++ {
		if rawASCII[startPos] == '\'' {
			continue
		}
		d.expandLatticeDFS(rawASCII, startPos, startPos, 0, perLookupLimit, endTarget, dict, user)
	}

	// 2. N-best beam search from start = skipSep(rawASCII, 0) to n.
	d.beamPool = d.beamPool[:0]
	firstPos := skipSep(rawASCII, 0)
	bw := d.cfg.BeamWidth
	canPrune := d.cfg.BigramWeight >= 0
	if firstPos < n {
		for _, leIdx := range d.latticeBuckets[firstPos] {
			le := &d.lattice[leIdx]
			le.nextPos = skipSep(rawASCII, le.end)
			node := d.scoreTransition(nil, le, leIdx, prevCtxWordID, dict)
			d.insertBeam(le.nextPos, node)
		}

		for pos := firstPos + 1; pos < n; pos++ {
			if rawASCII[pos] == '\'' {
				continue
			}
			bucket := d.beamBuckets[pos]
			if len(bucket) == 0 {
				continue
			}
			les := d.latticeBuckets[pos]
			if len(les) == 0 {
				continue
			}
			// Precompute nextPos once for each edge at this position.
			for _, leIdx := range les {
				le := &d.lattice[leIdx]
				le.nextPos = skipSep(rawASCII, le.end)
			}
			for _, bIdx := range bucket {
				prev := d.beamPool[bIdx]
				prevScore := prev.score
				prevWord := prev.lastWordID
				for _, leIdx := range les {
					le := &d.lattice[leIdx]
					nextPos := le.nextPos
					// Exact branch-and-bound: since bigram log-prob <= 0, prevScore + le.baseDelta
					// is an exact upper bound on the resulting node score.
					if canPrune && len(d.beamBuckets[nextPos]) >= bw && prevScore+le.baseDelta <= d.beamWorstScore[nextPos] {
						continue
					}
					node := d.scoreTransition(&prev, le, leIdx, prevWord, dict)
					if len(d.beamBuckets[nextPos]) >= bw && node.score <= d.beamWorstScore[nextPos] {
						continue
					}
					node.prevNodeIdx = bIdx
					d.insertBeam(nextPos, node)
				}
			}
		}
	}

	// 3. Collect candidates.
	if firstPos < n {
		for _, bIdx := range d.beamBuckets[n] {
			d.emitBeamCandidate(bIdx, n)
		}
		for _, leIdx := range d.latticeBuckets[firstPos] {
			le := &d.lattice[leIdx]
			if skipSep(rawASCII, le.end) == n {
				node := d.scoreTransition(nil, le, leIdx, prevCtxWordID, dict)
				d.emitSingleEdgeCandidate(le, node, n, 0)
			}
		}
		if n > 2 {
			for _, leIdx := range d.latticeBuckets[firstPos] {
				le := &d.lattice[leIdx]
				nextPos := skipSep(rawASCII, le.end)
				if nextPos < n {
					node := d.scoreTransition(nil, le, leIdx, prevCtxWordID, dict)
					uncovered := float64(n - nextPos)
					penalty := -5.0*uncovered - 10.0
					d.emitSingleEdgeCandidate(le, node, nextPos, penalty)
				}
			}
		}
	}

	// 4. Stably sort & truncate to MaxCandidates.
	d.sortAndTruncateCandidates(n)

	// 5. Build winning Preedit.Segments & Display.
	d.buildPreeditSegments(rawASCII, firstPos, n)
	display := d.internBytes(d.displayBuf)

	return DecodeResult{
		Candidates: d.candBuf,
		Meta:       d.metaBuf,
		Segments:   d.segBuf,
		Display:    display,
	}
}

func (d *Decoder) expandLatticeDFS(
	rawASCII string,
	startPos int,
	curPos int,
	depth int,
	limit int,
	endTarget int,
	dict DictSource,
	user UserSource,
) {
	if depth >= d.cfg.MaxWordLen {
		return
	}
	nextPos := curPos
	if depth > 0 {
		nextPos = skipSep(rawASCII, curPos)
	}
	if nextPos >= len(rawASCII) {
		return
	}

	for _, dagIdx := range d.edgeBuckets[nextPos] {
		e := d.dagEdges[dagIdx]
		if !e.IsPartial && e.SyllableID != 0 {
			d.syllIDBuf[depth] = e.SyllableID
			d.syllNmBuf[depth] = e.Syllable
			syllSlice := d.syllIDBuf[:depth+1]
			syllNames := d.syllNmBuf[:depth+1]

			if dict != nil {
				d.dictBuf = dict.LookupExact(syllSlice, limit, d.dictBuf[:0])
				for _, de := range d.dictBuf {
					lp := float64(de.LogProb)
					if (de.Flags & dictFlagExtended) != 0 {
						lp -= 3.0
					}
					d.addLatticeEdge(startPos, e.End, de.Text, de.WordID, de.SyllCount, lp, 0, false, SourceDict, false, false, (de.Flags&dictFlagRareReading) != 0, "", syllNames, syllSlice)
				}
			}

			if user != nil {
				key := d.formatKeyUnsafe(syllNames)
				d.userBuf = user.Lookup(key, limit, d.userBuf[:0])
				for _, ue := range d.userBuf {
					if depth == 0 && utf8.RuneCountInString(ue.Text) != 1 {
						continue
					}
					wid, logP := resolveUserEntryScore(ue, dict)
					d.addLatticeEdge(startPos, e.End, ue.Text, wid, uint8(depth+1), logP, ue.Freq, ue.IsPhrase, SourceUser, false, false, false, ue.SyllableKey, syllNames, syllSlice)
				}
			}

			d.expandLatticeDFS(rawASCII, startPos, e.End, depth+1, limit, endTarget, dict, user)
		} else {
			isTrailing := skipSep(rawASCII, e.End) == endTarget
			if depth == 0 || isTrailing {
				d.syllNmBuf[depth] = e.Syllable
				d.syllIDBuf[depth] = e.SyllableID
				syllNames := d.syllNmBuf[:depth+1]
				prefixIDs := d.syllIDBuf[:depth]

				if dict != nil {
					d.dictBuf = dict.LookupPrefix(prefixIDs, e.Syllable, limit, d.dictBuf[:0])
					for _, de := range d.dictBuf {
						if int(de.SyllCount) == depth+1 {
							d.addLatticeEdge(startPos, e.End, de.Text, de.WordID, de.SyllCount, float64(de.LogProb), 0, false, SourcePrefix, true, isTrailing, (de.Flags&dictFlagRareReading) != 0, "", syllNames, d.syllIDBuf[:depth+1])
						} else if depth == 0 && int(de.SyllCount) > depth+1 && startPos == skipSep(rawASCII, 0) && isTrailing {
							d.emitPrefixExtensionCandidate(de, syllNames, d.syllIDBuf[:depth+1], endTarget, true)
						}
					}
				}
				if user != nil {
					key := d.formatKeyUnsafe(syllNames)
					d.userBuf = user.LookupPrefix(key, limit, d.userBuf[:0])
					for _, ue := range d.userBuf {
						ueSyllCount := countSyllables(ue.SyllableKey)
						if ueSyllCount == 0 {
							ueSyllCount = depth + 1
						}
						if ueSyllCount == depth+1 {
							wid, logP := resolveUserEntryScore(ue, dict)
							d.addLatticeEdge(startPos, e.End, ue.Text, wid, uint8(ueSyllCount), logP, ue.Freq, ue.IsPhrase, SourceUser, true, isTrailing, false, ue.SyllableKey, syllNames, d.syllIDBuf[:depth+1])
						} else if depth == 0 && ueSyllCount > depth+1 && startPos == skipSep(rawASCII, 0) && isTrailing {
							d.emitUserPrefixExtensionCandidate(ue, ueSyllCount, syllNames, d.syllIDBuf[:depth+1], endTarget)
						}
					}
				}
			}
		}
	}
}

func (d *Decoder) emitPrefixExtensionCandidate(de DictEntry, syllNames []string, syllIDs []uint16, endTarget int, hasPartialLast bool) {
	if de.Text == "" {
		return
	}
	le := latticeEdge{
		start:             0,
		end:               endTarget,
		text:              de.Text,
		wordID:            de.WordID,
		syllCount:         de.SyllCount,
		unigramLogP:       float64(de.LogProb),
		source:            SourcePrefix,
		isPartial:         true,
		isTrailingPartial: true,
		numSylls:          uint8(len(syllNames)),
	}
	d.populateEdgeScores(&le)
	for i := 0; i < len(syllNames) && i < defaultMaxWordLen; i++ {
		le.sylls[i] = syllNames[i]
		le.syllIDs[i] = syllIDs[i]
	}
	node := d.scoreTransition(nil, &le, -1, d.curPrevCtxWordID, d.curDict)
	extraSylls := int(de.SyllCount) - len(syllIDs)
	if extraSylls < 1 {
		extraSylls = 1
	}
	var extraPenalty float64
	var flags uint8
	if !hasPartialLast {
		extraPenalty = -4.5*float64(extraSylls) - 4.0
		flags = candFlagLookahead
	} else {
		extraPenalty = -1.5 * float64(extraSylls)
	}
	d.emitSingleEdgeCandidateWithFlags(&le, node, endTarget, extraPenalty, flags)
}

func (d *Decoder) emitUserPrefixExtensionCandidate(ue UserEntry, syllCount int, syllNames []string, syllIDs []uint16, endTarget int) {
	if ue.Text == "" {
		return
	}
	wid, logP := resolveUserEntryScore(ue, d.curDict)
	sc := syllCount
	if sc > 255 {
		sc = 255
	}
	le := latticeEdge{
		start:             0,
		end:               endTarget,
		text:              ue.Text,
		wordID:            wid,
		syllCount:         uint8(sc),
		unigramLogP:       logP,
		userFreq:          ue.Freq,
		isPhrase:          ue.IsPhrase,
		source:            SourceUser,
		isPartial:         true,
		isTrailingPartial: true,
		syllKey:           ue.SyllableKey,
		numSylls:          uint8(len(syllNames)),
	}
	d.populateEdgeScores(&le)
	for i := 0; i < len(syllNames) && i < defaultMaxWordLen; i++ {
		le.sylls[i] = syllNames[i]
		le.syllIDs[i] = syllIDs[i]
	}
	node := d.scoreTransition(nil, &le, -1, d.curPrevCtxWordID, d.curDict)
	extraSylls := syllCount - len(syllIDs)
	if extraSylls < 1 {
		extraSylls = 1
	}
	extraPenalty := -1.5 * float64(extraSylls)
	d.emitSingleEdgeCandidate(&le, node, endTarget, extraPenalty)
}

func countSyllables(syllKey string) int {
	n := 0
	inWord := false
	for i := 0; i < len(syllKey); i++ {
		if syllKey[i] == ' ' {
			inWord = false
		} else if !inWord {
			inWord = true
			n++
		}
	}
	return n
}

func (d *Decoder) populateEdgeScores(le *latticeEdge) {
	unigram := le.unigramLogP
	le.lmDelta = d.cfg.LMWeight * unigram

	if le.userFreq > 0 {
		ud := d.cfg.UserFreqWeight * math.Log1p(float64(le.userFreq))
		if le.isPhrase {
			ud += 0.35 * d.cfg.UserFreqWeight
		}
		le.userDelta = ud
	}
	le.lenDelta = -d.cfg.LengthPenalty
	if le.isPartial {
		bd := -d.cfg.PrefixPenalty
		if !le.isTrailingPartial {
			bd -= 2.0 * d.cfg.PrefixPenalty
		}
		le.bonusDelta = bd
	} else {
		le.bonusDelta = d.cfg.ExactMatchBonus
	}
	le.baseDelta = le.lmDelta + le.userDelta + le.lenDelta + le.bonusDelta

	backoff := unigram - 4.0
	if backoff < d.cfg.OOVUnigramLogP {
		backoff = d.cfg.OOVUnigramLogP
	}
	le.backoffBigramDelta = d.cfg.BigramWeight * backoff
}

func (d *Decoder) addLatticeEdge(
	start, end int,
	text string,
	wordID uint32,
	syllCount uint8,
	unigramLogP float64,
	userFreq uint32,
	isPhrase bool,
	source CandidateSource,
	isPartial bool,
	isTrailingPartial bool,
	rareReading bool,
	syllKey string,
	syllNames []string,
	syllIDs []uint16,
) {
	if text == "" {
		return
	}
	idx := int32(len(d.lattice))
	le := latticeEdge{
		start:             start,
		end:               end,
		text:              text,
		wordID:            wordID,
		syllCount:         syllCount,
		unigramLogP:       unigramLogP,
		userFreq:          userFreq,
		isPhrase:          isPhrase,
		source:            source,
		isPartial:         isPartial,
		isTrailingPartial: isTrailingPartial,
		rareReading:       rareReading,
		syllKey:           syllKey,
		numSylls:          uint8(len(syllNames)),
	}
	d.populateEdgeScores(&le)
	for i := 0; i < len(syllNames) && i < defaultMaxWordLen; i++ {
		le.sylls[i] = syllNames[i]
		le.syllIDs[i] = syllIDs[i]
	}
	d.lattice = append(d.lattice, le)
	d.latticeBuckets[start] = append(d.latticeBuckets[start], idx)
}

func (d *Decoder) scoreTransition(
	prev *beamNode,
	le *latticeEdge,
	leIdx int32,
	prevWordID uint32,
	dict DictSource,
) beamNode {
	var bigramDelta float64
	if prevWordID != 0 && dict != nil {
		matched := false
		if !le.rareReading {
			if le.wordID != 0 {
				if bg, ok := dict.LookupBigram(prevWordID, le.wordID); ok {
					bigramDelta = d.cfg.BigramWeight * float64(bg)
					matched = true
				}
			}
			// Statistical 2-char compound context fallback (e.g. 飞+机 -> 飞机).
			// Only apply when the context suffix is NOT already a complete multi-char word
			// (prevents false cross-word splices like 输入 + 行 -> 入行).
			if !matched && prev == nil && d.curCtxPrevLen <= 1 && d.curCtxLastChar != "" && le.wordID != 0 && utf8.RuneCountInString(le.text) == 1 {
				if len(d.curCtxLastChar)+len(le.text) <= len(d.compBuf) {
					cn := copy(d.compBuf[:], d.curCtxLastChar)
					cn += copy(d.compBuf[cn:], le.text)
					compStr := unsafe.String(&d.compBuf[0], cn)
					if compID, ok := dict.LookupWordID(compStr); ok && compID != 0 {
						if compLP, ok := dict.LookupUnigram(compID); ok {
							prevLP := float64(d.curCtxLastCharLogP)
							if !d.hasCtxLastCharLogP {
								prevLP = -6.0
							}
							condLP := float64(compLP) - prevLP
							if condLP > -0.5 {
								condLP = -0.5
							} else if condLP < -12.0 {
								condLP = -12.0
							}
							bigramDelta = d.cfg.BigramWeight * condLP
							matched = true
						}
					}
				}
			}
		}
		if !matched {
			bigramDelta = le.backoffBigramDelta
		}
	}

	var node beamNode
	if prev != nil {
		node = *prev
	} else {
		node.prevNodeIdx = -1
	}
	node.lmScore += le.lmDelta
	node.wordFreq += le.unigramLogP
	node.bigramScore += bigramDelta
	node.userScore += le.userDelta
	node.lenPenalty += le.lenDelta
	if prev != nil {
		// Do not reward splitting into multiple single-word segments with extra ExactMatchBonus.
		if !le.isPartial {
			// ExactMatchBonus is only awarded once per full path (on the first segment).
		} else {
			node.exactBonus += le.bonusDelta
		}
		// Penalize synthetic 1+1 single-char splices (e.g. 是+时, 的+地) and strongly penalize
		// stuttering repeats (e.g. 是+是, 不+不, 的+的); legitimate Chinese words & AA reduplications
		// (试试, 看看, 好好, 步步, 时时...) are single SourceDict edges.
		if le.syllCount == 1 && prev.edgeIdx >= 0 {
			prevLe := &d.lattice[prev.edgeIdx]
			if prevLe.syllCount == 1 {
				if prevLe.text == le.text {
					node.lenPenalty -= 8.0
				} else {
					node.lenPenalty -= 3.5
				}
			}
		}
	} else {
		node.exactBonus += le.bonusDelta
	}
	node.score = node.lmScore + node.bigramScore + node.userScore + node.lenPenalty + node.exactBonus
	node.lastWordID = le.wordID
	node.wordCount++
	if le.isPartial {
		node.hasPartial = true
	}
	node.edgeIdx = leIdx
	return node
}

func (d *Decoder) refreshBeamWorst(pos int) {
	bucket := d.beamBuckets[pos]
	worstPos := 0
	worstScore := d.beamPool[bucket[0]].score
	for i := 1; i < len(bucket); i++ {
		if sc := d.beamPool[bucket[i]].score; sc < worstScore {
			worstScore = sc
			worstPos = i
		}
	}
	d.beamWorstIdx[pos] = worstPos
	d.beamWorstScore[pos] = worstScore
}

func (d *Decoder) insertBeam(pos int, node beamNode) {
	bucket := d.beamBuckets[pos]
	bw := d.cfg.BeamWidth
	if len(bucket) < bw {
		poolIdx := int32(len(d.beamPool))
		d.beamPool = append(d.beamPool, node)
		bucket = append(bucket, poolIdx)
		d.beamBuckets[pos] = bucket
		if len(bucket) == bw {
			d.refreshBeamWorst(pos)
		}
		return
	}
	if node.score <= d.beamWorstScore[pos] {
		return
	}
	poolIdx := int32(len(d.beamPool))
	d.beamPool = append(d.beamPool, node)
	bucket[d.beamWorstIdx[pos]] = poolIdx
	d.refreshBeamWorst(pos)
}

func (d *Decoder) emitBeamCandidate(bIdx int32, rawEnd int) {
	node := d.beamPool[bIdx]
	if node.wordCount == 1 {
		le := &d.lattice[node.edgeIdx]
		d.emitSingleEdgeCandidate(le, node, rawEnd, 0)
		return
	}

	d.pathScratch = d.pathScratch[:0]
	cur := bIdx
	for cur >= 0 {
		bn := d.beamPool[cur]
		d.pathScratch = append(d.pathScratch, bn.edgeIdx)
		cur = bn.prevNodeIdx
	}

	d.textBuf = d.textBuf[:0]
	d.syllKeyBuf = d.syllKeyBuf[:0]
	for i := len(d.pathScratch) - 1; i >= 0; i-- {
		le := &d.lattice[d.pathScratch[i]]
		d.textBuf = append(d.textBuf, le.text...)
		sk := d.materializeEdgeSyllKey(le)
		if sk != "" {
			if len(d.syllKeyBuf) > 0 {
				d.syllKeyBuf = append(d.syllKeyBuf, ' ')
			}
			d.syllKeyBuf = append(d.syllKeyBuf, sk...)
		}
	}

	text := string(d.textBuf)
	syllKey := d.internBytes(d.syllKeyBuf)
	src := SourceSentence
	if node.hasPartial {
		src = SourcePrefix
	}
	cand := Candidate{
		Text:        text,
		SyllableKey: syllKey,
		WordID:      0,
		Length:      clampUint8(utf8.RuneCountInString(text)),
		Source:      src,
		Score:       node.score,
		Breakdown: ScoreBreakdown{
			LMScore:         node.lmScore,
			WordFreqScore:   node.wordFreq,
			UserFreqScore:   node.userScore,
			BigramScore:     node.bigramScore,
			LengthPenalty:   node.lenPenalty,
			ExactMatchBonus: node.exactBonus,
			TotalScore:      node.score,
		},
	}
	d.upsertCandidate(cand, rawEnd)
}

func (d *Decoder) emitSingleEdgeCandidate(le *latticeEdge, node beamNode, rawEnd int, spanPenalty float64) {
	d.emitSingleEdgeCandidateWithFlags(le, node, rawEnd, spanPenalty, 0)
}

func (d *Decoder) emitSingleEdgeCandidateWithFlags(le *latticeEdge, node beamNode, rawEnd int, spanPenalty float64, flags uint8) {
	total := node.score + spanPenalty
	cand := Candidate{
		Text:        le.text,
		SyllableKey: d.materializeEdgeSyllKey(le),
		WordID:      le.wordID,
		Length:      clampUint8(utf8.RuneCountInString(le.text)),
		Source:      le.source,
		Score:       total,
		Breakdown: ScoreBreakdown{
			LMScore:         node.lmScore,
			WordFreqScore:   node.wordFreq,
			UserFreqScore:   node.userScore,
			BigramScore:     node.bigramScore,
			LengthPenalty:   node.lenPenalty,
			ExactMatchBonus: node.exactBonus,
			TotalScore:      total,
		},
	}
	d.upsertCandidateWithFlags(cand, CandidateMeta{RawEnd: rawEnd, RareReading: le.rareReading}, flags)
}

func (d *Decoder) upsertCandidate(cand Candidate, rawEnd int) {
	d.upsertCandidateWithFlags(cand, CandidateMeta{RawEnd: rawEnd}, 0)
}

func (d *Decoder) upsertCandidateWithFlags(cand Candidate, meta CandidateMeta, flags uint8) {
	if existingIdx, ok := d.seenText[cand.Text]; ok {
		if cand.Score > d.candBuf[existingIdx].Score {
			d.candBuf[existingIdx] = cand
			d.metaBuf[existingIdx] = meta
			d.candSpan[existingIdx] = meta.RawEnd
			d.candFlags[existingIdx] = flags
		}
		return
	}
	idx := len(d.candBuf)
	d.seenText[cand.Text] = idx
	d.candBuf = append(d.candBuf, cand)
	d.metaBuf = append(d.metaBuf, meta)
	d.candSpan = append(d.candSpan, meta.RawEnd)
	d.candFlags = append(d.candFlags, flags)
}

// runePrefixStem returns all runes of s except the final rune (zero-alloc slice),
// or "" if s has fewer than 2 runes.
func runePrefixStem(s string) string {
	_, lastSize := utf8.DecodeLastRuneInString(s)
	if lastSize <= 0 || lastSize >= len(s) {
		return ""
	}
	return s[:len(s)-lastSize]
}

func (d *Decoder) sortAndTruncateCandidates(fullLen int) {
	m := len(d.candBuf)
	if m <= 1 {
		if m == 1 && d.cfg.MaxCandidates < 1 {
			d.candBuf = d.candBuf[:0]
			d.metaBuf = d.metaBuf[:0]
		}
		return
	}
	hasExactFullPath := false
	hasWhole2Char := false
	for i := 0; i < m; i++ {
		if d.candSpan[i] == fullLen && d.candBuf[i].Source != SourcePrefix {
			hasExactFullPath = true
			if d.candBuf[i].Length == 2 && (d.candBuf[i].Source == SourceDict || d.candBuf[i].Source == SourceUser) {
				hasWhole2Char = true
			}
		}
	}
	// When complete Shuangpin syllables cover the full input (e.g. 2 keys = 1 char "ng",
	// 4 keys = 2 chars "nihk"/"udpn"), compact out misaligned partial-key SourcePrefix candidates
	// (e.g. 2-char "你个" on 1-char "ng", or 3-char "你敞开"/"是墩南" on 2-char "nihk"/"udpn").
	if hasExactFullPath {
		w := 0
		for i := 0; i < m; i++ {
			if d.candBuf[i].Source == SourcePrefix {
				continue
			}
			if w != i {
				d.candBuf[w] = d.candBuf[i]
				d.metaBuf[w] = d.metaBuf[i]
				d.candSpan[w] = d.candSpan[i]
				d.candFlags[w] = d.candFlags[i]
			}
			w++
		}
		d.candBuf = d.candBuf[:w]
		d.metaBuf = d.metaBuf[:w]
		d.candSpan = d.candSpan[:w]
		d.candFlags = d.candFlags[:w]
		m = w
		if m <= 1 {
			if m == 1 && d.cfg.MaxCandidates < 1 {
				d.candBuf = d.candBuf[:0]
				d.metaBuf = d.metaBuf[:0]
			}
			return
		}
	}
	d.candRank = d.candRank[:0]
	for i := 0; i < m; i++ {
		d.candRank = append(d.candRank, i)
	}
	slices.SortStableFunc(d.candRank, func(a, b int) int {
		fullA := d.candSpan[a] == fullLen
		fullB := d.candSpan[b] == fullLen
		if fullA != fullB {
			if fullA {
				return -1
			}
			return 1
		}
		if hasWhole2Char && fullA && fullB {
			tier := func(c Candidate) int {
				switch c.Source {
				case SourceDict, SourceUser:
					return 0
				case SourceSentence:
					return 1
				default: // SourcePrefix
					return 2
				}
			}
			tA := tier(d.candBuf[a])
			tB := tier(d.candBuf[b])
			if tA != tB {
				if tA < tB {
					return -1
				}
				return 1
			}
		}
		if d.candBuf[a].Score > d.candBuf[b].Score {
			return -1
		}
		if d.candBuf[a].Score < d.candBuf[b].Score {
			return 1
		}
		if d.candBuf[a].Source != d.candBuf[b].Source {
			pa := sourceTieRank(d.candBuf[a].Source)
			pb := sourceTieRank(d.candBuf[b].Source)
			if pa < pb {
				return -1
			}
			if pa > pb {
				return 1
			}
		}
		return 0
	})

	// Diversity & overlap control: prevent same-stem lookahead extensions (e.g. 问题吗/问题吧/问题请)
	// and near-identical synthetic Viterbi tail variants (e.g. 问替/问踢/问梯) from flooding Page 1,
	// while preserving all real exact-match SourceUser/SourceDict words and Top-3 full sentences.
	clear(d.stemSeen)
	d.primaryFull = d.primaryFull[:0]
	d.primaryPart = d.primaryPart[:0]
	d.deferredRank = d.deferredRank[:0]

	exactFullDictCount := 0
	for _, idx := range d.candRank {
		if d.candSpan[idx] == fullLen && (d.candBuf[idx].Source == SourceDict || d.candBuf[idx].Source == SourceUser) {
			exactFullDictCount++
		}
	}
	maxPrimarySentences := 3
	if exactFullDictCount >= 2 {
		maxPrimarySentences = 2
	}
	const maxPrimaryLookahead = 1
	sentencePrimary := 0
	lookaheadPrimary := 0

	for _, idx := range d.candRank {
		c := d.candBuf[idx]
		isFull := d.candSpan[idx] == fullLen
		if !isFull {
			d.primaryPart = append(d.primaryPart, idx)
			continue
		}
		isLookahead := (d.candFlags[idx] & candFlagLookahead) != 0
		if isLookahead {
			stem := runePrefixStem(c.Text)
			if lookaheadPrimary >= maxPrimaryLookahead || (stem != "" && d.stemSeen[stem] >= 1) {
				d.deferredRank = append(d.deferredRank, idx)
				continue
			}
			lookaheadPrimary++
			if stem != "" {
				d.stemSeen[stem]++
			}
			d.primaryFull = append(d.primaryFull, idx)
			continue
		}
		if c.Source == SourceSentence {
			stem := runePrefixStem(c.Text)
			if sentencePrimary >= maxPrimarySentences || (stem != "" && d.stemSeen[stem] >= 1) {
				d.deferredRank = append(d.deferredRank, idx)
				continue
			}
			sentencePrimary++
			if stem != "" {
				d.stemSeen[stem]++
			}
			d.primaryFull = append(d.primaryFull, idx)
			continue
		}
		if c.Source == SourcePrefix {
			if c.Length >= 3 {
				stem := runePrefixStem(c.Text)
				if stem != "" && d.stemSeen[stem] >= 2 {
					d.deferredRank = append(d.deferredRank, idx)
					continue
				}
				if stem != "" {
					d.stemSeen[stem]++
				}
			}
			d.primaryFull = append(d.primaryFull, idx)
			continue
		}
		// Exact full-span SourceUser / SourceDict words are always preserved in primaryFull.
		d.primaryFull = append(d.primaryFull, idx)
	}

	d.candRank = d.candRank[:0]
	d.candRank = append(d.candRank, d.primaryFull...)
	d.candRank = append(d.candRank, d.primaryPart...)
	d.candRank = append(d.candRank, d.deferredRank...)

	limit := m
	if limit > d.cfg.MaxCandidates {
		limit = d.cfg.MaxCandidates
	}
	for i := 0; i < m; i++ {
		if d.candSpan[i] < 0 {
			continue
		}
		cur := i
		savedC := d.candBuf[cur]
		savedM := d.metaBuf[cur]
		for {
			next := d.candRank[cur]
			d.candSpan[cur] = -1
			if next == i {
				d.candBuf[cur] = savedC
				d.metaBuf[cur] = savedM
				break
			}
			d.candBuf[cur] = d.candBuf[next]
			d.metaBuf[cur] = d.metaBuf[next]
			cur = next
		}
	}
	d.candBuf = d.candBuf[:limit]
	d.metaBuf = d.metaBuf[:limit]
}

func sourceTieRank(s CandidateSource) int {
	switch s {
	case SourceUser:
		return 0
	case SourceDict:
		return 1
	case SourceSentence:
		return 2
	default:
		return 3
	}
}

func (d *Decoder) buildPreeditSegments(rawASCII string, firstPos, n int) {
	bestIdx := int32(-1)
	bestScore := math.Inf(-1)
	for _, bIdx := range d.beamBuckets[n] {
		if d.beamPool[bIdx].score > bestScore {
			bestScore = d.beamPool[bIdx].score
			bestIdx = bIdx
		}
	}
	if bestIdx >= 0 {
		d.pathScratch = d.pathScratch[:0]
		cur := bestIdx
		for cur >= 0 {
			bn := d.beamPool[cur]
			d.pathScratch = append(d.pathScratch, bn.edgeIdx)
			cur = bn.prevNodeIdx
		}
		d.segBuf = d.segBuf[:0]
		for i := len(d.pathScratch) - 1; i >= 0; i-- {
			le := &d.lattice[d.pathScratch[i]]
			d.appendSegmentsForSpan(rawASCII, le.start, le.end, le)
		}
	} else {
		d.rawSegScratch = shuangpin.SegmentGreedy(rawASCII, d.dagEdges, d.rawSegScratch[:0])
		d.segBuf = d.segBuf[:0]
		for i := range d.rawSegScratch {
			s := d.rawSegScratch[i]
			d.segBuf = append(d.segBuf, Segment{
				RawCode:    s.RawCode,
				RawLen:     s.RawLen,
				SyllableID: s.SyllableID,
				Syllable:   s.Syllable,
				Start:      s.Start,
				End:        s.End,
				IsPartial:  s.IsPartial,
			})
		}
	}

	d.displayBuf = d.displayBuf[:0]
	for i := range d.segBuf {
		if i > 0 {
			d.displayBuf = append(d.displayBuf, '\'')
		}
		if d.segBuf[i].Syllable != "" {
			d.displayBuf = append(d.displayBuf, d.segBuf[i].Syllable...)
		} else if d.segBuf[i].RawLen > 0 {
			d.displayBuf = append(d.displayBuf, d.segBuf[i].RawCode[:d.segBuf[i].RawLen]...)
		}
	}
}

func (d *Decoder) appendSegmentsForSpan(rawASCII string, start, end int, le *latticeEdge) {
	pos := skipSep(rawASCII, start)
	syllIdx := 0
	for pos < end && syllIdx < int(le.numSylls) {
		targetSyll := le.sylls[syllIdx]
		matched := false
		for _, dagIdx := range d.edgeBuckets[pos] {
			e := d.dagEdges[dagIdx]
			if e.Syllable == targetSyll && e.End <= end {
				d.segBuf = append(d.segBuf, Segment{
					RawCode:    e.RawCode,
					RawLen:     e.RawLen,
					SyllableID: e.SyllableID,
					Syllable:   e.Syllable,
					Start:      e.Start,
					End:        e.End,
					IsPartial:  e.IsPartial,
				})
				pos = skipSep(rawASCII, e.End)
				syllIdx++
				matched = true
				break
			}
		}
		if !matched {
			break
		}
	}
	if pos < end {
		for pos < end {
			if rawASCII[pos] == '\'' {
				pos++
				continue
			}
			var best *shuangpin.DAGEdge
			for _, dagIdx := range d.edgeBuckets[pos] {
				e := &d.dagEdges[dagIdx]
				if e.End <= end && (best == nil || (!e.IsPartial && best.IsPartial)) {
					best = e
				}
			}
			if best != nil {
				d.segBuf = append(d.segBuf, Segment{
					RawCode:    best.RawCode,
					RawLen:     best.RawLen,
					SyllableID: best.SyllableID,
					Syllable:   best.Syllable,
					Start:      best.Start,
					End:        best.End,
					IsPartial:  best.IsPartial,
				})
				pos = skipSep(rawASCII, best.End)
				continue
			}
			pos++
		}
	}
}

func (d *Decoder) formatKeyUnsafe(syllNames []string) string {
	if len(syllNames) == 1 {
		return syllNames[0]
	}
	d.keyBuf = d.keyBuf[:0]
	for i, s := range syllNames {
		if i > 0 {
			d.keyBuf = append(d.keyBuf, ' ')
		}
		d.keyBuf = append(d.keyBuf, s...)
	}
	if len(d.keyBuf) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(d.keyBuf), len(d.keyBuf))
}

func (d *Decoder) internBytes(buf []byte) string {
	if len(buf) == 0 {
		return ""
	}
	tmp := unsafe.String(unsafe.SliceData(buf), len(buf))
	if cached, ok := d.syllStrCache[tmp]; ok {
		return cached
	}
	res := string(buf)
	if len(d.syllStrCache) >= maxSyllKeyCacheSize {
		clear(d.syllStrCache)
	}
	d.syllStrCache[res] = res
	return res
}

func (d *Decoder) materializeEdgeSyllKey(le *latticeEdge) string {
	if le.syllKey != "" {
		return le.syllKey
	}
	if le.numSylls == 0 {
		return ""
	}
	if le.numSylls == 1 {
		return le.sylls[0]
	}
	allResolved := true
	var ck syllCacheKey
	ck.count = le.numSylls
	for i := 0; i < int(le.numSylls); i++ {
		if le.syllIDs[i] == 0 {
			allResolved = false
			break
		}
		ck.ids[i] = le.syllIDs[i]
	}
	if allResolved {
		if cached, ok := d.syllCache[ck]; ok {
			return cached
		}
	}

	d.keyBuf = d.keyBuf[:0]
	for i := 0; i < int(le.numSylls); i++ {
		if i > 0 {
			d.keyBuf = append(d.keyBuf, ' ')
		}
		d.keyBuf = append(d.keyBuf, le.sylls[i]...)
	}
	res := d.internBytes(d.keyBuf)
	if allResolved {
		if len(d.syllCache) >= maxSyllKeyCacheSize {
			clear(d.syllCache)
		}
		d.syllCache[ck] = res
	}
	return res
}

func (d *Decoder) resolveContextInfo(contextPrefix string, dict DictSource) uint32 {
	d.curCtxPrevLen = 0
	d.curCtxLastChar = ""
	d.curCtxLastCharLogP = 0
	d.hasCtxLastCharLogP = false
	if dict == nil || contextPrefix == "" {
		return 0
	}
	var offsets [4]int
	count := 0
	pos := len(contextPrefix)
	for pos > 0 && count < 4 {
		r, size := utf8.DecodeLastRuneInString(contextPrefix[:pos])
		if size <= 0 {
			break
		}
		pos -= size
		offsets[count] = pos
		if count == 0 && r > 127 {
			d.curCtxLastChar = contextPrefix[pos:]
			if cid, ok := dict.LookupWordID(d.curCtxLastChar); ok && cid != 0 {
				if lp, ok := dict.LookupUnigram(cid); ok {
					d.curCtxLastCharLogP = lp
					d.hasCtxLastCharLogP = true
				}
			}
		}
		count++
	}
	for i := count - 1; i >= 0; i-- {
		if wid, ok := dict.LookupWordID(contextPrefix[offsets[i]:]); ok && wid != 0 {
			d.curCtxPrevLen = i + 1
			return wid
		}
	}
	return 0
}

func resolveUserEntryScore(ue UserEntry, dict DictSource) (uint32, float64) {
	baseLogP := -7.5
	if ue.IsPhrase {
		baseLogP = -6.5
	}
	if dict == nil {
		return 0, baseLogP
	}
	wid, ok := dict.LookupWordID(ue.Text)
	if !ok || wid == 0 {
		return 0, baseLogP
	}
	if lp, ok := dict.LookupUnigram(wid); ok {
		if float64(lp) > baseLogP {
			baseLogP = float64(lp)
		}
	}
	return wid, baseLogP
}

func skipSep(rawASCII string, pos int) int {
	for pos < len(rawASCII) && rawASCII[pos] == '\'' {
		pos++
	}
	return pos
}

func clampUint8(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}
