package acceptance_test

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shuangpin/config"
)

func TestBuiltinSchemesAllSeven(t *testing.T) {
	schemes := config.BuiltinSchemes()
	expectedIDs := []string{"ziranma", "xiaohe", "ms", "ziguang", "abc", "zwzx", "pyjj"}
	if len(schemes) != len(expectedIDs) {
		t.Fatalf("expected %d builtin schemes, got %d", len(expectedIDs), len(schemes))
	}
	for _, id := range expectedIDs {
		s, ok := schemes[id]
		if !ok {
			t.Fatalf("missing builtin scheme %q", id)
		}
		if s.Name != id {
			t.Errorf("scheme %q has Name=%q", id, s.Name)
		}
		if s.DisplayName == "" {
			t.Errorf("scheme %q has empty DisplayName", id)
		}
		if len(s.Initials) == 0 || len(s.Finals) == 0 {
			t.Errorf("scheme %q has empty Initials or Finals", id)
		}
	}

	// Verify key distinguishing rules across schemes.
	zrm := schemes["ziranma"]
	if zrm.ZeroInitialMode != config.ZeroInitialPrefixO || zrm.ZeroInitialKey != 'o' {
		t.Errorf("ziranma zero initial mismatch: mode=%v key=%c", zrm.ZeroInitialMode, zrm.ZeroInitialKey)
	}
	if zrm.Initials["zh"] != 'v' || zrm.Initials["ch"] != 'i' || zrm.Initials["sh"] != 'u' {
		t.Errorf("ziranma initials mismatch: %v", zrm.Initials)
	}
	if zrm.Finals["ing"] != 'y' || zrm.Finals["uang"] != 'd' || zrm.Finals["ai"] != 'l' || zrm.Finals["ou"] != 'b' {
		t.Errorf("ziranma finals mismatch: %v", zrm.Finals)
	}

	xh := schemes["xiaohe"]
	if xh.ZeroInitialMode != config.ZeroInitialXiaohe || xh.ZeroInitialKey != '*' {
		t.Errorf("xiaohe zero initial mismatch: mode=%v key=%c", xh.ZeroInitialMode, xh.ZeroInitialKey)
	}
	if xh.Finals["ai"] != 'd' || xh.Finals["ing"] != 'k' || xh.Finals["iang"] != 'l' || xh.Finals["uang"] != 'l' || xh.Finals["ou"] != 'z' {
		t.Errorf("xiaohe finals mismatch: %v", xh.Finals)
	}

	ms := schemes["ms"]
	if ms.ZeroInitialMode != config.ZeroInitialPrefixO || ms.ZeroInitialKey != 'o' {
		t.Errorf("ms zero initial mismatch: mode=%v key=%c", ms.ZeroInitialMode, ms.ZeroInitialKey)
	}
	if ms.Finals["ing"] != ';' || ms.Finals["ve"] != 'v' || ms.Finals["v"] != 'y' {
		t.Errorf("ms special finals mismatch: ing=%c ve=%c v=%c", ms.Finals["ing"], ms.Finals["ve"], ms.Finals["v"])
	}

	zg := schemes["ziguang"]
	if zg.Initials["ch"] != 'a' || zg.Initials["sh"] != 'i' || zg.Initials["zh"] != 'u' {
		t.Errorf("ziguang initials mismatch: %v", zg.Initials)
	}
	if zg.Finals["ing"] != ';' || zg.Finals["ang"] != 's' || zg.Finals["ue"] != 'n' {
		t.Errorf("ziguang finals mismatch: %v", zg.Finals)
	}

	abc := schemes["abc"]
	if abc.Initials["ch"] != 'e' || abc.Initials["sh"] != 'v' || abc.Initials["zh"] != 'a' {
		t.Errorf("abc initials mismatch: %v", abc.Initials)
	}
	if abc.Finals["ei"] != 'q' || abc.Finals["ian"] != 'w' || abc.Finals["ing"] != 'y' {
		t.Errorf("abc finals mismatch: %v", abc.Finals)
	}

	zw := schemes["zwzx"]
	pj := schemes["pyjj"]
	if zw.Initials["ch"] != 'u' || zw.Initials["sh"] != 'i' || zw.Initials["zh"] != 'v' {
		t.Errorf("zwzx initials mismatch: %v", zw.Initials)
	}
	if pj.Finals["er"] != 'q' || pj.Finals["ing"] != 'q' || pj.Finals["ai"] != 's' {
		t.Errorf("pyjj finals mismatch: %v", pj.Finals)
	}

	// Cross-check verbatim against /usr/share/fcitx/pinyin/sp.dat if present on host.
	if spData, err := parseFcitxSPDat("/usr/share/fcitx/pinyin/sp.dat"); err == nil {
		nameMap := map[string]string{
			"自然码":   "ziranma",
			"微软":    "ms",
			"紫光":    "ziguang",
			"智能ABC": "abc",
			"中文之星":  "zwzx",
			"拼音加加":  "pyjj",
			"小鹤":    "xiaohe",
		}
		for cnName, id := range nameMap {
			parsed, ok := spData[cnName]
			if !ok {
				t.Errorf("sp.dat missing %q", cnName)
				continue
			}
			got := schemes[id]
			if got.ZeroInitialKey != parsed.zeroKey {
				t.Errorf("%s zero key: got %c, sp.dat has %c", id, got.ZeroInitialKey, parsed.zeroKey)
			}
			if len(got.Initials) != len(parsed.initials) {
				t.Errorf("%s initials len: got %d, sp.dat %d", id, len(got.Initials), len(parsed.initials))
			}
			for k, v := range parsed.initials {
				if got.Initials[k] != v {
					t.Errorf("%s initial %q: got %c, sp.dat %c", id, k, got.Initials[k], v)
				}
			}
			if len(got.Finals) != len(parsed.finals) {
				t.Errorf("%s finals len: got %d, sp.dat %d", id, len(got.Finals), len(parsed.finals))
			}
			for k, v := range parsed.finals {
				if got.Finals[k] != v {
					t.Errorf("%s final %q: got %c, sp.dat %c", id, k, got.Finals[k], v)
				}
			}
		}
	}
}

func TestGetSchemeAliasesAndDefensiveClone(t *testing.T) {
	cases := []struct {
		query string
		want  string
	}{
		{"ziranma", "ziranma"},
		{"  XiaoHe  ", "xiaohe"},
		{"自然码", "ziranma"},
		{"小鹤", "xiaohe"},
		{"微软", "ms"},
		{"紫光", "ziguang"},
		{"智能ABC", "abc"},
		{"中文之星", "zwzx"},
		{"拼音加加", "pyjj"},
	}
	for _, tc := range cases {
		s, ok := config.GetScheme(tc.query)
		if !ok {
			t.Fatalf("GetScheme(%q) returned false", tc.query)
		}
		if s.Name != tc.want {
			t.Errorf("GetScheme(%q).Name = %q, want %q", tc.query, s.Name, tc.want)
		}
	}
	if _, ok := config.GetScheme("nonexistent-scheme"); ok {
		t.Errorf("expected GetScheme(unknown) to return false")
	}

	// Mutating returned maps must not affect subsequent GetScheme calls.
	s1, _ := config.GetScheme("ziranma")
	s1.Initials["zh"] = 'z'
	s1.Finals["ing"] = 'z'
	s2, _ := config.GetScheme("ziranma")
	if s2.Initials["zh"] != 'v' || s2.Finals["ing"] != 'y' {
		t.Fatalf("GetScheme did not defensively clone maps")
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Scheme.Name != "ziranma" {
		t.Errorf("default scheme = %q, want ziranma", cfg.Scheme.Name)
	}
	if cfg.Keymap.PageSize != 5 {
		t.Errorf("default PageSize = %d, want 5", cfg.Keymap.PageSize)
	}
	if !containsAll(cfg.Keymap.ToggleCNEN, "Shift_L", "Ctrl+Space") {
		t.Errorf("default ToggleCNEN = %v", cfg.Keymap.ToggleCNEN)
	}
	if cfg.Keymap.TogglePunc != "Ctrl+." {
		t.Errorf("default TogglePunc = %q", cfg.Keymap.TogglePunc)
	}
	if !containsAll(cfg.Keymap.PrevPageKeys, "minus", "Up", "Page_Up") {
		t.Errorf("default PrevPageKeys = %v", cfg.Keymap.PrevPageKeys)
	}
	if !containsAll(cfg.Keymap.NextPageKeys, "equal", "Down", "Page_Down") {
		t.Errorf("default NextPageKeys = %v", cfg.Keymap.NextPageKeys)
	}
	if cfg.Keymap.SelectKeys != "123456789" || cfg.Keymap.CommitKey != "space" {
		t.Errorf("default select/commit = %q / %q", cfg.Keymap.SelectKeys, cfg.Keymap.CommitKey)
	}
	if cfg.Keymap.EnterBehavior != config.EnterCommitRaw {
		t.Errorf("default EnterBehavior = %v, want EnterCommitRaw", cfg.Keymap.EnterBehavior)
	}
	if !containsAll(cfg.Keymap.DeleteUserWordKeys, "Ctrl+Delete", "Ctrl+7") {
		t.Errorf("default DeleteUserWordKeys = %v", cfg.Keymap.DeleteUserWordKeys)
	}
	if !cfg.Keymap.HalfPuncAfterNumber || !cfg.Keymap.AutoCreatePhrase || !cfg.Keymap.SendTextWhenSwitchEng {
		t.Errorf("expected HalfPuncAfterNumber, AutoCreatePhrase, SendTextWhenSwitchEng true by default")
	}
	if cfg.Decoder.MaxCandidates != 32 || cfg.Decoder.BeamWidth != 16 || cfg.Decoder.MaxWordLen != 8 {
		t.Errorf("default decoder dims = %+v", cfg.Decoder)
	}
	if !cfg.Context.PreferSurrounding || cfg.Context.RingBufferSize != 96 || cfg.Context.MaxSurroundingLen != 128 {
		t.Errorf("default context config = %+v", cfg.Context)
	}
	if cfg.Reranker.Enabled || cfg.Reranker.RerankWeight != 0.0 || cfg.Reranker.BaseWeight != 1.0 || cfg.Reranker.TopK != 16 {
		t.Errorf("default reranker config = %+v", cfg.Reranker)
	}
}

func TestDefaultPunctuationMap(t *testing.T) {
	punc := config.DefaultPunctuationMap()
	must := map[byte][2]string{
		'.':  {"。", ""},
		',':  {"，", ""},
		'?':  {"？", ""},
		'"':  {"“", "”"},
		':':  {"：", ""},
		';':  {"；", ""},
		'\'': {"‘", "’"},
		'<':  {"《", ""},
		'>':  {"》", ""},
		'\\': {"、", ""},
		'!':  {"！", ""},
		'$':  {"￥", ""},
		'^':  {"……", ""},
		'*':  {"×", ""},
		'_':  {"——", ""},
		'(':  {"（", ""},
		')':  {"）", ""},
		'[':  {"·", ""},
		']':  {"「", "」"},
		'~':  {"～", ""},
	}
	if len(punc) != len(must) {
		t.Fatalf("DefaultPunctuationMap len = %d, want %d", len(punc), len(must))
	}
	for k, want := range must {
		if got, ok := punc[k]; !ok || got != want {
			t.Errorf("punc[%q] = %v (ok=%v), want %v", k, got, ok, want)
		}
	}

	// Cross-check against /usr/share/fcitx/data/punc.mb.zh_CN if present.
	if f, err := os.Open("/usr/share/fcitx/data/punc.mb.zh_CN"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 2 || len(fields[0]) != 1 {
				continue
			}
			ch := fields[0][0]
			var want [2]string
			want[0] = fields[1]
			if len(fields) >= 3 {
				want[1] = fields[2]
			}
			if got := punc[ch]; got != want {
				t.Errorf("punc.mb.zh_CN mismatch for %q: got %v, want %v", ch, got, want)
			}
		}
	}
}

func TestLoadConfigPresetsClampingAndErrors(t *testing.T) {
	dir := t.TempDir()

	if _, err := config.LoadConfig(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatalf("expected error loading missing config file")
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(badPath); err == nil {
		t.Fatalf("expected error loading invalid json")
	}

	// Switching scheme.name to "xiaohe" should load Xiaohe's preset maps automatically.
	xhPath := filepath.Join(dir, "xiaohe.json")
	xhJSON := `{
  "scheme": {"name": "xiaohe"},
  "keymap": {"page_size": 99},
  "context": {"ring_buffer_size": 10},
  "paths": {"dict_path": "~/custom/shuangpin.dict"}
}`
	if err := os.WriteFile(xhPath, []byte(xhJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(xhPath)
	if err != nil {
		t.Fatalf("LoadConfig(xiaohe): %v", err)
	}
	if cfg.Scheme.Name != "xiaohe" || cfg.Scheme.ZeroInitialMode != config.ZeroInitialXiaohe || cfg.Scheme.Finals["ing"] != 'k' {
		t.Errorf("xiaohe preset not loaded: %+v", cfg.Scheme)
	}
	if cfg.Keymap.PageSize != 10 {
		t.Errorf("PageSize clamping failed: got %d, want 10", cfg.Keymap.PageSize)
	}
	if cfg.Context.RingBufferSize != 64 {
		t.Errorf("RingBufferSize lower clamping failed: got %d, want 64", cfg.Context.RingBufferSize)
	}
	if strings.HasPrefix(cfg.Paths.DictPath, "~/") {
		t.Errorf("DictPath ~ expansion failed: %q", cfg.Paths.DictPath)
	}

	// Upper clamping + PageSize < 1 fallback.
	clampPath := filepath.Join(dir, "clamp.json")
	clampJSON := `{
  "scheme": {"name": "ms"},
  "keymap": {"page_size": 0},
  "context": {"ring_buffer_size": 500}
}`
	if err := os.WriteFile(clampPath, []byte(clampJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := config.LoadConfig(clampPath)
	if err != nil {
		t.Fatalf("LoadConfig(clamp): %v", err)
	}
	if cfg2.Scheme.Finals["ing"] != ';' || cfg2.Scheme.Finals["ve"] != 'v' || cfg2.Scheme.Finals["v"] != 'y' {
		t.Errorf("ms preset not loaded: %+v", cfg2.Scheme)
	}
	if cfg2.Keymap.PageSize != 5 {
		t.Errorf("PageSize < 1 fallback failed: got %d, want 5", cfg2.Keymap.PageSize)
	}
	if cfg2.Context.RingBufferSize != 128 {
		t.Errorf("RingBufferSize upper clamping failed: got %d, want 128", cfg2.Context.RingBufferSize)
	}
}

func TestPhase2RerankerConfigDefaultsAndModes(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Reranker.Enabled {
		t.Errorf("default Reranker.Enabled = true, want false")
	}
	if cfg.Reranker.Mode != config.RerankerModeNoop {
		t.Errorf("default Reranker.Mode = %q, want %q", cfg.Reranker.Mode, config.RerankerModeNoop)
	}
	if cfg.Reranker.TriggerMode != config.TriggerPerKey {
		t.Errorf("default Reranker.TriggerMode = %q, want %q", cfg.Reranker.TriggerMode, config.TriggerPerKey)
	}
	if cfg.Reranker.PauseDelayMs != 80 {
		t.Errorf("default Reranker.PauseDelayMs = %d, want 80", cfg.Reranker.PauseDelayMs)
	}
	if cfg.Reranker.TimeoutMs != 10 {
		t.Errorf("default Reranker.TimeoutMs = %d, want 10", cfg.Reranker.TimeoutMs)
	}
	if cfg.Reranker.TopK != 16 {
		t.Errorf("default Reranker.TopK = %d, want 16", cfg.Reranker.TopK)
	}
	if cfg.Reranker.BaseWeight != 1.0 || cfg.Reranker.RerankWeight != 0.0 {
		t.Errorf("default Reranker weights = (%v, %v), want (1.0, 0.0)", cfg.Reranker.BaseWeight, cfg.Reranker.RerankWeight)
	}
	if cfg.Reranker.MaxFailures != 3 {
		t.Errorf("default Reranker.MaxFailures = %d, want 3", cfg.Reranker.MaxFailures)
	}
	if cfg.Reranker.CooldownMs != 2000 {
		t.Errorf("default Reranker.CooldownMs = %d, want 2000", cfg.Reranker.CooldownMs)
	}

	dir := t.TempDir()

	// Valid modes + trigger modes + normalization + ~/ expansion.
	cases := []struct {
		name        string
		json        string
		wantMode    config.RerankerMode
		wantTrigger config.RerankerTriggerMode
	}{
		{
			name: "noop_default_empty",
			json: `{"reranker": {"enabled": false, "mode": "", "trigger_mode": ""}}`,
			wantMode: config.RerankerModeNoop,
			wantTrigger: config.TriggerPerKey,
		},
		{
			name: "c_abi_per_key",
			json: `{
  "reranker": {
    "enabled": true,
    "mode": "  C_ABI ",
    "trigger_mode": "PER_KEY",
    "timeout_ms": 8,
    "top_k": 12,
    "base_weight": 0.4,
    "rerank_weight": 0.6,
    "model_path": "~/models/reranker.bin"
  }
}`,
			wantMode:    config.RerankerModeCABI,
			wantTrigger: config.TriggerPerKey,
		},
		{
			name: "uds_http_pause",
			json: `{
  "reranker": {
    "enabled": true,
    "mode": "uds_http",
    "trigger_mode": " Pause ",
    "pause_delay_ms": 120,
    "timeout_ms": 10,
    "uds_socket": "~/run/reranker.sock",
    "http_endpoint": "http://127.0.0.1:18080/rerank",
    "max_failures": 5,
    "cooldown_ms": 3000
  }
}`,
			wantMode:    config.RerankerModeUDSHTTP,
			wantTrigger: config.TriggerPause,
		},
	}

	home, _ := os.UserHomeDir()
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name+".json")
		if err := os.WriteFile(p, []byte(tc.json), 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := config.LoadConfig(p)
		if err != nil {
			t.Fatalf("LoadConfig(%s): %v", tc.name, err)
		}
		if loaded.Reranker.Mode != tc.wantMode {
			t.Errorf("%s: Mode = %q, want %q", tc.name, loaded.Reranker.Mode, tc.wantMode)
		}
		if loaded.Reranker.TriggerMode != tc.wantTrigger {
			t.Errorf("%s: TriggerMode = %q, want %q", tc.name, loaded.Reranker.TriggerMode, tc.wantTrigger)
		}
		if tc.name == "c_abi_per_key" {
			if strings.HasPrefix(loaded.Reranker.ModelPath, "~/") {
				t.Errorf("ModelPath ~ expansion failed: %q", loaded.Reranker.ModelPath)
			}
			if home != "" && loaded.Reranker.ModelPath != filepath.Join(home, "models", "reranker.bin") {
				t.Errorf("ModelPath = %q, want under %q", loaded.Reranker.ModelPath, home)
			}
		}
		if tc.name == "uds_http_pause" {
			if strings.HasPrefix(loaded.Reranker.UDSSocket, "~/") {
				t.Errorf("UDSSocket ~ expansion failed: %q", loaded.Reranker.UDSSocket)
			}
			if home != "" && loaded.Reranker.UDSSocket != filepath.Join(home, "run", "reranker.sock") {
				t.Errorf("UDSSocket = %q, want under %q", loaded.Reranker.UDSSocket, home)
			}
			if loaded.Reranker.HTTPEndpoint != "http://127.0.0.1:18080/rerank" {
				t.Errorf("HTTPEndpoint = %q", loaded.Reranker.HTTPEndpoint)
			}
			if loaded.Reranker.PauseDelayMs != 120 || loaded.Reranker.MaxFailures != 5 || loaded.Reranker.CooldownMs != 3000 {
				t.Errorf("unexpected pause/fuse config: %+v", loaded.Reranker)
			}
		}
	}

	// Non-positive values clamp back to safe Phase 2 defaults.
	clampPath := filepath.Join(dir, "rerank_clamp.json")
	clampJSON := `{
  "reranker": {
    "enabled": true,
    "mode": "noop",
    "trigger_mode": "per_key",
    "pause_delay_ms": 0,
    "timeout_ms": -5,
    "top_k": 0,
    "max_failures": -1,
    "cooldown_ms": 0
  }
}`
	if err := os.WriteFile(clampPath, []byte(clampJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	clamped, err := config.LoadConfig(clampPath)
	if err != nil {
		t.Fatalf("LoadConfig(rerank_clamp): %v", err)
	}
	if clamped.Reranker.PauseDelayMs != 80 ||
		clamped.Reranker.TimeoutMs != 10 ||
		clamped.Reranker.TopK != 16 ||
		clamped.Reranker.MaxFailures != 3 ||
		clamped.Reranker.CooldownMs != 2000 {
		t.Errorf("reranker default clamping failed: %+v", clamped.Reranker)
	}

	// Invalid Mode or TriggerMode MUST return an error.
	badModePath := filepath.Join(dir, "bad_mode.json")
	if err := os.WriteFile(badModePath, []byte(`{"reranker": {"mode": "grpc"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(badModePath); err == nil {
		t.Errorf("expected LoadConfig to reject unknown reranker.mode")
	}

	badTriggerPath := filepath.Join(dir, "bad_trigger.json")
	if err := os.WriteFile(badTriggerPath, []byte(`{"reranker": {"trigger_mode": "idle_magic"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(badTriggerPath); err == nil {
		t.Errorf("expected LoadConfig to reject unknown reranker.trigger_mode")
	}
}

func containsAll(slice []string, targets ...string) bool {
	set := make(map[string]bool, len(slice))
	for _, s := range slice {
		set[s] = true
	}
	for _, t := range targets {
		if !set[t] {
			return false
		}
	}
	return true
}

type parsedSPScheme struct {
	zeroKey  byte
	initials map[string]byte
	finals   map[string]byte
}

func parseFcitxSPDat(path string) (map[string]parsedSPScheme, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	res := make(map[string]parsedSPScheme)
	var curName, section string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v := strings.TrimSpace(line[eq+1:])
		switch section {
		case "[方案]":
			if k == "方案名称" {
				curName = v
				res[curName] = parsedSPScheme{
					initials: make(map[string]byte),
					finals:   make(map[string]byte),
				}
			}
		case "[零声母标识]":
			if curName != "" && len(v) > 0 {
				s := res[curName]
				s.zeroKey = strings.ToLower(v)[0]
				res[curName] = s
			}
		case "[声母]":
			if curName != "" && len(v) > 0 {
				res[curName].initials[k] = strings.ToLower(v)[0]
			}
		case "[韵母]":
			if curName != "" && len(v) > 0 {
				res[curName].finals[k] = strings.ToLower(v)[0]
			}
		}
	}
	return res, sc.Err()
}
