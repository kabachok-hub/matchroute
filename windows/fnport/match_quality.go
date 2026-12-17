package main

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Fortnite publishes a summary at phase end. These are not live HUD samples.
// Keep only numeric fields. Ignore matchmaking estimates, QoS and other logs.
type phaseQuality struct {
	at, lastWarning, repeat      time.Time
	ping, peak, jitter           float64
	hasPing, hasJitter, hasDrops bool
	inRun, outRun                int
}

func (q *phaseQuality) read(data []byte, since, now time.Time) {
	for line := range bytes.Lines(data) {
		if len(line) < 32 || len(line) > 8192 || line[0] != '[' {
			continue
		}
		_, msg, ok := bytes.Cut(line[26:], []byte("]"))
		if !ok {
			continue
		}
		warning := bytes.HasPrefix(msg, []byte("LogNetPlayerMovement: Warning: CreateSavedMove: Hit limit of ")) && bytes.Contains(msg, []byte("saved moves"))
		stats, summary := bytes.CutPrefix(msg, []byte("LogFortAnalyticsEvent: Display: Core.EndGamePhase_ClientMetrics "))
		if !warning && !summary {
			continue
		}
		at := fortniteTime(line)
		if at.IsZero() || at.Before(since) || at.After(now.Add(2*time.Second)) {
			continue
		}
		if warning {
			if !at.After(q.lastWarning) {
				continue
			}
			gap := at.Sub(q.lastWarning)
			if gap >= time.Second && gap <= 20*time.Second {
				q.repeat = at
			}
			if gap >= time.Second {
				q.lastWarning = at
			}
			continue
		}
		if at.Before(q.at) {
			continue
		}
		general := bytes.HasPrefix(stats, []byte("General Stats: "))
		drops := bytes.HasPrefix(stats, []byte("OutOfOrder Stats: "))
		if !general && !drops {
			continue
		}
		fields := strings.Fields(string(stats))
		value := func(key string) (float64, bool) {
			for i, k := range fields[:len(fields)-1] {
				if k == key+":" {
					v, err := strconv.ParseFloat(fields[i+1], 64)
					return v, err == nil && v >= 0 && v < 9999
				}
			}
			return 0, false
		}
		next := *q
		if at.After(q.at) {
			next = phaseQuality{at: at, lastWarning: q.lastWarning, repeat: q.repeat}
		}
		if general {
			ping, a := value("PingRTT")
			peak, b := value("MaxPing")
			if !a || !b || ping <= 0 || peak <= 0 {
				continue
			}
			next.ping, next.peak, next.hasPing = ping, peak, true
			next.jitter, next.hasJitter = value("AverageJitter")
			if !next.hasJitter {
				next.jitter = 0
			}
		} else {
			in, a := value("LongestRunOfDroppedInPackets")
			out, b := value("LongestRunOfDroppedOutPackets")
			if !a || !b {
				continue
			}
			next.inRun, next.outRun, next.hasDrops = int(in), int(out), true
		}
		*q = next
	}
}
func (q phaseQuality) summary() string {
	var parts []string
	if q.hasPing {
		parts = append(parts, fmt.Sprintf("RTT %.0f мс, пик %.0f мс", q.ping, q.peak))
	}
	if q.hasJitter {
		parts = append(parts, fmt.Sprintf("разброс %.0f мс", q.jitter))
	}
	if q.hasDrops {
		parts = append(parts, fmt.Sprintf("серии потерь вх/исх %d/%d", q.inRun, q.outRun))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Fortnite (" + q.at.Local().Format("15:04:05") + ") — " + strings.Join(parts, ", ") + "."
}

// Gaps measure pauses between replies, never round-trip latency.
// Require outbound activity so idle periods don't count as loss.
type streamTiming struct {
	outAtLast          int64
	peak               time.Duration
	gaps               int
	gapStart, repeated time.Time
}

func (f *uflow) observeArrival(now time.Time) {
	t := &f.timing
	n := f.totalOut.Load()
	gap := now.Sub(f.lastGameReply)
	if !f.lastGameReply.IsZero() && gap >= 500*time.Millisecond && n-t.outAtLast >= 5 {
		t.peak = max(t.peak, gap)
		if now.Sub(t.gapStart) > 20*time.Second {
			t.gaps = 0
			t.gapStart = now
		}
		t.gaps++
		if t.gaps >= 3 {
			t.repeated = now
		}
	}
	t.outAtLast = n
}
func (h matchHealth) problem(start, now time.Time) string {
	q := h.quality
	// Allow the next log poll to pick up a return to the lobby.
	if q.hasPing && now.Sub(q.at) >= 4*time.Second && !q.at.Before(start) && (q.ping >= 250 || q.peak >= 400) {
		return q.summary()
	}
	if !h.repeated.IsZero() && h.repeated.After(start) && now.Sub(h.repeated) < time.Minute {
		return "За 20 секунд ответы игрового сервера несколько раз прерывались минимум на полсекунды."
	}
	if q.repeat.After(start) && now.Sub(q.repeat) < time.Minute {
		return "Fortnite несколько раз сообщил о задержке подтверждений движения. Точный пинг неизвестен."
	}
	return ""
}
