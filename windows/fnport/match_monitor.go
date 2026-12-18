package main

import (
	"bytes"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
)

type matchPhase uint8

const (
	waitingMatch matchPhase = iota
	searchingMatch
	joinedSession
	traveledSession
	failedMatch
	confirmedMatch
	silentMatch
	previousMatch
	returnedMatch
)

type matchEvent struct {
	failedAt     string
	at           time.Time
	phase        matchPhase
	code         string
	detail       string
	repair       bool
	assetsFailed bool
	peers        []netip.AddrPort
}

// Only accept explicit matchmaking UI labels. HTTP status codes, internal
// service suffixes and arbitrary numbers in log lines are not UI error codes.
var matchCode = regexp.MustCompile(`(?i)(?:\bmatchmaking\s*error|ошибка\s+подбора\s+игроков|ошибка\s+поиска\s+матча|ошибка\s+подключения\s+к\s+серверу|server\s+connection\s+error)\s*[:(]?\s*[#№]\s*([1-9][0-9]?)(?:\)|\s|:|$)`)

func latestMatchEvent(data []byte, since, now time.Time) matchEvent {
	var event matchEvent
	var codeAt time.Time
	var code string
	for raw := range bytes.Lines(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))) {
		if len(raw) < 28 || raw[0] != '[' || len(raw) > 8192 {
			continue
		}
		_, rest, ok := bytes.Cut(raw[26:], []byte("]"))
		if !ok {
			continue
		}
		category, body, _ := bytes.Cut(rest, []byte(":"))
		switch string(category) {
		case "LogMatchmaking", "MatchmakingLog", "LogMatchmakingServiceClient", "LogFortMatchmaking", "LogFortUI", "LogOnlineSession":
		default:
			continue
		}
		at := fortniteTime(raw)
		if at.IsZero() || at.Before(since) || at.After(now.Add(2*time.Second)) {
			continue
		}
		if string(category) == "LogMatchmaking" && bytes.Contains(body, []byte("][client_match_assigned]")) {
			event = matchEvent{at: at, phase: joinedSession}
			codeAt, code = time.Time{}, ""
		}
		if bytes.Contains(body, []byte("Matchmaking Begin")) || bytes.Contains(body, []byte("StartMatchmaking")) {
			event = matchEvent{at: at, phase: searchingMatch}
			codeAt, code = time.Time{}, ""
		}
		if m := matchCode.FindSubmatch(body); m != nil {
			codeAt, code = at, string(m[1])
			detail := "Fortnite не удалось подобрать матч."
			if code == "5" {
				detail = "Fortnite не удалось связаться с сервером матча."
			}
			event = matchEvent{at: at, phase: failedMatch, code: code, detail: detail, repair: true}
		}
	}
	for _, a := range parseFortniteAttempts(data, now) {
		if a.at.Before(since) || a.at.After(now.Add(2*time.Second)) {
			continue
		}
		near := !codeAt.IsZero() && a.at.Sub(codeAt).Abs() <= 5*time.Second
		if a.at.Before(event.at) && !(near && event.phase == failedMatch && a.failed != "") {
			continue
		}
		next := matchEvent{at: a.at, peers: a.peers}
		switch {
		case a.failed != "":
			next.phase = failedMatch
			next.failedAt = a.failed
			next.detail = a.description()
			next.assetsFailed = a.failed == "загрузка контента"
			if near {
				next.code = code
			}
			switch a.failed {
			case "подбор игроков", "поиск сессии", "подключение к сессии", "переход в игру", "запрос места", "ожидание игровой сессии", "поиск игровой сессии", "проверка качества связи", "ожидание запуска сервера", "загрузка контента":
				next.repair = true
			}
		case a.completed && a.joinOK && a.travelOK && a.postTravel:
			// Fortnite completed both travel and the post-travel barrier.
			// Full IPv4 tunnels can carry this session without a tagged UDP flow.
			next.phase = confirmedMatch
		case a.travelOK:
			next.phase = traveledSession
		case a.joinOK:
			next.phase = joinedSession
		default:
			continue
		}
		event = next
	}
	return event
}

func (m matchEvent) entered() bool { return m.phase == confirmedMatch || m.phase == returnedMatch }
func (m matchEvent) pendingEntry() bool {
	return m.phase == joinedSession || m.phase == traveledSession
}

// A delayed load is not proof of failure. Only offer a manual retry.
func (e *engine) entryHelp(m matchEvent, now time.Time) matchEvent {
	if m.pendingEntry() && !m.at.IsZero() && now.Sub(m.at) >= 40*time.Second && !e.gameActive(now) {
		m.repair = true
	}
	return m
}
func (m matchEvent) canRetry() bool { return m.repair || m.entered() }

// A return to the frontend ends live diagnostics, even if the socket remains open.
// Keep the original entry time and quality snapshot for the support report.
func (g gameGuide) afterExit(m matchEvent) matchEvent {
	if m.phase == confirmedMatch && g.frontendAt.After(m.at) {
		return matchEvent{phase: returnedMatch, at: m.at}
	}
	return m
}

func (m matchEvent) description() string {
	switch m.phase {
	case returnedMatch:
		return "Матч завершён. Можно начать следующий."
	case previousMatch:
		return "Последний вход был до включения MatchRoute. Текущий маршрут пока не проверен."
	case silentMatch:
		return "Игровые пакеты уходят без ответа. Если вход завис, вернитесь в лобби и проверьте другой маршрут."
	case searchingMatch:
		return "Fortnite подбирает матч…"
	case joinedSession:
		return "Сессия найдена. Ждём перехода в игру."
	case traveledSession:
		return "Fortnite завершил переход. Ждём ответа игрового сервера."
	case confirmedMatch:
		return "Fortnite подтвердил подключение к сессии и переход в игру."
	case failedMatch:
		label := "Не удалось войти в матч."
		if m.code != "" {
			label = fmt.Sprintf("Ошибка подбора №%s.", m.code)
		}
		if m.repair {
			return label + " " + m.detail + " В лобби можно проверить другой маршрут."
		}
		return label + " " + m.detail + " Проверьте сообщение в Fortnite."
	}
	return "Попробуйте зайти в матч Fortnite."
}

// A successful travel summary plus a live, bidirectional match flow is
// stronger evidence than a completed reservation, voice traffic or DNS.
func (e *engine) confirmsTravel(m matchEvent, now time.Time) bool {
	if m.phase != traveledSession || now.Sub(m.at) > 2*time.Minute {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, f := range e.flows {
		if !f.match || f.totalIn.Load() < qos.PassMin || f.totalOut.Load() == 0 {
			continue
		}
		if len(m.peers) > 0 {
			found := false
			for _, p := range m.peers {
				if p == key.dst {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		f.mu.Lock()
		last := f.lastGameReply
		f.mu.Unlock()
		if !last.Before(m.at) && now.Sub(last) <= 5*time.Second {
			return true
		}
	}
	return false
}

type matchLogCursor struct {
	registration matchRegistration
	regions      regionLog
	unavailable  bool
	incomplete   bool
	guide        gameGuide
	content      contentHealth
	quality      phaseQuality
	size         int64
	modified     time.Time
	previous     os.FileInfo
}

func (l *matchLogCursor) read(path string, since, now time.Time) (matchEvent, bool) {
	l.unavailable = true
	stat, err := os.Stat(path)
	if err != nil || !stat.Mode().IsRegular() {
		return matchEvent{}, false
	}
	same := l.previous != nil && os.SameFile(stat, l.previous)
	if same && l.size == stat.Size() && l.modified.Equal(stat.ModTime()) {
		l.unavailable = false
		return matchEvent{}, false
	}
	reset := l.previous != nil && (!same || stat.Size() < l.size)
	f, err := openFortniteLog(path)
	if err != nil {
		return matchEvent{}, false
	}
	defer f.Close()
	// A single map load can write more than 500 KiB between polls.
	length := min(stat.Size(), int64(fortniteLogLimit))
	if same && !reset && stat.Size() > l.size {
		length = min(length, stat.Size()-l.size+(256<<10))
	}
	data := make([]byte, length)
	if len(data) > 0 {
		if _, err = f.ReadAt(data, stat.Size()-int64(len(data))); err != nil {
			return matchEvent{}, false
		}
	}
	l.unavailable = false
	l.incomplete = len(data) == 0 || data[len(data)-1] != '\n'
	first := l.previous == nil
	l.size, l.modified, l.previous = stat.Size(), stat.ModTime(), stat
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		data = data[:i+1]
	} else {
		data = nil
	}
	cutoff := since
	if first {
		cutoff = since.Add(-15 * time.Minute)
	}
	event := latestMatchEvent(data, cutoff, now)
	if reset {
		l.registration = matchRegistration{}
		l.regions = regionLog{}
		l.quality = phaseQuality{}
		l.content = contentHealth{}
		l.guide = gameGuide{}
	}
	// A player can enable MatchRoute in the lobby after the initial QoS
	// results have scrolled out of the usual log tail. Only recover region
	// hints from the older prefix. Never revive an old matchmaking attempt.
	if first && stat.Size() > length && !stat.ModTime().Before(cutoff) {
		end := stat.Size() - length
		prefix := make([]byte, min(end, int64(12<<20)))
		if _, err := f.ReadAt(prefix, end-int64(len(prefix))); err == nil {
			if n := bytes.LastIndexByte(prefix, '\n'); n >= 0 {
				l.regions.read(prefix[:n+1], &l.registration, cutoff, now)
			}
		}
	}
	l.registration.read(data, since, now)
	l.regions.read(data, &l.registration, cutoff, now)
	l.guide.read(data, since, now)
	if !first || l.modified.After(since) {
		l.guide.logAt = now
	}
	l.quality.read(data, since, now)
	l.content.read(data, since, now)
	if event.at.Before(since) {
		if event.phase == confirmedMatch {
			event = matchEvent{at: event.at, phase: previousMatch}
		} else {
			event = matchEvent{}
		}
	}
	return event, reset || event.phase != waitingMatch
}

func (c *controller) watchMatch(e *engine, started time.Time, stop <-chan struct{}) {
	root := os.Getenv("LOCALAPPDATA")
	if root == "" {
		return
	}
	path := filepath.Join(root, "FortniteGame", "Saved", "Logs", "FortniteGame.log")
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	var cursor matchLogCursor
	var current matchEvent
	var silence matchSilence
	var savedAt time.Time
	for {
		select {
		case <-stop:
			return
		case now := <-tick.C:
			changed := false
			if next, ok := cursor.read(path, started, now); ok {
				if current.phase == confirmedMatch && next.at.Equal(current.at) && (next.phase == joinedSession || next.phase == traveledSession) {
					next = current
				}
				if !next.at.Equal(current.at) || next.phase != current.phase || next.code != current.code || next.detail != current.detail {
					if !next.at.Equal(current.at) {
						silence = matchSilence{}
					}
					current = next
					changed = true
				}
			}
			if current.phase != waitingMatch && current.phase != confirmedMatch && now.Sub(current.at) > 15*time.Minute {
				current = matchEvent{}
				started = now
				changed = true
			}
			if e.confirmsTravel(current, now) {
				current.phase = confirmedMatch
				changed = true
			}
			display := cursor.guide.afterExit(current)
			if display.phase == returnedMatch {
				silence = matchSilence{}
			} else {
				display = silence.observe(e, current, now)
			}
			display = e.entryHelp(display, now)
			if silence.showing != silence.wasShowing {
				changed = true
			}

			c.mu.Lock()
			if c.eng != e || c.st != stateOn {
				c.mu.Unlock()
				return
			}
			if display.repair != c.match.repair {
				changed = true
			}
			finished := display.phase == returnedMatch && c.match.phase != returnedMatch && savedAt.Equal(display.at) && !c.networkChanged
			if display.phase == returnedMatch && c.match.phase != returnedMatch {
				changed = true
			}
			if (current.phase == confirmedMatch || current.phase == joinedSession || current.phase == searchingMatch || current.phase == failedMatch) && !c.health.matchAt.Equal(current.at) {
				c.health = matchHealth{route: c.health.route, matchAt: current.at}
			}
			if current.phase == confirmedMatch {
				q := cursor.quality
				if q.at.Before(current.at) {
					q = phaseQuality{lastWarning: q.lastWarning, repeat: q.repeat}
				}
				if q != c.health.quality {
					c.health.quality = q
					c.observePing(routeKey{e.sessionNetwork, c.activeGameIDLocked()}, q, now)
					changed = true
				}
			}
			if e.trial != nil {
				if pick := e.trial.pick.Load(); pick != nil {
					c.health.route = pick.route
					if pick.route == originalPath {
						c.health.route = matchRouteLabel(c.set)
					}
				}
			}
			c.health.sample(silence, now)
			if display.phase == confirmedMatch {
				display.detail = c.health.problem(display.at, now)
				if display.detail != "" {
					silence.unstable = true
				}
				if display.detail != c.match.detail {
					changed = true
				}
			}
			save := c.activeGameIDLocked() == e.sessionNode && !c.networkChanged && display.phase == confirmedMatch && !savedAt.Equal(display.at) && silence.stable(now)
			if save {
				savedAt = display.at
			}
			if c.watchCursor.regions != cursor.regions || c.watchCursor.registration != cursor.registration || c.watchCursor.unavailable != cursor.unavailable || c.guide.phaseAt != cursor.guide.phaseAt || c.guide.logAt.IsZero() != cursor.guide.logAt.IsZero() {
				changes.Add(1)
			}
			c.guide, c.watchPath, c.watchCursor = cursor.guide, path, cursor
			if c.content != cursor.content {
				c.content = cursor.content
				if c.tcp != nil && c.set.Connection.Enabled && c.set.Connection.Epic && !c.set.Connection.EpicAlways && !c.set.Connection.AllIPv4 {
					if c.content.problem(now) {
						c.tcp.assetUntil.Store(c.content.at.Add(150 * time.Second).Unix())
					} else if c.content.at.IsZero() {
						c.tcp.assetUntil.Store(0)
					}
				}
				changes.Add(1)
			}
			c.support.observe(now, display, c.health, c.content, cursor.registration)
			if !changed && !save {
				c.mu.Unlock()
				continue
			}
			c.match = display
			node := c.activeGameIDLocked()
			if !c.networkChanged && !display.pendingEntry() && display.repair && !display.repairAssets(c.set) {
				c.failedRoutes = noteFailed(c.failedRoutes, e.sessionNetwork, node, now)
			}
			if save {
				delete(c.failedRoutes, routeKey{e.sessionNetwork, node})
			}
			finalHealth := c.health
			c.mu.Unlock()
			if finished {
				c.applyMu.Lock()
				recordQuality(e, display.at, finalHealth)
				c.applyMu.Unlock()
			}
			if changed {
				c.recordIncident(e, display)
			}
			changes.Add(1)
			if save {
				if err := c.saveConfirmed(e); err != nil {
					logf("Не удалось сохранить рабочий профиль матча")
				}
			}
		}
	}
}

func gameRouteID(s settings) string {
	if !s.Connection.tunnelsAllIPv4() || (s.Connection.BypassGames && hasGameID(effectiveBypassGameIDs(s.Connection), "fortnite")) {
		return "direct"
	}
	if !s.Connection.BypassGames && s.Connection.GameNode != "" {
		return s.Connection.GameNode
	}
	return routeID(s.Connection)
}

type routeKey struct{ network, node string }

func noteFailed(m map[routeKey]time.Time, network, node string, now time.Time) map[routeKey]time.Time {
	if m == nil {
		m = make(map[routeKey]time.Time)
	}
	for key, until := range m {
		if !now.Before(until) {
			delete(m, key)
		}
	}
	if node != "" {
		m[routeKey{network, node}] = now.Add(15 * time.Minute)
	}
	return m
}
func (c *controller) matchState() matchEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st != stateOn {
		return matchEvent{}
	}
	return c.match
}
func recordQuality(e *engine, at time.Time, h matchHealth) {
	if e.sessionNode == "direct" {
		return
	}
	r := matchRecord{Network: e.sessionNetwork, Node: e.sessionNode, Session: at, When: time.Now(), Replies: e.matchReplies.Load(), Stalls: h.stalls}
	if h.quality.hasPing && !h.quality.at.Before(at) {
		r.Ping = int(h.quality.ping + 0.5)
	}
	if err := saveMatch(matchFile(), r); err != nil {
		logf("Не удалось обновить историю игровых подключений")
	}
}
func (c *controller) saveConfirmed(e *engine) error {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.mu.Lock()
	if c.eng != e || c.st != stateOn || c.networkChanged || c.match.phase != confirmedMatch || c.activeGameIDLocked() != e.sessionNode {
		c.mu.Unlock()
		return nil
	}
	s := c.set
	at, h := c.match.at, c.health
	c.mu.Unlock()
	recordQuality(e, at, h)
	p, err := completeProfile(s)
	if err != nil {
		return err
	}
	p.SavedAt = time.Now()
	p.Network = e.sessionNetwork
	p.Name = "Последний успешный матч"
	s.LastMatch = &p
	return c.applyLocked(s)
}

type repairKey struct{}

func (m matchEvent) repairAssets(s settings) bool {
	return m.assetsFailed && !s.Connection.tunnelsAllIPv4() && !(s.Connection.Enabled && s.Connection.Epic && s.Connection.EpicAlways)
}

type repairPlan struct {
	slow   map[routeKey]bool
	assets bool
	failed map[string]bool
	prior  *checkResult
	recent map[routeKey]time.Time
}

func (c *controller) activeGameIDLocked() string {
	if c.eng != nil && c.eng.trial != nil {
		if p := c.eng.trial.pick.Load(); p != nil {
			switch p.route {
			case directPath:
				return "direct"
			case warpPath:
				return "warp"
			case relayPath:
				return "masque"
			}
		}
	}
	if c.eng != nil && c.eng.sessionNode != "" {
		return c.eng.sessionNode
	}
	return gameRouteID(c.set)
}
func (c *controller) repairPlan(now time.Time) repairPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	var plan repairPlan
	if c.networkChanged {
		return plan
	}
	for key, h := range c.latency {
		if h.high >= 2 && now.Sub(h.last) < 30*time.Minute {
			if plan.slow == nil {
				plan.slow = map[routeKey]bool{}
			}
			plan.slow[key] = true
		}
	}
	if c.st != stateOn || c.eng == nil {
		for key, until := range c.failedRoutes {
			if key.network != "" && now.Before(until) {
				if plan.recent == nil {
					plan.recent = make(map[routeKey]time.Time)
				}
				plan.recent[key] = until
			}
		}
		return plan
	}
	plan.failed = map[string]bool{}
	if c.match.repairAssets(c.set) {
		plan.assets = true
	} else if c.match.repair {
		plan.failed[c.activeGameIDLocked()] = true
	}
	for key, until := range c.failedRoutes {
		if key.network == c.eng.sessionNetwork && now.Before(until) {
			plan.failed[key.node] = true
		}
	}
	return plan
}
func (p repairPlan) candidates(list []profileCheckCandidate) []profileCheckCandidate {
	if len(p.failed) == 0 {
		return list
	}
	var out []profileCheckCandidate
	for _, candidate := range list {
		if id := routeID(candidate.conn); id != "" && !p.failed[id] {
			out = append(out, candidate)
		}
	}
	return out
}

// A silent flow is a reason to offer a retry, never proof of a matchmaking error.
type matchSilence struct {
	timing                    streamTiming
	queue, write              time.Duration
	drops                     uint64
	since, healthy, lastReply time.Time
	key                       flowKey
	sent, received, baseline  int64
	showing, wasShowing       bool
	warningAt                 time.Time
	unstable                  bool
}

func (s *matchSilence) stable(now time.Time) bool {
	return !s.unstable && !s.healthy.IsZero() && now.Sub(s.healthy) >= 45*time.Second && now.Sub(s.lastReply) < 4*time.Second
}

// Use the busiest recent match stream, never the control channel.
// A server named by Fortnite may be outside the configured game ranges.
func matchStream(k flowKey, f *uflow, event matchEvent) bool {
	port := k.dst.Port()
	if port >= 15000 && port <= 15999 {
		return false
	}
	return f.match || (port >= 9000 && port <= 9999 && slices.Contains(event.peers, k.dst))
}
func (s *matchSilence) observe(e *engine, event matchEvent, now time.Time) matchEvent {
	s.wasShowing = s.showing
	if event.phase == failedMatch {
		*s = matchSilence{}
		return event
	}
	var key flowKey
	var sent, received int64
	var reply time.Time
	e.mu.Lock()
	for k, f := range e.flows {
		if !matchStream(k, f, event) {
			continue
		}
		f.mu.Lock()
		last, r, timing := f.last, f.lastGameReply, f.timing
		f.mu.Unlock()
		n := f.totalOut.Load()
		if now.Sub(last) < 4*time.Second && n > sent {
			sent, key, received, reply = n, k, f.totalIn.Load(), r
			s.timing = timing
			s.queue = time.Duration(f.localQueue.Load())
			s.write = time.Duration(f.localWrite.Load())
			s.drops = f.localDrops.Load()
		}
	}
	e.mu.Unlock()
	if sent == 0 {
		s.healthy = time.Time{}
		s.since = time.Time{}
	} else {
		if key != s.key || sent < s.sent || received < s.received {
			s.healthy, s.since = time.Time{}, time.Time{}
		}
		s.key, s.sent, s.received, s.lastReply = key, sent, received, reply
		if !reply.IsZero() && now.Sub(reply) < 4*time.Second {
			s.since = time.Time{}
			if s.healthy.IsZero() {
				s.healthy = now
			}
			s.showing = false
			return event
		}
		s.healthy = time.Time{}
		if s.since.IsZero() {
			s.since, s.baseline = now, sent
			if !reply.IsZero() && now.Sub(reply) < 8*time.Second {
				s.since = reply
			}
		}
		if !s.showing && now.Sub(s.since) >= 8*time.Second && sent-s.baseline >= 25 {
			s.showing, s.unstable, s.warningAt = true, true, now
		}
	}
	// Keep the repair action available after returning to the lobby.
	if s.showing && (sent > 0 || now.Sub(s.warningAt) < 15*time.Minute) {
		return matchEvent{phase: silentMatch, repair: true, at: s.warningAt, peers: event.peers}
	}
	s.showing = false
	return event
}
