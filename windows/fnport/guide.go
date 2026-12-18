package main

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"time"
)

// Only explicit Fortnite phase transitions qualify as a return to the lobby.
// Loading lobby packages or mentioning "Lobby" in chat does not qualify.
type gameGuide struct {
	phaseAt, logAt, frontendAt time.Time
	lobby                      bool
}

func (g *gameGuide) read(data []byte, since, now time.Time) {
	const phase = "LogFortPerformance: Display: Creating new Performance Chart for phase: "
	for raw := range bytes.Lines(data) {
		if len(raw) < 28 || len(raw) > 8192 || (!bytes.Contains(raw, []byte(phase)) && !bytes.Contains(raw, []byte("/Game/Maps/Frontend"))) {
			continue
		}
		_, rest, ok := bytes.Cut(raw[26:], []byte("]"))
		target, _, _ := bytes.Cut(bytes.TrimSpace(rest), []byte("?"))
		if ok && (string(target) == "LogNet: Browse: /Game/Maps/Frontend" || string(target) == "LogNet: Browse: /Game/Maps/Frontend.Frontend" || bytes.HasPrefix(rest, []byte("LogWorld: Bringing World /Game/Maps/Frontend.Frontend up for play"))) {
			at := fortniteTime(raw)
			if at.After(g.frontendAt) && !at.Before(since) && !at.After(now.Add(2*time.Second)) {
				g.frontendAt = at
			}
		}
		if !ok || !bytes.HasPrefix(rest, []byte(phase)) {
			continue
		}
		at := fortniteTime(raw)
		if !at.After(g.phaseAt) || at.Before(since) || at.After(now.Add(2*time.Second)) {
			continue
		}
		g.phaseAt = at
		name := string(bytes.TrimSpace(rest[len(phase):]))
		g.lobby = name == "Frontend_AthenaLobby_C"
		if (g.lobby || name == "Frontend_Frontend") && at.After(g.frontendAt) {
			g.frontendAt = at
		}
	}
}
func (g gameGuide) returned(m matchEvent, now time.Time) bool {
	return g.lobby && g.phaseAt.After(m.at) && !g.phaseAt.After(now) && now.Sub(g.logAt) < 45*time.Second && !g.logAt.After(now.Add(2*time.Second))
}
func (g gameGuide) eligible(m matchEvent, now time.Time) bool {
	return m.phase == failedMatch && m.repair && !m.at.IsZero() && now.Sub(m.at) < 2*time.Minute && g.returned(m, now)
}

const retryObservationGap = 2500 * time.Millisecond

// A countdown is valid only while we have consecutive observations.
// Check wall time as well: some monotonic clocks pause during sleep.
func continuousRetryObservation(from, now time.Time) bool {
	elapsed := now.Sub(from)
	wall := now.Round(0).Sub(from.Round(0))
	return !from.IsZero() && elapsed >= 0 && elapsed <= retryObservationGap && wall >= 0 && wall <= retryObservationGap
}

type retryCountdown struct {
	at, last, failure time.Time
}

func (r *retryCountdown) tick(now, failure time.Time, allowed bool) int {
	if !allowed {
		*r = retryCountdown{}
		return -1
	}
	if !failure.Equal(r.failure) || !continuousRetryObservation(r.last, now) {
		*r = retryCountdown{at: now, failure: failure}
	}
	r.last = now
	return max(0, 12-int(now.Sub(r.at)/time.Second))
}

func (e *engine) gameActive(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, f := range e.flows {
		port := key.dst.Port()
		if !f.match && (port < 9000 || port > 9999) {
			continue
		}
		f.mu.Lock()
		recent := now.Sub(f.last) < 12*time.Second || now.Sub(f.lastGameReply) < 12*time.Second
		f.mu.Unlock()
		if recent {
			return true
		}
	}
	return false
}

// Recheck the engine and log right before disconnecting. A new search or
// travel may have begun since the monitor last refreshed.
type retryGuard struct {
	eng    *engine
	failed time.Time
}

func (c *controller) retryCandidate(now time.Time) retryGuard {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.retryCandidateLocked(now)
}

// Called under c.mu. Missing network or log evidence never arms an auto stop.
func (c *controller) retryCandidateLocked(now time.Time) retryGuard {
	if c.st != stateOn || !c.retryArmed || c.eng == nil || c.eng.sessionNetwork == "" || c.networkChanged ||
		c.watchPath == "" || c.watchCursor.previous == nil || c.watchCursor.unavailable || c.watchCursor.incomplete ||
		!c.guide.eligible(c.match, now) {
		return retryGuard{}
	}
	return retryGuard{c.eng, c.match.at}
}

func (c *controller) stopForRetry(expected retryGuard, now time.Time) bool {
	return c.stopForRetryChecked(expected, now, currentNetwork, time.Now)
}

func (c *controller) stopForRetryChecked(expected retryGuard, now time.Time, network func(string) string, clock func() time.Time) bool {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.mu.Lock()
	allowed := expected.eng != nil && expected == c.retryCandidateLocked(now)
	path, cursor, adapter := c.watchPath, c.watchCursor, c.set.Adapter
	c.mu.Unlock()
	if !allowed || network(adapter) != expected.eng.sessionNetwork || !cursor.safeToRetry(path, expected.failed, now) {
		return false
	}
	fresh := clock()
	if !continuousRetryObservation(now, fresh) || expected.eng.gameActive(fresh) {
		return false
	}
	return c.commitRetry(expected, fresh, path, cursor, adapter)
}

// The final controller decision and stateOn -> stateStopping happen under
// one lock. No network lookup, log read, or resource teardown runs in it.
func (c *controller) commitRetry(expected retryGuard, now time.Time, path string, cursor matchLogCursor, adapter string) bool {
	return c.stopIfLocked(func() bool {
		return c.retrySnapshotCurrentLocked(expected, now, path, cursor, adapter)
	})
}

func (c *controller) retrySnapshotCurrentLocked(expected retryGuard, now time.Time, path string, cursor matchLogCursor, adapter string) bool {
	return expected.eng != nil && expected == c.retryCandidateLocked(now) &&
		c.watchPath == path && c.watchCursor.previous == cursor.previous &&
		c.watchCursor.modified.Equal(cursor.modified) && c.watchCursor.size == cursor.size && c.set.Adapter == adapter
}

func (v *view) guideText(now time.Time, on bool, m matchEvent, g gameGuide, title, body string) (string, string) {
	snap, wait := v.check.autoState()
	if snap.Running {
		return "Подбираю подключение", "Дождитесь окончания настройки. MatchRoute включится сам. Пока не начинайте матч."
	}
	if !on {
		if r := snap.Result; r != nil && !r.Success && r.Headline != "" {
			return r.Headline, r.ActionHint
		}
		if v.firstRun && wait > 0 {
			return "Пауза между проверками", fmt.Sprintf("Повторить настройку можно через %d с. Дождитесь, пока кнопка станет доступна.", int(wait.Seconds())+1)
		}
		if v.firstRun {
			return "Шаг 1 из 3 · Настройте подключение", "Нажмите «Настроить и включить» один раз. Дождитесь подсказки, когда открыть Fortnite."
		}
		return title, body
	}
	if m.phase == failedMatch && m.repair {
		guard := v.ctl.retryCandidate(now)
		if guard.eng != nil && guard.failed.Equal(m.at) && !v.retry.at.IsZero() && v.retry.failure.Equal(m.at) {
			return "Повторная настройка", fmt.Sprintf("Через %d с связь временно прервётся. Оставайтесь в лобби. Чтобы отменить повтор, перейдите на другую вкладку.", max(0, 12-int(now.Sub(v.retry.at)/time.Second)))
		}
		if guard.eng == nil {
			hint := "Маршрут оставлен без изменений. После возвращения в лобби можно нажать «Решить проблему»."
			if m.detail != "" {
				hint = m.detail + " " + hint
			}
			return title, hint
		}
	}
	if m.phase == silentMatch || (m.pendingEntry() && m.repair) {
		return title, "Вход не подтверждён. Маршрут не меняется автоматически. Если в игре появилась ошибка, вернитесь в лобби и нажмите «Решить проблему»."
	}
	if m.phase == waitingMatch && !g.logAt.IsZero() && now.Sub(g.logAt) < 45*time.Second {
		if g.lobby {
			return "Шаг 2 из 3 · Лобби открыто", "Нажмите «Играть» в Fortnite. MatchRoute сам проверит вход и ответы сервера."
		}
		return "Шаг 2 из 3 · Fortnite запущен", "Дождитесь лобби и нажмите «Играть». Оставьте MatchRoute включённым."
	}
	if m.phase == waitingMatch && title == "Ждём входа в матч" {
		return "Шаг 2 из 3 · Откройте Fortnite", "Запустите игру через Epic Games и нажмите «Играть». Если вы уже в игре, начните поиск матча."
	}
	if m.phase == returnedMatch {
		return "Матч завершён", "Вход был успешным. Оставьте MatchRoute включённым и начинайте следующий матч, когда будете готовы."
	}
	if m.phase == confirmedMatch {
		return "Шаг 3 из 3 · Вход подтверждён", "Можно играть. Оставьте MatchRoute включённым до конца матча."
	}
	return title, body
}

func (c *controller) cancelRetry() {
	c.mu.Lock()
	c.retryArmed = false
	c.mu.Unlock()
}
func needsInitialSetup(c *controller) bool {
	if c == nil {
		return false
	}
	s := c.settings()
	s.Theme = defaultSettings().Theme
	_, err := os.Stat(settingsPath())
	return os.IsNotExist(err) && reflect.DeepEqual(s, defaultSettings())
}

func (l matchLogCursor) safeToRetry(path string, failed, now time.Time) bool {
	if l.previous == nil {
		return false
	}
	prev := l.previous
	next, _ := l.read(path, failed, now)
	if l.unavailable || l.incomplete || !os.SameFile(prev, l.previous) {
		return false
	}
	if next.at.After(failed) || !l.guide.lobby || !l.guide.phaseAt.After(failed) {
		return false
	}
	stat, err := os.Stat(path)
	return err == nil && os.SameFile(stat, l.previous) && stat.ModTime().Equal(l.modified) && stat.Size() == l.size
}

type guideNotifications struct {
	lastFailure, lastPing time.Time
	running               bool
}

func (n *guideNotifications) update(c *controller, k *checker, now time.Time) (string, string) {
	k.mu.Lock()
	running, result := k.auto.Running, k.auto.Result
	k.mu.Unlock()
	finished := n.running && !running
	n.running = running
	if running {
		return "", ""
	}
	c.mu.Lock()
	on, m, guide, h := c.st == stateOn, c.match, c.guide, c.health
	repeatedHigh := false
	if c.eng != nil {
		repeatedHigh = c.latency[routeKey{c.eng.sessionNetwork, c.activeGameIDLocked()}].high >= 2
	}
	c.mu.Unlock()
	if finished && result != nil {
		if result.Success && on {
			return "MatchRoute готов", "Откройте Fortnite и нажмите «Играть». Приложение можно свернуть."
		}
		if !result.Success {
			return "Нужна проверка", "Откройте «Обзор» в MatchRoute. Там указано, что помешало подключению."
		}
	}
	if !on {
		return "", ""
	}
	if m.phase == failedMatch && m.repair && m.at.After(n.lastFailure) && now.Sub(m.at) < time.Minute {
		n.lastFailure = m.at
		return "Fortnite не удалось войти в матч", "Вернитесь в лобби и откройте «Обзор» в MatchRoute. Пока не запускайте новый матч."
	}
	if repeatedHigh && m.phase == returnedMatch && guide.returned(m, now) && h.quality.hasPing && h.quality.ping >= 90 && h.quality.at.After(n.lastPing) && !h.quality.at.Before(m.at) {
		n.lastPing = h.quality.at
		return "Повышенный пинг в Fortnite", fmt.Sprintf("По итогам этапа %.0f мс. В лобби откройте MatchRoute и нажмите «%s».", h.quality.ping, setupRecheckLabel)
	}
	return "", ""
}

// A real game sample influences the next search on this network only.
// Keep the slow route available if all other candidates fail.
type latencyHistory struct {
	last time.Time
	high int
}

func (c *controller) observePing(key routeKey, q phaseQuality, now time.Time) {
	if key.network == "" || key.node == "" || key.node == "direct" || !q.hasPing || q.at.IsZero() || now.Sub(q.at) > 30*time.Minute {
		return
	}
	if c.latency == nil {
		c.latency = map[routeKey]latencyHistory{}
	}
	for k, entry := range c.latency {
		if now.Sub(entry.last) > 30*time.Minute {
			delete(c.latency, k)
		}
	}
	entry := c.latency[key]
	if !q.at.After(entry.last) {
		return
	}
	entry.last = q.at
	if q.ping >= 90 {
		entry.high = min(entry.high+1, 2)
	} else {
		entry.high = 0
	}
	c.latency[key] = entry
}
func (p repairPlan) slowNode(network string, c profileCheckCandidate) bool {
	return network != "" && p.slow[routeKey{network, routeID(c.conn)}]
}
