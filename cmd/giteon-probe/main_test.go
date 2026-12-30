package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

// instance serves HTTP/2 and, if asked, HTTP/3 on the same port number.
type instance struct {
	url string
	pem []byte
}

func serve(t *testing.T, status int, certValid time.Duration, withHTTP3 bool) instance {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(certValid),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
	})
	s := httptest.NewUnstartedServer(handler)
	s.TLS, s.EnableHTTP2 = config.Clone(), true
	s.StartTLS()
	t.Cleanup(s.Close)
	if withHTTP3 {
		conn, err := net.ListenPacket("udp", s.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		h3 := &http3.Server{Handler: handler, TLSConfig: http3.ConfigureTLSConfig(config)}
		go func() { _ = h3.Serve(conn) }()
		t.Cleanup(func() { _ = h3.Close(); _ = conn.Close() })
	}
	return instance{s.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func greeter(t *testing.T, line string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			fmt.Fprint(conn, line)
			_ = conn.Close()
		}
	}()
	return l.Addr().String()
}

func TestProbe(t *testing.T) {
	const month, day = 30 * 24 * time.Hour, 24 * time.Hour
	good := serve(t, http.StatusOK, month, true)
	stranger := serve(t, http.StatusOK, month, true)
	ssh := greeter(t, "SSH-2.0-Go\r\n")
	// Each failing case names the checks that must fail and why. All others have to pass.
	for name, c := range map[string]struct {
		target instance
		trust  []byte
		ssh    string
		want   []string
	}{
		"healthy":              {good, good.pem, ssh, nil},
		"not ready":            {serve(t, http.StatusServiceUnavailable, month, true), nil, ssh, []string{"HTTP/2: status 503", "HTTP/3: status 503"}},
		"redirect":             {serve(t, http.StatusFound, month, true), nil, ssh, []string{"HTTP/2: status 302", "HTTP/3: status 302"}},
		"no HTTP/3":            {serve(t, http.StatusOK, month, false), nil, ssh, []string{"HTTP/3: "}},
		"certificate runs out": {serve(t, http.StatusOK, 13*day, true), nil, ssh, []string{"HTTP/2: the certificate expires in 13.0 days", "HTTP/3: the certificate expires in 13.0 days"}},
		"unknown authority":    {good, stranger.pem, ssh, []string{"HTTP/2: tls: failed to verify", "HTTP/3: "}},
		"not an SSH server":    {good, good.pem, greeter(t, "220 mail\r\n"), []string{`SSH: the greeting is "220 mail`}},
		"silent SSH server":    {good, good.pem, greeter(t, ""), []string{"SSH: no greeting"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := prober{timeout: 2 * time.Second, certValid: 14 * day}
			if c.trust == nil {
				c.trust = c.target.pem
			}
			if !p.trust(c.trust) {
				t.Fatal("bad certificate")
			}
			var out bytes.Buffer
			if passed := p.run(&out, []string{c.target.url}, c.ssh); passed != (len(c.want) == 0) {
				t.Errorf("passed = %v", passed)
			}
			report := strings.NewReplacer(" "+c.target.url, "", " "+c.ssh, "").Replace(out.String())
			for _, w := range c.want {
				if !strings.Contains(report, "FAIL "+w) {
					t.Errorf("no failure %q", w)
				}
			}
			if ok, failed := strings.Count(report, "ok   "), strings.Count(report, "FAIL "); failed != len(c.want) || ok+failed != 3 {
				t.Errorf("%d checks passed and %d failed", ok, failed)
			}
			if t.Failed() {
				t.Log(out.String())
			}
		})
	}
}
