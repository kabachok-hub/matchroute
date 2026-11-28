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
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"golang.org/x/net/dns/dnsmessage"
)

type profileTargets struct {
	fortnite, youtube, discord, allIPv4 bool
}

type profileCheckCandidate struct {
	label string
	conn  connectionSettings
}

type profileCheckResult struct {
	message string
	profile *profileCheckCandidate
	before  settings
	targets profileTargets
}

// Prefer the current server, then the saved WARP profile and servers already imported by the user.
func profileCheckCandidates(s settings) []profileCheckCandidate {
	const limit = 6
	var out []profileCheckCandidate
	add := func(label string, conn connectionSettings) {
		for _, c := range out {
			if c.conn.Protocol == conn.Protocol && c.conn.Final == conn.Final && bytes.Equal(c.conn.Config, conn.Config) {
				return
			}
		}
		conn.Enabled = true
		if len(out) < limit && conn.validate() == nil {
			out = append(out, profileCheckCandidate{label, conn})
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
			if len(out) == limit {
				break
			}
			// Keep the stored list read-only. The selected ID is changed on a shallow copy;
			// the controller takes its own copy when applying a match.
			choice := *sub
			choice.Selected = node.ID
			add(fmt.Sprintf("Сервер подписки №%d", i+1), connectionSettings{
				Protocol: node.Protocol, Config: node.Config, SourceText: sub.URL, Subscription: &choice,
			})
		}
	}
	return out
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
	candidates := profileCheckCandidates(s)
	if len(candidates) == 0 {
		result.message = "Сначала получите ключ WARP или сохраните профиль либо подписку во вкладке «Подключения»."
		return result
	}
	iface, err := physical(s.Adapter)
	if err != nil {
		result.message = "Не найден сетевой адаптер для проверки."
		return result
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			break
		}
		if failure := checkProfile(ctx, s, iface.Alias, candidate.conn, probes, targets.allIPv4); failure == "" {
			result.profile = &candidate
			result.message = candidate.label + " прошёл все выбранные пробы."
			return result
		} else {
			result.message += fmt.Sprintf("%s — %s.\n", candidate.label, failure)
		}
	}
	result.message += "Подходящий профиль среди проверенных не найден."
	if ctx.Err() != nil {
		result.message += " Время проверки истекло."
	}
	return result
}

func checkProfile(parent context.Context, s settings, iface string, candidate connectionSettings, probes []profileProbe, checkUDP bool) string {
	ctx, cancel := context.WithTimeout(parent, 35*time.Second)
	defer cancel()
	router := &connectionRouter{settings: candidate, tcp: &tcpRelay{ctx: ctx}}
	var err error
	switch candidate.Protocol {
	case "warp":
		warp := s.Warp.withFake(s)
		warp.ctx = ctx
		router.native, err = startWarp(warp)
	case "amneziawg":
		router.native, err = nativeAWGConfig(candidate.Config, s, nil)
	default:
		router.transport, err = startConnection(ctx, candidate, iface)
	}
	if err != nil {
		return "профиль не подключился"
	}
	if router.native != nil {
		defer router.native.close()
	}
	if router.transport != nil {
		defer router.transport.close()
	}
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
			return probe.service + " не прошёл проверку HTTPS"
		}
	}
	if checkUDP && !checkProfileUDP(ctx, router) {
		return "не прошла проверка UDP"
	}
	return ""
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
	s.Connection = cur
	return nil
}
