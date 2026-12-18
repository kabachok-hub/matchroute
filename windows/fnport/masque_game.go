package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	masque "github.com/quic-go/masque-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/yosida95/uritemplate/v3"
)

// Production builds use trialEndpoint with device enrollment. File credentials are local tests only.
var trialFolder, trialEndpoint, trialUntil string

type gameTrial struct {
	excluded               map[string]bool
	manualExcluded         map[string]bool
	manualSkip             atomic.Bool
	skippedNon9k           atomic.Int64
	standalone             *connectionRouter
	release                func()
	pick                   atomic.Pointer[gamePick]
	done                   chan struct{}
	conf                   *tls.Config
	endpoint               netip.AddrPort
	sent, received, failed atomic.Int64
}

func loadTrial() *gameTrial {
	if !relayEnabled() {
		return nil
	}
	if trialUntil != "" {
		until, err := time.Parse(time.RFC3339, trialUntil)
		if err != nil || !time.Now().Before(until) {
			return nil
		}
	}
	dst, err := netip.ParseAddrPort(trialEndpoint)
	if err != nil || !dst.Addr().Is4() {
		return nil
	}
	if relayTrust != "" {
		roots := relayRoots()
		if roots == nil {
			return nil
		}
		return &gameTrial{done: make(chan struct{}), endpoint: dst, conf: &tls.Config{ServerName: dst.Addr().String(), RootCAs: roots, NextProtos: []string{http3.NextProtoH3}}}
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(trialFolder, "client.crt"), filepath.Join(trialFolder, "client.key"))
	if err != nil {
		return nil
	}
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(filepath.Join(trialFolder, "server.crt"))
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return nil
	}
	return &gameTrial{done: make(chan struct{}), endpoint: dst, conf: &tls.Config{ServerName: dst.Addr().String(), RootCAs: roots, NextProtos: []string{http3.NextProtoH3}, Certificates: []tls.Certificate{pair}}}
}
func (g *gameTrial) summary() string {
	if g == nil {
		return ""
	}
	if g.failed.Load() > 0 {
		return fmt.Sprintf("MASQUE · резервный маршрут или ошибка. Через MASQUE отправлено %d, получено %d.", g.sent.Load(), g.received.Load())
	}
	if g.sent.Load() == 0 {
		return "MASQUE выбран · игровые пакеты через него пока не зафиксированы."
	}
	return fmt.Sprintf("MASQUE за запуск · отправлено %d, получено %d.", g.sent.Load(), g.received.Load())
}

type trialConn struct {
	masqueDatagrams
	socket *net.UDPConn
	q      *quic.Conn
	trial  *gameTrial
	once   sync.Once
}

func (c *trialConn) Close() error {
	c.once.Do(func() { c.q.CloseWithError(0, ""); c.socket.Close(); c.Conn.Close() })
	return nil
}
func (c *trialConn) Read(p []byte) (int, error) {
	n, err := c.masqueDatagrams.Read(p)
	if err == nil {
		c.trial.received.Add(1)
	}
	return n, err
}
func (c *trialConn) Write(p []byte) (int, error) {
	n, err := c.masqueDatagrams.Write(p)
	if err == nil {
		c.trial.sent.Add(1)
	} else {
		c.trial.failed.Add(1)
	}
	return n, err
}
func (g *gameTrial) dial(parent context.Context, dst netip.AddrPort) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	t, err := uritemplate.New("https://" + g.endpoint.String() + masquePath)
	if err != nil {
		return nil, err
	}
	req, err := masque.NewRequest(ctx, t, dst.String())
	if err != nil {
		return nil, err
	}
	sock, err := wnet.ListenUDP(0, true)
	if err != nil {
		return nil, err
	}
	q, err := quic.Dial(ctx, sock, net.UDPAddrFromAddrPort(g.endpoint), g.conf, &quic.Config{EnableDatagrams: true, InitialPacketSize: 1350, MaxIdleTimeout: 30 * time.Second})
	if err != nil {
		sock.Close()
		return nil, err
	}
	tr := masque.Transport{}
	cli, err := tr.NewClientConn(q)
	if err == nil {
		stop := context.AfterFunc(ctx, func() { q.CloseWithError(0, "timeout") })
		var tunnel *masque.Conn
		tunnel, _, err = cli.Dial(req)
		if !stop() && err == nil {
			err = context.DeadlineExceeded
		}
		if err == nil {
			return &trialConn{masqueDatagrams: masqueDatagrams{tunnel}, socket: sock, q: q, trial: g}, nil
		}
	}
	q.CloseWithError(0, "")
	sock.Close()
	return nil, err
}
func (e *engine) trialMatch(f *uflow) bool {
	dst := f.key.dst
	return e.trial != nil && f.match && dst.Port() >= 9000 && dst.Port() <= 9999 && dst.Addr().Is4() && dst.Addr().IsGlobalUnicast() && !dst.Addr().IsPrivate() && dst != e.trial.endpoint
}
