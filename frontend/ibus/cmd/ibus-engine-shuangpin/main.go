package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/userdb"
	"shuangpin/frontend/ibus"
)

func main() {
	var (
		ibusFlag   = flag.Bool("ibus", false, "launched by ibus-daemon")
		debugFlag  = flag.Bool("debug", false, "enable structured debug logging")
		configPath = flag.String("config", "", "path to config.json")
		dictPath   = flag.String("dict", "", "path to shuangpin.dict")
		userdbDir  = flag.String("userdb", "", "path to userdb directory")
		schemeFlag = flag.String("scheme", "", "override shuangpin scheme (ziranma, xiaohe, ms, ziguang, abc, zwzx, pyjj)")
		busAddr    = flag.String("address", "", "override IBus D-Bus address")
	)
	flag.Parse()

	debug := *debugFlag || isEnvTruthy(os.Getenv("SHUANGPIN_DEBUG"))
	logger := log.New(os.Stderr, "[ibus-engine-shuangpin] ", log.LstdFlags|log.Lmicroseconds)

	cfg := loadEngineConfig(*configPath, debug, logger)
	if *dictPath != "" {
		cfg.Paths.DictPath = *dictPath
	} else if !fileExists(cfg.Paths.DictPath) {
		if exe, err := os.Executable(); err == nil {
			cand := filepath.Join(filepath.Dir(exe), "..", "data", "shuangpin.dict")
			if fileExists(cand) {
				cfg.Paths.DictPath = cand
			}
		}
		if !fileExists(cfg.Paths.DictPath) && fileExists("data/shuangpin.dict") {
			cfg.Paths.DictPath = "data/shuangpin.dict"
		}
	}
	if *userdbDir != "" {
		cfg.Paths.UserDBPath = *userdbDir
	}
	if *schemeFlag != "" {
		if s, ok := config.GetScheme(*schemeFlag); ok {
			cfg.Scheme = s
		} else {
			logger.Printf("warning: unknown scheme %q, keeping %q", *schemeFlag, cfg.Scheme.Name)
		}
	}
	cfg.Debug = cfg.Debug || debug

	d, err := dict.Open(cfg.Paths.DictPath)
	if err != nil {
		logger.Fatalf("failed to open dictionary %q: %v", cfg.Paths.DictPath, err)
	}
	defer func() { _ = d.Close() }()

	var u core.UserDict
	if cfg.Paths.UserDBPath != "" {
		store, err := userdb.Open(cfg.Paths.UserDBPath)
		if err != nil {
			logger.Printf("warning: failed to open userdb %q: %v (continuing without userdb)", cfg.Paths.UserDBPath, err)
		} else {
			u = store
			defer func() { _ = store.Close() }()
		}
	}

	conn, err := ibus.ConnectBus(*busAddr)
	if err != nil {
		logger.Fatalf("failed to connect to IBus daemon: %v", err)
	}
	defer func() { _ = conn.Close() }()

	factory := ibus.NewFactory(conn, func(name string) (core.Engine, error) {
		if debug {
			logger.Printf("creating core.Engine for %q (scheme=%s)", name, cfg.Scheme.Name)
		}
		return core.NewEngine(cfg, core.EngineDeps{
			Dict: d,
			User: u,
		})
	}, cfg.Debug, logger)
	defer factory.Close()

	if err := factory.Export(); err != nil {
		logger.Fatalf("failed to export IBus factory: %v", err)
	}

	if err := ibus.RequestBusName(conn, ibus.BusServiceName); err != nil {
		logger.Fatalf("failed to acquire D-Bus name: %v", err)
	}

	if !*ibusFlag {
		execCmd := ""
		if exe, err := os.Executable(); err == nil && exe != "" {
			execCmd = fmt.Sprintf("%s --ibus", exe)
		}
		if err := ibus.RegisterComponentStandalone(conn, execCmd); err != nil {
			logger.Printf("warning: standalone RegisterComponent failed: %v", err)
		} else if cfg.Debug {
			logger.Printf("registered component standalone with ibus-daemon")
		}
	}

	if cfg.Debug {
		st := d.Stats()
		logger.Printf("ready (ibus=%t, scheme=%s, words=%d, entries=%d)",
			*ibusFlag, cfg.Scheme.Name, st.WordCount, st.EntryCount)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	select {
	case sig := <-sigCh:
		if cfg.Debug {
			logger.Printf("received signal %s, shutting down", sig)
		}
	case <-conn.Context().Done():
		if cfg.Debug {
			logger.Printf("IBus D-Bus connection closed, shutting down")
		}
	}
}

func loadEngineConfig(path string, debug bool, logger *log.Logger) config.Config {
	cfg := config.DefaultConfig()
	target := path
	if target == "" {
		target = cfg.Paths.ConfigPath
	}
	loaded, err := config.LoadConfig(target)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && debug {
			logger.Printf("warning: failed to load config %q: %v (using defaults)", target, err)
		}
		return cfg
	}
	return loaded
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func isEnvTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
