package uds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"shuangpin/core/reranker"
)

const (
	defaultDialTimeout = 500 * time.Millisecond
	defaultMaxBodySize = 4 << 20 // 4 MiB
)

var (
	ErrInvalidConfig   = errors.New("uds: either UDSSocket or HTTPEndpoint must be set")
	ErrClosed          = errors.New("uds: client closed")
	ErrInvalidResponse = errors.New("uds: invalid response")
	ErrInvalidScore    = errors.New("uds: invalid score (NaN or Inf)")
)

// Config configures the Unix Domain Socket / local HTTP JSON reranker client.
type Config struct {
	UDSSocket      string
	HTTPEndpoint   string
	DialTimeout    time.Duration
	RequestTimeout time.Duration
}

type wireCandidate struct {
	Index       int     `json:"index"`
	Text        string  `json:"text"`
	SyllableKey string  `json:"syllable_key"`
	BaseScore   float64 `json:"base_score"`
	LMScore     float64 `json:"lm_score"`
	UserScore   float64 `json:"user_score"`
}

type wireRequest struct {
	ContextPrefix string          `json:"context_prefix"`
	RawInput      string          `json:"raw_input"`
	SyllableKey   string          `json:"syllable_key"`
	TopK          int             `json:"top_k"`
	Candidates    []wireCandidate `json:"candidates"`
}

type wireScore struct {
	Index      int     `json:"index"`
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
}

type wireResponse struct {
	Scores    []wireScore `json:"scores"`
	Model     string      `json:"model"`
	LatencyUs float64     `json:"latency_us"`
}

// Client implements reranker.Reranker over UDS or local HTTP/1.1 JSON with pooling.
type Client struct {
	endpoint       string
	requestTimeout time.Duration
	transport      *http.Transport
	httpClient     *http.Client
	closed         atomic.Bool
}

var _ reranker.Reranker = (*Client)(nil)

// New constructs a pooled UDS or HTTP reranker client.
func New(cfg Config) (*Client, error) {
	udsSocket := strings.TrimSpace(cfg.UDSSocket)
	httpEndpoint := strings.TrimSpace(cfg.HTTPEndpoint)
	if udsSocket == "" && httpEndpoint == "" {
		return nil, ErrInvalidConfig
	}

	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}

	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	var tr *http.Transport
	var targetURL string

	if udsSocket != "" {
		path := "/rerank"
		if httpEndpoint != "" {
			if strings.HasPrefix(httpEndpoint, "/") {
				path = httpEndpoint
			} else if u, err := url.Parse(httpEndpoint); err == nil && u.Path != "" && u.Path != "/" {
				path = u.Path
			}
		}
		targetURL = "http://localhost" + path
		tr = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", udsSocket)
			},
			MaxIdleConns:        8,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		}
	} else {
		u, err := url.Parse(httpEndpoint)
		if err != nil {
			return nil, fmt.Errorf("uds: invalid http_endpoint %q: %w", httpEndpoint, err)
		}
		if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("uds: invalid http_endpoint %q: must include http/https scheme and host", httpEndpoint)
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/rerank"
		}
		targetURL = u.String()
		tr = &http.Transport{
			DialContext:         dialer.DialContext,
			MaxIdleConns:        8,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		}
	}

	return &Client{
		endpoint:       targetURL,
		requestTimeout: cfg.RequestTimeout,
		transport:      tr,
		httpClient: &http.Client{
			Transport: tr,
		},
	}, nil
}

func (c *Client) Name() string {
	return "uds_http"
}

func (c *Client) Rerank(ctx context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	if c.closed.Load() {
		return dst[:0], ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return dst[:0], err
	}
	if len(req.Candidates) == 0 {
		return dst[:0], nil
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if c.requestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, c.requestTimeout)
		defer cancel()
	}

	wireCands := make([]wireCandidate, len(req.Candidates))
	for i, cand := range req.Candidates {
		wireCands[i] = wireCandidate{
			Index:       cand.Index,
			Text:        cand.Text,
			SyllableKey: cand.SyllableKey,
			BaseScore:   cand.BaseScore,
			LMScore:     cand.LMScore,
			UserScore:   cand.UserScore,
		}
	}

	payload := wireRequest{
		ContextPrefix: req.ContextPrefix,
		RawInput:      req.RawInput,
		SyllableKey:   req.SyllableKey,
		TopK:          req.TopK,
		Candidates:    wireCands,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return dst[:0], fmt.Errorf("uds: marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return dst[:0], fmt.Errorf("uds: create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return dst[:0], err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxBodySize))
	if err != nil {
		return dst[:0], fmt.Errorf("uds: read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return dst[:0], fmt.Errorf("uds: unexpected status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	if len(respBytes) == 0 {
		return dst[:0], fmt.Errorf("%w: empty body", ErrInvalidResponse)
	}

	var wireResp wireResponse
	if err := json.Unmarshal(respBytes, &wireResp); err != nil {
		return dst[:0], fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	if wireResp.Scores == nil {
		return dst[:0], fmt.Errorf("%w: missing scores field", ErrInvalidResponse)
	}

	dst = dst[:0]
	for _, s := range wireResp.Scores {
		if math.IsNaN(s.Score) || math.IsInf(s.Score, 0) || math.IsNaN(s.Confidence) || math.IsInf(s.Confidence, 0) {
			return dst[:0], ErrInvalidScore
		}
		if !candidateIndexExists(req.Candidates, s.Index) {
			continue
		}
		dst = append(dst, reranker.RerankScore{
			Index:      s.Index,
			Score:      s.Score,
			Confidence: s.Confidence,
		})
	}
	return dst, nil
}

func candidateIndexExists(cands []reranker.RerankCandidate, idx int) bool {
	if idx >= 0 && idx < len(cands) && cands[idx].Index == idx {
		return true
	}
	for i := range cands {
		if cands[i].Index == idx {
			return true
		}
	}
	return false
}

// Close closes idle connections and marks the client closed.
func (c *Client) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	return nil
}
