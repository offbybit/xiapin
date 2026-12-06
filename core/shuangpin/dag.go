package shuangpin

import (
	"shuangpin/config"
)

// SyllableResolver resolves canonical pinyin strings to dictionary syllable IDs.
// core.Dictionary satisfies this interface directly.
type SyllableResolver interface {
	SyllableID(pinyin string) (uint16, bool)
}

// Segment represents one segmented Shuangpin syllable without importing shuangpin/core.
type Segment struct {
	RawCode    [2]byte
	RawLen     uint8
	SyllableID uint16
	Syllable   string
	Start      int
	End        int
	IsPartial  bool
}

// DAGEdge represents one candidate syllable transition in the Shuangpin input DAG.
type DAGEdge struct {
	Start      int
	End        int
	RawCode    [2]byte
	RawLen     uint8
	SyllableID uint16
	Syllable   string
	IsPartial  bool
	IsZeroInit bool
}

// BuildDAG builds all valid 1-char (partial/jianpin or zero-self) and 2-char (full Shuangpin)
// syllable edges over rawASCII into dst without map lookups or heap allocations.
func (t *SchemeTable) BuildDAG(rawASCII string, dict SyllableResolver, dst []DAGEdge) []DAGEdge {
	dst = dst[:0]
	n := len(rawASCII)
	for i := 0; i < n; i++ {
		b1 := rawASCII[i]
		if b1 == '\'' {
			continue
		}
		k1, idx1, ok1 := normalizeKeyByte(b1)
		if !ok1 {
			continue
		}

		// 1. 2-char exact Shuangpin syllable edge.
		if i+1 < n && rawASCII[i+1] != '\'' {
			if k2, idx2, ok2 := normalizeKeyByte(rawASCII[i+1]); ok2 {
				b := &t.pairTable[idx1][idx2]
				for k := 0; k < int(b.count); k++ {
					syll := b.sylls[k]
					var sid uint16
					if dict != nil {
						sid, _ = dict.SyllableID(syll)
					}
					dst = append(dst, DAGEdge{
						Start:      i,
						End:        i + 2,
						RawCode:    [2]byte{k1, k2},
						RawLen:     2,
						SyllableID: sid,
						Syllable:   syll,
						IsPartial:  false,
						IsZeroInit: b.isZeroInit[k],
					})
				}
			}
		}

		// 2. 1-char zero-initial self edge (ZeroInitialSelf mode).
		if t.ZeroInitialMode == config.ZeroInitialSelf {
			zb := &t.zeroSelfTable[idx1]
			for k := 0; k < int(zb.count); k++ {
				syll := zb.sylls[k]
				var sid uint16
				if dict != nil {
					sid, _ = dict.SyllableID(syll)
				}
				dst = append(dst, DAGEdge{
					Start:      i,
					End:        i + 1,
					RawCode:    [2]byte{k1, 0},
					RawLen:     1,
					SyllableID: sid,
					Syllable:   syll,
					IsPartial:  false,
					IsZeroInit: true,
				})
			}
		}

		// 3. 1-char partial/jianpin edges.
		isTrailing := (i == n-1) || (rawASCII[i+1] == '\'')
		if t.SingleKeyInitials || (t.AllowPartialPrefix && isTrailing) {
			pb := &t.partialTable[idx1]
			for k := 0; k < int(pb.count); k++ {
				dst = append(dst, DAGEdge{
					Start:      i,
					End:        i + 1,
					RawCode:    [2]byte{k1, 0},
					RawLen:     1,
					SyllableID: 0,
					Syllable:   pb.inits[k],
					IsPartial:  true,
					IsZeroInit: false,
				})
			}
			if t.AllowPartialPrefix && isTrailing {
				switch t.ZeroInitialMode {
				case config.ZeroInitialPrefixO:
					if k1 == t.ZeroInitialKey {
						var sid uint16
						syll := "o"
						if t.ZeroInitialKey != 'o' {
							syll = "a"
						}
						if dict != nil {
							sid, _ = dict.SyllableID(syll)
						}
						dst = append(dst, DAGEdge{
							Start:      i,
							End:        i + 1,
							RawCode:    [2]byte{k1, 0},
							RawLen:     1,
							SyllableID: sid,
							Syllable:   syll,
							IsPartial:  true,
							IsZeroInit: true,
						})
					}
				case config.ZeroInitialXiaohe:
					if k1 == 'a' || k1 == 'e' || k1 == 'o' {
						var syll string
						switch k1 {
						case 'a':
							syll = "a"
						case 'e':
							syll = "e"
						case 'o':
							syll = "o"
						}
						var sid uint16
						if dict != nil {
							sid, _ = dict.SyllableID(syll)
						}
						dst = append(dst, DAGEdge{
							Start:      i,
							End:        i + 1,
							RawCode:    [2]byte{k1, 0},
							RawLen:     1,
							SyllableID: sid,
							Syllable:   syll,
							IsPartial:  true,
							IsZeroInit: true,
						})
					}
				}
			}
		}
	}
	return dst
}

// SegmentGreedy extracts a default greedy syllable segmentation from edges
// (preferring 2-char exact edges over 1-char partial edges) into dst.
func SegmentGreedy(rawASCII string, edges []DAGEdge, dst []Segment) []Segment {
	dst = dst[:0]
	n := len(rawASCII)
	pos := 0
	for pos < n {
		if rawASCII[pos] == '\'' {
			pos++
			continue
		}
		var best *DAGEdge
		for i := range edges {
			e := &edges[i]
			if e.Start != pos {
				continue
			}
			if best == nil || (!e.IsPartial && best.IsPartial) || (e.IsPartial == best.IsPartial && e.RawLen > best.RawLen) {
				best = e
			}
		}
		if best != nil {
			dst = append(dst, Segment{
				RawCode:    best.RawCode,
				RawLen:     best.RawLen,
				SyllableID: best.SyllableID,
				Syllable:   best.Syllable,
				Start:      best.Start,
				End:        best.End,
				IsPartial:  best.IsPartial,
			})
			pos = best.End
			continue
		}
		// Unrecognized key fallback: single-byte unresolved segment.
		dst = append(dst, Segment{
			RawCode:   [2]byte{rawASCII[pos], 0},
			RawLen:    1,
			Start:     pos,
			End:       pos + 1,
			IsPartial: true,
		})
		pos++
	}
	return dst
}
