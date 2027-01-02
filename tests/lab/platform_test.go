//go:build lab

package lab

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func itoa(n int) string { return strconv.Itoa(n) }

// GIT-010, GIT-014: only the edge, Git SSH and Grafana are published, on loopback. The database and the rest
// of the monitoring are not published at all.
func TestPublishedPorts(t *testing.T) {
	want := map[string]map[string]bool{
		"postgres": {}, "giteond": {}, "prometheus": {}, "alertmanager": {}, "blackbox": {}, "node-exporter": {},
		"grafana": {"3000/tcp=127.0.0.1:" + env.grafanaPort: true},
		"forgejo": {"2222/tcp=127.0.0.1:" + env.sshPort: true},
		"traefik": {"8080/tcp=127.0.0.1:" + env.httpPort: true, "8443/tcp=127.0.0.1:" + env.httpsPort: true, "8443/udp=127.0.0.1:" + env.httpsPort: true},
	}
	for service, allowed := range want {
		out, err := env.docker(t, "inspect", "--format", "{{json .NetworkSettings.Ports}}", env.container(service))
		must(t, out, err)
		var ports map[string][]struct{ HostIp, HostPort string }
		if err := json.Unmarshal([]byte(out), &ports); err != nil {
			t.Fatal(err)
		}
		found := 0
		for port, bindings := range ports {
			for _, b := range bindings {
				found++
				if key := port + "=" + b.HostIp + ":" + b.HostPort; !allowed[key] {
					t.Errorf("%s publishes %s", service, key)
				}
			}
		}
		if found != len(allowed) {
			t.Errorf("%s publishes %d ports, want %d", service, found, len(allowed))
		}
	}
}

// GIT-011: the server's firewall in front of the containers, closed and open. An open one refuses everything but
// the public ports, and what is too much from one address. The rules never touch the VM's own network.
func TestContainerFirewall(t *testing.T) {
	profile, ok := strings.CutPrefix(env.dockerContext, "colima-")
	if !ok {
		t.Skip("NOT VERIFIED: the firewall needs the Colima lab VM")
	}
	dir := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	private := []string{"private:tcp:100.64.0.1:443", "private:tcp:100.64.0.1:3000"}
	public := []string{"one:tcp:203.0.113.1:80", "one:tcp:203.0.113.1:443", "one:tcp:203.0.113.1:2222", "one:udp:203.0.113.1:443"}
	others := []string{"one:udp:203.0.113.1:80", "one:tcp:203.0.113.1:3000", "one:tcp:172.30.99.2:8443"}
	const limits = `limit one address gets 200, the same over HTTP/3 answers, another address answers, afterwards answers
quic one address begins about 100, goes on with 300, another begins about 100, over TCP the first answers
`
	check := func(rules string, answers, refused []string, more string) {
		t.Helper()
		want := strings.Join(answers, " answers\n") + " answers\n"
		if refused != nil {
			want += strings.Join(refused, " refused\n") + " refused\n"
		}
		want += more
		args := []string{"ssh", "--profile", profile, "--", "sudo", "python3", filepath.Join(env.root, "tests/lab/firewall.py"), rules}
		for line := range strings.Lines(want) {
			args = append(args, strings.Fields(line)[0])
		}
		out, err := run(t, dir, nil, "colima", args...)
		if must(t, out, err); out != want {
			t.Errorf("%s, got\n%swant\n%s", filepath.Base(rules), out, want)
		}
	}
	// Control: without any rules, everything answers.
	none := filepath.Join(dir, "none.nft")
	write(t, none, "")
	check(none, slices.Concat(private, public, others), nil, "")
	for _, open := range []string{"false", "true"} {
		rules := filepath.Join(dir, open+".nft")
		out, err := run(t, dir, nil, "ansible", "localhost", "--connection", "local", "--module-name", "template",
			"--args", "src="+filepath.Join(env.root, "infra/ansible/templates/containers.nft.j2")+" dest="+rules,
			"--extra-vars", `{"is_open": `+open+`, "giteon_private_interface": "private0", "giteon_public_address": "203.0.113.1", "git_ssh_port": 2222}`)
		must(t, out, err)
		if open == "true" {
			check(rules, slices.Concat(private, public), others, limits)
		} else {
			check(rules, private, slices.Concat(public, others), "")
		}
	}
}

// GIT-010: secrets stay in their files. They are not in the containers' settings, nor in the data
// volume, nor in the logs.
func TestSecretsStayInFiles(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "secrets", "*"))
	if err != nil || len(files) < 11 {
		t.Fatalf("found %d secret files (%v)", len(files), err)
	}
	places := map[string]string{}
	for _, service := range []string{"postgres", "forgejo", "giteond", "traefik", "grafana", "prometheus", "alertmanager"} {
		out, err := env.docker(t, "inspect", env.container(service))
		places["docker inspect "+service] = must(t, out, err)
		out, err = env.docker(t, "logs", env.container(service))
		places["logs of "+service] = must(t, out, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		secret := strings.TrimSpace(string(b))
		if _, only, ok := strings.Cut(secret, ":"); ok { // the client's id is public, and in the database
			secret = only
			f = filepath.Join(t.TempDir(), filepath.Base(f))
			if err := os.WriteFile(f, []byte(secret), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for place, text := range places {
			if strings.Contains(text, secret) {
				t.Errorf("%s shows up in %s", filepath.Base(f), place)
			}
		}
		if got := inDataVolume(t, f); got != "absent" {
			t.Errorf("%s in the data volume: %s", filepath.Base(f), got)
		}
	}

	// Control: the same search finds something that is there.
	key, err := env.docker(t, "exec", env.container("forgejo"), "cat", "/var/lib/gitea/ssh/gitea.rsa.pub")
	known := filepath.Join(t.TempDir(), "known")
	if err := os.WriteFile(known, []byte(strings.Fields(must(t, key, err))[1]), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := inDataVolume(t, known); got != "present" {
		t.Errorf("control: the search for a stored key says: %s", got)
	}
}

// inDataVolume searches Forgejo's volume for the content of a file. grep reads it from standard input,
// so a secret is never in an argument list. Only exit code 1 without any output means "absent".
func inDataVolume(t *testing.T, file string) string {
	t.Helper()
	out, err := run(t, "", nil, "sh", "-c", "docker --context "+env.dockerContext+" exec -i "+env.container("forgejo")+
		" grep -rqF -f - /var/lib/gitea < "+file)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "present"
	case errors.As(err, &exit) && exit.ExitCode() == 1 && out == "":
		return "absent"
	default:
		return "search failed: " + err.Error() + " " + out
	}
}

// GIT-010: a variable meant for another Compose project can't redirect the lab's commands to it.
func TestProjectNameIsFixed(t *testing.T) {
	out, err := run(t, env.root, []string{"COMPOSE_PROJECT_NAME=someone-elses"}, filepath.Join(env.root, "infra/scripts/lab.sh"), "compose", "config")
	if must(t, out, err); !strings.HasPrefix(out, "name: "+env.project+"\n") {
		t.Errorf("the scripts act on %q", strings.SplitN(out, "\n", 2)[0])
	}
}

// GIT-011: the edge certificate can be replaced, and the key of the authority that signed it is gone.
func TestCertificateRenewal(t *testing.T) {
	state := t.TempDir()
	tls := filepath.Join(state, "tls")
	fingerprint := func(host string) string {
		out, err := run(t, env.root, []string{"GITEON_STATE_DIR=" + state, "GIT_HOST=" + host}, filepath.Join(env.root, "infra/scripts/lab.sh"), "init")
		must(t, out, err)
		out, err = run(t, tls, nil, "openssl", "verify", "-CAfile", "ca.crt", "-verify_hostname", host, "edge.crt")
		must(t, out, err)
		entries, err := os.ReadDir(tls)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := strings.Join(names, " "); got != "ca.crt edge.crt edge.key" {
			t.Errorf("the folder holds %s", got)
		}
		out, err = run(t, tls, nil, "openssl", "x509", "-in", "edge.crt", "-noout", "-fingerprint", "-sha256")
		return must(t, out, err)
	}
	first := fingerprint("git.first.localhost")
	if fingerprint("git.first.localhost") != first {
		t.Error("a valid certificate was replaced")
	}
	second := fingerprint("git.second.localhost")
	if second == first {
		t.Error("the certificate was not replaced for a new name")
	}

	// One from elsewhere is left alone, even with only ten days left.
	writeCertificate(t, tls, 10*24*time.Hour)
	foreign, err := os.ReadFile(filepath.Join(tls, "edge.crt"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := run(t, env.root, []string{"GITEON_STATE_DIR=" + state}, filepath.Join(env.root, "infra/scripts/lab.sh"), "init")
	if must(t, out, err); !strings.Contains(out, "was not made here") {
		t.Errorf("no word about the certificate from elsewhere: %s", out)
	}
	if now, err := os.ReadFile(filepath.Join(tls, "edge.crt")); err != nil || !bytes.Equal(now, foreign) {
		t.Errorf("a certificate from elsewhere was replaced (%v)", err)
	}
	// A damaged one is of no use to anybody.
	write(t, filepath.Join(tls, "edge.crt"), "damaged")
	fingerprint("git.second.localhost")
}

// GIT-011: with a public authority, here Pebble in its place, the edge gets its certificates by itself. When it
// starts, it renews one that is about to end, and keeps one that isn't. Closed again, it goes back to its own.
func TestPublicCertificate(t *testing.T) {
	project := "giteon-lab-acme-" + randomHex(3)
	state := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
	const port = "18444"
	vars := []string{
		"GITEON_PROJECT=" + project, "GITEON_STATE_DIR=" + state, "GITEON_MONITORING=off",
		"GITEON_COMPOSE_OVERRIDE=" + filepath.Join(env.root, "tests/lab/acme.compose.yaml"),
		"HTTP_PORT=18081", "HTTPS_PORT=" + port,
		"EDGE_SUBNET=172.30.13.0/24", "EDGE_DYNAMIC_RANGE=172.30.13.128/25", "EDGE_PROXY_IP=172.30.13.2",
		"ACME_SERVER=https://pebble:14000/dir",
	}
	resolver := "public"
	lab := func(profile string, args ...string) {
		t.Helper()
		out, err := run(t, env.root, append(vars, "ACME_PROFILE="+profile, "EDGE_CERT_RESOLVER="+resolver), filepath.Join(env.root, "infra/scripts/lab.sh"), args...)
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
	traefik := func(args ...string) string {
		t.Helper()
		out, err := env.docker(t, append([]string{"exec", project + "-traefik-1"}, args...)...)
		return must(t, out, err)
	}
	// start makes the edge anew, as an update does.
	start := func(profile string) {
		t.Helper()
		lab(profile, "compose", "up", "--detach", "--no-deps", "--wait", "--force-recreate", "traefik")
	}
	lab("", "init")
	lab("", "compose", "up", "--detach", "--no-deps", "pebble", "dns", "edge-volume")
	start("shortlived")

	// Pebble makes a new root at every start. Nothing else is trusted here, so the lab's own certificate would fail.
	root := filepath.Join(state, "root.pem")
	write(t, root, traefik("wget", "-q", "--no-check-certificate", "-O-", "https://pebble:15000/roots/0"))
	pem, err := os.ReadFile(root)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("no root certificate (%v): %s", err, pem)
	}
	served := func(host string) (*x509.Certificate, error) {
		conn, err := tls.Dial("tcp", "127.0.0.1:"+port, &tls.Config{ServerName: host, RootCAs: roots})
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0], nil
	}
	hosts := []string{env.giteonHost, env.gitHost}
	// wait returns the certificates once each has the right lifetime left.
	wait := func(what string, atLeast, atMost time.Duration) (serials []string) {
		t.Helper()
		waitUpTo(t, 90*time.Second, what, func() bool {
			serials = nil
			for _, host := range hosts {
				if c, err := served(host); err == nil {
					if left := time.Until(c.NotAfter); left > atLeast && left < atMost {
						serials = append(serials, c.SerialNumber.String())
					}
				}
			}
			return len(serials) == len(hosts)
		})
		return serials
	}
	const day = 24 * time.Hour
	wait("the first certificates", 5*day, 7*day)

	for _, host := range hosts {
		// There is nothing behind the edge here, so its answer is an error, but over a trusted connection.
		out, err := run(t, "", nil, curl(t), "--http3-only", "--cacert", root, "-sS", "--max-time", "15", "-o", "/dev/null",
			"-w", "%{http_version} %{http_code}", "https://"+host+":"+port+"/")
		if must(t, out, err) != "3 502" {
			t.Errorf("HTTP/3 to %s gave %q", host, out)
		}
	}
	if _, err := served("other.localhost"); err == nil || !strings.Contains(err.Error(), "unrecognized name") {
		t.Errorf("a name that isn't ours: %v", err)
	}
	if got := strings.TrimSpace(traefik("stat", "-c", "%a %u", "/certificates/public.json")); got != "600 65532" {
		t.Errorf("the file with the private keys has mode and owner %s", got)
	}

	// Six days are fewer than the thirty that Traefik wants, so they are replaced without being asked.
	start("default")
	renewed := wait("the renewal", 80*day, 91*day)
	// The new ones have enough, so they stay, also in a new container.
	start("default")
	time.Sleep(10 * time.Second)
	if now := wait("the same certificates", 80*day, 91*day); !slices.Equal(now, renewed) {
		t.Errorf("certificates with 90 days left were replaced: %v, then %v", renewed, now)
	}

	// Closed again: only the lab's own certificate, for both names.
	public := roots
	resolver, roots = "", x509.NewCertPool()
	own, err := os.ReadFile(filepath.Join(state, "tls/ca.crt"))
	if err != nil || !roots.AppendCertsFromPEM(own) {
		t.Fatalf("no lab CA: %v", err)
	}
	start("default")
	wait("the lab's own certificate", 50*day, 61*day)
	// And open once more, with the certificates from before.
	resolver, roots = "public", public
	start("default")
	if now := wait("the public certificates", 80*day, 91*day); !slices.Equal(now, renewed) {
		t.Errorf("the public certificates were replaced: %v, then %v", renewed, now)
	}
}

// GIT-044: a program in Go has to know how much memory there is. Otherwise, Linux ends it when many want something at once.
// What Giteon lets people open at once needs 512 MB.
func TestProgramsKnowTheirMemory(t *testing.T) {
	for service, least := range map[string]int{"forgejo": 0, "giteond": 512 << 20} {
		out, err := env.docker(t, "inspect", "--format", "{{.HostConfig.Memory}}{{range .Config.Env}} {{.}}{{end}}", env.container(service))
		must(t, out, err)
		var memory, known int
		for i, part := range strings.Fields(out) {
			if i == 0 {
				memory, _ = strconv.Atoi(part)
			} else if limit, ok := strings.CutPrefix(part, "GOMEMLIMIT="); ok {
				number, unit := strings.CutSuffix(limit, "MiB")
				if known, err = strconv.Atoi(strings.TrimSuffix(number, "GiB")); err != nil {
					t.Fatalf("%s has the limit %q", service, limit)
				} else if known <<= 20; !unit {
					known <<= 10
				}
			}
		}
		if memory < max(least, 1) || known <= 0 || known >= memory {
			t.Errorf("%s has %d MB, want %d at least, and believes that it has %d", service, memory>>20, least>>20, known>>20)
		}
	}
}

// GIT-010: each application role is unprivileged and can open only its own database.
func TestDatabaseIsolation(t *testing.T) {
	psql := func(user, db, query string) (string, error) {
		script := `PGPASSWORD=$(cat /run/secrets/` + user + `_db_password) psql -h 127.0.0.1 -U ` + user + ` -d ` + db + ` -tAc "` + query + `"`
		return env.docker(t, "exec", env.container("postgres"), "sh", "-c", script)
	}
	for user, foreign := range map[string]string{"forgejo": "giteon", "giteon": "forgejo"} {
		out, err := psql(user, user, "select rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls from pg_roles where rolname = current_user")
		if got := strings.TrimSpace(must(t, out, err)); got != "f" {
			t.Errorf("%s has elevated rights: %q", user, got)
		}
		for _, db := range []string{foreign, "postgres", "template1"} {
			if out, err := psql(user, db, "select 1"); err == nil || !strings.Contains(out, "permission denied for database") {
				t.Errorf("%s opened database %s: %v %s", user, db, err, out)
			}
		}
	}
	out, err := env.docker(t, "exec", env.container("postgres"), "sh", "-c", "PGPASSWORD=wrong psql -h 127.0.0.1 -U giteon -d giteon -tAc 'select 1'")
	if err == nil || !strings.Contains(out, "password authentication failed") {
		t.Errorf("a wrong password was not refused: %v %s", err, out)
	}
}

// GIT-010: data outlives the containers.
func TestDataSurvivesRecreation(t *testing.T) {
	alice := env.newUser(t, "alice")
	repo, dir := env.newRepo(t, alice, "durable")
	env.api(t, alice, "POST", "/repos/"+repo+"/issues", map[string]any{"title": "still here"}, http.StatusCreated, nil)
	head := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))

	script := filepath.Join(env.root, "infra/scripts/lab.sh")
	for _, step := range []string{"down", "up"} {
		out, err := run(t, env.root, nil, script, step)
		must(t, out, err)
	}

	if refs := env.mustGit(t, alice, "", "ls-remote", env.httpsRemote(repo), "refs/heads/main"); !strings.HasPrefix(refs, head) {
		t.Errorf("main = %q, want %s", refs, head)
	}
	var issues []struct{ Title string }
	env.api(t, alice, "GET", "/repos/"+repo+"/issues", nil, http.StatusOK, &issues)
	if len(issues) != 1 || issues[0].Title != "still here" {
		t.Errorf("issues = %+v", issues)
	}
}

// GIT-022: the forge looks like Giteon, and people find their way between the two.
func TestLook(t *testing.T) {
	forge, giteon := env.url(env.gitHost), env.url(env.giteonHost)
	get := func(c *http.Client, address string) (int, string, string) {
		t.Helper()
		return (&browser{Client: c}).visit(t, "GET", address, nil)
	}
	nobody := env.client()
	if status, to, _ := get(nobody, forge+"/"); status != http.StatusSeeOther || to != giteon+"/" {
		t.Errorf("the forge sends somebody who isn't signed in to %q (%d), not to Giteon", to, status)
	}
	if _, _, page := get(nobody, giteon+"/"); !strings.Contains(page, "Git hosting for people and agents") || !strings.Contains(page, `href="/auth/login"`) {
		t.Errorf("Giteon's front page: %.500s", page)
	} else if style := regexp.MustCompile(`/static/[0-9a-f]+/style\.css`).FindString(page); style == "" {
		t.Error("Giteon's front page has no style")
	} else if res, err := nobody.Get(giteon + style); err != nil || res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("Giteon's style: %v %v", res, err)
	} else {
		res.Body.Close()
	}

	// What the forge serves is what is in the repository, for everybody.
	_, _, login := get(nobody, forge+"/user/login")
	if !strings.Contains(login, "/assets/css/theme-forgejo-auto.css") {
		t.Error("the sign-in page has another theme")
	}
	served := 0
	for from, to := range map[string]string{"infra/config/forgejo/public/assets/css": "css", "infra/config/forgejo/public/assets/img": "img", "assets/fonts": "fonts"} {
		list, err := os.ReadDir(filepath.Join(env.root, from))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range list {
			want, err := os.ReadFile(filepath.Join(env.root, from, file.Name()))
			if err != nil {
				t.Fatal(err)
			}
			address := "/assets/" + to + "/" + file.Name()
			if status, _, got := get(nobody, forge+address); status != http.StatusOK || got != string(want) {
				t.Errorf("%s = %d with %d bytes, want %d", address, status, len(got), len(want))
			}
			served++
		}
	}
	if served < 9 {
		t.Errorf("only %d files", served)
	}
	// Giteon's pages lead here, and must not lead back.
	if status, _, _ := get(nobody, forge+"/user/login"); status != http.StatusOK {
		t.Errorf("the sign-in page = %d", status)
	}
	// The theme builds on these two, which come with the forge.
	for _, name := range []string{"light", "dark"} {
		if status, _, css := get(nobody, forge+"/assets/css/theme-forgejo-"+name+".css"); status != http.StatusOK || !strings.Contains(css, "--color-primary:") {
			t.Errorf("Forgejo's own %s theme = %d", name, status)
		}
	}

	alice := env.newUser(t, "alice")
	c := env.webClient(t, alice)
	if status, to, _ := get(c, forge+"/user/login"); status != http.StatusSeeOther || to != "/" {
		t.Errorf("the sign-in page for somebody who is signed in = %d to %q", status, to)
	}
	if status, _, page := get(c, forge+"/"); status != http.StatusOK || !strings.Contains(page, `href="`+giteon+`/agents"`) || !strings.Contains(page, "theme-forgejo-auto.css") {
		t.Errorf("after signing in, the forge's first page = %d %.500s", status, page)
	}
}

// Giteon's page about a repository shows the work that is open there, and the forge's page leads to it.
func TestRepositoryPage(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	repo, dir := env.newRepo(t, alice, "tides")
	env.mustGit(t, alice, dir, "checkout", "-q", "-b", "topic")
	env.commit(t, alice, dir, "neap.txt", "seven days\n")
	env.commit(t, alice, dir, "spring.txt", "seven more\n")
	env.mustGit(t, alice, dir, "checkout", "-q", "-b", "side/quest", "main")
	env.commit(t, alice, dir, "moon.txt", "full\n")
	env.mustGit(t, alice, dir, "checkout", "-q", "-b", "merged", "main")
	env.commit(t, alice, dir, "sun.txt", "bright\n")
	env.mustGit(t, alice, dir, "checkout", "-q", "-b", "squashed", "main")
	env.commit(t, alice, dir, "stars.txt", "many\n")
	env.commit(t, alice, dir, "stars.txt", "very many\n")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "topic", "side/quest", "merged", "squashed")
	for branch, title := range map[string]string{"merged": "Look at the sun", "squashed": "Count the stars", "topic": "Neap & spring tides"} {
		var pull struct {
			Number int
			Head   struct{ SHA string }
		}
		waitFor(t, "a pull request for "+branch, func() bool { // the forge has to notice the branch first
			status, body := env.do(t, alice, "POST", "/api/v1/repos/"+repo+"/pulls", map[string]any{"head": branch, "base": "main", "title": title})
			return status == http.StatusCreated && json.Unmarshal(body, &pull) == nil
		})
		how := map[string]string{"merged": "merge", "squashed": "squash"}[branch]
		if how == "" {
			continue
		}
		waitFor(t, "the merge", func() bool {
			status, _ := env.do(t, alice, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls/%d/merge", repo, pull.Number), map[string]any{"Do": how, "head_commit_id": pull.Head.SHA})
			return status == http.StatusOK
		})
	}
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	path := fmt.Sprintf("/repositories/%d", made.ID)

	a, b := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob)
	words := func(page string) string {
		return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(page, " "))), " ")
	}
	page := a.giteon(t, path, http.StatusOK)
	_, work, _ := strings.Cut(page, `<ul class="rows work">`)
	work, _, _ = strings.Cut(work, "</ul>")
	for _, part := range []string{"Neap & spring tides topic , by " + alice.name + " 2 commits +2 −0 3 commits behind main Review #", "add moon.txt side/quest , last commit by “", "” 1 commit 3 commits behind main Compare"} {
		if !strings.Contains(words(work), part) {
			t.Errorf("the open work lacks %q: %s", part, words(work))
		}
	}
	if n := strings.Count(work, "<li"); n != 2 {
		t.Errorf("%d rows of open work, want 2: %s", n, words(work))
	}
	if text := words(page); !strings.Contains(text, "Look at the sun "+alice.name) || !strings.Contains(text, "Count the stars (#") || !strings.Contains(text, "git clone "+env.httpsRemote(repo)) {
		t.Errorf("the page lacks the last merge, or the address: %s", text)
	}
	// These links lead to the forge. The one for comparing leads to where Alice can open a pull request.
	for _, link := range regexp.MustCompile(`href="(`+regexp.QuoteMeta(env.url(env.gitHost))+`/[^"]*)"`).FindAllStringSubmatch(page, -1) {
		if status, _, body := a.visit(t, "GET", html.UnescapeString(link[1]), nil); status != http.StatusOK || strings.Contains(link[1], "/compare/") && !strings.Contains(body, "moon.txt") {
			t.Errorf("%s = %d", link[1], status)
		}
	}

	if body := b.giteon(t, path, http.StatusNotFound); strings.Contains(body, "tides") {
		t.Errorf("Bob may not see the repository: %s", body)
	}
	env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+bob.name, map[string]any{"permission": "read"}, http.StatusNoContent, nil)
	b.giteon(t, path, http.StatusOK)
	// Alice can decide about the pull request. Bob may only read.
	const waits = "Neap &amp; spring tides"
	if !strings.Contains(a.giteon(t, "/", http.StatusOK), waits) || strings.Contains(b.giteon(t, "/", http.StatusOK), waits) {
		t.Error("the pull request doesn't wait for Alice, or it waits for Bob")
	}
	env.api(t, alice, "DELETE", "/repos/"+repo+"/collaborators/"+bob.name, nil, http.StatusNoContent, nil)
	b.giteon(t, path, http.StatusNotFound)

	if _, _, page := a.visit(t, "GET", env.url(env.gitHost)+"/"+repo, nil); !strings.Contains(page, `href="`+env.url(env.giteonHost)+path+`"`) {
		t.Error("the forge's page about the repository doesn't lead to Giteon's")
	}

	// Whoever deletes a branch also ends what it asks for. Giteon remembers pull requests, but not that they are open.
	env.mustGit(t, alice, dir, "push", "-q", "origin", ":topic")
	waitFor(t, "the end of the pull request", func() bool { return !strings.Contains(a.giteon(t, path, http.StatusOK), waits) })
	if page := a.giteon(t, path, http.StatusOK); !strings.Contains(page, "side/quest") {
		t.Error("control: the other branch is gone too")
	}
}

// GIT-022: an organization can let somebody see the code without its pull requests.
func TestCodeWithoutPullRequests(t *testing.T) {
	alice, bob, carol, dave := env.newUser(t, "alice"), env.newUser(t, "bob"), env.newUser(t, "carol"), env.newUser(t, "dave")
	alice.token = strings.TrimSpace(env.forgejo(t, "admin", "user", "generate-access-token", "--raw", "--username", alice.name, "--token-name", "organizations",
		"--scopes", "write:organization,write:repository,write:issue"))
	org := "moon-" + randomHex(4)
	env.api(t, alice, "POST", "/orgs", map[string]any{"username": org, "visibility": "private"}, http.StatusCreated, nil)
	var made struct{ ID int64 }
	env.api(t, alice, "POST", "/orgs/"+org+"/repos", map[string]any{"name": "tides", "private": true, "auto_init": true, "default_branch": "main"}, http.StatusCreated, &made)
	repo := org + "/tides"
	env.api(t, alice, "POST", "/repos/"+repo+"/contents/neap.txt", map[string]any{"content": "c2V2ZW4=", "message": "Add neap tides", "branch": "main", "new_branch": "topic"}, http.StatusCreated, nil)
	waitFor(t, "a pull request", func() bool {
		status, _ := env.do(t, alice, "POST", "/api/v1/repos/"+repo+"/pulls", map[string]any{"head": "topic", "base": "main", "title": "Seven days"})
		return status == http.StatusCreated
	})
	env.api(t, alice, "POST", "/repos/"+repo+"/issues", map[string]any{"title": "Too high"}, http.StatusCreated, nil)
	for u, units := range map[*user]map[string]string{bob: {"repo.code": "read"}, carol: {"repo.code": "read", "repo.pulls": "read"}, dave: {"repo.code": "read", "repo.issues": "read"}} {
		var team struct{ ID int64 }
		env.api(t, alice, "POST", "/orgs/"+org+"/teams", map[string]any{"name": "team-" + randomHex(4), "permission": "read", "units_map": units}, http.StatusCreated, &team)
		env.api(t, alice, "PUT", fmt.Sprintf("/teams/%d/repos/%s", team.ID, repo), nil, http.StatusNoContent, nil)
		env.api(t, alice, "PUT", fmt.Sprintf("/teams/%d/members/%s", team.ID, u.name), nil, http.StatusNoContent, nil)
	}
	path := fmt.Sprintf("/repositories/%d", made.ID)
	// Carol goes first, so that Giteon remembers the pull request when Bob comes.
	if page := env.giteonBrowser(t, carol).giteon(t, path, http.StatusOK); !strings.Contains(page, "Seven days") || !strings.Contains(page, "topic") {
		t.Errorf("control: Carol may see the pull request: %s", page)
	}
	if page := env.giteonBrowser(t, bob).giteon(t, path, http.StatusOK); strings.Contains(page, "Seven days") || !strings.Contains(page, "topic") {
		t.Errorf("Bob may see the branch, but not the pull request: %s", page)
	}

	// With this answer, Giteon finds out who may not hear what agents propose for an issue.
	for u, want := range map[*user]int{carol: http.StatusOK, dave: http.StatusNotFound} {
		if status, answer := env.do(t, u, "GET", "/api/v1/repos/"+repo+"/issues?type=pulls&state=open&limit=1", nil); status != want || strings.Contains(string(answer), "Seven days") != (want == http.StatusOK) {
			t.Errorf("the forge lists pull requests for %s = %d %s", u.name, status, answer)
		}
	}
	d := env.giteonBrowser(t, dave)
	for list, shown := range map[string]bool{path + "/issues": true, path + "/pulls": false} {
		if page := d.giteon(t, list, http.StatusOK); strings.Contains(page, "Too high") != shown || strings.Contains(page, "Seven days") {
			t.Errorf("%s has for Dave, who may see only issues and code: %s", list, page)
		}
	}
}

// GIT-044: pushes that go straight to the forge don't wait for each other, and each needs memory. When there are too many,
// some may fail. But if Linux ends the forge itself for lack of memory, everybody loses their work.
func TestForgeOutlivesManyPushes(t *testing.T) {
	const many = 100
	alice := env.newUser(t, "alice")
	env.allowSSH(t, alice)
	repo, dir := env.newRepo(t, alice, "crowd")
	inside := func(command string) string {
		t.Helper()
		out, err := env.docker(t, "exec", env.container("forgejo"), "sh", "-c", command)
		if err != nil {
			t.Fatalf("the forge isn't there any more: %s", out)
		}
		return strings.TrimSpace(out)
	}

	// Whoever has the higher number goes first. The pushes below come over SSH, and this one over HTTPS.
	conn, err := tls.Dial("tcp", "127.0.0.1:"+env.httpsPort, &tls.Config{ServerName: env.gitHost, RootCAs: env.roots})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "POST /%s.git/git-receive-pack HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: application/x-git-receive-pack-request\r\nContent-Length: 100\r\n\r\n0", repo, env.gitHost, alice.basicToken()); err != nil {
		t.Fatal(err)
	}
	numbers := func(program string) []string { // other processes can end while this looks at them
		return strings.Fields(inside(`{ for p in /proc/[0-9]*; do tr '\0' ' ' < $p/cmdline | grep -qE '` + program + `' && cat $p/oom_score_adj; done; true; } 2>/dev/null`))
	}
	waitFor(t, "Git", func() bool { return len(numbers("^[^ ]*git .*receive-pack")) > 0 })
	for program, want := range map[string]string{"^[^ ]*git .*receive-pack": "1000", "^[^ ]*gitea .*web": "0"} {
		if got := numbers(program); len(got) != 1 || got[0] != want {
			t.Errorf("%s has %v, want %s", program, got, want)
		}
	}
	_ = conn.Close()

	began := func() string {
		out, err := env.docker(t, "inspect", "--format", "{{.State.StartedAt}}", env.container("forgejo"))
		return must(t, out, err)
	}
	ended := func() (n int) {
		if _, err := fmt.Sscanf(inside("grep 'oom_kill ' /sys/fs/cgroup/memory.events"), "oom_kill %d", &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	start, before, vars := began(), ended(), env.gitEnv(t, alice)
	var (
		wait    sync.WaitGroup
		mu      sync.Mutex
		arrived []string
	)
	for n := range many {
		wait.Go(func() {
			branch := "crowd-" + itoa(n)
			if _, err := run(t, dir, vars, "git", "push", "-q", env.sshRemote(repo), "HEAD:refs/heads/"+branch); err == nil {
				mu.Lock()
				defer mu.Unlock()
				arrived = append(arrived, branch)
			}
		})
	}
	wait.Wait()
	after := ended()
	if now := began(); now != start {
		t.Fatalf("the forge has begun anew: %s, before %s", now, start)
	}
	if after == before {
		t.Error("control: there was enough memory for all, so this shows nothing")
	}
	if len(arrived) == 0 {
		t.Error("none has arrived")
	}
	there := env.mustGit(t, alice, dir, "ls-remote", "--heads", "origin")
	for _, branch := range arrived {
		if !strings.Contains(there, "refs/heads/"+branch+"\n") {
			t.Errorf("%s was accepted, and isn't there", branch)
		}
	}
	// A push can be ended when Git has the branch, and Forgejo doesn't know it yet.
	var known []struct{ Name string }
	for page := 1; ; page++ {
		var more []struct{ Name string }
		if env.api(t, alice, "GET", "/repos/"+repo+"/branches?limit=50&page="+itoa(page), nil, http.StatusOK, &more); len(more) == 0 {
			break
		}
		known = append(known, more...)
	}
	t.Logf("%d of %d pushes were accepted, and %d processes ended. Git has %d branches, and Forgejo shows %d", len(arrived), many, after-before, strings.Count(there, "refs/heads/"), len(known))
	env.commit(t, alice, dir, "after.txt", "after")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "HEAD:refs/heads/after")
}
