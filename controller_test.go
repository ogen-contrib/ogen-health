package ogenhealth_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	ogenhealth "github.com/ogen-contrib/ogen-health"
)

type customNamedCheck struct {
	name string
	err  error
}

func (c customNamedCheck) Name() string { return c.name }

func (c customNamedCheck) Check(context.Context) error { return c.err }

var _ = Describe("Controller", func() {
	Describe("Default behavior and HTTP method semantics", func() {
		DescribeTable("answers 200 OK on GET/HEAD and 405 on other methods",
			func(makeController func() *ogenhealth.Controller) {
				ctrl := makeController()
				mux := http.NewServeMux()
				ctrl.Mount(mux)
				handlers := []http.Handler{mux, ctrl.Handler()}

				for _, h := range handlers {
					for _, path := range []string{
						ogenhealth.DefaultLivePath,
						ogenhealth.DefaultReadyPath,
						ogenhealth.DefaultStartupPath,
					} {
						for _, method := range []string{http.MethodGet, http.MethodHead} {
							rec := httptest.NewRecorder()
							h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
							Expect(rec.Code).To(Equal(http.StatusOK))
							Expect(rec.Body.Len()).To(Equal(0))
							Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
						}

						for _, method := range []string{
							http.MethodPost,
							http.MethodPut,
							http.MethodPatch,
							http.MethodDelete,
							http.MethodOptions,
						} {
							rec := httptest.NewRecorder()
							h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
							Expect(rec.Code).To(Equal(http.StatusMethodNotAllowed))
							Expect(rec.Body.Len()).To(Equal(0))
							Expect(rec.Header().Get("Allow")).To(Equal("GET, HEAD"))
							Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
						}
					}
				}

				// Direct handler calls enforce identical method semantics.
				for _, fn := range []http.HandlerFunc{ctrl.Live, ctrl.Ready, ctrl.Started} {
					rec := httptest.NewRecorder()
					fn(rec, httptest.NewRequest(http.MethodPost, "/", nil))
					Expect(rec.Code).To(Equal(http.StatusMethodNotAllowed))
					Expect(rec.Header().Get("Allow")).To(Equal("GET, HEAD"))
					Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
					Expect(rec.Body.Len()).To(Equal(0))
				}
			},
			Entry("zero-value &Controller{}", func() *ogenhealth.Controller { return &ogenhealth.Controller{} }),
			Entry("New()", func() *ogenhealth.Controller { return ogenhealth.New() }),
		)

		It("treats Mount(nil) and nil options/checks safely", func() {
			ctrl := ogenhealth.New(
				nil,
				ogenhealth.WithLiveness(nil),
				ogenhealth.WithReadiness(nil),
				ogenhealth.WithStartup(nil),
				ogenhealth.WithTimeout(0),
				ogenhealth.WithLiveTimeout(-time.Second),
				ogenhealth.WithReadyTimeout(0),
				ogenhealth.WithStartupTimeout(-time.Millisecond),
			)
			Expect(func() { ctrl.Mount(nil) }).NotTo(Panic())

			ctrl.Liveness(nil).Readiness(nil).Startup(nil)

			for _, path := range []string{"/health/live", "/health/ready", "/health/startup"} {
				rec := httptest.NewRecorder()
				ctrl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				Expect(rec.Code).To(Equal(http.StatusOK))
			}
		})
	})

	Describe("Probe check evaluation", func() {
		var capture *logCapture

		BeforeEach(func() {
			capture = newLogCapture()
		})

		It("passes when all checks return nil and returns 503 when any check fails", func() {
			var failLive, failReady, failStartup atomic.Bool

			ctrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithLiveness(ogenhealth.CheckFunc(func(context.Context) error {
					if failLive.Load() {
						return errors.New("live failed")
					}
					return nil
				})),
				ogenhealth.WithReadiness(ogenhealth.CheckFunc(func(context.Context) error {
					if failReady.Load() {
						return errors.New("ready failed")
					}
					return nil
				})),
				ogenhealth.WithStartup(ogenhealth.CheckFunc(func(context.Context) error {
					if failStartup.Load() {
						return errors.New("startup failed")
					}
					return nil
				})),
			)
			h := ctrl.Handler()

			for _, path := range []string{"/health/live", "/health/ready", "/health/startup"} {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				Expect(rec.Code).To(Equal(http.StatusOK))
				Expect(rec.Body.Len()).To(Equal(0))
			}

			failLive.Store(true)
			failReady.Store(true)
			failStartup.Store(true)

			for _, path := range []string{"/health/live", "/health/ready", "/health/startup"} {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
				Expect(rec.Body.Len()).To(Equal(0))
				Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
			}
		})

		It("returns 503 when a check exceeds the shared or per-probe timeout", func() {
			slowCheck := ogenhealth.CheckFunc(func(ctx context.Context) error {
				select {
				case <-time.After(200 * time.Millisecond):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})

			// Per-probe override is respected even when WithTimeout appears after it.
			ctrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithLiveTimeout(30*time.Millisecond),
				ogenhealth.WithReadyTimeout(30*time.Millisecond),
				ogenhealth.WithStartupTimeout(30*time.Millisecond),
				ogenhealth.WithTimeout(5*time.Second),
				ogenhealth.WithLiveness(ogenhealth.Named("live-slow", slowCheck)),
				ogenhealth.WithReadiness(ogenhealth.Named("ready-slow", slowCheck)),
				ogenhealth.WithStartup(ogenhealth.Named("startup-slow", slowCheck)),
			)
			h := ctrl.Handler()

			for _, tc := range []struct {
				path  string
				probe string
				check string
			}{
				{"/health/live", "live", "live-slow"},
				{"/health/ready", "ready", "ready-slow"},
				{"/health/startup", "startup", "startup-slow"},
			} {
				capture.Reset()
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
				Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))

				entries := capture.Entries()
				Expect(entries).To(HaveLen(1))
				Expect(entries[0]["level"]).To(Equal("WARN"))
				Expect(entries[0]["probe"]).To(Equal(tc.probe))
				Expect(entries[0]["check"]).To(Equal(tc.check))
				Expect(entries[0]).To(HaveKey("timeout"))
				Expect(entries[0]["error"]).To(ContainSubstring(context.DeadlineExceeded.Error()))
			}
		})

		It("executes 2+ checks concurrently within the shared timeout", func() {
			sleepCheck := func() ogenhealth.Check {
				return ogenhealth.CheckFunc(func(ctx context.Context) error {
					select {
					case <-time.After(40 * time.Millisecond):
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
			}

			ctrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithTimeout(120*time.Millisecond),
				ogenhealth.WithReadiness(sleepCheck(), sleepCheck(), sleepCheck()),
			)

			start := time.Now()
			rec := httptest.NewRecorder()
			ctrl.Ready(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			elapsed := time.Since(start)

			Expect(rec.Code).To(Equal(http.StatusOK))
			Expect(elapsed).To(BeNumerically("<", 100*time.Millisecond))
		})

		It("recovers panicking checks safely on both inline (1-check) and concurrent (2+-check) paths", func() {
			inlineCtrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithReadiness(ogenhealth.Named("boom", ogenhealth.CheckFunc(func(context.Context) error {
					panic("secret-dsn-password")
				}))),
			)

			rec := httptest.NewRecorder()
			Expect(func() {
				inlineCtrl.Ready(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			}).NotTo(Panic())
			Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
			Expect(rec.Body.Len()).To(Equal(0))

			entries := capture.Entries()
			Expect(entries).To(HaveLen(1))
			Expect(entries[0]["check"]).To(Equal("boom"))
			Expect(entries[0]["error"]).To(Equal("panic (string)"))
			Expect(entries[0]["error"]).NotTo(ContainSubstring("secret-dsn-password"))

			capture.Reset()
			concurrentCtrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithReadiness(
					ogenhealth.Named("ok", ogenhealth.CheckFunc(func(context.Context) error { return nil })),
					ogenhealth.Named("worker-panic", ogenhealth.CheckFunc(func(context.Context) error {
						panic(42)
					})),
				),
			)

			rec2 := httptest.NewRecorder()
			Expect(func() {
				concurrentCtrl.Ready(rec2, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			}).NotTo(Panic())
			Expect(rec2.Code).To(Equal(http.StatusServiceUnavailable))

			entries = capture.Entries()
			Expect(entries).To(HaveLen(1))
			Expect(entries[0]["check"]).To(Equal("worker-panic"))
			Expect(entries[0]["error"]).To(Equal("panic (int)"))
		})

		It("re-panics http.ErrAbortHandler without swallowing it", func() {
			ctrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithReadiness(ogenhealth.CheckFunc(func(context.Context) error {
					panic(http.ErrAbortHandler)
				})),
			)
			Expect(func() {
				ctrl.Ready(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			}).To(PanicWith(http.ErrAbortHandler))
		})
	})

	Describe("Graceful draining", func() {
		It("makes /health/ready answer 503 quietly while /health/live stays 200, and restores on SetDraining(false)", func() {
			capture := newLogCapture()
			var calls atomic.Int32

			ctrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithReadiness(ogenhealth.Named("db", ogenhealth.CheckFunc(func(context.Context) error {
					calls.Add(1)
					return nil
				}))),
			)
			h := ctrl.Handler()

			Expect(ctrl.IsDraining()).To(BeFalse())

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(rec.Code).To(Equal(http.StatusOK))
			Expect(calls.Load()).To(Equal(int32(1)))

			ctrl.Drain()
			Expect(ctrl.IsDraining()).To(BeTrue())

			// Readiness returns 503 without executing checks or logging warnings.
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
			Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
			Expect(calls.Load()).To(Equal(int32(1)))
			Expect(capture.Entries()).To(BeEmpty())

			// Liveness and startup remain unaffected by draining.
			for _, path := range []string{"/health/live", "/health/startup"} {
				rec = httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				Expect(rec.Code).To(Equal(http.StatusOK))
			}

			ctrl.SetDraining(false)
			Expect(ctrl.IsDraining()).To(BeFalse())

			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(rec.Code).To(Equal(http.StatusOK))
			Expect(calls.Load()).To(Equal(int32(2)))
		})
	})

	Describe("Logging and custom Responder", func() {
		It("logs WARN with probe, optional check name, and error; respects WithLogFailures(false) and dynamic slog.Default()", func() {
			capture := newLogCapture()
			ctrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithReadiness(
					ogenhealth.CheckFunc(func(context.Context) error { return errors.New("unnamed failure") }),
					customNamedCheck{name: "custom-namer", err: errors.New("custom failure")},
					ogenhealth.Named("postgres", ogenhealth.CheckFunc(func(context.Context) error { return errors.New("pg down") })),
				),
			)

			rec := httptest.NewRecorder()
			ctrl.Ready(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))

			entries := capture.Entries()
			Expect(entries).To(HaveLen(3))

			Expect(entries[0]["level"]).To(Equal("WARN"))
			Expect(entries[0]["probe"]).To(Equal("ready"))
			Expect(entries[0]).NotTo(HaveKey("check"))
			Expect(entries[0]).NotTo(HaveKey("timeout"))
			Expect(entries[0]["error"]).To(Equal("unnamed failure"))

			Expect(entries[1]["check"]).To(Equal("custom-namer"))
			Expect(entries[1]["error"]).To(Equal("custom failure"))

			Expect(entries[2]["check"]).To(Equal("postgres"))
			Expect(entries[2]["error"]).To(Equal("pg down"))

			// Suppressed when WithLogFailures(false).
			capture.Reset()
			quietCtrl := ogenhealth.New(
				ogenhealth.WithLogger(capture.Logger()),
				ogenhealth.WithLogFailures(false),
				ogenhealth.WithReadiness(ogenhealth.CheckFunc(func(context.Context) error { return errors.New("silent") })),
			)
			quietCtrl.Ready(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(capture.Entries()).To(BeEmpty())

			// Suppressed when logger level is above WARN.
			capture.Reset()
			capture.SetLevel(slog.LevelError)
			ctrl.Ready(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(capture.Entries()).To(BeEmpty())

			// Resolves slog.Default() dynamically when WithLogger is omitted.
			defaultCapture := newLogCapture()
			prevDefault := slog.Default()
			slog.SetDefault(defaultCapture.Logger())
			DeferCleanup(func() { slog.SetDefault(prevDefault) })

			defaultCtrl := ogenhealth.New(
				ogenhealth.WithReadiness(ogenhealth.Named("redis", ogenhealth.CheckFunc(func(context.Context) error {
					return errors.New("dial refused")
				}))),
			)
			defaultCtrl.Ready(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			defaultEntries := defaultCapture.Entries()
			Expect(defaultEntries).To(HaveLen(1))
			Expect(defaultEntries[0]["check"]).To(Equal("redis"))
		})

		It("passes the full Report to WithResponder for healthy, failing, and draining probes", func() {
			var captured []ogenhealth.Report
			responder := func(w http.ResponseWriter, _ *http.Request, report ogenhealth.Report) {
				captured = append(captured, report)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(report.Status)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"probe":    report.Probe,
					"status":   report.Status,
					"draining": report.Draining,
					"checks":   len(report.Results),
				})
			}

			ctrl := ogenhealth.New(
				ogenhealth.WithLogFailures(false),
				ogenhealth.WithResponder(responder),
				ogenhealth.WithReadiness(
					ogenhealth.Named("ok-dep", ogenhealth.CheckFunc(func(context.Context) error { return nil })),
					ogenhealth.Named("bad-dep", ogenhealth.CheckFunc(func(context.Context) error { return errors.New("broken") })),
				),
			)

			rec := httptest.NewRecorder()
			ctrl.Ready(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(rec.Code).To(Equal(http.StatusServiceUnavailable))
			Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
			Expect(rec.Header().Get("Content-Type")).To(Equal("application/json"))

			Expect(captured).To(HaveLen(1))
			Expect(captured[0].Probe).To(Equal(ogenhealth.ProbeReady))
			Expect(captured[0].Status).To(Equal(http.StatusServiceUnavailable))
			Expect(captured[0].Draining).To(BeFalse())
			Expect(captured[0].Results).To(HaveLen(2))
			Expect(captured[0].Results[0].Name).To(Equal("ok-dep"))
			Expect(captured[0].Results[0].Err).To(BeNil())
			Expect(captured[0].Results[1].Name).To(Equal("bad-dep"))
			Expect(captured[0].Results[1].Err).To(MatchError("broken"))

			// Draining probe report.
			ctrl.Drain()
			recDrain := httptest.NewRecorder()
			ctrl.Ready(recDrain, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			Expect(recDrain.Code).To(Equal(http.StatusServiceUnavailable))
			Expect(captured).To(HaveLen(2))
			Expect(captured[1].Draining).To(BeTrue())
			Expect(captured[1].Results).To(BeEmpty())

			// Healthy 0-check liveness report.
			recLive := httptest.NewRecorder()
			ctrl.Live(recLive, httptest.NewRequest(http.MethodGet, "/health/live", nil))
			Expect(recLive.Code).To(Equal(http.StatusOK))
			Expect(captured).To(HaveLen(3))
			Expect(captured[2].Probe).To(Equal(ogenhealth.ProbeLive))
			Expect(captured[2].Status).To(Equal(http.StatusOK))
		})
	})

	Describe("Custom paths and disabled routes", func() {
		It("supports custom paths and disables routes configured with empty strings on Mount and Handler()", func() {
			ctrl := ogenhealth.New(
				ogenhealth.WithLivePath("/livez"),
				ogenhealth.WithReadyPath("/readyz"),
				ogenhealth.WithStartupPath(""),
			)

			mux := http.NewServeMux()
			ctrl.Mount(mux)

			for _, h := range []http.Handler{mux, ctrl.Handler()} {
				for _, path := range []string{"/livez", "/readyz"} {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
					Expect(rec.Code).To(Equal(http.StatusOK))
				}

				for _, path := range []string{"/health/live", "/health/ready", "/health/startup"} {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
					Expect(rec.Code).To(Equal(http.StatusNotFound))
				}
			}

			// Disabling live and ready while enabling custom startup path.
			startupOnly := ogenhealth.New(
				ogenhealth.WithLivePath(""),
				ogenhealth.WithReadyPath(""),
				ogenhealth.WithStartupPath("/startedz"),
			)
			rec := httptest.NewRecorder()
			startupOnly.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/startedz", nil))
			Expect(rec.Code).To(Equal(http.StatusOK))

			for _, path := range []string{"/health/live", "/health/ready"} {
				rec := httptest.NewRecorder()
				startupOnly.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				Expect(rec.Code).To(Equal(http.StatusNotFound))
			}
		})
	})

	Describe("Concurrency safety", func() {
		It("handles concurrent registration, drain toggles, and probes without races", func() {
			ctrl := ogenhealth.New(ogenhealth.WithLogFailures(false))
			h := ctrl.Handler()

			var wg sync.WaitGroup
			for i := range 8 {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					for range 20 {
						ctrl.Readiness(ogenhealth.CheckFunc(func(context.Context) error { return nil }))
						ctrl.SetDraining(idx%2 == 0)
						rec := httptest.NewRecorder()
						h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
						Expect(rec.Code).To(BeElementOf(http.StatusOK, http.StatusServiceUnavailable))

						recLive := httptest.NewRecorder()
						h.ServeHTTP(recLive, httptest.NewRequest(http.MethodGet, "/health/live", nil))
						Expect(recLive.Code).To(Equal(http.StatusOK))
					}
				}(i)
			}
			wg.Wait()
		})
	})
})
