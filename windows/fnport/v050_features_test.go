package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"golang.org/x/net/dns/dnsmessage"
)

func TestImportV050RealCoreCheck(t *testing.T) {
	core := os.Getenv("FNPORT_TEST_SING_BOX")
	if core == "" {
		t.Skip("native core not configured")
	}
	cases := []struct {
		name     string
		uri      string
		proto    string
		wantFrag bool
	}{
		{
			name:  "AnyTLS",
			uri:   "anytls://secretpass@localhost:8443?sni=example.org&fp=chrome&alpn=h2,http/1.1#Any",
			proto: "anytls",
		},
		{
			name:  "TUIC v5",
			uri:   "tuic://00000000-0000-4000-8000-000000000001:secretpass@localhost:443?sni=example.org&congestion_control=bbr&udp_relay_mode=quic&zero_rtt_handshake=1#TUIC",
			proto: "tuic",
		},
		{
			name:     "VLESS TLS Fragment",
			uri:      "vless://00000000-0000-4000-8000-000000000001@localhost:443?encryption=none&security=tls&sni=example.org&fragment=1&record_fragment=1&pqv=mlkem&spiderX=%2F#Frag",
			proto:    "vless",
			wantFrag: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, proto, err := importConnection(tc.uri, true)
			if err != nil {
				t.Fatalf("import failed: %v", err)
			}
			if proto != tc.proto {
				t.Fatalf("proto = %q, want %q", proto, tc.proto)
			}
			if tc.wantFrag {
				var obj map[string]any
				if err := json.Unmarshal(raw, &obj); err != nil {
					t.Fatal(err)
				}
				tlsObj, _ := obj["tls"].(map[string]any)
				if tlsObj["fragment"] != true || tlsObj["record_fragment"] != true {
					t.Fatalf("expected TLS fragment flags, got %v", tlsObj)
				}
			}
			b, udpOK, err := connectionConfig(connectionSettings{Enabled: true, Protocol: proto, Config: raw, Epic: true}, "lo0", 12000, "user", "pass")
			if err != nil {
				t.Fatal(err)
			}
			if !udpOK {
				t.Fatalf("%s expected connectionUDP=true", proto)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, core, "check", "-c", "stdin")
			cmd.Stdin = bytes.NewReader(b)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			if err := cmd.Run(); err != nil {
				t.Fatalf("sing-box rejected %s config: %v\n%s", proto, err, out.String())
			}
		})
	}
}

func TestProberResetsTTLSearchAndSwitchesFasterOnZeroGood(t *testing.T) {
	fs := fakes.Load()
	if len(fs) < 2 {
		t.Skip("need at least 2 fake payloads")
	}
	cfg := testConfig()
	cfg.fakes = fs[:2]
	p := newProber(cfg, &counters{})
	p.searchAfter = time.Now().Add(-time.Second)
	p.pendingTTL = nil

	batch := make([]int, fakeTrial/2)
	for i := range batch {
		batch[i] = frozenMin
	}
	p.learn(batch)

	p.fmu.Lock()
	idx := p.fakeIdx
	after := p.searchAfter
	p.fmu.Unlock()
	if idx != 1 {
		t.Fatalf("fakeIdx = %d, want 1 after %d zero-good tries", idx, fakeTrial/2)
	}
	if !after.IsZero() {
		t.Fatalf("expected searchAfter reset to zero on fake switch, got %v", after)
	}
	p.stat.mu.Lock()
	fakeSwitches := p.stat.fakeSwitch
	p.stat.mu.Unlock()
	if fakeSwitches != 1 {
		t.Fatalf("fakeSwitch counter = %d, want 1", fakeSwitches)
	}
}

func TestWarpFallbackPlanStagesAndProbeCap(t *testing.T) {
	var stages []string
	var probeCaps []int
	var calls int

	ws := warpSettings{
		ctx: context.Background(),
		onStage: func(s string) {
			stages = append(stages, s)
		},
	}
	_, err := startWarpWithPlan(ws, func(cur warpSettings) (*warpTunnel, error) {
		calls++
		if calls == 1 {
			return nil, errWarpDownload
		}
		probeCaps = append(probeCaps, cur.maxProbeEndpoints)
		return nil, nil
	})
	if err != nil {
		t.Fatalf("startWarpWithPlan returned err = %v, want nil", err)
	}
	if calls != 2 {
		t.Fatalf("connect calls = %d, want 2", calls)
	}
	if len(stages) != 1 || !strings.Contains(stages[0], "ищет выход") {
		t.Fatalf("unexpected reported stages: %v", stages)
	}
	if len(probeCaps) != 1 || probeCaps[0] != 8 {
		t.Fatalf("fallback maxProbeEndpoints = %v, want [8]", probeCaps)
	}
}

func TestDNSBrokerRefreshServiceRoutesWarmsEnabledPresets(t *testing.T) {
	router := &connectionRouter{
		settings: connectionSettings{
			Enabled:  true,
			AllIPv4:  false,
			YouTube:  true,
			Telegram: true,
			Twitch:   true,
			AI:       true,
			Steam:    true,
			Spotify:  true,
		},
	}

	var mu sync.Mutex
	var queried []string
	var routed []netip.Prefix
	hostIP := map[string]byte{}

	b := newWinDNSBroker(router, nil, nil)
	b.addRoute = func(p netip.Prefix) error {
		mu.Lock()
		routed = append(routed, p)
		mu.Unlock()
		return nil
	}
	b.dohPrimary = vpn.NewDoHClient("plain", "cloudflare", func(context.Context, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			req, err := vpn.ReadTCPDNS(server)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if err := m.Unpack(req); err != nil || len(m.Questions) == 0 {
				return
			}
			q := m.Questions[0]
			host := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
			mu.Lock()
			if !slices.Contains(queried, host) {
				queried = append(queried, host)
			}
			octet, ok := hostIP[host]
			if !ok {
				octet = byte(10 + len(hostIP))
				hostIP[host] = octet
			}
			mu.Unlock()

			m.Response = true
			m.RecursionAvailable = true
			m.RCode = dnsmessage.RCodeSuccess
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
				Body:   &dnsmessage.AResource{A: [4]byte{198, 51, 100, octet}},
			}}
			if wire, err := m.Pack(); err == nil {
				_ = vpn.WriteTCPDNS(server, wire)
			}
		}()
		return client, nil
	})
	b.dohFallback = b.dohPrimary

	b.refreshServiceRoutes(context.Background(), true)

	mu.Lock()
	gotHosts := slices.Clone(queried)
	gotRouted := slices.Clone(routed)
	mu.Unlock()

	for _, marker := range []string{"youtube", "telegram", "twitch", "chatgpt", "steampowered", "spotify"} {
		found := false
		for _, h := range gotHosts {
			if strings.Contains(h, marker) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected %q preset domain warmup query, got hosts=%v", marker, gotHosts)
		}
	}
	if len(gotRouted) == 0 {
		t.Fatal("expected /32 routes to be added for warmed preset IPs")
	}
}

func TestConnectionMenuApplyPersistsV050Protocols(t *testing.T) {
	prevIdx, prevAddr := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = prevIdx, prevAddr })

	for _, tc := range []struct {
		uri   string
		proto string
	}{
		{"anytls://pw@127.0.0.1:8443?sni=example.org#AnyTLS", "anytls"},
		{"tuic://00000000-0000-4000-8000-000000000001:pw@127.0.0.1:443?sni=example.org#TUIC", "tuic"},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			s := defaultSettings()
			s.Fake = ""
			ctl := newController(s)
			saved := make(chan settings, 1)
			ctl.persist = func(s settings) error { saved <- s; return nil }
			v := newView(ctl, &pinger{}, &checker{}, nil, func() {})
			router := new(input.Router)
			frame := func() {
				ops := new(op.Ops)
				gtx := connectionTestContext(router, ops)
				gtx.Constraints = layout.Exact(image.Pt(680, 800))
				v.warpTab(gtx)
				router.Frame(ops)
			}
			frame()
			v.connections.modeButtons[3].Click()
			frame()
			v.connections.config.SetText(tc.uri)
			v.connections.epic.Value = true
			v.connections.saveTop.Click()
			frame()
			select {
			case result := <-saved:
				if !result.Connection.Enabled || result.Connection.Protocol != tc.proto || len(result.Connection.Config) == 0 {
					t.Fatalf("%s was not persisted: %+v", tc.proto, result.Connection)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("save not submitted for %s: %s", tc.proto, v.connections.message)
			}
			for deadline := time.Now().Add(2 * time.Second); v.connections.applyDone != nil && time.Now().Before(deadline); {
				frame()
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}
