package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"golang.org/x/net/dns/dnsmessage"
)

func TestRussianDomainAndBypassRU(t *testing.T) {
	for _, wantTrue := range []string{
		"sberbank.ru", "online.sberbank.ru", "gosuslugi.ru",
		"vk.com", "m.vk.com", "yandex.com", "xn--p1ai", "правительство.рф", "example.su",
	} {
		if !isRussianDomain(wantTrue) {
			t.Fatalf("isRussianDomain(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{"", "youtube.com", "chatgpt.com", "ru.wikipedia.org", "example.org"} {
		if isRussianDomain(wantFalse) {
			t.Fatalf("isRussianDomain(%q) = true, want false", wantFalse)
		}
	}

	s := connectionSettings{Enabled: true, AllIPv4: true, BypassRU: true, Domains: []string{"special.ru"}}
	if !s.shouldBypassRU("online.sberbank.ru") {
		t.Fatal("AllIPv4 + BypassRU should bypass .ru domain")
	}
	if s.shouldBypassRU("app.special.ru") {
		t.Fatal("explicit custom domain in Domains should override BypassRU")
	}
	s.BypassRU = false
	if s.shouldBypassRU("online.sberbank.ru") {
		t.Fatal("shouldBypassRU returned true when BypassRU is disabled")
	}
}

func TestBypassRUDNSBrokerAndPolicy(t *testing.T) {
	router := &connectionRouter{
		settings: connectionSettings{Enabled: true, AllIPv4: true, BypassRU: true},
	}
	b := newWinDNSBroker(router, nil, nil)
	leases := b.leases

	packDNS := func(name string, ip [4]byte) ([]byte, []byte) {
		q := dnsmessage.Question{Name: dnsmessage.MustNewName(name + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
		msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 77}, Questions: []dnsmessage.Question{q}}
		wire, err := msg.Pack()
		if err != nil {
			t.Fatal(err)
		}
		msg.Response = true
		msg.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type, TTL: 60},
			Body:   &dnsmessage.AResource{A: ip},
		}}
		reply, err := msg.Pack()
		if err != nil {
			t.Fatal(err)
		}
		return wire, reply
	}

	ruWire, ruReply := packDNS("sberbank.ru", [4]byte{194, 186, 207, 1})
	usedPhysical := false
	b.physical = func(context.Context, []byte, dnsmessage.Header, dnsmessage.Question) ([]byte, error) {
		usedPhysical = true
		return ruReply, nil
	}
	b.dohPrimary = vpn.NewDoHClient("plain", "google", func(context.Context, string) (net.Conn, error) {
		t.Fatal("Russian domain under BypassRU must not use DoH tunnel")
		return nil, nil
	})
	if got := b.answer(context.Background(), ruWire, dnsOrdinary); !bytes.Equal(got, ruReply) {
		t.Fatal("BypassRU DNS answer mismatch")
	}
	if !usedPhysical {
		t.Fatal("BypassRU DNS did not query physical resolver")
	}
	ruAddr := netip.MustParseAddr("194.186.207.1")
	if svc := leases.ServiceOf(ruAddr); svc != "direct_ru" {
		t.Fatalf("leased service for RU IP = %q, want direct_ru", svc)
	}
	ruDst := netip.AddrPortFrom(ruAddr, 443)
	if router.selectedUDP(netip.MustParseAddrPort("10.0.0.2:55555"), ruDst, false) {
		t.Fatal("selectedUDP tunneled direct_ru IPv4 destination")
	}
	router.settings.BlockQUIC = true
	if router.dropsQUIC(netip.MustParseAddrPort("10.0.0.2:55555"), ruDst, false) {
		t.Fatal("dropsQUIC dropped QUIC for direct_ru IPv4 destination")
	}
	foreignDst := netip.MustParseAddrPort("104.26.10.233:443")
	if !router.selectedUDP(netip.MustParseAddrPort("10.0.0.2:55555"), foreignDst, false) {
		t.Fatal("selectedUDP failed to tunnel non-RU IPv4 destination in AllIPv4 mode")
	}
}

func TestNewServicePresetsAndPortableRoundTrip(t *testing.T) {
	tests := []struct {
		name   string
		enable func(*connectionSettings)
		domain string
		proc   string
	}{
		{"telegram", func(s *connectionSettings) { s.Telegram = true }, "web.telegram.org", "Telegram.exe"},
		{"twitch", func(s *connectionSettings) { s.Twitch = true }, "usher.ttvnw.net", ""},
		{"ai", func(s *connectionSettings) { s.AI = true }, "chatgpt.com", ""},
		{"steam", func(s *connectionSettings) { s.Steam = true }, "store.steampowered.com", ""},
		{"spotify", func(s *connectionSettings) { s.Spotify = true }, "open.spotify.com", "Spotify.exe"},
	}
	for _, tc := range tests {
		s := connectionSettings{Enabled: true}
		if s.selects(wnet.ProcessOwner{Name: tc.proc}, tc.domain) {
			t.Fatalf("%s matched when disabled", tc.name)
		}
		tc.enable(&s)
		if !s.selects(wnet.ProcessOwner{}, tc.domain) {
			t.Fatalf("%s did not match domain %q", tc.name, tc.domain)
		}
		if tc.proc != "" && !s.selects(wnet.ProcessOwner{Name: tc.proc}, "") {
			t.Fatalf("%s did not match process %q", tc.name, tc.proc)
		}
	}

	router := &connectionRouter{
		leases:   &vpn.LeaseCache{},
		settings: connectionSettings{Enabled: true, Telegram: true},
	}
	if !router.selectedUDP(netip.MustParseAddrPort("10.0.0.2:41000"), netip.MustParseAddrPort("149.154.167.50:443"), false) {
		t.Fatal("Telegram preset did not route Telegram DC UDP prefix")
	}

	if err := fakes.Ensure(fakesDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fakesDir()) })

	cur := defaultSettings()
	cur.Connection = connectionSettings{
		Enabled: true, Protocol: "warp",
		EpicIslands: true, RetryWindowsDNS: true,
		AllIPv4: true, BypassRU: true,
		Telegram: true, Twitch: true, AI: true, Steam: true, Spotify: true,
	}
	raw, err := marshalPortablePreset(cur)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := applyPortablePreset(defaultSettings(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if !applied.Connection.EpicIslands || !applied.Connection.RetryWindowsDNS ||
		!applied.Connection.BypassRU || !applied.Connection.Telegram || !applied.Connection.Twitch ||
		!applied.Connection.AI || !applied.Connection.Steam || !applied.Connection.Spotify {
		t.Fatalf("portable preset lost new flags: %+v", applied.Connection)
	}
}

func TestWarpStrongObfuscationAndAllowNL(t *testing.T) {
	ws := warpSettings{Jc: 4, Jmin: 40, Jmax: 70, StrongObfuscation: true}
	eff := ws.effective()
	if eff.Jc != 7 || eff.Jmin != 64 || eff.Jmax != 128 {
		t.Fatalf("effective strong obfuscation = (%d,%d,%d), want (7,64,128)", eff.Jc, eff.Jmin, eff.Jmax)
	}
	if ws.Jc != 4 {
		t.Fatal("effective() mutated original Jc")
	}

	if got := warpExitTierWithOptions("AMS", false); got != -1 {
		t.Fatalf("AMS without AllowNL tier = %d, want -1", got)
	}
	if got := warpExitTierWithOptions("AMS", true); got != 2 {
		t.Fatalf("AMS with AllowNL tier = %d, want 2", got)
	}
	if !betterWarpExitMeasuredWithOptions("FRA", 45*time.Millisecond, 20, "AMS", 25*time.Millisecond, 30, true) {
		t.Fatal("Germany (tier 1) must rank above Netherlands (tier 2)")
	}
	if !betterWarpExitMeasuredWithOptions("RIX", 35*time.Millisecond, 20, "FRA", 25*time.Millisecond, 20, true) {
		t.Fatal("Baltic priority exit (tier 0) must rank above Germany (tier 1)")
	}
	_, err := selectWarpExitWithOptions(context.Background(), []string{"162.159.192.1:2408"}, time.Second, false,
		func(context.Context, string) (*warpTunnel, time.Duration, string, error) {
			return nil, 0, "AMS", nil
		})
	if err == nil {
		t.Fatal("selectWarpExitWithOptions(allowNL=false) accepted NL-only excluded results")
	}
}

func TestRemoteDomainUpdatesFetchAndMatch(t *testing.T) {
	prevCat, prevUpd, prevTot := remoteDomains.categories, remoteDomains.updatedAt, remoteDomains.total
	t.Cleanup(func() {
		setRemoteDomainBundle(remoteDomainBundle{Version: 1, UpdatedAt: prevUpd, Categories: prevCat}, prevTot)
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"version": 1,
			"updated_at": "2026-11-29",
			"categories": {
				"ai": ["https://DeepSeek.com/", "*.deepseek.com"],
				"bypass_ru": ["nalog.ru"],
				"unknown": ["evil.example"]
			}
		}`))
	}))
	defer srv.Close()

	cacheFile := filepath.Join(t.TempDir(), "domain-lists.json")
	bundle, total, err := fetchAndUpdateRemoteDomains(context.Background(), srv.URL, cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || bundle.UpdatedAt != "2026-11-29" {
		t.Fatalf("unexpected bundle result: total=%d bundle=%+v", total, bundle)
	}
	s := connectionSettings{Enabled: true, AI: true}
	if !s.matchesExtraDomain("chat.deepseek.com") {
		t.Fatal("remote AI domain was not matched after fetch")
	}
	if s.matchesExtraDomain("evil.example") {
		t.Fatal("disallowed remote category was accepted")
	}
}

func TestFastestSubscriptionNodeAndScenarioPresets(t *testing.T) {
	sub := &connectionSubscription{
		URL: "https://sub.example.test/list",
		Nodes: []subscriptionNode{
			{ID: "dead", Name: "DE Dead", Protocol: "vless"},
			{ID: "slow", Name: "FI Slow", Protocol: "vless"},
			{ID: "fast", Name: "LV Fast", Protocol: "hysteria2"},
			{ID: "untested", Name: "PL Untested", Protocol: "vless"},
		},
	}
	pings := map[string]profilePingState{
		"dead": {Checked: true, OK: false, RTT: 5 * time.Millisecond},
		"slow": {Checked: true, OK: true, RTT: 95 * time.Millisecond},
		"fast": {Checked: true, OK: true, RTT: 28 * time.Millisecond},
	}
	best, p, ok := fastestSubscriptionNode(sub, pings)
	if !ok || best.ID != "fast" || p.RTT != 28*time.Millisecond {
		t.Fatalf("fastestSubscriptionNode = (%+v, %+v, %v), want fast @28ms", best, p, ok)
	}

	var cv connectionView
	cv.load(defaultSettings())
	cv.imports.subscription = sub
	cv.imports.nodePings = pings
	if !cv.selectFastestNode() || cv.imports.subscription.Selected != "fast" || cv.protocol != "hysteria2" {
		t.Fatalf("selectFastestNode failed: selected=%q proto=%q", cv.imports.subscription.Selected, cv.protocol)
	}

	cv.applyScenarioPreset("strict")
	if !cv.allIPv4.Value || !cv.bypassRU.Value || !cv.blockQUIC.Value || cv.bypassGames.Value {
		t.Fatal("strict preset flags mismatch")
	}
	cv.applyScenarioPreset("services")
	if cv.allIPv4.Value || !cv.telegram.Value || !cv.twitch.Value || !cv.ai.Value || !cv.steam.Value || !cv.spotify.Value {
		t.Fatal("services preset flags mismatch")
	}
	cv.applyScenarioPreset("standard")
	if cv.allIPv4.Value || !cv.youtube.Value || !cv.discord.Value || !cv.epic.Value || cv.telegram.Value {
		t.Fatal("standard preset flags mismatch")
	}
}

func TestFormatSystemProxyConflict(t *testing.T) {
	if got := formatSystemProxyConflict(0, "127.0.0.1:2080"); got != "" {
		t.Fatalf("disabled proxy returned %q", got)
	}
	if got := formatSystemProxyConflict(1, "   "); got != "" {
		t.Fatalf("blank proxy returned %q", got)
	}
	if got := formatSystemProxyConflict(1, "127.0.0.1:2080"); got != "системный прокси Windows (127.0.0.1:2080)" {
		t.Fatalf("unexpected proxy conflict string: %q", got)
	}
	long := strings.Repeat("a", 60)
	if got := formatSystemProxyConflict(1, long); !strings.Contains(got, "…") {
		t.Fatalf("long proxy string was not truncated: %q", got)
	}
}
