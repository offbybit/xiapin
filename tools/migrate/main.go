package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

func main() {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	defaultOut := filepath.Join(home, ".local", "share", "shuangpin")

	var fromStr string
	var src string
	var out string
	flag.StringVar(&fromStr, "from", "auto", "source format: fcitx|sunpinyin|ibus|rime|auto")
	flag.StringVar(&src, "src", "", "source user dictionary path (read-only)")
	flag.StringVar(&out, "out", defaultOut, "destination shuangpin userdb directory")
	flag.Parse()

	if src == "" {
		flag.Usage()
		os.Exit(2)
	}

	rep, err := Migrate(Options{
		From: Format(fromStr),
		Src:  src,
		Out:  out,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate failed: %v\n", err)
		log.Fatal(err)
	}

	fmt.Printf("Migrated (%s): parsed=%d unique=%d total_userdb=%d -> %s\n",
		rep.DetectedFormat, rep.ParsedEntries, rep.UniqueEntries, rep.UserDBEntries, out)
}
