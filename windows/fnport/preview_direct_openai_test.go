package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"golang.org/x/net/dns/dnsmessage"
)

func setPreviewDirectOpenAI(t *testing.T, enabled string) {
	t.Helper()
	old := previewDirectOpenAI
	previewDirectOpenAI = enabled
	t.Cleanup(func() { previewDirectOpenAI = old })
}

func TestPreviewOpenAIPolicyRequiresFirstPartyHost(t *testing.T) {
	setPreviewDirectOpenAI(t, "off")
	s := connectionSettings{Enabled: true, AI: true}
	if s.previewOpenAIHost("ws.chatgpt.com") || !s.selects(wnet.ProcessOwner{}, "ws.chatgpt.com") {
		t.Fatal("ordinary builds must keep existing AI preset")
	}
	previewDirectOpenAI = "on"
	for _, host := range []string{"chatgpt.com", "Ws.ChatGPT.com.", "codex-cloud-environments.chatgpt.com", "api.openai.com", "auth.openai.com", "cdn.oaistatic.com", "files.oaiusercontent.com", "ab.oaistatsig.com"} {
		if !s.previewOpenAIHost(host) || s.selects(wnet.ProcessOwner{}, host) {
			t.Errorf("recognized first-party name not direct: %q", host)
		}
	}
	for _, host := range []string{"", "192.0.2.21", "evilchatgpt.com", "chatgpt.com.example.org", "foo..chatgpt.com", " chatgpt.com", "https://chatgpt.com", "chatgpt.com:443", "cloudflare-ech.com", "challenges.cloudflare.com", "claude.ai", "www.epicgames.com"} {
		if s.previewOpenAIHost(host) {
			t.Errorf("unexpected exemption: %q", host)
		}
	}
	if !s.selects(wnet.ProcessOwner{}, "claude.ai") {
		t.Fatal("unrelated AI preset behavior changed")
	}
	s.Enabled = false
	if s.previewOpenAIHost("chatgpt.com") {
		t.Fatal("disabled MatchRoute connection still classifies traffic")
	}
}

func TestPreviewOpenAIFullIPv4KeepsUnidentifiedTrafficOnExistingPolicy(t *testing.T) {
	setPreviewDirectOpenAI(t, "on")
	s := connectionSettings{Enabled: true, AllIPv4: true, AI: true, BlockQUIC: true}
	if direct, learn := s.fullIPv4DirectTLS("ws.chatgpt.com", "extra"); !direct || learn {
		t.Fatalf("known WebSocket TLS should use direct without an IP lease: direct=%t learn=%t", direct, learn)
	}
	for _, host := range []string{"", "cloudflare-ech.com", "login.workos.com", "www.epicgames.com", "chatgpt.com.invalid"} {
		if direct, learn := s.fullIPv4DirectTLS(host, "extra"); direct || learn {
			t.Fatalf("unidentified/third-party host %q switched routes", host)
		}
	}
	src := netip.MustParseAddrPort("192.0.2.2:42114")
	shared := netip.MustParseAddrPort("198.51.100.10:443")
	r := &connectionRouter{settings: s, ownerLookup: func(uint8, netip.AddrPort, netip.AddrPort) (wnet.ProcessOwner, error) {
		return wnet.ProcessOwner{Name: "ChatGPT.exe"}, nil
	}}
	if r.directProcess(6, src, shared) || !r.selectedUDP(src, shared, false) || !r.dropsQUIC(src, shared, false) {
		t.Fatal("preview silently exempted a process or guessed a UDP destination")
	}
	s.BypassRU = true
	if direct, learn := s.fullIPv4DirectTLS("example.ru", ""); !direct || !learn {
		t.Fatal("existing explicit BypassRU policy changed")
	}
	if direct, learn := s.fullIPv4DirectTLS("", "direct_ru"); !direct || learn {
		t.Fatal("existing explicit BypassRU IP lease policy changed")
	}
}

func TestPreviewOpenAIDNSUsesPhysicalOnly(t *testing.T) {
	setPreviewDirectOpenAI(t, "on")
	for _, allIPv4 := range []bool{false, true} {
		s := connectionSettings{Enabled: true, AllIPv4: allIPv4, AI: true, Domains: []string{"chatgpt.com"}}
		r := &connectionRouter{settings: s}
		b := newWinDNSBroker(r, nil, nil)
		directCalls, tunnelCalls, ipRoutes := 0, 0, 0
		failure := errors.New("mock resolver failure")
		tunnel := func(context.Context, string) (net.Conn, error) { tunnelCalls++; return nil, failure }
		b.dohPrimary = vpn.NewDoHClient("plain", "cloudflare", tunnel)
		b.dohFallback = vpn.NewDoHClient("plain", "google", tunnel)
		b.addRoute = func(netip.Prefix) error { ipRoutes++; return nil }
		b.refreshDomains(context.Background(), []string{"chatgpt.com", "ws.chatgpt.com"})
		for _, kind := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA, dnsTypeHTTPS} {
			q := dnsmessage.Question{Name: dnsmessage.MustNewName("ws.chatgpt.com."), Type: kind, Class: dnsmessage.ClassINET}
			m := dnsmessage.Message{Header: dnsmessage.Header{ID: 42}, Questions: []dnsmessage.Question{q}}
			wire, err := m.Pack()
			if err != nil {
				t.Fatal(err)
			}
			m.Response = true
			if kind == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type, TTL: 120},
					Body:   &dnsmessage.AResource{A: [4]byte{198, 51, 100, 10}},
				}}
			}
			if kind == dnsmessage.TypeAAAA {
				m.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type, TTL: 120},
					Body:   &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("2001:db8::1").As16()},
				}}
			}
			want, err := m.Pack()
			if err != nil {
				t.Fatal(err)
			}
			b.physical = func(_ context.Context, w []byte, _ dnsmessage.Header, got dnsmessage.Question) ([]byte, error) {
				directCalls++
				if !bytes.Equal(w, wire) || got != q {
					t.Fatal("query changed")
				}
				return want, nil
			}
			if got := b.answer(context.Background(), wire, dnsSelected); !bytes.Equal(got, want) || b.service("ws.chatgpt.com") != "" {
				t.Fatalf("known host selected VPN resolver or rewrote reply, fullIPv4=%t type=%v", allIPv4, kind)
			}
			b.physical = func(context.Context, []byte, dnsmessage.Header, dnsmessage.Question) ([]byte, error) {
				directCalls++
				return nil, failure
			}
			var refused dnsmessage.Message
			if err := refused.Unpack(b.answer(context.Background(), wire, dnsWindows)); err != nil || refused.RCode != dnsmessage.RCodeServerFailure {
				t.Fatal("physical resolver failure did not stay visible")
			}
		}
		if directCalls != 6 || tunnelCalls != 0 || ipRoutes != 0 ||
			r.serviceOf(netip.MustParseAddr("198.51.100.10")) != "" ||
			b.hasHostRoute(netip.MustParseAddr("198.51.100.10")) {
			t.Fatalf("DNS produced a fallback or IP route: direct=%d tunnel=%d ip=%d", directCalls, tunnelCalls, ipRoutes)
		}
	}
}
