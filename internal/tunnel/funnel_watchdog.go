package tunnel

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// FunnelEvent records a Tailscale Funnel watchdog observation or self-heal action.
type FunnelEvent struct {
	Time   time.Time
	Kind   string // "dropped", "recovered", "failed"
	Detail string
}

// FunnelWatchdog periodically verifies Tailscale Funnel status and re-enables
// Funnel automatically if it drops (e.g. after sleep/wake or network switch).
type FunnelWatchdog struct {
	port     int
	interval time.Duration
	checkFn  func() (string, error)
	healFn   func(port int) (string, error)
	onChange func(healthy bool, ev FunnelEvent)

	mu      sync.Mutex
	healthy bool
	lastChk time.Time
	lastURL string
	events  []FunnelEvent
}

// NewFunnelWatchdog creates a watchdog for Tailscale Funnel on port.
func NewFunnelWatchdog(port int, interval time.Duration, onChange func(healthy bool, ev FunnelEvent)) *FunnelWatchdog {
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	return &FunnelWatchdog{
		port:     port,
		interval: interval,
		checkFn:  checkFunnelStatusURL,
		healFn:   EnableFunnel,
		onChange: onChange,
		healthy:  true,
	}
}

// Start runs the watchdog loop until ctx is canceled.
func (w *FunnelWatchdog) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.CheckOnce()
			}
		}
	}()
}

// CheckOnce verifies Funnel status and attempts self-healing if it dropped.
func (w *FunnelWatchdog) CheckOnce() bool {
	url, err := w.checkFn()
	now := time.Now()
	if err == nil && strings.TrimSpace(url) != "" {
		w.mu.Lock()
		wasHealthy := w.healthy
		w.healthy = true
		w.lastChk = now
		w.lastURL = url
		w.mu.Unlock()
		if !wasHealthy {
			ev := FunnelEvent{Time: now, Kind: "recovered", Detail: "Funnel 已恢复：" + url}
			w.recordEvent(ev)
			if w.onChange != nil {
				w.onChange(true, ev)
			}
		}
		return true
	}

	dropDetail := "未检测到活跃的 Tailscale Funnel"
	if err != nil {
		dropDetail = err.Error()
	}
	dropEv := FunnelEvent{Time: now, Kind: "dropped", Detail: dropDetail}
	w.recordEvent(dropEv)
	if w.onChange != nil {
		w.onChange(false, dropEv)
	}

	healedURL, healErr := w.healFn(w.port)
	now = time.Now()
	if healErr == nil && strings.TrimSpace(healedURL) != "" {
		w.mu.Lock()
		w.healthy = true
		w.lastChk = now
		w.lastURL = healedURL
		w.mu.Unlock()
		recEv := FunnelEvent{Time: now, Kind: "recovered", Detail: "已自动重建 Funnel：" + healedURL}
		w.recordEvent(recEv)
		if w.onChange != nil {
			w.onChange(true, recEv)
		}
		return true
	}

	failDetail := "自动重建 Funnel 失败"
	if healErr != nil {
		failDetail = "自动重建 Funnel 失败：" + healErr.Error()
	}
	w.mu.Lock()
	w.healthy = false
	w.lastChk = now
	w.mu.Unlock()
	failEv := FunnelEvent{Time: now, Kind: "failed", Detail: failDetail}
	w.recordEvent(failEv)
	if w.onChange != nil {
		w.onChange(false, failEv)
	}
	return false
}

// Healthy reports the latest known Funnel health state.
func (w *FunnelWatchdog) Healthy() bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.healthy
}

// Events returns up to limit recent watchdog events, newest first.
func (w *FunnelWatchdog) Events(limit int) []FunnelEvent {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(w.events)
	if n == 0 {
		return nil
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]FunnelEvent, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, w.events[i])
	}
	return out
}

func (w *FunnelWatchdog) recordEvent(ev FunnelEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	const maxEvents = 30
	if len(w.events) >= maxEvents {
		copy(w.events, w.events[1:])
		w.events[len(w.events)-1] = ev
		return
	}
	w.events = append(w.events, ev)
}

func checkFunnelStatusURL() (string, error) {
	bin := FindTailscale()
	if bin == "" {
		return "", exec.ErrNotFound
	}
	out, err := exec.Command(bin, "funnel", "status", "--json").CombinedOutput()
	if err != nil {
		return "", err
	}
	var parsed any
	if json.Unmarshal(out, &parsed) == nil {
		if u := FunnelURLFromStatus(parsed); u != "" {
			return u, nil
		}
	}
	if u := FunnelURLFromText(string(out)); u != "" {
		return u, nil
	}
	return "", nil
}
