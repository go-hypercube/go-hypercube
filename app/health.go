package app

import (
	"context"

	"github.com/go-hypercube/go-hypercube/health"
)

// MarkUnready permanently closes readiness without cleaning up resources.
// Embedded servers should call this before stopping admission and draining.
func (app *App) MarkUnready() {
	app.stateMu.Lock()
	app.draining = true
	app.stateMu.Unlock()
}

// Liveness reports process lifecycle without executing dependency checks.
func (app *App) Liveness() health.Report {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if app.startupErr != nil || app.phase == phaseFailed {
		return health.Report{Status: health.Unavailable, Reason: "startup_failed"}
	}
	if app.phase == phaseStopped {
		return health.Report{Status: health.Unavailable, Reason: "stopped"}
	}
	return health.Report{Status: health.Healthy}
}

// readinessReasonLocked describes a closed readiness gate; stateMu must be held.
func (app *App) readinessReasonLocked() string {
	switch {
	case app.startupErr != nil || app.phase == phaseFailed:
		return "startup_failed"
	case app.phase == phaseStopped:
		return "stopped"
	case app.draining || app.phase == phaseStopping:
		return "draining"
	case app.phase != phaseBooted:
		return "starting"
	default:
		return ""
	}
}

// Readiness combines lifecycle state with explicitly selected checks. It never
// waits for startup. Callers must join probes before releasing their dependencies.
func (app *App) Readiness(ctx context.Context) health.Report {
	app.stateMu.Lock()
	reason := app.readinessReasonLocked()
	app.stateMu.Unlock()
	if reason != "" {
		return health.Report{Status: health.Unavailable, Reason: reason}
	}
	report := app.health.Check(ctx)
	app.stateMu.Lock()
	reason = app.readinessReasonLocked()
	app.stateMu.Unlock()
	if reason != "" {
		report.Status = health.Unavailable
		report.Reason = reason
	}
	return report
}
