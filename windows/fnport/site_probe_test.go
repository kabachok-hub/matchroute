package main

import (
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"strings"
	"testing"
	"time"
)

func TestSitePingBoundaries(t *testing.T) {
	now := time.Now()
	var r regionLog
	reg := matchRegistration{region: "EU", at: now, info: support.RegionInfo{Site: "FR"}}
	line := "LogQos: Verbose:  FR (EU): 4/4 queries succeeded, average ping: 74ms (adj: 74ms)"
	r.readSite([]byte(line), now.Add(-time.Minute))
	if r.sitePing(reg) != 74 {
		t.Fatal("missing probe")
	}
	reg.region = "ASIA"
	if r.sitePing(reg) != 0 {
		t.Fatal("wrong region")
	}
	reg.region = "EU"
	reg.at = now.Add(16 * time.Minute)
	if r.sitePing(reg) != 0 {
		t.Fatal("old test")
	}
	reg.at = now
	r.readSite([]byte(strings.Replace(line, "4/4", "3/4", 1)), now)
	if r.sitePing(reg) != 0 {
		t.Fatal("lossy estimate")
	}
	r.readSite([]byte(line), now.Add(time.Minute))
	if r.sitePing(reg) != 0 {
		t.Fatal("later probe attributed to earlier match")
	}
}
func TestSetupForChat(t *testing.T) {
	for _, r := range []autoSetupResult{{Conflict: "secret"}, {Err: "secret"}, {VPNLabel: "secret", TestedNodes: 2}} {
		if v := setupForChat(&r); v == "" || strings.Contains(v, "secret") {
			t.Fatal(v)
		}
	}
	if setupForChat(nil) != "" || setupForChat(&autoSetupResult{Success: true}) != "" {
		t.Fatal("unexpected error")
	}
}
