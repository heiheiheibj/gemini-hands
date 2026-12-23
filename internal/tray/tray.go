// Package tray provides an optional native Windows system tray icon with
// health status indicators, balloon alerts, and quick actions (zero CGO).
package tray

import "context"

// State represents the visual health color of the tray icon.
type State int

const (
	StateHealthy  State = iota // Green: server & tunnel healthy
	StateApproval              // Yellow: pending destructive command approval
	StateError                 // Red: tunnel dropped or health check failed
)

// Options configures the tray icon actions and URLs.
type Options struct {
	Version      string
	StatusURL    string
	ConfigURL    string
	ApprovalURL  string
	MCPURL       string
	OwnerToken   string
	OnRestart    func()
	OnStop       func()
	OnWake       func()
	OnExportDiag func() (string, error)
}

// Start launches the system tray icon on Windows and returns a Controller.
// On non-Windows platforms it returns a no-op Controller.
func Start(ctx context.Context, opt Options) *Controller {
	return startPlatform(ctx, opt)
}
