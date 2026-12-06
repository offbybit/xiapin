package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadRimeDictDirAndAutoAnnotate(t *testing.T) {
	dir := t.TempDir()

	charYAML := `---
name: 8105
version: "2026"
sort: by_weight
...
的	de	76938354
的	di	106917
小	xiao	1000000
红	hong	500000
书	shu	600000
大	da	2000000
模	mo	300000
型	xing	400000
`
	baseYAML := `---
name: base
version: "2026"
...
小红书	xiao hong shu	5000
`
	tencentYAML := `---
name: tencent
columns:
  - text
  - weight
...
大模型	100
我的书	100
`
	if err := os.WriteFile(filepath.Join(dir, "8105.dict.yaml"), []byte(charYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.dict.yaml"), []byte(baseYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tencent.dict.yaml"), []byte(tencentYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := ReadRimeDictDir(dir, 8)
	if err != nil {
		t.Fatalf("ReadRimeDictDir: %v", err)
	}

	foundXHS := false
	foundLLM := false
	for _, e := range entries {
		if e.Phrase == "小红书" && len(e.Sylls) == 3 && e.Sylls[0] == "xiao" && e.Sylls[1] == "hong" && e.Sylls[2] == "shu" {
			foundXHS = true
		}
		if e.Phrase == "大模型" && len(e.Sylls) == 3 && e.Sylls[0] == "da" && e.Sylls[1] == "mo" && e.Sylls[2] == "xing" {
			foundLLM = true
		}
	}
	if !foundXHS {
		t.Fatalf("expected 小红书 parsed from base.dict.yaml")
	}
	if !foundLLM {
		t.Fatalf("expected 大模型 auto-annotated from tencent.dict.yaml")
	}
}
