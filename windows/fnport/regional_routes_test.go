package main

import (
	"errors"
	"net/netip"
	"reflect"
	"testing"
	"time"
)

type routeMockDev struct {
	added   []netip.Prefix
	failErr error
}

func (d *routeMockDev) ReadPacket([]byte) (int, error) { return 0, errors.New("eof") }
func (d *routeMockDev) WritePacket([]byte) error       { return nil }
func (d *routeMockDev) Close() error                   { return nil }
func (d *routeMockDev) AddRoute(p netip.Prefix) error {
	if d.failErr != nil {
		return d.failErr
	}
	d.added = append(d.added, p)
	return nil
}

func TestFortniteAWSRegions(t *testing.T) {
	if got := fortniteAWSRegions("EU", ""); got != nil {
		t.Fatalf("EU must not add extra AWS regions, got %v", got)
	}
	if got := fortniteAWSRegions("AUTO", "DE"); got != nil {
		t.Fatalf("AUTO/DE must not add extra AWS regions, got %v", got)
	}
	if got := fortniteAWSRegions("ASIA", "TOK"); !reflect.DeepEqual(got, []string{"ap-northeast-1", "ap-northeast-2"}) {
		t.Fatalf("ASIA/TOK = %v", got)
	}
	if got := fortniteAWSRegions("EU", "MUM"); !reflect.DeepEqual(got, []string{"ap-south-1"}) {
		t.Fatalf("EU/MUM = %v", got)
	}
	if got := fortniteAWSRegions("ME", "BAH"); !reflect.DeepEqual(got, []string{"il-central-1", "me-central-1", "me-south-1"}) {
		t.Fatalf("ME/BAH = %v", got)
	}
	if got := fortniteAWSRegions("NAE", "VA"); !reflect.DeepEqual(got, []string{"us-east-1", "us-east-2"}) {
		t.Fatalf("NAE/VA = %v", got)
	}
	if got := fortniteAWSRegions("NAW", "OR"); !reflect.DeepEqual(got, []string{"us-west-1", "us-west-2"}) {
		t.Fatalf("NAW/OR = %v", got)
	}
	if got := fortniteAWSRegions("BR", "SAO"); !reflect.DeepEqual(got, []string{"sa-east-1"}) {
		t.Fatalf("BR/SAO = %v", got)
	}
	if got := fortniteAWSRegions("OCE", "SYD"); !reflect.DeepEqual(got, []string{"ap-southeast-2"}) {
		t.Fatalf("OCE/SYD = %v", got)
	}
}

func TestMissingPrefixes(t *testing.T) {
	cand := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/22"),
		netip.MustParsePrefix("192.0.2.0/24"),
	}
	exist := []netip.Prefix{
		netip.MustParsePrefix("10.0.1.0/24"),
		netip.MustParsePrefix("192.0.0.0/16"),
	}
	got := missingPrefixes(cand, exist)
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("10.0.2.0/23"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("missingPrefixes = %v, want %v", got, want)
	}
}

func TestEngineEnsureGameRegionsSelective(t *testing.T) {
	s := defaultSettings()
	s.Fake = ""
	cfg, err := s.config()
	if err != nil {
		t.Fatal(err)
	}
	dev := &routeMockDev{}
	e := newEngine(cfg, dev, netip.MustParseAddr("10.254.77.2"), nil)

	tokyoGame := netip.MustParseAddrPort("35.72.18.102:9123")
	tokyoCtrl := netip.MustParseAddrPort("35.72.18.106:15009")
	tokyoHTTPS := netip.MustParseAddrPort("35.72.18.102:443")

	if e.routed(tokyoGame.Addr()) || e.cfg.gameDestination(tokyoGame) {
		t.Fatal("Tokyo beacon IP should not be in default awsEU routes before ensureGameRegions")
	}
	if added := e.ensureGameRegions("EU", ""); added != 0 || len(dev.added) != 0 {
		t.Fatalf("EU should not install extra routes, got added=%d dev=%d", added, len(dev.added))
	}
	added := e.ensureGameRegions("ASIA", "TOK")
	if added == 0 || len(dev.added) != added {
		t.Fatalf("expected ASIA routes to be installed, added=%d dev=%d", added, len(dev.added))
	}
	if !e.routed(tokyoGame.Addr()) || !e.cfg.gameDestination(tokyoGame) || !e.cfg.gameDestination(tokyoCtrl) {
		t.Fatal("Tokyo game and control flows must be routed and classified as game after ensureGameRegions(ASIA, TOK)")
	}
	if e.cfg.gameDestination(tokyoHTTPS) {
		t.Fatal("HTTPS port 443 must never be classified as game UDP")
	}
	if again := e.ensureGameRegions("ASIA", "TOK"); again != 0 || len(dev.added) != added {
		t.Fatalf("expected idempotent second call, again=%d dev=%d", again, len(dev.added))
	}
}

func TestEngineEnsureGameRegionsCaptureAllAndNA(t *testing.T) {
	s := defaultSettings()
	s.Fake = ""
	cfg, err := s.config()
	if err != nil {
		t.Fatal(err)
	}
	cfg.captureAll = true
	dev := &routeMockDev{}
	e := newEngine(cfg, dev, netip.MustParseAddr("10.254.77.2"), nil)

	naEast := netip.MustParseAddrPort("44.192.142.31:9123")
	naWest1 := netip.MustParseAddrPort("44.230.113.121:9123")
	naWest2 := netip.MustParseAddrPort("52.41.253.108:9123")

	if added := e.ensureGameRegions("NA", ""); added == 0 {
		t.Fatal("expected NA extra game prefixes to be registered in captureAll mode")
	}
	if len(dev.added) != 0 {
		t.Fatalf("captureAll mode must not call OS AddRoute, got %d", len(dev.added))
	}
	for _, dst := range []netip.AddrPort{naEast, naWest1, naWest2} {
		if !e.cfg.gameDestination(dst) {
			t.Fatalf("NA game server %s must be classified as game in captureAll mode", dst)
		}
	}
}

func TestEngineEnsureGameRegionsRetriesAfterFailure(t *testing.T) {
	s := defaultSettings()
	s.Fake = ""
	cfg, err := s.config()
	if err != nil {
		t.Fatal(err)
	}
	dev := &routeMockDev{failErr: errors.New("temporary failure")}
	e := newEngine(cfg, dev, netip.MustParseAddr("10.254.77.2"), nil)

	if added := e.ensureGameRegions("BR", "SAO"); added != 0 {
		t.Fatalf("expected 0 added on failure, got %d", added)
	}
	if e.addedAWS["sa-east-1"] {
		t.Fatal("failed region must not be marked as installed")
	}
	dev.failErr = nil
	if added := e.ensureGameRegions("BR", "SAO"); added != 0 {
		t.Fatalf("expected cooldown to skip immediate retry, got %d", added)
	}
	e.regionMu.Lock()
	e.regionRetryAfter = time.Now().Add(-time.Second)
	e.regionMu.Unlock()
	if added := e.ensureGameRegions("BR", "SAO"); added == 0 || !e.addedAWS["sa-east-1"] {
		t.Fatalf("expected retry after cooldown to install sa-east-1, added=%d", added)
	}
}
