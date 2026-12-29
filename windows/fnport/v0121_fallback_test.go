package main

import (
	"net/netip"
	"testing"

	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

func TestAutoSetupPartialDirectFallbackWhenVPNFails(t *testing.T) {
	base := defaultSettings()
	base.Fake = "vk.com"
	base.FakeTTL = 5

	svc := directServicesReport{
		EpicOK:    true,
		YouTubeOK: false,
		DiscordOK: false,
		Blocked:   []string{"YouTube", "Discord"},
	}
	failedWarp := &vpnEvalResult{
		ConnectErr: "WARP не подключился (возможно, провайдер блокирует UDP)",
	}

	res, next := decideAutoSetupPlan(base, 35, nil, 40, "часть проб с фейком прошла, порт меняется", svc, failedWarp, nil)
	if res == nil || next == nil {
		t.Fatal("expected partial_direct fallback settings instead of nil")
	}
	if !res.Success || res.ChosenMode != "partial_direct" || !res.NeedsCustomVPN || next.Connection.Enabled {
		t.Fatalf("unexpected fallback result: success=%v mode=%q needsVPN=%v connEnabled=%v",
			res.Success, res.ChosenMode, res.NeedsCustomVPN, next.Connection.Enabled)
	}
	if res.WinningFake != "vk.com" || res.WinningTTL != 5 {
		t.Fatalf("expected winning fake vk.com TTL 5, got %q TTL %d", res.WinningFake, res.WinningTTL)
	}

	// Without a working fake, 40% direct must still return blocked.
	noFake := defaultSettings()
	noFake.Fake = ""
	resBlocked, nextBlocked := decideAutoSetupPlan(noFake, 35, nil, 40, "порт меняется", svc, failedWarp, nil)
	if resBlocked == nil || resBlocked.ChosenMode != "blocked" || nextBlocked != nil {
		t.Fatalf("expected blocked without fake, got res=%+v next=%v", resBlocked, nextBlocked)
	}

	// If Epic itself is unreachable directly, do not enable partial_direct.
	noEpic := svc
	noEpic.EpicOK = false
	resNoEpic, nextNoEpic := decideAutoSetupPlan(base, 35, nil, 40, "часть проб с фейком прошла, порт меняется", noEpic, failedWarp, nil)
	if resNoEpic == nil || resNoEpic.ChosenMode != "blocked" || nextNoEpic != nil {
		t.Fatalf("expected blocked when Epic is unreachable, got res=%+v next=%v", resNoEpic, nextNoEpic)
	}
}

func TestNonEUMasqueGuardAndRegionalBeacons(t *testing.T) {
	euIP := netip.MustParseAddr("3.66.90.173")    // AWS eu-central-1 (Frankfurt)
	asiaIP := netip.MustParseAddr("35.72.18.102") // AWS ap-northeast-1 (Tokyo)
	meIP := netip.MustParseAddr("15.184.13.1")    // AWS me-south-1 (Bahrain)
	naIP := netip.MustParseAddr("3.129.132.110")  // AWS us-east-2 (Ohio)

	if c := geo.CloudOf(euIP); !c.IsEurope() || c.IsNonEurope() {
		t.Fatalf("expected EU cloud for Frankfurt %s, got %+v", euIP, c)
	}
	for _, ip := range []netip.Addr{asiaIP, meIP, naIP} {
		if c := geo.CloudOf(ip); c.IsEurope() || !c.IsNonEurope() {
			t.Fatalf("expected non-EU cloud for %s, got %+v", ip, c)
		}
	}
	if c := (geo.CloudRegion{Provider: "AWS", Region: ""}); c.IsEurope() || c.IsNonEurope() {
		t.Fatalf("global/unknown region must not be classified as Europe or non-Europe: %+v", c)
	}

	// UserRegion and BestRegion take precedence over stale/default PartyRegion.
	if got := preferredGameRegion(support.RegionInfo{UserRegion: "ASIA", PartyRegion: "EU", BestRegion: "ASIA"}); got != "ASIA" {
		t.Fatalf("expected ASIA, got %q", got)
	}
	if got := preferredGameRegion(support.RegionInfo{UserRegion: "AUTO", PartyRegion: "EU", BestRegion: "ME"}); got != "ME" {
		t.Fatalf("expected ME, got %q", got)
	}
	if got := preferredGameRegion(support.RegionInfo{PartyRegion: "NA"}); got != "NA" {
		t.Fatalf("expected NA, got %q", got)
	}
	if got := preferredGameRegion(support.RegionInfo{}); got != "EU" {
		t.Fatalf("expected EU fallback, got %q", got)
	}

	for _, region := range []string{"EU", "ASIA", "ME", "NA", "NAE", "NAW", "NAC", "BR", "OCE"} {
		if host := regionalBeaconHost(region); host == "" {
			t.Fatalf("missing regional beacon host for %s", region)
		}
	}

	// Fallback selection for non-EU flows must never return relayPath.
	g := &gameTrial{standalone: &connectionRouter{}}
	g.pick.Store(&gamePick{route: relayPath, backup: warpPath})
	if got := g.nonEUBackup(); got != warpPath {
		t.Fatalf("expected warpPath backup, got %q", got)
	}
	if !g.usesStandalone(netip.AddrPortFrom(asiaIP, 9123)) {
		t.Fatal("expected standalone WARP for non-EU fallback from MASQUE")
	}
	if g.usesStandalone(netip.AddrPortFrom(euIP, 9123)) {
		t.Fatal("EU flow must stay on MASQUE, not standalone WARP")
	}
	g.pick.Store(&gamePick{route: relayPath, backup: relayPath})
	if got := g.nonEUBackup(); got != originalPath {
		t.Fatalf("expected originalPath when backup is relayPath, got %q", got)
	}
}
