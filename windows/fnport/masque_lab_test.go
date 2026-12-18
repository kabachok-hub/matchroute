package main

import (
	"context"
	"crypto/rand"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestMasqueLoopback(t *testing.T) {
	if r := runMasqueTest(""); !strings.Contains(r, "60 из 60") {
		t.Fatal(r)
	} else {
		t.Log(r)
	}
	for _, s := range []string{"http://test", "https://user:pass@host", "https://host/path", "https://host?key=value"} {
		if _, err := masqueTemplate(s); err == nil {
			t.Fatal(s)
		}
	}
}

func TestGameTrialScope(t *testing.T) {
	e := &engine{}
	f := &uflow{match: true}
	f.key.dst = netip.MustParseAddrPort("3.66.90.173:9001")
	if e.trialMatch(f) {
		t.Fatal("trial enabled by default")
	}
	e.trial = &gameTrial{}
	if !e.trialMatch(f) {
		t.Fatal("missed game")
	}
	f.match = false
	if e.trialMatch(f) {
		t.Fatal("unrelated flow")
	}
	f.match = true
	for _, dst := range []string{"127.0.0.1:9001", "192.168.1.1:9001", "3.66.90.173:15001", "3.66.90.173:22222", "3.66.90.173:443"} {
		f.key.dst = netip.MustParseAddrPort(dst)
		if e.trialMatch(f) {
			t.Fatal(dst)
		}
	}
}

func TestLocalGamePayload(t *testing.T) {
	template, target, conf, closeAll, err := localMasque()
	if err != nil {
		t.Fatal(err)
	}
	defer closeAll()
	g := gameTrial{conf: conf, endpoint: netip.MustParseAddrPort(strings.TrimSuffix(strings.TrimPrefix(template, "https://"), masquePath))}
	c, err := g.dial(context.Background(), netip.MustParseAddrPort(target))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stop := time.AfterFunc(3*time.Second, func() { c.Close() })
	defer stop.Stop()
	for _, sz := range []int{1200, 1250, 1280} {
		p := make([]byte, sz)
		rand.Read(p)
		if _, err = c.Write(p); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 1500)
		n, err := c.Read(b)
		if err != nil || n != sz || string(b[:n]) != string(p) {
			t.Fatal(sz, err)
		}
		t.Log(sz)
	}
}
