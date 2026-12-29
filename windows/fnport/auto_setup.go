package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

type autoSetupProgress func(stage, detail string)

type autoSetupSnapshot struct {
	WarpRetry bool
	Gen       uint64
	Running   bool
	Stage     string
	StageText string
	Lines     []string
	Result    *autoSetupResult
}

func (s autoSetupSnapshot) clone() autoSetupSnapshot {
	out := s
	out.Lines = append([]string(nil), s.Lines...)
	if s.Result != nil {
		cp := *s.Result
		cp.SummaryLines = append([]string(nil), s.Result.SummaryLines...)
		cp.BlockedServices = append([]string(nil), s.Result.BlockedServices...)
		out.Result = &cp
	}
	return out
}

type autoSetupResult struct {
	previous         *settings
	alternate        *routeProfile
	TestedNodes      int
	GameNodes        int
	GameSent         int
	GameGot          int
	DNSOnly          bool
	Success          bool
	Conflict         string
	SkippedConflict  string // detected when setup ran; not a claim about current system state
	Err              string
	ReadyPct         int
	DirectGamePct    int
	DirectPingMs     int
	DirectServicesOK bool
	BlockedServices  []string

	ChosenMode      string // "direct", "hybrid", "vpn_all", "partial_direct", "blocked"
	VPNUsed         bool
	VPNLabel        string
	VPNProtocol     string
	VPNPingMs       int
	VPNUDPPct       int
	VPNLossPct      int
	VPNJitterMs     int
	VPNServicesOK   bool
	Headline        string
	SummaryLines    []string
	ActionHint      string
	OfferGameVPN    bool
	OfferDirectGame bool
	NeedsCustomVPN  bool
	AutoStarted     bool
	WinningFake     string
	WinningTTL      int
}

type autoSetupOutcome struct {
	res          *autoSetupResult
	provider     *checkResult
	nextSettings *settings
	beaconsHit   bool
}

type directServicesReport struct {
	EpicOK       bool
	YouTubeOK    bool
	DiscordOK    bool
	Blocked      []string
	repairAssets bool
}

type tunnelUDPReport struct {
	primary    bool // measured against the preferred direct target
	OK         bool
	Got        int
	Sent       int
	Cutoff     int
	MedianRTT  time.Duration
	Jitter     time.Duration
	LossPct    int
	DNSUDPOnly bool
}

type vpnEvalResult struct {
	slowInGame                        bool
	youtube, discord, checkedServices bool
	Candidate                         profileCheckCandidate
	HandshakePing                     time.Duration
	AllServicesOK                     bool
	RequiredOK                        bool
	FailedService                     string
	UDP                               tunnelUDPReport
	ConnectErr                        string
	AdaptiveMTU                       int
	AdaptiveStrong                    bool
	AdaptiveI1                        string
}

func (r vpnEvalResult) EffectivePingMs() int {
	if r.UDP.MedianRTT > 0 {
		return max(1, int(r.UDP.MedianRTT.Milliseconds()))
	}
	if r.HandshakePing > 0 {
		return max(1, int(r.HandshakePing.Milliseconds()))
	}
	if r.Candidate.ping > 0 {
		return max(1, int(r.Candidate.ping.Milliseconds()))
	}
	return 0
}

type autoSetupDeps struct {
	skipConflict   bool
	conflict       func() string
	adapterInfo    func(string) (wnet.IfaceInfo, error)
	beacons        func() []netip.Addr
	pingBeacon     func(netip.Addr) time.Duration
	runProvider    func(settings) *checkResult
	directServices func(context.Context, []epicResult) directServicesReport
	registerWarp   func(warpSettings) (warpSettings, error)
	saveWarp       func(warpSettings)
	listCandidates func(context.Context, settings) []profileCheckCandidate
	evalVPN        func(context.Context, settings, string, profileCheckCandidate, []netip.Addr, directServicesReport) vpnEvalResult
	stopEngine     func()
	startEngine    func() error
}

func defaultAutoSetupDeps(k *checker, ctl *controller, skipConflict bool) autoSetupDeps {
	return autoSetupDeps{
		skipConflict: skipConflict,
		conflict: func() string {
			if ctl == nil {
				return activeNetworkConflict()
			}
			return networkConflictFor(ctl.settings().Adapter)
		},
		adapterInfo: usePhysical,
		beacons:     resolveBeacons,
		pingBeacon: func(b netip.Addr) time.Duration {
			return qos.Ping(b, 5)
		},
		runProvider: func(s settings) *checkResult {
			return k.run(s)
		},
		directServices: checkDirectServices,
		registerWarp:   registerWarp,
		listCandidates: func(ctx context.Context, s settings) []profileCheckCandidate {
			return collectProfileCandidates(ctx, s, true, 0, false)
		},
		evalVPN: evaluateVPNCandidate,
		stopEngine: func() {
			if ctl != nil {
				ctl.stop()
			}
		},
		startEngine: func() error {
			if ctl == nil {
				return nil
			}
			ctl.start()
			st, why := ctl.state()
			if st != stateOn {
				if why == "" {
					why = "не удалось запустить MatchRoute"
				}
				return errors.New(why)
			}
			return nil
		},
	}
}

func (k *checker) startAuto(ctl *controller) bool {
	return k.startAutoWithOptions(ctl, false)
}

func (k *checker) startAutoWithOptions(ctl *controller, skipConflict bool) bool {
	return k.startGuided(ctl, skipConflict, retryGuard{})
}

func (k *checker) startGuided(ctl *controller, skipConflict bool, guard retryGuard) bool {
	plan := ctl.repairPlan(time.Now())
	automatic := guard.eng != nil
	if automatic && (guard != ctl.retryCandidate(time.Now()) || (!plan.assets && len(plan.failed) == 0)) {
		return false
	}
	// User explicitly asked for another route after entry. Exclude only
	// for this search, even if a high ping was not recorded by Fortnite.
	if !automatic && !ctl.changedNetwork() && ctl.matchState().entered() {
		if plan.failed == nil {
			plan.failed = make(map[string]bool)
		}
		ctl.mu.Lock()
		plan.failed[ctl.activeGameIDLocked()] = true
		ctl.mu.Unlock()
	}
	k.mu.Lock()
	cooling := !ctl.changedNetwork() && !k.finished.IsZero() && time.Since(k.finished) < checkCooldown
	if cooling {
		plan.prior = k.result
	}
	if k.running || k.auto.Running || (cooling && (automatic || !ctl.manualWarpRetry(k.auto)) && !plan.assets && len(plan.failed) == 0) {
		k.mu.Unlock()
		return false
	}
	st, _ := ctl.state()
	if st != stateOn && st != stateOff {
		k.mu.Unlock()
		return false
	}
	wasOn := st == stateOn
	cur := ctl.settings()
	if wasOn && !automatic && len(plan.failed) > 0 {
		ctl.mu.Lock()
		if ctl.eng != nil && ctl.eng.trial != nil && !ctl.networkChanged {
			now := time.Now()
			for id := range plan.failed {
				ctl.failedRoutes = noteFailed(ctl.failedRoutes, ctl.eng.sessionNetwork, id, now)
				ctl.manualExcluded = noteFailed(ctl.manualExcluded, ctl.eng.sessionNetwork, id, now)
			}
		}
		ctl.mu.Unlock()
	}
	k.auto.Gen++
	k.auto.Running = true
	k.auto.Stage = "Подготовка"
	k.auto.StageText = "Проверяю конфликты и подготавливаю замер…"
	k.auto.Lines = nil
	k.auto.Result = nil
	k.lines = nil
	start := k.startSelected
	if start == nil {
		start = defaultAutoSetupDeps(k, ctl, false).startEngine
	}
	autoFn := k.autoFn
	k.mu.Unlock()
	changes.Add(1)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), deepSearch.plan().budget)
		ctx = context.WithValue(ctx, repairKey{}, plan)
		defer cancel()

		progress := func(stage, detail string) {
			k.mu.Lock()
			k.auto.Stage = stage
			if detail != "" {
				k.auto.StageText = detail
				k.auto.Lines = append(k.auto.Lines, detail)
				if len(k.auto.Lines) > 5 {
					k.auto.Lines = append([]string(nil), k.auto.Lines[len(k.auto.Lines)-5:]...)
				}
			}
			k.auto.Gen++
			k.mu.Unlock()
			logf("автонастройка: %s — %s", stage, detail)
			changes.Add(1)
		}

		var out autoSetupOutcome
		if automatic {
			if networkConflictFor(cur.Adapter) != "" || !ctl.stopForRetry(guard, time.Now()) {
				ctl.mu.Lock()
				if ctl.eng == guard.eng {
					ctl.retryArmed = false
				}
				ctl.mu.Unlock()
				k.mu.Lock()
				k.auto.Running = false
				k.auto.Gen++
				k.auto.Stage = "Повтор отменён"
				k.auto.StageText = "Соединение сохранено."
				k.mu.Unlock()
				changes.Add(1)
				return
			}
		}
		if autoFn != nil {
			out = autoFn(ctx, cur, wasOn, skipConflict, progress)
		} else {
			deps := defaultAutoSetupDeps(k, ctl, skipConflict)
			if automatic {
				// Already checked conflicts and stopped the exact failed session.
				deps.stopEngine = func() {}
				deps.conflict = nil
			}
			out = runAutoSetup(ctx, k, cur, wasOn, deps, progress)
		}

		if ctx.Err() != nil {
			var skipped string
			if out.res != nil {
				skipped = out.res.SkippedConflict
			}
			out.res = &autoSetupResult{Headline: "Время проверки истекло", ActionHint: "Повторите проверку позже.", SkippedConflict: skipped}
		}
		if out.res != nil && out.res.Conflict == "" {
			ctl.mu.Lock()
			ctl.lastSkippedConflict = out.res.SkippedConflict
			ctl.mu.Unlock()
		}
		saved := false
		fullWarpFailed := false
		if out.nextSettings != nil && out.res != nil && out.res.Success {
			progress("Сохранение", "Применяю оптимальные настройки…")
			next := *out.nextSettings
			if err := ctl.update(func(s *settings) error {
				applyAutoSetupTarget(s, next)
				s.RouteHints = next.RouteHints
				return nil
			}); err != nil {
				out.res.Success = false
				out.res.Err = "Не удалось сохранить настройки: " + err.Error()
				out.res.Headline = "Ошибка сохранения настроек"
				out.res.ActionHint = out.res.Err
			} else {
				saved = true
				progress("Запуск", "Включаю MatchRoute…")
				if err := start(); err != nil {
					fullWarpFailed = next.Connection.tunnelsAllIPv4() && next.Connection.Protocol == "warp"
					out.res.Success = false
					out.res.Headline = "Не удалось включить MatchRoute"
					out.res.ActionHint = err.Error()
				} else {
					out.res.AutoStarted = true
					ctl.mu.Lock()
					ctl.retryArmed = !automatic && !skipConflict && ctl.st == stateOn
					ctl.mu.Unlock()
				}
			}
		}
		if out.res != nil && !out.res.Success && out.res.Conflict == "" {
			if st, _ := ctl.state(); st != stateOn && (wasOn || saved) {
				progress("Восстановление", "Возвращаю предыдущий профиль…")
				var err error
				if saved {
					err = ctl.update(func(s *settings) error {
						applyAutoSetupTarget(s, cur)
						s.RouteHints = cur.RouteHints
						s.Warp = cur.Warp
						s.Connection.BypassGameIDs = cur.Connection.BypassGameIDs
						return nil
					})
				}
				if err == nil && wasOn {
					err = start()
				}
				if err != nil {
					out.res.ActionHint += " Восстановление не удалось: " + err.Error()
				} else if wasOn {
					out.res.ActionHint += " Предыдущий профиль снова включён."
				} else if saved && !automatic && !skipConflict && ctx.Err() == nil && cur.LastMatch != nil {
					fallback, ok := recoveryTarget(cur, *out.nextSettings, currentNetwork(cur.Adapter), time.Now(), plan)
					if ok {
						progress("Восстановление", "Пробую подключение из последнего успешного матча…")
						if err = ctl.update(func(s *settings) error { applyAutoSetupTarget(s, fallback); return nil }); err == nil {
							if err = start(); err == nil {
								out.nextSettings = &fallback
								out.res = &autoSetupResult{Success: true, AutoStarted: true, ChosenMode: "recovered", Headline: "Восстановлено подключение из последнего матча", ActionHint: "Проверьте вход в Fortnite. Качество этого маршрута ещё не измерено."}
							} else if undo := ctl.update(func(s *settings) error { applyAutoSetupTarget(s, cur); s.Warp = cur.Warp; return nil }); undo != nil {
								out.res.ActionHint += " Не удалось вернуть настройки."
							}
						}
						if err != nil {
							out.res.ActionHint += " Резервный запуск не удался."
						}
					} else {
						out.res.ActionHint += " Прежние настройки восстановлены."
					}
				} else {
					out.res.ActionHint += " Прежние настройки восстановлены."
				}
			}
		}

		k.mu.Lock()
		if out.res != nil && out.res.Success && out.nextSettings != nil {
			out.res.previous = &cur
		}
		k.auto.Running = false
		k.auto.WarpRetry = fullWarpFailed && !out.res.Success
		k.auto.Stage = "Готово"
		if out.res != nil {
			k.auto.StageText = out.res.Headline
			k.auto.Result = out.res
		}
		if out.provider != nil {
			k.result = out.provider
		}
		if out.beaconsHit {
			k.finished = time.Now()
		}
		k.auto.Gen++
		k.mu.Unlock()
		changes.Add(1)
	}()
	return true
}

func applyAutoSetupTarget(dst *settings, next settings) {
	dst.Fake = next.Fake
	dst.FakeTTL = next.FakeTTL
	dst.Warp = next.Warp
	dst.Warp.Enabled = false
	dst.Connection.GameNode = next.Connection.GameNode
	dst.Connection.Enabled = next.Connection.Enabled
	dst.Connection.Protocol = next.Connection.Protocol
	dst.Connection.Config = next.Connection.Config
	dst.Connection.SourceText = next.Connection.SourceText
	dst.Connection.Final = next.Connection.Final
	dst.Connection.Subscription = cloneSubscription(next.Connection.Subscription)
	dst.Connection.AllIPv4 = next.Connection.AllIPv4
	dst.Connection.BypassRU = next.Connection.BypassRU
	dst.Connection.BypassGames = next.Connection.BypassGames
	if len(next.Connection.BypassGameIDs) > 0 {
		dst.Connection.BypassGameIDs = append([]string(nil), next.Connection.BypassGameIDs...)
	}
	dst.Connection.Epic = next.Connection.Epic
	dst.Connection.EpicAlways = next.Connection.EpicAlways
	dst.Connection.YouTube = next.Connection.YouTube
	dst.Connection.Discord = next.Connection.Discord
	dst.Connection.BlockQUIC = next.Connection.BlockQUIC
	dst.Connection.DirectSplitTLS = next.Connection.DirectSplitTLS
}

func runAutoSetup(ctx context.Context, k *checker, cur settings, wasOn bool, deps autoSetupDeps, progress autoSetupProgress) (out autoSetupOutcome) {
	migrateLegacyWarp(&cur)
	conflict := ""
	if deps.conflict != nil {
		conflict = deps.conflict()
	}
	skippedConflict := ""
	defer func() {
		if out.res != nil {
			out.res.SkippedConflict = skippedConflict
		}
	}()
	if conflict != "" {
		if !deps.skipConflict {
			msg := fmt.Sprintf("Закройте %s перед автонастройкой", conflict)
			return autoSetupOutcome{
				res: &autoSetupResult{
					Success:      false,
					Conflict:     conflict,
					Headline:     msg,
					SummaryLines: []string{"Обнаружено стороннее ПО, которое может повлиять на замеры. Даже после закрытия окна программа или её служба может работать в фоне."},
					ActionHint:   "Закройте программу перед проверкой. Можно продолжить с конфликтом, но чистый замер не гарантирован.",
				},
			}
		}
		skippedConflict = conflict
		progress("Подготовка", fmt.Sprintf("Конфликт (%s) пропущен — продолжаю проверку…", skippedConflict))
	}

	if wasOn {
		progress("Подготовка", "Временно отключаю только MatchRoute для базового замера…")
		deps.stopEngine()
	}

	ifaceInfo, err := deps.adapterInfo(cur.Adapter)
	if err != nil {
		return autoSetupOutcome{
			res: &autoSetupResult{
				Success:      false,
				Err:          err.Error(),
				Headline:     "Не найден сетевой адаптер",
				SummaryLines: []string{err.Error()},
				ActionHint:   "Проверьте подключение к интернету или выберите адаптер вручную в «Настройках».",
			},
		}
	}

	// Measure direct European Epic ping before full provider check while line is untouched.
	progress("Прямой пинг", "Измеряю базовую задержку до серверов Epic в Европе…")
	var beacons []netip.Addr
	if k != nil {
		k.beacons.Lock()
	}
	beacons = append([]netip.Addr(nil), deps.beacons()...)
	directPingMs := measureDirectBeaconsPing(beacons, deps.pingBeacon)
	if k != nil {
		k.beacons.Unlock()
	}

	// Stage 1: Check provider on raw physical line WITHOUT premature WARP boot.
	progress("Этап 1/3 · Игра напрямую", "Проверяю роутер (NAT), заморозку игрового UDP и подбираю фейк с TTL…")
	directSnap := cur
	directSnap.Connection.Enabled = false
	directSnap.Warp.Enabled = false
	plan, _ := ctx.Value(repairKey{}).(repairPlan)
	prov := plan.prior
	if prov == nil {
		prov = deps.runProvider(directSnap)
	}
	beaconsHit := prov != nil && len(prov.Control) > 0
	directGamePct, directGameNote := scoreDirectGame(prov)

	bestFake, bestTTL := cur.Fake, cur.FakeTTL
	if prov != nil && prov.Recommend != nil {
		bestFake, bestTTL = prov.Recommend.Fake, prov.Recommend.FakeTTL
	}
	if bestTTL < 1 {
		bestTTL = defaultSettings().FakeTTL
	}

	// Stage 2: Check whether services (Epic HTTPS, YouTube, Discord) open directly without VPN.
	progress("Этап 2/3 · Сервисы без ВПН", "Проверяю, открываются ли напрямую Epic, YouTube и Discord…")
	var epicDirect []epicResult
	if prov != nil {
		epicDirect = prov.Epic
	}
	directSvc := deps.directServices(ctx, epicDirect)
	if plan.assets {
		directSvc.repairAssets = true
		progress("Загрузка ресурсов", "Fortnite сообщил о сбое загрузки. Проверяю отдельное подключение для сервисов Epic.")
	}

	// Stage 3: Escalate to VPN when direct game fails (<70%) OR any service is blocked directly.
	work := cur
	work.Connection.GameNode = ""

	work.Fake, work.FakeTTL = bestFake, bestTTL
	var bestVPN *vpnEvalResult
	var tested []vpnEvalResult
	network := networkID(ifaceInfo)
	history := readMatches(matchFile())
	for id, score := range gameScores(history, network, time.Now()) {
		if score.bad >= 2 && score.bad*2 >= score.n {
			if plan.slow == nil {
				plan.slow = map[routeKey]bool{}
			}
			plan.slow[routeKey{network, id}] = true
		}
	}
	ctx = context.WithValue(ctx, repairKey{}, plan)
	if skippedConflict != "" {
		network = ""
	}
	var warpRegErr error
	if len(plan.recent) > 0 {
		plan.failed = make(map[string]bool)
		for key, until := range plan.recent {
			if network == key.network && time.Now().Before(until) {
				plan.failed[key.node] = true
			}
		}
	}

	if plan.failed["direct"] {
		progress("Проверяю ВПН", "Проверяю альтернативу прямому подключению.")
		directGamePct, directGameNote = 0, "исключено из этого подбора"
	}
	needVPN := plan.assets || directGamePct < 70 || len(directSvc.Blocked) > 0
	// Only keep full routing for latency alone when it was already enabled.
	compareLatency := directGamePct >= 70 && directPingMs >= 90 && cur.Connection.tunnelsAllIPv4() && !needVPN && len(plan.failed) == 0
	if (needVPN || compareLatency) && ctx.Err() == nil {
		cands := plan.candidates(deps.listCandidates(ctx, work))
		// Recover a saved standalone node for a repair on the same network.
		// A subscription's removed entries must not be reactivated automatically.
		if last := cur.LastMatch; len(plan.failed) > 0 && network != "" && last != nil && last.Network == network && !plan.failed[last.Node] && last.Node != "" && last.Node != "warp" && last.Rules.GameNode == "" && last.Rules.tunnelsAllIPv4() && last.Standalone {
			saved := settings{}
			if last.apply(&saved) == nil && gameRouteID(saved) == last.Node {
				exists := false
				for _, cand := range cands {
					if routeID(cand.conn) == last.Node {
						exists = true
						break
					}
				}
				if !exists {
					cands = append(cands, profileCheckCandidate{label: "Последний успешный матч", conn: saved.Connection})
				}
			}
		}
		if needVPN && len(cands) == 0 && !work.Warp.ready() && !plan.failed["warp"] && deps.registerWarp != nil {
			progress("Этап 3/3 · Ключ WARP", "Готовых профилей нет — автоматически регистрирую бесплатный ключ WARP…")
			ws, rerr := deps.registerWarp(work.Warp)
			if rerr == nil && ws.ready() {
				ws.Enabled = false
				work.Warp = ws
				if deps.saveWarp != nil {
					deps.saveWarp(ws)
				}
				cands = plan.candidates(deps.listCandidates(ctx, work))
			} else {
				warpRegErr = rerr
			}
		}

		hints := cur.RouteHints
		var preferredGameRoute string
		if network != "" {
			if id := provenHint(history, network, time.Now()); id != "" && !plan.failed[id] && !plan.slow[routeKey{network, id}] {
				hints = rememberRoute(hints, network, id)
				if !plan.assets && (directGamePct < 70 || compareLatency) {
					preferredGameRoute = id
				}
				progress("История", "Сначала проверяю узел с измеренной связью в нескольких недавних матчах")
			}
		}
		evaluate := func(probeCtx context.Context, cand profileCheckCandidate) vpnEvalResult {
			if len(plan.failed) > 0 && modeFor(probeCtx) == quickSearch {
				probeCtx = context.WithValue(probeCtx, searchKey{}, extendedSearch)
			}
			eval := deps.evalVPN(probeCtx, work, ifaceInfo.Alias, cand, beacons, directSvc)
			eval.slowInGame = plan.slowNode(network, cand)
			if cand.conn.Protocol == "warp" {
				applyAdaptiveWarp(&work.Warp, eval)
			}
			return eval
		}
		searchScore := directGamePct
		if compareLatency {
			searchScore = min(searchScore, 89) // require a game probe even for a healthy direct connection
			ctx = context.WithValue(ctx, latencyProbeKey{}, directPingMs)
			progress("Сравниваю задержку", "Сравниваю прямое подключение и сохранённые маршруты до одного сервера Epic.")
		}
		tested = searchAutomatically(ctx, cands, hints, network, searchScore, directSvc, progress, evaluate)
		bestVPN = bestGameRoute(tested, preferredGameRoute, func(v vpnEvalResult) bool {
			return !compareLatency || beatsDirect(v, directPingMs)
		})
		// If saved profiles could not open required services and WARP is not registered yet, auto-register WARP as rescue fallback.
		if needVPN && (bestVPN == nil || !bestVPN.RequiredOK || (directGamePct < 70 && !bestVPN.UDP.OK)) && !work.Warp.ready() && warpRegErr == nil && !plan.failed["warp"] && deps.registerWarp != nil && ctx.Err() == nil {
			progress("Этап 3/3 · Резервный WARP", "Сохранённые профили не подошли — пробую бесплатный ключ WARP…")
			ws, rerr := deps.registerWarp(work.Warp)
			if rerr == nil && ws.ready() {
				ws.Enabled = false
				work.Warp = ws
				if deps.saveWarp != nil {
					deps.saveWarp(ws)
				}
				fallback := searchAutomatically(ctx, []profileCheckCandidate{{label: "WARP", conn: connectionSettings{Protocol: "warp", Enabled: true}}}, nil, "", directGamePct, directSvc, progress, evaluate)
				for _, eval := range fallback {
					tested = append(tested, eval)
					if bestVPN == nil || betterVPNEval(eval, *bestVPN) {
						cp := eval
						bestVPN = &cp
					}
				}
			} else {
				warpRegErr = rerr
			}
		}
	}

	// If the game works directly, prefer a node that actually covers missing services.
	if directGamePct >= 70 && len(directSvc.Blocked) > 0 && bestVPN != nil && bestVPN.checkedServices {
		var web *vpnEvalResult
		for i := range tested {
			c := &tested[i]
			if !c.RequiredOK || (!directSvc.YouTubeOK && !c.youtube) || (!directSvc.DiscordOK && !c.discord) {
				continue
			}
			if web == nil || betterVPNEval(*c, *web) {
				web = c
			}
		}
		if web != nil {
			bestVPN = web
		}
	}
	res, nextSet := decideAutoSetupPlan(work, directPingMs, prov, directGamePct, directGameNote, directSvc, bestVPN, warpRegErr)
	res.TestedNodes = len(tested)
	if plan.assets && res.ChosenMode == "hybrid" && res.Success {
		res.ActionHint = "Сервисы Epic пойдут через выбранный узел. Игра остаётся напрямую. Повторите вход в матч."
	}
	if res.Success && ((res.ChosenMode == "direct" || res.ChosenMode == "hybrid") && directPingMs >= 90 || res.VPNUsed && res.ChosenMode != "hybrid" && res.VPNPingMs >= 90) {
		res.ActionHint += " Регион подбора появится на «Обзоре», когда Fortnite сообщит его."
	}
	for _, service := range epicDirect {
		if service.State != "ok" {
			res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Epic · %s: %s", service.Label, epicStateRU(service)))
		}
	}
	for _, testedNode := range tested {
		if testedNode.slowInGame {
			res.SummaryLines = append(res.SummaryLines, "При подборе учтён пинг от 90 мс на двух этапах Fortnite в этой сети.")
			break
		}
	}
	if bestVPN != nil && bestVPN.UDP.Sent > 0 {
		u := bestVPN.UDP
		res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Игровой UDP · потери %d%% · скачки %d мс · задержка до %d мс по медианам серий", u.LossPct, u.Jitter.Milliseconds(), u.MedianRTT.Milliseconds()))
	}

	if bestVPN != nil && bestVPN.checkedServices {
		res.SummaryLines = append(res.SummaryLines, serviceSummary(*bestVPN))
		if !bestVPN.AllServicesOK {
			res.SummaryLines = append(res.SummaryLines, "Часть дополнительных сервисов через этот узел недоступна.")
		}
		if res.Success && nextSet != nil && nextSet.Connection.tunnelsAllIPv4() {
			splitGameRoute(res, nextSet, *bestVPN, tested)
		}
	}
	if bestVPN != nil {
		res.VPNLossPct = bestVPN.UDP.LossPct
		res.VPNJitterMs = int(bestVPN.UDP.Jitter.Milliseconds())
		res.GameSent, res.GameGot, res.DNSOnly = bestVPN.UDP.Sent, bestVPN.UDP.Got, bestVPN.UDP.DNSUDPOnly
	}
	if res.Success && nextSet != nil && nextSet.Connection.Enabled && bestVPN != nil {
		nextSet.RouteHints = rememberRoute(cur.RouteHints, network, routeID(bestVPN.Candidate.conn))
	}
	if len(plan.failed) > 0 && (!res.Success || nextSet == nil || plan.failed[gameRouteID(*nextSet)]) {
		return autoSetupOutcome{res: &autoSetupResult{Headline: "Другой подходящий маршрут не найден", ActionHint: "Проверьте состояние Fortnite или добавьте другой узел в «Подключениях»."}}
	}
	var alt *vpnEvalResult
	for i := range tested {
		c := &tested[i]
		if !c.RequiredOK || !c.UDP.OK {
			continue
		}
		res.GameNodes++
		if bestVPN != nil && routeID(c.Candidate.conn) != routeID(bestVPN.Candidate.conn) && (alt == nil || betterVPNEval(*c, *alt)) {
			alt = c
		}
	}
	if alt != nil && res.Success && nextSet != nil {
		_, other := decideAutoSetupPlan(work, directPingMs, prov, 0, "", directSvc, alt, nil)
		if other != nil {
			p := captureRoute(*other)
			res.alternate = &p
		}
	}
	if len(tested) > 0 {
		res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Проверено узлов: %d · Epic и игровой UDP прошли: %d", res.TestedNodes, res.GameNodes))
	}
	return autoSetupOutcome{
		res:          res,
		provider:     prov,
		nextSettings: nextSet,
		beaconsHit:   beaconsHit,
	}
}

func measureDirectBeaconsPing(beacons []netip.Addr, pingFn func(netip.Addr) time.Duration) int {
	if len(beacons) == 0 || pingFn == nil {
		return 0
	}
	// Put the fastest responding direct target first for all subsequent tunnel probes.
	type sample struct{ index, ms int }
	ch := make(chan sample, len(beacons))
	for i, addr := range beacons {
		go func() {
			d := pingFn(addr)
			ms := 0
			if d > 0 {
				ms = max(1, int(d.Milliseconds()))
			}
			ch <- sample{i, ms}
		}()
	}
	best := sample{}
	for range beacons {
		r := <-ch
		if r.ms > 0 && (best.ms == 0 || r.ms < best.ms || (r.ms == best.ms && r.index < best.index)) {
			best = r
		}
	}
	beacons[0], beacons[best.index] = beacons[best.index], beacons[0]
	return best.ms
}

func applyAdaptiveWarp(dst *warpSettings, eval vpnEvalResult) {
	if dst == nil {
		return
	}
	if eval.AdaptiveMTU == 1200 || eval.AdaptiveMTU == 1240 {
		dst.MTU = eval.AdaptiveMTU
	}
	if eval.AdaptiveStrong {
		dst.StrongObfuscation = true
	}
	if eval.AdaptiveI1 != "" {
		dst.I1 = eval.AdaptiveI1
	}
}

func looksRussianExitLabel(label string) bool {
	s := strings.ToLower(strings.TrimSpace(label))
	if s == "" {
		return false
	}
	// Relay nodes ("RU -> DE") can still exit outside Russia.
	if strings.Contains(label, "->") || strings.Contains(label, "→") {
		return false
	}
	if strings.Contains(label, "🇷🇺") {
		return true
	}
	for _, kw := range []string{"росси", "russia", "москв", "moscow", "петербург", "спб", "spb", "екатеринбург", "новосибирск", "казань"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func prioritizeAutoCandidates(cands []profileCheckCandidate) []profileCheckCandidate {
	if len(cands) == 0 {
		return nil
	}
	var preferredReachable, ruReachable, warpList, unreachable []profileCheckCandidate
	for _, c := range cands {
		switch {
		case c.conn.Protocol == "warp":
			warpList = append(warpList, c)
		case c.ping > 0:
			if looksRussianExitLabel(c.label) {
				ruReachable = append(ruReachable, c)
			} else {
				preferredReachable = append(preferredReachable, c)
			}
		default:
			unreachable = append(unreachable, c)
		}
	}
	var out []profileCheckCandidate
	fastCustom := min(6, len(preferredReachable))
	out = append(out, preferredReachable[:fastCustom]...)
	out = append(out, warpList...)
	if len(preferredReachable) > fastCustom {
		rem := min(2, len(preferredReachable)-fastCustom)
		out = append(out, preferredReachable[fastCustom:fastCustom+rem]...)
	}
	if len(preferredReachable) == 0 && len(ruReachable) > 0 {
		rem := min(2, len(ruReachable))
		out = append(out, ruReachable[:rem]...)
	}
	if len(out) == 0 || (len(preferredReachable) == 0 && len(ruReachable) == 0 && len(warpList) == 0) {
		rem := min(2, len(unreachable))
		out = append(out, unreachable[:rem]...)
	}
	return out
}

func scoreDirectGame(r *checkResult) (int, string) {
	if r == nil || r.Freeze == "no_reply" {
		return 0, "маяки Epic напрямую не отвечают"
	}
	switch r.Freeze {
	case "unclear":
		if r.PortKept == "yes" {
			return 40, "ответов маяков недостаточно, но роутер держит порт"
		}
		return 20, "ответов маяков недостаточно и поведение NAT неясно"
	case "no":
		pct := 100
		reasons := []string{"заморозки на маяках нет"}
		switch r.PortKept {
		case "no":
			pct -= 25
			reasons = append(reasons, "роутер/провайдер меняет порт")
		case "unknown":
			pct -= 15
			reasons = append(reasons, "сохранение порта не подтверждено")
		default:
			reasons = append(reasons, "порт сохраняется")
		}
		if r.Loss >= 20 {
			pct -= 25
			reasons = append(reasons, fmt.Sprintf("потери %d%%", r.Loss))
		} else if r.Loss > 0 {
			pct -= 10
		}
		if r.Fake == "kills" && r.Recommend == nil {
			pct -= 30
			reasons = append(reasons, "текущий фейк мешает потокам")
		}
		return max(10, min(100, pct)), strings.Join(reasons, ", ")
	case "yes":
		switch r.Fake {
		case "works":
			pct := 100
			reasons := []string{"фейк снимает заморозку (2 полные серии)"}
			switch r.PortKept {
			case "no":
				pct -= 25
				reasons = append(reasons, "но роутер/NAT меняет порт")
			case "unknown":
				pct -= 10
			}
			if r.Loss >= 20 {
				pct -= 20
				reasons = append(reasons, fmt.Sprintf("потери %d%%", r.Loss))
			} else if r.Loss > 0 {
				pct -= 10
			}
			return max(15, min(100, pct)), strings.Join(reasons, ", ")
		case "partial":
			pct := 70
			reasons := []string{"часть проб с фейком прошла"}
			if r.PortKept == "no" {
				pct -= 30
				reasons = append(reasons, "порт меняется")
			} else if r.Loss >= 20 {
				pct -= 15
			}
			return max(15, pct), strings.Join(reasons, ", ")
		case "kills", "fails":
			if r.PortKept == "yes" {
				return 35, "фейк не снял заморозку, но роутер держит порт (возможен перебор портов)"
			}
			return 10, "заморозка не снимается и порт меняется — напрямую вероятен отказ"
		default:
			if r.PortKept == "yes" {
				return 45, "поведение фейка неясно, но роутер держит порт"
			}
			return 25, "поведение фейка неясно"
		}
	default:
		return 25, "результат прямой проверки неполный"
	}
}

func resolveDirectServiceIP(ctx context.Context, host string) netip.Addr {
	if ip := publicLookup(host); ip.IsValid() {
		return ip
	}
	cctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	ips, _ := net.DefaultResolver.LookupNetIP(cctx, "ip4", host)
	for _, ip := range ips {
		if ip = ip.Unmap(); vpn.IsRoutableIPv4(ip) && !geo.IsFakeIP(ip) {
			return ip
		}
	}
	return netip.Addr{}
}

func probeDirectHTTPS(ctx context.Context, host, path string, allowEpic bool) bool {
	ip := resolveDirectServiceIP(ctx, host)
	if !ip.IsValid() {
		return false
	}
	tr := &http.Transport{DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
		cctx, cancel := context.WithTimeout(dctx, 3500*time.Millisecond)
		defer cancel()
		return wnet.DialTCP(cctx, netip.AddrPortFrom(ip, 443))
	}}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	resp, err := cl.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status < 200 || status >= 300 {
		if !allowEpic || (status != http.StatusBadRequest && status != http.StatusUnauthorized && status != http.StatusNotFound) {
			return false
		}
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 128<<10))
	return err == nil
}

func checkDirectServices(parent context.Context, epicResults []epicResult) directServicesReport {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()

	var (
		wg        sync.WaitGroup
		epicOK    = len(epicResults) > 0 && len(epicBlocked(epicResults)) == 0
		youtubeOK bool
		discordOK bool
	)
	if len(epicResults) == 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			epicOK = probeDirectHTTPS(ctx, "account-public-service-prod.ol.epicgames.com", "/account/api/oauth/verify", true) &&
				probeDirectHTTPS(ctx, "fortnite-matchmaking-public-service-live-eu.ol.epicgames.com", "/", true)
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		youtubeOK = probeDirectHTTPS(ctx, "www.youtube.com", "/robots.txt", false) &&
			probeDirectHTTPS(ctx, "i.ytimg.com", "/vi/jNQXAC9IVRw/hqdefault.jpg", false)
	}()
	go func() {
		defer wg.Done()
		discordOK = probeDirectHTTPS(ctx, "discord.com", "/api/v10/gateway", false)
	}()
	wg.Wait()

	var blocked []string
	if !epicOK {
		if list := epicBlocked(epicResults); len(list) > 0 {
			blocked = append(blocked, "Epic ("+strings.Join(list, ", ")+")")
		} else {
			blocked = append(blocked, "Epic")
		}
	}
	if !youtubeOK {
		blocked = append(blocked, "YouTube")
	}
	if !discordOK {
		blocked = append(blocked, "Discord")
	}
	return directServicesReport{
		EpicOK:    epicOK,
		YouTubeOK: youtubeOK,
		DiscordOK: discordOK,
		Blocked:   blocked,
	}
}

func (out *vpnEvalResult) collectWarpAttempt(current warpSettings, w *warpTunnel) {
	if w == nil {
		return
	}
	attempt := w.attempt
	if current.MTU == 0 && (attempt.mtu == 1200 || attempt.mtu == 1240) {
		out.AdaptiveMTU = attempt.mtu
	}
	if !current.StrongObfuscation && attempt.strong {
		out.AdaptiveStrong = true
	}
	if current.I1 == "" && attempt.i1 != "" {
		out.AdaptiveI1 = attempt.i1
	}
}

func evaluateVPNCandidate(parent context.Context, s settings, iface string, cand profileCheckCandidate, beacons []netip.Addr, directSvc directServicesReport) vpnEvalResult {
	out := vpnEvalResult{Candidate: cand, HandshakePing: cand.ping}
	timeout := 45 * time.Second
	if cand.conn.Protocol == "warp" {
		timeout = 75 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	router, measuredPing, cleanup, failMsg := openCandidateRouter(ctx, s, iface, cand.conn, 5)
	if failMsg != "" {
		out.ConnectErr = failMsg
		return out
	}
	defer cleanup()
	if measuredPing > 0 {
		out.HandshakePing = measuredPing
	}
	if cand.conn.Protocol == "warp" && router.native != nil && router.native.net != nil && router.native.bind != nil {
		// Propagate proven adaptive WARP settings (MTU/strong obfuscation/I1 decoy) so normal starts reuse them immediately.
		// If a remembered attempt failed, the returned tunnel can belong to
		// another attempt. The cache is not evidence of this probe's settings.
		out.collectWarpAttempt(s.Warp, router.native)
	}

	requiredProbes := []profileProbe{
		{"Fortnite", "https://fortnite-matchmaking-public-service-live-eu.ol.epicgames.com/", true},
		{"Epic вход", "https://account-public-service-prod.ol.epicgames.com/account/api/oauth/verify", true},
	}
	if failed := runRouterHTTPProbes(ctx, router, requiredProbes); failed != "" {
		out.FailedService = failed
		return out
	}
	out.RequiredOK = true
	out.UDP = probeTunnelGameUDP(ctx, router, beacons)
	out.checkedServices = true
	out.youtube = runRouterHTTPProbes(ctx, router, []profileProbe{
		{"YouTube", "https://www.youtube.com/robots.txt", false},
		{"YouTube CDN", "https://i.ytimg.com/vi/jNQXAC9IVRw/hqdefault.jpg", false},
	}) == ""
	out.discord = runRouterHTTPProbes(ctx, router, []profileProbe{{"Discord", "https://discord.com/api/v10/gateway", false}}) == ""
	out.AllServicesOK = out.youtube && out.discord
	return out
}

func probeTunnelGameUDP(parent context.Context, router *connectionRouter, beacons []netip.Addr) tunnelUDPReport {
	if router == nil {
		return tunnelUDPReport{}
	}
	if len(beacons) == 0 {
		for _, ip := range beaconFallback {
			if addr, err := netip.ParseAddr(ip); err == nil {
				beacons = append(beacons, addr)
			}
		}
	}
	best := tunnelUDPReport{}
	limit := min(modeFor(parent).plan().beacons, len(beacons))
	for i := 0; i < limit; i++ {
		rep := probeTunnelUDPBeacon(parent, router, beacons[i])
		rep.primary = i == 0
		if best.Sent == 0 || rep.Got > best.Got || (rep.Got == best.Got && rep.MedianRTT > 0 && (best.MedianRTT == 0 || rep.MedianRTT < best.MedianRTT)) {
			best = rep
		}
		if rep.OK {
			return rep
		}
		if rep.Cutoff >= qos.Pkts {
			return rep
		}
	}
	if best.Got == 0 {
		best.DNSUDPOnly = checkProfileUDP(parent, router)
	}
	return best
}

func probeTunnelUDPBeacon(parent context.Context, router *connectionRouter, beacon netip.Addr) tunnelUDPReport {
	rounds := modeFor(parent).plan().rounds
	ctx, cancel := context.WithTimeout(parent, time.Duration(3+2*rounds)*time.Second)
	defer cancel()

	dialCtx, dialCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	conn, err := router.dial(dialCtx, netip.AddrPortFrom(beacon, qos.EchoPort), true)
	dialCancel()
	if err != nil {
		return tunnelUDPReport{}
	}
	defer conn.Close()
	return probeSeries(ctx, conn, rounds)
}

func probeUDPConn(ctx context.Context, conn net.Conn) tunnelUDPReport {
	const (
		totalPkts = qos.Pkts
		pktGap    = 25 * time.Millisecond
		tailWait  = 450 * time.Millisecond
	)
	// Even a transport that ignores deadlines must not hold setup forever.
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	stopWatch := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopWatch()

	var tag [2]byte
	_, _ = rand.Read(tag[:])
	sentAt := make([]time.Time, totalPkts)
	rtts := make([]time.Duration, 0, totalPkts)
	var echoes qos.Echoes
	sent := 0
	var mu sync.Mutex
	doneRead := make(chan struct{})

	go func() {
		defer close(doneRead)
		buf := make([]byte, 2048)
		for {
			n, rerr := conn.Read(buf)
			if rerr != nil {
				return
			}
			now := time.Now()
			mu.Lock()
			if n >= 4 && buf[0] == tag[0] && buf[1] == tag[1] {
				seq := int(binary.BigEndian.Uint16(buf[2:4]))
				if seq < totalPkts && !sentAt[seq].IsZero() && echoes&(1<<seq) == 0 {
					echoes.Record(tag, buf[:n])
					rtts = append(rtts, max(time.Millisecond, now.Sub(sentAt[seq])))
				}
			}
			mu.Unlock()
		}
	}()

sendLoop:
	for seq := 0; seq < totalPkts; seq++ {
		if ctx.Err() != nil {
			break
		}
		if seq > 0 {
			select {
			case <-ctx.Done():
				break sendLoop
			case <-time.After(pktGap):
			}
		}
		mu.Lock()
		sentAt[seq] = time.Now()
		mu.Unlock()
		pkt := qos.Packet(tag, seq)
		if n, werr := conn.Write(pkt); werr != nil || n != len(pkt) {
			break
		}
		sent++
	}
	if sent == 0 || conn.SetReadDeadline(time.Now().Add(tailWait)) != nil {
		_ = conn.Close()
	}
	<-doneRead

	mu.Lock()
	echoes &= (1 << sent) - 1
	raw := echoes.Result()
	last := echoes.Last()
	samples := append([]time.Duration(nil), rtts...)
	mu.Unlock()

	got := qos.Got(raw)
	lossPct := (sent - got) * 100 / max(1, sent)
	cutoff := 0
	if sent == totalPkts && got < qos.PassMin && last > 0 && got == last {
		cutoff = last
	}
	var median, jitter time.Duration
	if len(samples) > 0 {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		median = samples[len(samples)/2]
		hi := samples[len(samples)-1]
		if len(samples) >= 5 {
			hi = samples[len(samples)-2]
		}
		if hi > median {
			jitter = hi - median
		}
	}
	return tunnelUDPReport{
		OK:        sent == totalPkts && ctx.Err() == nil && qos.Passed(raw) && cutoff == 0,
		Got:       got,
		Sent:      sent,
		Cutoff:    cutoff,
		MedianRTT: median,
		Jitter:    jitter,
		LossPct:   lossPct,
	}
}

func betterVPNEval(a, b vpnEvalResult) bool {
	if a.RequiredOK != b.RequiredOK {
		return a.RequiredOK
	}
	if a.UDP.OK != b.UDP.OK {
		return a.UDP.OK
	}
	if a.UDP.DNSUDPOnly != b.UDP.DNSUDPOnly && !a.UDP.OK {
		return a.UDP.DNSUDPOnly
	}
	if a.UDP.OK {
		if (a.UDP.MedianRTT > 0) != (b.UDP.MedianRTT > 0) {
			return a.UDP.MedianRTT > 0
		}
		if (a.UDP.LossPct > 5) != (b.UDP.LossPct > 5) {
			return a.UDP.LossPct <= 5
		}
		if gameCost(a) != gameCost(b) {
			return gameCost(a) < gameCost(b)
		}
	}
	if a.AllServicesOK != b.AllServicesOK {
		return a.AllServicesOK
	}
	pa, pb := a.EffectivePingMs(), b.EffectivePingMs()
	return pa > 0 && (pb <= 0 || pa < pb)
}

// Compare percentages, since longer probes send more packets.
func gameCost(v vpnEvalResult) int {
	score := v.EffectivePingMs() + int(v.UDP.Jitter.Milliseconds()/2) + 5*v.UDP.LossPct
	if v.slowInGame {
		score += 25
	}
	if !v.AllServicesOK {
		score += 8
	}
	return score
}

func decideAutoSetupPlan(base settings, directPingMs int, prov *checkResult, directGamePct int, directGameNote string, directSvc directServicesReport, vpnBest *vpnEvalResult, warpRegErr error) (*autoSetupResult, *settings) {
	next := base
	next.Warp.Enabled = false
	res := &autoSetupResult{
		DirectGamePct:    directGamePct,
		DirectPingMs:     directPingMs,
		DirectServicesOK: !directSvc.repairAssets && len(directSvc.Blocked) == 0,
		BlockedServices:  append([]string(nil), directSvc.Blocked...),
		WinningFake:      base.Fake,
		WinningTTL:       base.FakeTTL,
	}

	fakeDesc := "без фейка"
	if base.Fake != "" {
		fakeDesc = fmt.Sprintf("%s, TTL %d", fakes.Label(base.Fake), base.FakeTTL)
	}
	res.SummaryLines = append(res.SummaryLines, autoSetupDirectPingLine(directPingMs))
	res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Игра вне ВПН MatchRoute: %d%% (%s · %s)", directGamePct, directGameNote, fakeDesc))
	status := func(ok bool) string {
		if ok {
			return "доступен"
		}
		return "нет ответа"
	}
	res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Вне ВПН MatchRoute · Epic: %s · YouTube CDN: %s · Discord API: %s", status(directSvc.EpicOK), status(directSvc.YouTubeOK), status(directSvc.DiscordOK)))
	if len(directSvc.Blocked) == 0 {
		res.SummaryLines = append(res.SummaryLines, "Проверка сайтов не измеряет голос и потоковое видео.")
	} else {
		res.SummaryLines = append(res.SummaryLines, "Вне ВПН MatchRoute не открылись: "+strings.Join(directSvc.Blocked, ", ")+".")
	}

	// Case 1: Direct game >= 70% AND all services open cleanly without VPN.
	keepFast := !directSvc.repairAssets && directGamePct >= 70 && len(directSvc.Blocked) == 0 && base.Connection.tunnelsAllIPv4() && directPingMs >= 90 && vpnBest != nil && beatsDirect(*vpnBest, directPingMs)
	if directGamePct >= 70 && len(directSvc.Blocked) == 0 && !keepFast && !directSvc.repairAssets {
		next.Connection.Enabled = false
		if next.Connection.Protocol == "" {
			next.Connection.Protocol = "off"
		}
		res.Success = true
		res.ChosenMode = "direct"
		res.ReadyPct = directGamePct
		res.Headline = "Игра вне ВПН MatchRoute · проверка сети пройдена"
		res.SummaryLines = append(res.SummaryLines, "Режим: игра вне ВПН MatchRoute («"+fakeDesc+"»).")
		if directGamePct < 90 {
			res.ActionHint = "Роутер или провайдер меняет порт — если в матч не пустит, добавьте ВПН в «Подключениях»."
		} else {
			res.ActionHint = "Можно запускать Fortnite."
		}
		return res, &next
	}

	applyVPN := func(v vpnEvalResult, allIPv4 bool) {
		res.VPNUsed = true
		res.VPNLabel = v.Candidate.label
		res.VPNProtocol = v.Candidate.conn.Protocol
		res.VPNPingMs = v.EffectivePingMs()
		if v.UDP.Sent > 0 {
			res.VPNUDPPct = v.UDP.Got * 100 / v.UDP.Sent
		}
		res.VPNLossPct = v.UDP.LossPct
		res.VPNJitterMs = int(v.UDP.Jitter.Milliseconds())
		res.VPNServicesOK = v.RequiredOK

		next.Connection.Enabled = true
		next.Connection.Protocol = v.Candidate.conn.Protocol
		next.Connection.Config = v.Candidate.conn.Config
		next.Connection.Final = v.Candidate.conn.Final
		next.Connection.SourceText = v.Candidate.conn.SourceText
		if v.Candidate.conn.Subscription != nil {
			next.Connection.Subscription = cloneSubscription(v.Candidate.conn.Subscription)
		}
		next.Connection.BlockQUIC = true
		next.Connection.Epic = true

		if allIPv4 {
			next.Connection.AllIPv4 = true
			next.Connection.BypassRU = true
			next.Connection.BypassGames = false
			next.Connection.EpicAlways = true
			if len(next.Connection.BypassGameIDs) == 0 {
				next.Connection.BypassGameIDs = []string{"fortnite"}
			}
		} else {
			next.Connection.AllIPv4 = false
			next.Connection.BypassGames = false
			next.Connection.DirectSplitTLS = true
			next.Connection.EpicAlways = directSvc.repairAssets || !directSvc.EpicOK
			if directSvc.repairAssets || !directSvc.EpicOK || directGamePct < 70 {
				next.Connection.EpicIslands = true
			}
			next.Connection.YouTube = (!directSvc.YouTubeOK && (!v.checkedServices || v.youtube)) || next.Connection.YouTube
			next.Connection.Discord = (!directSvc.DiscordOK && (!v.checkedServices || v.discord)) || next.Connection.Discord
		}
	}

	vpnSummaryLine := func(v vpnEvalResult) string {
		pStr := "пинг не измерен"
		if ms := v.EffectivePingMs(); ms > 0 {
			pStr = fmt.Sprintf("пинг до Epic ~%d мс", ms)
		}
		udpStr := "игровой UDP не измерен"
		if v.UDP.Sent > 0 {
			udpStr = fmt.Sprintf("UDP %d/%d", v.UDP.Got, v.UDP.Sent)
			if v.UDP.LossPct > 0 {
				udpStr += fmt.Sprintf(", потери %d%%", v.UDP.LossPct)
			}
			if v.UDP.Jitter >= 40*time.Millisecond {
				udpStr += fmt.Sprintf(", скачки +%d мс", v.UDP.Jitter.Milliseconds())
			}
		}
		if v.UDP.DNSUDPOnly {
			udpStr += ", отвечает только DNS"
		} else if v.UDP.Cutoff > 0 {
			udpStr += fmt.Sprintf(", обрыв после %d", v.UDP.Cutoff)
		}
		return fmt.Sprintf("Проверен ВПН «%s»: %s (%s).", v.Candidate.label, pStr, udpStr)
	}

	vpnUsable := vpnBest != nil && vpnBest.RequiredOK

	// Case 2 & 3: VPN evaluated and works for services.
	if vpnUsable {
		vpnIsFastAndClean := vpnBest.UDP.OK && vpnBest.UDP.LossPct <= 5 && vpnBest.UDP.Jitter < 60*time.Millisecond &&
			vpnBest.EffectivePingMs() > 0 && vpnBest.EffectivePingMs() <= 105 &&
			(directPingMs == 0 || vpnBest.EffectivePingMs() <= directPingMs+10)

		// Decide whether Fortnite game traffic itself should go direct (hybrid) or through VPN (vpn_all).
		useAllIPv4 := keepFast || directGamePct < 70 || (!directSvc.repairAssets && directGamePct < 90 && vpnIsFastAndClean)

		if !useAllIPv4 {
			applyVPN(*vpnBest, false)
			res.Success = true
			res.ChosenMode = "hybrid"
			res.ReadyPct = directGamePct
			missing := vpnBest.checkedServices && ((!directSvc.DiscordOK && !vpnBest.discord) || (!directSvc.YouTubeOK && !vpnBest.youtube))
			res.OfferGameVPN = vpnBest.UDP.OK
			res.SummaryLines = append(res.SummaryLines, vpnSummaryLine(*vpnBest))
			res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Режим: игра вне ВПН MatchRoute (%s), выбранные сервисы — через «%s».", fakeDesc, vpnBest.Candidate.label))
			res.Headline = fmt.Sprintf("Игра вне ВПН MatchRoute · сервисы через %s", vpnBest.Candidate.label)
			if missing {
				res.Headline = "Игра вне ВПН MatchRoute · часть сайтов недоступна"
				res.ActionHint = "Для недоступных сервисов можно добавить другое подключение."
				if directSvc.EpicOK && !((!directSvc.DiscordOK && vpnBest.discord) || (!directSvc.YouTubeOK && vpnBest.youtube)) {
					res.VPNUsed = false
					res.NeedsCustomVPN = true
					res.Success = false
					return res, nil
				}
				return res, &next
			}
			if directGamePct < 90 && res.OfferGameVPN {
				res.ActionHint = "Если на этом провайдере не пустит в матч — нажмите ниже «Переключить игру в ВПН»."
			} else {
				res.ActionHint = "Для игры выбран маршрут вне ВПН MatchRoute."
			}
			return res, &next
		}

		if !vpnBest.UDP.OK {
			res.ChosenMode = "blocked"
			res.NeedsCustomVPN = true
			res.Headline = "Игровой UDP через ВПН не подтверждён"
			res.SummaryLines = append(res.SummaryLines, vpnSummaryLine(*vpnBest))
			res.ActionHint = "Сервисы доступны. Настройки не изменены. Проверьте другой узел или добавьте профиль."
			return res, nil
		}
		applyVPN(*vpnBest, true)
		vpnScore := max(75, 100-min(25, vpnBest.UDP.LossPct*2))
		res.Success = true
		res.ChosenMode = "vpn_all"
		res.ReadyPct = vpnScore
		res.OfferDirectGame = directGamePct >= 40
		res.SummaryLines = append(res.SummaryLines, vpnSummaryLine(*vpnBest))
		res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Режим: «Всё в ВПН + обход РФ» через «%s» (.ru, банки и VK открываются напрямую).", vpnBest.Candidate.label))
		res.Headline = fmt.Sprintf("Проверка игрового UDP пройдена через %s", vpnBest.Candidate.label)
		if vpnBest.UDP.LossPct >= 15 || res.VPNPingMs >= 130 {
			res.ActionHint = "ВПН работает, но задержка повышена. Если у вас есть свой быстрый ключ VLESS/AWG — добавьте его в «Подключениях»."
		} else {
			res.ActionHint = "Игра и сервисы пойдут через ВПН с исключениями для российских сайтов."
		}
		return res, &next
	}

	if directSvc.repairAssets && directGamePct >= 70 {
		res.Headline = "Не удалось подобрать подключение для загрузки ресурсов"
		res.ActionHint = "Настройки сохранены без изменений. Проверьте файлы Fortnite в Epic Games Launcher."
		return res, nil
	}
	// Case 4: Direct game >= 70%, services blocked, AND no VPN connected.
	if directGamePct >= 70 {
		next.Connection.Enabled = false
		res.Success = directSvc.EpicOK
		res.ChosenMode = "partial_direct"
		res.ReadyPct = min(directGamePct, 75)
		res.NeedsCustomVPN = true
		whyVPN := "подходящий ВПН не найден"
		if warpRegErr != nil {
			whyVPN = "не удалось получить ключ WARP"
		} else if vpnBest != nil && vpnBest.ConnectErr != "" {
			whyVPN = vpnBest.ConnectErr
		}
		res.SummaryLines = append(res.SummaryLines, "ВПН для сервисов не подключился: "+whyVPN+".")
		res.Headline = "Часть сервисов недоступна"
		res.ActionHint = "Матчи напрямую могут работать, но для Epic/YouTube/Discord добавьте свой ключ VLESS или AmneziaWG во вкладке «Подключения»."
		return res, &next
	}

	// Case 4b: Partial direct fake passed (40–69%) with Epic reachable directly, and no VPN connected.
	// Enable the direct game-only route so players can still try matches in one click instead of stopping at "blocked".
	if directGamePct >= 40 && directSvc.EpicOK && !directSvc.repairAssets && base.Fake != "" {
		next.Connection.Enabled = false
		res.Success = true
		res.ChosenMode = "partial_direct"
		res.ReadyPct = directGamePct
		res.NeedsCustomVPN = true
		whyVPN := "подходящий ВПН не найден"
		if warpRegErr != nil {
			whyVPN = "не удалось получить ключ WARP"
		} else if vpnBest != nil && vpnBest.ConnectErr != "" {
			whyVPN = vpnBest.ConnectErr
		}
		res.SummaryLines = append(res.SummaryLines, "ВПН для сервисов не подключился: "+whyVPN+".")
		res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Включён игровой режим вне ВПН MatchRoute (%s).", fakeDesc))
		res.Headline = "Игра напрямую включена · часть сайтов недоступна"
		res.ActionHint = "Пробуйте вход в матч на прямом маршруте. Для YouTube, Discord или если не пустит в матч — добавьте ключ VLESS, Hysteria 2 или AmneziaWG в «Подключениях»."
		return res, &next
	}

	// Case 5: Neither direct game nor any VPN passed.
	res.Success = false
	res.ChosenMode = "blocked"
	res.ReadyPct = directGamePct
	res.NeedsCustomVPN = true
	if warpRegErr != nil {
		res.SummaryLines = append(res.SummaryLines, "Автоматически получить ключ WARP не удалось.")
	} else if vpnBest != nil && vpnBest.ConnectErr != "" {
		res.SummaryLines = append(res.SummaryLines, "Проверенный ВПН не подключился: "+vpnBest.ConnectErr+".")
	} else if vpnBest != nil && vpnBest.FailedService != "" {
		res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("ВПН «%s» не открыл %s.", vpnBest.Candidate.label, vpnBest.FailedService))
	}
	res.Headline = "Рабочий маршрут не найден"
	res.ActionHint = "Добавьте рабочий ключ VLESS, Hysteria 2 или AmneziaWG во вкладке «Подключения» и повторите автонастройку."
	return res, nil
}

func switchAutoSetupGameRoute(ctl *controller, gameThroughVPN bool, fake string, fakeTTL int) error {
	if ctl == nil {
		return errors.New("контроллер недоступен")
	}
	err := ctl.updateRoute(func(s *settings) error {
		migrateLegacyWarp(s)
		if !s.Connection.Enabled || s.Connection.Protocol == "" || s.Connection.Protocol == "off" {
			return errors.New("сначала выберите WARP или свой ВПН во вкладке «Подключения»")
		}
		if fakeTTL >= 1 {
			s.Fake = fake
			s.FakeTTL = fakeTTL
		}
		s.Connection.BlockQUIC = true
		s.Connection.Epic = true
		s.Connection.GameNode = ""
		if gameThroughVPN {
			s.Connection.AllIPv4 = true
			s.Connection.BypassRU = true
			s.Connection.BypassGames = false
			s.Connection.EpicAlways = true
		} else {
			s.Connection.AllIPv4 = false
			s.Connection.BypassGames = false
			s.Connection.DirectSplitTLS = true
			s.Connection.YouTube = true
			s.Connection.Discord = true
		}
		return nil
	})
	return err
}
