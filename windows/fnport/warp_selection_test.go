package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
)

// A blocked Epic DNS request must neither delay the first endpoint attempt nor
// outlive the WARP session, including when endpoint selection itself fails.
func TestWarpStartupWithBlockedDNS(t *testing.T) {
	for _, outcome := range []string{"stop", "no endpoint"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			relay := &tcpRelay{ctx: ctx}
			lookupStarted := make(chan struct{})
			lookupStopped := make(chan struct{})
			lookup := func(ctx context.Context, host string) []netip.Addr {
				close(lookupStarted)
				<-ctx.Done()
				close(lookupStopped)
				return nil
			}
			called := false
			connect := func(ws warpSettings) (*warpTunnel, error) {
				select {
				case <-lookupStarted:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				called = ctx.Err() == nil
				if !relay.warpWait.Load() || !relay.warpName("epicgames.com") {
					t.Error("Epic policy was not installed before endpoint selection")
				}
				if outcome == "stop" {
					cancel()
					return nil, ws.ctx.Err()
				}
				return nil, errors.New("no endpoint")
			}
			runWarpSession(warpSettings{Always: true, Domains: []string{"epicgames.com"}}, relay, lookup, connect)
			if !called {
				t.Fatal("endpoint selection waited for DNS")
			}
			select {
			case <-lookupStopped:
			default:
				t.Fatal("DNS worker survived WARP shutdown")
			}
			if relay.warpWait.Load() {
				t.Fatal("connections still waiting for WARP after shutdown")
			}
		})
	}
}

func TestWarpAllowedCountriesAndFallback(t *testing.T) {
	cases := []struct {
		colo string
		rtt  time.Duration
	}{
		{"HKG", 10 * time.Millisecond}, {"DME", 5 * time.Millisecond}, {"FRA", 20 * time.Millisecond},
		{"HEL", 90 * time.Millisecond}, {"RIX", 65 * time.Millisecond}, {"WAW", 80 * time.Millisecond}, {"TLL", 70 * time.Millisecond}, {"ARN", 55 * time.Millisecond},
	}
	best := ""
	var rtt time.Duration
	for _, c := range cases {
		if betterWarpExit(c.colo, c.rtt, best, rtt) {
			best, rtt = c.colo, c.rtt
		}
	}
	if best != "ARN" {
		t.Fatalf("chose %s instead of lowest RTT in preferred countries", best)
	}
	if betterWarpExit("FRA", time.Millisecond, best, rtt) {
		t.Fatal("Germany displaced preferred country")
	}
	if betterWarpExit("HKG", time.Millisecond, "", 0) || betterWarpExit("XXX", time.Millisecond, "", 0) {
		t.Fatal("accepted excluded/unknown country")
	}
	best = ""
	rtt = 0
	for _, c := range []struct {
		colo string
		rtt  time.Duration
	}{{"DME", time.Millisecond}, {"MUC", 45 * time.Millisecond}, {"FRA", 60 * time.Millisecond}} {
		if betterWarpExit(c.colo, c.rtt, best, rtt) {
			best, rtt = c.colo, c.rtt
		}
	}
	if best != "MUC" {
		t.Fatal("Germany fallback not compared by RTT")
	}
}

func TestWarpProbeRequiresFullDownload(t *testing.T) {
	for _, size := range []int{256 << 10, warpProbeBytes} {
		t.Run(time.Duration(size).String(), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// A loopback download can otherwise finish inside one Windows clock tick.
				time.Sleep(20 * time.Millisecond)
				io.CopyN(w, zeroReader{}, int64(size))
			}))
			defer srv.Close()
			d, why := measureWarpDownload(context.Background(), srv.Client(), srv.URL+"/")
			if size < warpProbeBytes {
				if why == "" {
					t.Fatal("old small download still accepted")
				}
				return
			}
			if why != "" || d.Bytes != warpProbeBytes || d.mbps() <= 0 {
				t.Fatalf("full download rejected: %s", why)
			}
		})
	}
}

type zeroReader struct{}

func (zeroReader) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestWarpProbeRejectsBurstThenStall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.CopyN(w, zeroReader{}, 256<<10)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	d, why := measureWarpDownload(ctx, srv.Client(), srv.URL+"/")
	if why == "" || d.Bytes != 0 {
		t.Fatal("accepted burst followed by stalled tunnel")
	}
}

func TestQuicI1CandidatesPrefersConfiguredFake(t *testing.T) {
	if err := fakes.Ensure(fakesDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fakesDir()) })

	cands := quicI1Candidates("quic_initial_ozon_ru.bin")
	if len(cands) < 2 {
		t.Fatalf("expected >=2 fake I1 candidates, got %d", len(cands))
	}
	if cands[0].name != "quic_initial_ozon_ru.bin" {
		t.Fatalf("preferred fake not first: got %q", cands[0].name)
	}
	if cands[1].name != fakes.Default() {
		t.Fatalf("default fake not second fallback: got %q", cands[1].name)
	}
}

func TestSettingsValidatesWarpMTU(t *testing.T) {
	s := defaultSettings()
	s.Fake = ""
	s.Warp.MTU = 1200
	if _, err := s.config(); err != nil {
		t.Fatalf("valid WARP MTU rejected: %v", err)
	}
	for _, bad := range []int{400, 1500} {
		s.Warp.MTU = bad
		if _, err := s.config(); err == nil {
			t.Fatalf("invalid WARP MTU %d accepted", bad)
		}
	}
}

func TestBetterWarpExitMeasuredPrefersUnthrottledEndpoint(t *testing.T) {
	// Fast unthrottled endpoint within +30ms beats a severely throttled (<5 Mbps) one in the same tier.
	if !betterWarpExitMeasured("HEL", 68*time.Millisecond, 18.0, "RIX", 55*time.Millisecond, 2.3) {
		t.Fatal("expected 18 Mbps endpoint within +13ms to beat 2.3 Mbps throttled endpoint")
	}
	// If the fast endpoint is much further (>+30ms) or in a worse tier, keep lower RTT / better tier.
	if betterWarpExitMeasured("FRA", 30*time.Millisecond, 25.0, "RIX", 55*time.Millisecond, 2.3) {
		t.Fatal("tier 1 Germany should not displace tier 0 priority country")
	}
	if betterWarpExitMeasured("HEL", 110*time.Millisecond, 18.0, "RIX", 55*time.Millisecond, 2.3) {
		t.Fatal("distant +55ms endpoint should not displace local endpoint")
	}
}

func TestWarpEndpointsDiversifiesPortsEarly(t *testing.T) {
	eps := warpEndpoints("")
	if len(eps) < 6 {
		t.Fatalf("too few WARP endpoints: %d", len(eps))
	}
	seenPorts := map[string]bool{}
	for _, ep := range eps[:5] {
		_, port, _ := strings.Cut(ep, ":")
		seenPorts[port] = true
	}
	if len(seenPorts) < 4 {
		t.Fatalf("first 5 WARP endpoints did not diversify UDP ports: %v", eps[:5])
	}
}

func TestWarpRouteVisibleToUDPBeforeEndOfWarmup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := testConfig()
	router := &connectionRouter{settings: connectionSettings{Enabled: true, Epic: true}}
	dns := newWinDNSBroker(router, nil, cfg.routes)
	relay := &tcpRelay{ctx: ctx, dns: dns}
	e := &engine{cfg: cfg, connection: router, tcp: relay, dns: dns}
	ip := netip.MustParseAddr("192.0.2.8")
	dns.addRoute = func(netip.Prefix) error { return nil }
	second := make(chan struct{})
	lookup := func(ctx context.Context, host string) []netip.Addr {
		if host == "epicgames.com" {
			return []netip.Addr{ip}
		}
		close(second)
		<-ctx.Done()
		return nil
	}
	connect := func(warpSettings) (*warpTunnel, error) {
		select {
		case <-second:
			if !e.routed(ip) || relay.epicIP(ip) || dns.leases.ServiceOf(ip) != "" {
				t.Error("first host route should work before the TCP snapshot or DNS lease")
			}
		case <-ctx.Done():
			t.Error("second lookup never started")
		}
		cancel()
		return nil, ctx.Err()
	}
	runWarpSession(warpSettings{Always: true, Domains: []string{"epicgames.com", "fortnite.com"}}, relay, lookup, connect)
}

func TestStartWarpAdaptiveFallbackEscalatesToStrongObfuscationAndMTU1200(t *testing.T) {
	if err := fakes.Ensure(fakesDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fakesDir()) })

	var tried []warpSettings
	wantTunnel := &warpTunnel{}
	got, err := startWarpWithPlan(warpSettings{Jc: 4, Jmin: 40, Jmax: 70}, func(ws warpSettings) (*warpTunnel, error) {
		tried = append(tried, ws)
		eff := ws.effective()
		if eff.StrongObfuscation && eff.MTU == 1200 && eff.I1 != "" {
			return wantTunnel, nil
		}
		return nil, errWarpNoExit
	})
	if err != nil || got != wantTunnel {
		t.Fatalf("startWarpWithPlan failed: got=%v err=%v", got, err)
	}
	if len(tried) != 3 {
		t.Fatalf("expected 3 attempts (base -> I1 -> strong+MTU1200+I1), got %d", len(tried))
	}
	if tried[0].I1 != "" || tried[1].I1 == "" || tried[1].StrongObfuscation {
		t.Fatalf("unexpected escalation sequence in first 2 steps: %+v", tried[:2])
	}
	if !tried[2].StrongObfuscation || tried[2].Jc != 7 || tried[2].Jmin != 64 || tried[2].Jmax != 128 || tried[2].MTU != 1200 || tried[2].I1 == "" {
		t.Fatalf("adaptive step did not apply strong obfuscation + MTU 1200 + I1: %+v", tried[2])
	}

	// Custom I1 configs must preserve I1 while still escalating to strong obfuscation + MTU 1200 on failure.
	var customTried []warpSettings
	_, _ = startWarpWithPlan(warpSettings{Jc: 4, Jmin: 40, Jmax: 70, I1: "<b 0x01>"}, func(ws warpSettings) (*warpTunnel, error) {
		customTried = append(customTried, ws)
		return nil, errWarpDownload
	})
	if len(customTried) != 2 || customTried[1].I1 != "<b 0x01>" || !customTried[1].StrongObfuscation || customTried[1].MTU != 1200 {
		t.Fatalf("custom I1 adaptive escalation mismatch: %+v", customTried)
	}

	// Non-recoverable errors like errWarpExitRegion must stop immediately without cascading.
	calls := 0
	_, err = startWarpWithPlan(warpSettings{Jc: 4, Jmin: 40, Jmax: 70}, func(ws warpSettings) (*warpTunnel, error) {
		calls++
		if calls == 1 {
			return nil, errWarpNoExit
		}
		return nil, errWarpExitRegion
	})
	if !errors.Is(err, errWarpExitRegion) || calls != 2 {
		t.Fatalf("expected stop on errWarpExitRegion at attempt 2, got calls=%d err=%v", calls, err)
	}
}
