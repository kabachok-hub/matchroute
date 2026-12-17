//go:build !windows

package main

func setSystemProxyEnabled(bool) error { return nil }
func cleanConflict(opts cleanupOptions) conflictCleanupReport {
	return conflictCleanupReport{Remaining: activeNetworkConflict()}
}
