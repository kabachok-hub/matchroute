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
	at, dropAt                   time.Time // RTT and loss summaries can be written at different times.
	lastWarning, repeat          time.Time
	ping, peak, jitter           float64
	hasPing, hasJitter, hasDrops bool
	inRun, outRun                int
}

func (q *phaseQuality) read(data []byte, since, now time.Time) {
	for line := range bytes.Lines(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))) {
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
		if at.IsZero() || at.Before(since) || at.After(now) {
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
		if general {
			if at.Before(q.at) {
				continue
			}
			ping, a := value("PingRTT")
			peak, b := value("MaxPing")
			if !a || !b || ping <= 0 || peak <= 0 {
				continue
			}
			q.at, q.ping, q.peak, q.hasPing = at, ping, peak, true
			q.jitter, q.hasJitter = value("AverageJitter")
			if !q.hasJitter {
				q.jitter = 0
			}
		} else {
			if at.Before(q.dropAt) {
				continue
			}
			in, a := value("LongestRunOfDroppedInPackets")
			out, b := value("LongestRunOfDroppedOutPackets")
			if !a || !b {
				continue
			}
			q.dropAt, q.inRun, q.outRun, q.hasDrops = at, int(in), int(out), true
		}
	}
}
func (q phaseQuality) summary() string {
	return q.summaryTimes(func(at time.Time) string { return at.Local().Format("15:04:05") })
}

func (q phaseQuality) summaryTimes(when func(time.Time) string) string {
	var parts []string
	if q.hasPing {
		ping := fmt.Sprintf("Fortnite, сводка этапа (%s) — RTT %.0f мс, пик %.0f мс", when(q.at), q.ping, q.peak)
		if q.hasJitter {
			ping += fmt.Sprintf(", разброс %.0f мс", q.jitter)
		}
		parts = append(parts, ping+".")
	}
	if q.hasDrops {
		parts = append(parts, fmt.Sprintf("Fortnite (%s) — серии потерь вх/исх %d/%d.", when(q.dropAt), q.inRun, q.outRun))
	}
	return strings.Join(parts, " ")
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
