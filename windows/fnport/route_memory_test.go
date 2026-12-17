package main

import (
	"context"
	"encoding/json"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRouteRejectsIncompleteGame(t *testing.T) {
	a := vpnEvalResult{RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{DNSUDPOnly: true}}
	b := vpnEvalResult{RequiredOK: true, UDP: tunnelUDPReport{OK: true, Got: 30, Sent: 30}}
	if betterVPNEval(a, b) || !betterVPNEval(b, a) {
		t.Fatal("optional website outranked game")
	}
	for _, u := range []tunnelUDPReport{a.UDP, {Sent: 30, Got: 1, LossPct: 96}, {Sent: 30, Got: 25, Cutoff: 25, LossPct: 16}} {
		a.UDP = u
		r, n := decideAutoSetupPlan(defaultSettings(), 40, nil, 20, "", directServicesReport{EpicOK: true, DiscordOK: true, YouTubeOK: true}, &a, nil)
		if r.Success || n != nil || r.ReadyPct >= 50 {
			t.Fatalf("false success for %+v", u)
		}
		r, n = decideAutoSetupPlan(defaultSettings(), 40, nil, 80, "", directServicesReport{EpicOK: true, DiscordOK: true, Blocked: []string{"YouTube"}}, &a, nil)
		if !r.Success || n == nil || n.Connection.AllIPv4 || n.Connection.Discord || !n.Connection.YouTube || r.OfferGameVPN {
			t.Fatal("site-only connection misrouted")
		}
	}
}

func TestRouteMemoryAndRules(t *testing.T) {
	s := defaultSettings()
	s.Connection.Processes = []string{"example.exe"}
	s.Connection.SourceText = "sensitive-source"
	s.Connection.Config = []byte(`{"key":"sensitive-key"}`)
	p := captureRoute(s)
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "sensitive") {
		t.Fatal("profile contains credentials")
	}
	next := s
	next.Connection.Processes = nil
	if err := p.apply(&next); err != nil || len(next.Connection.Processes) != 1 || next.Connection.SourceText != s.Connection.SourceText {
		t.Fatal("lost rules or credentials")
	}
	if networkID(wnet.IfaceInfo{}) != "" {
		t.Fatal("unknown network stored")
	}
	candidates := []profileCheckCandidate{{conn: connectionSettings{Protocol: "warp"}}, {conn: connectionSettings{Protocol: "other", Config: []byte("{}")}, ping: time.Millisecond}}
	hints := rememberRoute(nil, "a", "warp")
	hints = rememberRoute(hints, "a", "warp")
	if len(hints) != 1 || preferRemembered(candidates, hints, "a")[0].conn.Protocol != "warp" || preferRemembered(candidates, hints, "b")[0].conn.Protocol == "warp" {
		t.Fatal("cross-network preference")
	}
	next = s
	next.RouteSlots[0] = &p
	if !sameRunningConfig(s, next) {
		t.Fatal("saving rules would restart tunnel")
	}
	p.Rules.Enabled = true
	p.Node = "missing"
	if p.apply(&next) == nil {
		t.Fatal("stale profile applied")
	}
}

func TestRouteBackupAndDomainFailure(t *testing.T) {
	dir := t.TempDir()
	local, backup := filepath.Join(dir, "main"), filepath.Join(dir, "backup")
	s := defaultSettings()
	s.FakeTTL = 9
	if err := writeSettingsAtomic(backup, s); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if loadSettingsFrom(local, backup).FakeTTL != 9 || loadSettingsFrom(local, "").FakeTTL != 9 {
		t.Fatal("failed to restore backup")
	}
	matches, _ := filepath.Glob(local + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatal("lost original")
	}
	if err := storeDomainBundle(filepath.Join(local, "file"), remoteDomainBundle{}); err == nil {
		t.Fatal("silently accepted write failure")
	}
}

func TestRouteStartupAllowance(t *testing.T) {
	r := &connectionRouter{settings: connectionSettings{Protocol: "warp"}, tcp: &tcpRelay{}}
	r.tcp.warpWait.Store(true)
	ctx, stop := r.flowContext(context.Background(), time.Second)
	defer stop()
	d, _ := ctx.Deadline()
	if time.Until(d) < warpHold {
		t.Fatal("startup budget missing")
	}
	parent, cancel := context.WithCancel(context.Background())
	ctx, end := r.flowContext(parent, time.Second)
	defer end()
	cancel()
	if ctx.Err() == nil {
		t.Fatal("cancellation lost")
	}
	r.tcp.warpWait.Store(false)
	ctx, end2 := r.flowContext(context.Background(), time.Second)
	defer end2()
	d, _ = ctx.Deadline()
	if time.Until(d) > time.Second {
		t.Fatal("extended ordinary flow")
	}
}

func TestRouteGameStatus(t *testing.T) {
	now := time.Now()
	f := &uflow{match: true, last: now, lastGameReply: now}
	f.totalOut.Store(35)
	f.totalIn.Store(31)
	c := newController(defaultSettings())
	c.eng = &engine{flows: map[flowKey]*uflow{{}: f}}
	if s, bad := c.liveGameStatus(now); bad || !strings.Contains(s, "получено 31") {
		t.Fatal(s)
	}
	if _, bad := c.liveGameStatus(now.Add(6 * time.Second)); !bad {
		t.Fatal("missed pause")
	}
}

func TestRouteDirectApplication(t *testing.T) {
	r := &connectionRouter{settings: connectionSettings{Enabled: true, AllIPv4: true, BlockQUIC: true, DirectProcesses: []string{"Example.exe"}}}
	r.ownerLookup = func(uint8, netip.AddrPort, netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "example.EXE"}, nil
	}
	src, dst := netip.MustParseAddrPort("192.168.1.1:41234"), netip.MustParseAddrPort("1.1.1.1:443")
	if !r.directProcess(6, src, dst) || r.selectedUDP(src, dst, false) || r.dropsQUIC(src, dst, false) {
		t.Fatal("direct rule ignored")
	}
	r.settings.DirectProcesses = nil
	if r.directProcess(6, src, dst) || !r.selectedUDP(src, dst, false) || !r.dropsQUIC(src, dst, false) {
		t.Fatal("unexpected direct route")
	}
}
