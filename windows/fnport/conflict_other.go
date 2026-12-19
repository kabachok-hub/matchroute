//go:build !windows

package main

func activeInternetTunnel() string { return activeForeignTunnel() }
func setSystemProxyEnabled(bool) error { return nil }
func cleanConflict(opts cleanupOptions) conflictCleanupReport {
	return conflictCleanupReport{Remaining: activeNetworkConflict()}
}
