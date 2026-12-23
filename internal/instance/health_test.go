package instance

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/luckfu/gemini-hands/internal/config"
)

func TestProbeHealthz(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer okSrv.Close()

	u, err := url.Parse(okSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	if !probeHealthz(Live{PID: 123, ListenHost: host, ListenPort: port}) {
		t.Fatal("expected healthy server to pass probeHealthz")
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer badSrv.Close()
	bu, _ := url.Parse(badSrv.URL)
	bhost, bportStr, _ := net.SplitHostPort(bu.Host)
	bport, _ := strconv.Atoi(bportStr)
	if probeHealthz(Live{PID: 123, ListenHost: bhost, ListenPort: bport}) {
		t.Fatal("expected 503 server to fail probeHealthz")
	}
}

func TestFindOrRecoverHealthyAndZombie(t *testing.T) {
	origFind := findLive
	origProbe := healthProbe
	origKill := killLive
	t.Cleanup(func() {
		findLive = origFind
		healthProbe = origProbe
		killLive = origKill
	})

	sample := &Live{PID: 9999, ListenHost: "127.0.0.1", ListenPort: 7676}

	// Case 1: healthy instance -> returned as live, never killed.
	killed := 0
	findLive = func(*config.Config) *Live { return sample }
	healthProbe = func(Live) bool { return true }
	killLive = func(l Live) { killed = l.PID }

	live, recovered := FindOrRecover(nil)
	if live == nil || live.PID != 9999 || recovered != 0 || killed != 0 {
		t.Fatalf("healthy case: live=%+v recovered=%d killed=%d", live, recovered, killed)
	}

	// Case 2: zombie instance (alive in OS, /healthz fails) -> killed & recovered.
	killed = 0
	healthProbe = func(Live) bool { return false }
	live, recovered = FindOrRecover(nil)
	if live != nil || recovered != 9999 || killed != 9999 {
		t.Fatalf("zombie case: live=%+v recovered=%d killed=%d", live, recovered, killed)
	}
}
