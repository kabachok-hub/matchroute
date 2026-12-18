package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
)

type searchMode int

const (
	quickSearch searchMode = iota
	extendedSearch
	deepSearch
)

type searchKey struct{}
type searchPlan struct {
	nodes, rounds, beacons int
	budget                 time.Duration
}

func (m searchMode) plan() searchPlan {
	switch m {
	case extendedSearch:
		return searchPlan{16, 3, 3, 9 * time.Minute}
	case deepSearch:
		return searchPlan{32, 4, 4, 12 * time.Minute}
	}
	return searchPlan{9, 2, 2, 6 * time.Minute}
}
func modeFor(ctx context.Context) searchMode { m, _ := ctx.Value(searchKey{}).(searchMode); return m }

func searchOrder(m searchMode, list []profileCheckCandidate, hints []routeHint, network string) []profileCheckCandidate {
	ranked := preferRemembered(list, hints, network)
	if m != quickSearch {
		seen := map[string]bool{}
		for _, c := range ranked {
			seen[routeID(c.conn)] = true
		}
		for _, c := range list {
			id := routeID(c.conn)
			if seen[id] || looksRussianExitLabel(c.label) {
				continue
			}
			seen[id] = true
			ranked = append(ranked, c)
		}
	}
	return ranked[:min(len(ranked), m.plan().nodes)]
}

// All rounds use the same flow. A fresh socket could mask a delayed cutoff.
func probeSeries(ctx context.Context, c net.Conn, rounds int) tunnelUDPReport {
	var sum tunnelUDPReport
	for n := 0; n < rounds; n++ {
		if n > 0 {
			select {
			case <-ctx.Done():
				sum.OK = false
				return sum
			case <-time.After(350 * time.Millisecond):
			}
			if c.SetReadDeadline(time.Time{}) != nil {
				sum.OK = false
				return sum
			}
		}
		r := probeUDPConn(ctx, c)
		sum = mergeSeries(sum, r)
		if ctx.Err() != nil {
			sum.OK = false
		}
		if !sum.OK {
			break
		}
	}
	return sum
}
func mergeSeries(a, b tunnelUDPReport) tunnelUDPReport {
	if a.Sent == 0 {
		return b
	}
	if b.Cutoff > 0 {
		a.Cutoff = a.Sent + b.Cutoff
	} else if b.Sent > 0 && b.Got == 0 {
		a.Cutoff = a.Sent
	}
	a.OK = a.OK && b.OK
	a.Got += b.Got
	a.Sent += b.Sent
	a.LossPct = (a.Sent - a.Got) * 100 / a.Sent
	a.MedianRTT = max(a.MedianRTT, b.MedianRTT)
	a.Jitter = max(a.Jitter, b.Jitter)
	return a
}

func serviceSummary(r vpnEvalResult) string {
	state := func(ok bool) string {
		if ok {
			return "да"
		}
		return "нет"
	}
	return fmt.Sprintf("Через узел · Epic %s · YouTube %s · Discord API %s · игровой UDP %d/%d", state(r.RequiredOK), state(r.youtube), state(r.discord), r.UDP.Got, r.UDP.Sent)
}

type matchRecord struct {
	Session       time.Time
	Ping, Stalls  int
	Network, Node string
	When          time.Time
	Replies       int64
}

func matchFile() string { return filepath.Join(filepath.Dir(warpStatePath()), "matchroute-games.json") }
func readMatches(path string) []matchRecord {
	raw, err := os.ReadFile(path)
	var records []matchRecord
	if err != nil || len(raw) > 65536 || json.Unmarshal(raw, &records) != nil {
		return nil
	}
	return records
}
func saveMatch(path string, r matchRecord) error {
	if r.Network == "" || r.Node == "" || r.Replies < qos.PassMin {
		return nil
	}
	all := []matchRecord{r}
	for _, old := range readMatches(path) {
		if !r.Session.IsZero() && old.Network == r.Network && old.Node == r.Node && old.Session.Equal(r.Session) {
			continue
		}
		all = append(all, old)
	}
	data, err := json.Marshal(all[:min(24, len(all))])
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type routeScore struct {
	sum, n, bad int
	lastGood    time.Time
}

// A preference must come from separate real matches, never from a saved
// selection, a partial record, or multiple updates to one game session.
func gameScores(records []matchRecord, network string, now time.Time) map[string]routeScore {
	scores := map[string]routeScore{}
	if network == "" {
		return scores
	}
	var fresh []matchRecord
	routes := map[time.Time]string{}
	ambiguous := map[time.Time]bool{}
	for _, r := range records {
		if r.Network != network || r.Node == "" || r.Session.IsZero() || r.When.IsZero() ||
			r.Session.After(r.When) || now.Before(r.When) || now.Sub(r.Session) >= 7*24*time.Hour ||
			r.Replies < qos.PassMin {
			continue
		}
		session := r.Session.UTC()
		if node, exists := routes[session]; exists && node != r.Node {
			ambiguous[session] = true
		}
		routes[session] = r.Node
		fresh = append(fresh, r)
	}
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].When.After(fresh[j].When) })
	seen := map[time.Time]bool{}
	for _, r := range fresh {
		session := r.Session.UTC()
		if ambiguous[session] || seen[session] {
			continue
		}
		seen[session] = true
		v := scores[r.Node]
		if v.n >= 5 || ((r.Ping <= 0 || r.Ping > 1500) && r.Stalls <= 0) {
			continue
		}
		ms := r.Ping
		if ms <= 0 || ms > 1500 {
			ms = 90 // Stalls still count as negative evidence without a measured ping.
		}
		v.sum += ms + min(3, max(0, r.Stalls))*100
		v.n++
		if ms >= 90 || r.Stalls > 0 {
			v.bad++
		} else if r.Session.After(v.lastGood) {
			v.lastGood = r.Session
		}
		scores[r.Node] = v
	}
	return scores
}

func provenHint(records []matchRecord, network string, now time.Time) string {
	scores := gameScores(records, network, now)
	best, id := 9999, ""
	for node, v := range scores {
		if node == "direct" || v.n < 2 || v.bad != 0 || now.Sub(v.lastGood) > 72*time.Hour {
			continue
		}
		cost := v.sum / v.n
		other := scores[id]
		if cost < best || cost == best && (v.n > other.n ||
			v.n == other.n && (v.lastGood.After(other.lastGood) || v.lastGood.Equal(other.lastGood) && node < id)) {
			best, id = cost, node
		}
	}
	return id
}

// First determine the synthetic winner without history. A proven route may
// then win a near tie with that fixed baseline; applying a historical bonus
// inside a pairwise fold makes the result depend on the probe order.
func bestGameRoute(checked []vpnEvalResult, proven string, eligible func(vpnEvalResult) bool) *vpnEvalResult {
	var baseline, historical *vpnEvalResult
	for i := range checked {
		v := &checked[i]
		if eligible != nil && !eligible(*v) {
			continue
		}
		if baseline == nil || strictlyBetterProbe(*v, *baseline) {
			baseline = v
		}
		if proven != "" && routeID(v.Candidate.conn) == proven &&
			(historical == nil || strictlyBetterProbe(*v, *historical)) {
			historical = v
		}
	}
	if baseline != nil && historical != nil && historical != baseline && gameHistoryNearTie(*historical, *baseline) {
		return historical
	}
	return baseline
}

func strictlyBetterProbe(a, b vpnEvalResult) bool {
	if betterVPNEval(a, b) {
		return true
	}
	if betterVPNEval(b, a) {
		return false
	}
	if a.UDP.primary != b.UDP.primary {
		return a.UDP.primary
	}
	aID, bID := routeID(a.Candidate.conn), routeID(b.Candidate.conn)
	if aID != bID {
		if aID == "" || bID == "" {
			return aID != ""
		}
		return aID < bID
	}
	return a.Candidate.label < b.Candidate.label
}

// History doesn't make a failed or degraded check usable. Measure both
// routes on the primary beacon and require matching service coverage.
func gameHistoryNearTie(historical, baseline vpnEvalResult) bool {
	healthy := func(v vpnEvalResult) bool {
		return v.RequiredOK && !v.slowInGame && v.UDP.OK && v.UDP.primary &&
			v.UDP.MedianRTT > 0 && v.UDP.LossPct <= 3 && v.UDP.Jitter <= 50*time.Millisecond
	}
	return historical.AllServicesOK == baseline.AllServicesOK && healthy(historical) && healthy(baseline) &&
		gameCost(historical)-gameCost(baseline) <= 15
}

func gameCandidate(s settings) (connectionSettings, bool) {
	for _, c := range collectProfileCandidates(context.Background(), s, false, 0, false) {
		if routeID(c.conn) == s.Connection.GameNode && s.Connection.GameNode != routeID(s.Connection) {
			return c.conn, true
		}
	}
	return connectionSettings{}, false
}

// The default connection must still handle Epic login. A separate verified
// connection handles only UDP flows already classified as game traffic.
func splitGameRoute(res *autoSetupResult, next *settings, game vpnEvalResult, results []vpnEvalResult) {
	if game.AllServicesOK || !game.UDP.OK || !game.RequiredOK {
		return
	}
	id := routeID(game.Candidate.conn)
	if id == "" {
		return
	}
	var best *vpnEvalResult
	for i := range results {
		c := &results[i]
		if !c.RequiredOK || !c.AllServicesOK || routeID(c.Candidate.conn) == id {
			continue
		}
		if best == nil || betterVPNEval(*c, *best) {
			best = c
		}
	}
	if best == nil {
		return
	}
	proposed := *next
	main := best.Candidate.conn
	proposed.Connection.Protocol = main.Protocol
	proposed.Connection.Config = main.Config
	proposed.Connection.Final = main.Final
	proposed.Connection.SourceText = main.SourceText
	if main.Subscription != nil {
		proposed.Connection.Subscription = cloneSubscription(main.Subscription)
	}
	proposed.Connection.GameNode = id
	if _, ok := gameCandidate(proposed); !ok {
		return
	}
	*next = proposed
	res.ChosenMode = "dual"
	for i, line := range res.SummaryLines {
		if strings.HasPrefix(line, "Режим: «Всё в ВПН") {
			res.SummaryLines[i] = "Для остальных приложений включён весь IPv4 с исключениями."
		}
	}
	res.Headline = "Игра и сервисы распределены по двум узлам"
	res.ActionHint = "Игровой UDP идёт отдельным маршрутом. Для остальных соединений действует режим всего IPv4 с исключениями."
	res.SummaryLines = append(res.SummaryLines, fmt.Sprintf("Игра: %s · остальные сервисы: %s", game.Candidate.label, best.Candidate.label))
}

// A healthy direct game only needs a path to the missing services.
// Otherwise judge the quality of the game path before ending the search.
func sufficientRoute(v vpnEvalResult, direct int, services directServicesReport) bool {
	if !v.RequiredOK {
		return false
	}
	if !v.AllServicesOK && (!v.checkedServices || (!services.YouTubeOK && !v.youtube) || (!services.DiscordOK && !v.discord)) {
		return false
	}
	if direct >= 90 {
		return true
	}
	return v.UDP.OK && v.UDP.LossPct <= 3 && v.UDP.Jitter < 50*time.Millisecond &&
		v.EffectivePingMs() > 0 && v.EffectivePingMs() <= 105
}

type latencyProbeKey struct{}

// Compare like for like. A fast fallback in a different city is not evidence
// that this tunnel is better than the direct path to the primary target.
func beatsDirect(v vpnEvalResult, ms int) bool {
	return v.RequiredOK && v.AllServicesOK && v.UDP.primary && v.UDP.OK && v.UDP.MedianRTT > 0 &&
		v.UDP.LossPct <= 1 && v.UDP.Jitter <= 25*time.Millisecond && gameCost(v)+15 <= ms
}

func searchAutomatically(ctx context.Context, list []profileCheckCandidate, hints []routeHint, network string, direct int, services directServicesReport,
	progress autoSetupProgress, check func(context.Context, profileCheckCandidate) vpnEvalResult) []vpnEvalResult {
	ordered := searchOrder(deepSearch, list, hints, network)
	if plan, ok := ctx.Value(repairKey{}).(repairPlan); ok && len(plan.slow) > 0 && direct < 90 {
		normal, slow := []profileCheckCandidate{}, []profileCheckCandidate{}
		for _, c := range ordered {
			if plan.slowNode(network, c) {
				slow = append(slow, c)
			} else {
				normal = append(normal, c)
			}
		}
		if len(normal) > 0 && len(slow) > 0 {
			ordered = append(normal, slow...)
			progress("Учитываю пинг в игре", "На двух этапах Fortnite пинг был от 90 мс. Сначала проверю другие узлы.")
		}
	}
	directMS, _ := ctx.Value(latencyProbeKey{}).(int)
	if directMS > 0 {
		ordered = ordered[:min(3, len(ordered))]
	}
	var results []vpnEvalResult
	if len(ordered) == 0 {
		return nil
	}
	cursor, compareUntil := 0, 0
	for depth := quickSearch; depth <= deepSearch; depth++ {
		end := min(len(ordered), depth.plan().nodes)
		if depth == quickSearch {
			end = min(2, end)
		}
		// A single saved endpoint (often WARP) can benefit from longer probes
		// and adaptive MTU too. Replace its old verdict instead of counting it twice.
		retry := -1
		if cursor == end && len(results) > 0 {
			for j := range results {
				v := results[j]
				if v.Candidate.conn.Protocol != "warp" && !v.RequiredOK {
					continue
				}
				if retry < 0 || betterVPNEval(v, results[retry]) {
					retry = j
				}
			}
			if retry < 0 {
				break
			}
		}
		if depth == extendedSearch {
			progress("Проверяю стабильность", "Пока нет уверенного результата. Проверяю соединение дольше…")
		}
		if depth == deepSearch {
			progress("Ищу другой маршрут", "Проверяю дополнительные варианты и устойчивость связи…")
		}
		for cursor < end || retry >= 0 {
			if ctx.Err() != nil {
				return results
			}
			run := context.WithValue(ctx, searchKey{}, depth)
			stop := func() {}
			if deadline, ok := ctx.Deadline(); ok {
				if time.Until(deadline) < 10*time.Second {
					return results
				}
				run, stop = context.WithDeadline(run, deadline.Add(-5*time.Second))
			}
			idx := cursor
			if retry >= 0 {
				idx = retry
			}
			cand := ordered[idx]
			progress("Подбираю подключение", fmt.Sprintf("Проверяю «%s» · Epic, игровой трафик и сайты", cand.label))
			v := check(run, cand)
			timedOut := run.Err() != nil
			stop()
			if timedOut {
				return results
			}
			v.Candidate = cand
			if retry >= 0 {
				results[retry] = v
				retry = -1
			} else {
				results = append(results, v)
				cursor++
			}
			if directMS > 0 {
				if cursor >= len(ordered) || (beatsDirect(v, directMS) && gameCost(v) < 75) {
					return results
				}
				continue
			}
			if sufficientRoute(v, direct, services) {
				if direct >= 90 || cursor >= len(ordered) || (v.EffectivePingMs() < 75 && v.UDP.Jitter <= 25*time.Millisecond && v.UDP.LossPct <= 1) {
					return results
				}
				if compareUntil == 0 {
					compareUntil = min(len(ordered), cursor+2)
					progress("Сравниваю задержку", "Маршрут работает. Проверяю, есть ли более быстрый и стабильный вариант.")
				}
			}
			if compareUntil > 0 && cursor >= compareUntil {
				return results
			}
		}
	}
	return results
}
