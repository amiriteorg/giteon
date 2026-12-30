// Command giteon-probe checks an instance from the outside, the way a client reaches it. Run it on another
// machine: the monitoring next to the instance can't tell that the whole host is unreachable.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/quic-go/quic-go/http3"
)

const usage = `usage: giteon-probe [flags] <https URL>...

Fetches every URL over HTTP/2 and over HTTP/3. Each has to answer 200 with a certificate that is valid
for long enough. Prints a line per check and exits with 1 if one fails.

`

func main() {
	p := prober{}
	flags := flag.NewFlagSet("giteon-probe", flag.ExitOnError)
	flags.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flags.PrintDefaults()
	}
	ca := flags.String("ca", "", "file with the authority to trust instead of the system's")
	ssh := flags.String("ssh", "", "also check that an SSH server answers at this host:port")
	flags.DurationVar(&p.timeout, "timeout", 10*time.Second, "time limit for each check")
	flags.DurationVar(&p.certValid, "cert-valid", 14*24*time.Hour, "how long the certificate must still be valid")
	_ = flags.Parse(os.Args[1:])
	if flags.NArg() == 0 {
		flags.Usage()
		os.Exit(2)
	}
	if *ca != "" {
		pem, err := os.ReadFile(*ca)
		if err == nil && !p.trust(pem) {
			err = errors.New("no certificate in " + *ca)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "giteon-probe:", err)
			os.Exit(2)
		}
	}
	if !p.run(os.Stdout, flags.Args(), *ssh) {
		os.Exit(1)
	}
}

type prober struct {
	timeout, certValid time.Duration
	roots              *x509.CertPool // nil means the system's
}

func (p *prober) trust(pem []byte) bool {
	p.roots = x509.NewCertPool()
	return p.roots.AppendCertsFromPEM(pem)
}

// run makes every check, also after one has failed, and reports whether all passed.
func (p *prober) run(out io.Writer, urls []string, ssh string) bool {
	passed := true
	check := func(name string, f func(context.Context) error) {
		ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
		defer cancel()
		start := time.Now()
		if err := f(ctx); err != nil {
			passed = false
			fmt.Fprintf(out, "FAIL %s: %v\n", name, err)
			return
		}
		fmt.Fprintf(out, "ok   %s (%d ms)\n", name, time.Since(start).Milliseconds())
	}
	for _, url := range urls {
		check("HTTP/2 "+url, func(ctx context.Context) error {
			t := &http.Transport{TLSClientConfig: p.tls(), ForceAttemptHTTP2: true}
			defer t.CloseIdleConnections()
			return p.fetch(ctx, t, url, 2)
		})
		check("HTTP/3 "+url, func(ctx context.Context) error {
			t := &http3.Transport{TLSClientConfig: p.tls()}
			defer t.Close()
			return p.fetch(ctx, t, url, 3)
		})
	}
	if ssh != "" {
		check("SSH "+ssh, func(ctx context.Context) error { return greet(ctx, ssh) })
	}
	return passed
}

func (p *prober) tls() *tls.Config {
	return &tls.Config{RootCAs: p.roots, MinVersion: tls.VersionTLS12}
}

func (p *prober) fetch(ctx context.Context, t http.RoundTripper, url string, version int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	// Without a client, so a redirect counts as a wrong answer.
	res, err := t.RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20)); err != nil {
		return err
	}
	if res.ProtoMajor != version {
		return fmt.Errorf("the server answered over %s", res.Proto)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	if left := time.Until(res.TLS.PeerCertificates[0].NotAfter); left < p.certValid {
		return fmt.Errorf("the certificate expires in %.1f days", left.Hours()/24)
	}
	return nil
}

// greet reads the line that an SSH server sends first.
func greet(ctx context.Context, address string) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 255)).ReadString('\n')
	if err != nil {
		return fmt.Errorf("no greeting: %w", err)
	}
	if !strings.HasPrefix(line, "SSH-2.0-") {
		return fmt.Errorf("the greeting is %q", line)
	}
	return nil
}
