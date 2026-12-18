package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimits(t *testing.T) {
	a := newAdmission(maxPlayers)
	now := time.Now()
	var wg sync.WaitGroup
	var ok atomic.Int32
	var releases [1000]func()
	for i := range releases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn := a.reserve([32]byte{byte(i), byte(i >> 8)}, false, now)
			if fn != nil {
				releases[i] = fn
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 5 {
		t.Fatal(ok.Load())
	}
	for _, f := range releases {
		if f != nil {
			f()
			f()
		}
	}
	if len(a.players) != 0 {
		t.Fatal("leak")
	}
	t.Log("1000 simultaneous attempts, admitted", ok.Load())
	for i := range 4 {
		f := a.reserve([32]byte{byte(i)}, true, now)
		if f == nil {
			t.Fatal(i)
		}
		f()
	}
	if a.reserve([32]byte{}, true, now) != nil || a.reserve([32]byte{}, true, now.Add(time.Second)) == nil {
		t.Fatal("probe rate")
	}
	for i := range 4 {
		if (a.reserve([32]byte{}, false, now) != nil) != (i < 3) {
			t.Fatal(i)
		}
	}
	if !matchTarget("18.168.41.234:9035") || matchTarget("127.0.0.1:9001") || matchTarget("18.168.41.234:53") {
		t.Fatal("target")
	}
}

func TestTrafficBudget(t *testing.T) {
	b := new(budgetSocket)
	now := time.Now()
	if !b.allow(burstBytes-28, now) || b.allow(1, now) || !b.allow(1200, now.Add(time.Second)) {
		t.Fatal("budget")
	}
}
func TestKeepExistingPlayers(t *testing.T) {
	a := newAdmission(5)
	now := time.Now()
	var release func()
	for i := range 5 {
		release = a.reserve([32]byte{byte(i)}, false, now)
		if release == nil {
			t.Fatal(i)
		}
	}
	if a.reserve([32]byte{5}, false, now) != nil || a.reserve([32]byte{5}, true, now) != nil {
		t.Fatal("overload")
	}
	if a.reserve([32]byte{0}, false, now) == nil {
		t.Fatal("active player")
	}
	release()
	if a.reserve([32]byte{5}, false, now) == nil {
		t.Fatal("slot not returned")
	}
}

func TestEnrollmentClientOnly(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(der)
	issuer := issuer{ca: root, signer: key, token: "test"}
	device, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csr, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{"ignored.invalid"}}, device)
	request := func(body []byte, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/device", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		issuer.ServeHTTP(w, r)
		return w
	}
	if request(csr, "other").Code != 403 || request(nil, "test").Code != 400 {
		t.Fatal("invalid request accepted")
	}
	for range 5 {
		resp := request(csr, "test")
		leaf, err := x509.ParseCertificate(resp.Body.Bytes())
		if err != nil || leaf.CheckSignatureFrom(root) != nil || leaf.IsCA || len(leaf.DNSNames) > 0 || len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth || !device.PublicKey.Equal(leaf.PublicKey) {
			t.Fatal("bad device certificate")
		}
	}
	if request(csr, "test").Code != 429 {
		t.Fatal("missing limit")
	}
}
