package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	masque "github.com/quic-go/masque-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/yosida95/uritemplate/v3"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed eu.txt
var eu string

func matchTarget(target string) bool {
	ap, err := netip.ParseAddrPort(target)
	if err != nil || !ap.Addr().Is4() || ap.Port() < 9000 || ap.Port() > 9999 {
		return false
	}
	for _, prefix := range strings.Fields(eu) {
		if netip.MustParsePrefix(prefix).Contains(ap.Addr()) {
			return true
		}
	}
	return false
}
func main() {
	dir := os.Getenv("CREDENTIALS_DIRECTORY") + "/"
	pair, e := tls.LoadX509KeyPair(dir+"server.crt", dir+"server.key")
	if e != nil {
		log.Fatal(e)
	}
	pool := x509.NewCertPool()
	allowed := map[string]bool{}
	for _, ip := range strings.Fields(os.Getenv("BEACONS")) {
		allowed[ip+":22222"] = true
	}
	host := os.Getenv("LABHOST")
	issuer := startIssuer(dir, host, pair, pool)
	t := uritemplate.MustNew("https://" + host + "/.well-known/masque/udp/{target_host}/{target_port}/")
	p := new(masque.Proxy)
	admit := newAdmission(maxPlayers)
	s := http3.Server{QUICConfig: &quic.Config{InitialPacketSize: 1350, EnableDatagrams: true, MaxIncomingStreams: 8, HandshakeIdleTimeout: 5 * time.Second, MaxIdleTimeout: 30 * time.Second}, Addr: host, EnableDatagrams: true, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := masque.ParseProxyRequest(r, t)
		if err != nil || r.Host != host || (!allowed[req.Target] && !matchTarget(req.Target)) {
			w.WriteHeader(403)
			return
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			w.WriteHeader(403)
			return
		}
		key := sha256.Sum256(r.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo)
		release := admit.reserve(key, allowed[req.Target], time.Now())
		if release == nil {
			admit.Lock()
			admit.refused++
			admit.Unlock()
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
			return
		}
		defer release()
		_ = p.Proxy(w, req)
	})}
	pc, err := net.ListenPacket("udp4", host)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("limits: players=%d flows/player=3 probes=2 bytes/s=%d", maxPlayers, bytesPerSecond)
	sock := &budgetSocket{PacketConn: pc}
	go issuer.monitor(admit, sock)
	log.Fatal(s.Serve(sock))
}

// One authenticated device per public key. Reserve probe capacity separately
// so a burst of checks cannot consume the slots for ongoing matches.
type admission struct {
	sync.Mutex
	limit, probes, refused int
	players                map[[32]byte]int
	testing                map[[32]byte]bool
	tokens                 int
	refill                 time.Time
}

func newAdmission(limit int) *admission {
	return &admission{limit: limit, players: map[[32]byte]int{}, testing: map[[32]byte]bool{}, tokens: 4}
}
func (a *admission) reserve(id [32]byte, probe bool, now time.Time) func() {
	a.Lock()
	defer a.Unlock()
	n := a.players[id]
	if n == 0 && len(a.players) >= a.limit {
		return nil
	}
	if probe {
		if a.testing[id] || a.probes >= 2 {
			return nil
		}
		if a.refill.IsZero() {
			a.refill = now
		}
		if steps := int(now.Sub(a.refill) / time.Second); steps > 0 {
			a.tokens = min(4, a.tokens+steps)
			a.refill = now
		}
		if a.tokens == 0 {
			return nil
		}
		a.tokens--
		a.probes++
		a.testing[id] = true
	} else {
		if n >= 3 {
			return nil
		}
		a.players[id]++
	}
	return sync.OnceFunc(func() {
		a.Lock()
		defer a.Unlock()
		if probe {
			delete(a.testing, id)
			a.probes--
			return
		}
		a.players[id]--
		if a.players[id] == 0 {
			delete(a.players, id)
		}
	})
}

// Bound aggregate QUIC payload traffic in both directions. Never queue game
// packets behind a rate limiter. This cannot limit traffic arriving at the NIC.
const maxPlayers = 5
const bytesPerSecond = 750000
const burstBytes = 192 * 1024

type budgetSocket struct {
	dropped, total uint64
	net.PacketConn
	mu        sync.Mutex
	last      time.Time
	available float64
}

func (b *budgetSocket) allow(n int, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.IsZero() {
		b.available = burstBytes
	}
	if now.After(b.last) {
		b.available = min(float64(burstBytes), b.available+now.Sub(b.last).Seconds()*bytesPerSecond)
		b.last = now
	}
	cost := float64(n + 28)
	if b.available < cost {
		b.dropped++
		return false
	}
	b.total += uint64(cost)
	b.available -= cost
	return true
}
func (b *budgetSocket) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, a, err := b.PacketConn.ReadFrom(p)
		if err != nil || b.allow(n, time.Now()) {
			return n, a, err
		}
	}
}
func (b *budgetSocket) WriteTo(p []byte, a net.Addr) (int, error) {
	if !b.allow(len(p), time.Now()) {
		return len(p), nil
	}
	return b.PacketConn.WriteTo(p, a)
}
