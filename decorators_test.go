package ogenhealth_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	ogenhealth "github.com/ogen-contrib/ogen-health"
)

var _ = Describe("Check & Decorators", func() {
	Describe("CheckFunc and Named", func() {
		It("handles nil CheckFunc and nil Named check safely", func() {
			var fn ogenhealth.CheckFunc
			Expect(fn.Check(context.Background())).To(Succeed())
			Expect(ogenhealth.Named("ignored", nil)).To(BeNil())
			Expect(ogenhealth.Latch(nil, time.Second)).To(BeNil())
			Expect(ogenhealth.Cache(nil, time.Second)).To(BeNil())
		})

		It("preserves Name() through Latch and Cache", func() {
			type namer interface{ Name() string }

			base := ogenhealth.Named("migrations", ogenhealth.CheckFunc(func(context.Context) error { return nil }))
			latched := ogenhealth.Latch(base, time.Second)
			cached := ogenhealth.Cache(base, time.Second)

			nLatch, ok := latched.(namer)
			Expect(ok).To(BeTrue())
			Expect(nLatch.Name()).To(Equal("migrations"))

			nCache, ok := cached.(namer)
			Expect(ok).To(BeTrue())
			Expect(nCache.Name()).To(Equal("migrations"))
		})
	})

	Describe("Latch", func() {
		It("runs detached from caller cancellation, rejects overlapping runs, retries after failure, and latches permanently on nil", func() {
			var calls atomic.Int32
			started := make(chan struct{}, 2)
			release := make(chan struct{})

			latched := ogenhealth.Latch(ogenhealth.CheckFunc(func(ctx context.Context) error {
				n := calls.Add(1)
				started <- struct{}{}
				select {
				case <-release:
					if n == 1 {
						return errors.New("migrations pending")
					}
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}), 2*time.Second)

			// First caller has a short deadline (20ms) and times out while the
			// detached run continues in the background.
			shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()

			doneFirst := make(chan error, 1)
			go func() {
				doneFirst <- latched.Check(shortCtx)
			}()

			<-started

			// Overlapping probe while in flight is rejected immediately.
			Expect(latched.Check(context.Background())).To(MatchError(ogenhealth.ErrCheckInFlight))

			// First caller times out waiting on its own context.
			Expect(<-doneFirst).To(MatchError(context.DeadlineExceeded))

			// Release the first detached run with a failure; Latch should NOT latch.
			release <- struct{}{}

			// Retry after failure: once the failed run clears running, the next
			// probe starts a fresh execution that succeeds and latches permanently.
			doneSecond := make(chan error, 1)
			go func() {
				for {
					err := latched.Check(context.Background())
					if errors.Is(err, ogenhealth.ErrCheckInFlight) {
						time.Sleep(time.Millisecond)
						continue
					}
					doneSecond <- err
					return
				}
			}()

			<-started
			release <- struct{}{}
			Expect(<-doneSecond).To(Succeed())

			callsAfterLatch := calls.Load()
			Expect(callsAfterLatch).To(Equal(int32(2)))
			for range 10 {
				Expect(latched.Check(context.Background())).To(Succeed())
			}
			Expect(calls.Load()).To(Equal(callsAfterLatch))
		})

		It("retries cleanly after a panic in the underlying check and enforces its detached timeout", func() {
			var calls atomic.Int32
			latched := ogenhealth.Latch(ogenhealth.CheckFunc(func(ctx context.Context) error {
				switch calls.Add(1) {
				case 1:
					panic("unexpected crash")
				case 2:
					<-ctx.Done()
					return ctx.Err()
				default:
					return nil
				}
			}), 30*time.Millisecond)

			// First run panics -> recovered as "panic (string)" and not latched.
			Expect(latched.Check(context.Background())).To(MatchError("panic (string)"))

			// Second run exceeds Latch's 30ms detached timeout -> returns DeadlineExceeded and not latched.
			Expect(latched.Check(context.Background())).To(MatchError(context.DeadlineExceeded))

			// Third run succeeds and latches permanently.
			Expect(latched.Check(context.Background())).To(Succeed())
			Expect(latched.Check(context.Background())).To(Succeed())
			Expect(calls.Load()).To(Equal(int32(3)))
		})
	})

	Describe("Cache", func() {
		It("coalesces concurrent callers into one execution and caches both nil and error until ttl expires", func() {
			var calls atomic.Int32
			var returnErr atomic.Bool
			gate := make(chan struct{})

			cached := ogenhealth.Cache(ogenhealth.CheckFunc(func(context.Context) error {
				if calls.Add(1) == 1 {
					<-gate
				}
				if returnErr.Load() {
					return errors.New("db unavailable")
				}
				return nil
			}), 60*time.Millisecond)

			const concurrency = 10
			var wg sync.WaitGroup
			errs := make([]error, concurrency)
			wg.Add(concurrency)
			for i := range concurrency {
				go func(idx int) {
					defer wg.Done()
					errs[idx] = cached.Check(context.Background())
				}(i)
			}

			// Wait until the single underlying execution is in flight, then release it.
			Eventually(calls.Load, time.Second, time.Millisecond).Should(Equal(int32(1)))
			close(gate)
			wg.Wait()

			for _, err := range errs {
				Expect(err).To(Succeed())
			}
			Expect(calls.Load()).To(Equal(int32(1)))

			// Subsequent calls within TTL hit the cache.
			returnErr.Store(true)
			Expect(cached.Check(context.Background())).To(Succeed())
			Expect(calls.Load()).To(Equal(int32(1)))

			// After TTL expires, next call re-runs and caches the error.
			time.Sleep(75 * time.Millisecond)
			Expect(cached.Check(context.Background())).To(MatchError("db unavailable"))
			Expect(calls.Load()).To(Equal(int32(2)))

			// Error remains cached within TTL even if underlying health recovers.
			returnErr.Store(false)
			Expect(cached.Check(context.Background())).To(MatchError("db unavailable"))
			Expect(calls.Load()).To(Equal(int32(2)))

			// After TTL expires again, recovery is observed.
			time.Sleep(75 * time.Millisecond)
			Expect(cached.Check(context.Background())).To(Succeed())
			Expect(calls.Load()).To(Equal(int32(3)))
		})

		It("does not cancel a shared execution when only one waiter cancels, but cancels promptly when all waiters cancel", func() {
			var calls atomic.Int32
			started := make(chan struct{}, 2)
			release := make(chan struct{})
			canceled := make(chan struct{}, 1)

			cached := ogenhealth.Cache(ogenhealth.CheckFunc(func(ctx context.Context) error {
				calls.Add(1)
				started <- struct{}{}
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					canceled <- struct{}{}
					return ctx.Err()
				}
			}), 100*time.Millisecond)

			// Caller 1 cancels early while Caller 2 keeps waiting.
			ctx1, cancel1 := context.WithCancel(context.Background())
			err1Ch := make(chan error, 1)
			go func() { err1Ch <- cached.Check(ctx1) }()

			<-started

			err2Ch := make(chan error, 1)
			go func() { err2Ch <- cached.Check(context.Background()) }()

			// Give caller 2 time to join the in-flight call.
			time.Sleep(15 * time.Millisecond)
			cancel1()
			Expect(<-err1Ch).To(MatchError(context.Canceled))

			// Underlying check is still running for caller 2.
			release <- struct{}{}
			Expect(<-err2Ch).To(Succeed())
			Expect(calls.Load()).To(Equal(int32(1)))

			// Wait for TTL to expire, then verify full abandonment cancels promptly
			// and does not poison the cache.
			time.Sleep(120 * time.Millisecond)

			ctx3, cancel3 := context.WithCancel(context.Background())
			err3Ch := make(chan error, 1)
			go func() { err3Ch <- cached.Check(ctx3) }()

			<-started
			cancel3()
			Expect(<-err3Ch).To(MatchError(context.Canceled))
			Eventually(canceled, time.Second).Should(Receive())

			// Next caller executes fresh (cache was not poisoned with context.Canceled).
			err4Ch := make(chan error, 1)
			go func() { err4Ch <- cached.Check(context.Background()) }()
			<-started
			release <- struct{}{}
			Expect(<-err4Ch).To(Succeed())
			Expect(calls.Load()).To(Equal(int32(3)))
		})

		It("recovers panics inside cached checks without deadlocking waiters", func() {
			cached := ogenhealth.Cache(ogenhealth.CheckFunc(func(context.Context) error {
				panic("boom")
			}), 50*time.Millisecond)

			Expect(cached.Check(context.Background())).To(MatchError("panic (string)"))
		})
	})
})
