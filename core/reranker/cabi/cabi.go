//go:build cgo && cabi

package cabi

/*
#cgo CFLAGS: -std=c99 -I${SRCDIR}/../../../include
#include <stdlib.h>
#include "ime_reranker.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"shuangpin/core/reranker"
)

var (
	ErrUnavailable   = errors.New("cabi: c_abi backend unavailable (build with CGO_ENABLED=1 -tags cabi)")
	ErrClosed        = errors.New("cabi: reranker closed")
	ErrInvalidScore  = errors.New("cabi: invalid score returned by C backend")
	ErrModelMismatch = errors.New("c_abi backend already initialized with different model_path")
)

const (
	defaultInitialCandidates = 32
	defaultInitialArenaBytes = 4096
	defaultPredBufBytes      = 4096
	defaultPredMaxItems      = 64
)

var (
	initMu        sync.Mutex
	initRefs      int
	initModelPath string
)

// Config configures the C99 ABI reranker backend.
type Config struct {
	ModelPath         string
	InitialCandidates int
	InitialArenaBytes int
}

// Reranker invokes the C99 ime_rerank ABI using reusable C-heap scratch arenas.
type Reranker struct {
	mu          sync.Mutex
	closed      bool
	cArena      *C.char
	arenaCap    int
	cPtrs       **C.char
	cScores     *C.float
	candCap     int
	cPredBuf    *C.char
	predBufCap  int
	cPredScores *C.float
	predCap     int
}

var (
	_ reranker.Reranker          = (*Reranker)(nil)
	_ reranker.NextWordPredictor = (*Reranker)(nil)
)

func sanitizeString(s string) string {
	if strings.IndexByte(s, 0) < 0 {
		return s
	}
	return strings.ReplaceAll(s, "\x00", " ")
}

func normalizeModelPath(p string) string {
	p = strings.TrimSpace(sanitizeString(p))
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func copySanitized(dst []byte, s string) int {
	if strings.IndexByte(s, 0) < 0 {
		n := copy(dst, s)
		dst[n] = 0
		return n + 1
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == 0 {
			b = ' '
		}
		dst[i] = b
	}
	dst[len(s)] = 0
	return len(s) + 1
}

// New initializes (or refcounts) the C99 reranker backend and preallocates C-heap scratch buffers.
func New(cfg Config) (*Reranker, error) {
	normPath := normalizeModelPath(cfg.ModelPath)
	candCap := cfg.InitialCandidates
	if candCap <= 0 {
		candCap = defaultInitialCandidates
	}
	arenaCap := cfg.InitialArenaBytes
	if arenaCap <= 0 {
		arenaCap = defaultInitialArenaBytes
	}

	initMu.Lock()
	defer initMu.Unlock()

	if initRefs > 0 {
		if normPath != initModelPath {
			return nil, ErrModelMismatch
		}
	} else {
		var cPath *C.char
		if normPath != "" {
			cPath = C.CString(normPath)
		}
		rc := C.ime_rerank_init(cPath)
		if cPath != nil {
			C.free(unsafe.Pointer(cPath))
		}
		if rc != C.IME_RERANK_OK {
			return nil, fmt.Errorf("cabi: ime_rerank_init failed (code=%d)", int(rc))
		}
		initModelPath = normPath
	}

	cArena := (*C.char)(C.malloc(C.size_t(arenaCap)))
	cPtrs := (**C.char)(C.malloc(C.size_t(candCap) * C.size_t(unsafe.Sizeof((*C.char)(nil)))))
	cScores := (*C.float)(C.malloc(C.size_t(candCap) * C.size_t(unsafe.Sizeof(C.float(0)))))
	cPredBuf := (*C.char)(C.malloc(C.size_t(defaultPredBufBytes)))
	cPredScores := (*C.float)(C.malloc(C.size_t(defaultPredMaxItems) * C.size_t(unsafe.Sizeof(C.float(0)))))
	if cArena == nil || cPtrs == nil || cScores == nil || cPredBuf == nil || cPredScores == nil {
		if cArena != nil {
			C.free(unsafe.Pointer(cArena))
		}
		if cPtrs != nil {
			C.free(unsafe.Pointer(cPtrs))
		}
		if cScores != nil {
			C.free(unsafe.Pointer(cScores))
		}
		if cPredBuf != nil {
			C.free(unsafe.Pointer(cPredBuf))
		}
		if cPredScores != nil {
			C.free(unsafe.Pointer(cPredScores))
		}
		if initRefs == 0 {
			C.ime_rerank_free()
			initModelPath = ""
		}
		return nil, errors.New("cabi: failed to allocate C scratch buffers")
	}

	initRefs++
	return &Reranker{
		cArena:      cArena,
		arenaCap:    arenaCap,
		cPtrs:       cPtrs,
		cScores:     cScores,
		candCap:     candCap,
		cPredBuf:    cPredBuf,
		predBufCap:  defaultPredBufBytes,
		cPredScores: cPredScores,
		predCap:     defaultPredMaxItems,
	}, nil
}

func (r *Reranker) Name() string {
	return "c_abi"
}

func (r *Reranker) ensureCandCapLocked(n int) error {
	if n <= r.candCap {
		return nil
	}
	newCap := r.candCap * 2
	if newCap < n {
		newCap = n
	}
	newPtrs := (**C.char)(C.malloc(C.size_t(newCap) * C.size_t(unsafe.Sizeof((*C.char)(nil)))))
	newScores := (*C.float)(C.malloc(C.size_t(newCap) * C.size_t(unsafe.Sizeof(C.float(0)))))
	if newPtrs == nil || newScores == nil {
		if newPtrs != nil {
			C.free(unsafe.Pointer(newPtrs))
		}
		if newScores != nil {
			C.free(unsafe.Pointer(newScores))
		}
		return errors.New("cabi: failed to grow C candidate buffers")
	}
	C.free(unsafe.Pointer(r.cPtrs))
	C.free(unsafe.Pointer(r.cScores))
	r.cPtrs = newPtrs
	r.cScores = newScores
	r.candCap = newCap
	return nil
}

func (r *Reranker) ensureArenaCapLocked(needed int) error {
	if needed <= r.arenaCap {
		return nil
	}
	newCap := r.arenaCap * 2
	if newCap < needed {
		newCap = needed
	}
	newArena := (*C.char)(C.malloc(C.size_t(newCap)))
	if newArena == nil {
		return errors.New("cabi: failed to grow C string arena")
	}
	C.free(unsafe.Pointer(r.cArena))
	r.cArena = newArena
	r.arenaCap = newCap
	return nil
}

func (r *Reranker) Rerank(ctx context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return dst[:0], err
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return dst[:0], ErrClosed
	}

	n := len(req.Candidates)
	if n == 0 {
		return dst[:0], nil
	}

	if err := r.ensureCandCapLocked(n); err != nil {
		return dst[:0], err
	}

	needed := len(req.ContextPrefix) + 1
	for i := 0; i < n; i++ {
		needed += len(req.Candidates[i].Text) + 1
	}
	if err := r.ensureArenaCapLocked(needed); err != nil {
		return dst[:0], err
	}

	arena := unsafe.Slice((*byte)(unsafe.Pointer(r.cArena)), r.arenaCap)
	baseAddr := uintptr(unsafe.Pointer(r.cArena))
	ptrs := unsafe.Slice((**C.char)(unsafe.Pointer(r.cPtrs)), n)

	off := copySanitized(arena[0:], req.ContextPrefix)
	for i := 0; i < n; i++ {
		ptrs[i] = (*C.char)(unsafe.Pointer(baseAddr + uintptr(off)))
		off += copySanitized(arena[off:], req.Candidates[i].Text)
	}

	rc := C.ime_rerank(r.cArena, r.cPtrs, C.int(n), r.cScores)
	if rc != C.IME_RERANK_OK {
		return dst[:0], fmt.Errorf("cabi: ime_rerank failed (code=%d)", int(rc))
	}

	if cap(dst) >= n {
		dst = dst[:n]
	} else {
		dst = make([]reranker.RerankScore, n)
	}

	scores := unsafe.Slice((*float32)(unsafe.Pointer(r.cScores)), n)
	for i := 0; i < n; i++ {
		s := float64(scores[i])
		if math.IsNaN(s) || math.IsInf(s, 0) {
			return dst[:0], ErrInvalidScore
		}
		dst[i] = reranker.RerankScore{
			Index:      req.Candidates[i].Index,
			Score:      s,
			Confidence: 1.0,
		}
	}

	return dst, nil
}

// PredictNext invokes the C99 ime_predict_next ABI using preallocated C-heap scratch buffers.
func (r *Reranker) PredictNext(ctx context.Context, prefix string, maxPreds int, dst []reranker.Prediction) ([]reranker.Prediction, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return dst[:0], err
		}
	}
	if prefix == "" || maxPreds <= 0 {
		return dst[:0], nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return dst[:0], ErrClosed
	}

	if maxPreds > r.predCap {
		maxPreds = r.predCap
	}
	needed := len(prefix) + 1
	if err := r.ensureArenaCapLocked(needed); err != nil {
		return dst[:0], err
	}
	arena := unsafe.Slice((*byte)(unsafe.Pointer(r.cArena)), r.arenaCap)
	copySanitized(arena[0:], prefix)

	var cCount C.int
	rc := C.ime_predict_next(r.cArena, C.int(maxPreds), r.cPredBuf, C.int(r.predBufCap), r.cPredScores, &cCount)
	if rc != C.IME_RERANK_OK {
		return dst[:0], fmt.Errorf("cabi: ime_predict_next failed (code=%d)", int(rc))
	}
	cnt := int(cCount)
	if cnt <= 0 {
		return dst[:0], nil
	}
	if cnt > maxPreds {
		cnt = maxPreds
	}

	rawBuf := unsafe.Slice((*byte)(unsafe.Pointer(r.cPredBuf)), r.predBufCap)
	scores := unsafe.Slice((*float32)(unsafe.Pointer(r.cPredScores)), cnt)

	dst = dst[:0]
	pos := 0
	for i := 0; i < cnt && pos < len(rawBuf); i++ {
		end := pos
		for end < len(rawBuf) && rawBuf[end] != 0 {
			end++
		}
		if end == pos {
			break
		}
		s := float64(scores[i])
		if math.IsNaN(s) || math.IsInf(s, 0) {
			pos = end + 1
			continue
		}
		dst = append(dst, reranker.Prediction{
			Text:  string(rawBuf[pos:end]),
			Score: s,
		})
		pos = end + 1
	}
	return dst, nil
}

// Close frees per-instance C scratch buffers and decrements the shared C backend refcount.
// It synchronizes with in-flight Rerank calls via mu to prevent C-heap use-after-free.
func (r *Reranker) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	if r.cArena != nil {
		C.free(unsafe.Pointer(r.cArena))
		r.cArena = nil
	}
	if r.cPtrs != nil {
		C.free(unsafe.Pointer(r.cPtrs))
		r.cPtrs = nil
	}
	if r.cScores != nil {
		C.free(unsafe.Pointer(r.cScores))
		r.cScores = nil
	}
	if r.cPredBuf != nil {
		C.free(unsafe.Pointer(r.cPredBuf))
		r.cPredBuf = nil
	}
	if r.cPredScores != nil {
		C.free(unsafe.Pointer(r.cPredScores))
		r.cPredScores = nil
	}
	r.arenaCap = 0
	r.candCap = 0
	r.predBufCap = 0
	r.predCap = 0
	r.mu.Unlock()

	initMu.Lock()
	if initRefs > 0 {
		initRefs--
		if initRefs == 0 {
			C.ime_rerank_free()
			initModelPath = ""
		}
	}
	initMu.Unlock()
	return nil
}
