package ogenhealth

import (
	"log/slog"
	"net/http"
	"time"
)

const (
	// DefaultTimeout is the default shared timeout across checks for a single
	// probe request.
	DefaultTimeout = 2 * time.Second
	// DefaultLivePath is the default HTTP route for liveness probes.
	DefaultLivePath = "/health/live"
	// DefaultReadyPath is the default HTTP route for readiness probes.
	DefaultReadyPath = "/health/ready"
	// DefaultStartupPath is the default HTTP route for startup probes.
	DefaultStartupPath = "/health/startup"
)

// ProbeKind identifies which probe endpoint handled a request.
type ProbeKind string

const (
	// ProbeLive identifies the liveness probe.
	ProbeLive ProbeKind = "live"
	// ProbeReady identifies the readiness probe.
	ProbeReady ProbeKind = "ready"
	// ProbeStartup identifies the startup probe.
	ProbeStartup ProbeKind = "startup"
)

// CheckResult captures the outcome of a single [Check] within a probe run.
type CheckResult struct {
	Name     string
	Err      error
	Duration time.Duration
}

// Report describes the complete result of a probe request passed to a custom
// [WithResponder] callback.
type Report struct {
	Probe    ProbeKind
	Status   int
	Draining bool
	Results  []CheckResult
}

// Option configures a [Controller] constructed via [New].
type Option func(*Controller)

// WithLiveness registers one or more liveness checks on the controller.
// Nil checks are ignored.
func WithLiveness(checks ...Check) Option {
	return func(c *Controller) {
		c.Liveness(checks...)
	}
}

// WithReadiness registers one or more readiness checks on the controller.
// Nil checks are ignored.
func WithReadiness(checks ...Check) Option {
	return func(c *Controller) {
		c.Readiness(checks...)
	}
}

// WithStartup registers one or more startup checks on the controller.
// Nil checks are ignored.
func WithStartup(checks ...Check) Option {
	return func(c *Controller) {
		c.Startup(checks...)
	}
}

// WithTimeout sets the shared default timeout across liveness, readiness, and
// startup probes (defaults to [DefaultTimeout], 2s). Non-positive durations are
// ignored.
func WithTimeout(d time.Duration) Option {
	return func(c *Controller) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithLiveTimeout overrides the probe timeout for liveness checks.
// Non-positive durations are ignored.
func WithLiveTimeout(d time.Duration) Option {
	return func(c *Controller) {
		if d > 0 {
			c.liveTimeout = d
		}
	}
}

// WithReadyTimeout overrides the probe timeout for readiness checks.
// Non-positive durations are ignored.
func WithReadyTimeout(d time.Duration) Option {
	return func(c *Controller) {
		if d > 0 {
			c.readyTimeout = d
		}
	}
}

// WithStartupTimeout overrides the probe timeout for startup checks.
// Non-positive durations are ignored.
func WithStartupTimeout(d time.Duration) Option {
	return func(c *Controller) {
		if d > 0 {
			c.startupTimeout = d
		}
	}
}

// WithLivePath sets the HTTP route mounted for liveness probes (defaults to
// [DefaultLivePath]). Passing "" disables mounting the liveness route in
// [Controller.Mount] and [Controller.Handler].
func WithLivePath(path string) Option {
	return func(c *Controller) {
		c.livePath = path
		c.livePathSet = true
	}
}

// WithReadyPath sets the HTTP route mounted for readiness probes (defaults to
// [DefaultReadyPath]). Passing "" disables mounting the readiness route in
// [Controller.Mount] and [Controller.Handler].
func WithReadyPath(path string) Option {
	return func(c *Controller) {
		c.readyPath = path
		c.readyPathSet = true
	}
}

// WithStartupPath sets the HTTP route mounted for startup probes (defaults to
// [DefaultStartupPath]). Passing "" disables mounting the startup route in
// [Controller.Mount] and [Controller.Handler].
func WithStartupPath(path string) Option {
	return func(c *Controller) {
		c.startupPath = path
		c.startupPathSet = true
	}
}

// WithLogger sets the [*slog.Logger] used for server-side check failure logs.
// When nil or unset, [slog.Default] is resolved dynamically on each request.
func WithLogger(logger *slog.Logger) Option {
	return func(c *Controller) {
		c.logger = logger
	}
}

// WithLogFailures enables or disables server-side [slog.LevelWarn] logging of
// failed checks (enabled by default).
func WithLogFailures(enabled bool) Option {
	return func(c *Controller) {
		c.logFailuresDisabled = !enabled
	}
}

// WithResponder overrides the default empty-body HTTP response writer for probe
// responses (200 OK / 503 Service Unavailable). Cache-Control: no-store is set
// before fn is invoked. Passing nil restores the default empty-body responder.
func WithResponder(fn func(w http.ResponseWriter, r *http.Request, report Report)) Option {
	return func(c *Controller) {
		c.responder = fn
	}
}
