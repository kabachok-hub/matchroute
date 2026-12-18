package main

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

func TestGamePick(t *testing.T) {
	good := func(ms int) tunnelUDPReport {
		return tunnelUDPReport{OK: true, MedianRTT: time.Duration(ms) * time.Millisecond, Sent: 60, Got: 60}
	}
	dead := tunnelUDPReport{}
	stalled := good(30)
	stalled.Cutoff = 15
	lossy := good(60)
	lossy.LossPct = 5
	for _, tc := range []struct {
		d, w, m       tunnelUDPReport
		route, backup string
	}{
		{good(50), good(47), good(30), directPath, directPath},
		{stalled, good(71), good(60), warpPath, warpPath},
		{dead, good(105), good(65), relayPath, warpPath},
		{lossy, dead, good(55), relayPath, directPath},
		{dead, dead, good(60), relayPath, originalPath},
		{good(96), dead, good(90), directPath, directPath},
		{dead, good(110), dead, warpPath, warpPath},
		{dead, dead, dead, originalPath, originalPath},
	} {
		p := chooseGame(tc.d, tc.w, tc.m)
		if p.route != tc.route || p.backup != tc.backup {
			t.Fatal(tc, p)
		}
	}
	g := new(gameTrial)
	if g.routeForFlow() != originalPath || g.pick.CompareAndSwap(nil, &gamePick{route: relayPath}) {
		t.Fatal("late switch")
	}
}

func TestRespectSelectedTunnel(t *testing.T) {
	s := defaultSettings()
	if !allowAutoGame(s) {
		t.Fatal("default")
	}
	s.Connection.Enabled = true
	s.Connection.Protocol = "warp"
	if !allowAutoGame(s) {
		t.Fatal("warp")
	}
	s.Connection.GameNode = "selected"
	if allowAutoGame(s) {
		t.Fatal("game node changed")
	}
	s.Connection.GameNode = ""
	s.Connection.Protocol = "custom"
	if allowAutoGame(s) {
		t.Fatal("custom tunnel changed")
	}
}

func TestChooseGameForFullIPv4DoesNotForceDirect(t *testing.T) {
	good := func(ms int) tunnelUDPReport {
		return tunnelUDPReport{OK: true, MedianRTT: time.Duration(ms) * time.Millisecond, Sent: 60, Got: 60}
	}
	p := chooseGameFor(good(31), good(63), tunnelUDPReport{}, false)
	if p.route != warpPath || p.backup != warpPath {
		t.Fatalf("expected WARP without forcing direct, got %+v", p)
	}
	p2 := chooseGameFor(good(31), good(95), good(58), false)
	if p2.route != relayPath || p2.backup != warpPath {
		t.Fatalf("expected MASQUE with WARP backup, got %+v", p2)
	}
	p3 := chooseGameFor(good(31), tunnelUDPReport{}, tunnelUDPReport{}, false)
	if p3.route != originalPath {
		t.Fatalf("expected originalPath when WARP probe failed, got %+v", p3)
	}
}

func TestOfferDirectOnOverviewAndConflictCategory(t *testing.T) {
	conn := connectionSettings{Enabled: true, Protocol: "warp", AllIPv4: true, BypassGames: false}
	trial := &gameTrial{}
	trial.pick.Store(&gamePick{
		route: warpPath,
		diagnostics: &support.Selection{
			Direct: support.Probe{Sent: 60, Received: 60, MedianMS: 31},
			Warp:   support.Probe{Sent: 60, Received: 60, MedianMS: 63},
		},
	})
	if ok, hint := offerDirectOnOverview(nil, conn, matchEvent{phase: returnedMatch}, matchHealth{}, trial); !ok || !strings.Contains(hint, "31 мс") {
		t.Fatalf("expected direct offer on overview, got ok=%v hint=%q", ok, hint)
	}
	if ok, _ := offerDirectOnOverview(nil, conn, matchEvent{phase: searchingMatch}, matchHealth{}, trial); ok {
		t.Fatal("must not offer direct switch during active matchmaking")
	}
	bypass := conn
	bypass.BypassGames = true
	if ok, _ := offerDirectOnOverview(nil, bypass, matchEvent{phase: returnedMatch}, matchHealth{}, trial); ok {
		t.Fatal("must not offer direct switch when BypassGames is already on")
	}
	if got := safeConflictCategory("ВПН «Radmin VPN»"); got != "сторонний ВПН" {
		t.Fatalf("unexpected category: %q", got)
	}
	if got := safeConflictCategory("Zapret (winws.exe)"); got != "обход DPI" {
		t.Fatalf("unexpected category: %q", got)
	}
	if got := safeConflictCategory("системный прокси Windows"); got != "системный прокси" {
		t.Fatalf("unexpected category: %q", got)
	}
}

func TestObservePeerFlowsBreakdown(t *testing.T) {
	inEU := netip.MustParseAddrPort("3.66.90.173:9123")
	outEU := netip.MustParseAddrPort("198.51.100.10:15123")
	otherPort := netip.MustParseAddrPort("198.51.100.11:7777")
	e := &engine{
		cfg:   &config{routes: []netip.Prefix{netip.MustParsePrefix("3.0.0.0/8")}},
		flows: map[flowKey]*uflow{},
	}
	for _, dst := range []netip.AddrPort{inEU, outEU, otherPort} {
		f := &uflow{key: flowKey{dst: dst}}
		f.totalOut.Store(10)
		f.totalIn.Store(8)
		e.flows[f.key] = f
	}
	st := observePeerFlows(e, matchEvent{peers: []netip.AddrPort{inEU, outEU, otherPort}})
	if st.Peers != 3 || st.Matched != 3 || st.InRoutes != 1 || st.Port9k != 1 || st.Port15k != 1 || st.PortOther != 1 || st.Out != 30 || st.In != 24 {
		t.Fatalf("unexpected peerUDPStats: %+v", st)
	}
}
