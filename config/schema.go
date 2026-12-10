package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type ZeroInitialMode uint8

const (
	ZeroInitialPrefixO ZeroInitialMode = iota // 'o' + final (Ziranma, MS, Ziguang, ABC, ZWZX, PYJJ)
	ZeroInitialXiaohe                         // 1-letter doubles (aa/ee/oo), 2-letter self (ai/an/...), >=3-letter first+mapped (ah/eg)
	ZeroInitialSelf                           // final key itself or mapped
)

type EnterBehavior uint8

const (
	EnterCommitRaw   EnterBehavior = iota // fcitx/sunpinyin default: Enter commits raw ASCII
	EnterCommitFirst                      // Enter commits first candidate
)

type ShuangpinScheme struct {
	Name               string          `json:"name"`                 // canonical ID: "ziranma", "xiaohe", "ms", "ziguang", "abc", "zwzx", "pyjj", or custom
	DisplayName        string          `json:"display_name"`
	ZeroInitialMode    ZeroInitialMode `json:"zero_initial_mode"`
	ZeroInitialKey     byte            `json:"zero_initial_key"`     // e.g. 'o' or '*'
	Initials           map[string]byte `json:"initials"`             // e.g. {"zh": 'v', "ch": 'i', "sh": 'u'}
	Finals             map[string]byte `json:"finals"`               // e.g. {"ai": 'l', "ing": ';', ...}
	SingleKeyInitials  bool            `json:"single_key_initials"`  // allow 1-char initial shortcut (jianpin)
	AllowPartialPrefix bool            `json:"allow_partial_prefix"` // allow incomplete last syllable prefix match
}

type KeymapConfig struct {
	PageSize              int           `json:"page_size"`                // default 5 (1..10)
	ToggleCNEN            []string      `json:"toggle_cn_en"`             // default ["Shift_L", "Shift_R", "Ctrl+Space"]
	TogglePunc            string        `json:"toggle_punc"`              // default "Ctrl+."
	ToggleFullWidth       string        `json:"toggle_full_width"`        // default ""
	PrevPageKeys          []string      `json:"prev_page_keys"`           // default ["minus", "Up", "Page_Up"]
	NextPageKeys          []string      `json:"next_page_keys"`           // default ["equal", "Down", "Page_Down"]
	SelectKeys            string        `json:"select_keys"`              // default "123456789"
	CommitKey             string        `json:"commit_key"`               // default "space"
	EnterBehavior         EnterBehavior `json:"enter_behavior"`           // default EnterCommitRaw
	DeleteUserWordKeys    []string      `json:"delete_user_word_keys"`    // default ["Ctrl+Delete", "Ctrl+7"]
	ReloadConfigKey       string        `json:"reload_config_key"`        // default "Ctrl+5"
	SendTextWhenSwitchEng bool          `json:"send_text_when_switch_eng"`// default true
	HalfPuncAfterNumber   bool          `json:"half_punc_after_number"`   // default true
	AutoCreatePhrase      bool          `json:"auto_create_phrase"`       // default true
}

type DecoderConfig struct {
	MaxCandidates   int     `json:"max_candidates"`    // default 32
	BeamWidth       int     `json:"beam_width"`        // default 16
	MaxWordLen      int     `json:"max_word_len"`      // default 8
	LMWeight        float64 `json:"lm_weight"`         // default 1.0
	BigramWeight    float64 `json:"bigram_weight"`     // default 0.85
	UserFreqWeight  float64 `json:"user_freq_weight"`  // default 1.25
	LengthPenalty   float64 `json:"length_penalty"`    // default 0.35
	ExactMatchBonus float64 `json:"exact_match_bonus"` // default 0.50
	PrefixPenalty   float64 `json:"prefix_penalty"`    // default 1.20
	OOVUnigramLogP  float64 `json:"oov_unigram_logp"`  // default -14.0
}

type ContextConfig struct {
	PreferSurrounding bool `json:"prefer_surrounding"`  // default true
	RingBufferSize    int  `json:"ring_buffer_size"`    // default 96 (clamped to 64..128)
	MaxSurroundingLen int  `json:"max_surrounding_len"` // default 128
}

type RerankerMode string

const (
	RerankerModeNoop    RerankerMode = "noop"
	RerankerModeCABI    RerankerMode = "c_abi"
	RerankerModeUDSHTTP RerankerMode = "uds_http"
)

type RerankerTriggerMode string

const (
	TriggerPerKey RerankerTriggerMode = "per_key"
	TriggerPause  RerankerTriggerMode = "pause"
)

type RerankerConfig struct {
	Enabled      bool                `json:"enabled"`        // default false in Phase 1 (noop)
	Mode         RerankerMode        `json:"mode"`           // "noop" (default), "c_abi", "uds_http"
	TriggerMode  RerankerTriggerMode `json:"trigger_mode"`   // "per_key" (default), "pause"
	PauseDelayMs int                 `json:"pause_delay_ms"` // default 80 (used when trigger_mode == "pause")
	TimeoutMs    int                 `json:"timeout_ms"`     // default 10 (hard fuse timeout ms)
	TopK         int                 `json:"top_k"`          // default 16
	BaseWeight   float64             `json:"base_weight"`    // default 1.0
	RerankWeight float64             `json:"rerank_weight"`  // default 0.0
	ModelPath    string              `json:"model_path"`     // optional model path for c_abi (~/ expanded)
	UDSSocket    string              `json:"uds_socket"`     // Unix socket path for uds_http (~/ expanded)
	HTTPEndpoint string              `json:"http_endpoint"`  // HTTP endpoint e.g. "http://127.0.0.1:18080/rerank"
	MaxFailures  int                 `json:"max_failures"`   // default 3 (circuit breaker trip threshold)
	CooldownMs   int                 `json:"cooldown_ms"`    // default 2000 (circuit breaker open cooldown ms)
}

type PredictConfig struct {
	Enabled        bool   `json:"enabled"`         // default false; show AI next-word candidates after commit
	MaxCandidates  int    `json:"max_candidates"`  // default 4
	CommitOnSpace  bool   `json:"commit_on_space"` // default true (Space commits highlighted prediction; Esc closes popup)
	SelectModifier string `json:"select_modifier"` // default "alt" ("alt" = Alt+1..N, "ctrl" = Ctrl+1..N, "none" = bare 1..N)
	Icon           string `json:"icon"`            // default "✦" (compact 1-glyph indicator, smaller than tray icon)
}

type PathsConfig struct {
	DictPath   string `json:"dict_path"`
	UserDBPath string `json:"userdb_path"`
	ConfigPath string `json:"config_path"`
	LogPath    string `json:"log_path"`
}

type Config struct {
	Scheme   ShuangpinScheme `json:"scheme"`
	Keymap   KeymapConfig    `json:"keymap"`
	Decoder  DecoderConfig   `json:"decoder"`
	Context  ContextConfig   `json:"context"`
	Reranker RerankerConfig  `json:"reranker"`
	Predict  PredictConfig   `json:"predict"`
	Paths    PathsConfig     `json:"paths"`
	Debug    bool            `json:"debug"`
}

func cloneScheme(s ShuangpinScheme) ShuangpinScheme {
	initials := make(map[string]byte, len(s.Initials))
	for k, v := range s.Initials {
		initials[k] = v
	}
	finals := make(map[string]byte, len(s.Finals))
	for k, v := range s.Finals {
		finals[k] = v
	}
	s.Initials = initials
	s.Finals = finals
	return s
}

// BuiltinSchemes returns all 7 schemes extracted from /usr/share/fcitx/pinyin/sp.dat:
// ziranma (default), xiaohe, ms, ziguang, abc, zwzx, pyjj.
func BuiltinSchemes() map[string]ShuangpinScheme {
	return map[string]ShuangpinScheme{
		"ziranma": {
			Name:               "ziranma",
			DisplayName:        "自然码",
			ZeroInitialMode:    ZeroInitialPrefixO,
			ZeroInitialKey:     'o',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'i',
				"sh": 'u',
				"zh": 'v',
			},
			Finals: map[string]byte{
				"ai":   'l',
				"an":   'j',
				"ang":  'h',
				"ao":   'k',
				"ei":   'z',
				"en":   'f',
				"eng":  'g',
				"er":   'r',
				"ia":   'w',
				"ian":  'm',
				"iang": 'd',
				"iao":  'c',
				"ie":   'x',
				"in":   'n',
				"ing":  'y',
				"iong": 's',
				"iu":   'q',
				"ng":   'g',
				"ong":  's',
				"ou":   'b',
				"ua":   'w',
				"uai":  'y',
				"uan":  'r',
				"uang": 'd',
				"ue":   't',
				"ui":   'v',
				"un":   'p',
				"ve":   't',
				"uo":   'o',
			},
		},
		"ms": {
			Name:               "ms",
			DisplayName:        "微软",
			ZeroInitialMode:    ZeroInitialPrefixO,
			ZeroInitialKey:     'o',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'i',
				"sh": 'u',
				"zh": 'v',
			},
			Finals: map[string]byte{
				"ai":   'l',
				"an":   'j',
				"ang":  'h',
				"ao":   'k',
				"ei":   'z',
				"en":   'f',
				"eng":  'g',
				"er":   'r',
				"ia":   'w',
				"ian":  'm',
				"iang": 'd',
				"iao":  'c',
				"ie":   'x',
				"in":   'n',
				"ing":  ';',
				"iong": 's',
				"iu":   'q',
				"ong":  's',
				"ou":   'b',
				"ua":   'w',
				"uai":  'y',
				"uan":  'r',
				"uang": 'd',
				"ue":   't',
				"ui":   'v',
				"un":   'p',
				"uo":   'o',
				"ve":   'v',
				"v":    'y',
			},
		},
		"ziguang": {
			Name:               "ziguang",
			DisplayName:        "紫光",
			ZeroInitialMode:    ZeroInitialPrefixO,
			ZeroInitialKey:     'o',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'a',
				"sh": 'i',
				"zh": 'u',
			},
			Finals: map[string]byte{
				"ao":   'q',
				"en":   'w',
				"an":   'r',
				"eng":  't',
				"in":   'y',
				"uai":  'y',
				"uo":   'o',
				"ai":   'p',
				"ang":  's',
				"ie":   'd',
				"ian":  'f',
				"iang": 'g',
				"uang": 'g',
				"iong": 'h',
				"ong":  'h',
				"er":   'j',
				"iu":   'j',
				"ei":   'k',
				"uan":  'l',
				"ing":  ';',
				"ou":   'z',
				"ia":   'x',
				"ua":   'x',
				"iao":  'b',
				"ue":   'n',
				"ve":   'n',
				"ui":   'n',
				"un":   'm',
			},
		},
		"abc": {
			Name:               "abc",
			DisplayName:        "智能ABC",
			ZeroInitialMode:    ZeroInitialPrefixO,
			ZeroInitialKey:     'o',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'e',
				"sh": 'v',
				"zh": 'a',
			},
			Finals: map[string]byte{
				"ei":   'q',
				"ian":  'w',
				"er":   'r',
				"iu":   'r',
				"iang": 't',
				"uang": 't',
				"ing":  'y',
				"uo":   'o',
				"uan":  'p',
				"ong":  's',
				"iong": 's',
				"ia":   'd',
				"ua":   'd',
				"en":   'f',
				"eng":  'g',
				"ang":  'h',
				"an":   'j',
				"ao":   'k',
				"ai":   'l',
				"iao":  'z',
				"ie":   'x',
				"in":   'c',
				"uai":  'c',
				"ou":   'b',
				"un":   'n',
				"ue":   'm',
				"ve":   'm',
				"ui":   'm',
			},
		},
		"zwzx": {
			Name:               "zwzx",
			DisplayName:        "中文之星",
			ZeroInitialMode:    ZeroInitialPrefixO,
			ZeroInitialKey:     'o',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'u',
				"sh": 'i',
				"zh": 'v',
			},
			Finals: map[string]byte{
				"er":   'q',
				"ing":  'q',
				"ei":   'w',
				"en":   'r',
				"eng":  't',
				"iong": 'y',
				"ong":  'y',
				"uo":   'o',
				"ou":   'p',
				"ai":   's',
				"ao":   'd',
				"an":   'f',
				"ang":  'g',
				"iang": 'h',
				"uang": 'h',
				"ian":  'j',
				"iao":  'k',
				"in":   'l',
				"un":   'z',
				"uai":  'x',
				"ue":   'x',
				"ve":   'x',
				"uan":  'c',
				"ui":   'v',
				"ia":   'b',
				"ua":   'b',
				"iu":   'n',
				"ie":   'm',
			},
		},
		"pyjj": {
			Name:               "pyjj",
			DisplayName:        "拼音加加",
			ZeroInitialMode:    ZeroInitialPrefixO,
			ZeroInitialKey:     'o',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'u',
				"sh": 'i',
				"zh": 'v',
			},
			Finals: map[string]byte{
				"er":   'q',
				"ing":  'q',
				"ei":   'w',
				"en":   'r',
				"eng":  't',
				"iong": 'y',
				"ong":  'y',
				"uo":   'o',
				"ou":   'p',
				"ai":   's',
				"ao":   'd',
				"an":   'f',
				"ang":  'g',
				"iang": 'h',
				"uang": 'h',
				"ian":  'j',
				"iao":  'k',
				"in":   'l',
				"un":   'z',
				"uai":  'x',
				"ue":   'x',
				"ve":   'x',
				"uan":  'c',
				"ui":   'v',
				"ia":   'b',
				"ua":   'b',
				"iu":   'n',
				"ie":   'm',
			},
		},
		"xiaohe": {
			Name:               "xiaohe",
			DisplayName:        "小鹤",
			ZeroInitialMode:    ZeroInitialXiaohe,
			ZeroInitialKey:     '*',
			SingleKeyInitials:  true,
			AllowPartialPrefix: true,
			Initials: map[string]byte{
				"ch": 'i',
				"sh": 'u',
				"zh": 'v',
			},
			Finals: map[string]byte{
				"ai":   'd',
				"an":   'j',
				"ang":  'h',
				"ao":   'c',
				"ei":   'w',
				"en":   'f',
				"eng":  'g',
				"ia":   'x',
				"ian":  'm',
				"iang": 'l',
				"iao":  'n',
				"ie":   'p',
				"in":   'b',
				"ing":  'k',
				"iong": 's',
				"iu":   'q',
				"ng":   'g',
				"ong":  's',
				"ou":   'z',
				"ua":   'x',
				"uai":  'k',
				"uan":  'r',
				"uang": 'l',
				"ue":   't',
				"ui":   'v',
				"un":   'y',
				"uo":   'o',
			},
		},
	}
}

func GetScheme(name string) (ShuangpinScheme, bool) {
	norm := strings.ToLower(strings.TrimSpace(name))
	switch norm {
	case "自然码":
		norm = "ziranma"
	case "小鹤":
		norm = "xiaohe"
	case "微软":
		norm = "ms"
	case "紫光":
		norm = "ziguang"
	case "智能abc":
		norm = "abc"
	case "中文之星", "zhongwenzhixing":
		norm = "zwzx"
	case "拼音加加", "pinyinjiajia":
		norm = "pyjj"
	}
	schemes := BuiltinSchemes()
	s, ok := schemes[norm]
	if !ok {
		return ShuangpinScheme{}, false
	}
	return cloneScheme(s), true
}

func DefaultConfig() Config {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	scheme, _ := GetScheme("ziranma")
	return Config{
		Scheme: scheme,
		Keymap: KeymapConfig{
			PageSize:              5,
			ToggleCNEN:            []string{"Shift_L", "Shift_R", "Ctrl+Space"},
			TogglePunc:            "Ctrl+.",
			ToggleFullWidth:       "",
			PrevPageKeys:          []string{"minus", "Up", "Page_Up"},
			NextPageKeys:          []string{"equal", "Down", "Page_Down"},
			SelectKeys:            "123456789",
			CommitKey:             "space",
			EnterBehavior:         EnterCommitRaw,
			DeleteUserWordKeys:    []string{"Ctrl+Delete", "Ctrl+7"},
			ReloadConfigKey:       "Ctrl+5",
			SendTextWhenSwitchEng: true,
			HalfPuncAfterNumber:   true,
			AutoCreatePhrase:      true,
		},
		Decoder: DecoderConfig{
			MaxCandidates:   32,
			BeamWidth:       16,
			MaxWordLen:      8,
			LMWeight:        1.0,
			BigramWeight:    0.85,
			UserFreqWeight:  1.25,
			LengthPenalty:   0.35,
			ExactMatchBonus: 0.50,
			PrefixPenalty:   1.20,
			OOVUnigramLogP:  -14.0,
		},
		Context: ContextConfig{
			PreferSurrounding: true,
			RingBufferSize:    96,
			MaxSurroundingLen: 128,
		},
		Reranker: RerankerConfig{
			Enabled:      false,
			Mode:         RerankerModeNoop,
			TriggerMode:  TriggerPerKey,
			PauseDelayMs: 80,
			TimeoutMs:    10,
			TopK:         16,
			BaseWeight:   1.0,
			RerankWeight: 0.0,
			MaxFailures:  3,
			CooldownMs:   2000,
		},
		Predict: PredictConfig{
			Enabled:        false,
			MaxCandidates:  4,
			CommitOnSpace:  true,
			SelectModifier: "alt",
			Icon:           "✦",
		},
		Paths: PathsConfig{
			DictPath:   filepath.Join(home, ".local", "share", "xiapin", "shuangpin.dict"),
			UserDBPath: filepath.Join(home, ".local", "share", "xiapin"),
			ConfigPath: filepath.Join(home, ".config", "xiapin", "config.json"),
			LogPath:    filepath.Join(home, ".local", "share", "xiapin", "xiapin.log"),
		},
		Debug: false,
	}
}

func expandHome(p string) string {
	if p == "" {
		return p
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return p
		}
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}

	// Inspect raw scheme fields so switching Scheme.Name in JSON loads that preset's
	// maps unless Initials/Finals were explicitly provided in the JSON file.
	var raw struct {
		Scheme *struct {
			Name            *string          `json:"name"`
			ZeroInitialMode *ZeroInitialMode `json:"zero_initial_mode"`
			ZeroInitialKey  *byte            `json:"zero_initial_key"`
			Initials        map[string]byte  `json:"initials"`
			Finals          map[string]byte  `json:"finals"`
		} `json:"scheme"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return cfg, err
	}
	if raw.Scheme != nil && raw.Scheme.Name != nil {
		if preset, ok := GetScheme(*raw.Scheme.Name); ok {
			if raw.Scheme.Initials == nil && raw.Scheme.Finals == nil {
				preset.SingleKeyInitials = cfg.Scheme.SingleKeyInitials
				preset.AllowPartialPrefix = cfg.Scheme.AllowPartialPrefix
				cfg.Scheme = preset
			}
		} else if raw.Scheme.Initials != nil || raw.Scheme.Finals != nil {
			cfg.Scheme.Initials = nil
			cfg.Scheme.Finals = nil
		}
	}

	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}

	if cfg.Keymap.PageSize < 1 {
		cfg.Keymap.PageSize = 5
	} else if cfg.Keymap.PageSize > 10 {
		cfg.Keymap.PageSize = 10
	}
	if cfg.Context.RingBufferSize < 64 {
		cfg.Context.RingBufferSize = 64
	} else if cfg.Context.RingBufferSize > 128 {
		cfg.Context.RingBufferSize = 128
	}
	cfg.Paths.DictPath = expandHome(cfg.Paths.DictPath)
	cfg.Paths.UserDBPath = expandHome(cfg.Paths.UserDBPath)
	cfg.Paths.ConfigPath = expandHome(cfg.Paths.ConfigPath)
	cfg.Paths.LogPath = expandHome(cfg.Paths.LogPath)

	cfg.Reranker.Mode = RerankerMode(strings.ToLower(strings.TrimSpace(string(cfg.Reranker.Mode))))
	if cfg.Reranker.Mode == "" {
		cfg.Reranker.Mode = RerankerModeNoop
	}
	switch cfg.Reranker.Mode {
	case RerankerModeNoop, RerankerModeCABI, RerankerModeUDSHTTP:
	default:
		return cfg, fmt.Errorf("invalid reranker.mode %q: must be one of %q, %q, %q",
			cfg.Reranker.Mode, RerankerModeNoop, RerankerModeCABI, RerankerModeUDSHTTP)
	}

	cfg.Reranker.TriggerMode = RerankerTriggerMode(strings.ToLower(strings.TrimSpace(string(cfg.Reranker.TriggerMode))))
	if cfg.Reranker.TriggerMode == "" {
		cfg.Reranker.TriggerMode = TriggerPerKey
	}
	switch cfg.Reranker.TriggerMode {
	case TriggerPerKey, TriggerPause:
	default:
		return cfg, fmt.Errorf("invalid reranker.trigger_mode %q: must be one of %q, %q",
			cfg.Reranker.TriggerMode, TriggerPerKey, TriggerPause)
	}

	if cfg.Reranker.TimeoutMs <= 0 {
		cfg.Reranker.TimeoutMs = 10
	}
	if cfg.Reranker.PauseDelayMs <= 0 {
		cfg.Reranker.PauseDelayMs = 80
	}
	if cfg.Reranker.TopK <= 0 {
		cfg.Reranker.TopK = 16
	}
	if cfg.Reranker.MaxFailures <= 0 {
		cfg.Reranker.MaxFailures = 3
	}
	if cfg.Reranker.CooldownMs <= 0 {
		cfg.Reranker.CooldownMs = 2000
	}
	cfg.Reranker.ModelPath = expandHome(cfg.Reranker.ModelPath)
	cfg.Reranker.UDSSocket = expandHome(cfg.Reranker.UDSSocket)

	if cfg.Predict.MaxCandidates <= 0 {
		cfg.Predict.MaxCandidates = 4
	} else if cfg.Predict.MaxCandidates > 32 {
		cfg.Predict.MaxCandidates = 32
	}
	cfg.Predict.SelectModifier = NormalizePredictSelectModifier(cfg.Predict.SelectModifier)
	if cfg.Predict.Icon == "" {
		cfg.Predict.Icon = "✦"
	}

	return cfg, nil
}

// NormalizePredictSelectModifier normalizes predict.select_modifier to "alt", "ctrl", or "none" (default "alt").
func NormalizePredictSelectModifier(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ctrl", "control":
		return "ctrl"
	case "none", "direct":
		return "none"
	default:
		return "alt"
	}
}

// SaveMenuConfig atomically updates menu-editable settings (keymap.page_size and predict.*)
// in the JSON config file at path while preserving all other user settings.
func SaveMenuConfig(path string, pageSize *int, enabled *bool, commitOnSpace *bool, maxCandidates *int, selectModifier *string) error {
	path = expandHome(strings.TrimSpace(path))
	if path == "" {
		return fmt.Errorf("config: empty path")
	}

	root := make(map[string]any)
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &root); err != nil {
			return fmt.Errorf("config: parse existing %s: %w", path, err)
		}
	}

	if pageSize != nil {
		ps := *pageSize
		if ps < 1 {
			ps = 1
		} else if ps > 10 {
			ps = 10
		}
		km, ok := root["keymap"].(map[string]any)
		if !ok || km == nil {
			km = make(map[string]any)
		}
		km["page_size"] = ps
		root["keymap"] = km
	}

	if enabled != nil || commitOnSpace != nil || maxCandidates != nil || selectModifier != nil {
		pred, ok := root["predict"].(map[string]any)
		if !ok || pred == nil {
			pred = make(map[string]any)
		}
		if enabled != nil {
			pred["enabled"] = *enabled
		}
		if commitOnSpace != nil {
			pred["commit_on_space"] = *commitOnSpace
		}
		if maxCandidates != nil {
			mc := *maxCandidates
			if mc < 1 {
				mc = 1
			} else if mc > 32 {
				mc = 32
			}
			pred["max_candidates"] = mc
		}
		if selectModifier != nil {
			pred["select_modifier"] = NormalizePredictSelectModifier(*selectModifier)
		}
		root["predict"] = pred
	}

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.json.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

// SavePredictConfig atomically updates the "predict" block in the JSON config file at path
// while preserving all other user settings. If commitOnSpace or maxCandidates is nil, the
// existing value in the file (or default) is kept untouched.
func SavePredictConfig(path string, enabled bool, commitOnSpace *bool, maxCandidates *int) error {
	return SaveMenuConfig(path, nil, &enabled, commitOnSpace, maxCandidates, nil)
}

// DefaultPunctuationMap returns the Chinese punctuation mapping extracted from
// /usr/share/fcitx/data/punc.mb.zh_CN. Unpaired entries have [1] == ""; paired
// entries alternate [0] and [1].
func DefaultPunctuationMap() map[byte][2]string {
	return map[byte][2]string{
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
}
