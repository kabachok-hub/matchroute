package vpn

import (
	"net/netip"
	"testing"
	"time"
)

func TestLeaseCacheSharedIPExpiry(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.7")
	var c LeaseCache
	c.AddStatic("keep.example", []netip.Addr{ip}, time.Hour)
	c.AddStatic("short.example", []netip.Addr{ip}, time.Minute)
	rows, _ := c.Snapshot(time.Now().Add(2 * time.Minute))
	if len(rows) != 1 || c.ServiceOf(ip) != "keep.example" {
		t.Fatal("expiring one name hid another live service on the same address")
	}
	c.AddStatic("other.example", []netip.Addr{ip}, time.Hour)
	c.RetainServices(func(host string) bool { return host == "keep.example" })
	if c.ServiceOf(ip) != "keep.example" {
		t.Fatal("deleting a rule removed a shared address")
	}
	c.AddStatic("keep.example", []netip.Addr{ip}, 2*time.Hour)
	if c.byIP[ip].Until.Before(time.Now().Add(90 * time.Minute)) {
		t.Fatal("refreshed TTL was not reflected in the address index")
	}
	c.RetainServices(func(string) bool { return false })
	if c.ServiceOf(ip) != "" {
		t.Fatal("last removed service still active")
	}
}

func TestLeaseLookupRejectsExpiredIPWithoutRefresh(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.9")
	var c LeaseCache
	c.AddStatic("expired.example", []netip.Addr{ip}, -time.Second)
	if c.ServiceOf(ip) != "" {
		t.Fatal("expired DNS policy matched before the next refresh")
	}
}

func TestLeaseCacheDoesNotDowngradeExplicitServiceToDirectRU(t *testing.T) {
	shared := netip.MustParseAddr("104.18.32.115")
	var c LeaseCache
	c.AddStatic("epic", []netip.Addr{shared}, time.Hour)
	c.AddStatic("direct_ru", []netip.Addr{shared}, time.Hour)
	if got := c.ServiceOf(shared); got != "epic" {
		t.Fatalf("shared CDN IP downgraded from epic to %q", got)
	}

	other := netip.MustParseAddr("172.67.1.2")
	c.AddStatic("direct_ru", []netip.Addr{other}, time.Hour)
	c.AddStatic("discord", []netip.Addr{other}, time.Hour)
	if got := c.ServiceOf(other); got != "discord" {
		t.Fatalf("explicit service did not override direct_ru, got %q", got)
	}
}
