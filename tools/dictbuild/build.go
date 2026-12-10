package main

import (
	"fmt"
	"math"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"shuangpin/core/dict"
)

const (
	DefaultAndroidDBPath    = "/usr/share/pyzy/db/android.db"
	DefaultOpenPhraseDBPath = "/usr/share/pyzy/db/open-phrase.db"
	DefaultPyBasePath       = "/usr/share/fcitx/pinyin/pybase.mb"
	DefaultPyPhrasePath     = "/usr/share/fcitx/pinyin/pyphrase.mb"
	DefaultSunDictPath      = "/usr/lib/x86_64-linux-gnu/sunpinyin/data/pydict_sc.bin"
	DefaultSunLMPath        = "/usr/lib/x86_64-linux-gnu/sunpinyin/data/lm_sc.t3g"
	DefaultRimeDictDir      = "data/rime-ice"
)

// Options configures dictionary compilation from local host sources and optional Rime dicts.
type Options struct {
	OutPath             string
	AndroidDBPath       string
	OpenPhraseDBPath    string
	PyBasePath          string
	PyPhrasePath        string
	SunDictPath         string
	SunLMPath           string
	RimeDictDir         string
	MaxRimePhraseRunes  int
	IncludeOpenPhrase   bool
	MaxOpenPhrasePerKey int
	MinOpenPhraseFreq   int
	MaxBigrams          int
}

// DefaultOptions returns standard host paths and recommended compaction limits.
func DefaultOptions(outPath string) Options {
	return Options{
		OutPath:             outPath,
		AndroidDBPath:       DefaultAndroidDBPath,
		OpenPhraseDBPath:    DefaultOpenPhraseDBPath,
		PyBasePath:          DefaultPyBasePath,
		PyPhrasePath:        DefaultPyPhrasePath,
		SunDictPath:         DefaultSunDictPath,
		SunLMPath:           DefaultSunLMPath,
		RimeDictDir:         DefaultRimeDictDir,
		MaxRimePhraseRunes:  8,
		IncludeOpenPhrase:   true,
		MaxOpenPhrasePerKey: 16,
		MinOpenPhraseFreq:   2000,
		MaxBigrams:          600000,
	}
}

// BuildSummary summarizes compiled dictionary counts and timing.
type BuildSummary struct {
	OutPath       string
	SyllableCount uint32
	WordCount     uint32
	EntryCount    uint32
	BigramCount   uint32
	FileBytes     int64
	Elapsed       time.Duration
}

type mergedEntry struct {
	sylls        []string
	text         string
	androidFreq  int
	openFreq     int
	fcitxBaseIdx int
	rimeWeight   int
	rimeTier     RimeTier
	fromPhraseMB bool
	fromPrimary  bool
}

func betterRimeTier(a, b RimeTier) RimeTier {
	if a == RimeTierNone {
		return b
	}
	if b == RimeTierNone {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func (m *mergedEntry) readingFreq() int {
	if m.androidFreq > 0 {
		return m.androidFreq
	}
	return m.openFreq * 7680 / 9013
}

// isRenderableDictPhrase filters out CJK Extension A/B/C/D/E/F/G+ archaic ideographs
// (e.g. U+3400..U+4DBF, U+20000+) that standard Linux CJK fonts render as tofu boxes,
// while retaining the full CJK Unified Ideographs basic block (U+4E00..U+9FFF, 20,992 chars),
// Chinese zero '〇' (U+3007), middle dot '·' (U+00B7), and ASCII alphanumerics.
func isRenderableDictPhrase(phrase string) bool {
	if phrase == "" {
		return false
	}
	for _, r := range phrase {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF:
		case r == 0x3007 || r == 0x00B7:
		case (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
		default:
			return false
		}
	}
	return true
}

// Build compiles the binary SHPBIND1 dictionary at opts.OutPath.
func Build(opts Options) (*BuildSummary, error) {
	if opts.OutPath == "" {
		return nil, fmt.Errorf("dictbuild: OutPath is required")
	}
	start := time.Now()

	entries := make(map[string]*mergedEntry, 300000)
	addEntry := func(phrase string, sylls []string, update func(*mergedEntry)) {
		if len(sylls) == 0 || !isRenderableDictPhrase(phrase) {
			return
		}
		key := strings.Join(sylls, " ") + "\x00" + phrase
		m, ok := entries[key]
		if !ok {
			sc := make([]string, len(sylls))
			copy(sc, sylls)
			m = &mergedEntry{sylls: sc, text: phrase}
			entries[key] = m
		}
		update(m)
	}

	// 1. Primary Android DB
	if opts.AndroidDBPath != "" {
		rows, err := ReadPyzyDB(opts.AndroidDBPath, 0, 0)
		if err != nil {
			return nil, fmt.Errorf("dictbuild: android.db: %w", err)
		}
		for _, r := range rows {
			freq := r.Freq
			addEntry(r.Phrase, r.Sylls, func(m *mergedEntry) {
				if freq > m.androidFreq {
					m.androidFreq = freq
				}
				m.fromPrimary = true
			})
		}
	}

	// 2. Optional Open-Phrase DB (capped per syllable sequence)
	if opts.IncludeOpenPhrase && opts.OpenPhraseDBPath != "" {
		if _, err := os.Stat(opts.OpenPhraseDBPath); err == nil {
			rows, err := ReadPyzyDB(opts.OpenPhraseDBPath, opts.MaxOpenPhrasePerKey, opts.MinOpenPhraseFreq)
			if err != nil {
				return nil, fmt.Errorf("dictbuild: open-phrase.db: %w", err)
			}
			for _, r := range rows {
				freq := r.Freq
				addEntry(r.Phrase, r.Sylls, func(m *mergedEntry) {
					if freq > m.openFreq {
						m.openFreq = freq
					}
				})
			}
		}
	}

	// 3. Fcitx pybase.mb + pyphrase.mb
	if opts.PyBasePath != "" {
		pyfa, baseEntries, err := ReadFcitxBase(opts.PyBasePath)
		if err != nil {
			return nil, fmt.Errorf("dictbuild: pybase.mb: %w", err)
		}
		for _, r := range baseEntries {
			idx := r.Freq
			addEntry(r.Phrase, r.Sylls, func(m *mergedEntry) {
				if idx > m.fcitxBaseIdx {
					m.fcitxBaseIdx = idx
				}
				m.fromPrimary = true
			})
		}
		if opts.PyPhrasePath != "" {
			if _, err := os.Stat(opts.PyPhrasePath); err == nil {
				phEntries, err := ReadFcitxPhrase(opts.PyPhrasePath, pyfa)
				if err != nil {
					return nil, fmt.Errorf("dictbuild: pyphrase.mb: %w", err)
				}
				for _, r := range phEntries {
					addEntry(r.Phrase, r.Sylls, func(m *mergedEntry) {
						m.fromPhraseMB = true
						m.fromPrimary = true
					})
				}
			}
		}
	}

	// 4. Optional Rime .dict.yaml corpus (e.g. iDvel/rime-ice modern Chinese dictionaries)
	if opts.RimeDictDir != "" {
		if st, err := os.Stat(opts.RimeDictDir); err == nil && st.IsDir() {
			rimeEntries, err := ReadRimeDictDir(opts.RimeDictDir, opts.MaxRimePhraseRunes)
			if err != nil {
				return nil, fmt.Errorf("dictbuild: rime dicts (%s): %w", opts.RimeDictDir, err)
			}
			for _, r := range rimeEntries {
				w := r.Weight
				tier := r.Tier
				addEntry(r.Phrase, r.Sylls, func(m *mergedEntry) {
					if w > m.rimeWeight {
						m.rimeWeight = w
					}
					m.rimeTier = betterRimeTier(m.rimeTier, tier)
					if tier == RimeTierChar || tier == RimeTierBase {
						m.fromPrimary = true
					}
				})
			}
		}
	}

	// 5. SunPinyin Unigram & Bigram LM
	var sunLM *SunPinyinLM
	if opts.SunDictPath != "" && opts.SunLMPath != "" {
		if _, err := os.Stat(opts.SunDictPath); err == nil {
			if _, err2 := os.Stat(opts.SunLMPath); err2 == nil {
				var err error
				sunLM, err = ReadSunPinyinLM(opts.SunDictPath, opts.SunLMPath)
				if err != nil {
					return nil, fmt.Errorf("dictbuild: sunpinyin LM: %w", err)
				}
			}
		}
	}

	// Compute word-level max reading stats for polyphone calibration and unigram log-probs.
	type wordStats struct {
		maxReadingFreq int
		maxFcitxBase   int
		maxRimeWeight  int
		bestRimeTier   RimeTier
		isSingleChar   bool
		fromPrimary    bool
	}
	wStats := make(map[string]wordStats, len(entries)/2)
	knownWords := make(map[string]struct{}, len(entries)/2)
	for _, m := range entries {
		knownWords[m.text] = struct{}{}
		ws := wStats[m.text]
		if !ws.isSingleChar && utf8.RuneCountInString(m.text) == 1 {
			ws.isSingleChar = true
		}
		rf := m.readingFreq()
		if rf > ws.maxReadingFreq {
			ws.maxReadingFreq = rf
		}
		if m.fcitxBaseIdx > ws.maxFcitxBase {
			ws.maxFcitxBase = m.fcitxBaseIdx
		}
		if m.rimeWeight > ws.maxRimeWeight {
			ws.maxRimeWeight = m.rimeWeight
		}
		ws.bestRimeTier = betterRimeTier(ws.bestRimeTier, m.rimeTier)
		if m.fromPrimary {
			ws.fromPrimary = true
		}
		wStats[m.text] = ws
	}

	buildWords := make([]dict.BuildWord, 0, len(knownWords))
	wordLogP := make(map[string]float32, len(knownWords))
	for text, ws := range wStats {
		var lp float32
		hasSun := false
		var sunLP float32
		if sunLM != nil {
			sunLP, hasSun = sunLM.Unigrams[text]
		}
		if ws.maxRimeWeight > 0 {
			rimeLP := rimeUnigramLogP(ws.maxRimeWeight, ws.bestRimeTier, ws.isSingleChar)
			switch {
			case ws.isSingleChar && hasSun:
				lp = sunLP
			case hasSun && ws.bestRimeTier == RimeTierBase:
				if rimeLP > sunLP {
					lp = rimeLP
				} else {
					lp = sunLP
				}
			case hasSun:
				lp = sunLP
			default:
				lp = rimeLP
			}
		} else if hasSun {
			lp = sunLP
		} else {
			lp = fallbackUnigramLogP(ws.maxReadingFreq, ws.maxFcitxBase, ws.fromPrimary)
		}
		wordLogP[text] = lp
		var flags uint16
		if !ws.fromPrimary {
			flags |= 1 // extended/open-phrase only
		}
		buildWords = append(buildWords, dict.BuildWord{
			Text:        text,
			UnigramLogP: lp,
			Flags:       flags,
		})
	}

	buildPostings := make([]dict.BuildPosting, 0, len(entries))
	for _, m := range entries {
		ws := wStats[m.text]
		baseLP := wordLogP[m.text]
		score := baseLP
		var flags uint8
		if !m.fromPrimary {
			flags |= dict.PostingFlagExtended
		}
		if ws.maxRimeWeight > 0 {
			if m.rimeWeight > 0 && m.rimeWeight < ws.maxRimeWeight {
				ratio := float64(m.rimeWeight) / float64(ws.maxRimeWeight)
				pen := math.Log(ratio)
				if pen < -10.0 {
					pen = -10.0
				}
				score += float32(pen)
				if ws.isSingleChar && ratio < 0.002 {
					flags |= dict.PostingFlagRareReading
				}
			} else if m.rimeWeight == 0 {
				if m.androidFreq > 0 {
					if ws.maxReadingFreq > 0 && m.androidFreq < ws.maxReadingFreq {
						pen := float32(m.androidFreq-ws.maxReadingFreq) / 300.0
						if pen < -8.0 {
							pen = -8.0
						}
						score += pen
					} else {
						score -= 2.5
					}
					if ws.isSingleChar && m.androidFreq < 2000 {
						flags |= dict.PostingFlagRareReading
					}
				} else if ws.isSingleChar {
					// Legacy pybase.mb-only or zero-weight archaic secondary reading of a character
					// whose modern primary reading(s) exist in Rime (e.g. 而->neng, 不->fou, 家->jie).
					score -= 8.5
					if score > -15.5 {
						score = -15.5
					}
					flags |= dict.PostingFlagRareReading
				} else {
					score -= 5.5
				}
			}
		} else if ws.maxReadingFreq > 0 {
			rf := m.readingFreq()
			if rf > 0 && rf < ws.maxReadingFreq {
				pen := float32(rf-ws.maxReadingFreq) / 300.0
				if pen < -8.0 {
					pen = -8.0
				}
				score += pen
				if ws.isSingleChar && rf < 2000 {
					flags |= dict.PostingFlagRareReading
				}
			} else if rf == 0 {
				// Secondary reading only present in fcitx pybase/pyphrase while primary reading exists in android/open.
				if ws.isSingleChar {
					score -= 7.5
					if score > -15.5 {
						score = -15.5
					}
					flags |= dict.PostingFlagRareReading
				} else {
					score -= 5.5
				}
			}
		}
		buildPostings = append(buildPostings, dict.BuildPosting{
			Syllables: m.sylls,
			Text:      m.text,
			Score:     score,
			Flags:     flags,
		})
	}

	var buildBigrams []dict.BuildBigram
	if sunLM != nil {
		buildBigrams = sunLM.ExtractBigrams(knownWords, opts.MaxBigrams)
	}

	if err := dict.BuildFile(opts.OutPath, dict.BuildInput{
		Words:    buildWords,
		Postings: buildPostings,
		Bigrams:  buildBigrams,
	}); err != nil {
		return nil, err
	}

	d, err := dict.Open(opts.OutPath)
	if err != nil {
		return nil, err
	}
	st := d.Stats()
	_ = d.Close()

	return &BuildSummary{
		OutPath:       opts.OutPath,
		SyllableCount: st.SyllableCount,
		WordCount:     st.WordCount,
		EntryCount:    st.EntryCount,
		BigramCount:   st.BigramCount,
		FileBytes:     st.FileBytes,
		Elapsed:       time.Since(start),
	}, nil
}

func fallbackUnigramLogP(freq int, fcitxBaseIdx int, fromPrimary bool) float32 {
	var lp float64
	switch {
	case freq > 7000:
		lp = -9.5 + 5.5*(float64(freq)-7000.0)/680.0
	case freq > 0:
		lp = -16.0 + 6.5*(float64(freq)/7000.0)
	case fcitxBaseIdx > 0:
		// Characters/words absent from both lm_sc.t3g and android.db/open-phrase.db
		// are rare/variant; keep them below active vocabulary (-17.5..-15.0).
		lp = -17.5 + 2.5*(float64(fcitxBaseIdx)/27790.0)
	default:
		lp = -15.5
	}
	if !fromPrimary {
		lp -= 0.5
	}
	return float32(lp)
}
