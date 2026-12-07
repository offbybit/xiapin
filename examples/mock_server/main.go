package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

func main() {
	var (
		udsPath    = flag.String("uds", "", "Unix domain socket path to listen on (e.g. /tmp/shuangpin_rerank.sock)")
		httpAddr   = flag.String("http", "", "HTTP address to listen on (e.g. 127.0.0.1:18080)")
		delay      = flag.Duration("delay", 0, "Artificial response delay for fault injection (e.g. 50ms)")
		failRate   = flag.Float64("fail-rate", 0, "Artificial failure injection rate [0.0, 1.0]")
		failStatus = flag.Int("status", http.StatusInternalServerError, "HTTP status code for injected failures")
		modelName  = flag.String("model", "mock-reranker", "Model name reported in responses")
	)
	flag.Parse()

	if *udsPath == "" && *httpAddr == "" {
		*httpAddr = "127.0.0.1:18080"
	}

	handler := NewHandler(ServerOptions{
		Delay:      *delay,
		FailRate:   *failRate,
		FailStatus: *failStatus,
		ModelName:  *modelName,
	})

	var listeners []net.Listener
	var servers []*http.Server

	if *udsPath != "" {
		if err := os.MkdirAll(filepath.Dir(*udsPath), 0o755); err != nil {
			log.Fatalf("mkdir uds dir: %v", err)
		}
		_ = os.Remove(*udsPath)
		ln, err := net.Listen("unix", *udsPath)
		if err != nil {
			log.Fatalf("listen unix %s: %v", *udsPath, err)
		}
		listeners = append(listeners, ln)
		servers = append(servers, &http.Server{Handler: handler})
		log.Printf("mock_server listening on unix://%s (delay=%s fail_rate=%.2f)", *udsPath, *delay, *failRate)
	}

	if *httpAddr != "" {
		ln, err := net.Listen("tcp", *httpAddr)
		if err != nil {
			for _, l := range listeners {
				_ = l.Close()
			}
			log.Fatalf("listen tcp %s: %v", *httpAddr, err)
		}
		listeners = append(listeners, ln)
		servers = append(servers, &http.Server{Handler: handler})
		log.Printf("mock_server listening on http://%s (delay=%s fail_rate=%.2f)", ln.Addr().String(), *delay, *failRate)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, len(servers))
	var wg sync.WaitGroup
	for i := range servers {
		srv := servers[i]
		ln := listeners[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
	case err := <-errCh:
		fmt.Fprintf(os.Stderr, "server error: %v\n", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(shutdownCtx)
	}
	wg.Wait()
	if *udsPath != "" {
		_ = os.Remove(*udsPath)
	}
}
