package main

import (
	"context"
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"net"
	"net/netip"
	"path/filepath"
	"time"
)

type gamePick struct {
	diagnostics           *support.Selection
	route, backup, detail string
}

const (
	originalPath = "сохранённый маршрут"
	directPath   = "напрямую"
	warpPath     = "WARP"
	relayPath    = "MASQUE"
)

func qualityCost(r tunnelUDPReport) int {
	if !r.OK || r.Cutoff > 0 || r.Sent < 2*qos.Pkts || r.MedianRTT <= 0 || r.LossPct > 5 {
		return 10000
	}
	return int(r.MedianRTT.Milliseconds()+r.Jitter.Milliseconds()) + 8*r.LossPct
}
func pickBase(d, w tunnelUDPReport) (string, int) {
	a, b := qualityCost(d), qualityCost(w)
	if b < 10000 && b+5 < a {
		return warpPath, b
	}
	if a < 10000 {
		return directPath, a
	}
	if b < 10000 {
		return warpPath, b
	}
	return originalPath, 10000
}
func chooseGame(d, w, m tunnelUDPReport) gamePick {
	return chooseGameFor(d, w, m, true)
}

func chooseGameFor(d, w, m tunnelUDPReport, allowDirect bool) gamePick {
	var route string
	var cost int
	if allowDirect {
		route, cost = pickBase(d, w)
	} else {
		cost = qualityCost(w)
		route = originalPath
		if cost < 10000 {
			route = warpPath
		}
	}
	pick := gamePick{route: route, backup: route}
	if cost >= 85 && qualityCost(m)+12 < cost {
		pick.route = relayPath
	}
	return pick
}

type gameDial func(context.Context, netip.AddrPort) (net.Conn, error)

func measureGame(ctx context.Context, dial gameDial) tunnelUDPReport {
	targets := make([]netip.Addr, 0, 2)
	for _, ip := range beaconFallback[:2] {
		targets = append(targets, netip.MustParseAddr(ip))
	}
	return measureGameTargets(ctx, dial, targets)
}

func measureGameTargets(ctx context.Context, dial gameDial, targets []netip.Addr) tunnelUDPReport {
	var sum tunnelUDPReport
	for _, addr := range targets {
		if ctx.Err() != nil {
			sum.OK = false
			return sum
		}
		c, err := dial(ctx, netip.AddrPortFrom(addr, qos.EchoPort))
		if err != nil {
			sum.OK = false
			return sum
		}
		r := probeUDPConn(ctx, c)
		c.Close()
		sum = mergeSeries(sum, r)
		if ctx.Err() != nil || !r.OK {
			sum.OK = false
			return sum
		}
	}
	return sum
}
func gameMetric(v tunnelUDPReport) string {
	if v.Sent == 0 {
		return "нет замера"
	}
	return fmt.Sprintf("%d/%d, %d мс, разброс %d мс", v.Got, v.Sent, v.MedianRTT.Milliseconds(), v.Jitter.Milliseconds())
}
func (e *engine) selectGame(parent context.Context, s settings, region string) {
	g := e.trial
	defer close(g.done)
	ctx, cancel := context.WithTimeout(parent, 33*time.Second)
	defer cancel()
	isNonEU := region != "" && region != "EU" && region != "AUTO"
	targets := resolveRegionBeacons(ctx, region)
	var d, w, m tunnelUDPReport
	allowDirect := gameRouteID(s) == "direct"
	// Always measure direct (via physical interface) when not excluded so full-IPv4
	// profiles still record whether direct is markedly faster, without auto-forcing it.
	if !g.excluded["direct"] && len(targets) > 0 {
		if allowDirect {
			d = measureGameTargets(ctx, wnet.DialUDP, targets)
		} else {
			dc, dend := context.WithTimeout(ctx, 8*time.Second)
			d = measureGameTargets(dc, wnet.DialUDP, targets)
			dend()
		}
	}
	if !g.excluded["warp"] && !s.Connection.Enabled && s.Warp.ready() && len(targets) > 0 && qualityCost(d) >= 85 && g.pick.Load() == nil {
		life, stop := context.WithCancel(parent)
		timer := time.AfterFunc(13*time.Second, stop)
		r, _, cleanup, why := openCandidateRouter(life, s, "", connectionSettings{Enabled: true, Protocol: "warp"}, 2)
		if timer.Stop() && why == "" && life.Err() == nil {
			g.standalone = r
			g.release = func() { cleanup(); stop() }
			w = measureGameTargets(ctx, func(c context.Context, dst netip.AddrPort) (net.Conn, error) { return r.dial(c, dst, true) }, targets)
		} else {
			cleanup()
			stop()
		}
	} else if !g.excluded["warp"] && s.Connection.Enabled && s.Connection.Protocol == "warp" && s.Warp.ready() && len(targets) > 0 && e.connection.game == nil {
		wc, end := context.WithTimeout(ctx, 16*time.Second)
		w = measureGameTargets(wc, func(c context.Context, dst netip.AddrPort) (net.Conn, error) { return e.connection.dial(c, dst, true) }, targets)
		end()
	}
	cost := qualityCost(w)
	if allowDirect {
		_, cost = pickBase(d, w)
	}
	relay := "не требовался"
	reason := "проверка не понадобилась"
	if isNonEU {
		reason = "сервер не в Европе (" + region + ")"
	} else if g.excluded["masque"] {
		// Keep support.Selection.Relay within the v0.10.2 reportserver allowlist.
		relay = "исключён после ошибки"
		if g.manualExcluded["masque"] {
			g.manualSkip.Store(true)
			reason = "пропущен вручную"
		} else {
			reason = "пропущен после ошибки"
		}
	} else if cost >= 85 && ctx.Err() == nil && g.pick.Load() == nil {
		// Isolate probe counters from the actual game.
		if relayTrust != "" && g.device(ctx, filepath.Join(filepath.Dir(warpStatePath()), "masque-device.bin")) != nil {
			relay = "нет доступа"
			reason = "не удалось получить доступ, сохранён резерв"
		} else {
			probe := &gameTrial{conf: g.conf, endpoint: g.endpoint}
			m = measureGameTargets(ctx, probe.dial, targets)
			relay = "проверен"
			reason = gameMetric(m)
			if m.Sent == 0 {
				relay = "нет ответа"
				reason = "занят или недоступен"
			}
		}
	}
	p := chooseGameFor(d, w, m, allowDirect)
	if ctx.Err() != nil && !isNonEU && cost >= 85 && !g.excluded["masque"] {
		relay = "проверка прервана"
	}
	p.diagnostics = &support.Selection{Direct: probeStats(d), Warp: probeStats(w), Masque: probeStats(m), Relay: relay}
	p.detail = fmt.Sprintf("Напрямую %s · WARP %s · MASQUE %s", gameMetric(d), gameMetric(w), reason)
	if g.release != nil && (p.backup != warpPath || g.pick.Load() != nil) {
		g.release()
		g.release = nil
		g.standalone = nil
	}
	if parent.Err() == nil && g.pick.CompareAndSwap(nil, &p) {
		logf("Подбор игры: %s. Выбран вариант — %s", p.detail, p.route)
		changes.Add(1)
	}
}
func (g *gameTrial) routeForFlow() string {
	// Never change a match already in progress, even if a probe finishes late.
	if g.pick.Load() == nil {
		g.pick.CompareAndSwap(nil, &gamePick{route: originalPath, backup: originalPath, detail: "Игра началась до завершения проверки."})
	}
	return g.pick.Load().route
}

func (g *gameTrial) nonEUBackup() string {
	p := g.pick.Load()
	if p == nil {
		return originalPath
	}
	if p.backup == warpPath || p.backup == directPath {
		return p.backup
	}
	return originalPath
}

func (g *gameTrial) usesStandalone(dst netip.AddrPort) bool {
	if g.standalone == nil {
		return false
	}
	route := g.routeForFlow()
	if route == warpPath {
		return true
	}
	return route == relayPath && geo.CloudOf(dst.Addr()).IsNonEurope() && g.nonEUBackup() == warpPath
}
func (g *gameTrial) status() string {
	p := g.pick.Load()
	if p == nil {
		return "Сравниваю маршруты до Epic. Дождитесь результата перед входом в матч."
	}
	if p.route == relayPath {
		return g.summary() + " " + p.detail
	}
	return "Для матча выбран вариант — " + p.route + ". " + p.detail
}

func allowAutoGame(s settings) bool {
	return !s.Connection.Enabled || (s.Connection.Protocol == "warp" && s.Connection.GameNode == "")
}
