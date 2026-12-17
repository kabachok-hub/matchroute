package main

import (
	"strings"
	"testing"
	"time"
)

func TestPhaseQuality(t *testing.T) {
	start := time.Date(2026, 12, 17, 11, 38, 53, 0, time.UTC)
	now := start.Add(5 * time.Minute)
	prefix := "[2026.12.17-11.42.14:931][198]LogFortAnalyticsEvent: Display: Core.EndGamePhase_ClientMetrics "
	general := prefix + "General Stats: CPU: PrivateExample NetworkType: Ethernet PingRTT: 120 PingRTTInclFrame: 135 MaxPing: 792.80 AverageJitter: 21.83\r\n"
	drops := prefix + "OutOfOrder Stats: LongestRunOfDroppedInPackets: 56 LongestRunOfDroppedOutPackets: 28\r\n"
	var q phaseQuality
	q.read([]byte(general), start, now)
	q.read([]byte(drops), start, now)
	h := matchHealth{quality: q}
	if q.ping != 120 || q.peak != 792.80 || q.jitter != 21.83 || q.inRun != 56 || q.outRun != 28 || h.problem(start, now) == "" || strings.Contains(q.summary(), "PrivateExample") {
		t.Fatal(q)
	}
	for _, data := range []string{strings.Replace(general, "LogFortAnalyticsEvent", "LogChat", 1), strings.Replace(general, "792.80", "NaN", 1), strings.Replace(general, "120", "9999", 1), strings.Replace(general, "11.42.", "11.32.", 1)} {
		var bad phaseQuality
		bad.read([]byte(data), start, now)
		if bad.hasPing {
			t.Fatal("untrusted sample")
		}
	}
	warning := "[2026.12.17-11.43.31:001][123]LogNetPlayerMovement: Warning: CreateSavedMove: Hit limit of 96 saved moves (timing out or very bad ping?)\n"
	h = matchHealth{}
	h.quality.read([]byte(warning+warning), start, now)
	if h.problem(start, now) != "" {
		t.Fatal("duplicate warning")
	}
	h.quality.read([]byte(strings.Replace(warning, "31:001", "37:003", 1)), start, now)
	if h.problem(start, now) == "" || h.problem(start, now.Add(time.Minute)) != "" {
		t.Fatal("repeat warning")
	}
}
func TestMatchReplyPauses(t *testing.T) {
	start := time.Now()
	f := uflow{lastGameReply: start}
	for i := 1; i <= 4; i++ {
		now := start.Add(time.Duration(i) * time.Second)
		f.observeArrival(now)
		f.lastGameReply = now
	}
	if f.timing.peak != 0 {
		t.Fatal("idle")
	}
	for i := 5; i <= 7; i++ {
		now := start.Add(time.Duration(i) * time.Second)
		f.totalOut.Add(30)
		f.observeArrival(now)
		f.lastGameReply = now
	}
	if f.timing.repeated.IsZero() || f.timing.peak != time.Second {
		t.Fatal(f.timing)
	}
}
