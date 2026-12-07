package core

import (
	"fmt"
	"strings"
	"time"

	"shuangpin/config"
	"shuangpin/core/reranker"
	"shuangpin/core/reranker/cabi"
	"shuangpin/core/reranker/uds"
)

func normalizeRerankerMode(m config.RerankerMode) config.RerankerMode {
	norm := config.RerankerMode(strings.ToLower(strings.TrimSpace(string(m))))
	if norm == "" {
		return config.RerankerModeNoop
	}
	return norm
}

func normalizeTriggerMode(t config.RerankerTriggerMode) config.RerankerTriggerMode {
	norm := config.RerankerTriggerMode(strings.ToLower(strings.TrimSpace(string(t))))
	if norm == "" {
		return config.TriggerPerKey
	}
	return norm
}

func validateRerankerConfig(cfg config.RerankerConfig) error {
	mode := normalizeRerankerMode(cfg.Mode)
	switch mode {
	case config.RerankerModeNoop, config.RerankerModeCABI, config.RerankerModeUDSHTTP:
	default:
		return fmt.Errorf("invalid reranker.mode %q: must be one of %q, %q, %q",
			cfg.Mode, config.RerankerModeNoop, config.RerankerModeCABI, config.RerankerModeUDSHTTP)
	}
	trig := normalizeTriggerMode(cfg.TriggerMode)
	switch trig {
	case config.TriggerPerKey, config.TriggerPause:
	default:
		return fmt.Errorf("invalid reranker.trigger_mode %q: must be one of %q, %q",
			cfg.TriggerMode, config.TriggerPerKey, config.TriggerPause)
	}
	return nil
}

func fuseConfigFromRerankerConfig(cfg config.RerankerConfig, ownsBackend bool) reranker.FuseConfig {
	timeoutMs := cfg.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 10
	}
	maxFailures := cfg.MaxFailures
	if maxFailures <= 0 {
		maxFailures = 3
	}
	cooldownMs := cfg.CooldownMs
	if cooldownMs <= 0 {
		cooldownMs = 2000
	}
	return reranker.FuseConfig{
		Timeout:     time.Duration(timeoutMs) * time.Millisecond,
		MaxFailures: maxFailures,
		Cooldown:    time.Duration(cooldownMs) * time.Millisecond,
		OwnsBackend: ownsBackend,
	}
}

// buildReranker constructs the configured reranker backend wrapped in FuseReranker.
// The returned bool is true when an owned backend + FuseReranker was constructed and
// must be closed by the engine.
func buildReranker(cfg config.RerankerConfig) (reranker.Reranker, bool, error) {
	mode := normalizeRerankerMode(cfg.Mode)
	if !cfg.Enabled || mode == config.RerankerModeNoop {
		return reranker.NoopReranker{}, false, nil
	}

	switch mode {
	case config.RerankerModeCABI:
		backend, err := cabi.New(cabi.Config{
			ModelPath: cfg.ModelPath,
		})
		if err != nil {
			return nil, false, err
		}
		fuse := reranker.NewFuseReranker(backend, fuseConfigFromRerankerConfig(cfg, true))
		return fuse, true, nil

	case config.RerankerModeUDSHTTP:
		backend, err := uds.New(uds.Config{
			UDSSocket:    cfg.UDSSocket,
			HTTPEndpoint: cfg.HTTPEndpoint,
		})
		if err != nil {
			return nil, false, err
		}
		fuse := reranker.NewFuseReranker(backend, fuseConfigFromRerankerConfig(cfg, true))
		return fuse, true, nil

	default:
		return nil, false, fmt.Errorf("invalid reranker.mode %q: must be one of %q, %q, %q",
			cfg.Mode, config.RerankerModeNoop, config.RerankerModeCABI, config.RerankerModeUDSHTTP)
	}
}
