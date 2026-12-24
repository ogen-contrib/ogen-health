package ogenhealth

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

type latchCheck struct {
	check   Check
	timeout time.Duration
	latched atomic.Bool
	running atomic.Bool
}

// Latch wraps check so that it executes in a detached context
// (context.WithoutCancel bounded by timeout when timeout > 0), rejects
// overlapping in-flight probes with [ErrCheckInFlight], retries after failure,
// and latches permanently once check returns nil.
//
// This is useful for expensive one-time startup or readiness checks (such as
// CLI schema migration checks) whose execution time may exceed an individual
// HTTP probe's timeout. If check exposes Name() string (for example via
// [Named]), Latch preserves that name. If check is nil, Latch returns nil.
func Latch(check Check, timeout time.Duration) Check {
	if check == nil {
		return nil
	}
	return &latchCheck{
		check:   check,
		timeout: timeout,
	}
}

func (l *latchCheck) Name() string {
	return checkName(l.check)
}

func (l *latchCheck) Check(ctx context.Context) error {
	if l.latched.Load() {
		return nil
	}
	if !l.running.CompareAndSwap(false, true) {
		return ErrCheckInFlight
	}
	if ctx == nil {
		ctx = context.Background()
	}

	done := make(chan error, 1)
	go func() {
		cleared := false
		defer func() {
			if !cleared {
				l.running.Store(false)
			}
		}()

		runCtx := context.WithoutCancel(ctx)
		var cancel context.CancelFunc
		if l.timeout > 0 {
			runCtx, cancel = context.WithTimeout(runCtx, l.timeout)
			defer cancel()
		}

		err := invokeCheck(runCtx, l.check)
		if err == nil {
			// Latch before releasing running so no concurrent probe can
			// observe (!latched && !running) and start a duplicate run.
			l.latched.Store(true)
		}
		l.running.Store(false)
		cleared = true
		done <- err
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type cacheCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	err     error
}

type cacheCheck struct {
	check Check
	ttl   time.Duration

	mu        sync.Mutex
	hasCached bool
	cachedErr error
	expiresAt time.Time
	inflight  *cacheCall
}

// Cache wraps check so concurrent probes coalesce into a single in-flight
// execution (singleflight-style) and the resulting outcome (nil or error) is
// cached for ttl.
//
// If an individual caller cancels its context while other callers are still
// waiting, the shared execution continues unaffected; if all waiting callers
// cancel, the underlying check context is canceled promptly without poisoning
// the cache. If check exposes Name() string (for example via [Named]), Cache
// preserves that name. If check is nil, Cache returns nil.
func Cache(check Check, ttl time.Duration) Check {
	if check == nil {
		return nil
	}
	return &cacheCheck{
		check: check,
		ttl:   ttl,
	}
}

func (c *cacheCheck) Name() string {
	return checkName(c.check)
}

func (c *cacheCheck) Check(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	c.mu.Lock()
	if c.hasCached && time.Now().Before(c.expiresAt) {
		err := c.cachedErr
		c.mu.Unlock()
		return err
	}

	call := c.inflight
	if call != nil {
		call.waiters++
		c.mu.Unlock()
	} else {
		callCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		call = &cacheCall{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
		}
		c.inflight = call
		c.mu.Unlock()

		go func() {
			err := invokeCheck(callCtx, c.check)

			c.mu.Lock()
			abandoned := callCtx.Err() != nil && call.waiters == 0
			call.cancel()
			if !abandoned && c.ttl > 0 {
				c.cachedErr = err
				c.expiresAt = time.Now().Add(c.ttl)
				c.hasCached = true
			}
			if c.inflight == call {
				c.inflight = nil
			}
			call.err = err
			close(call.done)
			c.mu.Unlock()
		}()
	}

	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		c.mu.Lock()
		call.waiters--
		shouldCancel := call.waiters == 0
		c.mu.Unlock()
		if shouldCancel {
			call.cancel()
		}
		return ctx.Err()
	}
}
