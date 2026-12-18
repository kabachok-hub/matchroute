package main

import "path/filepath"

// Set with -X main.privatePreview=on only for clean, portable preview builds.
// A preview still owns the same single-instance lock and network adapter. Its
// runtime state does not carry over to/from an installed or portable stable copy.
var privatePreview string

func isPrivatePreview() bool { return privatePreview == "on" }

var privatePreviewDir = func() string {
	return filepath.Join(appDir(), "preview-data")
}

func previewStatePath(name string) string {
	return filepath.Join(privatePreviewDir(), name)
}
