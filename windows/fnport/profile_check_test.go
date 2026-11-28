package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestProfileCheckTargets(t *testing.T) {
	if got := (profileTargets{youtube: true}).probes(); len(got) != 2 || got[0].service != "YouTube" || got[1].service != "YouTube CDN" {
		t.Fatalf("unexpected YouTube probes: %v", got)
	}
	if got := (profileTargets{allIPv4: true}).probes(); len(got) != 4 {
		t.Fatalf("all IPv4 should test each service: %v", got)
	}
}

func TestProfileCheckCandidatesSortedByLowestPing(t *testing.T) {
	orig := measureProfilePingFunc
	defer func() { measureProfilePingFunc = orig }()
	measureProfilePingFunc = func(_ context.Context, _ string, raw json.RawMessage, _ string) (time.Duration, error) {
		switch string(raw) {
		case `{"type":"socks","server":"slow.example","server_port":1080}`:
			return 180 * time.Millisecond, nil
		case `{"type":"socks","server":"fast.example","server_port":1080}`:
			return 25 * time.Millisecond, nil
		case `{"type":"socks","server":"mid.example","server_port":1080}`:
			return 60 * time.Millisecond, nil
		default:
			return 0, context.DeadlineExceeded
		}
	}
	s := settings{
		Connection: connectionSettings{
			Protocol: "off",
			Subscription: &connectionSubscription{
				URL: "https://example.org/sub",
				Nodes: []subscriptionNode{
					{ID: "1", Name: "Slow", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"slow.example","server_port":1080}`)},
					{ID: "2", Name: "Dead", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"dead.example","server_port":1080}`)},
					{ID: "3", Name: "Fast", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"fast.example","server_port":1080}`)},
					{ID: "4", Name: "Mid", Protocol: "socks", Config: json.RawMessage(`{"type":"socks","server":"mid.example","server_port":1080}`)},
				},
			},
		},
	}
	got := profileCheckCandidatesWithContext(context.Background(), s, true)
	if len(got) != 4 {
		t.Fatalf("got %d candidates, want 4", len(got))
	}
	if got[0].label != "Fast" || got[1].label != "Mid" || got[2].label != "Slow" || got[3].label != "Dead" {
		t.Fatalf("unexpected candidate order: %+v", got)
	}
}

func TestProfileCheckApplyPreservesOtherSettings(t *testing.T) {
	before := settings{Connection: connectionSettings{Protocol: "warp", Epic: true, Domains: []string{"example.org"}}}
	result := profileCheckResult{
		before: before, targets: profileTargets{youtube: true},
		profile: &profileCheckCandidate{conn: connectionSettings{Protocol: "warp"}},
	}
	after := before
	after.FakeTTL = 7
	if err := result.apply(&after); err != nil {
		t.Fatal(err)
	}
	if !after.Connection.Enabled || !after.Connection.YouTube || after.Connection.Epic || after.Connection.Discord ||
		!reflect.DeepEqual(after.Connection.Domains, before.Connection.Domains) || after.FakeTTL != 7 {
		t.Fatal("application did not scope the recommendation to the selected services")
	}
	after = before
	after.Adapter = "Other Ethernet"
	if err := result.apply(&after); err == nil {
		t.Fatal("stale recommendation accepted after an adapter change")
	}

	bypassRes := profileCheckResult{
		before:  before,
		targets: profileTargets{allIPv4: true, bypassGames: true},
		profile: &profileCheckCandidate{conn: connectionSettings{Protocol: "warp"}},
	}
	after = before
	if err := bypassRes.apply(&after); err != nil {
		t.Fatal(err)
	}
	if !after.Connection.AllIPv4 || !after.Connection.BypassGames || !hasGameID(after.Connection.BypassGameIDs, "fortnite") {
		t.Fatalf("bypassGames not applied: %+v", after.Connection)
	}
}

func TestProfileCheckRejectsBlockedSite(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/available":
			w.WriteHeader(http.StatusOK)
		case "/epic-ws":
			w.WriteHeader(http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	probe := profileProbe{url: server.URL + "/available"}
	if !probe.check(context.Background(), server.Client()) {
		t.Fatal("successful HTTP response rejected")
	}
	epicProbe := profileProbe{url: server.URL + "/epic-ws", allowEpic: true}
	if !epicProbe.check(context.Background(), server.Client()) {
		t.Fatal("Epic matchmaking HTTP 400 response rejected")
	}
	if probe = (profileProbe{url: server.URL + "/epic-ws"}); probe.check(context.Background(), server.Client()) {
		t.Fatal("non-Epic HTTP 400 response accepted")
	}
	probe.url = server.URL + "/blocked"
	if probe.check(context.Background(), server.Client()) {
		t.Fatal("blocked HTTP response accepted")
	}
	epicProbe.url = server.URL + "/blocked"
	if epicProbe.check(context.Background(), server.Client()) {
		t.Fatal("blocked Epic HTTP 403 response accepted")
	}
}
