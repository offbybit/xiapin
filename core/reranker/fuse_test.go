package reranker

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockBackend struct {
	name      string
	delay     time.Duration
	blockCh   chan struct{}
	err       error
	scoreAdd  float64
	calls     atomic.Int64
	closed    atomic.Bool
	closeCh   chan struct{}
	inFlight  atomic.Int32
	concurrentCloseRace atomic.Bool
	fn        func(ctx context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error)
}

func (m *mockBackend) Name() string {
	if m.name != "" {
		return m.name
	}
	return "mock"
}

func (m *mockBackend) Rerank(ctx context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error) {
	m.inFlight.Add(1)
	defer m.inFlight.Add(-1)
	m.calls.Add(1)

	if m.fn != nil {
		return m.fn(ctx, req, dst)
	}
	if m.blockCh != nil {
		<-m.blockCh
	}
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	if m.err != nil {
		return dst[:0], m.err
	}
	dst = dst[:0]
	for _, c := range req.Candidates {
		dst = append(dst, RerankScore{
			Index:      c.Index,
			Score:      c.BaseScore + m.scoreAdd,
			Confidence: 0.9,
		})
	}
	return dst, nil
}

func (m *mockBackend) Close() error {
	if m.inFlight.Load() > 0 {
		m.concurrentCloseRace.Store(true)
	}
	m.closed.Store(true)
	if m.closeCh != nil {
		select {
		case <-m.closeCh:
		default:
			close(m.closeCh)
		}
	}
	return nil
}

func TestFuseRerankerSuccessAndStats(t *testing.T) {
	b := &mockBackend{name: "c_abi", scoreAdd: 3.0}
	f := NewFuseReranker(b, FuseConfig{
		Timeout:     50 * time.Millisecond,
		MaxFailures: 3,
		Cooldown:    500 * time.Millisecond,
		OwnsBackend: true,
	})
	defer f.Close()

	if f.Name() != "c_abi" {
		t.Fatalf("Name() = %q, want c_abi", f.Name())
	}

	req := RerankRequest{
		ContextPrefix: "我想用",
		Candidates: []RerankCandidate{
			{Index: 0, Text: "双拼", BaseScore: -5.0},
			{Index: 1, Text: "双频", BaseScore: -6.0},
		},
	}
	dst := make([]RerankScore, 0, 4)
	scores, err := f.Rerank(context.Background(), req, dst)
	if err != nil {
		t.Fatalf("Rerank failed: %v", err)
	}
	if len(scores) != 2 || scores[0].Score != -2.0 || scores[1].Score != -3.0 {
		t.Fatalf("unexpected scores: %+v", scores)
	}

	st := f.Stats()
	if st.TotalCalls != 1 || st.SuccessCalls != 1 || st.FallbackCalls != 0 || st.State != FuseClosed {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestFuseRerankerTimeout50msStallUnder15ms(t *testing.T) {
	b := &mockBackend{delay: 50 * time.Millisecond, scoreAdd: 1.0}
	f := NewFuseReranker(b, FuseConfig{
		Timeout:     10 * time.Millisecond,
		MaxFailures: 3,
		Cooldown:    500 * time.Millisecond,
		OwnsBackend: true,
	})
	defer f.Close()

	req := RerankRequest{
		ContextPrefix: "我想用",
		Candidates: []RerankCandidate{
			{Index: 0, Text: "双拼", BaseScore: -5.0},
		},
	}
	dst := make([]RerankScore, 0, 4)

	start := time.Now()
	_, err := f.Rerank(context.Background(), req, dst)
	elapsed := time.Since(start)

	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if elapsed > 20*time.Millisecond {
		t.Fatalf("timeout took %v, expected <= 20ms (far below 50ms stall)", elapsed)
	}

	st := f.Stats()
	if st.TimeoutCalls != 1 || st.FallbackCalls != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestFuseRerankerCircuitBreakerTripCooldownAndHalfOpen(t *testing.T) {
	fakeNow := time.Unix(1000, 0)
	var nowMu sync.Mutex
	advance := func(d time.Duration) {
		nowMu.Lock()
		fakeNow = fakeNow.Add(d)
		nowMu.Unlock()
	}

	var shouldFail atomic.Bool
	shouldFail.Store(true)
	b := &mockBackend{
		fn: func(_ context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error) {
			if shouldFail.Load() {
				return dst[:0], errors.New("backend failure")
			}
			for _, c := range req.Candidates {
				dst = append(dst, RerankScore{Index: c.Index, Score: 2.0, Confidence: 1.0})
			}
			return dst, nil
		},
	}

	f := NewFuseReranker(b, FuseConfig{
		Timeout:     20 * time.Millisecond,
		MaxFailures: 3,
		Cooldown:    500 * time.Millisecond,
		OwnsBackend: true,
	})
	f.mu.Lock()
	f.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return fakeNow
	}
	f.mu.Unlock()
	defer f.Close()

	req := RerankRequest{Candidates: []RerankCandidate{{Index: 0, Text: "双拼"}}}

	// 3 consecutive errors trip FuseOpen
	for i := 0; i < 3; i++ {
		_, err := f.Rerank(context.Background(), req, nil)
		if err == nil {
			t.Fatalf("call %d expected error", i)
		}
	}
	if st := f.Stats(); st.State != FuseOpen || st.CircuitOpenTrips != 1 {
		t.Fatalf("expected FuseOpen with 1 trip, got %+v", st)
	}

	// Open circuit fast-fails without calling backend
	callsBefore := b.calls.Load()
	start := time.Now()
	_, err := f.Rerank(context.Background(), req, nil)
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen, got %v", err)
	}
	if time.Since(start) > 2*time.Millisecond {
		t.Fatalf("open circuit fast-fail too slow")
	}
	if b.calls.Load() != callsBefore {
		t.Fatalf("backend should not be called while FuseOpen")
	}

	// Advance past cooldown -> FuseHalfOpen probe fails -> re-opens
	advance(600 * time.Millisecond)
	_, err = f.Rerank(context.Background(), req, nil)
	if err == nil || errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected backend probe error, got %v", err)
	}
	if st := f.Stats(); st.State != FuseOpen {
		t.Fatalf("expected re-open on failed half-open probe, got %+v", st)
	}

	// Advance past cooldown again with healthy backend -> FuseClosed
	shouldFail.Store(false)
	advance(600 * time.Millisecond)
	scores, err := f.Rerank(context.Background(), req, nil)
	if err != nil || len(scores) != 1 || scores[0].Score != 2.0 {
		t.Fatalf("expected recovery, got scores=%+v err=%v", scores, err)
	}
	if st := f.Stats(); st.State != FuseClosed {
		t.Fatalf("expected FuseClosed after recovery, got %+v", st)
	}
}

func TestFuseRerankerHalfOpenLateCompletionDoesNotResetBreaker(t *testing.T) {
	fakeNow := time.Unix(2000, 0)
	var nowMu sync.Mutex

	blockProbe := make(chan struct{})
	probeStarted := make(chan struct{}, 1)
	probeFinished := make(chan struct{}, 1)
	var failMode atomic.Bool
	failMode.Store(true)

	b := &mockBackend{
		fn: func(_ context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error) {
			if failMode.Load() {
				return dst[:0], errors.New("fail")
			}
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-blockProbe
			defer func() {
				select {
				case probeFinished <- struct{}{}:
				default:
				}
			}()
			for _, c := range req.Candidates {
				dst = append(dst, RerankScore{Index: c.Index, Score: 5.0})
			}
			return dst, nil
		},
	}

	f := NewFuseReranker(b, FuseConfig{
		Timeout:     10 * time.Millisecond,
		MaxFailures: 2,
		Cooldown:    500 * time.Millisecond,
		OwnsBackend: true,
	})
	f.mu.Lock()
	f.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return fakeNow
	}
	f.mu.Unlock()
	defer f.Close()

	req := RerankRequest{Candidates: []RerankCandidate{{Index: 0, Text: "双拼"}}}
	for i := 0; i < 2; i++ {
		_, _ = f.Rerank(context.Background(), req, nil)
	}
	if f.Stats().State != FuseOpen {
		t.Fatalf("expected FuseOpen")
	}

	// Move past cooldown -> HalfOpen probe starts, times out at 10ms
	nowMu.Lock()
	fakeNow = fakeNow.Add(600 * time.Millisecond)
	nowMu.Unlock()
	failMode.Store(false)

	_, err := f.Rerank(context.Background(), req, nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout on slow half-open probe, got %v", err)
	}
	if f.Stats().State != FuseOpen {
		t.Fatalf("expected FuseOpen after half-open probe timeout, got %v", f.Stats().State)
	}

	// Now let the late probe succeed in the worker.
	<-probeStarted
	close(blockProbe)
	<-probeFinished
	// Wait briefly for workerLoop to release inFlight.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		busy := f.inFlight
		f.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}

	st := f.Stats()
	if st.State != FuseOpen {
		t.Fatalf("late completion corrupted breaker state: got %v, want FuseOpen", st.State)
	}
	if st.SuccessCalls != 0 {
		t.Fatalf("late completion should not increment SuccessCalls, got %d", st.SuccessCalls)
	}
}

func TestFuseRerankerConcurrentBusyAndNoGoroutineLeak(t *testing.T) {
	blockCh := make(chan struct{})
	b := &mockBackend{blockCh: blockCh}
	f := NewFuseReranker(b, FuseConfig{
		Timeout:     50 * time.Millisecond,
		MaxFailures: 100,
		Cooldown:    time.Second,
		OwnsBackend: true,
	})
	defer func() {
		close(blockCh)
		_ = f.Close()
	}()

	req := RerankRequest{Candidates: []RerankCandidate{{Index: 0, Text: "双拼"}}}

	baseGoroutines := runtime.NumGoroutine()

	var wg sync.WaitGroup
	// First call stalls in worker
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = f.Rerank(context.Background(), req, nil)
	}()

	// Wait until worker has started
	deadline := time.Now().Add(200 * time.Millisecond)
	for b.inFlight.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	// Burst 20 concurrent calls while worker is busy -> all should fail fast with ErrBackendBusy
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.Rerank(context.Background(), req, nil)
			if !errors.Is(err, ErrBackendBusy) {
				t.Errorf("expected ErrBackendBusy while stalled, got %v", err)
			}
		}()
	}
	wg.Wait()

	if delta := runtime.NumGoroutine() - baseGoroutines; delta > 2 {
		t.Fatalf("unexpected goroutine growth: delta=%d", delta)
	}
}

func TestFuseRerankerOwnershipAndSafeInFlightClose(t *testing.T) {
	// 1. OwnsBackend == false never closes inner
	unowned := &mockBackend{}
	f1 := NewFuseReranker(unowned, FuseConfig{OwnsBackend: false})
	if err := f1.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if unowned.closed.Load() {
		t.Fatalf("Close() must not close unowned backend")
	}

	// 2. OwnsBackend == true with in-flight call defers inner.Close() until worker returns
	blockCh := make(chan struct{})
	closeCh := make(chan struct{})
	owned := &mockBackend{blockCh: blockCh, closeCh: closeCh}
	f2 := NewFuseReranker(owned, FuseConfig{
		Timeout:     5 * time.Millisecond,
		MaxFailures: 3,
		OwnsBackend: true,
	})

	req := RerankRequest{Candidates: []RerankCandidate{{Index: 0, Text: "双拼"}}}
	_, err := f2.Rerank(context.Background(), req, nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}

	// Close while worker is still blocked in owned.Rerank
	startClose := time.Now()
	if err := f2.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if time.Since(startClose) > 10*time.Millisecond {
		t.Fatalf("Close() blocked while in-flight")
	}
	if owned.closed.Load() {
		t.Fatalf("owned backend closed prematurely while Rerank still in-flight")
	}

	// New calls fail immediately with ErrClosed
	if _, err := f2.Rerank(context.Background(), req, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed after Close(), got %v", err)
	}

	// Unblock worker -> backend closes cleanly with zero concurrent Close/Rerank race
	close(blockCh)
	select {
	case <-closeCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("owned backend was not closed after worker exit")
	}
	if owned.concurrentCloseRace.Load() {
		t.Fatalf("Close() raced with active Rerank()")
	}
}

func TestFuseRerankerReconfigure(t *testing.T) {
	b := &mockBackend{delay: 15 * time.Millisecond}
	f := NewFuseReranker(b, FuseConfig{
		Timeout:     5 * time.Millisecond,
		MaxFailures: 5,
		Cooldown:    time.Second,
		OwnsBackend: true,
	})
	defer f.Close()

	req := RerankRequest{Candidates: []RerankCandidate{{Index: 0, Text: "双拼"}}}
	if _, err := f.Rerank(context.Background(), req, nil); !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected initial timeout, got %v", err)
	}

	// Wait for the initial 15ms in-flight backend call to finish before re-testing.
	time.Sleep(25 * time.Millisecond)

	f.Reconfigure(FuseConfig{
		Timeout:     60 * time.Millisecond,
		MaxFailures: 2,
		Cooldown:    100 * time.Millisecond,
		OwnsBackend: false, // must NOT alter ownership
	})

	scores, err := f.Rerank(context.Background(), req, nil)
	if err != nil || len(scores) != 1 {
		t.Fatalf("expected success after Reconfigure, got scores=%+v err=%v", scores, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if !b.closed.Load() {
		t.Fatalf("Reconfigure must preserve OwnsBackend=true")
	}
}

func TestPauseSchedulerDebounceCancelAndNonBlockingClose(t *testing.T) {
	ps := NewPauseScheduler()
	var firedGen atomic.Uint64
	var fireCount atomic.Int64
	doneCh := make(chan struct{}, 4)

	// Rapid keystrokes debounce to latest gen
	for g := uint64(1); g <= 5; g++ {
		ps.Schedule(g, 25*time.Millisecond, func(gen uint64) {
			firedGen.Store(gen)
			fireCount.Add(1)
			doneCh <- struct{}{}
		})
		time.Sleep(3 * time.Millisecond)
	}

	select {
	case <-doneCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("debounced callback did not fire")
	}
	if firedGen.Load() != 5 || fireCount.Load() != 1 {
		t.Fatalf("expected single fire for gen=5, got gen=%d count=%d", firedGen.Load(), fireCount.Load())
	}

	// Cancel stops pending callback
	var canceledFired atomic.Bool
	ps.Schedule(6, 20*time.Millisecond, func(uint64) {
		canceledFired.Store(true)
	})
	ps.Cancel()
	time.Sleep(40 * time.Millisecond)
	if canceledFired.Load() {
		t.Fatalf("canceled callback fired")
	}

	// Non-blocking Close even while callback is blocked
	started := make(chan struct{})
	release := make(chan struct{})
	ps.Schedule(7, 1*time.Millisecond, func(uint64) {
		close(started)
		<-release
	})
	<-started

	closeStart := time.Now()
	ps.Close()
	if time.Since(closeStart) > 10*time.Millisecond {
		t.Fatalf("Close() blocked on running callback")
	}
	close(release)

	// Schedule after Close is ignored
	var afterClose atomic.Bool
	ps.Schedule(8, 1*time.Millisecond, func(uint64) {
		afterClose.Store(true)
	})
	time.Sleep(20 * time.Millisecond)
	if afterClose.Load() {
		t.Fatalf("callback fired after Close()")
	}
}

func TestFuseRerankerHandleTimeoutDoesNotCancelNextCall(t *testing.T) {
	var callNum atomic.Int64
	var call2Canceled atomic.Bool
	var call1Returning chan struct{}
	var call2Started chan struct{}
	var call2Continue chan struct{}

	b := &mockBackend{
		fn: func(ctx context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error) {
			if callNum.Add(1) == 1 {
				close(call1Returning)
				return append(dst[:0], RerankScore{Index: 0, Score: 1.0, Confidence: 1.0}), nil
			}
			close(call2Started)
			select {
			case <-ctx.Done():
				call2Canceled.Store(true)
				return dst[:0], ctx.Err()
			case <-call2Continue:
				return append(dst[:0], RerankScore{Index: 0, Score: 2.0, Confidence: 1.0}), nil
			}
		},
	}

	f := NewFuseReranker(b, FuseConfig{
		Timeout:     50 * time.Millisecond,
		MaxFailures: 2,
		Cooldown:    500 * time.Millisecond,
	})
	defer f.Close()

	req := RerankRequest{Candidates: []RerankCandidate{{Index: 0, Text: "双拼"}}}

	for iter := 0; iter < 100; iter++ {
		callNum.Store(0)
		call2Canceled.Store(false)
		call1Returning = make(chan struct{})
		call2Started = make(chan struct{})
		call2Continue = make(chan struct{})

		ctx1, cancel1 := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = f.Rerank(ctx1, req, nil)
		}()

		<-call1Returning
		cancel1()

		wg.Add(1)
		go func() {
			defer wg.Done()
			for retries := 0; retries < 20; retries++ {
				_, err2 := f.Rerank(context.Background(), req, nil)
				if !errors.Is(err2, ErrBackendBusy) {
					return
				}
				runtime.Gosched()
			}
		}()

		<-call2Started
		time.Sleep(time.Millisecond)
		close(call2Continue)
		wg.Wait()

		if call2Canceled.Load() {
			t.Fatalf("iter %d: call 1 handleTimeout canceled call 2 (stats=%+v)", iter, f.Stats())
		}
	}

	// Deterministic unit test for superseded callID in handleTimeout while call 2 is in flight.
	callNum.Store(1) // skip call 1 -> next call hits call2Started branch
	call2Canceled.Store(false)
	call2Started = make(chan struct{})
	call2Continue = make(chan struct{})

	var wg2 sync.WaitGroup
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		_, err := f.Rerank(context.Background(), req, nil)
		if err != nil {
			t.Errorf("call 2 failed: %v", err)
		}
	}()

	<-call2Started
	statsBefore := f.Stats()
	f.mu.Lock()
	curCallID := f.activeCallID
	f.mu.Unlock()

	staleReplyCh := make(chan workerReply, 1)
	staleReplyCh <- workerReply{scores: []RerankScore{{Index: 0, Score: 1.0}}}
	res, err := f.handleTimeout(curCallID-1, staleReplyCh, ErrTimeout, true, nil)
	if err != nil || len(res) != 1 || res[0].Score != 1.0 {
		t.Fatalf("superseded handleTimeout returned res=%+v err=%v", res, err)
	}

	close(call2Continue)
	wg2.Wait()

	if call2Canceled.Load() {
		t.Fatalf("superseded handleTimeout canceled active call 2")
	}
	statsAfter := f.Stats()
	if statsAfter.TimeoutCalls != statsBefore.TimeoutCalls || statsAfter.FallbackCalls != statsBefore.FallbackCalls {
		t.Fatalf("superseded handleTimeout mutated breaker stats: before=%+v after=%+v", statsBefore, statsAfter)
	}
}
