//go:build !windows

package tray

import "context"

// Controller manages a running tray icon.
type Controller struct{}

func startPlatform(context.Context, Options) *Controller { return &Controller{} }

// SetState updates the tray icon state and tooltip.
func (c *Controller) SetState(State, string) {}

// Notify displays a desktop notification balloon.
func (c *Controller) Notify(string, string) {}

// Close removes the tray icon.
func (c *Controller) Close() {}
