package tunnel

import (
	"errors"
	"testing"
	"time"
)

func TestFunnelWatchdogDropAndAutoHeal(t *testing.T) {
	w := NewFunnelWatchdog(7676, time.Minute, nil)
	healed := false
	w.checkFn = func() (string, error) {
		if !healed {
			return "", errors.New("funnel off")
		}
		return "https://demo.ts.net", nil
	}
	w.healFn = func(port int) (string, error) {
		healed = true
		return "https://demo.ts.net", nil
	}

	if ok := w.CheckOnce(); !ok {
		t.Fatal("expected CheckOnce to self-heal and return true")
	}
	if !w.Healthy() {
		t.Fatal("expected Healthy() == true after self-heal")
	}
	events := w.Events(10)
	if len(events) != 2 || events[0].Kind != "recovered" || events[1].Kind != "dropped" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestFunnelWatchdogHealFailure(t *testing.T) {
	w := NewFunnelWatchdog(7676, time.Minute, nil)
	w.checkFn = func() (string, error) { return "", errors.New("tailscale down") }
	w.healFn = func(port int) (string, error) { return "", errors.New("logged out") }

	if ok := w.CheckOnce(); ok {
		t.Fatal("expected CheckOnce to return false on heal failure")
	}
	if w.Healthy() {
		t.Fatal("expected Healthy() == false after heal failure")
	}
	events := w.Events(10)
	if len(events) != 2 || events[0].Kind != "failed" || events[1].Kind != "dropped" {
		t.Fatalf("unexpected events: %+v", events)
	}
}
