package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"shuangpin/config"
)

func defaultDictPath() string {
	for _, candidate := range []string{"data/shuangpin.dict", "../../data/shuangpin.dict"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return config.DefaultConfig().Paths.DictPath
}

func defaultDatasetPath() string {
	for _, candidate := range []string{"bench/rerank_eval/dataset.json", "dataset.json"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "bench/rerank_eval/dataset.json"
}

func main() {
	dictPath := flag.String("dict", "", "path to compiled shuangpin.dict binary dictionary")
	datasetPath := flag.String("dataset", "", "path to context-disambiguation dataset JSON")
	scheme := flag.String("scheme", "", "shuangpin scheme name (default ziranma)")
	mode := flag.String("mode", "all", "reranker mode to evaluate: all, noop, c_abi, uds_http")
	configPath := flag.String("config", "", "optional path to config.json")
	udsSocket := flag.String("uds", "", "Unix domain socket path for uds_http mode")
	httpEndpoint := flag.String("http", "", "HTTP endpoint URL for uds_http mode")
	modelPath := flag.String("model", "", "model path for c_abi or model name for local mock server")
	timeoutMs := flag.Int("timeout-ms", 0, "hard fuse timeout in milliseconds (default 10)")
	rerankWeight := flag.Float64("rerank-weight", -1, "reranker score fusion weight (default 2.0)")
	iters := flag.Int("iters", 3, "dataset iterations for latency distribution")
	injectDelay := flag.Duration("inject-delay", 0, "artificial delay injected on auto-started local mock UDS server (e.g. 50ms)")
	poolOnly := flag.Bool("pool-only", false, "evaluate directly on explicit candidate pools without opening shuangpin.dict")
	asJSON := flag.Bool("json", false, "output structured JSON report")
	flag.Parse()

	resolvedDataset := *datasetPath
	if resolvedDataset == "" {
		resolvedDataset = defaultDatasetPath()
	}

	resolvedDict := *dictPath
	if resolvedDict == "" && !*poolOnly {
		resolvedDict = defaultDictPath()
	}

	report, err := runEvaluation(EvalConfig{
		DictPath:     resolvedDict,
		DatasetPath:  resolvedDataset,
		Scheme:       *scheme,
		Mode:         *mode,
		ConfigPath:   *configPath,
		UDSSocket:    *udsSocket,
		HTTPEndpoint: *httpEndpoint,
		ModelPath:    *modelPath,
		TimeoutMs:    *timeoutMs,
		RerankWeight: *rerankWeight,
		Iters:        *iters,
		InjectDelay:  *injectDelay,
		PoolOnly:     *poolOnly,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "rerank_eval error: %v\n", err)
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
		return
	}

	fmt.Print(formatEvalReport(report))
}
