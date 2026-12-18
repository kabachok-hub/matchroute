package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func matchRTTLog(at time.Time, payload string) string {
	return fmt.Sprintf("[%s:%03d][123]LogFortAnalyticsEvent: Display: Core.EndGamePhase_ClientMetrics %s\n", at.UTC().Format("2006.01.02-15.04.05"), at.Nanosecond()/1_000_000, payload)
}

func TestMatchRTTSurvivesSeparatePacketLossRecords(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	summary := matchRTTLog(at, "General Stats: PingRTT: 90 PingRTTInclFrame: 135 MaxPing: 110 AverageJitter: 4")
	drops := matchRTTLog(at.Add(time.Millisecond), "OutOfOrder Stats: LongestRunOfDroppedInPackets: 2 LongestRunOfDroppedOutPackets: 5")
	for _, tc := range []struct {
		name    string
		batches []string
	}{
		{"same poll", []string{summary + drops}},
		{"separate polls", []string{summary, drops}},
		{"overlapping log tail", []string{drops, summary, drops}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q phaseQuality
			for _, b := range tc.batches {
				q.read([]byte(b), at.Add(-time.Minute), at.Add(time.Second))
			}
			if !q.hasPing || q.ping != 90 || q.peak != 110 || !q.at.Equal(at) || !q.hasDrops || q.inRun != 2 || q.outRun != 5 {
				t.Fatalf("exact RTT and loss records must survive independently: %+v", q)
			}
		})
	}
}

func TestMatchPacketLossNeverBecomesMeasuredRTT(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	raw := matchRTTLog(at, "OutOfOrder Stats: LongestRunOfDroppedInPackets: 98 LongestRunOfDroppedOutPackets: 74")
	raw += matchRTTLog(at.Add(time.Second), "General Stats: PingRTT: 90 MaxPing: 110")
	var q phaseQuality
	q.read([]byte(raw), at.Add(-time.Second), at.Add(500*time.Millisecond))
	if q.hasPing || strings.Contains(q.summary(), "RTT") || !strings.Contains(q.summary(), "98/74") {
		t.Fatalf("future log or loss counters became a ping: %+v", q)
	}
}

func TestMatchRTTAndPacketLossScopedIndependently(t *testing.T) {
	entry := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	lobby := entry.Add(time.Minute)
	now := lobby.Add(5 * time.Second)
	var prior, bad phaseQuality
	prior.read([]byte(matchRTTLog(entry.Add(time.Second), "General Stats: PingRTT: 87 MaxPing: 101")), entry, now)
	bad.read([]byte(matchRTTLog(lobby, "OutOfOrder Stats: LongestRunOfDroppedInPackets: 900 LongestRunOfDroppedOutPackets: 50")), entry, now)
	got := qualityInsideMatch(bad, prior, entry, lobby, now)
	if !got.hasPing || got.ping != 87 || got.hasDrops {
		t.Fatalf("post-lobby data polluted result: %+v", got)
	}
	got = qualityInsideMatch(bad, phaseQuality{}, entry, lobby.Add(time.Second), now)
	if got.hasPing || !got.hasDrops || got.inRun != 900 {
		t.Fatalf("valid loss-only summary lost: %+v", got)
	}
}

func TestShortMatchReportKeepsRTTAndPacketLossSourceSeparate(t *testing.T) {
	entry := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	now := entry.Add(10 * time.Second)
	var q phaseQuality
	raw := matchRTTLog(entry.Add(time.Second), "General Stats: PingRTT: 90 MaxPing: 110")
	raw += matchRTTLog(entry.Add(4*time.Second), "OutOfOrder Stats: LongestRunOfDroppedInPackets: 2 LongestRunOfDroppedOutPackets: 5")
	q.read([]byte(raw), entry, now)
	c := controller{st: stateOn, match: matchEvent{at: entry, phase: confirmedMatch}, health: matchHealth{matchAt: entry, quality: q}}
	trial := &gameTrial{}
	trial.pick.Store(&gamePick{route: relayPath})
	c.eng = &engine{trial: trial}
	report := c.shortReportAt(now)
	if !strings.Contains(report, "сводка этапа") || !strings.Contains(report, "RTT 90 мс") ||
		!strings.Contains(report, "серии потерь вх/исх 2/5") || strings.Contains(report, "10:00:0") ||
		!strings.Contains(report, "Выбран для игры: MASQUE") || !strings.Contains(report, "Игровые пакеты через MASQUE не зафиксированы") {
		t.Fatal(report)
	}
}
