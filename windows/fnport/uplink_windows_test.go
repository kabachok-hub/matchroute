package main

import (
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"net/netip"
	"testing"
)

func TestDefaultUplinkRanking(t *testing.T) {
	base := wnet.IfaceInfo{Alias: "Ethernet", Index: 8, Addr: netip.MustParseAddr("192.168.10.2")}
	if !preferUplink(base, 100, wnet.IfaceInfo{}, 0) {
		t.Fatal("first default rejected")
	}
	wifi := base
	wifi.Alias = "Wi-Fi"
	wifi.Index = 10
	if !preferUplink(wifi, 3, base, 40) || preferUplink(wifi, 40, base, 3) || preferUplink(wifi, 3, base, 3) || !preferUplink(base, 3, wifi, 3) {
		t.Fatal("metric or tie break")
	}
	for _, bad := range []wnet.IfaceInfo{
		{Alias: "happ-default-tun", Index: 1, Addr: base.Addr, Tunnel: true},
		{Alias: wnet.AdapterName, Index: 2, Addr: base.Addr},
		{Index: 3, Addr: netip.MustParseAddr("169.254.1.1")},
		{Index: 4, Addr: netip.MustParseAddr("::1")},
		{Index: 5}, {Addr: base.Addr},
	} {
		if preferUplink(bad, 0, base, 40) {
			t.Fatal("invalid default selected", bad.Alias)
		}
	}
}
func TestMissingExplicitAdapterNeverFallsBack(t *testing.T) {
	if _, err := physical("MatchRoute-absent-fixture-7392557"); err == nil {
		t.Fatal("manual setting overridden")
	}
}
