package main

import (
	"strings"

	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
)

// Overridden only in the private preview linker flags, never in the released
// build or by ambient settings. This is separate from the AI tunnel preset.
var previewDirectOpenAI = "off"

var previewOpenAIHosts = []string{
	"chatgpt.com", "openai.com", "oaistatic.com", "oaiusercontent.com", "oaistatsig.com",
}

// Prefer the physical path for known first-party DNS and HTTPS only. Never
// infer service ownership from an IP address (shared CDN), process name (the
// desktop app can browse elsewhere), or hidden/missing TLS names. Do not copy
// the third-party services listed in OpenAI's broader network recommendations.
func (s connectionSettings) previewOpenAIHost(host string) bool {
	if previewDirectOpenAI != "on" || !s.Enabled {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host != "" && vpn.CleanDomain(host) == host && vpn.MatchDomain(host, previewOpenAIHosts)
}

// Reuse the full-IPv4 TLS decision without creating a shared-IP exception
// for OpenAI. Ordinary RU behavior, including the old lease, is unchanged.
func (s connectionSettings) fullIPv4DirectTLS(host, existingService string) (direct, learnRU bool) {
	if s.previewOpenAIHost(host) {
		return true, false
	}
	if host != "" {
		if s.shouldBypassRU(host) {
			return true, existingService == ""
		}
		return false, false
	}
	return s.BypassRU && existingService == "direct_ru", false
}
