package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"golang.org/x/net/netutil"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type issuer struct {
	ca             *x509.Certificate
	signer         *ecdsa.PrivateKey
	token          string
	mu             sync.Mutex
	minute         int64
	byIP           map[string]int
	count          int
	issued, denied atomic.Int64
}

func (i *issuer) permit(ip string, now time.Time) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if m := now.Unix() / 60; i.minute != m || i.byIP == nil {
		i.minute = m
		i.byIP = map[string]int{}
		i.count = 0
	}
	if i.count >= 30 || i.byIP[ip] >= 6 {
		return false
	}
	i.count++
	i.byIP[ip]++
	return true
}
func (i *issuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/v1/device" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+i.token)) != 1 {
		i.denied.Add(1)
		w.WriteHeader(403)
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !i.permit(host, time.Now()) {
		i.denied.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		w.WriteHeader(400)
		return
	}
	csr, err := x509.ParseCertificateRequest(raw)
	if err != nil {
		w.WriteHeader(400)
		return
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() || csr.CheckSignature() != nil {
		w.WriteHeader(400)
		return
	}
	// Never copy input names, SANs or signing extensions from an untrusted CSR.
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	now := time.Now()
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "MatchRoute device"}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(30 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, leaf, i.ca, key, i.signer)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	i.issued.Add(1)
	w.Header().Set("Content-Type", "application/pkix-cert")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(der)
}
func startIssuer(dir, host string, pair tls.Certificate, pool *x509.CertPool) *issuer {
	ca, err := tls.LoadX509KeyPair(dir+"issuer.crt", dir+"issuer.key")
	if err != nil || ca.Leaf == nil || !ca.Leaf.IsCA {
		log.Fatal("invalid issuer")
	}
	signer, ok := ca.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		log.Fatal("invalid issuer key")
	}
	pool.AddCert(ca.Leaf)
	token, err := os.ReadFile(dir + "bootstrap")
	if err != nil || len(strings.TrimSpace(string(token))) < 32 {
		log.Fatal("bootstrap missing")
	}
	i := &issuer{ca: ca.Leaf, signer: signer, token: strings.TrimSpace(string(token))}
	ln, err := net.Listen("tcp4", host)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Handler: i, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}}
	srv.SetKeepAlivesEnabled(false)
	go func() { log.Fatal(srv.Serve(tls.NewListener(netutil.LimitListener(ln, 12), srv.TLSConfig))) }()
	return i
}
func (i *issuer) monitor(a *admission, b *budgetSocket) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for range tick.C {
		a.Lock()
		n := len(a.players)
		flows := 0
		for _, count := range a.players {
			flows += count
		}
		p := a.probes
		refused := a.refused
		a.refused = 0
		a.Unlock()
		b.mu.Lock()
		dropped, total := b.dropped, b.total
		b.dropped = 0
		b.total = 0
		b.mu.Unlock()
		log.Printf("minute players=%d flows=%d probes=%d refused=%d issued=%d denied=%d bytes=%d budget_drops=%d", n, flows, p, refused, i.issued.Swap(0), i.denied.Swap(0), total, dropped)
	}
}
