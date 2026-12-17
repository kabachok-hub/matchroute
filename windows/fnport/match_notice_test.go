package main

import (
	"strings"
	"testing"
	"time"
)

func TestMatchNotice(t *testing.T) {
	now := time.Now()
	i := matchIncident{At: now.Add(-10 * time.Hour), Code: 5}
	title, body := matchNotice(false, matchEvent{}, i, now)
	if title != "Нужна проверка" || !strings.Contains(body, "№5 · 10 ч назад") {
		t.Fatal(title, body)
	}
	for _, m := range []matchEvent{{phase: confirmedMatch}, {phase: searchingMatch}, {phase: failedMatch, code: "1", repair: true}, {phase: silentMatch}} {
		title, body = matchNotice(true, m, i, now)
		if strings.Contains(title+body, "№5") {
			t.Fatal("old warning", title, body)
		}
		if m.repair && (!strings.Contains(title, "№1") || !strings.Contains(body, "Решить проблему")) {
			t.Fatal(title, body)
		}
	}
	_, body = matchNotice(true, matchEvent{}, i, now.Add(24*time.Hour))
	if strings.Contains(body, "№5") {
		t.Fatal("expired incident")
	}
}
