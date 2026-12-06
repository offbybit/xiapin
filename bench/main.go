package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"shuangpin/config"
)

func defaultDictPath() string {
	if _, err := os.Stat("data/shuangpin.dict"); err == nil {
		return "data/shuangpin.dict"
	}
	return config.DefaultConfig().Paths.DictPath
}

func main() {
	dictPath := flag.String("dict", "", "path to compiled shuangpin.dict binary dictionary")
	scheme := flag.String("scheme", "ziranma", "shuangpin scheme name")
	iters := flag.Int("iters", 20, "number of corpus iterations for latency distribution")
	asJSON := flag.Bool("json", false, "output Phase 1 report as JSON")
	flag.Parse()

	resolvedDict := *dictPath
	if resolvedDict == "" {
		resolvedDict = defaultDictPath()
	}

	report, err := runPhase1Suite(BenchConfig{
		DictPath:     resolvedDict,
		Scheme:       *scheme,
		LatencyIters: *iters,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench error: %v\n", err)
		os.Exit(1)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "json encode error: %v\n", err)
			os.Exit(1)
		}
	} else {
		fmt.Print(formatPhase1Report(report))
	}

	if !report.AllPassed {
		os.Exit(1)
	}
}
