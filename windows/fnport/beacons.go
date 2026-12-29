package main

import (
	"context"
	"net"
	"net/netip"
	"sort"
	"sync"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

// Ping to Epic's QoS beacons (UDP echo on 22222), one per city, while the window is open:
// a few packets from a fresh socket every few seconds, far below the 25 that freeze a flow.

const (
	beaconName  = "ping-eu.ds.on.epicgames.com"
	pingEvery   = 5 * time.Second
	pingPackets = 3
	pingHigh    = 100 * time.Millisecond // from here on the ping shows yellow
)

var beaconFallback = []string{"3.66.90.173", "18.133.162.202", "13.37.148.3"}

var regionalBeaconHosts = map[string]string{
	"EU":   beaconName,
	"ASIA": "ping-asia.ds.on.epicgames.com",
	"ME":   "ping-me.ds.on.epicgames.com",
	"NA":   "ping-nae.ds.on.epicgames.com",
	"NAE":  "ping-nae.ds.on.epicgames.com",
	"NAW":  "ping-naw.ds.on.epicgames.com",
	"NAC":  "ping-nac.ds.on.epicgames.com",
	"BR":   "ping-br.ds.on.epicgames.com",
	"OCE":  "ping-oce.ds.on.epicgames.com",
}

func regionalBeaconHost(region string) string {
	return regionalBeaconHosts[region]
}

// resolveRegionBeacons returns up to 2 public IPv4 QoS beacons for a known non-EU Fortnite region.
// For EU or unknown regions, it returns the fast European fallback addresses directly.
func resolveRegionBeacons(parent context.Context, region string) []netip.Addr {
	if region == "" || region == "EU" || region == "AUTO" {
		out := make([]netip.Addr, 0, 2)
		for _, s := range beaconFallback[:2] {
			out = append(out, netip.MustParseAddr(s))
		}
		return out
	}
	host := regionalBeaconHost(region)
	if host == "" {
		return nil
	}
	try := func(server string) []netip.Addr {
		r := net.DefaultResolver
		if server != "" {
			ap := netip.MustParseAddrPort(server)
			r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return wnet.DialUDP(ctx, ap)
			}}
		}
		if parent.Err() != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(parent, 3*time.Second)
		defer cancel()
		ips, _ := r.LookupNetIP(ctx, "ip4", host)
		var out []netip.Addr
		seen := map[netip.Addr]bool{}
		for _, ip := range ips {
			ip = ip.Unmap()
			if geo.IsPublic(ip) && !seen[ip] {
				seen[ip] = true
				out = append(out, ip)
				if len(out) >= 2 {
					break
				}
			}
		}
		return out
	}
	ips := try("")
	for _, s := range []string{"77.88.8.8:53", "8.8.8.8:53"} {
		if len(ips) == 0 {
			ips = try(s)
		}
	}
	return ips
}

type beacon struct {
	City    string // in Russian
	Addr    netip.Addr
	RTT     time.Duration // best of the last round; 0 = no reply
	Checked bool          // at least one round done
}

type pinger struct {
	mu         sync.Mutex
	list       []beacon
	inRound    bool
	kick       chan struct{}
	kickOnce   sync.Once
	windowGate chan struct{} // one window owns discovery and sampling at a time
}

func (p *pinger) kickCh() chan struct{} {
	p.kickOnce.Do(func() { p.kick = make(chan struct{}, 1) })
	return p.kick
}

// kickNow: ping again now instead of waiting for the next round
func (p *pinger) kickNow() {
	select {
	case p.kickCh() <- struct{}{}:
	default:
	}
}

// busy: a round is running
func (p *pinger) busy() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inRound
}

func (p *pinger) snapshot() []beacon {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]beacon(nil), p.list...)
}

// resolveName: addresses of a name from Windows' DNS (fakeip included, to be spotted)
func resolveName(name string) []netip.Addr {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip4", name)
	for i := range ips {
		ips[i] = ips[i].Unmap()
	}
	return ips
}

func resolveBeacons() []netip.Addr {
	return resolveBeaconsContext(context.Background())
}

func resolveBeaconsContext(parent context.Context) []netip.Addr {
	try := func(server string) []netip.Addr {
		r := net.DefaultResolver
		if server != "" {
			ap := netip.MustParseAddrPort(server)
			r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return wnet.DialUDP(ctx, ap)
			}}
		}
		if parent.Err() != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(parent, 3*time.Second)
		defer cancel()
		ips, _ := r.LookupNetIP(ctx, "ip4", beaconName)
		var out []netip.Addr
		for _, ip := range ips {
			if ip = ip.Unmap(); geo.IsPublic(ip) {
				out = append(out, ip)
			}
		}
		return out
	}
	ips := try("")
	for _, s := range []string{"77.88.8.8:53", "8.8.8.8:53"} {
		if len(ips) == 0 {
			ips = try(s)
		}
	}
	// the fallback fills in cities DNS did not give
	for _, s := range beaconFallback {
		ips = append(ips, netip.MustParseAddr(s))
	}
	order := map[string]int{"frankfurt": 0, "london": 1, "paris": 2}
	seen := map[string]bool{}
	var out []netip.Addr
	for _, ip := range ips {
		c := geo.City(ip)
		if _, known := order[c]; known && !seen[c] {
			seen[c] = true
			out = append(out, ip)
		}
	}
	sort.Slice(out, func(i, j int) bool { return order[geo.City(out[i])] < order[geo.City(out[j])] })
	return out
}

// run pings until ctx ends; onUpdate is called after every round
func (p *pinger) run(ctx context.Context, probes *sync.Mutex, onUpdate func()) {
	p.runWindow(ctx, probes, onUpdate, resolveBeaconsContext, qos.PingContext)
}

func (p *pinger) runWindow(ctx context.Context, probes *sync.Mutex, onUpdate func(),
	resolve func(context.Context) []netip.Addr, ping func(context.Context, netip.Addr, int) time.Duration) {
	// A quick reopen may start before the old worker has left its DNS or echo call.
	// Serialize *workers*, not the UI; a window closed while queued can leave immediately.
	p.mu.Lock()
	if p.windowGate == nil {
		p.windowGate = make(chan struct{}, 1)
	}
	gate := p.windowGate
	p.mu.Unlock()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil {
		return
	}
	if len(p.snapshot()) == 0 {
		addrs := resolve(ctx)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		for _, a := range addrs {
			p.list = append(p.list, beacon{City: geo.CityRU(a), Addr: a})
		}
		p.mu.Unlock()
	}
	for ctx.Err() == nil {
		// Skip background traffic during the ISP check, including manual refreshes.
		if probes.TryLock() {
			p.mu.Lock()
			p.inRound = true
			p.mu.Unlock()
			onUpdate()
			round := p.snapshot()
			var wg sync.WaitGroup
			for i := range round {
				wg.Go(func() {
					if ctx.Err() == nil {
						round[i].RTT = ping(ctx, round[i].Addr, pingPackets)
						round[i].Checked = true
					}
				})
			}
			wg.Wait()
			p.mu.Lock()
			if ctx.Err() == nil {
				p.list = round
			}
			p.inRound = false
			p.mu.Unlock()
			probes.Unlock()
			if ctx.Err() != nil {
				return
			}
			onUpdate()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pingEvery):
		case <-p.kickCh():
		}
	}
}
