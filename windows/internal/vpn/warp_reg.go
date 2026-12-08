package vpn

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
)

const (
	warpAPIHost    = "api.cloudflareclient.com"
	warpAPIVersion = "v0a5641"
)

// WarpAPIAddrs are Cloudflare registration API addresses across distinct prefixes
// that answer for api.cloudflareclient.com when domestic resolvers return unreachable ranges.
var WarpAPIAddrs = []netip.Addr{
	netip.MustParseAddr("104.16.24.84"),
	netip.MustParseAddr("104.16.192.82"),
	netip.MustParseAddr("162.159.138.105"),
	netip.MustParseAddr("172.64.155.141"),
	netip.MustParseAddr("104.18.32.115"),
}

// Optional build-time injected relay settings (via -ldflags; empty in public source).
var (
	warpRelayURL  string
	warpRelayHost string
	warpRelayAddr string
	warpRelayKey  string
)

type warpRegResponse struct {
	ID     string `json:"id"`
	Token  string `json:"token"`
	Config *struct {
		Peers []struct {
			PublicKey string `json:"public_key"`
		} `json:"peers"`
		Interface struct {
			Addresses struct {
				V4 string `json:"v4"`
			} `json:"addresses"`
		} `json:"interface"`
	} `json:"config"`
}

// warpHello matches the 1.1.1.1 Android client's TLS ClientHello (from ViRb3/wgcf, MIT).
func warpHello() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		TLSVersMin:         utls.VersionTLS12,
		TLSVersMax:         utls.VersionTLS12,
		CipherSuites:       []uint16{utls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384, utls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384},
		CompressionMethods: []uint8{0},
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{},
			&utls.ExtendedMasterSecretExtension{},
			&utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateNever},
			&utls.SupportedCurvesExtension{Curves: []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}},
			&utls.SupportedPointsExtension{SupportedPoints: []uint8{0}},
			&utls.SessionTicketExtension{},
			&utls.ALPNExtension{AlpnProtocols: []string{"http/1.1"}},
			&utls.StatusRequestExtension{},
			&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: []utls.SignatureScheme{
				utls.ECDSAWithP256AndSHA256, utls.PSSWithSHA256, utls.PKCS1WithSHA256,
				utls.ECDSAWithP384AndSHA384, utls.PSSWithSHA384, utls.PKCS1WithSHA384,
				utls.PSSWithSHA512, utls.PKCS1WithSHA512, utls.PKCS1WithSHA1,
			}},
			&utls.UtlsPaddingExtension{GetPaddingLen: utls.BoringPaddingStyle},
		},
	}
}

// splitConn splits the initial TLS ClientHello write across TCP segments (and optionally
// across two TLS handshake records) in the middle of the SNI hostname.
type splitConn struct {
	net.Conn
	mark    []byte
	records bool
	done    bool
}

func (c *splitConn) Write(b []byte) (int, error) {
	if c.done {
		return c.Conn.Write(b)
	}
	c.done = true
	cut := bytes.Index(b, c.mark)
	if cut < 0 {
		cut = len(b) / 2
	} else {
		cut += len(c.mark) / 2
	}
	parts := [][]byte{b[:1], b[1:cut], b[cut:]}
	if c.records && len(b) > 5 && b[0] == 22 && cut > 5 && cut < len(b) {
		rec := func(body []byte) []byte {
			return append([]byte{b[0], b[1], b[2], byte(len(body) >> 8), byte(len(body))}, body...)
		}
		first, second := rec(b[5:cut]), rec(b[cut:])
		parts = [][]byte{first[:1], first[1:], second}
	}
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		if _, err := c.Conn.Write(part); err != nil {
			return 0, err
		}
		time.Sleep(15 * time.Millisecond)
	}
	return len(b), nil
}

// RegisterWARP generates a local X25519 keypair and registers the public key with Cloudflare.
// dialTCP connects out of the physical WAN interface; extraIPs provides resolved fallback API IPs.
func RegisterWARP(
	ctx context.Context,
	dialTCP func(context.Context, netip.AddrPort) (net.Conn, error),
	extraIPs []netip.Addr,
) (AWGConfig, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return AWGConfig{}, err
	}
	ips := append(append([]netip.Addr(nil), WarpAPIAddrs...), extraIPs...)
	call := func(method, endpointPath, token string, body []byte) ([]byte, error) {
		tc, err := connectWARPAPI(ctx, dialTCP, ips)
		if err != nil {
			return nil, err
		}
		defer tc.Close()
		stop := context.AfterFunc(ctx, func() { _ = tc.Close() })
		defer stop()

		req, _ := http.NewRequest(method, "https://"+warpAPIHost+"/"+warpAPIVersion+endpointPath, bytes.NewReader(body))
		req.Header.Set("User-Agent", "1.1.1.1/6.38.9-5641 (Android 16.0.0)")
		req.Header.Set("CF-Client-Version", "a-6.38.9-5641")
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		req.Header.Set("Connection", "close")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if err := req.Write(tc); err != nil {
			return nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(tc), req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("Cloudflare ответил %s", resp.Status)
		}
		return b, nil
	}

	body, _ := json.Marshal(map[string]any{
		"fcm_token":     "",
		"install_id":    "",
		"key":           base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()),
		"locale":        "en_US",
		"model":         "PC",
		"tos":           time.Now().Format(time.RFC3339Nano),
		"serial_number": "",
		"os_version":    "16.0.0",
		"key_type":      "curve25519",
		"tunnel_type":   "wireguard",
	})
	reply, err := call("POST", "/reg", "", body)
	if err != nil {
		// Last resort: if direct WAN interface attempts all failed (e.g. strict ISP DPI),
		// try the default OS network/proxy stack in case a system VPN or proxy is active.
		var fbErr error
		reply, fbErr = fallbackPostReg(ctx, body)
		if fbErr != nil {
			return AWGConfig{}, err
		}
	}
	var reg warpRegResponse
	if err := json.Unmarshal(reply, &reg); err != nil {
		return AWGConfig{}, fmt.Errorf("непонятный ответ Cloudflare: %w", err)
	}
	if reg.Config == nil && reg.ID != "" && !strings.ContainsAny(reg.ID, "/?#\\\r\n") {
		if b, err := call("GET", "/reg/"+reg.ID, reg.Token, nil); err == nil {
			_ = json.Unmarshal(b, &reg)
		}
	}
	if reg.Config == nil || len(reg.Config.Peers) == 0 || reg.Config.Interface.Addresses.V4 == "" {
		return AWGConfig{}, errors.New("Cloudflare не прислал настройки туннеля")
	}
	cfg := AWGConfig{
		MTU:        1280,
		PrivateKey: base64.StdEncoding.EncodeToString(priv.Bytes()),
		PeerKey:    reg.Config.Peers[0].PublicKey,
		Address:    reg.Config.Interface.Addresses.V4,
		Jc:         4,
		Jmin:       40,
		Jmax:       70,
		H1:         "1",
		H2:         "2",
		H3:         "3",
		H4:         "4",
	}
	return cfg, nil
}

func fallbackPostReg(parent context.Context, body []byte) ([]byte, error) {
	if b, err := postRegURL(parent, "https://"+warpAPIHost+"/"+warpAPIVersion+"/reg", "", "", "", body); err == nil {
		return b, nil
	} else if warpRelayURL == "" {
		return nil, err
	}
	return postRegURL(parent, warpRelayURL, warpRelayHost, warpRelayAddr, warpRelayKey, body)
}

func postRegURL(parent context.Context, targetURL, tlsHost, dialAddr, relayKey string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			if dialAddr != "" {
				return dialer.DialContext(dctx, network, dialAddr)
			}
			return dialer.DialContext(dctx, network, addr)
		},
	}
	if tlsHost != "" {
		tr.TLSClientConfig = &tls.Config{ServerName: tlsHost}
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: 6 * time.Second}
	req, err := http.NewRequestWithContext(ctx, "POST", targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "1.1.1.1/6.38.9-5641 (Android 16.0.0)")
	req.Header.Set("CF-Client-Version", "a-6.38.9-5641")
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	if relayKey != "" {
		req.Header.Set("X-MR-Key", relayKey)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("Cloudflare ответил %s", resp.Status)
	}
	return b, nil
}

func dedupAddrs(in []netip.Addr) []netip.Addr {
	seen := make(map[netip.Addr]bool, len(in))
	out := make([]netip.Addr, 0, len(in))
	for _, ip := range in {
		ip = ip.Unmap()
		if !ip.Is4() || seen[ip] {
			continue
		}
		seen[ip] = true
		out = append(out, ip)
	}
	return out
}

func dialWARPTLS(
	ctx context.Context,
	dialTCP func(context.Context, netip.AddrPort) (net.Conn, error),
	ip netip.Addr,
	records bool,
) (*utls.UConn, bool, error) {
	raw, err := dialTCP(ctx, netip.AddrPortFrom(ip, 443))
	if err != nil {
		return nil, false, fmt.Errorf("не соединяется с Cloudflare: %w", err)
	}
	_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
	sc := &splitConn{Conn: raw, mark: []byte(warpAPIHost), records: records}
	tc := utls.UClient(sc, &utls.Config{ServerName: warpAPIHost, NextProtos: []string{"http/1.1"}}, utls.HelloCustom)
	err = tc.ApplyPreset(warpHello())
	if err == nil {
		err = tc.HandshakeContext(ctx)
	}
	if err == nil {
		_ = raw.SetDeadline(time.Now().Add(20 * time.Second))
		return tc, false, nil
	}
	_ = raw.Close()
	return nil, true, err
}

func connectWARPAPI(
	ctx context.Context,
	dialTCP func(context.Context, netip.AddrPort) (net.Conn, error),
	ips []netip.Addr,
) (*utls.UConn, error) {
	unique := dedupAddrs(ips)
	if len(unique) == 0 {
		return nil, errors.New("не найден адрес " + warpAPIHost)
	}

	type attempt struct {
		ip      netip.Addr
		records bool
	}
	var attempts []attempt
	// Prefer TLS-record + SNI split first, then plain TCP SNI split across all IPs.
	for _, records := range []bool{true, false} {
		for _, ip := range unique {
			attempts = append(attempts, attempt{ip: ip, records: records})
		}
	}

	var lastErr error
	var handshakeFailed bool
	const batchSize = 5
	for i := 0; i < len(attempts); i += batchSize {
		if ctx.Err() != nil {
			break
		}
		end := i + batchSize
		if end > len(attempts) {
			end = len(attempts)
		}
		batch := attempts[i:end]

		waveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		type res struct {
			conn      *utls.UConn
			handshake bool
			err       error
		}
		ch := make(chan res, len(batch))
		var wg sync.WaitGroup
		for _, a := range batch {
			wg.Add(1)
			go func(att attempt) {
				defer wg.Done()
				c, hs, err := dialWARPTLS(waveCtx, dialTCP, att.ip, att.records)
				if err != nil {
					ch <- res{handshake: hs, err: err}
					return
				}
				ch <- res{conn: c}
			}(a)
		}

		var winner *utls.UConn
		for range batch {
			r := <-ch
			if r.conn != nil && winner == nil {
				winner = r.conn
				cancel()
			} else if r.conn != nil {
				_ = r.conn.Close()
			} else if r.err != nil {
				if r.handshake {
					handshakeFailed = true
				}
				lastErr = r.err
			}
		}
		cancel()
		wg.Wait()
		if winner != nil {
			return winner, nil
		}
	}

	if handshakeFailed {
		return nil, fmt.Errorf("HTTPS к Cloudflare не прошёл (%v): похоже, провайдер блокирует регистрацию WARP. "+
			"Получите ключ в другой сети (дома, с телефона) или импортируйте готовый файл .conf", lastErr)
	}
	if lastErr == nil {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
		} else {
			lastErr = errors.New("не найден адрес " + warpAPIHost)
		}
	}
	return nil, fmt.Errorf("не удалось подключиться к Cloudflare (%w): похоже, провайдер блокирует регистрацию WARP — импортируйте готовый .conf", lastErr)
}
