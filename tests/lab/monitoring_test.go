//go:build lab

package lab

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// prometheus calls the API of a project's Prometheus, which is reachable only from inside.
func prometheus(t *testing.T, project, path string, query url.Values, into any) {
	t.Helper()
	out, err := env.docker(t, "exec", project+"-prometheus-1", "wget", "-qO-", "http://127.0.0.1:9090/api/v1/"+path+"?"+query.Encode())
	must(t, out, err)
	answer := struct{ Data any }{into}
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		t.Fatalf("%v: %.300s", err, out)
	}
}

type sample struct {
	labels map[string]string
	value  float64
}

func query(t *testing.T, project, expr string) []sample {
	t.Helper()
	var data struct {
		Result []struct {
			Metric map[string]string
			Value  [2]any
		}
	}
	prometheus(t, project, "query", url.Values{"query": {expr}}, &data)
	var samples []sample
	for _, r := range data.Result {
		v, err := strconv.ParseFloat(r.Value[1].(string), 64)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, sample{r.Metric, v})
	}
	return samples
}

// GIT-014: every part reports, the rules and the dashboard use data that exists, a healthy lab raises no
// alert, and nothing private is collected.
func TestMonitoring(t *testing.T) {
	started := time.Now().Unix()
	lab := filepath.Dir(filepath.Dir(env.caFile))
	state := filepath.Join(lab, "test-"+randomHex(4))
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	// This backup is deleted again, so afterwards the lab must not claim to have it.
	for _, name := range []string{"last-run", "last-success", "last-copy"} {
		file := filepath.Join(lab, "metrics/backup-"+env.project+"-"+name+".prom")
		before, err := os.ReadFile(file)
		t.Cleanup(func() {
			_ = os.Remove(file)
			if err == nil {
				_ = os.WriteFile(file, before, 0o644)
			}
		})
	}
	for _, args := range [][]string{{"backup.sh", "keys"}, {"backup.sh"}, {"offsite.sh", "push"}} {
		out, err := run(t, env.root, []string{"GITEON_BACKUP_DIR=" + state, offsite(t, t.TempDir())}, filepath.Join(env.root, "infra/scripts", args[0]), args[1:]...)
		must(t, out, err)
	}
	waitUpTo(t, time.Minute, "the backup to show up", func() bool {
		s := query(t, env.project, "giteon_backup_data_as_of_timestamp_seconds")
		return len(s) == 1 && int64(s[0].value) >= started
	})
	waitUpTo(t, time.Minute, "every source to report", func() bool {
		return len(query(t, env.project, "up == 1")) == 8 && len(query(t, env.project, "probe_success == 1")) == 4
	})
	if s := query(t, env.project, `probe_http_version{probe="http3"}`); len(s) != 1 || s[0].value != 3 {
		t.Errorf("the HTTP/3 probe used %+v", s)
	}

	t.Run("rules and dashboard use data that exists", func(t *testing.T) {
		for _, expr := range expressions(t) {
			var tree any
			prometheus(t, env.project, "parse_query", url.Values{"query": {expr}}, &tree)
			for _, s := range selectors(tree) {
				// ALERTS and ALERTS_FOR_STATE exist only while an alert is active; see TestAlertsArrive.
				if !strings.Contains(s, `"ALERTS`) && len(query(t, env.project, s)) == 0 {
					t.Errorf("nothing matches %s in %s", s, expr)
				}
			}
		}
	})

	t.Run("no alert", func(t *testing.T) {
		var got []string
		expected := "Watchdog"
		// Without an address for the heartbeat, its alert is right.
		if heartbeat, err := os.ReadFile(filepath.Join(lab, "monitoring/alerting/heartbeat_url")); err != nil {
			t.Fatal(err)
		} else if strings.Contains(string(heartbeat), "/not-configured") {
			expected += "|HeartbeatFailed"
		}
		// Not a plain lookup, which would show alerts from before a restart for another five minutes.
		for range 9 {
			got = nil
			for _, s := range query(t, env.project, `last_over_time(ALERTS{alertstate="firing", alertname!~"`+expected+`"}[1m])`) {
				got = append(got, s.labels["alertname"])
			}
			if len(got) == 0 {
				return
			}
			time.Sleep(10 * time.Second)
		}
		t.Errorf("active: %v", got)
	})

	t.Run("nothing private is collected", func(t *testing.T) {
		alice := env.newUser(t, "alice")
		repo, _ := env.newRepo(t, alice, "hidden-"+randomHex(4))
		env.api(t, alice, "GET", "/repos/"+repo+"?token="+alice.token, nil, http.StatusOK, nil)
		time.Sleep(20 * time.Second) // one round of collection
		var series []map[string]string
		prometheus(t, env.project, "series", url.Values{"match[]": {`{__name__!=""}`}}, &series)
		all, err := json.Marshal(series)
		if err != nil {
			t.Fatal(err)
		}
		for what, private := range map[string]string{"user": alice.name, "repository": filepath.Base(repo), "token": alice.token} {
			if bytes.Contains(all, []byte(private)) {
				t.Errorf("the metrics name the %s", what)
			}
		}
		if !bytes.Contains(all, []byte("forgejo@file")) { // control
			t.Errorf("the search does not cover the edge's metrics (%d series)", len(series))
		}
	})

	t.Run("the dashboard asks for a password", func(t *testing.T) {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "secrets/grafana_admin_password"))
		if err != nil {
			t.Fatal(err)
		}
		get := func(password string) (int, string) {
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://127.0.0.1:"+env.grafanaPort+"/api/dashboards/uid/giteon-overview", nil)
			if err != nil {
				t.Fatal(err)
			}
			if password != "" {
				req.SetBasicAuth("admin", password)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			return res.StatusCode, string(body)
		}
		for what, password := range map[string]string{"nobody": "", "the default password": "admin"} {
			if status, body := get(password); status != http.StatusUnauthorized {
				t.Errorf("%s got %d: %.200s", what, status, body)
			}
		}
		if status, body := get(string(b)); status != http.StatusOK || !strings.Contains(body, "Active alerts") {
			t.Errorf("control: the right password got %d: %.200s", status, body)
		}
	})
}

// expressions returns every query in the alert rules and the dashboard.
func expressions(t *testing.T) []string {
	t.Helper()
	var rules struct {
		Groups []struct{ Rules []struct{ Expr string } }
	}
	var dashboard struct {
		Panels []struct{ Targets []struct{ Expr string } }
	}
	config := filepath.Join(env.root, "infra/config")
	b, err := os.ReadFile(filepath.Join(config, "prometheus/alerts.yml"))
	if err == nil {
		err = yaml.Unmarshal(b, &rules)
	}
	if err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(filepath.Join(config, "grafana/dashboards/overview.json"))
	if err == nil {
		err = json.Unmarshal(b, &dashboard)
	}
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, g := range rules.Groups {
		for _, r := range g.Rules {
			all = append(all, r.Expr)
		}
	}
	for _, p := range dashboard.Panels {
		for _, q := range p.Targets {
			all = append(all, strings.ReplaceAll(q.Expr, "$__rate_interval", "1m"))
		}
	}
	if len(rules.Groups) == 0 || len(dashboard.Panels) == 0 || slices.Contains(all, "") {
		t.Fatalf("could not read the queries: %q", all)
	}
	return all
}

// selectors finds the series that a parsed query reads. The status code is left out, because a healthy lab
// has no failed requests.
func selectors(tree any) []string {
	var found []string
	switch node := tree.(type) {
	case []any:
		for _, n := range node {
			found = append(found, selectors(n)...)
		}
	case map[string]any:
		if kind := node["type"]; kind == "vectorSelector" || kind == "matrixSelector" {
			var parts []string
			for _, m := range node["matchers"].([]any) {
				if m := m.(map[string]any); m["name"] != "code" {
					parts = append(parts, fmt.Sprintf("%s%s%q", m["name"], m["type"], m["value"]))
				}
			}
			return []string{"{" + strings.Join(parts, ",") + "}"}
		}
		for _, n := range node {
			found = append(found, selectors(n)...)
		}
	}
	return found
}

// GIT-014: a failing service, a full disk, a certificate that runs out and a late backup each reach the owner.
// This runs in a project of its own, with the real rules and their real delays, so it takes minutes.
func TestAlertsArrive(t *testing.T) {
	project := "giteon-lab-alerts-" + randomHex(3)
	state := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
	sink := filepath.Join(state, "sink")
	vars := []string{
		"GITEON_PROJECT=" + project, "GITEON_STATE_DIR=" + state, "SINK_BINARY=" + sink,
		"GITEON_COMPOSE_OVERRIDE=" + filepath.Join(env.root, "tests/lab/alerts.compose.yaml"),
		"EDGE_SUBNET=172.30.12.0/24", "EDGE_DYNAMIC_RANGE=172.30.12.128/25", "EDGE_PROXY_IP=172.30.12.2",
	}
	lab := func(args ...string) {
		t.Helper()
		out, err := run(t, env.root, vars, filepath.Join(env.root, "infra/scripts/lab.sh"), args...)
		must(t, out, err)
	}
	t.Cleanup(func() {
		cmd := exec.Command(filepath.Join(env.root, "infra/scripts/lab.sh"), "compose", "down", "--volumes")
		cmd.Env = append(os.Environ(), vars...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("cleanup: %v: %s", err, out)
		}
		_ = os.RemoveAll(state)
	})
	lab("init")

	// 1. The certificate runs out in ten days.
	writeCertificate(t, filepath.Join(state, "tls"), 10*24*time.Hour)
	// 2. The last backup succeeded 30 hours ago.
	write(t, filepath.Join(state, "metrics/backup.prom"), fmt.Sprintf("giteon_backup_data_as_of_timestamp_seconds{project=%q} %d\n"+
		"giteon_backup_last_run_success{project=%[1]q} 1\n", project, time.Now().Add(-30*time.Hour).Unix()))
	// The addresses contain a token, as real ones do.
	token := randomHex(16)
	for name, path := range map[string]string{"webhook_url": "/alerts/", "heartbeat_url": "/heartbeat/"} {
		write(t, filepath.Join(state, "monitoring/alerting", name), "http://sink:9000"+path+token+"\n")
	}
	key := randomHex(16)
	write(t, filepath.Join(state, "monitoring/alerting/key"), key+"\n")
	arch, err := env.docker(t, "version", "--format", "{{.Server.Arch}}")
	must(t, arch, err)
	out, err := run(t, env.root, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=" + strings.TrimSpace(arch)}, "go", "build", "-o", sink, "./tests/lab/sink")
	must(t, out, err)

	// 3. The edge has nothing behind it, so every request fails.
	lab("compose", "up", "--detach", "--no-deps", "--wait", "traefik", "prometheus", "alertmanager", "blackbox", "node-exporter", "sink")
	// 4. The disk is 90% full.
	out, err = env.docker(t, "exec", project+"-node-exporter-1", "dd", "if=/dev/zero", "of=/full/data", "bs=1M", "count=9")
	must(t, out, err)

	received := func() map[string]map[string]bool {
		t.Helper()
		out, err := env.docker(t, "logs", project+"-sink-1")
		must(t, out, err)
		got := map[string]map[string]bool{"/alerts/" + token: {}, "/heartbeat/" + token: {}}
		for s := bufio.NewScanner(strings.NewReader(out)); s.Scan(); {
			var call struct {
				Path, Authorization string
				Body                struct {
					Alerts []struct {
						Status string
						Labels map[string]string
					}
				}
			}
			if err := json.Unmarshal(s.Bytes(), &call); err != nil || got[call.Path] == nil {
				t.Fatalf("unexpected call (%v): %s", err, s.Text())
			}
			if call.Authorization != "Bearer "+key {
				t.Fatalf("a call without the key: %s", s.Text())
			}
			for _, a := range call.Body.Alerts {
				name := a.Labels["alertname"]
				for _, l := range []string{"probe", "service", "device"} {
					if v := a.Labels[l]; v != "" {
						name += " " + v
					}
				}
				got[call.Path][name+" "+a.Status] = true
			}
		}
		return got
	}
	want := []string{
		"BackupLate firing",
		"CertificateExpiring forge firing", "CertificateExpiring giteond firing", "CertificateExpiring http3 firing",
		"DiskAlmostFull tmpfs firing",
		"ErrorRateHigh forgejo@file firing", "ErrorRateHigh giteond@file firing",
		"ServiceDown forge firing", "ServiceDown git-ssh firing", "ServiceDown giteond firing",
	}
	waitUpTo(t, 10*time.Minute, "the alerts", func() bool {
		got := received()["/alerts/"+token]
		return !slices.ContainsFunc(want, func(name string) bool { return !got[name] })
	})
	// These two are active as well, but the owner hears only about their causes. Wait until they would have arrived.
	waitUpTo(t, 5*time.Minute, "the alerts that say nothing new", func() bool {
		return len(query(t, project, `ALERTS{alertname=~"DiskFilling|Http3Down", alertstate="firing"}`)) == 2
	})
	time.Sleep(45 * time.Second)

	// The dashboard shows them all, also those two.
	for _, expr := range expressions(t) {
		if strings.Contains(expr, "ALERTS_FOR_STATE") {
			if rows := query(t, project, expr); len(rows) != len(want)+2 {
				t.Errorf("the dashboard lists %d alerts, want %d: %+v", len(rows), len(want)+2, rows)
			}
		}
	}

	got := received()
	if names := slices.Sorted(maps.Keys(got["/alerts/"+token])); !slices.Equal(names, want) {
		t.Errorf("the owner got\n%s\nwant\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}
	if names := slices.Sorted(maps.Keys(got["/heartbeat/"+token])); !slices.Equal(names, []string{"Watchdog firing"}) {
		t.Errorf("the heartbeat got %v", names)
	}
	out, err = env.docker(t, "logs", project+"-alertmanager-1")
	if must(t, out, err); strings.Contains(out, token) || strings.Contains(out, key) {
		t.Error("Alertmanager's log contains the receiver's address or key")
	}

	// An address that no longer works is noticed too: the heartbeat stops. The alert is the runbook's test alert.
	watchdog := func() int {
		return len(query(t, project, `last_over_time(ALERTS{alertname="Watchdog", alertstate="firing"}[30s])`))
	}
	if watchdog() != 1 {
		t.Fatal("control: the watchdog is not active although every alert was delivered")
	}
	write(t, filepath.Join(state, "monitoring/alerting/webhook_url"), "http://sink:9000/gone\n")
	lab("alert")
	waitUpTo(t, 3*time.Minute, "the heartbeat to stop", func() bool { return watchdog() == 0 })
}

func write(t *testing.T, file, content string) {
	t.Helper()
	_ = os.Remove(file) // the scripts make some files read-only
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeCertificate replaces a project's edge certificate with one that is its own authority.
func writeCertificate(t *testing.T, dir string, valid time.Duration) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{env.giteonHost, env.gitHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(valid)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	write(t, filepath.Join(dir, "edge.crt"), cert)
	write(t, filepath.Join(dir, "ca.crt"), cert)
	write(t, filepath.Join(dir, "edge.key"), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})))
}
