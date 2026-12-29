package main

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

// The program around the engine: turning it on and off, the log, the summary of game flows,
// and a version number the window watches to know when to redraw.

var version = "dev"

// AWS in Europe where Epic's game servers and beacons live (the same list as fnport-routes.cmd)
var awsEU = []string{"3.0.0.0/8", "13.32.0.0/11", "15.0.0.0/8", "18.0.0.0/8", "35.156.0.0/14", "35.176.0.0/13", "51.44.0.0/16"}

func errorf(format string, a ...any) error { return fmt.Errorf(format, a...) }

// ---- log: a file next to the program and the last lines in memory for the window

const logKeep = 1000

var logs struct {
	sync.Mutex
	lines []string
	file  *os.File
	path  string
}

// changes counts what the window shows; it redraws when the number moves
var changes atomic.Uint64

func logf(format string, a ...any) {
	s := time.Now().Format("15:04:05 ") + fmt.Sprintf(format, a...)
	logs.Lock()
	logs.lines = append(logs.lines, s)
	if len(logs.lines) > logKeep {
		logs.lines = append([]string(nil), logs.lines[len(logs.lines)-logKeep/2:]...)
	}
	if logs.file != nil {
		fmt.Fprint(logs.file, s+"\r\n")
	}
	logs.Unlock()
	changes.Add(1)
}

func logLines() []string {
	logs.Lock()
	defer logs.Unlock()
	return append([]string(nil), logs.lines...)
}

// openLog: fnport.log next to the program; the previous one becomes fnport.old.log at 2 MB
func openLog() {
	dir := "."
	if exe, err := os.Executable(); err == nil {
		dir = filepath.Dir(exe)
	}
	p := filepath.Join(dir, "matchroute.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 2<<20 {
		os.Rename(p, filepath.Join(dir, "matchroute.old.log"))
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	logs.Lock()
	logs.file, logs.path = f, p
	logs.Unlock()
}

// ---- on and off

type state int

const (
	stateOff state = iota
	stateStarting
	stateOn
	stateStopping
)

type controller struct {
	autoUplink     bool
	networkChanged bool
	support        supportHistory
	latency        map[routeKey]latencyHistory
	guide          gameGuide
	watchPath      string
	watchCursor    matchLogCursor
	retryArmed     bool
	content        contentHealth
	health         matchHealth
	incidentMu     sync.Mutex
	incident       matchIncident
	match               matchEvent
	failedRoutes        map[routeKey]time.Time
	manualExcluded      map[routeKey]time.Time
	lastSelection       *support.Selection
	lastRelayOut        int64
	lastRelayIn         int64
	lastRegions         regionLog
	lastSkippedConflict string
	fortniteRoutes      fortniteRoutes
	applyMu        sync.Mutex           // serializes settings changes and engine lifecycle
	persist        func(settings) error // nil uses settings.save; testable persistence boundary
	mu             sync.Mutex
	set            settings
	cfg            *config // what the engine runs with while on
	st             state
	err            string
	iface          wnet.IfaceInfo
	dev            wnet.Dev
	tcp            *tcpRelay
	eng            *engine
	extExit        *vpn.ExitReport
	stats          statSnapshot // of the engines that ran before, added up
	history        []flowInfo   // game flows that ended, newest last
	since          time.Time
	ticker         chan struct{}
}

const historyKeep = 60

func newController(s settings) *controller {
	return &controller{set: s, incident: loadIncident(incidentPath())}
}

// wintunCheck: why the adapter cannot be made, shown on the main page before the switch is
// pressed ("" when it can; main_windows.go looks next to the program)
var wintunCheck = func() string { return "" }

func (c *controller) settings() settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.set
}

// Keep explicit adapter choices. Automatic mode prefers a non-tunnel uplink.
func physical(name string) (wnet.IfaceInfo, error) {
	if name != "" {
		for _, i := range wnet.Interfaces() {
			if i.Alias == name {
				return i, nil
			}
		}
		return wnet.IfaceInfo{}, errorf("адаптер «%s» не найден или отключён", name)
	}
	info, err := wnet.RouteInterface(netip.MustParseAddr("3.66.90.173"))
	if err != nil || info.Index == 0 || info.Tunnel || wnet.IsAppAdapter(info.Alias) {
		if uplink := defaultUplink(); uplink.Index != 0 {
			return uplink, nil
		}
	}
	if err != nil || info.Index == 0 {
		return info, errorf("не найден сетевой адаптер с выходом в интернет")
	}
	// with fnport on, AWS is routed into its own adapter: the way out is the one it started with.
	// Taking fnport's adapter here would send its own sockets back into it
	if wnet.IsAppAdapter(info.Alias) {
		for _, i := range wnet.Interfaces() {
			if i.Index == wnet.PhysIndex {
				return i, nil
			}
		}
		return wnet.IfaceInfo{}, errorf("не найден сетевой адаптер с выходом в интернет")
	}
	return info, nil
}

// usePhysical points this program's own sockets (pings, checks) at the chosen adapter
func usePhysical(name string) (wnet.IfaceInfo, error) {
	info, err := physical(name)
	if err == nil {
		wnet.PhysIndex, wnet.PhysAddr = info.Index, info.Addr
	}
	return info, err
}

// apply validates and persists settings before publishing any changes.
func (c *controller) apply(s settings) error {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	return c.applyLocked(s)
}

// Update only the fields a control owns, against the latest serialized snapshot.
func (c *controller) update(change func(*settings) error) error {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	s := c.settings()
	if err := change(&s); err != nil {
		return err
	}
	return c.applyLocked(s)
}

func (c *controller) applyLocked(s settings) error {
	if _, err := s.config(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.st == stateStarting {
		c.mu.Unlock()
		return errorf("дождитесь завершения включения MatchRoute и примените настройки снова")
	}
	save := c.persist
	if save == nil {
		save = func(s settings) error { return s.save() }
	}
	if err := save(s); err != nil {
		c.mu.Unlock()
		return errorf("не сохранить matchroute.json: %v", err)
	}
	old, st, tcp := c.set, c.st, c.tcp
	c.set = s
	c.mu.Unlock()

	logf("настройки сохранены")
	if st != stateOn {
		usePhysical(s.Adapter)
	} else if sameRunningConfig(old, s) {
		if tcp != nil && tcp.dns != nil && (!slices.Equal(s.Connection.Domains, old.Connection.Domains) || s.Connection.RetryWindowsDNS != old.Connection.RetryWindowsDNS) {
			tcp.dns.replaceDomains(tcp.ctx, s.Connection.Domains, s.Connection.RetryWindowsDNS)
			logf("Подключения: правила DNS обновлены без перезапуска, правила действуют для новых соединений")
		}
	} else {
		c.stopLocked()
		c.startLocked()
		if st, why := c.state(); st != stateOn {
			return errorf("настройки сохранены, но включение не удалось: %s", why)
		}
	}
	changes.Add(1)
	return nil
}

func (c *controller) state() (state, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st, c.err
}

func (c *controller) startedAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.since
}

// startFromCheck applies only the recommendation's fake fields: the rest of the settings may
// have changed since the check. start is a no-op when already on, so this never toggles it off.
func (c *controller) startFromCheck(rec *settings) error {
	if rec != nil {
		if err := c.update(func(s *settings) error { s.Fake, s.FakeTTL = rec.Fake, rec.FakeTTL; return nil }); err != nil {
			return err
		}
	}
	c.start()
	st, why := c.state()
	if st != stateOn {
		if why == "" {
			why = "Дождитесь завершения включения MatchRoute и попробуйте снова."
		}
		return errorf("%s", why)
	}
	return nil
}

// start brings the adapter up and the engine in; a no-op when on
func (c *controller) start() {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.startLocked()
}

// Establish the actual tunnel before installing the two /1 routes. A failed
// probe must leave Windows routing intact and let auto setup roll back.
func prepareFullWARP(parent context.Context, set settings, connect func(warpSettings) (*warpTunnel, error)) (*warpTunnel, error) {
	if !set.Connection.tunnelsAllIPv4() || set.Connection.Protocol != "warp" {
		return nil, nil
	}
	if !set.Warp.ready() {
		return nil, errWarpDevice
	}
	ctx, cancel := context.WithTimeout(parent, 35*time.Second)
	defer cancel()
	ws := set.Warp.withFake(set)
	ws.ctx = ctx
	w, err := connect(ws)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && w == nil {
		err = errWarpNoExit
	}
	if err != nil {
		w.close()
		return nil, err
	}
	return w, nil
}

func (c *controller) startLocked() {
	c.mu.Lock()
	if c.st != stateOff {
		c.mu.Unlock()
		return
	}
	c.st, c.err = stateStarting, ""
	c.mu.Unlock()
	changes.Add(1)

	fail := func(err error) {
		logf("не включилось: %v", err)
		c.mu.Lock()
		c.st, c.err = stateOff, err.Error()
		c.mu.Unlock()
		changes.Add(1)
	}
	set := c.settings()
	migrateLegacyWarp(&set)
	set.Trace.Enabled = set.Trace.Enabled && traceAvailable()
	cfg, err := set.config()
	if err != nil {
		fail(err)
		return
	}
	// the physical way out, before the routes point into the adapter
	info, err := physical(set.Adapter)
	if err != nil {
		fail(err)
		return
	}
	wnet.PhysIndex, wnet.PhysAddr = info.Index, info.Addr
	autoUplink := set.Adapter == "" && !info.Tunnel && activeForeignTunnel() != ""
	if autoUplink {
		logf("Автовыбор: для сокетов MatchRoute выбран обычный адаптер, сторонний ВПН оставлен включённым")
	}
	logf("интернет идёт через «%s» (%s)", info.Alias, info.Desc)
	if info.Tunnel {
		logf("ВНИМАНИЕ: похоже, это ВПН. Игра пойдёт через него, а не напрямую: выключите ВПН/WARP.")
	}

	life, cancelConnection := context.WithCancel(context.Background())
	var game *connectionRouter
	var closeGame func()
	var helper *connectionTransport
	var native, prepared *warpTunnel
	owned := false
	defer func() {
		if !owned {
			prepared.close()
			cancelConnection()
			if closeGame != nil {
				closeGame()
			}
			if helper != nil {
				helper.close()
			}
			if native != nil {
				native.close()
			}
		}
	}()
	if set.Connection.Enabled && set.Connection.Protocol != "warp" && set.Connection.Protocol != "amneziawg" {
		helper, err = startConnection(life, set.Connection, info.Alias)
		if err != nil {
			fail(err)
			return
		}
	}
	if set.Connection.tunnelsAllIPv4() && !set.Connection.BypassGames && set.Connection.GameNode != "" {
		candidate, ok := gameCandidate(set)
		if !ok {
			fail(errorf("Игровой узел отсутствует. Обновите подписку или повторите подбор."))
			return
		}
		var reason string
		game, _, closeGame, reason = openCandidateRouter(life, set, info.Alias, candidate, 5)
		if reason != "" {
			fail(errorf("Игровой узел: %s", reason))
			return
		}
		logf("Подключения: отдельный маршрут для игрового UDP готов")
	}
	if helper != nil {
		logf("Подключение %s: ядро готово; сервисы Epic: %t, Discord: %t", vpn.ProtocolLabel(set.Connection.Protocol), set.Connection.Epic, set.Connection.Discord)
	}

	// Full IPv4 and full-process rules need 0.0.0.0/1 + 128.0.0.0/1. Service and domain rules
	// use interface DNS + dynamic /32 routes (+ Discord voice UDP prefixes when Discord is on),
	// keeping the rest of the PC's traffic on the native Windows network stack.
	cfg.captureAll = set.Connection.tunnelsAllIPv4() || (set.Connection.Enabled && set.Connection.capturesProcesses())
	routed := append([]netip.Prefix(nil), cfg.routes...)
	if cfg.captureAll {
		routed = append(routed, netip.MustParsePrefix("0.0.0.0/1"), netip.MustParsePrefix("128.0.0.0/1"))
	} else if set.Connection.Enabled && set.Connection.Discord {
		for _, vp := range vpn.DiscordVoicePrefixes {
			if !inPrefixes(vp.Addr(), routed) {
				routed = append(routed, vp)
			}
		}
	}
	cfg.routedPrefixes = routed

	var tunDNS []netip.Addr
	if set.Connection.Enabled {
		tunDNS = []netip.Addr{wnet.TunDNSAddr}
	}
	prepared, err = prepareFullWARP(life, set, startWarp)
	if err != nil {
		logf("WARP до включения маршрутов IPv4 не готов (%T)", err)
		fail(errorf("WARP не подключился. Маршруты Windows не изменены. Повторите настройку из лобби."))
		return
	}
	dev, clientIP, err := wnet.OpenTunWithDNS(wnet.AdapterName, routed, tunDNS)
	if err != nil {
		fail(err)
		return
	}
	tcp, err := newTCPRelay(dev)
	if err != nil {
		dev.Close()
		fail(err)
		return
	}
	tcp.captureAll = cfg.captureAll
	tcp.fortniteRoutes = &c.fortniteRoutes
	e := newEngine(cfg, dev, clientIP, tcp)

	if set.Connection.Enabled && set.Connection.Protocol == "amneziawg" {
		native, err = nativeAWGConfig(set.Connection.Config, set, e.prober.fakeTTL)
		if err != nil {
			tcp.close()
			dev.Close()
			fail(err)
			return
		}
	}

	router := &connectionRouter{settings: set.Connection, tcp: tcp, native: native, cancel: cancelConnection}
	router.game, router.closeGame = game, closeGame
	e.sessionNetwork = networkID(info)
	e.sessionNode = gameRouteID(set)
	// Do not replace a custom game tunnel or a manually selected game node.
	if allowAutoGame(set) {
		e.trial = loadTrial()
	}
	if e.trial != nil {
		e.trial.excluded = map[string]bool{}
		e.trial.manualExcluded = map[string]bool{}
		now := time.Now()
		c.mu.Lock()
		for k, until := range c.failedRoutes {
			if k.network == e.sessionNetwork && now.Before(until) {
				e.trial.excluded[k.node] = true
			}
		}
		for k, until := range c.manualExcluded {
			if k.network == e.sessionNetwork && now.Before(until) {
				e.trial.manualExcluded[k.node] = true
			}
		}
		c.mu.Unlock()
	}
	router.transport.Store(helper)
	alwaysEpic := set.Connection.EpicAlways || (set.Connection.Epic && !set.Connection.EpicAlways && networkFreezes())
	router.always.Store(alwaysEpic)
	tcp.always.Store(alwaysEpic)
	tcp.connection = router
	e.connection = router
	if prepared != nil {
		tcp.warp.Store(prepared)
	}
	owned = true

	if set.Connection.Enabled {
		dnsBroker := newWinDNSBroker(router, dev, routed)
		tcp.dns = dnsBroker
		e.dns = dnsBroker
	}
	if set.Trace.Enabled {
		ts := set.Trace
		ts.Processes = append(append([]string(nil), ts.Processes...), "Discord.exe", "DiscordPTB.exe", "DiscordCanary.exe")
		trace, err := startNetworkTrace(tcp.ctx, ts)
		if err != nil {
			logf("Сетевой журнал не запущен: не удалось открыть файлы диагностики")
		}
		router.trace = trace
	}
	if set.Connection.tunnelsAllIPv4() {
		if set.Connection.BypassGames {
			logf("Подключения: интернет-трафик TCP и UDP по IPv4 направляется через подключение (выбранные игры напрямую)")
		} else {
			logf("Подключения: интернет-трафик TCP и UDP по IPv4 направляется через подключение")
		}
	} else if cfg.captureAll {
		logf("Подключения: перехват IPv4 включён для выбранных приложений и игр, остальные процессы идут напрямую")
	} else if !set.Connection.Enabled {
		logf("Дополнительное подключение выключено: сервисы Epic и Discord идут напрямую")
	}
	if set.Trace.Enabled && !cfg.captureAll {
		logf("Сетевой след: запись без глобального перехвата маршрутов")
	}
	if helper != nil {
		router.startWatch(life, func(ctx context.Context) (*connectionTransport, error) {
			return startConnection(ctx, router.settings, info.Alias)
		})
	} else if native != nil {
		router.startWatch(life, nil)
	}
	e.gone = c.addHistory

	if set.Connection.Enabled && set.Connection.Protocol == "warp" && set.Warp.ready() {
		ws := set.Warp.withFake(set)
		ws.Always = set.Connection.EpicAlways
		ws.servicesOff = !set.Connection.Epic
		ws.ttlNow = e.prober.fakeTTL
		tcp.warpWait.Store(true)
		go runWarp(ws, tcp)
	} else if set.Connection.Enabled {
		go func() {
			if tcp.dns != nil {
				tcp.dns.refreshServiceRoutes(tcp.ctx, true)
			}
			tk := time.NewTicker(2 * time.Minute)
			defer tk.Stop()
			label := vpn.ProtocolLabel(set.Connection.Protocol)
			for {
				select {
				case <-tcp.ctx.Done():
					if s := tcp.statsSummary(); s != "" {
						logf("%s, сервисы Epic до выключения: %s", label, s)
					}
					return
				case <-tk.C:
					if s := tcp.statsSummary(); s != "" {
						logf("%s, сервисы Epic за 2 минуты: %s", label, s)
					}
					if tcp.dns != nil {
						tcp.dns.refreshServiceRoutes(tcp.ctx, true)
					}
				}
			}
		}()
	}

	stop := make(chan struct{})
	c.mu.Lock()
	c.autoUplink = autoUplink
	c.networkChanged = false
	c.lastSelection, c.lastRelayOut, c.lastRelayIn = nil, 0, 0
	c.st, c.cfg, c.iface, c.dev, c.tcp, c.eng, c.since, c.ticker = stateOn, cfg, info, dev, tcp, e, time.Now(), stop
	c.match = matchEvent{}
	c.content = contentHealth{}
	c.guide = gameGuide{}
	c.retryArmed = false
	c.health = matchHealth{route: matchRouteLabel(set)}
	if e.trial != nil {
		c.health.route = "автоподбор"
	}
	started := c.since
	initialInfo := c.lastRegions.current(started)
	initialRegion := preferredGameRegion(initialInfo)
	c.watchCursor = matchLogCursor{}
	c.support.registration = matchRegistration{}
	c.support.lastPhase = returnedMatch
	c.support.record(started, c.match, c.health, c.content)
	c.mu.Unlock()
	if initialRegion != "EU" || initialInfo.Site != "" {
		go e.ensureGameRegions(initialRegion, initialInfo.Site)
	}
	if e.trial != nil {
		go e.selectGame(life, set, initialRegion)
	}
	go c.watchMatch(e, started, stop)
	go c.watchNetwork(e, set.Adapter, stop)
	logf("включено: адаптер «%s», %d сетей; %s", wnet.AdapterName, len(routed), c.fakeLabel())
	go func() {
		if err := e.run(); err != nil {
			c.engineFailed(e, err)
		}
	}()
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				logf("%s", e.summary())
			}
		}
	}()
	changes.Add(1)
}

// stop takes the adapter and its routes down: everything goes direct again
func (c *controller) stop() {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.stopLocked()
}

func (c *controller) engineFailed(e *engine, err error) {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.mu.Lock()
	active := c.st == stateOn && c.eng == e
	c.mu.Unlock()
	if !active {
		return
	}
	logf("ошибка чтения адаптера: %v", err)
	c.stopLocked()
	c.mu.Lock()
	c.err = fmt.Sprintf("адаптер отключён после ошибки чтения: %v", err)
	c.mu.Unlock()
	changes.Add(1)
}

func (c *controller) stopLocked() {
	c.stopIfLocked(nil)
}

// The optional check runs under c.mu, immediately before leaving stateOn.
func (c *controller) stopIfLocked(allowed func() bool) bool {
	c.mu.Lock()
	if c.st != stateOn || (allowed != nil && !allowed()) {
		c.mu.Unlock()
		return false
	}

	e, tcp, ticker := c.eng, c.tcp, c.ticker
	c.st = stateStopping
	c.mu.Unlock()
	changes.Add(1)

	flows := e.gameFlows()
	logf("выключено: %s", e.summary())
	e.close()
	tcp.close()
	if e.trial != nil && e.trial.done != nil {
		<-e.trial.done
		if e.trial.release != nil {
			e.trial.release()
		}
	}
	close(ticker)

	c.mu.Lock()
	c.lastRegions = c.watchCursor.regions
	if e.trial != nil {
		c.lastRelayOut = e.trial.sent.Load()
		c.lastRelayIn = e.trial.received.Load()
		if pick := e.trial.pick.Load(); pick != nil && pick.diagnostics != nil {
			sel := *pick.diagnostics
			c.lastSelection = &sel
		}
	}
	s := e.stat.snapshot()
	c.stats = addStats(c.stats, s)
	for _, f := range flows {
		f.Active = false
		c.appendHistory(f)
	}
	c.trimHistory()
	c.st, c.eng, c.tcp, c.dev, c.ticker = stateOff, nil, nil, nil, nil
	c.mu.Unlock()
	changes.Add(1)
	return true
}

func (c *controller) toggle() {
	requested, _ := c.state()
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	current, _ := c.state()
	if current != requested {
		return
	}
	if current == stateOn {
		c.stopLocked()
	} else if current == stateOff {
		c.startLocked()
	}
}

func (c *controller) addHistory(f flowInfo) {
	c.mu.Lock()
	c.appendHistory(f)
	c.trimHistory()
	c.mu.Unlock()
	changes.Add(1)
}

// The reader can close at the same time as the shutdown snapshot.
func (c *controller) appendHistory(f flowInfo) {
	for _, old := range c.history {
		if old.Started == f.Started && old.Server == f.Server && old.GamePort == f.GamePort {
			return
		}
	}
	c.history = append(c.history, f)
}
func (c *controller) trimHistory() {
	if len(c.history) > historyKeep {
		c.history = append([]flowInfo(nil), c.history[len(c.history)-historyKeep:]...)
	}
}

// flows: game flows now and before, newest first
func (c *controller) flows() []flowInfo {
	c.mu.Lock()
	e := c.eng
	out := append([]flowInfo(nil), c.history...)
	c.mu.Unlock()
	if e != nil {
		out = append(out, e.gameFlows()...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out
}

// totals: counters of this session (all the times it was on)
func (c *controller) totals() statSnapshot {
	c.mu.Lock()
	s, e := c.stats, c.eng
	c.mu.Unlock()
	if e != nil {
		s = addStats(s, e.stat.snapshot())
	}
	return s
}

// warn: something to show in yellow (a flow froze or found no port in the last 10 minutes)
func (c *controller) warn() bool {
	for _, f := range c.flows() {
		if time.Since(f.Last) < 10*time.Minute && (f.Frozen || f.Remaps > 0) {
			return true
		}
	}
	return false
}

func addStats(a, b statSnapshot) statSnapshot {
	return statSnapshot{a.Flows + b.Flows, a.GameFlows + b.GameFlows, a.NoGood + b.NoGood, a.Frozen + b.Frozen,
		a.Remaps + b.Remaps, a.Tested + b.Tested, a.Good + b.Good, a.FakeOff + b.FakeOff, a.FakeSwitch + b.FakeSwitch}
}

// fakeLabel: "фейк vk.com, TTL 5" for the window and the log
// warpTunnel: the running tunnel, nil when there is none
func (c *controller) warpTunnel() *warpTunnel {
	c.mu.Lock()
	t := c.tcp
	c.mu.Unlock()
	if t == nil {
		return nil
	}
	return t.warp.Load()
}

func (c *controller) resetRouteExclusions() {
	c.mu.Lock()
	c.failedRoutes = nil
	c.manualExcluded = nil
	c.mu.Unlock()
}

// warpStatus: "" when WARP is off or fnport is
func (c *controller) warpStatus(full bool) string {
	c.mu.Lock()
	t, on := c.tcp, c.set.Warp.Enabled || (c.set.Connection.Enabled && c.set.Connection.Protocol == "warp")
	c.mu.Unlock()
	if t == nil || !on {
		return ""
	}
	return t.warpStatus(full)
}

func (c *controller) fakeLabel() string {
	s := c.settings()
	switch {
	case s.Passthrough:
		return "без проверок и фейка (обработка выполняется на роутере)"
	case s.Fake == "":
		return "без фейка"
	}
	ttl := s.FakeTTL
	c.mu.Lock()
	if c.eng != nil {
		ttl = c.eng.prober.fakeTTL() // moved by the engine when the DPI's reach moved
	}
	c.mu.Unlock()
	return fmt.Sprintf("фейк %s, TTL %d", fakes.Label(s.Fake), ttl)
}
