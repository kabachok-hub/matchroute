package main

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/awgnet"
	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"golang.org/x/net/dns/dnsmessage"
)

func TestFakesEnsureAddsMissingAndPreservesExisting(t *testing.T) {
	dir := t.TempDir()
	vkPath := filepath.Join(dir, "quic_initial_vk_com.bin")
	custom := []byte("custom-vk-payload")
	if err := os.WriteFile(vkPath, custom, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fakes.Ensure(dir); err != nil {
		t.Fatalf("fakes.Ensure failed: %v", err)
	}
	gotVK, err := os.ReadFile(vkPath)
	if err != nil || string(gotVK) != string(custom) {
		t.Fatalf("fakes.Ensure overwrote existing file: %q (%v)", gotVK, err)
	}
	list := fakes.List(dir)
	if len(list) < 5 {
		t.Fatalf("expected >=5 fakes including new built-ins, got %d", len(list))
	}
	seen := map[string]bool{}
	for _, f := range list {
		seen[f.Name] = true
	}
	for _, want := range []string{"quic_initial_rutube_ru.bin", "quic_initial_yandex_ru.bin", "quic_initial_ozon_ru.bin", "quic_initial_gosuslugi_ru.bin"} {
		if !seen[want] {
			t.Fatalf("missing newly bundled fake %q in %v", want, seen)
		}
	}
}

func TestBetterWarpExitScoredPrefersStableOverJitteryOrLossy(t *testing.T) {
	// Stable 78ms/0ms/0% beats jittery 58ms/140ms/0% within the same priority tier.
	if !betterWarpExitScored("HEL", 78*time.Millisecond, 15.0, 5*time.Millisecond, 0,
		"RIX", 58*time.Millisecond, 15.0, 140*time.Millisecond, 0, false) {
		t.Fatal("expected calm HEL endpoint to beat high-jitter RIX endpoint")
	}
	// Loss-free 80ms/0% beats 25% loss 58ms within the same tier.
	if !betterWarpExitScored("WAW", 80*time.Millisecond, 15.0, 10*time.Millisecond, 0,
		"RIX", 58*time.Millisecond, 15.0, 10*time.Millisecond, 25, false) {
		t.Fatal("expected loss-free WAW endpoint to beat 25%-loss RIX endpoint")
	}
	// Tier 1 Germany still must not displace Tier 0 priority country even if Tier 0 had mild jitter.
	if betterWarpExitScored("FRA", 35*time.Millisecond, 25.0, 0, 0,
		"RIX", 60*time.Millisecond, 10.0, 110*time.Millisecond, 25, false) {
		t.Fatal("tier 1 Germany displaced tier 0 priority country")
	}
}

func TestStartWarpWithPlanAutoEscalatesToMTU1200WhenUnstable(t *testing.T) {
	w1 := &warpTunnel{download: warpDownload{Bytes: 1 << 20, Elapsed: time.Second}}
	w1.endpoint.Store("188.114.96.1:2408")
	w1.lastRTT.Store(int64(70 * time.Millisecond))
	w1.udpJitter.Store(int64(160 * time.Millisecond))
	w1.udpLoss.Store(25)

	w2 := &warpTunnel{download: warpDownload{Bytes: 1 << 20, Elapsed: 400 * time.Millisecond}}
	w2.endpoint.Store("188.114.96.1:2408")
	w2.lastRTT.Store(int64(68 * time.Millisecond))
	w2.udpJitter.Store(int64(8 * time.Millisecond))
	w2.udpLoss.Store(0)

	var stages []string
	var calls []warpSettings
	got, err := startWarpWithPlan(warpSettings{
		ctx: context.Background(),
		onStage: func(s string) {
			stages = append(stages, s)
		},
	}, func(ws warpSettings) (*warpTunnel, error) {
		calls = append(calls, ws)
		if ws.MTU == 1200 && ws.StrongObfuscation {
			return w2, nil
		}
		return w1, nil
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != w2 {
		t.Fatal("expected auto-switch to calmer MTU 1200 tunnel")
	}
	if len(calls) != 2 || calls[1].MTU != 1200 || !calls[1].StrongObfuscation || calls[1].maxProbeEndpoints != 4 {
		t.Fatalf("unexpected retry settings: %+v", calls)
	}
	if len(stages) == 0 || !strings.Contains(stages[0], "MTU 1200") {
		t.Fatalf("expected MTU 1200 stage report, got %v", stages)
	}

	// If MTU 1200 retry does not improve quality, keep the working original tunnel.
	wBad := &warpTunnel{download: warpDownload{Bytes: 1 << 20, Elapsed: 3 * time.Second}}
	wBad.udpJitter.Store(int64(250 * time.Millisecond))
	wBad.udpLoss.Store(50)
	gotKeep, err := startWarpWithPlan(warpSettings{ctx: context.Background()}, func(ws warpSettings) (*warpTunnel, error) {
		if ws.MTU == 1200 {
			return wBad, nil
		}
		return w1, nil
	})
	if err != nil || gotKeep != w1 {
		t.Fatalf("expected fallback to keep original tunnel w1 when retry is worse, got %v err=%v", gotKeep, err)
	}
}

func TestFinishQuickSetupDecision(t *testing.T) {
	prevIdx, prevAddr := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = prevIdx, prevAddr })

	t.Run("applies recommended fake and TTL", func(t *testing.T) {
		s := defaultSettings()
		s.Fake = ""
		s.Connection.Protocol = "off"
		ctl := newController(s)
		ctl.persist = func(settings) error { return nil }

		rec := defaultSettings()
		rec.Fake = "quic_initial_rutube_ru.bin"
		rec.FakeTTL = 4
		res := finishQuickSetupDecision(ctl, &checkResult{Freeze: "yes", Recommend: &rec})
		if res.err || !res.changed {
			t.Fatalf("unexpected outcome: %+v", res)
		}
		updated := ctl.settings()
		if updated.Fake != rec.Fake || updated.FakeTTL != 4 {
			t.Fatalf("recommended fake/TTL not saved: fake=%q ttl=%d", updated.Fake, updated.FakeTTL)
		}
	})

	t.Run("auto switches to AllIPv4+BypassRU when direct game fails", func(t *testing.T) {
		s := defaultSettings()
		s.Fake = ""
		s.Warp.PrivateKey = "cGf4bH9iL2jN5pQ8rS1tU4vW7xY0zA3bC6dE9fG2hI4="
		s.Warp.Address = "172.16.0.2"
		s.Warp.PeerKey = "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo="
		s.Connection = connectionSettings{Enabled: true, Protocol: "warp", Epic: true}
		ctl := newController(s)
		ctl.persist = func(settings) error { return nil }

		res := finishQuickSetupDecision(ctl, &checkResult{Freeze: "yes", Recommend: nil})
		if res.err || !res.changed {
			t.Fatalf("unexpected outcome: %+v", res)
		}
		updated := ctl.settings()
		if !updated.Connection.AllIPv4 || !updated.Connection.BypassRU || updated.Connection.BypassGames || !updated.Connection.BlockQUIC {
			t.Fatalf("expected auto AllIPv4 + BypassRU mode, got %+v", updated.Connection)
		}
	})
}

func TestDNSBrokerLocalNamesStayPhysicalInAllIPv4(t *testing.T) {
	router := &connectionRouter{settings: connectionSettings{Enabled: true, AllIPv4: true}}
	b := newWinDNSBroker(router, nil, nil)
	b.dohPrimary = vpn.NewDoHClient("plain", "cloudflare", func(context.Context, string) (net.Conn, error) {
		t.Fatal("LAN/local hostname must not trigger DoH lookup")
		return nil, nil
	})
	var queried []string
	b.physical = func(_ context.Context, wire []byte, h dnsmessage.Header, q dnsmessage.Question) ([]byte, error) {
		queried = append(queried, q.Name.String())
		m := dnsmessage.Message{Header: dnsmessage.Header{ID: h.ID, Response: true}, Questions: []dnsmessage.Question{q}}
		return m.Pack()
	}

	for _, host := range []string{"router.lan.", "nas.local.", "mybox.home.", "svc.corp.", "host.internal."} {
		m := dnsmessage.Message{
			Header:    dnsmessage.Header{ID: 55, RecursionDesired: true},
			Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(host), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
		}
		wire, err := m.Pack()
		if err != nil {
			t.Fatal(err)
		}
		if reply := b.answer(context.Background(), wire, dnsOrdinary); len(reply) == 0 {
			t.Fatalf("empty reply for local hostname %q", host)
		}
	}
	if len(queried) != 5 {
		t.Fatalf("expected all 5 local hostnames to hit physical DNS, got %v", queried)
	}
}

func TestAwgnetBufferedChannelCloseClean(t *testing.T) {
	dev, _, err := awgnet.New(netip.MustParseAddr("10.9.0.2"), 1280)
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.Close(); err != nil {
		t.Fatalf("first close failed: %v", err)
	}
	if err := dev.Close(); err != nil {
		t.Fatalf("idempotent close failed: %v", err)
	}
}
