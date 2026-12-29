package main

import (
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"time"
)

// Diagnostic snapshot for this launch only. No raw log lines, endpoints,
// account names, custom node labels or credentials.
type matchHealth struct {
	channel                     string
	peers                       peerUDPStats
	quality                     phaseQuality
	matchAt, repeated           time.Time
	peakGap, queue, write       time.Duration
	drops                       uint64
	route                       string
	sent, received              int64
	observed, lastReply, lossAt time.Time
	stalls                      int
}

func matchRouteLabel(s settings) string {
	switch gameRouteID(s) {
	case "direct":
		return "напрямую"
	case "warp":
		return "WARP"
	default:
		return "через ВПН"
	}
}
func (h *matchHealth) sample(s matchSilence, now time.Time) {
	if s.sent > 0 && (!s.since.IsZero() || !s.healthy.IsZero()) {
		h.peakGap = max(h.peakGap, s.timing.peak)
		if s.timing.repeated.After(h.repeated) {
			h.repeated = s.timing.repeated
		}
		h.queue = max(h.queue, s.queue)
		h.write = max(h.write, s.write)
		h.drops = max(h.drops, s.drops)
		h.sent, h.received, h.observed, h.lastReply = s.sent, s.received, now, s.lastReply
	}
	if s.showing && !s.wasShowing {
		h.stalls++
		h.lossAt = now
	}
}
func (c *controller) shortReport() string {
	return c.shortReportAt(time.Now())
}

func (c *controller) shortReportAt(now time.Time) string {
	c.mu.Lock()
	eng := c.eng
	assets := c.content
	reg := c.watchCursor.registration
	fresh := !c.networkChanged && !c.watchCursor.unavailable
	h, m, on := c.health, c.match, c.st == stateOn
	allIPv4 := c.set.Connection.Enabled && c.set.Connection.tunnelsAllIPv4()
	bypassGames := c.set.Connection.Enabled && c.set.Connection.BypassGames
	isWarp := c.set.Connection.Enabled && c.set.Connection.Protocol == "warp"
	warpMTU := c.set.Warp.MTU
	c.mu.Unlock()
	state := "выключен"
	if on {
		state = "включён"
	}
	if on && eng != nil && eng.trial != nil {
		if pick := eng.trial.pick.Load(); pick != nil && pick.route != originalPath {
			h.route = pick.route
		}
	}
	switch h.route {
	case directPath, warpPath, relayPath, originalPath, "через ВПН", "автоподбор":
	default:
		h.route = "неизвестно"
	}
	status := "нет подтверждения"
	switch m.phase {
	case returnedMatch:
		status = "матч завершён, вход подтверждён"
	case confirmedMatch:
		status = "вход подтверждён"
	case silentMatch:
		status = "нет ответов"
	case failedMatch:
		status = "ошибка входа"
		if code := reportErrorCode(m.code); code != "" {
			status += " №" + code
		}
	case searchingMatch, joinedSession, traveledSession:
		status = "подключение"
	case previousMatch:
		status = "вход до запуска"
	}
	report := fmt.Sprintf("MatchRoute %s, %s. Выбран для игры: %s. Матч: %s.", version, state, h.route, status)
	if allIPv4 {
		if bypassGames {
			report += " Режим: весь IPv4 (игры напрямую)."
		} else {
			report += " Режим: весь IPv4."
		}
	}
	if isWarp && warpMTU > 0 {
		report += fmt.Sprintf(" WARP MTU %d.", warpMTU)
	}
	if on && fresh && !reg.at.IsZero() && !m.at.Before(reg.at) && now.Sub(reg.at) <= 30*time.Minute && now.After(reg.at) {
		if region := regionCode(reg.region); region != "" {
			report += " Подбор " + region + "."
		}
		if support.KnownSite(reg.info.Site) {
			report += " Площадка " + reg.info.Site + "."
			if reg.siteMS > 0 {
				report += fmt.Sprintf(" Тест Fortnite до матча %d мс.", reg.siteMS)
			}
		}
	}
	if channel := liveChannel(now, m, h); on && channel != "" {
		report += " Обмен MatchRoute — " + channel + "."
	}
	if !h.observed.IsZero() {
		report += fmt.Sprintf(" UDP исх/вх %d/%d (%s).", h.sent, h.received, reportAge(h.observed, now))
		if !h.lastReply.IsZero() {
			report += " Последний ответ: " + reportAge(h.lastReply, now) + "."
		}
	}
	if h.stalls > 0 {
		report += fmt.Sprintf(" Пауз без ответа: %d, последняя: %s.", h.stalls, reportAge(h.lossAt, now))
	}
	if stats := h.quality.summaryTimes(func(at time.Time) string { return reportAge(at, now) }); stats != "" {
		report += " " + stats
	}
	if h.quality.repeat.After(h.matchAt) {
		report += " Повтор задержек движения."
	}
	if h.peakGap > 0 {
		report += fmt.Sprintf(" Пауза UDP %d мс.", h.peakGap.Milliseconds())
	}
	if h.queue > 0 || h.write > 0 || h.drops > 0 {
		report += fmt.Sprintf(" Очередь/запись до %d/%d мс, сбросов %d.", h.queue.Milliseconds(), h.write.Milliseconds(), h.drops)
	}
	if info := assets.summaryWithPrefix("Ресурсы (" + reportAge(assets.at, now) + ")"); info != "" {
		report += " " + info
	}
	if h.received == 0 && h.peers.Peers > 0 && (h.peers.Matched > 0 || m.entered() || m.phase == returnedMatch) {
		report += fmt.Sprintf(" UDP к адресам матча: адресов %d, потоков %d (в игровых сетях %d, 9k=%d/15k=%d/др=%d), исх/вх %d/%d.",
			h.peers.Peers, h.peers.Matched, h.peers.InRoutes, h.peers.Port9k, h.peers.Port15k, h.peers.PortOther, h.peers.Out, h.peers.In)
	}
	if on && eng != nil && eng.trial != nil {
		sent, received := eng.trial.sent.Load(), eng.trial.received.Load()
		if sent != 0 || received != 0 {
			report += fmt.Sprintf(" MASQUE за запуск, исх/вх %d/%d.", sent, received)
		} else if h.route == relayPath {
			report += " Игровые пакеты через MASQUE не зафиксированы (исх/вх 0/0)."
		}
		if eng.trial.manualSkip.Load() {
			report += " MASQUE пропущен вручную."
		}
		if sk := eng.trial.skippedNon9k.Load(); sk > 0 {
			report += fmt.Sprintf(" Потоков игры вне 9000-9999: %d.", sk)
		}
	}
	return report
}
