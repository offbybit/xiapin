package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSavePredictConfigPreservesOtherSettings(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	initial := `{
  "scheme": { "name": "ms" },
  "keymap": { "page_size": 7 },
  "predict": { "enabled": true, "max_candidates": 14, "commit_on_space": true, "icon": "✦" }
}
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o644); err != nil {
		t.Fatalf("write initial config: %v", err)
	}

	// Toggle enabled -> false without touching commit_on_space/max_candidates/scheme/keymap
	if err := SavePredictConfig(cfgPath, false, nil, nil); err != nil {
		t.Fatalf("SavePredictConfig(false): %v", err)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Scheme.Name != "ms" || cfg.Keymap.PageSize != 7 {
		t.Fatalf("expected scheme=ms page_size=7 preserved, got %q %d", cfg.Scheme.Name, cfg.Keymap.PageSize)
	}
	if cfg.Predict.Enabled || !cfg.Predict.CommitOnSpace || cfg.Predict.MaxCandidates != 14 || cfg.Predict.Icon != "✦" {
		t.Fatalf("unexpected predict after toggle off: %+v", cfg.Predict)
	}

	// Update all three options plus page_size and select_modifier via SaveMenuConfig
	ps := 5
	en := true
	cos := false
	mc := 4
	sm := "ctrl"
	if err := SaveMenuConfig(cfgPath, &ps, &en, &cos, &mc, &sm); err != nil {
		t.Fatalf("SaveMenuConfig: %v", err)
	}
	cfg, err = LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig 2: %v", err)
	}
	if cfg.Keymap.PageSize != 5 || !cfg.Predict.Enabled || cfg.Predict.CommitOnSpace || cfg.Predict.MaxCandidates != 4 || cfg.Predict.SelectModifier != "ctrl" {
		t.Fatalf("unexpected config after SaveMenuConfig: page_size=%d predict=%+v", cfg.Keymap.PageSize, cfg.Predict)
	}
	if DefaultConfig().Predict.MaxCandidates != 4 || DefaultConfig().Predict.SelectModifier != "alt" {
		t.Fatalf("unexpected default predict config: %+v", DefaultConfig().Predict)
	}
}
