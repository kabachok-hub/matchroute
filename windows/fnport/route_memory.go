package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

// Temporary and legacy profiles use only rules. Saved snapshots add encrypted credentials.
type routeProfile struct {
	SavedAt    time.Time
	Standalone bool   `json:"standalone,omitempty"`
	Name       string `json:"name,omitempty"`
	Protected  []byte `json:"protected,omitempty"`
	Network    string `json:"network,omitempty"`
	Rules      connectionSettings
	Fake       string
	TTL        int
	Node       string
}

type routeHint struct{ Network, Node string }

func routeID(s connectionSettings) string {
	if s.Protocol == "warp" {
		return "warp"
	}
	var config any
	decoder := json.NewDecoder(bytes.NewReader(s.Config))
	decoder.UseNumber()
	if decoder.Decode(&config) != nil {
		return ""
	}
	raw, _ := json.Marshal(config)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.Protocol+"\x00"+s.Final+"\x00"+string(raw))))
}

func networkID(i wnet.IfaceInfo) string {
	if !i.Addr.IsValid() || i.Tunnel {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(i.Alias+"\x00"+i.Desc+"\x00"+i.Addr.String()+networkSignature(i.Index))))
}

func rememberRoute(hints []routeHint, network, node string) []routeHint {
	if network == "" || node == "" {
		return hints
	}
	out := []routeHint{{network, node}}
	for _, h := range hints {
		if h.Network != network && len(out) < 8 {
			out = append(out, h)
		}
	}
	return out
}

func preferRemembered(list []profileCheckCandidate, hints []routeHint, network string) []profileCheckCandidate {
	ranked := prioritizeAutoCandidates(list)
	if network == "" {
		return ranked
	}
	for _, h := range hints {
		if h.Network != network || h.Node == "" {
			continue
		}
		for _, c := range list {
			if routeID(c.conn) != h.Node {
				continue
			}
			out := []profileCheckCandidate{c}
			for _, other := range ranked {
				if routeID(other.conn) != h.Node {
					out = append(out, other)
				}
			}
			return out
		}
		break
	}
	return ranked
}

func captureRoute(s settings) routeProfile {
	rules := s.Connection
	rules.Config = nil
	rules.SourceText = ""
	rules.Final = ""
	rules.Subscription = nil
	return routeProfile{Rules: rules, Fake: s.Fake, TTL: s.FakeTTL, Node: routeID(s.Connection)}
}

func (p routeProfile) apply(s *settings) error {
	if len(p.Protected) > 0 {
		data, err := profileCrypt(p.Protected, true)
		if err != nil {
			return fmt.Errorf("Профиль недоступен в этой учётной записи Windows")
		}
		var snapshot profileData
		if err = json.Unmarshal(data, &snapshot); err != nil {
			return fmt.Errorf("Профиль повреждён")
		}
		if snapshot.Connection.GameNode == "" {
			snapshot.Connection.Subscription = s.Connection.Subscription
		}
		s.Connection, s.Warp = snapshot.Connection, snapshot.Warp
		s.Fake, s.FakeTTL = p.Fake, p.TTL
		return nil
	}
	rules := p.Rules
	current := s.Connection
	if rules.Enabled {
		if p.Node == "" {
			return fmt.Errorf("У профиля нет доступного узла")
		}
		found := false
		for _, c := range collectProfileCandidates(context.Background(), *s, false, 0, false) {
			if routeID(c.conn) == p.Node && c.conn.Protocol == rules.Protocol {
				current = c.conn
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("Узел профиля недоступен. Проверьте подписку или ключ")
		}
	}
	rules.Protocol, rules.Config, rules.SourceText, rules.Final = current.Protocol, current.Config, current.SourceText, current.Final
	rules.Subscription = s.Connection.Subscription
	if current.Subscription != nil {
		rules.Subscription = cloneSubscription(current.Subscription)
	}
	s.Connection = rules
	s.Fake, s.FakeTTL = p.Fake, p.TTL
	s.Warp.Enabled = false
	return nil
}

func (p routeProfile) label() string {
	if !p.Rules.Enabled {
		return "Напрямую"
	}
	mode := "выборочно"
	if p.Rules.AllIPv4 {
		mode = "весь IPv4"
	}
	return connectionProtocolLabel(p.Rules.Protocol) + " · " + mode
}

func (c *controller) liveGameStatus(now time.Time) (string, bool) {
	c.mu.Lock()
	e, tcp := c.eng, c.tcp
	event := c.match
	c.mu.Unlock()
	if tcp != nil && tcp.warpWait.Load() && tcp.warp.Load() == nil {
		return "WARP подключается · ожидаем туннель", false
	}
	if event.phase == returnedMatch {
		return "Лобби · ждём следующий матч", false
	}
	if e == nil {
		return "", false
	}
	e.mu.Lock()
	var active []*uflow
	for k, f := range e.flows {
		if matchStream(k, f, event) {
			active = append(active, f)
		}
	}
	e.mu.Unlock()
	var sent, received int64
	var last time.Time
	for _, f := range active {
		f.mu.Lock()
		if now.Sub(f.last) < 12*time.Second {
			sent += f.totalOut.Load()
			received += f.totalIn.Load()
			if f.lastGameReply.After(last) {
				last = f.lastGameReply
			}
		}
		f.mu.Unlock()
	}
	if sent == 0 {
		if event.phase == confirmedMatch || event.phase == previousMatch || event.phase == silentMatch {
			return "", false
		}
		return "Матч · игровой обмен пока не обнаружен", false
	}
	state := "ожидаем ответ"
	stalled := false
	if received > 0 {
		state = "идёт обмен"
		if !last.IsZero() && now.Sub(last) > 5*time.Second {
			state = "нет свежих ответов"
			stalled = true
		}
	} else if sent >= 25 {
		state = "ответов пока нет"
		stalled = true
	}
	return fmt.Sprintf("Матч · %s · отправлено %d · получено %d", state, sent, received), stalled
}

type profileData struct {
	Connection connectionSettings
	Warp       warpSettings
}

func completeProfile(s settings) (routeProfile, error) {
	p := captureRoute(s)
	p.Standalone = s.Connection.Subscription == nil
	conn := s.Connection
	if conn.GameNode == "" {
		conn.Subscription = nil
	}
	data, err := json.Marshal(profileData{conn, s.Warp})
	if err != nil {
		return routeProfile{}, err
	}
	p.Protected, err = profileCrypt(data, false)
	if err != nil {
		return routeProfile{}, fmt.Errorf("Windows не удалось защитить профиль: %w", err)
	}
	return p, nil
}

// Restore only the transport. Keep today's exclusions, credentials and
// subscription, and never broaden routing or resurrect a removed node.
func recoveryTarget(cur, failed settings, network string, now time.Time, plan repairPlan) (settings, bool) {
	p := cur.LastMatch
	if p == nil || network == "" || p.Network != network || now.Before(p.SavedAt) || now.Sub(p.SavedAt) >= 7*24*time.Hour || len(p.Protected) == 0 {
		return cur, false
	}
	old := cur
	if p.apply(&old) != nil || old.Connection.GameNode != "" || cur.Connection.GameNode != "" || old.Connection.Enabled != cur.Connection.Enabled || old.Connection.tunnelsAllIPv4() != cur.Connection.tunnelsAllIPv4() {
		return cur, false
	}
	id := gameRouteID(old)
	if plan.failed[id] || plan.slow[routeKey{network, id}] || id == gameRouteID(failed) && routeID(old.Connection) == routeID(failed.Connection) && failed.Fake == old.Fake && old.FakeTTL == failed.FakeTTL {
		return cur, false
	}
	candidate := cur
	candidate.Fake, candidate.FakeTTL = old.Fake, old.FakeTTL
	if old.Connection.Enabled {
		found := false
		for _, c := range collectProfileCandidates(context.Background(), cur, false, 0, false) {
			if routeID(c.conn) != routeID(old.Connection) {
				continue
			}
			candidate.Connection.Protocol, candidate.Connection.Config, candidate.Connection.Final, candidate.Connection.SourceText = c.conn.Protocol, c.conn.Config, c.conn.Final, c.conn.SourceText
			if c.conn.Subscription != nil {
				candidate.Connection.Subscription = c.conn.Subscription
			}
			found = true
			break
		}
		if !found {
			return cur, false
		}
	}
	return candidate, gameRouteID(candidate) == id
}
