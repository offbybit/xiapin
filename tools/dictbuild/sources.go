package main

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	_ "github.com/mattn/go-sqlite3"

	"shuangpin/core/dict"
)

var pyzyInitials = [24]string{
	"", "b", "c", "ch", "d", "f", "g", "h",
	"j", "k", "l", "m", "n", "p", "q", "r",
	"s", "sh", "t", "w", "x", "y", "z", "zh",
}

var pyzyFinals = map[int]string{
	24: "a", 25: "ai", 26: "an", 27: "ang", 28: "ao",
	29: "e", 30: "ei", 31: "en", 32: "eng", 33: "er",
	34: "i", 35: "ia", 36: "ian", 37: "iang", 38: "iao",
	39: "ie", 40: "in", 41: "ing", 42: "iong", 43: "iu",
	44: "o", 45: "ong", 46: "ou",
	47: "u", 48: "ua", 49: "uai", 50: "uan", 51: "uang",
	52: "ue", 53: "ui", 54: "un", 55: "uo", 56: "v",
}

// PyzySyllable converts a pyzy (s, y) pair into a canonical normalized pinyin syllable.
func PyzySyllable(s, y int) (string, bool) {
	if s < 0 || s >= len(pyzyInitials) {
		return "", false
	}
	ini := pyzyInitials[s]
	switch y {
	case 0:
		switch s {
		case 11:
			return "m", true
		case 12:
			return "ng", true
		default:
			return "", false
		}
	case 11:
		if s == 7 {
			return "hm", true
		}
		return "", false
	default:
		fin, ok := pyzyFinals[y]
		if !ok {
			return "", false
		}
		if y == 52 {
			if ini == "n" || ini == "l" {
				fin = "ve"
			} else {
				fin = "ue"
			}
		} else if y == 56 {
			if ini == "n" || ini == "l" {
				fin = "v"
			} else {
				fin = "u"
			}
		}
		return dict.NormalizeSyllable(ini + fin), true
	}
}

var fcitxInitMap = map[byte]string{
	'A': "zh", 'B': "z", 'C': "y", 'D': "x", 'E': "w", 'F': "t",
	'G': "sh", 'H': "s", 'I': "r", 'J': "q", 'K': "p",
	'O': "n", 'P': "m", 'Q': "l", 'R': "k", 'S': "j", 'T': "h",
	'U': "g", 'V': "f", 'a': "d", 'b': "ch", 'c': "c", 'd': "b",
}

var fcitxZeroMap = map[string]string{
	"L ": "ou", "M ": "o", "N ": "ng", "O ": "n", "P ": "m",
	"W ": "er", "X ": "en", "Y ": "ei", "Z ": "e",
	"e ": "ao", "f ": "ang", "g ": "an", "h ": "ai", "i ": "a",
}

var fcitxFinalMap = map[byte]string{
	'A': "a", 'B': "ai", 'C': "an", 'D': "ang", 'E': "ao", 'F': "e",
	'G': "ei", 'H': "en", 'I': "eng", 'J': "i", 'K': "ia", 'L': "ian",
	'M': "iang", 'N': "iao", 'O': "ie", 'P': "in", 'Q': "ing", 'R': "iong",
	'S': "iu", 'T': "o", 'U': "ong", 'V': "ou", 'W': "u", 'X': "ua",
	'Y': "uai", 'Z': "uan", 'a': "uang", 'b': "ue", 'c': "ui", 'd': "un",
	'e': "uo", 'f': "v", 'g': "ve",
}

// FcitxCodeToSyllable converts a 2-byte fcitx PYTable code (e.g. "AA", "dW", "i ")
// into a canonical normalized pinyin syllable.
func FcitxCodeToSyllable(code string) (string, bool) {
	if len(code) != 2 {
		return "", false
	}
	if z, ok := fcitxZeroMap[code]; ok {
		return z, true
	}
	ini, ok1 := fcitxInitMap[code[0]]
	fin, ok2 := fcitxFinalMap[code[1]]
	if !ok1 || !ok2 {
		return "", false
	}
	if (ini == "n" || ini == "l") && (fin == "ue" || fin == "ve") {
		fin = "ve"
	} else if (ini == "j" || ini == "q" || ini == "x" || ini == "y") && (fin == "ue" || fin == "ve") {
		fin = "ue"
	} else if (ini == "j" || ini == "q" || ini == "x" || ini == "y") && fin == "v" {
		fin = "u"
	}
	return dict.NormalizeSyllable(ini + fin), true
}

// RawEntry is a parsed lexicon entry before merging/scoring.
type RawEntry struct {
	Phrase string
	Sylls  []string
	Freq   int
}

func openSQLiteReadOnly(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	dsn := fmt.Sprintf("file:%s?mode=ro", abs)
	return sql.Open("sqlite3", dsn)
}

// ReadPyzyDB reads py_phrase_0..15 from a pyzy SQLite database strictly read-only.
// Entries with freq < minFreq are skipped.
// If maxPerKey > 0, keeps only the top maxPerKey entries per syllable sequence (by Freq descending).
func ReadPyzyDB(dbPath string, maxPerKey int, minFreq int) ([]RawEntry, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	db, err := openSQLiteReadOnly(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'py_phrase_%'`)
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		tables = append(tables, name)
	}
	rows.Close()

	var result []RawEntry
	for _, tbl := range tables {
		var syllCount int
		if _, err := fmt.Sscanf(tbl, "py_phrase_%d", &syllCount); err != nil {
			continue
		}
		syllCount++ // py_phrase_0 has 1 syllable (s0,y0)
		if syllCount <= 0 || syllCount > 16 {
			continue
		}

		var cols strings.Builder
		cols.WriteString("phrase, freq")
		for i := 0; i < syllCount; i++ {
			fmt.Fprintf(&cols, ", s%d, y%d", i, i)
		}
		q := fmt.Sprintf("SELECT %s FROM %s", cols.String(), tbl)
		trows, err := db.Query(q)
		if err != nil {
			return nil, err
		}

		// When capping per key, group per syllable key and retain top maxPerKey.
		type smallEntry struct {
			phrase string
			freq   int
		}
		var capped map[string][]smallEntry
		if maxPerKey > 0 {
			capped = make(map[string][]smallEntry)
		}

		scanTargets := make([]any, 2+2*syllCount)
		var phrase string
		var freq int
		syInts := make([]int, 2*syllCount)
		scanTargets[0] = &phrase
		scanTargets[1] = &freq
		for i := range syInts {
			scanTargets[2+i] = &syInts[i]
		}

		for trows.Next() {
			if err := trows.Scan(scanTargets...); err != nil {
				trows.Close()
				return nil, err
			}
			if phrase == "" || freq < minFreq || !utf8.ValidString(phrase) {
				continue
			}
			sylls := make([]string, syllCount)
			valid := true
			for i := 0; i < syllCount; i++ {
				py, ok := PyzySyllable(syInts[2*i], syInts[2*i+1])
				if !ok {
					valid = false
					break
				}
				sylls[i] = py
			}
			if !valid {
				continue
			}
			if maxPerKey <= 0 {
				result = append(result, RawEntry{
					Phrase: phrase,
					Sylls:  sylls,
					Freq:   freq,
				})
				continue
			}

			key := strings.Join(sylls, " ")
			list := capped[key]
			if len(list) < maxPerKey {
				list = append(list, smallEntry{phrase: phrase, freq: freq})
				capped[key] = list
				continue
			}
			// Replace minimum if new freq is higher.
			minIdx := 0
			for i := 1; i < len(list); i++ {
				if list[i].freq < list[minIdx].freq {
					minIdx = i
				}
			}
			if freq > list[minIdx].freq {
				list[minIdx] = smallEntry{phrase: phrase, freq: freq}
				capped[key] = list
			}
		}
		trows.Close()
		if err := trows.Err(); err != nil {
			return nil, err
		}

		if maxPerKey > 0 {
			for key, list := range capped {
				sort.Slice(list, func(i, j int) bool {
					if list[i].freq != list[j].freq {
						return list[i].freq > list[j].freq
					}
					return list[i].phrase < list[j].phrase
				})
				sylls := strings.Split(key, " ")
				for _, item := range list {
					result = append(result, RawEntry{
						Phrase: item.phrase,
						Sylls:  sylls,
						Freq:   item.freq,
					})
				}
			}
		}
	}

	return result, nil
}

// ReadFcitxBase parses /usr/share/fcitx/pinyin/pybase.mb strictly read-only.
// Returns the ordered 412 pyfa syllable slice (needed by pyphrase.mb) and single-char entries.
func ReadFcitxBase(path string) ([]string, []RawEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if len(data) < 4 {
		return nil, nil, fmt.Errorf("pybase.mb truncated")
	}
	cnt := int(binary.LittleEndian.Uint32(data[0:4]))
	off := 4
	pyfa := make([]string, cnt)
	var entries []RawEntry
	for i := 0; i < cnt; i++ {
		if off+6 > len(data) {
			return nil, nil, fmt.Errorf("pybase.mb truncated at block %d", i)
		}
		code := string(data[off : off+2])
		off += 2
		py, ok := FcitxCodeToSyllable(code)
		if !ok {
			return nil, nil, fmt.Errorf("pybase.mb unknown fcitx code %q", code)
		}
		pyfa[i] = py
		hzCnt := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
		for j := 0; j < hzCnt; j++ {
			if off >= len(data) {
				return nil, nil, fmt.Errorf("pybase.mb truncated at block %d char %d", i, j)
			}
			slen := int(data[off])
			off++
			if off+slen+4 > len(data) {
				return nil, nil, fmt.Errorf("pybase.mb truncated string at block %d char %d", i, j)
			}
			hz := string(data[off : off+slen])
			off += slen
			freqIdx := int(binary.LittleEndian.Uint32(data[off : off+4]))
			off += 4
			if hz != "" && utf8.ValidString(hz) {
				entries = append(entries, RawEntry{
					Phrase: hz,
					Sylls:  []string{py},
					Freq:   freqIdx,
				})
			}
		}
	}
	if off != len(data) {
		return nil, nil, fmt.Errorf("pybase.mb trailing bytes: %d != %d", off, len(data))
	}
	return pyfa, entries, nil
}

// ReadFcitxPhrase parses /usr/share/fcitx/pinyin/pyphrase.mb strictly read-only.
func ReadFcitxPhrase(path string, pyfa []string) ([]RawEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	off := 0
	var entries []RawEntry
	for off < len(data) {
		if off+5 > len(data) {
			return nil, fmt.Errorf("pyphrase.mb truncated at offset %d", off)
		}
		pyfaIdx := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
		if pyfaIdx < 0 || pyfaIdx >= len(pyfa) {
			return nil, fmt.Errorf("pyphrase.mb invalid pyfaIdx %d", pyfaIdx)
		}
		firstSyll := pyfa[pyfaIdx]
		hzLen := int(data[off])
		off++
		if off+hzLen+4 > len(data) {
			return nil, fmt.Errorf("pyphrase.mb truncated hz at offset %d", off)
		}
		hz := string(data[off : off+hzLen])
		off += hzLen
		cnt := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
		for j := 0; j < cnt; j++ {
			if off+4 > len(data) {
				return nil, fmt.Errorf("pyphrase.mb truncated mapLen at offset %d", off)
			}
			mapLen := int(binary.LittleEndian.Uint32(data[off : off+4]))
			off += 4
			if off+mapLen+4 > len(data) {
				return nil, fmt.Errorf("pyphrase.mb truncated map at offset %d", off)
			}
			mapStr := string(data[off : off+mapLen])
			off += mapLen
			plen := int(binary.LittleEndian.Uint32(data[off : off+4]))
			off += 4
			if off+plen+4 > len(data) {
				return nil, fmt.Errorf("pyphrase.mb truncated phrase at offset %d", off)
			}
			ph := string(data[off : off+plen])
			off += plen
			idx := int(binary.LittleEndian.Uint32(data[off : off+4]))
			off += 4

			if mapLen%2 != 0 {
				continue
			}
			sylls := make([]string, 1+mapLen/2)
			sylls[0] = firstSyll
			valid := true
			for k := 0; k < mapLen; k += 2 {
				sy, ok := FcitxCodeToSyllable(mapStr[k : k+2])
				if !ok {
					valid = false
					break
				}
				sylls[1+k/2] = sy
			}
			full := hz + ph
			if valid && full != "" && utf8.ValidString(full) {
				entries = append(entries, RawEntry{
					Phrase: full,
					Sylls:  sylls,
					Freq:   idx,
				})
			}
		}
	}
	return entries, nil
}

// SunPinyinLM holds extracted unigram and bigram log-probabilities from pydict_sc.bin + lm_sc.t3g.
type SunPinyinLM struct {
	Words    []string           // sunWordID -> UTF-8 word
	Unigrams map[string]float32 // UTF-8 word -> ln P(w)
	sunLMRaw
}

// ReadSunPinyinLM reads pydict_sc.bin and lm_sc.t3g strictly read-only.
func ReadSunPinyinLM(pydictPath, lmPath string) (*SunPinyinLM, error) {
	pd, err := os.ReadFile(pydictPath)
	if err != nil {
		return nil, err
	}
	if len(pd) < 16 {
		return nil, fmt.Errorf("pydict_sc.bin truncated")
	}
	wordCount := int(binary.LittleEndian.Uint32(pd[0:4]))
	offWords := int(binary.LittleEndian.Uint32(pd[8:12]))
	if offWords < 16 || offWords >= len(pd) {
		return nil, fmt.Errorf("pydict_sc.bin invalid word offset %d", offWords)
	}

	// Decode null-terminated UTF-32-LE word strings.
	words := make([]string, 0, wordCount)
	var runeBuf []rune
	for off := offWords; off+4 <= len(pd); off += 4 {
		cp := binary.LittleEndian.Uint32(pd[off : off+4])
		if cp == 0 {
			if len(runeBuf) == 0 {
				words = append(words, "")
			} else {
				words = append(words, string(runeBuf))
				runeBuf = runeBuf[:0]
			}
		} else {
			runeBuf = append(runeBuf, rune(cp))
		}
	}

	lm, err := os.ReadFile(lmPath)
	if err != nil {
		return nil, err
	}
	if len(lm) < 24+65536*4+16384*4 {
		return nil, fmt.Errorf("lm_sc.t3g truncated")
	}
	usingLog := binary.LittleEndian.Uint32(lm[4:8])
	n0 := int(binary.LittleEndian.Uint32(lm[8:12]))
	n1 := int(binary.LittleEndian.Uint32(lm[12:16]))
	n2 := int(binary.LittleEndian.Uint32(lm[16:20]))

	offPR := 24
	offBOW := offPR + 65536*4
	offL0 := offBOW + 16384*4
	offL1 := offL0 + n0*12
	offL2 := offL1 + n1*12
	offL3 := offL2 + n2*12
	if offL3 > len(lm) {
		return nil, fmt.Errorf("lm_sc.t3g truncated tables")
	}

	prTable := make([]float32, 65536)
	for i := 0; i < 65536; i++ {
		bits := binary.LittleEndian.Uint32(lm[offPR+i*4 : offPR+i*4+4])
		val := math.Float32frombits(bits)
		if usingLog == 0 {
			if val <= 0 {
				prTable[i] = -20.0
			} else {
				prTable[i] = float32(math.Log(float64(val)))
			}
		} else {
			prTable[i] = val
		}
	}

	unigrams := make(map[string]float32, n1)
	type l1Range struct {
		prevWord string
		start    int
		end      int
	}
	var ranges []l1Range

	for i := 1; i < n1-1; i++ {
		base := offL1 + i*12
		w0 := binary.LittleEndian.Uint32(lm[base : base+4])
		w1 := binary.LittleEndian.Uint32(lm[base+4 : base+8])
		w2 := binary.LittleEndian.Uint32(lm[base+8 : base+12])

		wid := int(w0 & 0x3ffff)
		if wid <= 0 || wid >= len(words) {
			continue
		}
		word := words[wid]
		if word == "" {
			continue
		}
		lp := prTable[w1&0xffff]
		unigrams[word] = lp

		child := int((w1 >> 16) | ((w2 >> 25) << 16))
		nextBase := offL1 + (i+1)*12
		nw1 := binary.LittleEndian.Uint32(lm[nextBase+4 : nextBase+8])
		nw2 := binary.LittleEndian.Uint32(lm[nextBase+8 : nextBase+12])
		nextChild := int((nw1 >> 16) | ((nw2 >> 25) << 16))
		if nextChild > child && nextChild <= n2 {
			ranges = append(ranges, l1Range{prevWord: word, start: child, end: nextChild})
		}
	}

	// Extract L2 bigrams lazily or into slice? To keep memory lean, caller can filter via lexicon!
	// Store raw ranges/helper on SunPinyinLM? Better: attach a method ExtractBigrams(knownWords map[string]struct{}, maxBigrams int).
	res := &SunPinyinLM{
		Words:    words,
		Unigrams: unigrams,
	}
	res.rawLM = lm
	res.prTable = prTable
	res.offL2 = offL2
	res.n2 = n2
	for _, r := range ranges {
		res.l1Ranges = append(res.l1Ranges, sunL1Range{prevWord: r.prevWord, start: r.start, end: r.end})
	}
	return res, nil
}

// ExtractBigrams extracts matched bigrams where both prev and next words exist in knownWords.
// If maxBigrams > 0, keeps the top maxBigrams transitions by LogProb.
func (s *SunPinyinLM) ExtractBigrams(knownWords map[string]struct{}, maxBigrams int) []dict.BuildBigram {
	if s == nil || len(s.rawLM) == 0 {
		return nil
	}
	var out []dict.BuildBigram
	for _, r := range s.l1Ranges {
		if _, ok := knownWords[r.prevWord]; !ok {
			continue
		}
		for bi := r.start; bi < r.end; bi++ {
			base := s.offL2 + bi*12
			bw0 := binary.LittleEndian.Uint32(s.rawLM[base : base+4])
			bw1 := binary.LittleEndian.Uint32(s.rawLM[base+4 : base+8])
			bwid := int(bw0 & 0x3ffff)
			if bwid <= 0 || bwid >= len(s.Words) {
				continue
			}
			nextWord := s.Words[bwid]
			if _, ok := knownWords[nextWord]; !ok {
				continue
			}
			lp := s.prTable[bw1&0xffff]
			out = append(out, dict.BuildBigram{
				PrevText: r.prevWord,
				NextText: nextWord,
				LogProb:  lp,
			})
		}
	}
	if maxBigrams > 0 && len(out) > maxBigrams {
		sort.Slice(out, func(i, j int) bool {
			return out[i].LogProb > out[j].LogProb
		})
		out = out[:maxBigrams]
	}
	return out
}

type sunL1Range struct {
	prevWord string
	start    int
	end      int
}

type sunLMRaw struct {
	rawLM    []byte
	prTable  []float32
	offL2    int
	n2       int
	l1Ranges []sunL1Range
}
