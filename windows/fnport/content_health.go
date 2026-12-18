package main

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Fortnite reports cumulative HTTP errors and a snapshot of the streaming queue.
// An empty queue may retain the last duration for minutes.
type contentHealth struct {
	at, slowSince               time.Time
	pending, avg, errors, delta int
}

func (h *contentHealth) read(data []byte, since, now time.Time) {
	const prefix = "LogIoStoreOnDemand: Http: Category: Streaming, "
	for raw := range bytes.Lines(data) {
		if len(raw) < 28 || len(raw) > 8192 || !bytes.Contains(raw, []byte(prefix)) {
			continue
		}
		_, rest, ok := bytes.Cut(raw[26:], []byte("]"))
		if !ok || !bytes.HasPrefix(rest, []byte(prefix)) {
			continue
		}
		at := fortniteTime(raw)
		if !at.After(h.at) || at.Before(since) || at.After(now.Add(2*time.Second)) {
			continue
		}
		s := contentHealth{at: at, pending: -1, avg: -1, errors: -1}
		for field := range strings.SplitSeq(string(rest[len(prefix):]), ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(field), "=")
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 100000000 {
				continue
			}
			switch k {
			case "CurPending":
				s.pending = n
			case "CurDurationMsAvg":
				s.avg = n
			case "Error":
				s.errors = n
			}
		}
		if s.pending < 0 || s.avg < 0 || s.errors < 0 {
			continue
		}
		fresh := h.fresh(at) && s.errors >= h.errors
		if fresh {
			s.delta = s.errors - h.errors
		}
		if s.pending > 0 && s.avg >= 5000 {
			s.slowSince = at
			if fresh && !h.slowSince.IsZero() {
				s.slowSince = h.slowSince
			}
		}
		*h = s
	}
}
func (h contentHealth) fresh(now time.Time) bool {
	return !h.at.IsZero() && now.Sub(h.at) <= 150*time.Second && now.Sub(h.at) >= -2*time.Second
}
func (h contentHealth) problem(now time.Time) bool {
	return h.fresh(now) && (h.delta >= 3 || (!h.slowSince.IsZero() && h.at.Sub(h.slowSince) >= 30*time.Second))
}
func (h contentHealth) summary() string {
	return h.summaryWithPrefix("Ресурсы в " + h.at.Local().Format("15:04:05"))
}

func (h contentHealth) summaryWithPrefix(prefix string) string {
	if h.at.IsZero() {
		return ""
	}
	line := fmt.Sprintf("%s: в очереди %d", prefix, h.pending)
	if h.pending > 0 {
		line += fmt.Sprintf(", среднее время %d мс", h.avg)
	}
	return line + fmt.Sprintf(", новых ошибок %d.", h.delta)
}

func (t *tcpRelay) preferContent(name string, now time.Time) bool {
	if t.assetUntil.Load() <= now.Unix() {
		return false
	}
	switch strings.ToLower(strings.TrimSuffix(name, ".")) {
	case "egs-cloudfront-chunks.epicgamescdn.com", "epicgames-download1.akamaized.net", "egdownload.fastly-edge.com":
		return true
	}
	return false
}
