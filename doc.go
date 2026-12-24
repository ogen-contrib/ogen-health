// Package ogenhealth provides a zero-dependency, production-grade HTTP health
// probe library for Go services.
//
// It serves liveness (/health/live), readiness (/health/ready), and startup
// (/health/startup) probes on an [*http.ServeMux], as a standalone
// [http.Handler], or as individual [http.HandlerFunc] methods ([Controller.Live],
// [Controller.Ready], and [Controller.Started]).
//
// # Public-Listener Safety
//
// By default, every probe response sets Cache-Control: no-store and writes an
// empty body with only an HTTP status code (200 OK or 503 Service Unavailable,
// or 405 Method Not Allowed with Allow: GET, HEAD for non-GET/HEAD requests).
// Dependency names, hostnames, and error strings are never leaked on the wire.
// Instead, failed checks are logged server-side at [log/slog.LevelWarn] with
// structured probe, check, timeout, and error attributes. Internal services
// that want custom wire payloads (such as JSON) can supply [WithResponder].
//
// # Concurrency, Draining & Decorators
//
// Probes execute registered [Check] instances under a shared timeout with a
// zero-allocation fast path for 0 checks, inline execution for 1 check, and
// panic-safe concurrent goroutines for 2+ checks. Call [Controller.Drain] (or
// [Controller.SetDraining]) during graceful shutdown so /health/ready answers
// 503 quietly while /health/live stays 200. Wrap checks with [Named], [Latch],
// and [Cache] for structured identification, detached one-time startup checks,
// and singleflight TTL caching.
package ogenhealth
