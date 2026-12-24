package ogenhealth_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	ogenhealth "github.com/ogen-contrib/ogen-health"
)

func ExampleNew() {
	health := ogenhealth.New(
		ogenhealth.WithReadiness(
			ogenhealth.Named("database", ogenhealth.CheckFunc(func(context.Context) error {
				return nil
			})),
		),
	)

	mux := http.NewServeMux()
	health.Mount(mux)

	for _, path := range []string{"/health/live", "/health/ready", "/health/startup"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		fmt.Printf("%s -> %d (%s)\n", path, rec.Code, rec.Header().Get("Cache-Control"))
	}

	// Output:
	// /health/live -> 200 (no-store)
	// /health/ready -> 200 (no-store)
	// /health/startup -> 200 (no-store)
}

func ExampleController_Drain() {
	health := ogenhealth.New()

	// Normal traffic: both probes answer 200.
	rec := httptest.NewRecorder()
	health.Ready(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	fmt.Println("before drain ready:", rec.Code)

	// On SIGTERM: drain readiness while keeping liveness 200.
	health.Drain()

	recReady := httptest.NewRecorder()
	health.Ready(recReady, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	fmt.Println("during drain ready:", recReady.Code)

	recLive := httptest.NewRecorder()
	health.Live(recLive, httptest.NewRequest(http.MethodGet, "/health/live", nil))
	fmt.Println("during drain live:", recLive.Code)

	// Output:
	// before drain ready: 200
	// during drain ready: 503
	// during drain live: 200
}

func ExampleLatch() {
	runs := 0
	migrations := ogenhealth.Latch(
		ogenhealth.Named("migrations", ogenhealth.CheckFunc(func(context.Context) error {
			runs++
			return nil
		})),
		25*time.Second,
	)

	_ = migrations.Check(context.Background())
	_ = migrations.Check(context.Background())
	fmt.Println("executions:", runs)

	// Output:
	// executions: 1
}

func ExampleCache() {
	runs := 0
	ping := ogenhealth.Cache(
		ogenhealth.Named("postgres", ogenhealth.CheckFunc(func(context.Context) error {
			runs++
			return nil
		})),
		time.Second,
	)

	_ = ping.Check(context.Background())
	_ = ping.Check(context.Background())
	fmt.Println("executions:", runs)

	// Output:
	// executions: 1
}

func ExampleWithResponder() {
	health := ogenhealth.New(
		ogenhealth.WithReadiness(
			ogenhealth.Named("postgres", ogenhealth.CheckFunc(func(context.Context) error { return nil })),
		),
		ogenhealth.WithResponder(func(w http.ResponseWriter, _ *http.Request, report ogenhealth.Report) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(report.Status)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"probe":  report.Probe,
				"status": report.Status,
				"checks": len(report.Results),
			})
		}),
	)

	rec := httptest.NewRecorder()
	health.Ready(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	fmt.Print(rec.Body.String())

	// Output:
	// {"checks":1,"probe":"ready","status":200}
}
