package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestProfileCheckTargets(t *testing.T) {
	if got := (profileTargets{youtube: true}).probes(); len(got) != 2 || got[0].service != "YouTube" || got[1].service != "YouTube CDN" {
		t.Fatalf("unexpected YouTube probes: %v", got)
	}
	if got := (profileTargets{allIPv4: true}).probes(); len(got) != 4 {
		t.Fatalf("all IPv4 should test each service: %v", got)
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
