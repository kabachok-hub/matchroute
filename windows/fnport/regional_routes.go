package main

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
)

const regionRouteRetryCooldown = 30 * time.Second

// fortniteAWSRegions maps Fortnite matchmaking regions and assigned datacenter
// site codes to official AWS region codes outside the default EU prefix set.
// EU remains covered by awsEU without adding extra routes for European players.
func fortniteAWSRegions(region, site string) []string {
	var regs []string
	switch strings.ToUpper(strings.TrimSpace(region)) {
	case "ASIA":
		regs = append(regs, "ap-northeast-1", "ap-northeast-2")
	case "ME":
		regs = append(regs, "me-south-1", "me-central-1", "il-central-1")
	case "NA":
		regs = append(regs, "us-east-1", "us-east-2", "us-west-1", "us-west-2")
	case "NAE":
		regs = append(regs, "us-east-1", "us-east-2")
	case "NAW":
		regs = append(regs, "us-west-1", "us-west-2")
	case "NAC":
		regs = append(regs, "us-east-1", "us-east-2")
	case "BR":
		regs = append(regs, "sa-east-1")
	case "OCE":
		regs = append(regs, "ap-southeast-2")
	}
	switch strings.ToUpper(strings.TrimSpace(site)) {
	case "TOK":
		regs = append(regs, "ap-northeast-1")
	case "MUM":
		regs = append(regs, "ap-south-1")
	case "BAH":
		regs = append(regs, "me-south-1")
	case "IL":
		regs = append(regs, "il-central-1")
	case "SAO":
		regs = append(regs, "sa-east-1")
	case "SYD":
		regs = append(regs, "ap-southeast-2")
	case "VA":
		regs = append(regs, "us-east-1")
	case "OH":
		regs = append(regs, "us-east-2")
	case "TX":
		regs = append(regs, "us-east-1", "us-east-2")
	case "NCAL":
		regs = append(regs, "us-west-1")
	case "OR":
		regs = append(regs, "us-west-2")
	case "MX":
		regs = append(regs, "mx-central-1")
	}
	if len(regs) == 0 {
		return nil
	}
	slices.Sort(regs)
	return slices.Compact(regs)
}

func excludePrefix(a, b netip.Prefix) []netip.Prefix {
	a, b = a.Masked(), b.Masked()
	if !a.Overlaps(b) {
		return []netip.Prefix{a}
	}
	if b.Bits() <= a.Bits() {
		return nil
	}
	bits := a.Bits() + 1
	b4 := a.Addr().As4()
	v := binary.BigEndian.Uint32(b4[:])
	left := netip.PrefixFrom(a.Addr(), bits)
	var rb [4]byte
	binary.BigEndian.PutUint32(rb[:], v|(uint32(1)<<uint(32-bits)))
	right := netip.PrefixFrom(netip.AddrFrom4(rb), bits)
	var out []netip.Prefix
	if left.Overlaps(b) {
		out = append(out, excludePrefix(left, b)...)
		out = append(out, right)
	} else {
		out = append(out, left)
		out = append(out, excludePrefix(right, b)...)
	}
	return out
}

func missingPrefixes(candidates, existing []netip.Prefix) []netip.Prefix {
	rem := geo.CollapsePrefixes(candidates)
	for _, ex := range existing {
		if !ex.IsValid() || !ex.Addr().Is4() {
			continue
		}
		ex = ex.Masked()
		var next []netip.Prefix
		for _, cur := range rem {
			next = append(next, excludePrefix(cur, ex)...)
		}
		rem = next
		if len(rem) == 0 {
			return nil
		}
	}
	return geo.CollapsePrefixes(rem)
}

// ensureGameRegions dynamically installs and registers official AWS IPv4
// prefixes for non-EU Fortnite regions so port probing and fakes apply to them
// in both selective ("Стандарт") and full-tunnel ("Весь IPv4") modes.
func (e *engine) ensureGameRegions(region, site string) int {
	if e == nil || e.cfg == nil {
		return 0
	}
	awsRegs := fortniteAWSRegions(region, site)
	if len(awsRegs) == 0 {
		return 0
	}
	now := time.Now()
	e.regionMu.Lock()
	defer e.regionMu.Unlock()
	if !e.regionRetryAfter.IsZero() && now.Before(e.regionRetryAfter) {
		return 0
	}
	var pending []string
	for _, r := range awsRegs {
		if !e.addedAWS[r] {
			pending = append(pending, r)
		}
	}
	if len(pending) == 0 {
		return 0
	}
	var existing []netip.Prefix
	existing = append(existing, e.cfg.routes...)
	if cur := e.cfg.extraRoutes.Load(); cur != nil {
		existing = append(existing, *cur...)
	}
	toAdd := missingPrefixes(geo.AWSRegionPrefixes(pending...), existing)
	var adder interface{ AddRoute(netip.Prefix) error }
	if !e.cfg.captureAll {
		var ok bool
		adder, ok = e.dev.(interface{ AddRoute(netip.Prefix) error })
		if !ok || adder == nil {
			return 0
		}
	}
	var installed []netip.Prefix
	failed := 0
	for _, p := range toAdd {
		select {
		case <-e.done:
			return len(installed)
		default:
		}
		if !e.cfg.captureAll {
			if err := adder.AddRoute(p); err != nil {
				failed++
				continue
			}
		}
		installed = append(installed, p)
	}
	if len(installed) > 0 {
		var merged []netip.Prefix
		if cur := e.cfg.extraRoutes.Load(); cur != nil {
			merged = append(merged, *cur...)
		}
		merged = append(merged, installed...)
		collapsed := geo.CollapsePrefixes(merged)
		e.cfg.extraRoutes.Store(&collapsed)
	}
	if failed == 0 {
		if e.addedAWS == nil {
			e.addedAWS = make(map[string]bool, len(pending))
		}
		for _, r := range pending {
			e.addedAWS[r] = true
		}
		e.regionRetryAfter = time.Time{}
	} else {
		e.regionRetryAfter = now.Add(regionRouteRetryCooldown)
	}
	label := strings.ToUpper(strings.TrimSpace(region))
	if label == "" || label == "EU" || label == "AUTO" {
		label = strings.ToUpper(strings.TrimSpace(site))
	}
	if len(installed) > 0 || failed > 0 {
		if failed > 0 {
			logf("Региональные сети игры (%s): добавлено %d подсетей AWS (%s), не добавилось %d — повторю позже",
				label, len(installed), strings.Join(pending, ", "), failed)
		} else {
			logf("Региональные сети игры (%s): добавлено %d подсетей AWS (%s)",
				label, len(installed), strings.Join(pending, ", "))
		}
	}
	return len(installed)
}
