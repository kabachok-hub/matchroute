package geo

import (
	"cmp"
	_ "embed"
	"net/netip"
	"slices"
	"strings"
)

//go:embed cloud_ipv4.txt
var cloudIPv4 string

// CloudRegion describes an IPv4 allocation published by a cloud provider.
type CloudRegion struct {
	Provider string
	Region   string
}

// Label returns the provider and its region code, when known.
func (r CloudRegion) Label() string {
	if r.Provider == "" {
		return "Регион неизвестен"
	}
	if r.Region == "" {
		return r.Provider + " · регион неизвестен"
	}
	return r.Provider + " · " + r.Region
}

// Region names and countries refer to the published allocation, not an
// individual server. Keep the original provider code in diagnostics.
var regionalNames = map[string]struct{ name, country string }{
	"eu-central-1":      {"Франкфурт", "DE"},
	"eu-central-2":      {"Цюрих", "CH"},
	"eu-west-1":         {"Ирландия", "IE"},
	"eu-west-2":         {"Лондон", "GB"},
	"eu-west-3":         {"Париж", "FR"},
	"eu-south-1":        {"Милан", "IT"},
	"eu-south-2":        {"Испания", "ES"},
	"eu-north-1":        {"Стокгольм", "SE"},
	"il-central-1":      {"Тель-Авив", "IL"},
	"europe-central2":   {"Варшава", "PL"},
	"europe-north1":     {"Финляндия", "FI"},
	"europe-north2":     {"Стокгольм", "SE"},
	"europe-southwest1": {"Мадрид", "ES"},
	"europe-west1":      {"Бельгия", "BE"},
	"europe-west2":      {"Лондон", "GB"},
	"europe-west3":      {"Франкфурт", "DE"},
	"europe-west4":      {"Нидерланды", "NL"},
	"europe-west6":      {"Цюрих", "CH"},
	"europe-west8":      {"Милан", "IT"},
	"europe-west9":      {"Париж", "FR"},
	"europe-west10":     {"Берлин", "DE"},
	"europe-west12":     {"Турин", "IT"},
	"me-west1":          {"Тель-Авив", "IL"},
}

func (r CloudRegion) CountryCode() string {
	return regionalNames[r.Region].country
}

// IsEurope reports whether a known cloud allocation belongs to a European region.
func (r CloudRegion) IsEurope() bool {
	return strings.HasPrefix(r.Region, "eu-") || strings.HasPrefix(r.Region, "europe-") || strings.HasPrefix(r.Region, "eusc-")
}

// IsNonEurope reports whether the address belongs to a known cloud region outside Europe
// (for example ap-northeast-1, me-south-1, us-east-1, sa-east-1, ap-southeast-2).
func (r CloudRegion) IsNonEurope() bool {
	return r.Provider != "" && r.Region != "" && !r.IsEurope()
}

func (r CloudRegion) DisplayLabel() string {
	if name, ok := regionalNames[r.Region]; ok {
		r.Region = name.name
	}
	return r.Label()
}

var (
	cloudPrefixes, awsRegionPrefixes = loadCloudData(cloudIPv4)
)

func loadCloudData(data string) (map[netip.Prefix]CloudRegion, map[string][]netip.Prefix) {
	prefixes := make(map[netip.Prefix]CloudRegion)
	awsByRegion := make(map[string][]netip.Prefix)
	for line := range strings.SplitSeq(data, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		r := CloudRegion{Region: fields[1]}
		switch fields[0] {
		case "aws":
			r.Provider = "AWS"
		case "gcp":
			r.Provider = "Google Cloud"
		default:
			panic("unknown cloud provider in cloud_ipv4.txt")
		}
		if strings.EqualFold(r.Region, "global") {
			r.Region = ""
		}
		for _, raw := range fields[2:] {
			prefix := netip.MustParsePrefix(raw).Masked()
			if old, exists := prefixes[prefix]; !exists {
				prefixes[prefix] = r
			} else if old.Provider != r.Provider {
				prefixes[prefix] = CloudRegion{}
			} else if old.Region != r.Region {
				prefixes[prefix] = CloudRegion{Provider: r.Provider}
			}
			if r.Provider == "AWS" && r.Region != "" && prefix.Addr().Is4() {
				awsByRegion[r.Region] = append(awsByRegion[r.Region], prefix)
			}
		}
	}
	for reg, list := range awsByRegion {
		awsByRegion[reg] = CollapsePrefixes(list)
	}
	return prefixes, awsByRegion
}

// CollapsePrefixes merges duplicate, covered, and adjacent sibling IPv4 prefixes
// into a sorted, minimal, non-overlapping list.
func CollapsePrefixes(in []netip.Prefix) []netip.Prefix {
	list := make([]netip.Prefix, 0, len(in))
	for _, p := range in {
		if p.IsValid() && p.Addr().Is4() {
			list = append(list, p.Masked())
		}
	}
	if len(list) == 0 {
		return nil
	}
	slices.SortFunc(list, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return cmp.Compare(a.Bits(), b.Bits())
	})
	out := make([]netip.Prefix, 0, len(list))
	for _, p := range list {
		if len(out) > 0 {
			last := out[len(out)-1]
			if last.Bits() <= p.Bits() && last.Contains(p.Addr()) {
				continue
			}
		}
		out = append(out, p)
		for len(out) >= 2 {
			a, b := out[len(out)-2], out[len(out)-1]
			if a.Bits() != b.Bits() || a.Bits() == 0 {
				break
			}
			parent := netip.PrefixFrom(a.Addr(), a.Bits()-1).Masked()
			if !parent.Contains(b.Addr()) {
				break
			}
			out[len(out)-2] = parent
			out = out[:len(out)-1]
		}
	}
	return out
}

// AWSRegionPrefixes returns the collapsed official IPv4 allocations published
// for the given AWS region codes (for example "ap-northeast-1", "us-east-1").
func AWSRegionPrefixes(regions ...string) []netip.Prefix {
	var all []netip.Prefix
	for _, reg := range regions {
		all = append(all, awsRegionPrefixes[reg]...)
	}
	return CollapsePrefixes(all)
}

// CloudOf uses the most specific published network. Global allocations can
// identify the provider without locating a server in a single region.
func CloudOf(addr netip.Addr) CloudRegion {
	addr = addr.Unmap()
	if !addr.Is4() {
		return CloudRegion{}
	}
	for bits := 32; bits >= 0; bits-- {
		if r, found := cloudPrefixes[netip.PrefixFrom(addr, bits).Masked()]; found {
			return r
		}
	}
	return CloudRegion{}
}
