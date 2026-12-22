package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

type matchRegistration struct {
	siteMS       int
	info         support.RegionInfo
	at           time.Time
	mode, region string
}

var islandCode = regexp.MustCompile("^[0-9]{4}-[0-9]{4}-[0-9]{4}([?]v=[0-9]+)?$")

// Only inspect register records. Catalog and preloading messages mention
// playlists the player has never selected. Never retain the original fields.
func (m *matchRegistration) read(data []byte, since, now time.Time) {
	if !bytes.Contains(data, []byte("][register]")) {
		return
	}
	for line := range bytes.Lines(data) {
		if len(line) < 30 || len(line) > 65536 || !bytes.Contains(line, []byte("]LogMatchmaking: [MatchmakingClient:")) || !bytes.Contains(line, []byte("][register]")) {
			continue
		}
		at := fortniteTime(line)
		if at.Before(since) || !at.After(m.at) || at.After(now.Add(2*time.Second)) {
			continue
		}
		*m = matchRegistration{at: at}
		field := func(key string) string {
			_, v, ok := bytes.Cut(line, []byte("Matchmaking:"+key+":"))
			if !ok {
				return ""
			}
			v, _, _ = bytes.Cut(v, []byte(","))
			if len(v) > 96 {
				return ""
			}
			return strings.TrimSpace(string(v))
		}
		region := strings.ToUpper(field("Region"))
		if support.RegionName(region) != "" {
			m.region = region
		}
		code := strings.ToLower(field("LinkCode"))
		switch code {
		case "playlist_defaultsolo", "playlist_defaultduo", "playlist_defaulttrio", "playlist_defaultsquad":
			m.mode = "КБ"
		case "playlist_nobuildbr_solo", "playlist_nobuildbr_duo", "playlist_nobuildbr_trio", "playlist_nobuildbr_squad":
			m.mode = "КБ без строительства"
		case "playlist_playgroundv2", "playlist_creative", "playlist_vk_play":
			m.mode = "творческая карта"
		case "":
		default:
			if islandCode.MatchString(code) {
				m.mode = "творческая карта"
			} else {
				m.mode = "другой"
			}
		}
	}
}

func probeStats(r tunnelUDPReport) support.Probe {
	return support.Probe{Sent: r.Sent, Received: r.Got, MedianMS: int(r.MedianRTT.Milliseconds()), JitterMS: int(r.Jitter.Milliseconds())}
}
func (c *controller) addDiagnostics(s *support.Report, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st != stateOn {
		if c.lastSelection != nil || c.lastRelayOut+c.lastRelayIn > 0 {
			s.RelayOut = c.lastRelayOut
			s.RelayIn = c.lastRelayIn
			s.Selection = c.lastSelection
		}
		return
	}
	s.NetworkChanged = c.networkChanged
	l := c.watchCursor
	switch {
	case l.unavailable:
		s.LogState = "недоступен"
	case l.previous == nil:
		s.LogState = "нет данных"
	case now.Sub(l.modified) > time.Minute:
		s.LogState = "нет свежих записей"
	default:
		s.LogState = "читается"
	}
	if !l.unavailable && l.previous != nil && !c.networkChanged && now.Sub(l.modified) <= 2*time.Minute {
		info := l.regions.current(now)
		if info != (support.RegionInfo{}) {
			s.CurrentRegion = &info
		}
	}
	if c.eng != nil && c.eng.trial != nil {
		s.RelayOut = c.eng.trial.sent.Load()
		s.RelayIn = c.eng.trial.received.Load()
		if pick := c.eng.trial.pick.Load(); pick != nil {
			s.Selection = pick.diagnostics
		}
	}
}
func diagnosticText(s support.Report) string {
	var b strings.Builder
	if s.LogState != "" {
		fmt.Fprintf(&b, "\nЖурнал Fortnite — %s", s.LogState)
	}
	if s.NetworkChanged {
		b.WriteString(" · сеть изменилась")
	}
	if s.CurrentRegion != nil {
		b.WriteString("\n" + regionSummary(*s.CurrentRegion))
	}
	if s.Selection != nil || s.RelayOut+s.RelayIn > 0 {
		fmt.Fprintf(&b, "\nИгровые пакеты MASQUE за подключение · исх/вх %d/%d", s.RelayOut, s.RelayIn)
	}
	if sel := s.Selection; sel != nil {
		b.WriteString("\nПроверки UDP при выборе маршрута. Это замеры до тестовых узлов, а не пинг матча.")
		for i, p := range []support.Probe{sel.Direct, sel.Warp, sel.Masque} {
			if p.Sent > 0 {
				fmt.Fprintf(&b, "\n%s · ответов %d/%d", []string{"Напрямую", "WARP", "MASQUE"}[i], p.Received, p.Sent)
				if p.Received > 0 {
					fmt.Fprintf(&b, " · медиана %d мс · разброс %d мс", p.MedianMS, p.JitterMS)
				}
			}
		}
		fmt.Fprintf(&b, "\nMASQUE — %s", sel.Relay)
		if sel.Fallback {
			b.WriteString(" · при подключении выбран резерв")
		}
	}
	return b.String()
}
