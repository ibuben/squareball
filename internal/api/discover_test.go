package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/ibuben/squareball/internal/session"
)

// remoteIMAP поднимает IMAP-сервер в памяти (TLS, самоподписанный сертификат)
// с ящиком info@c1.test и возвращает его порт.
func startRemoteIMAP(t *testing.T) int {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}

	mem := imapmemserver.New()
	u := imapmemserver.NewUser("info@c1.test", "secret")
	_ = u.Create("INBOX", nil)
	mem.AddUser(u)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:   imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}},
		Logger: log.New(io.Discard, "", 0),
	})
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

type testDNS map[string]string // домен → MX

func (d testDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if h, ok := d[name]; ok {
		return []*net.MX{{Host: h + ".", Pref: 10}}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (d testDNS) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	if host == "localhost" {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func TestAutodiscoverLogin(t *testing.T) {
	cfg := testConfig(t)
	// Свой сервер недоступен: вход через него закончится mail.unavailable.
	cfg.IMAP.Host, cfg.IMAP.Port, cfg.IMAP.Timeout = "127.0.0.1", 1, time.Second
	cfg.Sieve.Enabled = true
	cfg.Discovery.Enabled = true
	cfg.Discovery.IMAP.Port = startRemoteIMAP(t)
	cfg.Discovery.TLSVerify = false
	cfg.Discovery.AllowPrivateNetworks = true // тестовый сервер на 127.0.0.1
	cfg.Discovery.LocalDomains = []string{"panel.test"}
	s := newServer(t, cfg)
	s.finder.Resolver = testDNS{"c1.test": "localhost"}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, base: ts.URL, hc: &http.Client{Jar: jar}}

	login := func(user, pw string) (int, map[string]any) {
		return c.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": pw})
	}
	if st, body := login("info@c1.test", "wrong"); st != 401 || body["error"] != "auth.failed" {
		t.Fatalf("bad password: %d %v", st, body)
	}
	if st, body := login("info@nomx.test", "secret"); st != 502 || body["error"] != "auth.no_server" {
		t.Fatalf("unknown domain: %d %v", st, body)
	}
	// Домен своего сервера идёт на imap из конфига, как без autodiscover.
	if st, body := login("info@panel.test", "secret"); st != 502 || body["error"] != "mail.unavailable" {
		t.Fatalf("local domain: %d %v", st, body)
	}

	st, me := login("Info@C1.test", "secret")
	if st != 200 || me["mailbox"] != "info@c1.test" {
		t.Fatalf("login: %d %v", st, me)
	}
	feat := me["features"].(map[string]any)
	if feat["sieve"] != false || feat["password_change"] != false {
		t.Errorf("features for remote session: %v", feat)
	}
	c.csrf = me["csrf"].(string)
	// Переподключение пула идёт на найденный сервер, а не на imap.host.
	s.pool.CloseAll()
	st, body := c.do("GET", "/api/v1/folders", nil)
	if st != 200 || len(body["folders"].([]any)) == 0 {
		t.Fatalf("folders: %d %v", st, body)
	}
	if st, body := c.do("GET", "/api/v1/sieve", nil); st != 404 {
		t.Errorf("sieve for remote session: %d %v", st, body)
	}
	if smtp := s.smtpCfg(&session.Session{MailHost: "localhost"}); smtp.Host != "localhost" || smtp.Port != 465 || smtp.Security != "tls" || smtp.Auth != "session" {
		t.Errorf("smtp: %+v", smtp.Endpoint)
	}
}
