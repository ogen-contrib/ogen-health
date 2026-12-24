package ogenhealth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Controller serves liveness (/health/live), readiness (/health/ready), and
// startup (/health/startup) HTTP health probes.
//
// The zero value &Controller{} is immediately usable and behaves identically to
// New(): all three default routes are enabled, the default shared timeout is
// [DefaultTimeout] (2s), failure logging is enabled via [slog.Default], and
// probe responses emit empty-body 200/503 status codes with
// Cache-Control: no-store.
type Controller struct {
	mu sync.RWMutex

	liveChecks    []Check
	readyChecks   []Check
	startupChecks []Check

	timeout        time.Duration
	liveTimeout    time.Duration
	readyTimeout   time.Duration
	startupTimeout time.Duration

	livePath       string
	livePathSet    bool
	readyPath      string
	readyPathSet   bool
	startupPath    string
	startupPathSet bool

	logger              *slog.Logger
	logFailuresDisabled bool
	responder           func(w http.ResponseWriter, r *http.Request, report Report)

	draining atomic.Bool
}

// New constructs a [Controller] configured with opts.
func New(opts ...Option) *Controller {
	c := &Controller{}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Liveness appends checks to the liveness probe and returns c for chaining.
// Nil checks are ignored. Safe for concurrent use.
func (c *Controller) Liveness(checks ...Check) *Controller {
	c.mu.Lock()
	c.liveChecks = copyAppendChecks(c.liveChecks, checks)
	c.mu.Unlock()
	return c
}

// Readiness appends checks to the readiness probe and returns c for chaining.
// Nil checks are ignored. Safe for concurrent use.
func (c *Controller) Readiness(checks ...Check) *Controller {
	c.mu.Lock()
	c.readyChecks = copyAppendChecks(c.readyChecks, checks)
	c.mu.Unlock()
	return c
}

// Startup appends checks to the startup probe and returns c for chaining.
// Nil checks are ignored. Safe for concurrent use.
func (c *Controller) Startup(checks ...Check) *Controller {
	c.mu.Lock()
	c.startupChecks = copyAppendChecks(c.startupChecks, checks)
	c.mu.Unlock()
	return c
}

// Drain marks the controller as draining so readiness probes immediately answer
// 503 Service Unavailable without running checks or logging warnings, while
// liveness probes remain unaffected. Equivalent to SetDraining(true).
func (c *Controller) Drain() {
	c.draining.Store(true)
}

// SetDraining sets the graceful-shutdown draining state of the controller.
func (c *Controller) SetDraining(draining bool) {
	c.draining.Store(draining)
}

// IsDraining reports whether the controller is currently draining.
func (c *Controller) IsDraining() bool {
	return c.draining.Load()
}

// Mount registers all enabled probe routes on mux. Routes disabled via an empty
// path option (for example [WithStartupPath]("")) are skipped. If mux is nil,
// Mount is a no-op.
func (c *Controller) Mount(mux *http.ServeMux) {
	if mux == nil {
		return
	}

	c.mu.RLock()
	livePath := resolvePath(c.livePath, c.livePathSet, DefaultLivePath)
	readyPath := resolvePath(c.readyPath, c.readyPathSet, DefaultReadyPath)
	startupPath := resolvePath(c.startupPath, c.startupPathSet, DefaultStartupPath)
	c.mu.RUnlock()

	if livePath != "" {
		mux.HandleFunc(livePath, c.Live)
	}
	if readyPath != "" {
		mux.HandleFunc(readyPath, c.Ready)
	}
	if startupPath != "" {
		mux.HandleFunc(startupPath, c.Started)
	}
}

// Handler returns a standalone [http.Handler] serving all enabled probe routes.
func (c *Controller) Handler() http.Handler {
	mux := http.NewServeMux()
	c.Mount(mux)
	return mux
}

// Live handles liveness probe requests (GET and HEAD only).
// Unaffected by [Controller.Drain].
func (c *Controller) Live(w http.ResponseWriter, r *http.Request) {
	c.serveProbe(w, r, ProbeLive)
}

// Ready handles readiness probe requests (GET and HEAD only).
// When [Controller.IsDraining] is true, Ready answers 503 Service Unavailable
// immediately without executing checks or logging warnings.
func (c *Controller) Ready(w http.ResponseWriter, r *http.Request) {
	c.serveProbe(w, r, ProbeReady)
}

// Started handles startup probe requests (GET and HEAD only).
func (c *Controller) Started(w http.ResponseWriter, r *http.Request) {
	c.serveProbe(w, r, ProbeStartup)
}

func (c *Controller) serveProbe(w http.ResponseWriter, r *http.Request, kind ProbeKind) {
	w.Header().Set("Cache-Control", "no-store")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	c.mu.RLock()
	responder := c.responder
	logger := c.logger
	logFailures := !c.logFailuresDisabled

	if kind == ProbeReady && c.draining.Load() {
		c.mu.RUnlock()
		writeReport(w, r, responder, Report{
			Probe:    ProbeReady,
			Status:   http.StatusServiceUnavailable,
			Draining: true,
		})
		return
	}

	var (
		checks  []Check
		timeout time.Duration
	)
	switch kind {
	case ProbeLive:
		checks = c.liveChecks
		timeout = resolveTimeout(c.liveTimeout, c.timeout)
	case ProbeReady:
		checks = c.readyChecks
		timeout = resolveTimeout(c.readyTimeout, c.timeout)
	case ProbeStartup:
		checks = c.startupChecks
		timeout = resolveTimeout(c.startupTimeout, c.timeout)
	}
	c.mu.RUnlock()

	if len(checks) == 0 {
		writeReport(w, r, responder, Report{
			Probe:  kind,
			Status: http.StatusOK,
		})
		return
	}

	results := runChecks(r.Context(), checks, timeout)
	status := http.StatusOK
	for _, res := range results {
		if res.Err != nil {
			status = http.StatusServiceUnavailable
			break
		}
	}

	if status != http.StatusOK && logFailures {
		logFailedChecks(r.Context(), logger, kind, timeout, results)
	}

	writeReport(w, r, responder, Report{
		Probe:   kind,
		Status:  status,
		Results: results,
	})
}

func writeReport(
	w http.ResponseWriter,
	r *http.Request,
	responder func(w http.ResponseWriter, r *http.Request, report Report),
	report Report,
) {
	if responder != nil {
		responder(w, r, report)
		return
	}
	w.WriteHeader(report.Status)
}

func runChecks(parent context.Context, checks []Check, timeout time.Duration) []CheckResult {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	if len(checks) == 1 {
		start := time.Now()
		err := invokeCheck(ctx, checks[0])
		return []CheckResult{
			{
				Name:     checkName(checks[0]),
				Err:      err,
				Duration: time.Since(start),
			},
		}
	}

	results := make([]CheckResult, len(checks))
	var wg sync.WaitGroup
	wg.Add(len(checks))
	for i, check := range checks {
		go func(idx int, chk Check) {
			defer wg.Done()
			start := time.Now()
			err := invokeCheck(ctx, chk)
			results[idx] = CheckResult{
				Name:     checkName(chk),
				Err:      err,
				Duration: time.Since(start),
			}
		}(i, check)
	}
	wg.Wait()
	return results
}

func logFailedChecks(
	ctx context.Context,
	logger *slog.Logger,
	probe ProbeKind,
	timeout time.Duration,
	results []CheckResult,
) {
	if logger == nil {
		logger = slog.Default()
	}
	if !logger.Enabled(ctx, slog.LevelWarn) {
		return
	}

	for _, res := range results {
		if res.Err == nil {
			continue
		}

		attrs := make([]slog.Attr, 0, 4)
		attrs = append(attrs, slog.String("probe", string(probe)))
		if res.Name != "" {
			attrs = append(attrs, slog.String("check", res.Name))
		}

		msg := "health check failed"
		if errors.Is(res.Err, context.DeadlineExceeded) {
			msg = "health check timed out"
			attrs = append(attrs, slog.Duration("timeout", timeout))
		}
		attrs = append(attrs, slog.Any("error", res.Err))

		logger.LogAttrs(ctx, slog.LevelWarn, msg, attrs...)
	}
}

func resolvePath(path string, isSet bool, defaultPath string) string {
	if isSet {
		return path
	}
	return defaultPath
}

func resolveTimeout(override, shared time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	if shared > 0 {
		return shared
	}
	return DefaultTimeout
}

func copyAppendChecks(existing, added []Check) []Check {
	validCount := 0
	for _, chk := range added {
		if chk != nil {
			validCount++
		}
	}
	if validCount == 0 {
		return existing
	}

	next := make([]Check, len(existing), len(existing)+validCount)
	copy(next, existing)
	for _, chk := range added {
		if chk != nil {
			next = append(next, chk)
		}
	}
	return next
}
