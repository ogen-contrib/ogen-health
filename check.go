package ogenhealth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// ErrCheckInFlight is returned by [Latch] when a probe arrives while a previous
// detached execution of the wrapped check is still running.
var ErrCheckInFlight = errors.New("ogenhealth: check already in flight")

// Check probes a dependency or invariant of the process.
// Returning nil indicates health; a non-nil error explains why the check failed.
type Check interface {
	Check(ctx context.Context) error
}

// CheckFunc adapts an ordinary function to a [Check].
type CheckFunc func(ctx context.Context) error

// Check calls fn(ctx), returning nil if fn is nil.
func (fn CheckFunc) Check(ctx context.Context) error {
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

type namer interface {
	Name() string
}

func checkName(c Check) string {
	if n, ok := c.(namer); ok {
		return n.Name()
	}
	return ""
}

type namedCheck struct {
	name  string
	check Check
}

// Named attaches a stable identifier to check for server-side failure logs and
// custom [WithResponder] callbacks. If check exposes Name() string on its own,
// [Controller] picks it up automatically without requiring Named.
// If check is nil, Named returns nil.
func Named(name string, check Check) Check {
	if check == nil {
		return nil
	}
	return &namedCheck{
		name:  name,
		check: check,
	}
}

func (c *namedCheck) Name() string {
	return c.name
}

func (c *namedCheck) Check(ctx context.Context) error {
	return c.check.Check(ctx)
}

// invokeCheck executes check.Check(ctx) and converts any panic (other than
// http.ErrAbortHandler) into a privacy-safe "panic (<type>)" error so raw panic
// payloads are not leaked and worker goroutines never crash the process.
func invokeCheck(ctx context.Context, check Check) (err error) {
	if check == nil {
		return nil
	}
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		if rerr, ok := recovered.(error); ok && errors.Is(rerr, http.ErrAbortHandler) {
			panic(recovered)
		}
		err = fmt.Errorf("panic (%T)", recovered)
	}()
	return check.Check(ctx)
}
