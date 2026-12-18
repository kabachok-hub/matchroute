package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func recoveryFixture(t *testing.T) (*controller, retryGuard, time.Time) {
	t.Helper()
	start := time.Date(2026, 12, 17, 11, 40, 0, 0, time.UTC)
	now := start.Add(30 * time.Second)
	const log = "[2026.12.17-11.40.10:001][ 22]LogFortUI: Matchmaking Error (#1)\n" +
		"[2026.12.17-11.40.12:000][110]LogFortPerformance: Display: Creating new Performance Chart for phase: Frontend_AthenaLobby_C\n"
	path := filepath.Join(t.TempDir(), "match.log")
	if err := os.WriteFile(path, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	var cursor matchLogCursor
	m, ok := cursor.read(path, start, now)
	if !ok {
		t.Fatal("fixture did not observe a failed match")
	}
	c := &controller{st: stateOn, eng: &engine{sessionNetwork: "fixture-wifi"}, guide: cursor.guide, match: m, watchPath: path, watchCursor: cursor, retryArmed: true}
	guard := c.retryCandidate(now)
	if guard.eng == nil || !cursor.safeToRetry(path, m.at, now) {
		t.Fatal("fixture did not establish current failure and explicit lobby")
	}
	return c, guard, now
}

func TestRecoveryGuardRequiresCertainLobbyAndNetwork(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*controller)
	}{
		{"confirmed match", func(c *controller) { c.match.phase = confirmedMatch }},
		{"search resumed", func(c *controller) { c.match.phase = searchingMatch }},
		{"joined", func(c *controller) { c.match.phase = joinedSession }},
		{"travelled", func(c *controller) { c.match.phase = traveledSession }},
		{"silent is not a failure", func(c *controller) { c.match.phase = silentMatch }},
		{"unknown state", func(c *controller) { c.match.phase = waitingMatch }},
		{"lost log", func(c *controller) { c.watchCursor.unavailable = true }},
		{"incomplete log", func(c *controller) { c.watchCursor.incomplete = true }},
		{"lobby no longer known", func(c *controller) { c.guide.lobby = false }},
		{"changed network", func(c *controller) { c.networkChanged = true }},
		{"network identity missing", func(c *controller) { c.eng.sessionNetwork = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _, now := recoveryFixture(t)
			tc.mutate(c)
			if c.retryCandidate(now).eng != nil {
				t.Fatal("ambiguous state allowed automatic retry")
			}
		})
	}
}

func TestRecoveryGuardAcceptsUnchangedSnapshot(t *testing.T) {
	c, expected, now := recoveryFixture(t)
	c.mu.Lock()
	ok := c.retrySnapshotCurrentLocked(expected, now, c.watchPath, c.watchCursor, c.set.Adapter)
	c.mu.Unlock()
	if !ok {
		t.Fatal("current explicit lobby proof should still allow the guarded retry")
	}
}

func TestRecoveryGuardClaimsOnlyCurrentSnapshot(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*controller)
	}{
		{"new search after preflight", func(c *controller) { c.match.phase = searchingMatch }},
		{"new match after preflight", func(c *controller) { c.match.phase = confirmedMatch }},
		{"network changed after preflight", func(c *controller) { c.networkChanged = true }},
		{"log changed after preflight", func(c *controller) { c.watchCursor.size++ }},
		{"user canceled after preflight", func(c *controller) { c.retryArmed = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, expected, now := recoveryFixture(t)
			path, cursor, adapter := c.watchPath, c.watchCursor, c.set.Adapter
			c.applyMu.Lock()
			defer c.applyMu.Unlock()
			c.mu.Lock()
			tc.mutate(c)
			c.mu.Unlock()
			// Preflight allowed this exact engine. Inject a change before
			// the same production method that atomically claims its stop.
			if c.commitRetry(expected, now, path, cursor, adapter) || c.st != stateOn || c.eng != expected.eng {
				t.Fatal("stale preflight disconnected the engine")
			}
		})
	}
}

func TestRecoveryGuardRejectsFinalNetworkAndClockUncertainty(t *testing.T) {
	for _, netID := range []string{"", "different-wifi"} {
		t.Run("network "+netID, func(t *testing.T) {
			c, expected, now := recoveryFixture(t)
			if c.stopForRetryChecked(expected, now, func(string) string { return netID }, func() time.Time { return now }) || c.eng != expected.eng || c.st != stateOn {
				t.Fatal("network uncertainty stopped the engine")
			}
		})
	}
	c, expected, now := recoveryFixture(t)
	if c.stopForRetryChecked(expected, now, func(string) string { return expected.eng.sessionNetwork }, func() time.Time { return now.Add(3 * time.Second) }) || c.st != stateOn {
		t.Fatal("stale final observation stopped the engine")
	}
	var countdown retryCountdown
	if countdown.tick(now, now, true) != 12 ||
		countdown.tick(now.Add(2*time.Second), now, true) != 10 ||
		countdown.tick(now.Add(20*time.Second), now, true) != 12 {
		t.Fatal("resume gap carried over a pending countdown")
	}
}
