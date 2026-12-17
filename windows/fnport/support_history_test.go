package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSupportSnapshot(t *testing.T) {
	now := time.Now()
	c := controller{st: stateOn}
	for i := range 17 {
		at := now.Add(time.Duration(i-17) * time.Second)
		m := matchEvent{at: at, phase: returnedMatch, detail: "secret line", code: "999"}
		c.support.record(at, m, matchHealth{route: "secret label", quality: phaseQuality{at: at, hasPing: true, ping: 96, peak: 904}}, contentHealth{})
	}
	s := c.supportSnapshot(now, &autoSetupResult{VPNLabel: "secret VPN", Err: "secret"})
	b, _ := json.Marshal(s)
	if !s.Valid() || len(s.Events) != 16 || strings.Contains(string(b), "secret") || strings.Contains(string(b), "When") || !strings.Contains(previewText(s), "904") || len(c.supportEvents(now.Add(31*time.Minute))) != 0 {
		t.Fatal("snapshot mismatch")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201); w.Write([]byte("MR-0123456789AB")) }))
	defer srv.Close()
	if uploadSnapshot(srv.URL, s) != "MR-0123456789AB" {
		t.Fatal("upload")
	}
	s.Events[0].Route = "secret"
	if uploadSnapshot(srv.URL, s) != "" {
		t.Fatal("invalid sent")
	}
}

func TestOverviewReport(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		phase matchPhase
		want  bool
	}{
		{waitingMatch, false}, {searchingMatch, false}, {joinedSession, false}, {confirmedMatch, false}, {returnedMatch, false}, {failedMatch, true}, {silentMatch, true},
	} {
		if offerMatchReport(stateOn, false, matchEvent{phase: tc.phase}, matchHealth{}, contentHealth{}, autoSetupSnapshot{}, now) != tc.want {
			t.Fatal(tc.phase)
		}
	}
	c := controller{st: stateOff, err: "private path"}
	s := c.supportSnapshot(now, nil)
	if !s.Valid() || strings.Contains(previewText(s), "private") || !offerMatchReport(stateOff, true, matchEvent{}, matchHealth{}, contentHealth{}, autoSetupSnapshot{}, now) {
		t.Fatal("startup")
	}
	h := matchHealth{quality: phaseQuality{at: now.Add(-time.Minute), hasPing: true, ping: 96}}
	if !offerMatchReport(stateOn, false, matchEvent{phase: confirmedMatch}, h, contentHealth{}, autoSetupSnapshot{}, now) || offerMatchReport(stateOn, false, matchEvent{phase: returnedMatch}, h, contentHealth{}, autoSetupSnapshot{}, now) {
		t.Fatal("past match")
	}
	if !offerMatchReport(stateOn, false, matchEvent{}, matchHealth{}, contentHealth{at: now, delta: 4}, autoSetupSnapshot{}, now) {
		t.Fatal("content")
	}
	if !offerMatchReport(stateOff, false, matchEvent{}, matchHealth{}, contentHealth{}, autoSetupSnapshot{Result: &autoSetupResult{}}, now) {
		t.Fatal("setup")
	}
}
