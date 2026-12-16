package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"golang.org/x/net/dns/dnsmessage"
)

type profileTargets struct {
	fortnite, youtube, discord, allIPv4, bypassGames bool
}

type profileCheckCandidate struct {
	label string
	conn  connectionSettings
	ping  time.Duration
}

type profileCheckResult struct {
	message string
	profile *profileCheckCandidate
	before  settings
	targets profileTargets
}

func pingCandidateRTT(ctx context.Context, conn connectionSettings) time.Duration {
	if conn.Protocol == "off" || conn.Protocol == "warp" || len(conn.Config) == 0 {
		return 0
	}
	cctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	d, err := measureProfilePingFunc(cctx, conn.Protocol, conn.Config, conn.Final)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// Prefer reachable candidates with the lowest measured ping, keeping WARP and current config in the pool.
func profileCheckCandidates(s settings) []profileCheckCandidate {
	return profileCheckCandidatesWithContext(context.Background(), s, true)
}

func profileCheckCandidatesWithContext(ctx context.Context, s settings, probePings bool) []profileCheckCandidate {
	return collectProfileCandidates(ctx, s, probePings, 6, true)
}

// collectProfileCandidates builds and optionally ping-ranks VPN/WARP candidates.
// When warpWeighted is true, WARP uses a synthetic 80 ms rank so fast custom nodes run first;
// when false, reachable custom nodes under 140 ms always precede WARP.
func collectProfileCandidates(ctx context.Context, s settings, probePings bool, limit int, warpWeighted bool) []profileCheckCandidate {
	var rawList []profileCheckCandidate
	seen := func(conn connectionSettings) bool {
		for _, c := range rawList {
			if c.conn.Protocol == conn.Protocol && c.conn.Final == conn.Final && bytes.Equal(c.conn.Config, conn.Config) {
				return true
			}
		}
		return false
	}
	add := func(label string, conn connectionSettings) {
		if seen(conn) {
			return
		}
		conn.Enabled = true
		if conn.validate() == nil {
			rawList = append(rawList, profileCheckCandidate{label: label, conn: conn})
		}
	}
	if s.Connection.Protocol != "off" && s.Connection.Protocol != "warp" && len(s.Connection.Config) > 0 {
		add("Текущий профиль", s.Connection)
	}
	if s.Warp.ready() {
		add("WARP", connectionSettings{Protocol: "warp"})
	}
	if sub := s.Connection.Subscription; sub != nil {
		for i, node := range sub.Nodes {
			// Keep the stored list read-only. The selected ID is changed on a shallow copy;
			// the controller takes its own copy when applying a match.
			choice := *sub
			choice.Selected = node.ID
			label := fmt.Sprintf("Сервер подписки №%d", i+1)
			if clean, _ := vpn.DisplayNodeName(node.Name); clean != "" {
				label = clean
			}
			add(label, connectionSettings{
				Protocol: node.Protocol, Config: node.Config, SourceText: sub.URL, Subscription: &choice,
			})
		}
	}
	if len(rawList) == 0 {
		return nil
	}
	if probePings {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for i := range rawList {
			if rawList[i].conn.Protocol == "warp" {
				continue
			}
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				rawList[idx].ping = pingCandidateRTT(ctx, rawList[idx].conn)
			}(i)
		}
		wg.Wait()
	}

	sort.SliceStable(rawList, func(i, j int) bool {
		pi, pj := rawList[i].ping, rawList[j].ping
		warpRank := 80 * time.Millisecond
		if !warpWeighted {
			warpRank = 140 * time.Millisecond
		}
		ri := pi
		if rawList[i].conn.Protocol == "warp" {
			ri = warpRank
		}
		rj := pj
		if rawList[j].conn.Protocol == "warp" {
			rj = warpRank
		}
		switch {
		case ri > 0 && rj > 0:
			return ri < rj
		case ri > 0:
			return true
		case rj > 0:
			return false
		default:
			return false
		}
	})
	if limit > 0 && len(rawList) > limit {
		rawList = rawList[:limit]
	}
	return rawList
}

type profileProbe struct {
	service, url string
	allowEpic    bool
}

func (t profileTargets) probes() []profileProbe {
	var probes []profileProbe
	if t.fortnite || t.allIPv4 {
		probes = append(probes, profileProbe{"Fortnite", "https://fortnite-matchmaking-public-service-live-eu.ol.epicgames.com/", true})
	}
	if t.youtube || t.allIPv4 {
		probes = append(probes, profileProbe{"YouTube", "https://www.youtube.com/robots.txt", false},
			profileProbe{"YouTube CDN", "https://i.ytimg.com/vi/jNQXAC9IVRw/hqdefault.jpg", false})
	}
	if t.discord || t.allIPv4 {
		probes = append(probes, profileProbe{"Discord", "https://discord.com/api/v10/gateway", false})
	}
	return probes
}

func checkProfileCandidates(ctx context.Context, s settings, targets profileTargets) profileCheckResult {
	result := profileCheckResult{before: s, targets: targets}
	probes := targets.probes()
	if len(probes) == 0 {
		result.message = "Выберите сервисы для проверки."
		return result
	}
	candidates := profileCheckCandidatesWithContext(ctx, s, true)
	if len(candidates) == 0 {
		result.message = "Сначала получите ключ WARP или сохраните профиль либо подписку во вкладке «Подключения»."
		return result
	}
	iface, err := physical(s.Adapter)
	if err != nil {
		result.message = "Не найден сетевой адаптер для проверки."
		return result
	}
	allWarp := true
	for _, candidate := range candidates {
		if candidate.conn.Protocol != "warp" {
			allWarp = false
		}
		if ctx.Err() != nil {
			break
		}
		failure, measuredPing := checkProfile(ctx, s, iface.Alias, candidate.conn, probes, targets.allIPv4 || targets.discord)
		if failure == "" {
			if measuredPing > 0 {
				candidate.ping = measuredPing
			}
			result.profile = &candidate
			if candidate.ping > 0 {
				result.message = fmt.Sprintf("%s (%d мс) прошёл все выбранные пробы.", candidate.label, max(int64(1), candidate.ping.Milliseconds()))
			} else {
				result.message = candidate.label + " прошёл все выбранные пробы."
			}
			return result
		}
		result.message += fmt.Sprintf("%s — %s.\n", candidate.label, failure)
	}
	result.message += "Подходящий профиль среди проверенных не найден."
	if allWarp && len(candidates) > 0 && ctx.Err() == nil {
		result.message += " Добавьте подписку VLESS или AmneziaWG во вкладке «Подключения»."
	}
	if ctx.Err() != nil {
		result.message += " Время проверки истекло."
	}
	return result
}

func openCandidateRouter(ctx context.Context, s settings, iface string, candidate connectionSettings, maxWarpEndpoints int) (*connectionRouter, time.Duration, func(), string) {
	router := &connectionRouter{settings: candidate, tcp: &tcpRelay{ctx: ctx}}
	var err error
	switch candidate.Protocol {
	case "warp":
		warp := s.Warp.withFake(s)
		warp.ctx = ctx
		warp.maxProbeEndpoints = maxWarpEndpoints
		router.native, err = startWarp(warp)
	case "amneziawg":
		router.native, err = nativeAWGConfig(candidate.Config, s, nil)
	default:
		var tr *connectionTransport
		tr, err = startConnection(ctx, candidate, iface)
		if err == nil && tr != nil {
			router.transport.Store(tr)
		}
	}
	if err != nil {
		if candidate.Protocol == "warp" {
			if errors.Is(err, errWarpExitRegion) {
				return nil, 0, func() {}, "нет разрешённого выхода WARP"
			}
			return nil, 0, func() {}, "WARP не подключился (возможно, провайдер блокирует UDP)"
		}
		return nil, 0, func() {}, "профиль не подключился"
	}
	var measuredPing time.Duration
	if router.native != nil {
		measuredPing = time.Duration(router.native.lastRTT.Load())
	}
	cleanup := func() {
		if router.native != nil {
			router.native.close()
		}
		if tr := router.transport.Load(); tr != nil {
			tr.close()
		}
	}
	return router, measuredPing, cleanup, ""
}

func runRouterHTTPProbes(ctx context.Context, router *connectionRouter, probes []profileProbe) string {
	broker := newWinDNSBroker(router, nil, nil)
	defer broker.closeIdle()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		for _, resolver := range []*vpn.DoHClient{broker.dohPrimary, broker.dohFallback} {
			for _, ip := range resolver.LookupA(ctx, host) {
				if vpn.IsRoutableIPv4(ip) {
					dialCtx, dialCancel := context.WithTimeout(ctx, 3*time.Second)
					conn, dialErr := router.dial(dialCtx, netip.AddrPortFrom(ip, 443), false)
					dialCancel()
					if dialErr == nil {
						return conn, nil
					}
				}
			}
		}
		return nil, errors.New("no service connection")
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	for _, probe := range probes {
		if !probe.check(ctx, client) {
			return probe.service
		}
	}
	return ""
}

func checkProfile(parent context.Context, s settings, iface string, candidate connectionSettings, probes []profileProbe, checkUDP bool) (string, time.Duration) {
	timeout := 45 * time.Second
	if candidate.Protocol == "warp" {
		timeout = 75 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	router, measuredPing, cleanup, failMsg := openCandidateRouter(ctx, s, iface, candidate, 5)
	if failMsg != "" {
		return failMsg, 0
	}
	defer cleanup()
	if failed := runRouterHTTPProbes(ctx, router, probes); failed != "" {
		return failed + " не прошёл проверку HTTPS", measuredPing
	}
	if checkUDP && !checkProfileUDP(ctx, router) {
		return "не прошла проверка UDP", measuredPing
	}
	return "", measuredPing
}

func (p profileProbe) check(ctx context.Context, client *http.Client) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return false
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	status := response.StatusCode
	if status < 200 || status >= 300 {
		if !p.allowEpic || (status != http.StatusBadRequest && status != http.StatusUnauthorized && status != http.StatusNotFound) {
			return false
		}
	}
	_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 128<<10))
	return err == nil
}

func checkProfileUDP(ctx context.Context, router *connectionRouter) bool {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	conn, err := router.dial(ctx, netip.MustParseAddrPort("1.1.1.1:53"), true)
	if err != nil {
		return false
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return false
	}
	const id = 40761
	question := dnsmessage.Question{Name: dnsmessage.MustNewName("example.org."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	query := dnsmessage.Message{Header: dnsmessage.Header{ID: id, RecursionDesired: true}, Questions: []dnsmessage.Question{question}}
	wire, err := query.Pack()
	if err != nil {
		return false
	}
	if _, err := conn.Write(wire); err != nil {
		return false
	}
	var answer [2048]byte
	n, err := conn.Read(answer[:])
	if err != nil || query.Unpack(answer[:n]) != nil {
		return false
	}
	return query.ID == id && query.Response && query.RCode == dnsmessage.RCodeSuccess && len(query.Answers) > 0 &&
		len(query.Questions) == 1 && query.Questions[0] == question
}

func (r profileCheckResult) apply(s *settings) error {
	if r.profile == nil || s.Adapter != r.before.Adapter || !reflect.DeepEqual(s.Connection, r.before.Connection) || !reflect.DeepEqual(s.Warp, r.before.Warp) {
		return errors.New("Профиль или адаптер изменились. Запустите подбор снова.")
	}
	cur, next := s.Connection, r.profile.conn
	cur.Enabled, cur.Protocol, cur.Config, cur.Final = true, next.Protocol, next.Config, next.Final
	cur.SourceText = next.SourceText
	if next.Subscription != nil {
		cur.Subscription = cloneSubscription(next.Subscription)
	}
	cur.Epic = r.targets.fortnite || r.targets.allIPv4
	cur.EpicAlways = cur.Epic
	cur.YouTube = r.targets.youtube || r.targets.allIPv4
	cur.Discord = r.targets.discord || r.targets.allIPv4
	cur.AllIPv4 = r.targets.allIPv4
	cur.BypassGames = r.targets.allIPv4 && r.targets.bypassGames
	if cur.BypassGames && len(cur.BypassGameIDs) == 0 {
		cur.BypassGameIDs = []string{"fortnite"}
	}
	s.Connection = cur
	return nil
}
