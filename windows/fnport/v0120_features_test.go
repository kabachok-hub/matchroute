package main

import (
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

func TestMCPWarpRoutingAndCooldown(t *testing.T) {
	warpOn := connectionSettings{Enabled: true, Protocol: "warp", EpicIslands: true}
	if !warpOn.preferMCPWarp("mcp-gc.live.fngw.ol.epicgames.com.") {
		t.Fatal("expected trailing-dot MCP gateway routed via WARP")
	}
	if !warpOn.preferMCPWarp("FNGW-MCP-GC-LIVEFN.OL.EPICGAMES.COM") {
		t.Fatal("expected case-insensitive MCP gateway routed via WARP")
	}
	vlessOn := connectionSettings{Enabled: true, Protocol: "vless", EpicIslands: true}
	if vlessOn.preferMCPWarp("mcp-gc.live.fngw.ol.epicgames.com") {
		t.Fatal("MCP preference must stay scoped to WARP")
	}
	if warpOn.preferMCPWarp("example.com") {
		t.Fatal("unrelated host matched MCP")
	}
	if got := warpOn.islandWarmup(); len(got) < 2 {
		t.Fatalf("expected MCP hosts in islandWarmup, got %v", got)
	}

	r := &tcpRelay{}
	r.always.Store(true)
	host := "mcp-gc.live.fngw.ol.epicgames.com"
	if got := r.epicRouteFor(host, false, true); got != epicTunnel {
		t.Fatalf("expected epicTunnel for MCP, got %v", got)
	}
	r.markWarpBad(host, "timeout")
	if got := r.epicRouteFor(host, false, true); got != epicDirect {
		t.Fatalf("expected epicDirect cooldown fallback for MCP, got %v", got)
	}
	if got := r.epicRouteFor(host, true, false); got != epicTunnel {
		t.Fatalf("island preference must stay tunneled, got %v", got)
	}
}

func TestTunnelStallBehavior(t *testing.T) {
	old := time.Now().Add(-12 * time.Second)
	c := &countConn{tls: true, wrote: old}
	if cut, waiting := c.tunnelStall(true); !cut || waiting {
		t.Fatalf("expected cut on silent MCP with 0 bytes, got cut=%v waiting=%v", cut, waiting)
	}
	if cut, waiting := c.tunnelStall(false); cut || !waiting {
		t.Fatalf("expected waiting (no cut) on ordinary complete TLS silence, got cut=%v waiting=%v", cut, waiting)
	}
	c.n.Store(6)
	c.last = old.Add(-time.Second)
	if cut, waiting := c.tunnelStall(true); cut || !waiting {
		t.Fatalf("healthy MCP waiting for later response must stay open, got cut=%v waiting=%v", cut, waiting)
	}
	c.left = 2
	if cut, _ := c.tunnelStall(true); !cut {
		t.Fatal("incomplete TLS record must be cut")
	}
	c.last = time.Now()
	if cut, _ := c.tunnelStall(true); cut {
		t.Fatal("active TLS record must not be interrupted")
	}
}

func TestAddDiagnosticsRetainsLastSelectionWhenStopped(t *testing.T) {
	c := newController(defaultSettings())
	c.st = stateOff
	c.lastRelayOut = 12
	c.lastRelayIn = 9
	c.lastSelection = &support.Selection{
		Direct: support.Probe{Sent: 30, Received: 4, MedianMS: 126, JitterMS: 25},
		Masque: support.Probe{Sent: 60, Received: 60, MedianMS: 73, JitterMS: 20},
		Relay:  "проверен",
	}
	var rep support.Report
	c.addDiagnostics(&rep, time.Now())
	if rep.Selection == nil || rep.Selection.Relay != "проверен" || rep.RelayOut != 12 || rep.RelayIn != 9 {
		t.Fatalf("expected retained selection when stopped, got %+v out=%d in=%d", rep.Selection, rep.RelayOut, rep.RelayIn)
	}
	if rep.LogState != "" || rep.CurrentRegion != nil {
		t.Fatalf("did not expect live log/region state when stopped, got log=%q region=%+v", rep.LogState, rep.CurrentRegion)
	}
}
