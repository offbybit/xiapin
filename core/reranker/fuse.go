package reranker

import (
	"context"
	"errors"
	"sync"
	"time"
)

// FuseState represents the circuit breaker state of FuseReranker.
type FuseState int

const (
	FuseClosed FuseState = iota
	FuseOpen
	FuseHalfOpen
)

func (s FuseState) String() string {
	switch s {
	case FuseClosed:
		return "closed"
	case FuseOpen:
		return "open"
	case FuseHalfOpen:
		return "half_open"
	default:
		return "unknown"
	}
}

const (
	defaultFuseTimeout     = 10 * time.Millisecond
	defaultFuseMaxFailures = 3
	defaultFuseCooldown    = 2000 * time.Millisecond
)

var (
	ErrTimeout     = errors.New("reranker: timeout")
	ErrBackendBusy = errors.New("reranker: backend busy")
	ErrCircuitOpen = errors.New("reranker: circuit open")
	ErrClosed      = errors.New("reranker: fuse closed")
)

// FuseConfig configures FuseReranker timeout, circuit breaker thresholds, and ownership.
type FuseConfig struct {
	Timeout     time.Duration
	MaxFailures int
	Cooldown    time.Duration
	OwnsBackend bool
}

func normalizeFuseConfig(cfg FuseConfig) FuseConfig {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultFuseTimeout
	}
	if cfg.MaxFailures <= 0 {
		cfg.MaxFailures = defaultFuseMaxFailures
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = defaultFuseCooldown
	}
	return cfg
}

// FuseStats captures circuit breaker and latency-protection counters.
type FuseStats struct {
	TotalCalls       uint64
	SuccessCalls     uint64
	TimeoutCalls     uint64
	ErrorCalls       uint64
	FallbackCalls    uint64
	CircuitOpenTrips uint64
	State            FuseState
}

type workerReply struct {
	scores []RerankScore
	preds  []Prediction
	err    error
}

type workerTask struct {
	callID    uint64
	isPredict bool
	ctx       context.Context
	cancel    context.CancelFunc
	req       RerankRequest
	predPfx   string
	maxPreds  int
	replyCh   chan workerReply
}

// Closer is an optional interface implemented by backends that hold native/network resources.
type closer interface {
	Close() error
}

// FuseReranker wraps any Reranker with a non-blocking wall-clock timeout fuse,
// single-worker bounded execution, and a 3-state circuit breaker.
type FuseReranker struct {
	inner       Reranker
	ownsBackend bool

	mu sync.Mutex
	// Config (updatable via Reconfigure)
	timeout     time.Duration
	maxFailures int
	cooldown    time.Duration
	nowFn       func() time.Time

	// Circuit breaker state
	state          FuseState
	consecFailures int
	openUntil      time.Time

	// Lifecycle & single-worker gating
	closed              bool
	inFlight            bool
	activeCallID        uint64
	activeCallTimedOut  bool
	activeCallerHandled bool
	activeCancel        context.CancelFunc
	task                workerTask

	// Preallocated worker scratch buffers (accessed only by worker while inFlight)
	workerCands  []RerankCandidate
	workerScores []RerankScore
	workerPreds  []Prediction

	// Stats
	totalCalls       uint64
	successCalls     uint64
	timeoutCalls     uint64
	errorCalls       uint64
	fallbackCalls    uint64
	circuitOpenTrips uint64

	wakeCh     chan struct{}
	stopCh     chan struct{}
	workerDone chan struct{}
	closeOnce  sync.Once
	closeErr   error
}

var (
	_ Reranker          = (*FuseReranker)(nil)
	_ NextWordPredictor = (*FuseReranker)(nil)
)

// NewFuseReranker creates a FuseReranker protecting inner with a single persistent worker.
func NewFuseReranker(inner Reranker, cfg FuseConfig) *FuseReranker {
	if inner == nil {
		inner = NoopReranker{}
	}
	norm := normalizeFuseConfig(cfg)
	f := &FuseReranker{
		inner:        inner,
		ownsBackend:  cfg.OwnsBackend,
		timeout:      norm.Timeout,
		maxFailures:  norm.MaxFailures,
		cooldown:     norm.Cooldown,
		nowFn:        time.Now,
		state:        FuseClosed,
		workerCands:  make([]RerankCandidate, 0, 32),
		workerScores: make([]RerankScore, 0, 32),
		workerPreds:  make([]Prediction, 0, 32),
		wakeCh:       make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		workerDone:   make(chan struct{}),
	}
	go f.workerLoop()
	return f
}

func (f *FuseReranker) Name() string {
	return f.inner.Name()
}

// Reconfigure updates timeout, max failures, and cooldown without restarting the worker
// or altering backend ownership.
func (f *FuseReranker) Reconfigure(cfg FuseConfig) {
	norm := normalizeFuseConfig(cfg)
	f.mu.Lock()
	f.timeout = norm.Timeout
	f.maxFailures = norm.MaxFailures
	f.cooldown = norm.Cooldown
	f.mu.Unlock()
}

// Stats returns a snapshot of the fuse counters and current circuit state.
func (f *FuseReranker) Stats() FuseStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return FuseStats{
		TotalCalls:       f.totalCalls,
		SuccessCalls:     f.successCalls,
		TimeoutCalls:     f.timeoutCalls,
		ErrorCalls:       f.errorCalls,
		FallbackCalls:    f.fallbackCalls,
		CircuitOpenTrips: f.circuitOpenTrips,
		State:            f.state,
	}
}

func (f *FuseReranker) Rerank(ctx context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	f.mu.Lock()
	f.totalCalls++

	if f.closed {
		f.fallbackCalls++
		f.mu.Unlock()
		return dst[:0], ErrClosed
	}

	if err := ctx.Err(); err != nil {
		f.fallbackCalls++
		if errors.Is(err, context.DeadlineExceeded) {
			f.timeoutCalls++
		} else {
			f.errorCalls++
		}
		f.mu.Unlock()
		return dst[:0], err
	}

	now := f.nowFn()
	if f.state == FuseOpen {
		if now.Before(f.openUntil) {
			f.fallbackCalls++
			f.mu.Unlock()
			return dst[:0], ErrCircuitOpen
		}
		f.state = FuseHalfOpen
	}

	if f.inFlight {
		f.fallbackCalls++
		f.mu.Unlock()
		return dst[:0], ErrBackendBusy
	}

	if len(req.Candidates) == 0 {
		f.successCalls++
		f.mu.Unlock()
		return dst[:0], nil
	}

	// Copy candidates into preallocated worker scratch slice while !inFlight.
	n := len(req.Candidates)
	if cap(f.workerCands) < n {
		f.workerCands = make([]RerankCandidate, n)
	} else {
		f.workerCands = f.workerCands[:n]
	}
	copy(f.workerCands, req.Candidates)

	timeout := f.timeout
	workerCtx, workerCancel := context.WithTimeout(ctx, timeout)
	replyCh := make(chan workerReply, 1)

	f.activeCallID++
	callID := f.activeCallID
	f.inFlight = true
	f.activeCallTimedOut = false
	f.activeCallerHandled = false
	f.activeCancel = workerCancel
	f.task = workerTask{
		callID: callID,
		ctx:    workerCtx,
		cancel: workerCancel,
		req: RerankRequest{
			ContextPrefix: req.ContextPrefix,
			RawInput:      req.RawInput,
			SyllableKey:   req.SyllableKey,
			Candidates:    f.workerCands,
			TopK:          req.TopK,
		},
		replyCh: replyCh,
	}
	f.mu.Unlock()

	// Wake single worker.
	select {
	case f.wakeCh <- struct{}{}:
	default:
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case reply := <-replyCh:
		if reply.err != nil {
			return dst[:0], reply.err
		}
		dst = append(dst[:0], reply.scores...)
		return dst, nil

	case <-timer.C:
		return f.handleTimeout(callID, replyCh, ErrTimeout, true, dst)

	case <-ctx.Done():
		ctxErr := ctx.Err()
		isTimeout := errors.Is(ctxErr, context.DeadlineExceeded)
		retErr := ctxErr
		if isTimeout {
			retErr = ErrTimeout
		}
		return f.handleTimeout(callID, replyCh, retErr, isTimeout, dst)
	}
}

func (f *FuseReranker) handleTimeout(callID uint64, replyCh <-chan workerReply, retErr error, isTimeout bool, dst []RerankScore) ([]RerankScore, error) {
	f.mu.Lock()
	if f.activeCallID != callID || f.activeCallerHandled {
		// Worker already finished and recorded completion right before we acquired mu
		// (or a subsequent call has already started with a new activeCallID).
		f.mu.Unlock()
		reply := <-replyCh
		if reply.err != nil {
			return dst[:0], reply.err
		}
		dst = append(dst[:0], reply.scores...)
		return dst, nil
	}

	if f.activeCallID == callID {
		f.activeCallTimedOut = true
		f.activeCallerHandled = true
	}
	cancel := f.activeCancel

	f.fallbackCalls++
	if isTimeout {
		f.timeoutCalls++
	} else {
		f.errorCalls++
	}
	f.recordFailureLocked()
	f.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	return dst[:0], retErr
}

// PredictNext invokes the underlying NextWordPredictor (if supported) under the same
// non-blocking timeout fuse and circuit breaker protection as Rerank.
func (f *FuseReranker) PredictNext(ctx context.Context, prefix string, maxPreds int, dst []Prediction) ([]Prediction, error) {
	if _, ok := f.inner.(NextWordPredictor); !ok {
		return dst[:0], nil
	}
	if prefix == "" || maxPreds <= 0 {
		return dst[:0], nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return dst[:0], ErrClosed
	}
	if err := ctx.Err(); err != nil {
		f.mu.Unlock()
		return dst[:0], err
	}
	now := f.nowFn()
	if f.state == FuseOpen {
		if now.Before(f.openUntil) {
			f.mu.Unlock()
			return dst[:0], ErrCircuitOpen
		}
		f.state = FuseHalfOpen
	}
	if f.inFlight {
		f.mu.Unlock()
		return dst[:0], ErrBackendBusy
	}

	timeout := f.timeout
	workerCtx, workerCancel := context.WithTimeout(ctx, timeout)
	replyCh := make(chan workerReply, 1)

	f.activeCallID++
	callID := f.activeCallID
	f.inFlight = true
	f.activeCallTimedOut = false
	f.activeCallerHandled = false
	f.activeCancel = workerCancel
	f.task = workerTask{
		callID:    callID,
		isPredict: true,
		ctx:       workerCtx,
		cancel:    workerCancel,
		predPfx:   prefix,
		maxPreds:  maxPreds,
		replyCh:   replyCh,
	}
	f.mu.Unlock()

	select {
	case f.wakeCh <- struct{}{}:
	default:
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case reply := <-replyCh:
		if reply.err != nil {
			return dst[:0], reply.err
		}
		dst = append(dst[:0], reply.preds...)
		return dst, nil

	case <-timer.C:
		f.mu.Lock()
		if f.activeCallID != callID || f.activeCallerHandled {
			f.mu.Unlock()
			reply := <-replyCh
			if reply.err != nil {
				return dst[:0], reply.err
			}
			dst = append(dst[:0], reply.preds...)
			return dst, nil
		}
		f.activeCallTimedOut = true
		f.activeCallerHandled = true
		cancel := f.activeCancel
		f.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return dst[:0], ErrTimeout

	case <-ctx.Done():
		f.mu.Lock()
		if f.activeCallID != callID || f.activeCallerHandled {
			f.mu.Unlock()
			reply := <-replyCh
			if reply.err != nil {
				return dst[:0], reply.err
			}
			dst = append(dst[:0], reply.preds...)
			return dst, nil
		}
		f.activeCallTimedOut = true
		f.activeCallerHandled = true
		cancel := f.activeCancel
		f.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return dst[:0], ctx.Err()
	}
}

func (f *FuseReranker) recordCompletionLocked(err error) {
	if err == nil {
		f.successCalls++
		f.consecFailures = 0
		if f.state == FuseHalfOpen {
			f.state = FuseClosed
		}
		return
	}
	f.errorCalls++
	f.fallbackCalls++
	f.recordFailureLocked()
}

func (f *FuseReranker) recordFailureLocked() {
	if f.state == FuseHalfOpen {
		f.tripOpenLocked()
		return
	}
	f.consecFailures++
	if f.consecFailures >= f.maxFailures {
		f.tripOpenLocked()
	}
}

func (f *FuseReranker) tripOpenLocked() {
	if f.state != FuseOpen {
		f.circuitOpenTrips++
	}
	f.state = FuseOpen
	f.openUntil = f.nowFn().Add(f.cooldown)
}

func (f *FuseReranker) workerLoop() {
	defer close(f.workerDone)

	for {
		select {
		case <-f.stopCh:
			f.mu.Lock()
			hasWork := f.inFlight
			f.mu.Unlock()
			if !hasWork {
				f.closeInnerIfOwned()
				return
			}
		case <-f.wakeCh:
		}

		f.mu.Lock()
		if !f.inFlight {
			shouldExit := f.closed
			f.mu.Unlock()
			if shouldExit {
				f.closeInnerIfOwned()
				return
			}
			continue
		}
		task := f.task
		scoresBuf := f.workerScores[:0]
		predsBuf := f.workerPreds[:0]
		f.mu.Unlock()

		var (
			resScores []RerankScore
			resPreds  []Prediction
			err       error
		)
		if task.isPredict {
			if np, ok := f.inner.(NextWordPredictor); ok {
				resPreds, err = np.PredictNext(task.ctx, task.predPfx, task.maxPreds, predsBuf)
			}
		} else {
			resScores, err = f.inner.Rerank(task.ctx, task.req, scoresBuf)
		}
		task.cancel()

		f.mu.Lock()
		if task.isPredict {
			if cap(resPreds) > cap(f.workerPreds) {
				f.workerPreds = resPreds[:0]
			} else {
				f.workerPreds = f.workerPreds[:0]
			}
		} else {
			if cap(resScores) > cap(f.workerScores) {
				f.workerScores = resScores[:0]
			} else {
				f.workerScores = f.workerScores[:0]
			}
		}

		var reply workerReply
		lateOrTimedOut := f.activeCallTimedOut || (task.callID != f.activeCallID)
		if !lateOrTimedOut {
			if task.isPredict {
				if err == nil && len(resPreds) > 0 {
					reply.preds = make([]Prediction, len(resPreds))
					copy(reply.preds, resPreds)
				}
				reply.err = err
			} else {
				if err == nil && len(resScores) > 0 {
					reply.scores = make([]RerankScore, len(resScores))
					copy(reply.scores, resScores)
				}
				reply.err = err
				f.recordCompletionLocked(err)
			}
			f.activeCallerHandled = true
		}

		f.inFlight = false
		f.activeCancel = nil
		shouldExit := f.closed
		f.mu.Unlock()

		task.replyCh <- reply

		if shouldExit {
			f.closeInnerIfOwned()
			return
		}
	}
}

func (f *FuseReranker) closeInnerIfOwned() {
	if !f.ownsBackend {
		return
	}
	f.closeOnce.Do(func() {
		if c, ok := f.inner.(closer); ok {
			err := c.Close()
			f.mu.Lock()
			f.closeErr = err
			f.mu.Unlock()
		}
	})
}

// Close marks the FuseReranker closed so new calls fail immediately with ErrClosed.
// If no backend call is in flight, it stops the worker and closes the owned backend
// synchronously. If a call is in flight, it cancels the call's context and defers
// closing the owned backend until the worker exits (preventing C-heap UAF).
func (f *FuseReranker) Close() error {
	f.mu.Lock()
	if f.closed {
		err := f.closeErr
		f.mu.Unlock()
		return err
	}
	f.closed = true
	wasInFlight := f.inFlight
	cancel := f.activeCancel
	f.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	close(f.stopCh)

	if !wasInFlight {
		<-f.workerDone
		f.closeInnerIfOwned()
		f.mu.Lock()
		err := f.closeErr
		f.mu.Unlock()
		return err
	}
	return nil
}

// PauseScheduler debounces pause-triggered reranks using a single reusable timer.
// It never holds its mutex across fn(gen), and Cancel()/Close() are strictly non-blocking.
type PauseScheduler struct {
	mu       sync.Mutex
	timer    *time.Timer
	fireFn   func()
	token    uint64
	active   bool
	closed   bool
	deadline time.Time
	gen      uint64
	fn       func(gen uint64)
	nowFn    func() time.Time
}

// NewPauseScheduler constructs a reusable debounced scheduler.
func NewPauseScheduler() *PauseScheduler {
	p := &PauseScheduler{
		nowFn: time.Now,
	}
	p.fireFn = p.fire
	p.timer = time.AfterFunc(time.Hour, p.fireFn)
	p.timer.Stop()
	return p
}

// Schedule resets the single reusable timer to invoke fn(gen) after delay.
// Calling Schedule before delay expires cancels the prior pending invocation without
// spawning extra goroutines.
func (p *PauseScheduler) Schedule(gen uint64, delay time.Duration, fn func(gen uint64)) {
	if fn == nil {
		return
	}
	if delay < 0 {
		delay = 0
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if p.nowFn == nil {
		p.nowFn = time.Now
	}
	if p.fireFn == nil {
		p.fireFn = p.fire
	}
	p.token++
	p.gen = gen
	p.fn = fn
	p.active = true
	p.deadline = p.nowFn().Add(delay)
	if p.timer == nil {
		p.timer = time.AfterFunc(delay, p.fireFn)
	} else {
		p.timer.Reset(delay)
	}
	p.mu.Unlock()
}

func (p *PauseScheduler) fire() {
	p.mu.Lock()
	if p.closed || !p.active || p.fn == nil {
		p.mu.Unlock()
		return
	}
	now := p.nowFn()
	if now.Before(p.deadline) {
		p.timer.Reset(p.deadline.Sub(now))
		p.mu.Unlock()
		return
	}
	fn := p.fn
	gen := p.gen
	p.active = false
	p.fn = nil
	p.mu.Unlock()

	fn(gen)
}

// Cancel stops any pending timer and invalidates the current schedule token without blocking.
func (p *PauseScheduler) Cancel() {
	p.mu.Lock()
	p.token++
	p.active = false
	p.fn = nil
	if p.timer != nil {
		p.timer.Stop()
	}
	p.mu.Unlock()
}

// Close marks the scheduler permanently closed, stops any pending timer, and returns
// immediately without waiting on any already-started callback.
func (p *PauseScheduler) Close() {
	p.mu.Lock()
	p.closed = true
	p.token++
	p.active = false
	p.fn = nil
	if p.timer != nil {
		p.timer.Stop()
	}
	p.mu.Unlock()
}
