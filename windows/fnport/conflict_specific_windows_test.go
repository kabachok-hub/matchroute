package main

import (
	"testing"
	"time"
)

func TestSpecificConflictScope(t *testing.T) {
	const h = "ВПН «happ-default-tun»"
	const z = "Zapret (winws.exe)"
	for _, c := range []struct {
		target, exe string
		ok          bool
	}{
		{h, "happd.exe", true}, {h, "Happ.exe", false}, {h, "xray.exe", false}, {h, "winws.exe", false},
		{z, "WINWS.EXE", true}, {z, "winws2.exe", false}, {z, "happd.exe", false}, {"ВПН «other»", "happd.exe", false}} {
		if matchesService(c.target, c.exe) != c.ok {
			t.Fatal(c)
		}
	}
	k := new(checker)
	k.auto.Result = &autoSetupResult{Conflict: h}
	k.refreshConflict(h, z)
	if k.auto.Result.Conflict != z {
		t.Fatal("stale target")
	}
	k.refreshConflict(h, "")
	if k.auto.Result == nil {
		t.Fatal("cleared unrelated warning")
	}
	k.refreshConflict(z, "")
	if k.auto.Result != nil {
		t.Fatal("failed to clear")
	}
}
func TestSpecificConflictWait(t *testing.T) {
	const h = "ВПН «happ-default-tun»"
	for _, want := range []string{"", h, "Zapret (winws.exe)"} {
		now := time.Unix(1, 0)
		calls := 0
		r := waitSpecificConflict(h, conflictCleanupReport{Closed: []string{"Happ"}}, func() string {
			calls++
			if calls == 1 {
				return h
			}
			if calls <= 3 {
				return ""
			}
			return want
		}, func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) })
		if r.Remaining != want || calls < 4 || calls > 34 {
			t.Fatal(want, r, calls)
		}
	}
}
