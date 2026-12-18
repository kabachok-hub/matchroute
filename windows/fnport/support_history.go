package main

import (
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"strconv"
	"strings"
	"time"
)

// Only retain counters and fixed labels. Never keep raw lines, node IDs or peers.
type supportEvent = support.Event

type supportHistory struct {
	events                  []supportEvent
	registration            matchRegistration
	attempt                 int
	lastRepair              bool
	lastEvidence, lastRoute string
	lastOut, lastIn         int64
	lastPhase               matchPhase
	lastAt, qualityAt       time.Time
	slow                    bool
}

func (h *supportHistory) observe(now time.Time, m matchEvent, health matchHealth, assets contentHealth, reg matchRegistration) {
	if reg.at.After(h.registration.at) && !reg.at.IsZero() {
		h.registration = reg
		h.attempt++
		h.lastOut, h.lastIn = 0, 0
		h.lastEvidence = ""
		h.lastAt = time.Time{}
	}
	if !reg.at.IsZero() && reg.at.Equal(h.registration.at) && reg.info != h.registration.info {
		h.registration.info = reg.info
		h.lastAt = time.Time{}
	}
	if !reg.at.IsZero() && (m.at.IsZero() || m.at.Before(reg.at)) {
		m = matchEvent{at: reg.at, phase: searchingMatch}
	}
	if reg.at.IsZero() {
		h.registration = matchRegistration{}
	}
	h.record(now, m, health, assets)
}

func (h *supportHistory) record(now time.Time, m matchEvent, health matchHealth, assets contentHealth) {
	q := health.quality
	reg := h.registration
	if m.phase == waitingMatch || (m.phase == searchingMatch && h.lastPhase != searchingMatch) {
		h.lastOut, h.lastIn = 0, 0
	}
	if !reg.at.IsZero() && health.observed.Before(reg.at) {
		health.sent, health.received = 0, 0
	}
	if health.sent > 0 {
		h.lastOut, h.lastIn = health.sent, health.received
	}
	if m.phase == failedMatch && health.sent == 0 && !reg.at.IsZero() {
		health.sent, health.received = h.lastOut, h.lastIn
	}
	evidence := ""
	switch {
	case m.phase == silentMatch && health.received > 0:
		evidence = "ответы прекратились"
	case health.received > 0:
		evidence = "обмен в обе стороны"
	case health.sent > 0:
		evidence = "отправка без ответа"
	case m.pendingEntry() || m.phase == failedMatch:
		evidence = "UDP не замечен"
	}

	stage := ""
	if h.lastRepair != m.repair || h.lastEvidence != evidence || h.lastRoute != health.route || len(h.events) == 0 || m.phase != h.lastPhase || !h.lastAt.Equal(m.at) {
		stage = map[matchPhase]string{waitingMatch: "Подключение включено", searchingMatch: "Поиск матча", joinedSession: "Сессия найдена", traveledSession: "Переход в игру", confirmedMatch: "Вход подтверждён", failedMatch: "Ошибка входа", silentMatch: "Нет ответов", previousMatch: "Игра до запуска", returnedMatch: "Возврат в лобби"}[m.phase]
		if m.assetsFailed {
			stage = "Ошибка загрузки при входе"
		}
	}
	if q.hasPing && q.at.After(h.qualityAt) && m.entered() {
		h.qualityAt = q.at
		if stage == "" {
			stage = "Итоги этапа"
		}
	}
	slow := assets.problem(now)
	if stage == "" && slow != h.slow {
		if slow {
			stage = "Задержка загрузки"
		} else if assets.fresh(now) {
			stage = "Загрузка восстановилась"
		}
	}
	h.lastEvidence, h.lastRepair, h.lastRoute = evidence, m.repair, health.route
	h.slow = slow
	h.lastPhase, h.lastAt = m.phase, m.at
	if stage == "" {
		return
	}
	e := supportEvent{When: now, Stage: stage, Route: "неизвестно"}
	if support.KnownFailure(m.failedAt) {
		e.FailedAt = m.failedAt
	}
	e.Evidence, e.Repair = evidence, m.repair
	if !reg.at.IsZero() {
		e.RegionInfo = reg.info
		e.Mode, e.Region, e.Attempt = reg.mode, reg.region, h.attempt
		e.ElapsedSec = min(86400, max(0, int(now.Sub(reg.at).Seconds())))
	}
	switch health.route {
	case relayPath, "напрямую", "WARP", "через ВПН":
		e.Route = health.route
	}
	if code, err := strconv.Atoi(m.code); err == nil && code > 0 && code < 100 {
		e.ErrorCode = code
	}
	e.Out, e.In, e.Stalls = health.sent, health.received, health.stalls
	e.GapMS, e.QueueMS, e.WriteMS, e.Drops = int(health.peakGap.Milliseconds()), int(health.queue.Milliseconds()), int(health.write.Milliseconds()), int(health.drops)
	if m.entered() && q.hasPing && !q.at.Before(m.at) {
		e.RTT, e.Peak = int(q.ping+0.5), int(q.peak+0.5)
		e.HasJitter, e.Jitter = q.hasJitter, int(q.jitter+0.5)
		e.HasLoss, e.LostIn, e.LostOut = q.hasDrops, int(q.inRun), int(q.outRun)
	}
	if assets.fresh(now) {
		e.HasAssets, e.Pending, e.Errors = true, assets.pending, assets.delta
		if e.Pending > 0 {
			e.LoadMS = assets.avg
		}
	}
	if len(h.events) >= 16 {
		h.events = h.events[1:]
	}
	h.events = append(h.events, e)
}

func (c *controller) supportEvents(now time.Time) []supportEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	var events []supportEvent
	for _, e := range c.support.events {
		if age := now.Sub(e.When); age >= 0 && age <= 30*time.Minute {
			e.AgeSec = int(age.Seconds())
			events = append(events, e)
		}
	}
	if c.st == stateOn && !c.health.observed.IsZero() && now.Sub(c.health.observed) < 15*time.Second {
		current := c.support
		current.events = nil
		current.record(now, c.match, c.health, c.content)
		if len(current.events) > 0 {
			sample := current.events[0]
			if n := len(events); n > 0 && events[n-1].Stage == sample.Stage && events[n-1].Route == sample.Route && events[n-1].Attempt == sample.Attempt && events[n-1].Evidence == sample.Evidence && events[n-1].Repair == sample.Repair {
				sample.AgeSec = 0
				events[n-1] = sample
			} else {
				events = append(events, sample)
				if len(events) > 16 {
					events = events[1:]
				}
			}
		}
	}
	return events
}

func formatEvents(events []supportEvent) string {
	var b strings.Builder
	if len(events) == 0 {
		return ""
	}
	b.WriteString("\nСобытия MatchRoute за последние 30 минут. Время указано до создания отчёта.\n")
	for _, e := range events {
		s := e.AgeSec
		fmt.Fprintf(&b, "−%02d:%02d · %s · выбран маршрут — %s", s/60, s%60, e.Stage, e.Route)
		if e.Attempt > 0 {
			fmt.Fprintf(&b, " · попытка %d (+%d с)", e.Attempt, e.ElapsedSec)
			if e.Mode != "" {
				b.WriteString(" · " + e.Mode)
			}
			if e.Region != "" {
				b.WriteString(" · подбор " + e.Region)
			}
		}
		if info := regionSummary(e.RegionInfo); info != "" {
			b.WriteString(" · " + info)
		}
		if e.Evidence != "" {
			b.WriteString(" · " + e.Evidence)
		}
		if e.Repair {
			b.WriteString(" · доступно исправление")
		}
		if e.FailedAt != "" {
			b.WriteString(" · сбой на этапе «" + e.FailedAt + "»")
		}
		if e.ErrorCode > 0 {
			fmt.Fprintf(&b, " · №%d", e.ErrorCode)
		}
		if e.Out > 0 || e.In > 0 {
			fmt.Fprintf(&b, " · UDP исх/вх %d/%d", e.Out, e.In)
		}
		if e.Stalls+e.GapMS > 0 {
			fmt.Fprintf(&b, " · пауз %d, до %d мс", e.Stalls, e.GapMS)
		}
		if e.QueueMS+e.WriteMS+e.Drops > 0 {
			fmt.Fprintf(&b, " · очередь/запись %d/%d мс, сбросов %d", e.QueueMS, e.WriteMS, e.Drops)
		}
		if e.RTT > 0 {
			fmt.Fprintf(&b, " · RTT %d мс, пик %d мс", e.RTT, e.Peak)
		}
		if e.HasJitter {
			fmt.Fprintf(&b, ", разброс %d мс", e.Jitter)
		}
		if e.HasLoss {
			fmt.Fprintf(&b, " · серии потерь вх/исх %d/%d", e.LostIn, e.LostOut)
		}
		if e.HasAssets {
			fmt.Fprintf(&b, " · ресурсы в очереди %d, новых ошибок %d", e.Pending, e.Errors)
			if e.Pending > 0 {
				fmt.Fprintf(&b, ", среднее время %d мс", e.LoadMS)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}
