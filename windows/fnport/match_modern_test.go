package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestModernMatch(t *testing.T) {
	now := time.Date(2026, 12, 17, 11, 39, 0, 0, time.UTC)
	start := now.Add(-time.Minute)
	header := "[2026.12.17-11.38.44:402][265]LogMatchmaking: [FortLinksMatchmaking:test][client_match_assigned]\r\n"
	if latestMatchEvent([]byte(header), start, now).phase != joinedSession {
		t.Fatal("assignment")
	}
	data := header + "[2026.12.17-11.38.53:254][934]LogMatchmaking: [FortLinksMatchmaking:test][flow_summary] \r\nMatchmaking Flow Summary: \r\n\r\nTest - 39s 329ms\r\nFlow finished successfully\r\nResult: Completed\r\nSteps:\r\n\tJoinSession - 1s - Completed:\r\n\tTravelToSession - Immediate - Completed:\r\n"
	if latestMatchEvent([]byte(data), start, now).phase != traveledSession {
		t.Fatal("partial travel")
	}
	data += "\tWaitForPostTravel - 2s - Completed:\r\n"
	if latestMatchEvent([]byte(data), start, now).phase != confirmedMatch {
		t.Fatal("no confirmation")
	}
	if latestMatchEvent([]byte(data), now, now).phase != waitingMatch {
		t.Fatal("old match")
	}
	failed := strings.Replace(data, "JoinSession - 1s - Completed:", "JoinSession - 1s - Failed:", 1)
	if !latestMatchEvent([]byte(failed), start, now).repair {
		t.Fatal("failure ignored")
	}
	path := t.TempDir() + "/FortniteGame.log"
	if err := os.WriteFile(path, []byte(data+strings.Repeat("padding\n", 70000)), 0600); err != nil {
		t.Fatal(err)
	}
	var cursor matchLogCursor
	event, ok := cursor.read(path, start, now)
	if !ok || event.phase != confirmedMatch {
		t.Fatal("expected confirmation")
	}
	var again matchLogCursor
	start = now.Add(40 * time.Second)
	old, ok := again.read(path, start, start.Add(2*time.Second))
	if !ok || old.phase != previousMatch || old.repair {
		t.Fatal("old match attributed to new session")
	}
}
