package main

import (
	"context"
	"encoding/json"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConnectionPolicyIsolation(t *testing.T) {
	s := connectionSettings{Enabled: true, Discord: true, Processes: []string{"Browser.exe", "Other.exe"}}
	for _, tc := range []struct {
		name, domain string
		want         bool
	}{
		{"Discord.exe", "", true}, {"DISCORDPTB.EXE", "", true}, {"Browser.exe", "", true},
		{"Other.exe", "", true}, {"browser.exe.bad", "", false}, {"FortniteClient-Win64-Shipping.exe", "", false},
		{"", "gateway.discord.gg", true}, {"Browser2.exe", "cdn.discordapp.com", true},
		{"Browser2.exe", "discord.com.attacker.test", false}, {"Browser2.exe", "notdiscord.com", false},
	} {
		if got := s.selects(wnet.ProcessOwner{Name: tc.name}, tc.domain); got != tc.want {
			t.Errorf("%q/%q: %v", tc.name, tc.domain, got)
		}
	}
	s.Enabled = false
	if s.selects(wnet.ProcessOwner{Name: "Discord.exe"}, "discord.com") {
		t.Fatal("disabled selection")
	}
}

func TestConnectionPolicyKeepsFortniteUDPDirect(t *testing.T) {
	src := netip.MustParseAddrPort("10.254.77.2:12345")
	dst := netip.MustParseAddrPort("18.1.2.3:9000")
	r := &connectionRouter{settings: connectionSettings{Enabled: true, Processes: []string{"FortniteClient-Win64-Shipping.exe"}}}
	attempts := 0
	r.ownerLookup = func(uint8, netip.AddrPort, netip.AddrPort) (wnet.ProcessOwner, error) {
		attempts++
		if attempts == 1 {
			return wnet.ProcessOwner{}, wnet.ErrOwnerNotFound
		}
		return wnet.ProcessOwner{PID: 42, Name: "FortniteClient-Win64-Shipping.exe"}, nil
	}
	if r.selectedUDP(src, dst, true) {
		t.Fatal("Fortnite match entered tunnel")
	}
	if attempts != 2 {
		t.Fatal("new socket not retried")
	}
	// An address outside the configured AWS list is not a probed game flow,
	// but selecting the Fortnite process must not put that match into a VPN.
	for _, port := range []uint16{9000, 9999, 15000, 15999, 22222} {
		foreign := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), port)
		if r.selectedUDP(src, foreign, false) {
			t.Fatalf("Fortnite game UDP outside the route list entered the tunnel: %s", foreign)
		}
	}
	for _, port := range []uint16{443, 8999, 10000, 14999, 16000} {
		service := netip.AddrPortFrom(dst.Addr(), port)
		if !r.selectedUDP(src, service, false) {
			t.Fatalf("selected non-game connection lost: %s", service)
		}
	}
	r.ownerLookup = func(uint8, netip.AddrPort, netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{}, wnet.ErrOwnerAmbiguous
	}
	if r.selectedUDP(src, dst, false) {
		t.Fatal("ambiguous owner selected")
	}
}

func TestConnectionPolicyYouTubePreset(t *testing.T) {
	settings := connectionSettings{Enabled: true, YouTube: true, Domains: []string{"example.org"}}
	for _, domain := range []string{"www.youtube.com", "rr1.googlevideo.com", "i.ytimg.com", "youtubei.googleapis.com", "yt3.ggpht.com", "app.example.org"} {
		if !settings.selects(wnet.ProcessOwner{}, domain) {
			t.Errorf("expected %s to enter the tunnel", domain)
		}
	}
	settings.YouTube = false
	if settings.selects(wnet.ProcessOwner{}, "www.youtube.com") || !settings.selects(wnet.ProcessOwner{}, "app.example.org") {
		t.Fatal("disabling the preset changed the custom-domain policy")
	}
}

func TestConnectionPolicySelectsProcessAndDropsQUIC(t *testing.T) {
	s := connectionSettings{Enabled: true, Games: []string{"roblox", "valorant"}, BlockQUIC: true}
	if !s.selectsProcess("RobloxPlayerLauncher.exe") || !s.selectsProcess("vgc.exe") || s.selectsProcess("chrome.exe") {
		t.Fatalf("selectsProcess failed for expanded game helpers")
	}
	src := netip.MustParseAddrPort("10.254.77.2:50000")
	quicDst := netip.MustParseAddrPort("142.250.74.14:443")
	voiceDst := netip.MustParseAddrPort("66.22.192.10:50005")

	router := &connectionRouter{
		settings: s,
		ownerLookup: func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
			return wnet.ProcessOwner{Name: "chrome.exe"}, nil
		},
	}
	if !router.dropsQUIC(src, quicDst, false) {
		t.Fatal("expected browser UDP:443 (QUIC) to be dropped when BlockQUIC is enabled")
	}
	if router.dropsQUIC(src, voiceDst, false) || router.dropsQUIC(src, quicDst, true) {
		t.Fatal("non-443 or game flow should never be dropped as QUIC")
	}
	router.ownerLookup = func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "RobloxPlayerBeta.exe"}, nil
	}
	if router.dropsQUIC(src, quicDst, false) {
		t.Fatal("selected game process UDP:443 must not be dropped as browser QUIC")
	}

	bypassRouter := &connectionRouter{
		settings: connectionSettings{Enabled: true, AllIPv4: true, BypassGames: true, BypassGameIDs: []string{"fortnite", "roblox"}, BlockQUIC: true},
		ownerLookup: func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
			return wnet.ProcessOwner{Name: "RobloxPlayerBeta.exe"}, nil
		},
	}
	if bypassRouter.dropsQUIC(src, quicDst, false) {
		t.Fatal("bypassed game UDP:443 must not be dropped in AllIPv4 + BypassGames")
	}
	bypassRouter.ownerLookup = func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "msedge.exe"}, nil
	}
	if !bypassRouter.dropsQUIC(src, quicDst, false) {
		t.Fatal("expected browser UDP:443 to be dropped in AllIPv4 + BlockQUIC")
	}

	// Fortnite in BypassGames must bypass match/beacon ports (9000-9999, 15000-15999, 22222)
	// while keeping non-match control/STUN UDP in the tunnel for Symmetric NAT resilience.
	bypassRouter.ownerLookup = func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "FortniteClient-Win64-Shipping.exe"}, nil
	}
	for _, directPort := range []uint16{9000, 15000, 22222} {
		dst := netip.AddrPortFrom(netip.MustParseAddr("18.1.2.3"), directPort)
		if bypassRouter.selectedUDP(src, dst, directPort != 22222) {
			t.Fatalf("Fortnite port %d should bypass VPN in BypassGames", directPort)
		}
	}
	for _, tunnelPort := range []uint16{3478, 5795, 443} {
		dst := netip.AddrPortFrom(netip.MustParseAddr("54.1.2.3"), tunnelPort)
		if !bypassRouter.selectedUDP(src, dst, false) {
			t.Fatalf("Fortnite non-match UDP port %d should stay in VPN tunnel", tunnelPort)
		}
	}
	if !isFortniteGameUDP("", false, false, 22222) {
		t.Fatal("Epic QoS beacon port 22222 should bypass even when owner lookup is empty")
	}
}

func TestConnectionPolicyAllIPv4(t *testing.T) {
	src := netip.MustParseAddrPort("10.254.77.2:12345")
	router := &connectionRouter{settings: connectionSettings{Enabled: true, AllIPv4: true}}
	game := netip.MustParseAddrPort("18.1.2.3:9000")
	if !router.selectedUDP(src, game, true) || !router.selectedUDP(src, netip.MustParseAddrPort("1.1.1.1:443"), false) {
		t.Fatal("public IPv4 UDP did not enter the tunnel")
	}
	for _, endpoint := range []string{"192.168.1.1:53", "127.0.0.1:123", "[2606:4700:4700::1111]:53"} {
		if router.selectedUDP(src, netip.MustParseAddrPort(endpoint), false) {
			t.Errorf("unexpected tunnel for %s", endpoint)
		}
	}
	router.settings.Enabled = false
	if router.selectedUDP(src, game, true) {
		t.Fatal("disabled connection carried the game")
	}
}

func TestConnectionPolicyAllIPv4BypassGames(t *testing.T) {
	src := netip.MustParseAddrPort("10.254.77.2:12345")
	game := netip.MustParseAddrPort("18.1.2.3:9000")
	other := netip.MustParseAddrPort("1.1.1.1:443")

	router := &connectionRouter{
		settings: connectionSettings{Enabled: true, AllIPv4: true, BypassGames: true, BypassGameIDs: []string{"fortnite", "roblox"}},
		ownerLookup: func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
			return wnet.ProcessOwner{Name: "RobloxPlayerBeta.exe"}, nil
		},
	}
	if router.selectedUDP(src, game, true) {
		t.Fatal("Fortnite game UDP entered the tunnel when BypassGames is enabled")
	}
	if router.selectedUDP(src, other, false) {
		t.Fatal("Roblox UDP entered the tunnel when Roblox is in BypassGameIDs")
	}
	router.ownerLookup = func(_ uint8, _, _ netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "chrome.exe"}, nil
	}
	if !router.selectedUDP(src, other, false) {
		t.Fatal("browser UDP should still enter the tunnel in AllIPv4 + BypassGames")
	}
}

func TestConnectionPolicyGamePresetsThroughVPN(t *testing.T) {
	s := connectionSettings{Enabled: true, Games: []string{"roblox", "dbd", "valorant", "cs2", "tarkov", "rust", "minecraft", "warframe", "gta"}}
	if !s.capturesProcesses() {
		t.Fatal("game presets should enable process capture")
	}
	for _, tc := range []struct {
		proc, domain string
		want         bool
	}{
		{"RobloxPlayerBeta.exe", "", true},
		{"", "tr.rbxcdn.com", true},
		{"DeadByDaylight-Win64-Shipping.exe", "", true},
		{"VALORANT-Win64-Shipping.exe", "", true},
		{"", "auth.riotgames.com", true},
		{"cs2.exe", "", true},
		{"EscapeFromTarkov.exe", "", true},
		{"RustClient.exe", "", true},
		{"javaw.exe", "", true},
		{"Warframe.x64.exe", "", true},
		{"GTA5.exe", "", true},
		{"chrome.exe", "example.org", false},
	} {
		if got := s.selects(wnet.ProcessOwner{Name: tc.proc}, tc.domain); got != tc.want {
			t.Errorf("selects(%q, %q) = %v, want %v", tc.proc, tc.domain, got, tc.want)
		}
	}
}

func TestNativeAWGRejectsSecretsAndUnsupportedConfig(t *testing.T) {
	for _, raw := range []string{`{"private_key":"secret"}`, `{"unknown":"secret"}`, `{"endpoint":"secret"}`} {
		err := validateNativeAWG(json.RawMessage(raw))
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid or leaked config", err)
		}
	}
}

func TestConnectionUDPRecoversWithoutDirectFallback(t *testing.T) {
	dev := newChanDev()
	e := newEngine(testConfig(), dev, clientIP, &tcpRelay{ctx: context.Background()})
	defer e.close()
	src := netip.MustParseAddrPort("192.168.1.10:54000")
	dst := netip.MustParseAddrPort("203.0.113.10:50000")
	router := &connectionRouter{settings: connectionSettings{Enabled: true, Protocol: "custom", Discord: true}}
	router.ownerLookup = func(uint8, netip.AddrPort, netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "Discord.exe", PID: 42}, nil
	}
	e.connection = router
	f := &uflow{key: flowKey{src.Port(), dst, src.Addr()}, last: time.Now(), started: time.Now()}
	e.flows[f.key] = f
	e.assignConnection(f)
	f.mu.Lock()
	if !f.failed || f.conn != nil || f.tunnel != nil {
		t.Fatal("failed tunnel fell back to direct")
	}
	f.retryAfter = time.Now().Add(-time.Second)
	f.mu.Unlock()
	m := newTransportMock(t)
	m.start()
	router.transport.Store(transportClient(m))
	defer router.transport.Load().close()
	e.udp(wnet.UDPPacket{Src: src, Dst: dst, Payload: []byte("voice after recovery")})
	select {
	case packet := <-dev.out:
		reply, err := wnet.ParseUDP4(packet)
		if err != nil || reply.Dst != src || reply.Src != dst || string(reply.Payload) != "voice after recovery" {
			t.Fatalf("recovered datagram changed: %+v, %v", reply, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("UDP did not recover after the selected transport became ready")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed || f.conn != nil || f.tunnel == nil {
		t.Fatal("recovery used the wrong transport")
	}
}

func TestConnectionSettingsUpdatesAreSerialized(t *testing.T) {
	prevIdx, prevAddr := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = prevIdx, prevAddr })

	s := defaultSettings()
	s.Fake = ""
	c := newController(s)
	c.persist = func(settings) error { return nil }
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.update(func(s *settings) error { s.FakeTTL++; return nil }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := c.settings().FakeTTL; got != 25 {
		t.Fatalf("concurrent updates lost: TTL %d", got)
	}
}

func TestAWGModeExcludesCustomHeaders(t *testing.T) {
	normal, err := acquireAWGMode(false)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := acquireAWGMode(true); err == nil {
		release()
		normal()
		t.Fatal("native headers overlapped WARP")
	}
	normal()
	native, err := acquireAWGMode(true)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := acquireAWGMode(false); err == nil {
		release()
		native()
		t.Fatal("WARP overlapped native headers")
	}
	native()
	release, err := acquireAWGMode(false)
	if err != nil {
		t.Fatal("lease not released", err)
	}
	release()
}

func TestTraceFailureStillForwardsInstalledRoutes(t *testing.T) {
	srv, err := wnet.ListenUDP(0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	server := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(srv.LocalAddr().(*net.UDPAddr).Port))
	go func() {
		b := make([]byte, 256)
		n, peer, err := srv.ReadFromUDPAddrPort(b)
		if err == nil {
			srv.WriteToUDPAddrPort(b[:n], peer)
		}
	}()
	dev := newChanDev()
	cfg := testConfig()
	cfg.routes = []netip.Prefix{netip.MustParsePrefix("18.0.0.0/8")}
	cfg.captureAll = true
	e := newEngine(cfg, dev, clientIP, nil)
	e.connection = &connectionRouter{}
	defer e.close()
	go e.run()
	src := netip.AddrPortFrom(clientIP, 54001)
	dev.in <- wnet.BuildUDP4(src, server, []byte("forward even without trace"), 1)
	select {
	case b := <-dev.out:
		u, err := wnet.ParseUDP4(b)
		if err != nil || u.Dst != src || string(u.Payload) != "forward even without trace" {
			t.Fatalf("bad reply: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("trace failure blackholed non-AWS UDP")
	}
}

func TestCaptureRejectsMulticast(t *testing.T) {
	e := newEngine(&config{captureAll: true}, newChanDev(), clientIP, nil)
	defer e.close()
	for _, s := range []string{"239.255.255.250", "224.0.0.251", "224.0.0.252", "255.255.255.255", "0.0.0.0"} {
		if e.routed(netip.MustParseAddr(s)) {
			t.Errorf("non-unicast routed: %s", s)
		}
	}
	if !e.routed(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("public UDP blocked")
	}
}

func TestEpicResourceHostsAndDiscordPreset(t *testing.T) {
	s := connectionSettings{Enabled: true, Epic: true}
	for _, host := range []string{"fortnite-vod.akamaized.net", "fortnite-storage-live.s3.amazonaws.com"} {
		if !s.selects(wnet.ProcessOwner{}, host) {
			t.Errorf("Epic resource not selected: %s", host)
		}
	}
	for _, host := range []string{"unrelated.akamaized.net", "other.s3.amazonaws.com"} {
		if s.selects(wnet.ProcessOwner{}, host) {
			t.Errorf("unrelated resource selected: %s", host)
		}
	}
	owner := wnet.ProcessOwner{Name: "Discord.exe", PID: 1}
	preset := connectionSettings{Enabled: true, Discord: true}
	manual := connectionSettings{Enabled: true, Processes: []string{"Discord.exe"}}
	for _, host := range []string{"", "discord.com", "unrelated.example"} {
		if preset.selects(owner, host) != manual.selects(owner, host) {
			t.Fatal("Discord preset differs from manual executable selection")
		}
	}
}

func TestRejectIncompleteWarpBeforeSaving(t *testing.T) {
	s := defaultSettings()
	s.Fake = ""
	c := newController(s)
	c.st = stateOn
	c.persist = func(settings) error {
		t.Fatal("incomplete WARP profile reached disk")
		return nil
	}
	s.Connection.Enabled = true
	if err := c.apply(s); err == nil || !strings.Contains(err.Error(), "ключ WARP") {
		t.Fatal("missing validation", err)
	}
	if st, _ := c.state(); st != stateOn || c.settings().Connection.Enabled {
		t.Fatal("lost the running configuration")
	}
	s.Warp.PrivateKey, s.Warp.Address, s.Warp.PeerKey = "test", "192.0.2.1", "test"
	if _, err := s.config(); err != nil {
		t.Fatal("complete WARP profile rejected", err)
	}
	s.Connection.Enabled, s.Warp = false, warpSettings{}
	if _, err := s.config(); err != nil {
		t.Fatal("disabled WARP requires a key", err)
	}
}

func TestCountGameTunnelOnce(t *testing.T) {
	dev := newChanDev()
	tcp := &tcpRelay{ctx: context.Background()}
	e := newEngine(testConfig(), dev, clientIP, tcp)
	m := newTransportMock(t)
	m.start()
	router := &connectionRouter{settings: connectionSettings{Enabled: true, Protocol: "custom", AllIPv4: true}, tcp: tcp}
	router.transport.Store(transportClient(m))
	defer router.transport.Load().close()
	e.connection = router
	defer e.close()
	dst := netip.MustParseAddrPort("18.157.12.238:9095")
	e.cfg.routes = []netip.Prefix{netip.PrefixFrom(dst.Addr(), 32)}
	for range 3 {
		e.udp(wnet.UDPPacket{Src: netip.AddrPortFrom(clientIP, 54001), Dst: dst, Payload: []byte("match")})
		select {
		case <-dev.out:
		case <-time.After(2 * time.Second):
			t.Fatal("no reply")
		}
	}
	if e.stat.snapshot().GameFlows != 1 || len(e.gameFlows()) != 1 {
		t.Fatal("wrong tunnel count")
	}
}
