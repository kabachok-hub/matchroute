package main

import (
	"context"
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestSearchDepth(t *testing.T) {
	var list []profileCheckCandidate
	for i := 0; i < 42; i++ {
		list = append(list, profileCheckCandidate{label: fmt.Sprint(i), ping: time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: []byte(fmt.Sprintf(`{"server":"node%d.example"}`, i))}})
	}
	for m, want := range []int{8, 16, 32} {
		got := searchOrder(searchMode(m), list, nil, "")
		if len(got) != want {
			t.Fatalf("mode %d got %d", m, len(got))
		}
	}
}
func TestLateDropSameFlow(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		buf := make([]byte, 2048)
		for seq := 0; ; seq++ {
			n, e := server.Read(buf)
			if e != nil {
				return
			}
			if seq < qos.Pkts {
				if _, e = server.Write(buf[:n]); e != nil {
					return
				}
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	r := probeSeries(ctx, client, 2)
	if r.OK || r.Got != 30 || r.Sent != 60 || r.Cutoff != 30 || r.LossPct != 50 {
		t.Fatalf("missed delayed interruption: %+v", r)
	}
}
func TestSeparateGameRoute(t *testing.T) {
	s := defaultSettings()
	s.Warp = testFakeKeys()
	s.Connection.Enabled = true
	s.Connection.AllIPv4 = true
	game := vpnEvalResult{RequiredOK: true, UDP: tunnelUDPReport{OK: true}, Candidate: profileCheckCandidate{conn: s.Connection, label: "game"}}
	web := vpnEvalResult{RequiredOK: true, AllServicesOK: true, Candidate: profileCheckCandidate{conn: connectionSettings{Protocol: "socks", Config: []byte(`{"type":"socks","server":"de.example","server_port":1080}`)}, label: "web"}}
	var res autoSetupResult
	splitGameRoute(&res, &s, game, []vpnEvalResult{game, web})
	node, ok := gameCandidate(s)
	if !ok || node.Protocol != "warp" || s.Connection.Protocol != "socks" || res.ChosenMode != "dual" {
		t.Fatal("missing second route")
	}
	s.Warp = warpSettings{}
	if _, ok := gameCandidate(s); ok {
		t.Fatal("missing key treated as usable")
	}
}
func TestMatchHistoryPrivateAndBounded(t *testing.T) {
	file := filepath.Join(t.TempDir(), "history.json")
	now := time.Now()
	for i := 0; i < 30; i++ {
		if err := saveMatch(file, matchRecord{Network: "net", Node: fmt.Sprint(i), When: now, Replies: 30}); err != nil {
			t.Fatal(err)
		}
	}
	rec := readMatches(file)
	if len(rec) != 24 || provenHint(rec, "net", now) != "29" || provenHint(rec, "other", now) != "" || provenHint(rec, "net", now.Add(8*24*time.Hour)) != "" {
		t.Fatal("bad history")
	}
}

func TestStableRoutes(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "history")
	r := matchRecord{Network: "a", Node: "steady", Session: now, When: now, Replies: 50, Ping: 55}
	for _, name := range []string{"steady", "lag", "lag"} {
		r.Node = name
		if name == "lag" {
			r.Ping = 30
			r.Stalls = 1
		}
		if err := saveMatch(path, r); err != nil {
			t.Fatal(err)
		}
	}
	records := readMatches(path)
	if len(records) != 2 || provenHint(records, "a", now) != "steady" {
		t.Fatal(records)
	}
}

func TestRecoveryBoundaries(t *testing.T) {
	now := time.Now()
	cur := settings{Fake: "old"}
	failed := settings{Fake: "failed"}
	p, err := completeProfile(cur)
	if err != nil {
		t.Fatal(err)
	}
	p.Network = "here"
	p.SavedAt = now
	cur.LastMatch = &p
	cur.Fake = "new"
	if got, ok := recoveryTarget(cur, failed, "here", now, repairPlan{}); !ok || got.Fake != "old" {
		t.Fatal("missing recovery")
	}
	for _, test := range []struct {
		network string
		at      time.Time
		plan    repairPlan
	}{{"elsewhere", now, repairPlan{}}, {"here", now.Add(8 * 24 * time.Hour), repairPlan{}}, {"here", now, repairPlan{failed: map[string]bool{"direct": true}}}} {
		if _, ok := recoveryTarget(cur, failed, test.network, test.at, test.plan); ok {
			t.Fatal("unsafe recovery")
		}
	}
}
