package main

import (
	"flag"
	"fmt"
	"log"
	"os"
)

func main() {
	opts := DefaultOptions("data/shuangpin.dict")

	flag.StringVar(&opts.OutPath, "out", opts.OutPath, "output SHPBIND1 dictionary path")
	flag.BoolVar(&opts.IncludeOpenPhrase, "include-open-phrase", opts.IncludeOpenPhrase, "include open-phrase.db entries")
	flag.IntVar(&opts.MaxOpenPhrasePerKey, "max-open-phrase-per-key", opts.MaxOpenPhrasePerKey, "max open-phrase entries per syllable sequence")
	flag.IntVar(&opts.MinOpenPhraseFreq, "min-open-phrase-freq", opts.MinOpenPhraseFreq, "minimum open-phrase freq to include")
	flag.IntVar(&opts.MaxBigrams, "max-bigrams", opts.MaxBigrams, "max matched bigrams to include (0=unlimited)")
	flag.StringVar(&opts.AndroidDBPath, "android", opts.AndroidDBPath, "path to android.db")
	flag.StringVar(&opts.OpenPhraseDBPath, "open-phrase", opts.OpenPhraseDBPath, "path to open-phrase.db")
	flag.StringVar(&opts.PyBasePath, "pybase", opts.PyBasePath, "path to pybase.mb")
	flag.StringVar(&opts.PyPhrasePath, "pyphrase", opts.PyPhrasePath, "path to pyphrase.mb")
	flag.StringVar(&opts.SunDictPath, "sunpinyin-dict", opts.SunDictPath, "path to pydict_sc.bin")
	flag.StringVar(&opts.SunLMPath, "sunpinyin-lm", opts.SunLMPath, "path to lm_sc.t3g")
	flag.StringVar(&opts.RimeDictDir, "rime-dir", opts.RimeDictDir, "path to directory of Rime .dict.yaml files (optional)")
	flag.IntVar(&opts.MaxRimePhraseRunes, "max-rime-runes", opts.MaxRimePhraseRunes, "max phrase length (runes) to ingest from Rime dicts")
	flag.Parse()

	summary, err := Build(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dictbuild failed: %v\n", err)
		log.Fatal(err)
	}

	fmt.Printf("Built %s in %v\n", summary.OutPath, summary.Elapsed.Round(1e6))
	fmt.Printf("  Syllables: %d\n  Words:     %d\n  Postings:  %d\n  Bigrams:   %d\n  Size:      %.2f MiB (%d bytes)\n",
		summary.SyllableCount, summary.WordCount, summary.EntryCount, summary.BigramCount,
		float64(summary.FileBytes)/(1024*1024), summary.FileBytes)
}
