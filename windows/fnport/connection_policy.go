package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

var devTrace = "off"

var discordDomains = vpn.DiscordDomains

var youtubeDomains = []string{"youtube.com", "googlevideo.com", "ytimg.com", "youtu.be", "youtube-nocookie.com", "youtubei.googleapis.com", "ggpht.com"}

var telegramDomains = []string{"t.me", "telegram.org", "telegram.me", "tdesktop.com", "telegra.ph", "telesco.pe", "tx.me", "tg.dev", "fragment.com"}

var telegramProcesses = []string{"Telegram.exe", "AyuGram.exe", "Unigram.exe"}

var telegramPrefixes = []netip.Prefix{
	netip.MustParsePrefix("91.108.4.0/22"),
	netip.MustParsePrefix("91.108.8.0/21"),
	netip.MustParsePrefix("91.108.16.0/21"),
	netip.MustParsePrefix("91.108.56.0/22"),
	netip.MustParsePrefix("149.154.160.0/20"),
	netip.MustParsePrefix("91.105.192.0/23"),
	netip.MustParsePrefix("185.76.151.0/24"),
}

var twitchDomains = []string{"twitch.tv", "ttvnw.net", "jtvnw.net", "twitchcdn.net", "twitchsvc.net", "ext-twitch.tv"}

var aiDomains = []string{
	"openai.com", "chatgpt.com", "oaistatic.com", "oaiusercontent.com",
	"claude.ai", "anthropic.com",
	"gemini.google.com", "aistudio.google.com", "generativelanguage.googleapis.com",
	"perplexity.ai", "pplx.ai",
	"copilot.microsoft.com", "cursor.sh", "cursor.com", "poe.com", "x.ai", "grok.com",
}

var steamDomains = []string{"steampowered.com", "steamcommunity.com", "steamstatic.com", "steamcontent.com", "steamserver.net", "steam-chat.com", "s.team"}

var spotifyDomains = []string{"spotify.com", "scdn.co", "spotifycdn.com", "spoti.fi", "pscdn.co", "byspotify.com"}

var spotifyProcesses = []string{"Spotify.exe"}

var ruBypassDomains = []string{"vk.com", "vk.cc", "vkuservideo.net", "userapi.com", "mycdn.me", "yandex.com", "yandex.net", "yastatic.net", "wbstatic.net", "sberdevices.ru"}

func isRussianDomain(domain string) bool {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if d == "" {
		return false
	}
	for _, tld := range []string{"ru", "su", "xn--p1ai", "рф"} {
		if d == tld || strings.HasSuffix(d, "."+tld) {
			return true
		}
	}
	return vpn.MatchDomain(d, ruBypassDomains) || matchRemoteCategoryDomain("bypass_ru", d)
}

func (s connectionSettings) matchesExplicitTunnelDomain(domain string) bool {
	if s.Epic && vpn.MatchEpic(domain, nil) {
		return true
	}
	if s.Discord && vpn.MatchDomain(domain, vpn.DiscordDomains) {
		return true
	}
	return s.matchesExtraDomain(domain)
}

func (s connectionSettings) shouldBypassRU(domain string) bool {
	return s.Enabled && s.AllIPv4 && s.BypassRU && !s.matchesExplicitTunnelDomain(domain) && isRussianDomain(domain)
}

func (s connectionSettings) matchesPresetDomain(domain string) bool {
	presets := []struct {
		id      string
		enabled bool
		domains []string
	}{
		{"youtube", s.YouTube, youtubeDomains},
		{"telegram", s.Telegram, telegramDomains},
		{"twitch", s.Twitch, twitchDomains},
		{"ai", s.AI, aiDomains},
		{"steam", s.Steam, steamDomains},
		{"spotify", s.Spotify, spotifyDomains},
	}
	for _, p := range presets {
		if !p.enabled {
			continue
		}
		if vpn.MatchDomain(domain, p.domains) || matchRemoteCategoryDomain(p.id, domain) {
			return true
		}
	}
	return !s.AllIPv4 && gameMatchesDomain(s.Games, domain)
}

func (s connectionSettings) matchesExtraDomain(domain string) bool {
	return vpn.MatchDomain(domain, s.Domains) || s.matchesPresetDomain(domain)
}

func (s connectionSettings) tunnelsAllIPv4() bool {
	return s.Enabled && s.AllIPv4
}

func (s connectionSettings) capturesProcesses() bool {
	return len(s.Processes) > 0 || s.Telegram || s.Spotify || (!s.AllIPv4 && len(normalizeGameIDs(s.Games, false)) > 0)
}

func selectedProcess(name string, names []string) bool {
	name = strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), `\`, "/")))
	if name == "" {
		return false
	}
	for _, want := range names {
		if strings.EqualFold(name, strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

// selectsProcess reports whether ownerName belongs to manually listed processes or a selected game preset.
func (s connectionSettings) selectsProcess(name string) bool {
	if selectedProcess(name, s.Processes) {
		return true
	}
	if s.Telegram && selectedProcess(name, telegramProcesses) {
		return true
	}
	if s.Spotify && selectedProcess(name, spotifyProcesses) {
		return true
	}
	return !s.AllIPv4 && gameMatchesProcess(s.Games, name)
}

func (r *connectionRouter) directProcess(proto uint8, src, dst netip.AddrPort) bool {
	return r != nil && r.settings.tunnelsAllIPv4() && len(r.settings.DirectProcesses) > 0 &&
		selectedProcess(r.owner(proto, src, dst).Name, r.settings.DirectProcesses)
}

func (r *connectionRouter) dropsQUIC(src, dst netip.AddrPort, game bool) bool {
	if r == nil || !r.settings.Enabled || !r.settings.BlockQUIC || dst.Port() != 443 || game {
		return false
	}
	if r.settings.tunnelsAllIPv4() {
		if r.directProcess(17, src, dst) {
			return false
		}
		if r.settings.BypassRU && r.leases != nil && r.leases.ServiceOf(dst.Addr()) == "direct_ru" {
			return false
		}
		if r.settings.BypassGames {
			bypassIDs := effectiveBypassGameIDs(r.settings)
			if r.ownerLookup != nil || len(bypassIDs) > 0 {
				o := r.owner(17, src, dst)
				if (hasGameID(bypassIDs, "fortnite") && isFortniteGameUDP(o.Name, game, false, dst.Port())) ||
					gameMatchesProcess(bypassIDs, o.Name) {
					return false
				}
			}
		}
		return true
	}
	if len(r.settings.Games) > 0 || r.ownerLookup != nil {
		o := r.owner(17, src, dst)
		if gameMatchesProcess(r.settings.Games, o.Name) {
			return false
		}
	}
	return true
}

func (s connectionSettings) selects(owner wnet.ProcessOwner, domain string) bool {
	if !s.Enabled || s.previewOpenAIHost(domain) {
		return false
	}
	if s.preferIslandTunnel(domain) || s.preferMCPWarp(domain) || (s.Epic && vpn.MatchEpic(domain, nil)) {
		return true
	}
	if s.Discord && (selectedProcess(owner.Name, []string{"Discord.exe", "DiscordPTB.exe", "DiscordCanary.exe"}) || vpn.MatchDomain(domain, vpn.DiscordDomains)) {
		return true
	}
	if s.matchesExtraDomain(domain) {
		return true
	}
	return s.selectsProcess(owner.Name)
}

type connectionRouter struct {
	game        *connectionRouter
	closeGame   func()
	failuresMu  sync.Mutex
	failures    [2]connectionFailureWindow
	cancel      context.CancelFunc
	settings    connectionSettings
	transport   atomic.Pointer[connectionTransport]
	watch       *connectionWatch
	native      *warpTunnel
	tcp         *tcpRelay
	leases      *vpn.LeaseCache
	extra       atomic.Pointer[domainRules]
	trace       *networkTrace
	always      atomic.Bool
	conns       atomic.Int64
	fails       atomic.Int64
	probing     atomic.Bool
	exitReport  atomic.Pointer[vpn.ExitReport]
	ownerLookup func(uint8, netip.AddrPort, netip.AddrPort) (wnet.ProcessOwner, error)
}

func (r *connectionRouter) dial(ctx context.Context, dst netip.AddrPort, udp bool) (net.Conn, error) {
	if r.native != nil {
		var c net.Conn
		var err error
		if udp {
			c, err = r.native.net.DialUDP(dst)
		} else {
			c, err = r.native.net.DialTCP(ctx, dst)
		}
		if err != nil {
			r.fails.Add(1)
			r.native.fails.Add(1)
			return nil, err
		}
		r.conns.Add(1)
		r.native.conns.Add(1)
		return c, nil
	}
	if r.settings.Protocol == "warp" {
		w := r.tcp.waitWarpContext(ctx, nil, warpHold)
		if w == nil {
			return nil, connectionFailure("warp_wait", ctx.Err())
		}
		var c net.Conn
		var err error
		if udp {
			c, err = w.net.DialUDP(dst)
		} else {
			dialCtx, stop := context.WithTimeout(ctx, 12*time.Second)
			defer stop()
			c, err = w.net.DialTCP(dialCtx, dst)
		}
		if err != nil {
			r.fails.Add(1)
			w.fails.Add(1)
			return nil, err
		}
		r.conns.Add(1)
		w.conns.Add(1)
		return c, nil
	}
	transport := r.transport.Load()
	if transport == nil {
		return nil, fmt.Errorf("подключение недоступно")
	}
	var c net.Conn
	var err error
	for {
		if udp {
			c, err = transport.udp(ctx, dst)
		} else {
			c, err = transport.dial(ctx, dst)
		}
		// A replacement can win while a SOCKS handshake is in flight. No
		// application bytes have been sent yet, so retry on that verified core.
		latest := r.transport.Load()
		if err == nil || latest == nil || latest == transport || ctx.Err() != nil {
			break
		}
		transport = latest
	}
	if err != nil {
		if ctx.Err() == nil {
			r.requestCheck(false)
		}
		r.fails.Add(1)
		return nil, err
	}
	r.conns.Add(1)
	return c, nil
}

// A SOCKS CONNECT alone does not prove that the VPN can transfer data.
func (r *connectionRouter) works() bool {
	if r == nil {
		return false
	}
	if r.settings.Protocol == "warp" {
		if r.tcp != nil {
			if w := r.tcp.warp.Load(); w != nil {
				return w.works()
			}
		}
		return false
	}
	if r.native != nil {
		return r.native.works()
	}
	if tr := r.transport.Load(); tr != nil {
		ctx, cancel := context.WithTimeout(tr.ctx, 5*time.Second)
		defer cancel()
		_, err := vpn.TraceExit(ctx, func(ctx context.Context, _ string) (net.Conn, error) {
			return tr.dial(ctx, netip.MustParseAddrPort("1.1.1.1:443"))
		})
		if err != nil {
			r.requestCheck(false)
		}
		return err == nil
	}
	return false
}

var measureProfilePingFunc = measureProfilePing

func measureProfilePing(ctx context.Context, protocol string, raw json.RawMessage, final string) (time.Duration, error) {
	host, port, udpOnly, ok := vpn.ExtractServerEndpoint(protocol, raw, final)
	if !ok {
		return 0, errors.New("no_endpoint")
	}
	var ip netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil && parsed.Is4() {
		ip = parsed
	} else {
		var ips []netip.Addr
		if protocol == "amneziawg" || protocol == "custom" {
			ips = lookupAllContext(ctx, host)
		} else {
			ips = lookupVPNNode(ctx, host)
		}
		if len(ips) == 0 {
			return 0, errors.New("dns_failed")
		}
		ip = ips[0]
	}
	return vpn.PingEndpoint(
		ctx,
		netip.AddrPortFrom(ip, port),
		udpOnly,
		wnet.DialTCP,
		func(cctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			return wnet.DialUDP(cctx, ap)
		},
	)
}

func (r *connectionRouter) owner(proto uint8, src, dst netip.AddrPort) wnet.ProcessOwner {
	lookup := r.ownerLookup
	if lookup == nil {
		lookup = wnet.ConnectionOwner
	}
	for attempt := 0; ; attempt++ {
		o, err := lookup(proto, src, dst)
		if err == nil {
			return o
		}
		if !errors.Is(err, wnet.ErrOwnerNotFound) || attempt >= 2 {
			return wnet.ProcessOwner{}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (r *connectionRouter) observe(proto uint8, src, dst netip.AddrPort, domain, source string) {
	if r != nil && r.trace != nil {
		r.trace.observe(proto, src, dst, domain, source)
	}
}

// selectedUDP decides whether a UDP flow enters the connection tunnel while keeping
// Fortnite match/control UDP direct through fnport's port prober.
func (r *connectionRouter) selectedUDP(src, dst netip.AddrPort, game bool) bool {
	if r == nil || !r.settings.Enabled {
		return false
	}
	matchPort := (dst.Port() >= 9000 && dst.Port() <= 9999) || (dst.Port() >= 15000 && dst.Port() <= 15999)
	if r.settings.tunnelsAllIPv4() {
		if !vpn.IsRoutableIPv4(dst.Addr()) || r.directProcess(17, src, dst) {
			return false
		}
		if r.settings.BypassRU && r.leases != nil && r.leases.ServiceOf(dst.Addr()) == "direct_ru" {
			return false
		}
		if r.settings.BypassGames {
			bypassIDs := effectiveBypassGameIDs(r.settings)
			var o wnet.ProcessOwner
			if r.ownerLookup != nil || len(bypassIDs) > 0 {
				o = r.owner(17, src, dst)
			}
			if hasGameID(bypassIDs, "fortnite") && isFortniteGameUDP(o.Name, game, matchPort, dst.Port()) {
				return false
			}
			// Do not bypass arbitrary non-match Fortnite UDP (STUN/EOS/control) when Fortnite
			// is checked: on Symmetric NAT / restricted ISPs only heavy match ports stay direct.
			if gameMatchesNonFortniteProcess(bypassIDs, o.Name) {
				return false
			}
		}
		return true
	}
	if (game || matchPort) && !r.settings.capturesProcesses() && r.ownerLookup == nil {
		return false
	}
	if !game && !matchPort {
		if r.settings.Discord && dst.Port() >= 50000 && dst.Port() <= 65535 && inPrefixes(dst.Addr(), vpn.DiscordVoicePrefixes) {
			return true
		}
		if r.settings.Telegram && inPrefixes(dst.Addr(), telegramPrefixes) {
			return true
		}
		if svc := r.serviceOf(dst.Addr()); (svc == "discord" || svc == "extra") &&
			(dst.Port() == 443 || (dst.Port() >= 50000 && dst.Port() <= 65535)) {
			return true
		}
	}
	if !r.settings.capturesProcesses() && r.ownerLookup == nil && !r.settings.Discord {
		return false
	}
	o := r.owner(17, src, dst)
	if (game || matchPort || dst.Port() == qos.EchoPort) && strings.HasPrefix(strings.ToLower(o.Name), "fortnite") {
		return false
	}
	return r.settings.selects(o, "")
}

func connectionContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 12*time.Second)
}

const (
	statusCoreExited    = "ядро завершилось, ожидается повторный запуск"
	statusVPNChecking   = "проверяю доступ через VPN…"
	statusVPNOnline     = "доступ через VPN подтверждён"
	statusVPNUnverified = "доступ через VPN не подтверждён"
)

func (c *controller) connectionStatus() string {
	c.mu.Lock()
	t := c.tcp
	ext := c.extExit
	c.mu.Unlock()
	if t == nil || t.connection == nil {
		if ext != nil {
			return "готово к работе"
		}
		return "Подключение выключено."
	}
	r := t.connection
	if r.settings.Protocol == "warp" {
		if st := t.warpStatus(false); st != "" {
			return st
		}
		return "ищет выход…"
	}
	if coreExited(r.transport.Load()) {
		return statusCoreExited
	}
	if r.exitReport.Load() != nil {
		return statusVPNOnline
	}
	if r.probing.Load() {
		return statusVPNChecking
	}
	return statusVPNUnverified
}

func (c *controller) connectionExit() *vpn.ExitReport {
	c.mu.Lock()
	t := c.tcp
	ext := c.extExit
	c.mu.Unlock()
	if ext != nil {
		return ext
	}
	if t == nil || t.connection == nil {
		return nil
	}
	if t.connection.settings.Protocol == "warp" {
		if w := t.warp.Load(); w != nil {
			colo, loc, ip := w.exitParts()
			if colo != "" {
				country := vpn.ColoCountry[colo]
				if country == "" {
					country = loc
				}
				return &vpn.ExitReport{
					Colo:    colo,
					Country: country,
					Address: ip,
					RTT:     time.Duration(w.lastRTT.Load()),
					Jitter:  time.Duration(w.udpJitter.Load()),
					LossPct: int(w.udpLoss.Load()),
				}
			}
		}
		return nil
	}
	if coreExited(t.connection.transport.Load()) {
		return nil
	}
	return t.connection.exitReport.Load()
}

func (c *controller) connectionProbing() bool {
	c.mu.Lock()
	t := c.tcp
	c.mu.Unlock()
	if t == nil || t.connection == nil {
		return false
	}
	if t.connection.settings.Protocol == "warp" {
		if w := t.warp.Load(); w != nil {
			return w.probing.Load()
		}
		return false
	}
	return t.connection.probing.Load()
}

func (c *controller) probeConnectionNow() {
	c.mu.Lock()
	t := c.tcp
	c.mu.Unlock()
	if t == nil || t.connection == nil {
		return
	}
	r := t.connection
	if r.settings.Protocol == "warp" {
		w := t.warp.Load()
		if w == nil || !w.probing.CompareAndSwap(false, true) {
			return
		}
		changes.Add(1)
		go func() {
			defer func() {
				w.probing.Store(false)
				changes.Add(1)
			}()
			ctx, cancel := context.WithTimeout(t.ctx, 6*time.Second)
			defer cancel()
			if med, spread, fails := measureWarpTCPRTTs(ctx, w); med > 0 {
				w.lastRTT.Store(int64(med))
				w.udpJitter.Store(int64(spread))
				w.udpLoss.Store(int64(fails * 100 / 3))
			}
			w.measureUDPQuality(ctx)
			_ = w.exitContext(ctx)
			if colo, _, _ := w.exitParts(); colo != "" {
				logf("WARP проверен: выход %s, Cloudflare %d мс, разброс %d мс, потери %d%%",
					vpn.ExitName(colo), time.Duration(w.lastRTT.Load()).Milliseconds(),
					time.Duration(w.udpJitter.Load()).Milliseconds(), w.udpLoss.Load())
			}
		}()
		return
	}
	r.requestCheck(true)
}

func (c *controller) nativeAWGActive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tcp != nil && c.tcp.connection != nil && c.tcp.connection.native != nil
}

// Only live flows get a startup allowance. Probes keep their own deadlines.
func (r *connectionRouter) flowContext(parent context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	if r != nil && r.settings.Protocol == "warp" && r.tcp != nil && r.tcp.warp.Load() == nil && r.tcp.warpWait.Load() {
		budget += warpHold
	}
	return context.WithTimeout(parent, budget)
}
