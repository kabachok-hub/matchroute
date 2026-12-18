package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

// This build identifier is extractable. It is not proof of purchase.
var relayTrust, relayBootstrap string

type deviceRecord struct{ Key, Leaf []byte }

func relayEnabled() bool { return trialFolder != "" || relayTrust != "" && relayBootstrap != "" }
func (g *gameTrial) device(ctx context.Context, path string) error {
	var record deviceRecord
	if raw, err := os.ReadFile(path); err == nil && len(raw) < 16384 {
		if plain, err := profileCrypt(raw, true); err == nil {
			if json.Unmarshal(plain, &record) != nil {
				record = deviceRecord{}
			}
		}
	}
	key, err := x509.ParseECPrivateKey(record.Key)
	if err != nil || key.Curve != elliptic.P256() {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		record = deviceRecord{}
		record.Key, err = x509.MarshalECPrivateKey(key)
		if err != nil {
			return err
		}
	}
	valid := func(der []byte, now time.Time) bool {
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			return false
		}
		return key.PublicKey.Equal(leaf.PublicKey) && !leaf.IsCA && now.Before(leaf.NotAfter) && !time.Now().Before(leaf.NotBefore)
	}
	if !valid(record.Leaf, time.Now().Add(5*24*time.Hour)) {
		leaf, err := g.enroll(ctx, key)
		if err == nil && valid(leaf, time.Now()) {
			record.Leaf = leaf
			plain, err := json.Marshal(record)
			if err != nil {
				return err
			}
			sealed, err := profileCrypt(plain, false)
			if err != nil {
				return err
			}
			tmp, err := os.CreateTemp(filepath.Dir(path), "mr-device-*")
			if err != nil {
				return err
			}
			defer os.Remove(tmp.Name())
			_, err = tmp.Write(sealed)
			closeErr := tmp.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			if err = os.Rename(tmp.Name(), path); err != nil {
				return err
			}
		} else if !valid(record.Leaf, time.Now()) {
			return errors.New("certificate unavailable")
		}
	}
	g.conf.Certificates = []tls.Certificate{{Certificate: [][]byte{record.Leaf}, PrivateKey: key}}
	return nil
}
func (g *gameTrial) enroll(parent context.Context, key *ecdsa.PrivateKey) ([]byte, error) {
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+g.endpoint.String()+"/v1/device", bytes.NewReader(csr))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+relayBootstrap)
	tr := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: g.conf.RootCAs, ServerName: g.endpoint.Addr().String(), MinVersion: tls.VersionTLS13}, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return wnet.DialTCP(ctx, g.endpoint) }}
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, errors.New("device enrollment refused")
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2048))
}
func relayRoots() *x509.CertPool {
	der, err := base64.StdEncoding.DecodeString(relayTrust)
	if err != nil {
		return nil
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return roots
}
