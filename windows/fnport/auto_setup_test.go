package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

func testAdapterInfoOK(string) (wnet.IfaceInfo, error) {
	return wnet.IfaceInfo{Index: 1, Alias: "Ethernet"}, nil
}

func testFakeKeys() warpSettings {
	return warpSettings{
		PrivateKey: "cGf4bH9iL2jN5pQ8rS1tU4vW7xY0zA3bC6dE9fG2hI4=",
		Address:    "172.16.0.2",
		PeerKey:    "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo=",
		Jc:         4,
		Jmin:       40,
		Jmax:       70,
	}
}

func TestScoreDirectGameScenarios(t *testing.T) {
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "no_reply"}); pct != 0 {
		t.Fatalf("no_reply pct = %d, want 0", pct)
	}
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "no", PortKept: "yes"}); pct != 100 {
		t.Fatalf("clean path pct = %d, want 100", pct)
	}
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "no", PortKept: "no"}); pct != 75 {
		t.Fatalf("no freeze + NAT port change pct = %d, want 75", pct)
	}
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "yes", Fake: "works", PortKept: "yes"}); pct != 100 {
		t.Fatalf("freeze + works + PortKept=yes pct = %d, want 100", pct)
	}
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "yes", Fake: "works", PortKept: "no"}); pct != 75 {
		t.Fatalf("freeze + works + PortKept=no pct = %d, want 75", pct)
	}
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "yes", Fake: "partial", PortKept: "yes"}); pct != 70 {
		t.Fatalf("freeze + partial + PortKept=yes pct = %d, want 70", pct)
	}
	if pct, _ := scoreDirectGame(&checkResult{Freeze: "yes", Fake: "fails", PortKept: "no"}); pct >= 30 {
		t.Fatalf("freeze + fails + PortKept=no pct = %d, want <30", pct)
	}
}

func TestAutoSetupFullScenarios(t *testing.T) {
	beacons := []netip.Addr{netip.MustParseAddr("3.66.90.173"), netip.MustParseAddr("18.133.162.202")}

	t.Run("direct 100 pct and services OK skips VPN completely", func(t *testing.T) {
		s := defaultSettings()
		s.Connection.Enabled = true
		rec := s
		rec.Fake = "quic_initial_yandex_ru.bin"
		rec.FakeTTL = 4
		vpnCalled := false

		out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
			conflict:    func() string { return "" },
			adapterInfo: testAdapterInfoOK,
			beacons:     func() []netip.Addr { return beacons },
			pingBeacon:  func(netip.Addr) time.Duration { return 46 * time.Millisecond },
			runProvider: func(settings) *checkResult {
				return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "yes", Fake: "works", FakeFile: rec.Fake, TTL: 4, PortKept: "yes", Recommend: &rec}
			},
			directServices: func(context.Context, []epicResult) directServicesReport {
				return directServicesReport{EpicOK: true, YouTubeOK: true, DiscordOK: true}
			},
			listCandidates: func(context.Context, settings) []profileCheckCandidate {
				vpnCalled = true
				return nil
			},
		}, func(string, string) {})

		if vpnCalled {
			t.Fatal("VPN search must be skipped when direct path and all services pass")
		}
		if !out.res.Success || out.res.ChosenMode != "direct" || out.res.ReadyPct != 100 {
			t.Fatalf("unexpected direct outcome: %+v", out.res)
		}
		if out.nextSettings == nil || out.nextSettings.Connection.Enabled || out.nextSettings.Fake != "quic_initial_yandex_ru.bin" || out.nextSettings.FakeTTL != 4 {
			t.Fatalf("unexpected applied settings: %+v", out.nextSettings)
		}
	})

	t.Run("direct game 100 pct + blocked services auto-registers WARP in hybrid mode", func(t *testing.T) {
		s := defaultSettings()
		s.Connection.Protocol = "off"
		s.Warp = warpSettings{Jc: 4, Jmin: 40, Jmax: 70}
		regCalled := false
		var savedWarp warpSettings

		out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
			conflict:    func() string { return "" },
			adapterInfo: testAdapterInfoOK,
			beacons:     func() []netip.Addr { return beacons },
			pingBeacon:  func(netip.Addr) time.Duration { return 52 * time.Millisecond },
			runProvider: func(cur settings) *checkResult {
				if cur.Connection.Enabled || cur.Warp.Enabled {
					t.Fatal("Stage 1 provider check must run on direct-only snapshot")
				}
				return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "no", PortKept: "yes"}
			},
			directServices: func(context.Context, []epicResult) directServicesReport {
				return directServicesReport{EpicOK: false, YouTubeOK: false, DiscordOK: false, Blocked: []string{"Epic", "YouTube", "Discord"}}
			},
			listCandidates: func(_ context.Context, cur settings) []profileCheckCandidate {
				if cur.Warp.ready() {
					return []profileCheckCandidate{{label: "WARP", conn: connectionSettings{Protocol: "warp", Enabled: true}}}
				}
				return nil
			},
			registerWarp: func(warpSettings) (warpSettings, error) {
				regCalled = true
				return testFakeKeys(), nil
			},
			saveWarp: func(ws warpSettings) { savedWarp = ws },
			evalVPN: func(_ context.Context, cur settings, _ string, cand profileCheckCandidate, _ []netip.Addr, _ directServicesReport) vpnEvalResult {
				return vpnEvalResult{
					Candidate:     cand,
					HandshakePing: 68 * time.Millisecond,
					RequiredOK:    true,
					AllServicesOK: true,
					UDP:           tunnelUDPReport{OK: true, Got: 30, Sent: 30, MedianRTT: 140 * time.Millisecond},
				}
			},
		}, func(string, string) {})

		if !regCalled || !savedWarp.ready() {
			t.Fatal("expected automatic WARP registration for zero-key user")
		}
		if !out.res.Success || out.res.ChosenMode != "hybrid" || out.res.ReadyPct != 100 {
			t.Fatalf("expected 100%% hybrid outcome, got %+v", out.res)
		}
		if out.nextSettings == nil || !out.nextSettings.Connection.Enabled || out.nextSettings.Connection.Protocol != "warp" ||
			out.nextSettings.Connection.AllIPv4 || !out.nextSettings.Connection.EpicAlways ||
			!out.nextSettings.Connection.YouTube || !out.nextSettings.Connection.Discord {
			t.Fatalf("expected hybrid selective routing with direct game, got %+v", out.nextSettings.Connection)
		}
	})

	t.Run("subscription skips RU relay exit, prefers fast FI over slow DE, and upgrades 75 pct NAT direct to AllIPv4", func(t *testing.T) {
		s := defaultSettings()
		s.Warp = testFakeKeys()
		sub := &connectionSubscription{
			URL: "https://sub.example/list",
			Nodes: []subscriptionNode{
				{ID: "ru", Name: "RU Moscow", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"ru.example","server_port":1080}`)},
				{ID: "de", Name: "DE Slow", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"de.example","server_port":1080}`)},
				{ID: "fi", Name: "FI Fast", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"fi.example","server_port":1080}`)},
			},
		}
		s.Connection.Subscription = sub

		out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
			conflict:    func() string { return "" },
			adapterInfo: testAdapterInfoOK,
			beacons:     func() []netip.Addr { return beacons },
			pingBeacon:  func(netip.Addr) time.Duration { return 50 * time.Millisecond },
			runProvider: func(settings) *checkResult {
				return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "yes", Fake: "works", FakeFile: "quic_initial_vk_com.bin", TTL: 4, PortKept: "no"}
			},
			directServices: func(context.Context, []epicResult) directServicesReport {
				return directServicesReport{EpicOK: true, YouTubeOK: false, DiscordOK: false, Blocked: []string{"YouTube", "Discord"}}
			},
			listCandidates: func(context.Context, settings) []profileCheckCandidate {
				return []profileCheckCandidate{
					{label: "RU Moscow", ping: 15 * time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: sub.Nodes[0].Config, Subscription: &connectionSubscription{URL: sub.URL, Selected: "ru", Nodes: sub.Nodes}}},
					{label: "DE Slow", ping: 90 * time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: sub.Nodes[1].Config, Subscription: &connectionSubscription{URL: sub.URL, Selected: "de", Nodes: sub.Nodes}}},
					{label: "FI Fast", ping: 38 * time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: sub.Nodes[2].Config, Subscription: &connectionSubscription{URL: sub.URL, Selected: "fi", Nodes: sub.Nodes}}},
					{label: "WARP", conn: connectionSettings{Protocol: "warp"}},
				}
			},
			evalVPN: func(_ context.Context, _ settings, _ string, cand profileCheckCandidate, _ []netip.Addr, _ directServicesReport) vpnEvalResult {
				switch cand.label {
				case "RU Moscow":
					return vpnEvalResult{Candidate: cand, FailedService: "YouTube"}
				case "DE Slow":
					return vpnEvalResult{Candidate: cand, RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, Got: 27, Sent: 30, LossPct: 10, MedianRTT: 115 * time.Millisecond}}
				case "FI Fast":
					return vpnEvalResult{Candidate: cand, RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, Got: 30, Sent: 30, LossPct: 0, MedianRTT: 56 * time.Millisecond, Jitter: 6 * time.Millisecond}}
				default:
					return vpnEvalResult{Candidate: cand, ConnectErr: "should have early-exited before WARP"}
				}
			},
		}, func(string, string) {})

		if !out.res.Success || out.res.VPNLabel != "FI Fast" || out.res.ChosenMode != "vpn_all" || out.res.ReadyPct != 100 {
			t.Fatalf("expected FI Fast vpn_all 100%%, got %+v", out.res)
		}
		if !out.res.OfferDirectGame {
			t.Fatal("expected OfferDirectGame fallback option since direct was 75%")
		}
		if out.nextSettings == nil || !out.nextSettings.Connection.AllIPv4 || !out.nextSettings.Connection.BypassRU || out.nextSettings.Connection.BypassGames ||
			out.nextSettings.Connection.Subscription == nil || out.nextSettings.Connection.Subscription.Selected != "fi" {
			t.Fatalf("unexpected subscription/routing upgrade: %+v", out.nextSettings.Connection)
		}
	})

	t.Run("partial direct 75 pct keeps game direct when WARP ping is high (165ms)", func(t *testing.T) {
		s := defaultSettings()
		s.Warp = testFakeKeys()
		out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
			conflict:    func() string { return "" },
			adapterInfo: testAdapterInfoOK,
			beacons:     func() []netip.Addr { return beacons },
			pingBeacon:  func(netip.Addr) time.Duration { return 48 * time.Millisecond },
			runProvider: func(settings) *checkResult {
				return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "no", PortKept: "no"}
			},
			directServices: func(context.Context, []epicResult) directServicesReport {
				return directServicesReport{EpicOK: false, YouTubeOK: false, DiscordOK: false, Blocked: []string{"Epic", "YouTube", "Discord"}}
			},
			listCandidates: func(context.Context, settings) []profileCheckCandidate {
				return []profileCheckCandidate{{label: "WARP", conn: connectionSettings{Protocol: "warp", Enabled: true}}}
			},
			evalVPN: func(_ context.Context, _ settings, _ string, cand profileCheckCandidate, _ []netip.Addr, _ directServicesReport) vpnEvalResult {
				return vpnEvalResult{Candidate: cand, RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, Got: 29, Sent: 30, LossPct: 3, MedianRTT: 165 * time.Millisecond, Jitter: 95 * time.Millisecond}}
			},
		}, func(string, string) {})

		if !out.res.Success || out.res.ChosenMode != "hybrid" || out.res.ReadyPct != 75 || !out.res.OfferGameVPN {
			t.Fatalf("expected hybrid preserving 48ms direct match over 165ms WARP, got %+v", out.res)
		}
		if out.nextSettings.Connection.AllIPv4 {
			t.Fatal("must NOT route game through slow 165ms WARP automatically when direct game scored 75%")
		}
	})

	t.Run("direct blocked + WARP blocked yields honest 0 pct verdict with NeedsCustomVPN", func(t *testing.T) {
		s := defaultSettings()
		out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
			conflict:    func() string { return "" },
			adapterInfo: testAdapterInfoOK,
			beacons:     func() []netip.Addr { return beacons },
			pingBeacon:  func(netip.Addr) time.Duration { return 0 },
			runProvider: func(settings) *checkResult {
				return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "no_reply", PortKept: "no"}
			},
			directServices: func(context.Context, []epicResult) directServicesReport {
				return directServicesReport{Blocked: []string{"Epic", "YouTube", "Discord"}}
			},
			listCandidates: func(context.Context, settings) []profileCheckCandidate { return nil },
			registerWarp:   func(warpSettings) (warpSettings, error) { return warpSettings{}, errors.New("blocked") },
		}, func(string, string) {})

		if out.res.Success || out.res.ChosenMode != "blocked" || out.res.ReadyPct != 0 || !out.res.NeedsCustomVPN || out.nextSettings != nil {
			t.Fatalf("unexpected blocked outcome: res=%+v next=%+v", out.res, out.nextSettings)
		}
	})

	t.Run("conflict stops cleanly before probing beacons and stops-restarts when wasOn", func(t *testing.T) {
		s := defaultSettings()
		outConflict := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
			conflict: func() string { return "ВПН «AmneziaVPN»" },
		}, func(string, string) {})
		if outConflict.res.Success || outConflict.beaconsHit || outConflict.res.Conflict != "ВПН «AmneziaVPN»" {
			t.Fatalf("unexpected conflict outcome: %+v", outConflict)
		}

		stopped := false
		outRunning := runAutoSetup(context.Background(), nil, s, true, autoSetupDeps{
			conflict:    func() string { return "" },
			adapterInfo: testAdapterInfoOK,
			beacons:     func() []netip.Addr { return beacons },
			pingBeacon:  func(netip.Addr) time.Duration { return 44 * time.Millisecond },
			stopEngine:  func() { stopped = true },
			runProvider: func(settings) *checkResult {
				if !stopped {
					t.Fatal("expected running engine to be stopped before provider probes")
				}
				return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "no", PortKept: "yes"}
			},
			directServices: func(context.Context, []epicResult) directServicesReport {
				return directServicesReport{EpicOK: true, YouTubeOK: true, DiscordOK: true}
			},
		}, func(string, string) {})
		if !stopped || !outRunning.res.Success {
			t.Fatalf("expected stopped=true and success, got stopped=%v res=%+v", stopped, outRunning.res)
		}
	})
}

func TestSwitchAutoSetupGameRouteTogglesCleanly(t *testing.T) {
	prevIdx, prevAddr := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = prevIdx, prevAddr })

	s := defaultSettings()
	s.Fake = ""
	s.Warp = testFakeKeys()
	s.Connection = connectionSettings{Enabled: true, Protocol: "warp", Epic: true}
	ctl := newController(s)
	ctl.persist = func(settings) error { return nil }

	if err := switchAutoSetupGameRoute(ctl, true, "quic_initial_vk_com.bin", 4); err != nil {
		t.Fatal(err)
	}
	afterVPN := ctl.settings()
	if !afterVPN.Connection.AllIPv4 || !afterVPN.Connection.BypassRU || afterVPN.Connection.BypassGames || !afterVPN.Connection.EpicAlways ||
		afterVPN.Fake != "quic_initial_vk_com.bin" || afterVPN.FakeTTL != 4 {
		t.Fatalf("switch to game VPN failed: %+v", afterVPN)
	}

	if err := switchAutoSetupGameRoute(ctl, false, "quic_initial_vk_com.bin", 4); err != nil {
		t.Fatal(err)
	}
	afterHybrid := ctl.settings()
	if afterHybrid.Connection.AllIPv4 || !afterHybrid.Connection.DirectSplitTLS || !afterHybrid.Connection.YouTube || !afterHybrid.Connection.Discord {
		t.Fatalf("switch back to hybrid failed: %+v", afterHybrid.Connection)
	}
}

func TestAutoSetupBrokenCustomNodeRescuedByAutoWARP(t *testing.T) {
	s := defaultSettings()
	s.Connection = connectionSettings{
		Protocol: "socks",
		Config:   json.RawMessage(`{"type":"socks","server":"dead.example","server_port":1080}`),
	}
	s.Warp = warpSettings{Jc: 4, Jmin: 40, Jmax: 70}
	beacons := []netip.Addr{netip.MustParseAddr("3.66.90.173")}
	warpReg := false

	out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
		conflict:    func() string { return "" },
		adapterInfo: testAdapterInfoOK,
		beacons:     func() []netip.Addr { return beacons },
		pingBeacon:  func(netip.Addr) time.Duration { return 0 },
		runProvider: func(settings) *checkResult {
			return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "no_reply", PortKept: "yes"}
		},
		directServices: func(context.Context, []epicResult) directServicesReport {
			return directServicesReport{Blocked: []string{"Epic", "YouTube", "Discord"}}
		},
		listCandidates: func(context.Context, settings) []profileCheckCandidate {
			return []profileCheckCandidate{{label: "Текущий профиль", conn: s.Connection}}
		},
		registerWarp: func(warpSettings) (warpSettings, error) {
			warpReg = true
			return testFakeKeys(), nil
		},
		saveWarp: func(warpSettings) {},
		evalVPN: func(_ context.Context, _ settings, _ string, cand profileCheckCandidate, _ []netip.Addr, _ directServicesReport) vpnEvalResult {
			if cand.conn.Protocol == "warp" {
				return vpnEvalResult{Candidate: cand, RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, Got: 30, Sent: 30, MedianRTT: 72 * time.Millisecond}}
			}
			return vpnEvalResult{Candidate: cand, FailedService: "YouTube"}
		},
	}, func(string, string) {})

	if !warpReg {
		t.Fatal("expected rescue auto-WARP registration when custom node accepted TCP but failed HTTP")
	}
	if !out.res.Success || out.res.VPNProtocol != "warp" || out.res.ChosenMode != "vpn_all" {
		t.Fatalf("expected WARP rescue vpn_all, got %+v", out.res)
	}
}

func TestProbeUDPConnDetects25PacketFreezeAndMeasuresRTT(t *testing.T) {
	runLoopback := func(dropAfter int) tunnelUDPReport {
		t.Helper()
		srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()

		doneSrv := make(chan struct{})
		go func() {
			defer close(doneSrv)
			buf := make([]byte, 2048)
			for {
				n, addr, err := srv.ReadFromUDPAddrPort(buf)
				if err != nil {
					return
				}
				if n >= 4 {
					seq := int(binary.BigEndian.Uint16(buf[2:4]))
					if dropAfter > 0 && seq >= dropAfter {
						continue
					}
				}
				_, _ = srv.WriteToUDPAddrPort(buf[:n], addr)
			}
		}()

		cli, err := net.DialUDP("udp4", nil, srv.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer cli.Close()
		rep := probeUDPConn(context.Background(), cli)
		_ = srv.Close()
		<-doneSrv
		return rep
	}

	okRep := runLoopback(0)
	if !okRep.OK || okRep.Got != 30 || okRep.LossPct != 0 || okRep.Cutoff != 0 || okRep.MedianRTT <= 0 {
		t.Fatalf("expected 30/30 clean UDP report, got %+v", okRep)
	}

	frozenRep := runLoopback(25)
	if frozenRep.OK || frozenRep.Got != 25 || frozenRep.Cutoff != 25 {
		t.Fatalf("expected 25-packet freeze cutoff detection, got %+v", frozenRep)
	}
}

func TestAutoSetupSkipConflictAndProcessGuards(t *testing.T) {
	s := defaultSettings()
	beacons := []netip.Addr{netip.MustParseAddr("3.66.90.173")}

	out := runAutoSetup(context.Background(), nil, s, false, autoSetupDeps{
		skipConflict: true,
		conflict:     func() string { return "Zapret (winws.exe)" },
		adapterInfo:  testAdapterInfoOK,
		beacons:      func() []netip.Addr { return beacons },
		pingBeacon:   func(netip.Addr) time.Duration { return 45 * time.Millisecond },
		runProvider: func(settings) *checkResult {
			return &checkResult{Control: []cityReplies{{City: "Франкфурт"}}, Freeze: "no", PortKept: "yes"}
		},
		directServices: func(context.Context, []epicResult) directServicesReport {
			return directServicesReport{EpicOK: true, YouTubeOK: true, DiscordOK: true}
		},
	}, func(string, string) {})
	if !out.res.Success || out.res.ChosenMode != "direct" || out.res.Conflict != "" {
		t.Fatalf("expected skipConflict=true to bypass conflict stop cleanly, got %+v", out.res)
	}
	if len(out.res.SummaryLines) == 0 || out.res.SummaryLines[0] != "Пропущен активный конфликт (Zapret (winws.exe)) — проверка выполнена поверх него." {
		t.Fatalf("expected skipped conflict note in summary, got %v", out.res.SummaryLines)
	}

	if !shouldSkipConflictProcess(123, 123, `C:\Program Files\MatchRoute\other.exe`, `C:\Program Files\MatchRoute`) {
		t.Fatal("must skip own PID")
	}
	if !shouldSkipConflictProcess(999, 123, `C:\Program Files\MatchRoute\sing-box.exe`, `C:\Program Files\MatchRoute`) {
		t.Fatal("must skip MatchRoute's own bundled processes in appDir")
	}
	if shouldSkipConflictProcess(999, 123, `C:\Tools\Zapret\winws.exe`, `C:\Program Files\MatchRoute`) {
		t.Fatal("expected external Zapret winws.exe not to be skipped by self guard")
	}
	if got := conflictActionLabel("Zapret (winws.exe)", true); got != "Закрыть Zapret и продолжить" {
		t.Fatalf("unexpected conflictActionLabel for Zapret: %q", got)
	}
	if got := conflictActionLabel("ВПН «Radmin VPN»", false); got != "Закрыть сторонний ВПН" {
		t.Fatalf("unexpected conflictActionLabel for VPN: %q", got)
	}
	if got := conflictActionLabel("системный прокси Windows (127.0.0.1:8080)", true); got != "Отключить системный прокси и продолжить" {
		t.Fatalf("unexpected conflictActionLabel for proxy: %q", got)
	}
}

func TestPrioritizeAutoCandidatesAndAdaptiveWarpPropagation(t *testing.T) {
	cands := []profileCheckCandidate{
		{label: "🇷🇺 Москва 1", ping: 10 * time.Millisecond, conn: connectionSettings{Protocol: "vless"}},
		{label: "🇷🇺 Санкт-Петербург", ping: 12 * time.Millisecond, conn: connectionSettings{Protocol: "vless"}},
		{label: "Russia VIP", ping: 14 * time.Millisecond, conn: connectionSettings{Protocol: "vless"}},
		{label: "Инфо о подписке (Россия)", ping: 16 * time.Millisecond, conn: connectionSettings{Protocol: "vless"}},
		{label: "🇷🇺 -> 🇩🇪 Relay", ping: 28 * time.Millisecond, conn: connectionSettings{Protocol: "vless"}},
		{label: "🇩🇪 Франкфурт", ping: 48 * time.Millisecond, conn: connectionSettings{Protocol: "vless"}},
		{label: "WARP", conn: connectionSettings{Protocol: "warp"}},
	}
	ordered := prioritizeAutoCandidates(cands)
	if len(ordered) != 3 || ordered[0].label != "🇷🇺 -> 🇩🇪 Relay" || ordered[1].label != "🇩🇪 Франкфурт" || ordered[2].label != "WARP" {
		t.Fatalf("unexpected candidate ordering (RU dummy/exit nodes must not crowd out EU/relay nodes): %+v", ordered)
	}

	ws := warpSettings{}
	applyAdaptiveWarp(&ws, vpnEvalResult{AdaptiveMTU: 1200, AdaptiveStrong: true, AdaptiveI1: "<b 0xdeadbeef>"})
	if ws.MTU != 1200 || !ws.StrongObfuscation || ws.I1 != "<b 0xdeadbeef>" {
		t.Fatalf("expected all adaptive WARP parameters to propagate, got %+v", ws)
	}
}
