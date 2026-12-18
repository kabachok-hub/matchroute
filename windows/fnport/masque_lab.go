package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"gioui.org/layout"
	"gioui.org/widget"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	masque "github.com/quic-go/masque-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/yosida95/uritemplate/v3"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

type masqueDatagrams struct{ *masque.Conn }

func (c masqueDatagrams) Read(b []byte) (int, error)  { n, _, err := c.ReadFrom(b); return n, err }
func (c masqueDatagrams) Write(b []byte) (int, error) { return c.WriteTo(b, c.RemoteAddr()) }

// The demo listens only on loopback and accepts exactly one preselected
// local UDP echo destination. No system trust changes or persistent keys.
func localMasque() (string, string, *tls.Config, func(), error) {
	fail := func(err error) (string, string, *tls.Config, func(), error) { return "", "", nil, nil, err }
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fail(err)
	}
	ip := net.IPv4(127, 0, 0, 1)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(5 * time.Minute), IPAddresses: []net.IP{ip}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return fail(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return fail(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	echo, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		return fail(err)
	}
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		echo.Close()
		return fail(err)
	}
	target := echo.LocalAddr().String()
	template := "https://" + sock.LocalAddr().String() + masquePath
	parsed := uritemplate.MustNew(template)
	proxy := new(masque.Proxy)
	server := &http3.Server{QUICConfig: &quic.Config{InitialPacketSize: 1350, EnableDatagrams: true}, EnableDatagrams: true, TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := masque.ParseProxyRequest(r, parsed)
		if err != nil || req.Target != target {
			w.WriteHeader(403)
			return
		}
		_ = proxy.Proxy(w, req)
	})}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, a, err := echo.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = echo.WriteToUDP(buf[:n], a)
		}
	}()
	go server.Serve(sock)
	return template, target, &tls.Config{RootCAs: roots, NextProtos: []string{http3.NextProtoH3}}, func() { server.Close(); sock.Close(); proxy.Close(); echo.Close() }, nil
}

const masquePath = "/.well-known/masque/udp/{target_host}/{target_port}/"

func masqueTemplate(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Path != "" && u.Path != "/" || strings.ContainsAny(u.Host, "{}%") {
		return "", errors.New("укажите HTTPS-адрес сервера без пути и ключей")
	}
	return "https://" + u.Host + masquePath, nil
}

// masque-go v0.6 cannot reset an expired read deadline. Open a new
// CONNECT-UDP stream per round and test both handshakes.
func probeMasque(ctx context.Context, template, target string, conf *tls.Config) (tunnelUDPReport, error) {
	a, err := probeMasqueOnce(ctx, template, target, conf)
	if err != nil || !a.OK {
		return a, err
	}
	b, err := probeMasqueOnce(ctx, template, target, conf)
	return mergeSeries(a, b), err
}
func probeMasqueOnce(ctx context.Context, template, target string, conf *tls.Config) (tunnelUDPReport, error) {
	t, err := uritemplate.New(template)
	if err != nil {
		return tunnelUDPReport{}, err
	}
	req, err := masque.NewRequest(ctx, t, target)
	if err != nil {
		return tunnelUDPReport{}, err
	}
	tr := masque.Transport{TLSClientConfig: conf}
	conn, resp, err := tr.Dial(req)
	if err != nil {
		if resp != nil {
			return tunnelUDPReport{}, fmt.Errorf("сервер ответил HTTP %d", resp.StatusCode)
		}
		return tunnelUDPReport{}, errors.New("не удалось открыть CONNECT-UDP через HTTP/3")
	}
	defer conn.Close()
	return probeSeries(ctx, masqueDatagrams{conn}, 1), nil
}
func runMasqueTest(raw string) string {
	ctx, stop := context.WithTimeout(context.Background(), 18*time.Second)
	defer stop()
	if strings.TrimSpace(raw) == "" {
		t, target, c, closeAll, err := localMasque()
		if err != nil {
			return "Не удалось создать локальный тест."
		}
		defer closeAll()
		r, err := probeMasque(ctx, t, target, c)
		if err != nil || !r.OK {
			return "Локальный тест MASQUE не прошёл."
		}
		return fmt.Sprintf("MASQUE работает на этом ПК. По HTTP/3 получено %d из %d UDP-пакетов. Интернет и пинг в игре не проверялись.", r.Got, r.Sent)
	}
	template, err := masqueTemplate(raw)
	if err != nil {
		return err.Error()
	}
	beacons := resolveBeacons()
	if len(beacons) == 0 {
		return "Нет адресов для проверки Epic."
	}
	dst := netip.AddrPortFrom(beacons[0], qos.EchoPort)
	direct, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		return "Не удалось открыть UDP для сравнения."
	}
	d := probeSeries(ctx, direct, 1)
	direct.Close()
	if d.OK {
		second, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(dst))
		if err != nil {
			return "Не удалось повторить замер до Epic."
		}
		d = mergeSeries(d, probeSeries(ctx, second, 1))
		second.Close()
	}
	r, err := probeMasque(ctx, template, dst.String(), nil)
	if err != nil {
		return "MASQUE — " + err.Error() + ". Проверьте адрес и поддержку RFC 9298."
	}
	describe := func(v tunnelUDPReport) string {
		if v.Got == 0 {
			return "нет ответов"
		}
		state := "нестабильно"
		if v.OK {
			state = "проверка пройдена"
		}
		return fmt.Sprintf("%s · %d/%d · %d мс · потери %d%% · разброс %d мс", state, v.Got, v.Sent, v.MedianRTT.Milliseconds(), v.LossPct, v.Jitter.Milliseconds())
	}
	return "Один сервер Epic, по две серии при успешном обмене.\nТекущая сеть — " + describe(d) + "\nMASQUE — " + describe(r) + "\nМаршрут игры не менялся."
}

type masqueLab struct {
	address widget.Editor
	start   widget.Clickable
	done    chan string
	result  string
}

func (v *view) updateLab(gtx C, busy bool) {
	l := &v.lab
	if l.done != nil {
		select {
		case l.result = <-l.done:
			l.done = nil
		default:
		}
	}
	if l.start.Clicked(gtx) && !busy && l.done == nil {
		ch := make(chan string, 1)
		l.done = ch
		l.result = "Проверяю HTTP/3 и UDP…"
		go func(addr string) { ch <- runMasqueTest(addr); changes.Add(1) }(l.address.Text())
	}
}
func (v *view) labCard(gtx C) D {
	l := &v.lab
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("MASQUE · тест", "Оставьте поле пустым для проверки на этом ПК. Для сравнения с Epic нужен свой HTTPS-сервер CONNECT-UDP по RFC 9298. Это отдельный тест без переключения игры.")
		label := "Проверить на этом ПК"
		st, _ := v.ctl.state()
		if strings.TrimSpace(l.address.Text()) != "" {
			label = "Сравнить с подключением до Epic"
		}
		if st != stateOff {
			label = "Сначала выключите MatchRoute"
		}
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return v.field(gtx, &l.address, "https://сервер — необязательно", 1)
		}), vspace(6), layout.Rigid(func(gtx C) D {
			return v.smallButton(gtx, &l.start, label, l.done == nil && st == stateOff && !v.autoBusy())
		}))
		if l.result != "" {
			kids = append(kids, vspace(6), layout.Rigid(v.label(13, colText, l.result).Layout))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}
