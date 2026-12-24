# ogen-health

[![CI](https://github.com/ogen-contrib/ogen-health/actions/workflows/ci.yml/badge.svg)](https://github.com/ogen-contrib/ogen-health/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/ogen-contrib/ogen-health?include_prereleases)](https://github.com/ogen-contrib/ogen-health/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/ogen-contrib/ogen-health.svg)](https://pkg.go.dev/github.com/ogen-contrib/ogen-health)
[![License](https://img.shields.io/github/license/ogen-contrib/ogen-health)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev)

`ogenhealth` is a zero-dependency, production-grade HTTP health probe library for Go services. It serves liveness (`/health/live`), readiness (`/health/ready`), and startup (`/health/startup`) probes with public-listener safety by default, concurrent panic-safe check execution, graceful-shutdown draining, and reusable `Latch` and `Cache` check decorators.

## Features

- **Zero runtime dependencies:** 100% Go standard library (Ginkgo/Gomega are test-only).
- **Safe on public listeners by default:** Emits status-only empty bodies (`200 OK` / `503 Service Unavailable`, or `405 Method Not Allowed` with `Allow: GET, HEAD`) and `Cache-Control: no-store`—never leaking dependency names, hostnames, or raw error strings on the wire.
- **Structured server-side failure logging:** Logs failed checks at `slog.LevelWarn` with `probe`, `check` (when `Named` or implementing `Name() string`), `timeout` (on `context.DeadlineExceeded`), and `error`.
- **Fast, panic-safe concurrent execution:** Zero-allocation fast path for `0` checks, zero-goroutine inline execution for `1` check, and concurrent goroutines under a shared deadline with panic recovery (`"panic (<type>)"`) for `2+` checks.
- **Graceful-shutdown draining:** `Drain()` / `SetDraining(true)` switches `/health/ready` to quiet `503 Service Unavailable` responses (without executing checks or logging false-alarm warnings) while `/health/live` stays `200 OK`.
- **Reusable check decorators:** `Named(name, check)` for observability, `Latch(check, timeout)` for detached one-time startup/migration checks, and `Cache(check, ttl)` for singleflight-coalesced TTL caching.
- **Zero-value usable:** `&ogenhealth.Controller{}` behaves identically to `ogenhealth.New()`.

## Installation

```bash
go get github.com/ogen-contrib/ogen-health
```

## Usage

### Mounting on an `*http.ServeMux` alongside an ogen server

```go
health := ogenhealth.New(
    ogenhealth.WithReadiness(
        ogenhealth.Named("postgres", ogenhealth.Cache(ogenhealth.CheckFunc(db.Ping), 5*time.Second)),
        ogenhealth.Named("migrations", ogenhealth.Latch(migrationCheck, 25*time.Second)),
    ),
)

mux := http.NewServeMux()
health.Mount(mux)
mux.Handle("/", apiHandler)
```

For worker or broker processes that do not expose an API, serve `health.Handler()` directly on your HTTP server, or bind individual `http.HandlerFunc` methods (`health.Live`, `health.Ready`, `health.Started`).

### Graceful shutdown draining

Call `health.Drain()` as soon as `SIGTERM` arrives so load balancers stop routing traffic during your `ShutdownDelay` window while orchestrators keep the pod alive:

```go
sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
defer stop()

<-sigCtx.Done()
health.Drain() // /health/ready -> 503 quietly; /health/live -> stays 200
time.Sleep(shutdownDelay)
_ = srv.Shutdown(shutdownCtx)
```

### Custom wire format for internal listeners

Services behind an internal listener can supply `WithResponder` to serialize the full `ogenhealth.Report`:

```go
health := ogenhealth.New(
    ogenhealth.WithReadiness(
        ogenhealth.Named("postgres", ogenhealth.CheckFunc(db.Ping)),
    ),
    ogenhealth.WithResponder(func(w http.ResponseWriter, _ *http.Request, report ogenhealth.Report) {
        w.Header().Set("Content-Type", "application/json")
        w.WriteHeader(report.Status)
        _ = json.NewEncoder(w).Encode(report)
    }),
)
```

## Options & Log Schema Reference

### Functional Options

| Category | Option | Default |
| --- | --- | --- |
| Checks | `WithLiveness(checks...)`, `WithReadiness(checks...)`, `WithStartup(checks...)` | No checks (`200 OK`) |
| Timeouts | `WithTimeout(d)`, `WithLiveTimeout(d)`, `WithReadyTimeout(d)`, `WithStartupTimeout(d)` | `DefaultTimeout` (`2s`) |
| Paths | `WithLivePath(p)`, `WithReadyPath(p)`, `WithStartupPath(p)` (`""` disables route) | `/health/live`, `/health/ready`, `/health/startup` |
| Logging | `WithLogger(logger)`, `WithLogFailures(bool)` | Dynamic `slog.Default()`, `true` |
| Wire Format | `WithResponder(fn)` | Empty body (`200` / `503`) with `Cache-Control: no-store` |

### Failure Log Attributes (`slog.LevelWarn`)

| Attribute | Presence | Description |
| --- | --- | --- |
| `probe` | Always | `"live"`, `"ready"`, or `"startup"` |
| `check` | When named | Value returned by `Name() string` (e.g. via `Named`) |
| `timeout` | On deadline exceeded | Effective probe timeout (`slog.Duration`) |
| `error` | Always | Check error (or `"panic (<type>)"` on recovered panic) |

## Development

### Nix

```bash
nix develop
make lint
make test
```

### Run tests

```bash
go tool ginkgo run -v -r --race -coverprofile=coverage.out -covermode=atomic ./...
```

## License

[MIT](LICENSE)
