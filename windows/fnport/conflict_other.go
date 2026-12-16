//go:build !windows

package main

func closeDetectedConflicts() conflictCleanupReport {
	return conflictCleanupReport{Remaining: activeNetworkConflict()}
}
