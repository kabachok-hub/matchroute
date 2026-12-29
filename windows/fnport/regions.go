package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

// Settings, party matchmaking, a registration and a seat assignment are
// independent observations. A selected EU region does not prove manual mode.
// Bounded values from Fortnite's own QoS pass. These are not game RTTs.
type siteProbe struct {
	site, region string
	at           time.Time
	ms           int
}

var siteResult = regexp.MustCompile(`^LogQos: Verbose:\s+([A-Z0-9]{2,5}) \(([A-Z]+)\): ([0-9]{1,2})/([0-9]{1,2}) queries succeeded, average ping: ([0-9]{1,4})ms`)

type regionLog struct {
	sites                               [24]siteProbe
	round                               time.Time
	info                                support.RegionInfo
	userAt, partyAt, bestAt, assignedAt time.Time
}

var partyRegionLine = regexp.MustCompile("^LogParty: Verbose: previous party matchmaking regionID '[^']*' is now '([^']*)'")
var bestRegionLine = regexp.MustCompile("^LogQos: .*OnQosEvaluationComplete.*Best region is '([^']*)'")
var assignedSite = regexp.MustCompile("Matchmaking:SubRegion:([A-Za-z0-9]+)[, ]")

func (r *regionLog) readSite(msg []byte, at time.Time) {
	if at.Before(r.round) {
		return
	}
	if bytes.Contains(msg, []byte("ping average detail per datacenter:")) && at.After(r.round) {
		r.round = at
		r.sites = [24]siteProbe{}
		return
	}
	match := siteResult.FindSubmatch(msg)
	if match == nil || !support.KnownSite(string(match[1])) {
		return
	}
	ms, _ := strconv.Atoi(string(match[5]))
	got, _ := strconv.Atoi(string(match[3]))
	if got < 2 || !bytes.Equal(match[3], match[4]) || ms <= 0 || ms >= 9999 {
		ms = 0
	}
	for i, s := range r.sites {
		if s.site == "" || s.site == string(match[1]) {
			if !at.Before(s.at) {
				r.sites[i] = siteProbe{string(match[1]), regionCode(string(match[2])), at, ms}
			}
			return
		}
	}
}
func (r *regionLog) sitePing(reg matchRegistration) int {
	for _, s := range r.sites {
		if s.site != "" && s.site == reg.info.Site && s.region != "" && (reg.region == s.region || reg.region == "AUTO") &&
			!s.at.After(reg.at) && reg.at.Sub(s.at) <= 15*time.Minute {
			return s.ms
		}
	}
	return 0
}

func regionCode(v string) string {
	c := strings.ToUpper(strings.TrimSpace(v))
	if support.RegionName(c) == "" {
		return ""
	}
	return c
}

// preferredGameRegion picks the player's most reliable recent Fortnite matchmaking region.
// Prefer UserRegion and BestRegion over PartyRegion so a stale/default party label does not
// override the region the player actually selected (for example ASIA / TOK).
func preferredGameRegion(info support.RegionInfo) string {
	for _, code := range []string{info.UserRegion, info.BestRegion, info.PartyRegion} {
		if code != "" && code != "AUTO" && support.RegionName(code) != "" {
			return code
		}
	}
	return "EU"
}

func (r regionLog) current(now time.Time) support.RegionInfo {
	info := r.info
	if now.Sub(r.bestAt) > 15*time.Minute {
		info.BestRegion = ""
	}
	if now.Sub(r.partyAt) > 30*time.Minute {
		info.PartyRegion = ""
	}
	if now.Sub(r.userAt) > 30*time.Minute {
		info.UserRegion = ""
	}
	return info
}

// Logs are read with overlap. Snapshot the profile at registration only once,
// even when later settings changes and a match arrive in the same read.
func (r *regionLog) read(data []byte, reg *matchRegistration, since, now time.Time) {
	for line := range bytes.Lines(data) {
		if len(line) < 30 || len(line) > 65536 || line[0] != '[' {
			continue
		}
		_, msg, ok := bytes.Cut(line[26:], []byte("]"))
		if !ok || !bytes.HasPrefix(msg, []byte("Log")) {
			continue
		}
		const user = "LogFortSettings: Display: Region User:"
		if !bytes.HasPrefix(msg, []byte(user)) && !bytes.HasPrefix(msg, []byte("LogParty: Verbose: previous party matchmaking regionID")) && !bytes.HasPrefix(msg, []byte("LogQos:")) && !bytes.HasPrefix(msg, []byte("LogMatchmaking: [MatchmakingClient:")) {
			continue
		}
		at := fortniteTime(line)
		if at.IsZero() || at.Before(since) || at.After(now.Add(2*time.Second)) {
			continue
		}
		if bytes.HasPrefix(msg, []byte("LogQos:")) {
			r.readSite(msg, at)
		}
		switch {
		case bytes.HasPrefix(msg, []byte(user)) && at.After(r.userAt):
			r.info.UserRegion = regionCode(string(msg[len(user):]))
			r.userAt = at
		case bytes.HasPrefix(msg, []byte("LogParty:")) && at.After(r.partyAt):
			if m := partyRegionLine.FindSubmatch(msg); m != nil {
				r.info.PartyRegion = regionCode(string(m[1]))
				r.partyAt = at
			}
		case bytes.HasPrefix(msg, []byte("LogQos:")) && at.After(r.bestAt):
			if m := bestRegionLine.FindSubmatch(msg); m != nil {
				code := regionCode(string(m[1]))
				if code == "AUTO" {
					code = ""
				}
				r.info.BestRegion = code
				r.bestAt = at
			}
		case at.Equal(reg.at) && bytes.Contains(msg, []byte("][register]")):
			if !r.userAt.After(at) && !r.partyAt.After(at) && !r.bestAt.After(at) && reg.info.Site == "" {
				reg.info = r.current(at)
			}
		case !reg.at.IsZero() && !at.Before(reg.at) && at.After(r.assignedAt) && bytes.Contains(msg, []byte("][client_match_assigned]")):
			r.assignedAt = at
			reg.info.Site = ""
			reg.siteMS = 0
			if m := assignedSite.FindSubmatch(msg); m != nil && support.KnownSite(string(m[1])) {
				reg.info.Site = string(m[1])
				reg.siteMS = r.sitePing(*reg)
			}
		}
	}
}

func regionSummary(info support.RegionInfo) string {
	var labels []string
	if info.UserRegion != "" {
		labels = append(labels, "Регион Fortnite — "+support.RegionName(info.UserRegion))
	}
	if info.PartyRegion != "" {
		labels = append(labels, "группа — "+support.RegionName(info.PartyRegion))
	}
	if info.Site != "" {
		labels = append(labels, "назначенная площадка "+info.Site)
	}
	if info.BestRegion != "" {
		labels = append(labels, "по тесту Fortnite — "+support.RegionName(info.BestRegion))
	}
	return strings.Join(labels, " · ")
}

func regionHint(l matchLogCursor, m matchEvent, h matchHealth, now time.Time) string {
	if l.unavailable || l.previous == nil || now.Sub(l.modified) > 2*time.Minute {
		return ""
	}
	current := l.regions.current(now)
	reg := l.registration
	info := current
	info.BestRegion = ""
	label := regionSummary(info)
	if reg.at.IsZero() || now.Sub(reg.at) > 30*time.Minute {
		if label == "" && current.BestRegion != "" {
			return "Лучшая оценка в тесте Fortnite — " + support.RegionName(current.BestRegion) + ". Фактический регион подбора пока неизвестен."
		}
		return label
	}
	var parts []string
	if label != "" {
		parts = append(parts, label)
	}
	if reg.region != "" {
		prefix := "Запрос подбора"
		if m.phase == returnedMatch || m.phase == failedMatch || m.phase == waitingMatch || m.phase == previousMatch {
			prefix = "Последний запрос подбора"
		}
		parts = append(parts, prefix+" — "+support.RegionName(reg.region))
	}
	if reg.info.Site != "" {
		site := "назначенная площадка " + reg.info.Site
		if reg.siteMS > 0 {
			site += fmt.Sprintf(" (тест Fortnite %d мс)", reg.siteMS)
		}
		parts = append(parts, site)
	}
	result := strings.Join(parts, " · ")
	best := reg.info.BestRegion
	if reg.region == "" || reg.region == "AUTO" || best == "" || current.BestRegion != best ||
		strings.HasPrefix(reg.region, best) || strings.HasPrefix(best, reg.region) {
		return result
	}
	if l.regions.userAt.After(reg.at) && current.UserRegion != reg.info.UserRegion ||
		l.regions.partyAt.After(reg.at) && current.PartyRegion != reg.info.PartyRegion {
		return result
	}
	// A failed or delayed entry does not measure match RTT. Compare only a
	// recent Fortnite phase sample after entry in this registration, when
	// the current QoS observation agrees with the registration snapshot.
	q := h.quality
	if !m.entered() || m.at.Before(reg.at) || !q.hasPing || q.ping < 90 ||
		q.at.Before(m.at) || q.at.After(now.Add(2*time.Second)) || now.Sub(q.at) > 15*time.Minute {
		return result
	}
	return result + fmt.Sprintf("\nRTT матча — %.0f мс. Лучшая оценка в тесте Fortnite — «%s». В лобби можно сравнить этот регион вручную; задержка в следующем матче может отличаться.", q.ping, support.RegionName(best))
}
