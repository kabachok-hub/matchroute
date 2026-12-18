package main

import (
	"fmt"
	"time"
)

// Diagnostic snapshot for this launch only. No raw log lines, endpoints,
// account names, custom node labels or credentials.
type matchHealth struct {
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
	c.mu.Lock()
	eng := c.eng
	assets := c.content
	h, m, on := c.health, c.match, c.st == stateOn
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
	if h.route == "" {
		h.route = "нет замера"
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
		if m.code != "" {
			status += " №" + m.code
		}
	case searchingMatch, joinedSession, traveledSession:
		status = "подключение"
	case previousMatch:
		status = "вход до запуска"
	}
	report := fmt.Sprintf("MatchRoute %s, %s. Игра: %s. Матч: %s.", version, state, h.route, status)
	if !h.observed.IsZero() {
		report += fmt.Sprintf(" В %s UDP исх/вх %d/%d.", h.observed.Format("15:04:05"), h.sent, h.received)
		if !h.lastReply.IsZero() {
			report += " Ответ в " + h.lastReply.Format("15:04:05") + "."
		}
	}
	if h.stalls > 0 {
		report += fmt.Sprintf(" Пауз без ответа: %d, последняя в %s.", h.stalls, h.lossAt.Format("15:04:05"))
	}
	if stats := h.quality.summary(); stats != "" {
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
	if info := assets.summary(); info != "" {
		report += " " + info
	}
	if on && eng != nil && eng.trial != nil {
		report += " " + eng.trial.status()
	}
	return report
}
