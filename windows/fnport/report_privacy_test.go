package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

// Exercise the actual clipboard builders and structured producer using synthetic
// values only. A free-form string must not be made safe by masking IPv4 alone.
func TestShareableReportBoundaries(t *testing.T) {
	now := time.Now()
	const canary = "private-canary"
	const sensitive = "private-canary [2001:db8::123] 192.0.2.21 token=private-key https://host.invalid/private-path"
	logs.Lock()
	prior := logs.lines
	logs.lines = []string{sensitive}
	logs.Unlock()
	t.Cleanup(func() {
		logs.Lock()
		logs.lines = prior
		logs.Unlock()
	})
	s := defaultSettings()
	s.Adapter, s.Fake = sensitive, sensitive
	s.Connection.Enabled, s.Connection.Protocol, s.Connection.SourceText = true, sensitive, sensitive
	trial := &gameTrial{}
	trial.sent.Store(12)
	trial.received.Store(9)
	trial.pick.Store(&gamePick{route: sensitive, detail: sensitive})
	c := controller{set: s, st: stateOn, eng: &engine{trial: trial, stat: &counters{}},
		match: matchEvent{phase: failedMatch, at: now, code: sensitive, detail: sensitive, repair: true},
		health: matchHealth{route: sensitive, sent: 5, received: 2, observed: now, lastReply: now,
			stalls: 1, lossAt: now, quality: phaseQuality{at: now, hasPing: true, ping: 47}},
		history: []flowInfo{{Started: now, Match: true, Out: 7}},
		content: contentHealth{at: now, pending: 2, avg: 10}}
	check := checkResult{Settings: s, FakeFile: sensitive, FakeCity: sensitive, FakeCheck: &ttlReplies{TTL: 3},
		Scans: []fakeScan{{Fake: sensitive}}, Control: []cityReplies{{City: sensitive}},
		Adapter: sensitive, AdapterWarning: sensitive, Epic: []epicResult{{Label: sensitive, State: sensitive}}}
	auto := autoSetupResult{TestedNodes: 3, Err: sensitive, ChosenMode: sensitive, VPNLabel: sensitive}
	snapshot := c.supportSnapshot(now, &auto)
	if !snapshot.Valid() {
		t.Fatal("safe snapshot rejected")
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	// This is the final composition used by the Copy button, including the
	// parser's fixed-label interpretation of a synthetic Fortnite log.
	game := gameSummary(now.UTC().Format("2006.01.02-15.04.05:000"), "\tJoin Session - 1s - Success:\r\n\tTravel To Session - 1s - Success:")
	attempts := parseFortniteAttempts([]byte(game), now)
	if len(attempts) != 1 {
		t.Fatal("synthetic Fortnite attempt not parsed")
	}
	full := c.fortniteSnapshot().withFortniteAttempts(c.copiedReportText(now, &check, &auto), attempts)
	clock := regexp.MustCompile(`\b[0-9]{2}:[0-9]{2}:[0-9]{2}\b`)
	outputs := map[string]string{
		"full copy": full, "short copy": c.shortReport(),
		"preview": previewText(snapshot), "upload JSON": string(raw), "fallback copy": fallbackSnapshotText(snapshot),
	}
	for name, out := range outputs {
		t.Run(name, func(t *testing.T) {
			if clock.MatchString(out) {
				t.Fatal("absolute clock in shareable output")
			}
			if out == "" {
				t.Fatal("missing report")
			}
			for _, bad := range []string{canary, "2001:db8", "192.0.2.21", "private-key", "host.invalid", "private-path"} {
				if strings.Contains(strings.ToLower(out), bad) {
					t.Fatal("private string in shared report")
				}
			}
		})
	}
	for _, want := range []string{"узлов 3", "5/2", "MASQUE", "12/9", "Маршрут проверки не подтверждён", "имя скрыто", "пользовательский", "Fortnite, попытка 1", "RTT 47 мс", "ресурсы в очереди 2"} {
		if !strings.Contains(outputs["full copy"], want) {
			t.Errorf("missing safe diagnostics %q", want)
		}
	}
	// The fallback must stay a subset of the exact reviewed snapshot, even if
	// the controller later records something else.
	fallback := outputs["fallback copy"]
	for _, line := range strings.Split(fallback, "\n") {
		if line != "" && !strings.Contains(outputs["preview"], line) {
			t.Error("fallback contains a line not in preview")
		}
	}
	if strings.Contains(outputs["upload JSON"], now.Format("2006-01-02")) {
		t.Error("absolute time serialized")
	}
}

func TestReportCodeIsBounded(t *testing.T) {
	for in, want := range map[string]string{"": "", "1": "1", "99": "99", "100": "", "+1": "", "01": "", "1\n": "", "id-5": ""} {
		if got := reportErrorCode(in); got != want {
			t.Errorf("reportErrorCode(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestReportFallbackRejectsUnvalidatedFields(t *testing.T) {
	for _, f := range []func(*support.Report){
		func(s *support.Report) { s.Version = "private-build" },
		func(s *support.Report) { s.LogState = "private-log" },
		func(s *support.Report) { s.CurrentRegion = &support.RegionInfo{Site: "private-site"} },
		func(s *support.Report) { s.Selection = &support.Selection{Relay: "private-relay"} },
		func(s *support.Report) { s.Events[0].Stage = "private-stage" },
		func(s *support.Report) { s.Events[0].Route = "private-route" },
		func(s *support.Report) { s.Events[0].RegionInfo = support.RegionInfo{PartyRegion: "private-party"} },
		func(s *support.Report) { s.Events[0].Region = "private-region" },
		func(s *support.Report) { s.Events[0].FailedAt = "private-error" },
		func(s *support.Report) { s.Events[0].Evidence = "private-evidence" },
		func(s *support.Report) { s.Events[0].Mode = "private-mode" },
	} {
		s := support.Report{Version: "dev", Events: []support.Event{{Stage: "Ошибка входа", Route: "неизвестно"}}}
		f(&s)
		if s.Valid() || fallbackSnapshotText(s) != "" {
			t.Fatal("unreviewable free-form field accepted")
		}
	}
}
