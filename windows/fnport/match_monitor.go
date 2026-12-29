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
var matchCode = regexp.MustCompile(`(?i)(?:\bmatchmaking\s*error|ошибка\s+подбора\s+игроков|ошибка\s+поиска\s+матча|ошибка\s+подключения\s+к\s+серверу|server\s+connection\s+error)\s*[:(]?\s*(?:[#№]\s*|code\s*[:=]?\s*|код\s*[:=]?\s*)?([1-9][0-9]?)(?:\)|\s|:|$)`)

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
		near := !codeAt.IsZero() && a.at.Sub(codeAt).Abs() <= 15*time.Second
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
		return "Игровые пакеты уходят без ответа. Если вход завис, вернитесь в лобби и подберите маршрут заново."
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
			return label + " " + m.detail + " В лобби можно подобрать маршрут заново."
		}
		return label + " " + m.detail + " Проверьте сообщение в Fortnite."
	}
	return "Попробуйте зайти в матч Fortnite."
}

// A successful travel summary plus a live, bidirectional match flow is
// stronger evidence than a completed reservation, voice traffic or DNS.
func (e *engine) confirmsTravel(m matchEvent, now time.Time) bool {
	if m.phase != traveledSession || m.at.IsZero() || m.at.After(now) || now.Sub(m.at) > 2*time.Minute || len(m.peers) == 0 {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, f := range e.flows {
		if !matchStream(key, f, m) || f.totalIn.Load() < qos.PassMin || f.totalOut.Load() == 0 {
			continue
		}
		f.mu.Lock()
		last := f.lastGameReply
		f.mu.Unlock()
		if !last.Before(m.at) && !last.After(now) && now.Sub(last) <= 5*time.Second {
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
	var savedReplies int64
	poll := func(now time.Time) bool {
		changed := false
		if next, ok := cursor.read(path, started, now); ok {
			if current.phase == confirmedMatch && next.at.Equal(current.at) && (next.phase == joinedSession || next.phase == traveledSession) {
				next = current
			}
			// An overlapping log tail can omit peer lines already seen for this event.
			if !next.at.IsZero() && next.at.Equal(current.at) && next.phase == current.phase && len(next.peers) == 0 {
				next.peers = current.peers
			}
			if !next.at.Equal(current.at) || next.phase != current.phase || next.code != current.code || next.detail != current.detail || !slices.Equal(next.peers, current.peers) {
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
		logReady := !cursor.unavailable && !cursor.incomplete && !cursor.guide.logAt.IsZero() &&
			!cursor.guide.logAt.After(now) && now.Sub(cursor.guide.logAt) < 45*time.Second
		if logReady && e.confirmsTravel(current, now) {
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
			return false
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
			latest := cursor.quality
			if c.match.phase == returnedMatch && c.match.at.Equal(current.at) {
				// Later frontend announcements must not slide the cutoff and
				// admit a lobby sample into the completed match.
				latest = c.health.quality
			}
			q := qualityInsideMatch(latest, c.health.quality, current.at, cursor.guide.frontendAt, now)
			if q != c.health.quality {
				c.health.quality = q
				changed = true
			}
			if logReady && display.phase == confirmedMatch && c.canRecordQualityLocked(e) && silence.sessionReplies(current, now) >= qos.PassMin {
				c.observePing(routeKey{e.sessionNetwork, e.sessionNode}, q, now)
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
		if len(display.peers) > 0 {
			if ps := observePeerFlows(e, display); ps.Matched > 0 || c.health.peers.Peers == 0 {
				c.health.peers = ps
			}
		}
		channel := ""
		if logReady && !c.networkChanged && display.phase == confirmedMatch && display.at.Equal(silence.channel.entry) {
			channel = silence.channel.live
		}
		if channel != c.health.channel {
			changed = true
		}
		c.health.channel = channel
		if display.phase == confirmedMatch {
			display.detail = c.health.problem(display.at, now)
			if display.detail != "" {
				silence.unstable = true
			}
			if display.detail != c.match.detail {
				changed = true
			}
		}
		replies := silence.sessionReplies(display, now)
		save := logReady && c.canRecordQualityLocked(e) && replies >= qos.PassMin && !savedAt.Equal(display.at) && silence.stable(now)
		if save {
			savedAt, savedReplies = display.at, replies
		} else if display.phase == confirmedMatch && savedAt.Equal(display.at) {
			savedReplies = max(savedReplies, replies)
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
		if changed || save {
			c.match = display
			node := c.activeGameIDLocked()
			if !c.networkChanged && !display.pendingEntry() && display.repair && !display.repairAssets(c.set) {
				c.failedRoutes = noteFailed(c.failedRoutes, e.sessionNetwork, node, now)
			}
			if save {
				delete(c.failedRoutes, routeKey{e.sessionNetwork, node})
				delete(c.manualExcluded, routeKey{e.sessionNetwork, node})
			}
		}
		finalHealth := c.health
		c.mu.Unlock()

		// Ensure regional AWS game routes outside c.mu so Win32 route calls never block UI state.
		curRegion := cursor.regions.current(now)
		targetRegion := preferredGameRegion(curRegion)
		if targetRegion == "EU" {
			if regRegion := regionCode(cursor.registration.region); regRegion != "" && regRegion != "AUTO" && regRegion != "EU" {
				targetRegion = regRegion
			}
		}
		targetSite := cursor.registration.info.Site
		if targetRegion != "EU" || targetSite != "" {
			e.ensureGameRegions(targetRegion, targetSite)
		}

		if !changed && !save {
			return true
		}
		if finished {
			if finalHealth.peers.Peers > 0 {
				logf("Диагностика матча: адресов %d, совпало потоков %d (в игровых сетях %d, 9k=%d/15k=%d/др=%d), исх/вх %d/%d",
					finalHealth.peers.Peers, finalHealth.peers.Matched, finalHealth.peers.InRoutes,
					finalHealth.peers.Port9k, finalHealth.peers.Port15k, finalHealth.peers.PortOther,
					finalHealth.peers.Out, finalHealth.peers.In)
			}
			c.applyMu.Lock()
			c.mu.Lock()
			confirmedRoute := c.canRecordQualityLocked(e)
			c.mu.Unlock()
			if confirmedRoute {
				recordQuality(e, display.at, finalHealth, savedReplies)
			}
			c.applyMu.Unlock()
		}
		if changed {
			c.recordIncident(e, display)
		}
		changes.Add(1)
		if save {
			if err := c.saveConfirmed(e, display.at, replies); err != nil {
				logf("Не удалось сохранить рабочий профиль матча")
			}
		}
		return true
	}
	select {
	case <-stop:
		return
	default:
	}
	if !poll(time.Now()) {
		return
	}
	for {
		select {
		case <-stop:
			return
		case now := <-tick.C:
			if !poll(now) {
				return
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

// A phase summary from the lobby (or the next session) cannot overwrite a
// measured RTT from this match, even if both are seen in the same log poll.
func qualityInsideMatch(q, prior phaseQuality, entry, frontend, now time.Time) phaseQuality {
	inside := func(t time.Time) bool {
		return !entry.IsZero() && !t.Before(entry) && !t.After(now) &&
			(!frontend.After(entry) || t.Before(frontend))
	}
	latest := func(now, before time.Time) time.Time {
		if inside(now) && (!inside(before) || !now.Before(before)) {
			return now
		}
		if inside(before) {
			return before
		}
		return time.Time{}
	}
	var out phaseQuality
	if t := latest(q.at, prior.at); !t.IsZero() {
		source := q
		if !t.Equal(q.at) {
			source = prior
		}
		out.at, out.ping, out.peak, out.hasPing = source.at, source.ping, source.peak, source.hasPing
		out.jitter, out.hasJitter = source.jitter, source.hasJitter
	}
	if t := latest(q.dropAt, prior.dropAt); !t.IsZero() {
		source := q
		if !t.Equal(q.dropAt) {
			source = prior
		}
		out.dropAt, out.inRun, out.outRun, out.hasDrops = source.dropAt, source.inRun, source.outRun, source.hasDrops
	}
	out.lastWarning = latest(q.lastWarning, prior.lastWarning)
	out.repeat = latest(q.repeat, prior.repeat)
	return out
}

func recordQuality(e *engine, at time.Time, h matchHealth, replies int64) {
	if e.sessionNode == "direct" || replies < qos.PassMin || !h.matchAt.Equal(at) {
		return
	}
	r := matchRecord{Network: e.sessionNetwork, Node: e.sessionNode, Session: at, When: time.Now(), Replies: replies, Stalls: h.stalls}
	if h.quality.hasPing && !h.quality.at.Before(at) {
		r.Ping = int(h.quality.ping + 0.5)
	}
	if err := saveMatch(matchFile(), r); err != nil {
		logf("Не удалось обновить историю игровых подключений")
	}
}

// A match can finish after a trial changes the transport. Don't overwrite a
// previously saved sample for the original route with another route's quality.
func (c *controller) canRecordQualityLocked(e *engine) bool {
	return e != nil && c.eng == e && c.st == stateOn && !c.networkChanged &&
		e.sessionNode != "" && c.activeGameIDLocked() == e.sessionNode &&
		(e.trial == nil || e.trial.failed.Load() == 0)
}

func (c *controller) saveConfirmed(e *engine, eventAt time.Time, replies int64) error {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.mu.Lock()
	if !c.canRecordQualityLocked(e) || c.match.phase != confirmedMatch || !c.match.at.Equal(eventAt) || replies < qos.PassMin {
		c.mu.Unlock()
		return nil
	}
	s := c.set
	at, h := c.match.at, c.health
	c.mu.Unlock()
	recordQuality(e, at, h, replies)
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
	channel channelSample
	// Lifetime flow counters are not per-match counters. Establish a new
	// baseline for each confirmed session and actual socket/flow.
	proofFlow                 *uflow
	proofAt, proofObserved    time.Time
	proofIn, proofOut         int64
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
type peerUDPStats struct {
	Peers, Matched, InRoutes   int
	Port9k, Port15k, PortOther int
	Out, In                    int64
}

// Read-only breakdown of all flows whose destination matches Fortnite's named
// peers, regardless of awsEU membership or port range. No IPs or raw ports stored.
func observePeerFlows(e *engine, event matchEvent) peerUDPStats {
	st := peerUDPStats{Peers: len(event.peers)}
	if e == nil || len(event.peers) == 0 {
		return st
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, f := range e.flows {
		if !slices.Contains(event.peers, k.dst) {
			continue
		}
		st.Matched++
		if e.cfg.inGameRoutes(k.dst.Addr()) {
			st.InRoutes++
		}
		port := k.dst.Port()
		switch {
		case port >= 9000 && port <= 9999:
			st.Port9k++
		case port >= 15000 && port <= 15999:
			st.Port15k++
		default:
			st.PortOther++
		}
		st.Out += f.totalOut.Load()
		st.In += f.totalIn.Load()
	}
	return st
}

func matchStream(k flowKey, f *uflow, event matchEvent) bool {
	port := k.dst.Port()
	if port >= 15000 && port <= 15999 {
		return false
	}
	if len(event.peers) == 0 {
		// Before entry this is a generic observation. After entry, do not
		// present an unidentified flow as a response from this match server.
		return f.match && !event.entered()
	}
	return (f.match || (port >= 9000 && port <= 9999)) && slices.Contains(event.peers, k.dst)
}

// Only count bidirectional traffic observed since this entry on the same
// exact game peer and a socket of the expected class, never the engine total.
// This associates a sample with a local profile, not a proven external path.
func (s *matchSilence) sessionReplies(m matchEvent, now time.Time) int64 {
	if m.phase != confirmedMatch || s.proofFlow == nil || !s.proofAt.Equal(m.at) || m.at.After(now) ||
		s.lastReply.Before(m.at) || s.lastReply.After(now) || now.Sub(s.lastReply) >= 4*time.Second ||
		s.sent <= s.proofOut || s.received <= s.proofIn {
		return 0
	}
	return s.received - s.proofIn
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
	var chosen *uflow
	var path channelSample
	var expectedSocket bool
	e.mu.Lock()
	for k, f := range e.flows {
		if !matchStream(k, f, event) {
			continue
		}
		f.mu.Lock()
		last, r, timing := f.last, f.lastGameReply, f.timing
		_, relay := f.tunnel.(*trialConn)
		candidate := channelSample{flow: f, socket: f.conn, kind: f.localChannel, failures: f.writeFailures.Load(), at: now, entry: event.at}
		if f.conn != nil && f.tunnel == nil {
			candidate.kind = directPath
		} else if f.tunnel == nil || f.conn != nil {
			candidate.kind = ""
		}
		expected := e.sessionNode == "direct" && f.conn != nil && f.tunnel == nil ||
			e.sessionNode != "" && e.sessionNode != "direct" && f.tunnel != nil && !relay
		f.mu.Unlock()
		n := f.totalOut.Load()
		if !last.After(now) && now.Sub(last) < 4*time.Second && n > sent {
			sent, key, received, reply = n, k, f.totalIn.Load(), r
			chosen, expectedSocket = f, expected
			path = candidate
			s.timing = timing
			s.queue = time.Duration(f.localQueue.Load())
			s.write = time.Duration(f.localWrite.Load())
			s.drops = f.localDrops.Load()
		}
	}
	e.mu.Unlock()
	if event.phase != confirmedMatch || event.at.IsZero() || event.at.After(now) || !slices.Contains(event.peers, key.dst) {
		path = channelSample{}
	}
	s.channel.advance(path, sent, received, reply)
	if !expectedSocket || event.phase != confirmedMatch || event.at.IsZero() || !slices.Contains(event.peers, key.dst) {
		s.proofFlow = nil
	} else if s.proofFlow != chosen || !s.proofAt.Equal(event.at) || now.Before(s.proofObserved) || now.Sub(s.proofObserved) > 5*time.Second || sent < s.sent || received < s.received {
		s.proofFlow, s.proofAt, s.proofIn, s.proofOut = chosen, event.at, received, sent
		s.healthy = time.Time{}
	}
	s.proofObserved = now
	if sent == 0 {
		s.healthy = time.Time{}
		s.since = time.Time{}
	} else {
		if key != s.key || sent < s.sent || received < s.received {
			s.healthy, s.since = time.Time{}, time.Time{}
		}
		s.key, s.sent, s.received, s.lastReply = key, sent, received, reply
		if !reply.IsZero() && !reply.After(now) && now.Sub(reply) < 4*time.Second {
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
			if !reply.IsZero() && !reply.After(now) && now.Sub(reply) < 8*time.Second {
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
