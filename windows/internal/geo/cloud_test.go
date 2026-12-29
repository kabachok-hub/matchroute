package geo

import (
	"net/netip"
	"testing"
)

func TestCloudDisplayLabel(t *testing.T) {
	r := CloudRegion{"Google Cloud", "europe-west1"}
	if r.CountryCode() != "BE" || r.DisplayLabel() != "Google Cloud · Бельгия" || r.Label() != "Google Cloud · europe-west1" {
		t.Fatal("expected a readable region in the UI and an exact code in reports")
	}
	for _, r := range []CloudRegion{{}, {Provider: "AWS"}, {"AWS", "ap-south-1"}} {
		if r.CountryCode() != "" || r.DisplayLabel() != r.Label() {
			t.Errorf("unexpected translation for %+v", r)
		}
	}
}

func TestCloudCountryCode(t *testing.T) {
	for region, country := range map[string]string{
		"eu-central-1": "DE", "eu-west-2": "GB", "eu-west-3": "FR", "europe-west3": "DE",
		"europe-west1": "BE", "me-west1": "IL", "il-central-1": "IL", "GLOBAL": "", "": "",
	} {
		if got := (CloudRegion{Region: region}).CountryCode(); got != country {
			t.Errorf("%s flag = %s, want %s", region, got, country)
		}
	}
}

func TestCloudOf(t *testing.T) {
	for name, tc := range map[string]struct {
		ip   string
		want CloudRegion
	}{
		"AWS Frankfurt":          {"3.66.0.1", CloudRegion{"AWS", "eu-central-1"}},
		"AWS London":             {"13.41.0.1", CloudRegion{"AWS", "eu-west-2"}},
		"Google Cloud Frankfurt": {"34.0.224.1", CloudRegion{"Google Cloud", "europe-west3"}},
		"Google Cloud London":    {"8.228.32.1", CloudRegion{"Google Cloud", "europe-west2"}},
		"Google Cloud global":    {"8.228.224.1", CloudRegion{Provider: "Google Cloud"}},
		"AWS global":             {"3.3.8.1", CloudRegion{Provider: "AWS"}},
		"unknown":                {"192.0.2.1", CloudRegion{}},
		"private":                {"10.0.0.1", CloudRegion{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := CloudOf(netip.MustParseAddr(tc.ip)); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCollapsePrefixesAndAWSRegionPrefixes(t *testing.T) {
	got := CollapsePrefixes([]netip.Prefix{
		netip.MustParsePrefix("10.0.1.0/24"),
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("10.0.2.0/24"),
		netip.MustParsePrefix("10.0.3.0/24"),
		netip.MustParsePrefix("10.0.0.128/25"),
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("10.0.5.0/24"),
	})
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/22"),
		netip.MustParsePrefix("10.0.5.0/24"),
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("CollapsePrefixes = %v, want %v", got, want)
	}

	tokyo := AWSRegionPrefixes("ap-northeast-1")
	if len(tokyo) == 0 {
		t.Fatal("expected ap-northeast-1 prefixes")
	}
	contains := func(ip string) bool {
		a := netip.MustParseAddr(ip)
		for _, p := range tokyo {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	for _, ip := range []string{"35.72.18.102", "35.72.18.106", "35.72.18.108", "35.72.18.156"} {
		if !contains(ip) {
			t.Errorf("expected ap-northeast-1 to contain %s", ip)
		}
	}
	for _, ip := range []string{"3.66.90.173", "192.0.2.1"} {
		if contains(ip) {
			t.Errorf("ap-northeast-1 must not contain %s", ip)
		}
	}
}
