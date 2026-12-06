package shuangpin

import (
	"fmt"
	"strings"

	"shuangpin/config"
)

const numKeys = 27 // 'a'..'z' (0..25), ';' (26)

type pairBucket struct {
	count      uint8
	sylls      [4]string
	isZeroInit [4]bool
}

func (b *pairBucket) add(syll string, zeroInit bool) {
	for i := 0; i < int(b.count); i++ {
		if b.sylls[i] == syll {
			return
		}
	}
	if int(b.count) >= len(b.sylls) {
		return
	}
	b.sylls[b.count] = syll
	b.isZeroInit[b.count] = zeroInit
	b.count++
}

type partialBucket struct {
	count uint8
	inits [4]string
}

func (b *partialBucket) add(ini string) {
	for i := 0; i < int(b.count); i++ {
		if b.inits[i] == ini {
			return
		}
	}
	if int(b.count) >= len(b.inits) {
		return
	}
	b.inits[b.count] = ini
	b.count++
}

// SchemeTable holds compiled O(1) lookup tables for a Shuangpin scheme.
// All hot-path lookups use fixed-size arrays with zero map lookups.
type SchemeTable struct {
	Name               string
	DisplayName        string
	ZeroInitialMode    config.ZeroInitialMode
	ZeroInitialKey     byte
	SingleKeyInitials  bool
	AllowPartialPrefix bool

	initialMask   [numKeys]uint32
	finalMask     [numKeys]uint64
	partialTable  [numKeys]partialBucket
	pairTable     [numKeys][numKeys]pairBucket
	zeroSelfTable [numKeys]pairBucket
	usesSemicolon bool
}

func keyToIdx(b byte) int {
	if b >= 'a' && b <= 'z' {
		return int(b - 'a')
	}
	if b >= 'A' && b <= 'Z' {
		return int(b - 'A')
	}
	if b == ';' {
		return 26
	}
	return -1
}

func normalizeKeyByte(b byte) (byte, int, bool) {
	if b >= 'A' && b <= 'Z' {
		b = b + ('a' - 'A')
	}
	idx := keyToIdx(b)
	if idx < 0 {
		return 0, -1, false
	}
	return b, idx, true
}

// CompileScheme compiles a config.ShuangpinScheme into O(1) lookup tables.
func CompileScheme(cfg config.ShuangpinScheme) (*SchemeTable, error) {
	if strings.TrimSpace(cfg.Name) == "" && len(cfg.Initials) == 0 && len(cfg.Finals) == 0 {
		return nil, fmt.Errorf("shuangpin: empty scheme")
	}

	t := &SchemeTable{
		Name:               cfg.Name,
		DisplayName:        cfg.DisplayName,
		ZeroInitialMode:    cfg.ZeroInitialMode,
		ZeroInitialKey:     cfg.ZeroInitialKey,
		SingleKeyInitials:  cfg.SingleKeyInitials,
		AllowPartialPrefix: cfg.AllowPartialPrefix,
	}
	if t.ZeroInitialMode == config.ZeroInitialPrefixO && t.ZeroInitialKey == 0 {
		t.ZeroInitialKey = 'o'
	}
	if t.ZeroInitialKey >= 'A' && t.ZeroInitialKey <= 'Z' {
		t.ZeroInitialKey += 'a' - 'A'
	}

	// 1. Build initial -> keys mapping.
	// Standard 20 single-letter consonant initials default to themselves unless remapped.
	initKeys := make(map[string][]byte, 24)
	defaultConsonants := []string{
		"b", "p", "m", "f", "d", "t", "n", "l",
		"g", "k", "h", "j", "q", "x", "r", "z", "c", "s", "y", "w",
	}
	for _, ini := range defaultConsonants {
		initKeys[ini] = []byte{ini[0]}
	}
	for rawInit, rawKey := range cfg.Initials {
		ini := strings.ToLower(strings.TrimSpace(rawInit))
		if ini == "" {
			continue
		}
		k, _, ok := normalizeKeyByte(rawKey)
		if !ok {
			return nil, fmt.Errorf("shuangpin: invalid initial key %q for %q", rawKey, rawInit)
		}
		if len(ini) == 1 {
			initKeys[ini] = []byte{k}
		} else {
			initKeys[ini] = append(initKeys[ini], k)
		}
	}

	for ini, keys := range initKeys {
		iIdx, ok := initialIndexMap[ini]
		if !ok {
			continue
		}
		for _, k := range keys {
			idx := keyToIdx(k)
			if idx < 0 {
				continue
			}
			t.initialMask[idx] |= 1 << iIdx
			t.partialTable[idx].add(ini)
		}
	}

	// 2. Build final -> keys mapping.
	// Single-letter finals a, e, i, o, u, v default to themselves unless remapped in cfg.Finals.
	finKeys := make(map[string][]byte, 40)
	for _, fin := range []string{"a", "e", "i", "o", "u", "v"} {
		finKeys[fin] = []byte{fin[0]}
	}
	overriddenSingle := make(map[string]bool, 6)
	for rawFin, rawKey := range cfg.Finals {
		fin := strings.ToLower(strings.TrimSpace(rawFin))
		if fin == "" {
			continue
		}
		k, _, ok := normalizeKeyByte(rawKey)
		if !ok {
			return nil, fmt.Errorf("shuangpin: invalid final key %q for %q", rawKey, rawFin)
		}
		if len(fin) == 1 && !overriddenSingle[fin] {
			finKeys[fin] = nil
			overriddenSingle[fin] = true
		}
		finKeys[fin] = append(finKeys[fin], k)
	}

	for fin, keys := range finKeys {
		fIdx, ok := finalIndexMap[fin]
		if !ok {
			continue
		}
		for _, k := range keys {
			idx := keyToIdx(k)
			if idx < 0 {
				continue
			}
			t.finalMask[idx] |= 1 << fIdx
		}
	}

	// 3. Populate pairTable for all (initial, final) combinations.
	for ini, iKeys := range initKeys {
		if ini == "" {
			continue
		}
		for fin, fKeys := range finKeys {
			syll, ok := CanonicalizePair(ini, fin)
			if !ok {
				continue
			}
			for _, k1 := range iKeys {
				idx1 := keyToIdx(k1)
				if idx1 < 0 {
					continue
				}
				for _, k2 := range fKeys {
					idx2 := keyToIdx(k2)
					if idx2 < 0 {
						continue
					}
					t.pairTable[idx1][idx2].add(syll, false)
				}
			}
		}
	}

	// 4. Populate zero-initial rules.
	zeroFinals := []string{
		"a", "ai", "an", "ang", "ao",
		"e", "ei", "en", "eng", "er",
		"ng", "o", "ou",
	}
	switch t.ZeroInitialMode {
	case config.ZeroInitialPrefixO:
		idx1 := keyToIdx(t.ZeroInitialKey)
		if idx1 < 0 {
			return nil, fmt.Errorf("shuangpin: invalid zero_initial_key %q", t.ZeroInitialKey)
		}
		for _, zf := range zeroFinals {
			for _, k2 := range finKeys[zf] {
				idx2 := keyToIdx(k2)
				if idx2 >= 0 {
					t.pairTable[idx1][idx2].add(zf, true)
				}
			}
		}

	case config.ZeroInitialXiaohe:
		for _, zf := range zeroFinals {
			switch len(zf) {
			case 1:
				// aa -> a, ee -> e, oo -> o
				idx := keyToIdx(zf[0])
				if idx >= 0 {
					t.pairTable[idx][idx].add(zf, true)
				}
			case 2:
				// ai, an, ao, ei, en, er, ou -> self (skip "ng" in xiaohe 2-letter self unless mapped)
				if zf == "ng" {
					continue
				}
				idx1 := keyToIdx(zf[0])
				idx2 := keyToIdx(zf[1])
				if idx1 >= 0 && idx2 >= 0 {
					t.pairTable[idx1][idx2].add(zf, true)
				}
			default:
				// ang -> ah, eng -> eg (first letter + mapped final key)
				idx1 := keyToIdx(zf[0])
				if idx1 >= 0 {
					for _, k2 := range finKeys[zf] {
						idx2 := keyToIdx(k2)
						if idx2 >= 0 {
							t.pairTable[idx1][idx2].add(zf, true)
						}
					}
				}
			}
		}

	case config.ZeroInitialSelf:
		for _, zf := range zeroFinals {
			for _, k1 := range finKeys[zf] {
				idx1 := keyToIdx(k1)
				if idx1 >= 0 {
					t.zeroSelfTable[idx1].add(zf, true)
				}
			}
			if idxZ := keyToIdx(t.ZeroInitialKey); idxZ >= 0 {
				for _, k2 := range finKeys[zf] {
					idx2 := keyToIdx(k2)
					if idx2 >= 0 {
						t.pairTable[idxZ][idx2].add(zf, true)
					}
				}
			}
		}
	}

	// 5. Check whether ';' is actively mapped in any 2-key pair or zero-self.
	for k1 := 0; k1 < numKeys; k1++ {
		if t.pairTable[k1][26].count > 0 || t.pairTable[26][k1].count > 0 {
			t.usesSemicolon = true
			break
		}
	}
	if t.zeroSelfTable[26].count > 0 {
		t.usesSemicolon = true
	}

	return t, nil
}

func (t *SchemeTable) UsesSemicolon() bool {
	return t.usesSemicolon
}

func (t *SchemeTable) InitialMask(k byte) uint32 {
	idx := keyToIdx(k)
	if idx < 0 {
		return 0
	}
	return t.initialMask[idx]
}

func (t *SchemeTable) FinalMask(k byte) uint64 {
	idx := keyToIdx(k)
	if idx < 0 {
		return 0
	}
	return t.finalMask[idx]
}

func (t *SchemeTable) IsInitialKey(k byte) bool {
	idx := keyToIdx(k)
	if idx < 0 {
		return false
	}
	return t.partialTable[idx].count > 0
}

func (t *SchemeTable) HasPair(k1, k2 byte) bool {
	idx1 := keyToIdx(k1)
	idx2 := keyToIdx(k2)
	if idx1 < 0 || idx2 < 0 {
		return false
	}
	return t.pairTable[idx1][idx2].count > 0
}

// LookupPair returns the canonical syllables for the 2-key sequence (k1, k2)
// appended into dst without map lookups.
func (t *SchemeTable) LookupPair(k1, k2 byte, dst []string) []string {
	idx1 := keyToIdx(k1)
	idx2 := keyToIdx(k2)
	if idx1 < 0 || idx2 < 0 {
		return dst
	}
	b := &t.pairTable[idx1][idx2]
	for i := 0; i < int(b.count); i++ {
		dst = append(dst, b.sylls[i])
	}
	return dst
}

// InitialsForKey appends the initial strings mapped to key k into dst.
func (t *SchemeTable) InitialsForKey(k byte, dst []string) []string {
	idx := keyToIdx(k)
	if idx < 0 {
		return dst
	}
	pb := &t.partialTable[idx]
	for i := 0; i < int(pb.count); i++ {
		dst = append(dst, pb.inits[i])
	}
	return dst
}

// AcceptsTrailingSemicolon reports whether pressing ';' at the end of rawASCII
// should extend rawASCII as a Shuangpin final rather than emitting punctuation.
func (t *SchemeTable) AcceptsTrailingSemicolon(rawASCII string) bool {
	if !t.usesSemicolon || len(rawASCII) == 0 {
		return false
	}
	last := rawASCII[len(rawASCII)-1]
	if last == '\'' || !t.HasPair(last, ';') {
		return false
	}
	// If rawASCII is already completely covered by exact 2-char syllables,
	// we are at a syllable boundary and ';' should be treated as punctuation.
	return !t.canSegmentAllExact2Char(rawASCII)
}

func (t *SchemeTable) canSegmentAllExact2Char(rawASCII string) bool {
	// Check each '\''-delimited chunk independently.
	start := 0
	for i := 0; i <= len(rawASCII); i++ {
		if i == len(rawASCII) || rawASCII[i] == '\'' {
			chunk := rawASCII[start:i]
			if len(chunk) > 0 {
				if len(chunk)%2 != 0 {
					return false
				}
				for j := 0; j < len(chunk); j += 2 {
					if !t.HasPair(chunk[j], chunk[j+1]) {
						return false
					}
				}
			}
			start = i + 1
		}
	}
	return true
}
