package main

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"shuangpin/core/dict"
)

// RimeTier identifies the dictionary tier of a Rime .dict.yaml file.
type RimeTier uint8

const (
	RimeTierNone RimeTier = iota
	RimeTierChar          // 8105.dict.yaml / 41448.dict.yaml
	RimeTierBase          // base.dict.yaml / others.dict.yaml
	RimeTierExt           // ext.dict.yaml
	RimeTierTencent       // tencent.dict.yaml (auto-annotated from char table)
)

// RimeEntry is a parsed entry from a Rime .dict.yaml file.
type RimeEntry struct {
	Phrase string
	Sylls  []string
	Weight int
	Tier   RimeTier
}

type charReading struct {
	syll   string
	weight int
}

// ReadRimeDictDir loads all supported Rime .dict.yaml files from dir (e.g. data/rime-ice).
// Order matters: character tables (8105, 41448) are loaded first to build the polyphone table
// used to auto-annotate pinyin-less dictionaries such as tencent.dict.yaml.
func ReadRimeDictDir(dir string, maxPhraseRunes int) ([]RimeEntry, error) {
	if maxPhraseRunes <= 0 {
		maxPhraseRunes = 8
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("rime dict path %q is not a directory", dir)
	}

	// Deterministic load order: char tables -> base -> others -> ext -> tencent -> any other *.dict.yaml.
	ordered := []struct {
		name string
		tier RimeTier
	}{
		{"8105.dict.yaml", RimeTierChar},
		{"41448.dict.yaml", RimeTierChar},
		{"base.dict.yaml", RimeTierBase},
		{"others.dict.yaml", RimeTierBase},
		{"ext.dict.yaml", RimeTierExt},
		{"tencent.dict.yaml", RimeTierTencent},
	}

	seenFiles := make(map[string]bool, len(ordered))
	var plan []struct {
		path string
		tier RimeTier
	}
	for _, item := range ordered {
		p := filepath.Join(dir, item.name)
		if _, err := os.Stat(p); err == nil {
			plan = append(plan, struct {
				path string
				tier RimeTier
			}{path: p, tier: item.tier})
			seenFiles[item.name] = true
		}
	}

	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var extras []string
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasSuffix(name, ".dict.yaml") && !seenFiles[name] {
			extras = append(extras, name)
		}
	}
	sort.Strings(extras)
	for _, name := range extras {
		plan = append(plan, struct {
			path string
			tier RimeTier
		}{path: filepath.Join(dir, name), tier: RimeTierExt})
	}

	if len(plan) == 0 {
		return nil, fmt.Errorf("no .dict.yaml files found in %s", dir)
	}

	charTable := make(map[rune][]charReading, 20000)
	var all []RimeEntry

	for _, item := range plan {
		if item.tier == RimeTierChar {
			entries, err := readRimeYAMLFile(item.path, item.tier, nil, maxPhraseRunes)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", item.path, err)
			}
			for _, e := range entries {
				all = append(all, e)
				if utf8.RuneCountInString(e.Phrase) == 1 && len(e.Sylls) == 1 {
					r, _ := utf8.DecodeRuneInString(e.Phrase)
					addCharReading(charTable, r, e.Sylls[0], e.Weight)
				}
			}
			continue
		}

		// Finalize pruned polyphone map before loading pinyin-less dictionaries.
		var autoTable map[rune][]string
		if item.tier == RimeTierTencent {
			autoTable = buildAutoAnnotateTable(charTable)
		}

		entries, err := readRimeYAMLFile(item.path, item.tier, autoTable, maxPhraseRunes)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", item.path, err)
		}
		all = append(all, entries...)
	}

	return all, nil
}

func addCharReading(table map[rune][]charReading, r rune, syll string, weight int) {
	list := table[r]
	for i := range list {
		if list[i].syll == syll {
			if weight > list[i].weight {
				list[i].weight = weight
			}
			table[r] = list
			return
		}
	}
	table[r] = append(list, charReading{syll: syll, weight: weight})
}

// buildAutoAnnotateTable follows rime-ice's documented 5% polyphone threshold:
// only readings with weight >= 5% of the character's max reading weight (capped at 2)
// are used to auto-annotate pinyin-less entries such as tencent.dict.yaml.
func buildAutoAnnotateTable(raw map[rune][]charReading) map[rune][]string {
	out := make(map[rune][]string, len(raw))
	for r, list := range raw {
		if len(list) == 0 {
			continue
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].weight != list[j].weight {
				return list[i].weight > list[j].weight
			}
			return list[i].syll < list[j].syll
		})
		maxW := list[0].weight
		kept := []string{list[0].syll}
		for i := 1; i < len(list) && len(kept) < 2; i++ {
			if maxW > 0 && list[i].weight*20 >= maxW {
				kept = append(kept, list[i].syll)
			}
		}
		out[r] = kept
	}
	return out
}

func readRimeYAMLFile(path string, tier RimeTier, autoTable map[rune][]string, maxPhraseRunes int) ([]RimeEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)

	inBody := false
	hasYAMLHeader := false
	textWeightOnly := false
	inColumns := false

	var out []RimeEntry
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if !inBody {
			trimmed := strings.TrimSpace(line)
			if trimmed == "---" {
				hasYAMLHeader = true
				continue
			}
			if trimmed == "..." {
				inBody = true
				continue
			}
			if hasYAMLHeader {
				if strings.HasPrefix(trimmed, "columns:") {
					inColumns = true
					continue
				}
				if inColumns {
					if strings.HasPrefix(trimmed, "-") {
						col := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
						if col == "code" {
							textWeightOnly = false
						}
					} else if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
						inColumns = false
					}
				}
				if trimmed == "- weight" && inColumns {
					// If we saw columns without code (e.g. tencent.dict.yaml: text, weight), mark textWeightOnly.
					textWeightOnly = true
				}
				continue
			}
			// Files without YAML header start immediately on first non-comment tab line.
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			inBody = true
		}

		if line == "" || line[0] == '#' {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) == 0 {
			continue
		}
		phrase := strings.TrimSpace(parts[0])
		if phrase == "" {
			continue
		}
		runeCount := utf8.RuneCountInString(phrase)
		if runeCount == 0 || runeCount > maxPhraseRunes {
			continue
		}
		// Skip non-CJK / punctuation / symbol junk (e.g. 〇〇八 or ASCII entries) in phrase dictionaries.
		if !isAllHan(phrase) {
			continue
		}

		// Determine whether this line has explicit pinyin or needs auto-annotation.
		var codeField string
		var weightField string
		if textWeightOnly {
			if len(parts) >= 2 {
				weightField = strings.TrimSpace(parts[1])
			}
		} else if len(parts) >= 3 {
			codeField = strings.TrimSpace(parts[1])
			weightField = strings.TrimSpace(parts[2])
		} else if len(parts) == 2 {
			second := strings.TrimSpace(parts[1])
			if isDigitsOnly(second) {
				weightField = second
			} else {
				codeField = second
			}
		}

		weight := 0
		if weightField != "" {
			if w, err := strconv.Atoi(weightField); err == nil && w > 0 {
				weight = w
			}
		}
		if weight == 0 {
			switch tier {
			case RimeTierBase:
				weight = 500
			case RimeTierExt:
				weight = 100
			case RimeTierTencent:
				weight = 100
			default:
				weight = 1
			}
		}

		if codeField != "" {
			sylls, ok := parseRimeSyllables(codeField)
			if !ok || len(sylls) != runeCount {
				continue
			}
			out = append(out, RimeEntry{
				Phrase: phrase,
				Sylls:  sylls,
				Weight: weight,
				Tier:   tier,
			})
			continue
		}

		// Auto-annotate using char table (e.g. tencent.dict.yaml).
		if autoTable == nil {
			continue
		}
		combos := autoAnnotatePhrase(phrase, autoTable, 4)
		for _, sylls := range combos {
			out = append(out, RimeEntry{
				Phrase: phrase,
				Sylls:  sylls,
				Weight: weight,
				Tier:   tier,
			})
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func parseRimeSyllables(code string) ([]string, bool) {
	fields := strings.Fields(code)
	if len(fields) == 0 {
		return nil, false
	}
	sylls := make([]string, 0, len(fields))
	for _, f := range fields {
		ns := dict.NormalizeSyllable(f)
		if ns == "" || len(ns) > 7 {
			return nil, false
		}
		for i := 0; i < len(ns); i++ {
			if ns[i] < 'a' || ns[i] > 'z' {
				return nil, false
			}
		}
		sylls = append(sylls, ns)
	}
	return sylls, true
}

func autoAnnotatePhrase(phrase string, table map[rune][]string, maxCombos int) [][]string {
	runes := []rune(phrase)
	perRune := make([][]string, len(runes))
	total := 1
	for i, r := range runes {
		reads := table[r]
		if len(reads) == 0 {
			return nil
		}
		perRune[i] = reads
		total *= len(reads)
	}
	// If too many polyphone combinations, fall back to primary reading only.
	if total > maxCombos {
		single := make([]string, len(runes))
		for i := range runes {
			single[i] = perRune[i][0]
		}
		return [][]string{single}
	}

	combos := make([][]string, 0, total)
	cur := make([]string, len(runes))
	var dfs func(idx int)
	dfs = func(idx int) {
		if idx == len(runes) {
			cp := make([]string, len(runes))
			copy(cp, cur)
			combos = append(combos, cp)
			return
		}
		for _, s := range perRune[idx] {
			cur[idx] = s
			dfs(idx + 1)
		}
	}
	dfs(0)
	return combos
}

func isAllHan(s string) bool {
	for _, r := range s {
		if !((r >= 0x4E00 && r <= 0x9FFF) ||
			(r >= 0x3400 && r <= 0x4DBF) ||
			(r >= 0x20000 && r <= 0x2FA1F)) {
			return false
		}
	}
	return true
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// rimeUnigramLogP maps a rime-ice frequency weight into the natural-log probability scale
// calibrated to coexist seamlessly with SunPinyin's unigram/bigram LM (~ -3.1 .. -16.5).
func rimeUnigramLogP(weight int, tier RimeTier, isSingleChar bool) float32 {
	if weight <= 0 {
		weight = 1
	}
	if isSingleChar {
		// 8105.dict.yaml uses a ~2.5B character corpus (的=76.9M, 你=1.42M).
		lp := math.Log(float64(weight) / 1.5e9)
		if lp > -3.1 {
			lp = -3.1
		}
		if lp < -17.0 {
			lp = -17.0
		}
		return float32(lp)
	}

	// Phrase weights in rime-ice:
	// - base.dict.yaml: 1 .. 19M (微信=991k, 中国=500k, 你好=333k, 双拼=10.6k, 人工智能=31.4k)
	// - ext.dict.yaml / tencent.dict.yaml: mostly 100 (modern extended & Tencent AI Lab phrases)
	lp := math.Log(float64(weight) / 5.0e8)
	switch tier {
	case RimeTierBase:
		if lp > -5.5 {
			lp = -5.5
		}
		if lp < -14.8 {
			lp = -14.8
		}
	case RimeTierExt:
		// Slight tier margin below high-freq base phrases, well above raw single-char concatenation.
		lp -= 0.4
		if lp > -9.5 {
			lp = -9.5
		}
		if lp < -15.6 {
			lp = -15.6
		}
	case RimeTierTencent:
		lp -= 0.7
		if lp > -10.5 {
			lp = -10.5
		}
		if lp < -16.0 {
			lp = -16.0
		}
	default:
		if lp < -16.0 {
			lp = -16.0
		}
	}
	return float32(lp)
}
