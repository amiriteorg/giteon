//go:build lab

package lab

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// curl finds a build with HTTP/3. A missing one is a failure, not a skip: a run without it proves
// nothing about HTTP/3.
func curl(t *testing.T) string {
	t.Helper()
	for _, path := range []string{os.Getenv("CURL"), "/opt/homebrew/opt/curl/bin/curl", "curl"} {
		if path == "" {
			continue
		}
		if out, err := exec.Command(path, "-V").Output(); err == nil && regexp.MustCompile(`\bHTTP3\b`).Match(out) {
			return path
		}
	}
	t.Fatal("no curl with HTTP/3 support; set CURL to one")
	return ""
}

func fetch(t *testing.T, flags ...string) (version, status string, err error) {
	t.Helper()
	args := append([]string{"--cacert", env.caFile, "-sS", "--max-time", "15", "-o", "/dev/null",
		"-w", "%{http_version} %{http_code}"}, flags...)
	out, err := run(t, "", nil, curl(t), append(args, env.url(env.giteonHost)+"/healthz")...)
	if f := strings.Fields(out); err == nil && len(f) == 2 {
		return f[0], f[1], nil
	}
	return "", "", fmt.Errorf("%v: %s", err, out)
}

// GIT-011: the client's negotiated protocol, not the server's advertisement.
func TestNegotiatedProtocols(t *testing.T) {
	for flag, want := range map[string]string{"--http3-only": "3", "--http2": "2", "--http1.1": "1.1"} {
		got, status, err := fetch(t, flag)
		if err != nil || got != want || status != "200" {
			t.Errorf("curl %s negotiated %q, status %q, error %v; want %q", flag, got, status, err, want)
		}
	}

	res, err := env.client().Get(env.url(env.giteonHost) + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Get("Alt-Svc"); !strings.Contains(got, `h3=":`+env.httpsPort+`"`) {
		t.Errorf("Alt-Svc = %q, want the port clients can reach", got)
	}

	out, err := run(t, "", nil, curl(t), "-sS", "-o", "/dev/null", "-w", "%{http_code} %{redirect_url}",
		"http://"+env.giteonHost+":"+env.httpPort+"/x?y=1")
	// Traefik answers GET with 301 and other methods with 308.
	if want := "301 " + env.url(env.giteonHost) + "/x?y=1"; must(t, out, err) != want {
		t.Errorf("plain HTTP gave %q, want %q", out, want)
	}
}

// GIT-011: with UDP dropped, a normal client still gets through over TCP.
func TestFallbackWhenUDPIsBlocked(t *testing.T) {
	profile, ok := strings.CutPrefix(env.dockerContext, "colima-")
	if !ok {
		t.Skip("NOT VERIFIED: dropping UDP needs the Colima lab VM")
	}
	// The rule lives only inside the disposable VM.
	rule := func(action string) (string, error) {
		return run(t, "", nil, "colima", "ssh", "--profile", profile, "--",
			"sudo", "iptables", action, "INPUT", "-p", "udp", "--dport", env.httpsPort, "-j", "DROP")
	}
	out, err := rule("-I")
	must(t, out, err)
	blocked := true
	t.Cleanup(func() {
		if blocked {
			_, _ = exec.Command("colima", "ssh", "--profile", profile, "--",
				"sudo", "iptables", "-D", "INPUT", "-p", "udp", "--dport", env.httpsPort, "-j", "DROP").CombinedOutput()
		}
	})

	if v, _, err := fetch(t, "--http3-only", "--connect-timeout", "4"); err == nil {
		t.Fatalf("UDP is not actually blocked: got HTTP/%s", v)
	}
	if v, status, err := fetch(t, "--http3"); err != nil || v != "2" || status != "200" {
		t.Errorf("no fallback to HTTP/2: version %q, status %q, %v", v, status, err)
	}

	out, err = rule("-D")
	must(t, out, err)
	blocked = false
	if v, _, err := fetch(t, "--http3-only"); err != nil || v != "3" {
		t.Errorf("HTTP/3 did not come back: %q %v", v, err)
	}
}

// GIT-011: slow requests may last an hour, so one client can have only a hundred of them at a time. That doesn't
// affect the others.
func TestLimitPerClient(t *testing.T) {
	status := func() string {
		t.Helper()
		out, err := run(t, "", nil, curl(t), "--cacert", env.caFile, "-sS", "--max-time", "15", "-o", "/dev/null", "-w", "%{http_code}", env.url(env.gitHost)+"/api/healthz")
		return must(t, out, err)
	}
	// A request that never comes to its end. The forge waits for the rest of it, because the sender has an account.
	alice := env.newUser(t, "alice")
	begin := func() *tls.Conn {
		t.Helper()
		conn, err := tls.Dial("tcp", "127.0.0.1:"+env.httpsPort, &tls.Config{ServerName: env.gitHost, RootCAs: env.roots})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := fmt.Fprintf(conn, "POST /api/v1/markdown HTTP/1.1\r\nHost: %s\r\nAuthorization: token %s\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{", env.gitHost, alice.token); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	var open []*tls.Conn
	for range 99 {
		open = append(open, begin())
	}
	time.Sleep(2 * time.Second)
	if got := status(); got != "200" {
		t.Fatalf("control: with 99 requests open, another one gets %s", got)
	}
	open = append(open, begin())
	waitFor(t, "the limit", func() bool { return status() == "429" })
	// Another client: a container has its own address.
	out, err := env.docker(t, "exec", env.container("forgejo"), "curl", "-sk", "--max-time", "15", "-o", "/dev/null", "-w", "%{http_code}",
		"--connect-to", "::traefik:8443", env.url(env.gitHost)+"/api/healthz")
	if must(t, out, err) != "200" {
		t.Errorf("another client gets %s", out)
	}
	if got := status(); got != "429" {
		t.Errorf("control: at the same time, this one gets %s", got)
	}
	for _, conn := range open {
		_ = conn.Close()
	}
	waitFor(t, "the end of the limit", func() bool { return status() == "200" })
}

// GIT-044: somebody's agents wait in line at one address, up to the limit of the edge, and the pages still open there.
func TestAgentsLeaveRoomForPages(t *testing.T) {
	alice := env.newUser(t, "alice")
	repo, _ := env.newRepo(t, alice, "tides")
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	b := env.giteonBrowser(t, alice)
	a := env.newAgent(t, b, made.ID, repo, alice)
	transfers := strings.TrimPrefix(a.address, env.url(env.giteonHost))
	// Without a lease, Giteon refuses at once. So the answer shows whether a request gets there.
	status := func() int {
		t.Helper()
		res, err := env.client().Get(a.address + "/info/refs?service=git-upload-pack")
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	begin := func() {
		t.Helper()
		conn, err := tls.Dial("tcp", "127.0.0.1:"+env.httpsPort, &tls.Config{ServerName: env.giteonHost, RootCAs: env.roots})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := fmt.Fprintf(conn, "POST %s/git-upload-pack HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: 100\r\n\r\n0", transfers, env.giteonHost, basic("agent", a.lease)); err != nil {
			t.Fatal(err)
		}
	}
	for range 149 {
		begin()
	}
	time.Sleep(2 * time.Second)
	if got := status(); got != http.StatusUnauthorized {
		t.Fatalf("control: with 149 transfers open, another one gets %d", got)
	}
	begin()
	waitFor(t, "the limit", func() bool { return status() == http.StatusTooManyRequests })
	if page := b.giteon(t, "/", http.StatusOK); !strings.Contains(page, alice.name) {
		t.Errorf("the first page is not Alice's: %s", page)
	}
	if got := status(); got != http.StatusTooManyRequests {
		t.Errorf("control: meanwhile, a transfer gets %d", got)
	}
}

// GIT-011: a resumed QUIC session must not carry early data, because early data can be replayed. The
// control server accepts early data, which shows that this client would notice.
func TestNoEarlyData(t *testing.T) {
	control := startEarlyDataServer(t)
	if resumed, early := resume(t, control.addr, control.tls); !resumed || !early {
		t.Fatalf("control: resumed=%v early=%v; the test can't detect early data", resumed, early)
	}

	edge := &tls.Config{RootCAs: env.roots, ServerName: env.giteonHost, NextProtos: []string{http3.NextProtoH3}}
	resumed, early := resume(t, "127.0.0.1:"+env.httpsPort, edge)
	if !resumed {
		t.Error("the edge did not resume the session, so early data was never at stake")
	}
	if early {
		t.Error("the edge accepted early data over QUIC")
	}

	// TLS over TCP: the session ticket states how much early data the server takes.
	session := filepath.Join(t.TempDir(), "session")
	out, err := run(t, "", nil, "sh", "-c", fmt.Sprintf(
		`(printf 'GET /healthz HTTP/1.1\r\nHost: %[1]s\r\nConnection: close\r\n\r\n'; sleep 1) |
		 openssl s_client -connect 127.0.0.1:%[2]s -servername %[1]s -CAfile %[3]s -tls1_3 -sess_out %[4]s -ign_eof &&
		 openssl sess_id -in %[4]s -noout -text`, env.giteonHost, env.httpsPort, env.caFile, session))
	must(t, out, err)
	if !strings.Contains(out, "TLS session ticket") {
		t.Fatalf("no session ticket over TCP:\n%s", out)
	}
	if m := regexp.MustCompile(`Max Early Data: (\d+)`).FindAllStringSubmatch(out, -1); len(m) == 0 {
		t.Fatalf("openssl did not report the early-data limit:\n%s", out)
	} else {
		for _, v := range m {
			if v[1] != "0" {
				t.Errorf("the edge accepts %s bytes of early data over TCP", v[1])
			}
		}
	}
}

// resume opens a connection, then a second one from the same session cache, and reports whether the
// second was resumed and whether the server accepted early data on it.
func resume(t *testing.T, addr string, conf *tls.Config) (resumed, early bool) {
	t.Helper()
	conf = conf.Clone()
	conf.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	get := func() quic.ConnectionState {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		conn, err := quic.DialAddrEarly(ctx, addr, conf, &quic.Config{})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseWithError(0, "")
		tr := &http3.Transport{}
		// The special method asks the client to send before the handshake completes.
		req, _ := http.NewRequestWithContext(ctx, http3.MethodGet0RTT, "https://"+conf.ServerName+"/healthz", nil)
		res, err := tr.NewClientConn(conn).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		<-conn.HandshakeComplete()
		time.Sleep(200 * time.Millisecond) // the ticket arrives after the handshake
		return conn.ConnectionState()
	}
	get()
	state := get()
	return state.TLS.DidResume, state.Used0RTT
}

type controlServer struct {
	addr string
	tls  *tls.Config
}

func startEarlyDataServer(t *testing.T) controlServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"control.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http3.Server{
		Handler:    http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }),
		TLSConfig:  http3.ConfigureTLSConfig(&tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}),
		QUICConfig: &quic.Config{Allow0RTT: true},
	}
	go func() { _ = srv.Serve(pc) }()
	t.Cleanup(func() { _ = srv.Close(); _ = pc.Close() })
	return controlServer{pc.LocalAddr().String(), &tls.Config{RootCAs: pool, ServerName: "control.test", NextProtos: []string{http3.NextProtoH3}}}
}

// GIT-011: a push or LFS upload may take longer than Traefik's default 60-second request limit.
func TestSlowUploadIsNotCutOff(t *testing.T) {
	if testing.Short() {
		t.Skip("NOT VERIFIED in short mode: takes over a minute")
	}
	alice := env.newUser(t, "alice")
	repo, _ := env.newRepo(t, alice, "slow")
	for i, version := range []string{"--http2", "--http1.1"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			// Different content each time: the forge skips an object it already has.
			blob := bytes.Repeat([]byte{byte('a' + i)}, 700<<10)
			sum := sha256.Sum256(blob)
			href, header := env.startUpload(t, alice, repo, hex.EncodeToString(sum[:]), len(blob))
			dir := t.TempDir()
			blobFile, headerFile := filepath.Join(dir, "blob"), filepath.Join(dir, "headers")
			if err := errors.Join(os.WriteFile(blobFile, blob, 0o600), os.WriteFile(headerFile, []byte(header), 0o600)); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			out, err := run(t, "", nil, curl(t), version, "--cacert", env.caFile, "-sS", "-o", "/dev/null",
				"-w", "%{http_code}", "--limit-rate", "10k", "-H", "@"+headerFile, "-T", blobFile, href)
			took := time.Since(start).Round(time.Second)
			if err != nil || out != "200" {
				t.Errorf("the upload ended after %s: %v %s", took, err, out)
			} else if took < 62*time.Second {
				t.Errorf("the upload took only %s, so it never crossed the 60-second limit", took)
			}
		})
	}
}

// startUpload asks the forge where to send an LFS object, and returns the address and its headers.
func (l *lab) startUpload(t *testing.T, u *user, repo, oid string, size int) (href, header string) {
	t.Helper()
	status, body := l.lfs(t, u, repo, map[string]any{"operation": "upload", "transfers": []string{"basic"},
		"objects": []map[string]any{{"oid": oid, "size": size}}})
	var batch struct {
		Objects []struct {
			Actions map[string]struct {
				Href   string
				Header map[string]string
			}
		}
	}
	if err := json.Unmarshal(body, &batch); status != http.StatusOK || err != nil || len(batch.Objects) != 1 {
		t.Fatalf("LFS batch = %d (%v): %s", status, err, body)
	}
	up := batch.Objects[0].Actions["upload"]
	for k, v := range up.Header {
		header += k + ": " + v + "\n"
	}
	return up.Href, header
}

// GIT-011: the access log records the protocol, and nothing that identifies a repository or a token.
func TestEdgeTelemetry(t *testing.T) {
	marker := "private-" + randomHex(6)
	for _, flag := range []string{"--http3-only", "--http2"} {
		out, err := run(t, "", nil, curl(t), flag, "--cacert", env.caFile, "-sS", "-o", "/dev/null",
			"-H", "Authorization: token "+marker, env.url(env.gitHost)+"/"+marker+"?token="+marker)
		must(t, out, err)
	}
	time.Sleep(500 * time.Millisecond)
	out, err := env.docker(t, "logs", "--since", "10s", env.container("traefik"))
	must(t, out, err)
	for _, want := range []string{`"RequestProtocol":"HTTP/3.0"`, `"RequestProtocol":"HTTP/2.0"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the access log has no %s", want)
		}
	}
	if strings.Contains(out, marker) {
		t.Error("the access log contains a path, query or credential")
	}
	// Forgejo sees the same requests and must not write down what the edge leaves out.
	out, err = env.docker(t, "logs", "--since", "10s", env.container("forgejo"))
	if must(t, out, err); strings.Contains(out, marker) {
		t.Error("Forgejo's log contains a path, query or credential")
	}
}

// GIT-011: a real browser loads a page over HTTP/3.
func TestBrowserUsesHTTP3(t *testing.T) {
	chrome := os.Getenv("CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	if _, err := os.Stat(chrome); err != nil {
		t.Skip("NOT VERIFIED: no Chrome; set CHROME to its path")
	}
	pemBytes, err := os.ReadFile(filepath.Join(filepath.Dir(env.caFile), "edge.crt"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(pemBytes)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	origin := env.gitHost + ":" + env.httpsPort
	// The monitoring's own requests are in the same log.
	paused, err := env.docker(t, "pause", env.container("blackbox"))
	must(t, paused, err)
	env.dockerLater(t, "unpause", env.container("blackbox"))
	time.Sleep(time.Second) // the time below is in whole seconds
	since := env.logTime(t)
	// Chrome resolves *.localhost to ::1 first, and the lab listens on IPv4 only.
	out, err := run(t, "", nil, chrome, "--headless=new", "--disable-gpu", "--no-first-run",
		"--user-data-dir="+t.TempDir(), "--host-resolver-rules=MAP *.localhost 127.0.0.1",
		"--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(pin[:]),
		"--origin-to-force-quic-on="+origin, "--timeout=10000", "--dump-dom", "https://"+origin+"/user/login")
	must(t, out, err)
	if !strings.Contains(out, "<title>Sign in - Giteon") {
		t.Fatalf("the page did not load: %.300s", out)
	}
	logs, err := env.docker(t, "logs", "--since", since, env.container("traefik"))
	must(t, logs, err)
	if h3, all := strings.Count(logs, `"RequestProtocol":"HTTP/3.0"`), strings.Count(logs, `"RequestProtocol"`); h3 == 0 || h3 != all {
		t.Errorf("%d of %d requests used HTTP/3", h3, all)
	}
}
