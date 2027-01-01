//go:build lab

// Package lab runs acceptance tests against a running local lab (make lab-up). They create their own
// users and delete them afterwards. They never talk to anything but the lab.
package lab

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type lab struct {
	root, project, dockerContext string
	giteonHost, gitHost          string
	httpPort, httpsPort, sshPort string
	grafanaPort                  string
	caFile                       string
	roots                        *x509.CertPool
}

var env = mustLoad()

func mustLoad() *lab {
	root, err := filepath.Abs("../..")
	if err != nil {
		panic(err)
	}
	vars := map[string]string{}
	f, err := os.Open(filepath.Join(root, "infra/environments/local/lab.env"))
	if err != nil {
		panic(err)
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		if k, v, ok := strings.Cut(s.Text(), "="); ok && !strings.HasPrefix(k, "#") {
			vars[k] = v
			if o := os.Getenv(k); o != "" {
				vars[k] = o
			}
		}
	}
	state := os.Getenv("GITEON_STATE_DIR")
	if state == "" {
		state = filepath.Join(root, ".lab")
	}
	l := &lab{
		root: root, project: vars["GITEON_PROJECT"], dockerContext: os.Getenv("DOCKER_CONTEXT"),
		giteonHost: vars["GITEON_HOST"], gitHost: vars["GIT_HOST"],
		httpPort: vars["HTTP_PORT"], httpsPort: vars["HTTPS_PORT"], sshPort: vars["GIT_SSH_PORT"],
		grafanaPort: vars["GRAFANA_PORT"],
		caFile:      filepath.Join(state, "tls/ca.crt"), roots: x509.NewCertPool(),
	}
	if l.dockerContext == "" {
		l.dockerContext = "colima-giteon-lab"
	}
	pem, err := os.ReadFile(l.caFile)
	if err != nil || !l.roots.AppendCertsFromPEM(pem) {
		panic("no lab CA; run `make lab-up` first")
	}
	return l
}

func (l *lab) url(host string) string { return "https://" + host + ":" + l.httpsPort }

// run executes a command and returns its combined output.
func run(t *testing.T, dir string, extraEnv []string, name string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func must(t *testing.T, out string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

func (l *lab) docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return run(t, "", []string{"DOCKER_CONTEXT=" + l.dockerContext}, "docker", args...)
}

// dockerLater runs a docker command when the test ends. The test's own context is already cancelled then,
// so docker() would do nothing.
func (l *lab) dockerLater(t *testing.T, args ...string) {
	t.Cleanup(func() {
		if out, err := exec.Command("docker", append([]string{"--context", l.dockerContext}, args...)...).CombinedOutput(); err != nil {
			t.Errorf("cleanup: docker %s: %v: %s", strings.Join(args, " "), err, out)
		}
	})
}

func (l *lab) container(service string) string { return l.project + "-" + service + "-1" }

func (l *lab) forgejo(t *testing.T, args ...string) string {
	t.Helper()
	full := append([]string{"exec", l.container("forgejo"), "forgejo", "-c", "/run/forgejo/app.ini"}, args...)
	out, err := l.docker(t, full...)
	return must(t, out, err)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// user is a throwaway account with an API token.
type user struct {
	name, password, token string
	home                  string
}

// basicToken is how Git and Git LFS clients present a token: as the password for Basic auth.
func (u *user) basicToken() string {
	return basic(u.name, u.token)
}

func basic(name, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(name+":"+password))
}

func (l *lab) newUser(t *testing.T, prefix string) *user {
	t.Helper()
	u := &user{name: prefix + "-" + randomHex(4), password: randomHex(16), home: t.TempDir()}
	l.forgejo(t, "admin", "user", "create", "--username", u.name, "--password", u.password,
		"--email", u.name+"@example.invalid", "--must-change-password=false")
	t.Cleanup(func() {
		out, err := exec.Command("docker", "--context", l.dockerContext, "exec", l.container("forgejo"),
			"forgejo", "-c", "/run/forgejo/app.ini", "admin", "user", "delete", "--purge", "--username", u.name).CombinedOutput()
		if err != nil {
			t.Logf("could not delete %s: %s", u.name, out)
		}
	})
	u.token = strings.TrimSpace(l.forgejo(t, "admin", "user", "generate-access-token", "--raw",
		"--username", u.name, "--token-name", "lab", "--scopes", "write:repository,write:user,write:issue"))
	return u
}

// allowSSH gives the user an SSH key.
func (l *lab) allowSSH(t *testing.T, u *user) {
	t.Helper()
	key := filepath.Join(u.home, "id")
	out, err := run(t, "", nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", u.name, "-f", key)
	must(t, out, err)
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	// Only somebody who is signed in can add one, so a stolen token can't.
	body := map[string]any{"title": "lab", "key": string(pub)}
	if status, _ := l.do(t, u, "POST", "/api/v1/user/keys", body); status != http.StatusUnauthorized {
		t.Errorf("an API token could add an SSH key (%d)", status)
	}
	res, err := l.webClient(t, u).PostForm(l.url(l.gitHost)+"/user/settings/keys", url.Values{"type": {"ssh"}, "title": {"lab"}, "content": {string(pub)}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if to := res.Header.Get("Location"); to != "/user/settings/keys" { // a refused form is shown again
		t.Fatalf("add SSH key = %d, to %q", res.StatusCode, to)
	}
}

// gitEnv isolates git from the developer's own configuration. The token travels in the environment,
// not in a URL or an argument, so it can't end up in a remote or a process list.
func (l *lab) gitEnv(t *testing.T, u *user) []string {
	t.Helper()
	home, sshKey := t.TempDir(), "/dev/null"
	if u != nil {
		home, sshKey = u.home, filepath.Join(u.home, "id")
	}
	known := filepath.Join(home, "known_hosts")
	if _, err := os.Stat(known); err != nil {
		// Pin the key from inside the container rather than trusting the network on first use.
		pub, err := l.docker(t, "exec", l.container("forgejo"), "cat", "/var/lib/gitea/ssh/gitea.rsa.pub")
		must(t, pub, err)
		line := fmt.Sprintf("[%s]:%s %s", l.gitHost, l.sshPort, pub)
		if err := os.WriteFile(known, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vars := []string{
		"HOME=" + home, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false", "GIT_SSL_CAINFO=" + l.caFile,
		"GIT_AUTHOR_NAME=lab", "GIT_AUTHOR_EMAIL=lab@example.invalid",
		"GIT_COMMITTER_NAME=lab", "GIT_COMMITTER_EMAIL=lab@example.invalid",
		"GIT_SSH_COMMAND=ssh -F /dev/null -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes" +
			" -o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + known + " -i " + sshKey,
	}
	if u != nil {
		vars = append(vars, "GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http."+l.url(l.gitHost)+"/.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: "+u.basicToken())
	}
	return vars
}

func (l *lab) git(t *testing.T, u *user, dir string, args ...string) (string, error) {
	t.Helper()
	return run(t, dir, l.gitEnv(t, u), "git", args...)
}

func (l *lab) mustGit(t *testing.T, u *user, dir string, args ...string) string {
	t.Helper()
	out, err := l.git(t, u, dir, args...)
	return must(t, out, err)
}

// gitRefused checks that a git command failed, and that it failed for the expected reason.
func gitRefused(t *testing.T, what, reason, out string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(out, reason) {
		t.Errorf("%s: err = %v; want a refusal that says %q:\n%s", what, err, reason, out)
	}
}

func (l *lab) httpsRemote(repo string) string { return l.url(l.gitHost) + "/" + repo + ".git" }
func (l *lab) sshRemote(repo string) string {
	return "ssh://git@" + l.gitHost + ":" + l.sshPort + "/" + repo + ".git"
}

func (l *lab) client() *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: l.roots},
			ForceAttemptHTTP2: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// do sends one request with the user's token and returns the status and body. A nil user is anonymous.
func (l *lab) do(t *testing.T, u *user, method, path string, body any) (int, []byte) {
	t.Helper()
	return l.send(t, method, path, body, func(r *http.Request) {
		if u != nil {
			r.Header.Set("Authorization", "token "+u.token)
		}
	})
}

func (l *lab) send(t *testing.T, method, path string, body any, authorize func(*http.Request)) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, l.url(l.gitHost)+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	authorize(req)
	res, err := l.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, b
}

func (l *lab) api(t *testing.T, u *user, method, path string, body any, want int, into any) {
	t.Helper()
	status, b := l.do(t, u, method, "/api/v1"+path, body)
	if status != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, status, want, b)
	}
	if into != nil {
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatal(err)
		}
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	waitUpTo(t, 15*time.Second, what, done)
}

func waitUpTo(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(limit / 150) {
		if done() {
			return
		}
	}
	t.Fatalf("gave up waiting for %s", what)
}

// logTime returns the time for "docker logs --since", by the clock that also stamps the logs. The one of this machine
// can be a little ahead, and then a line is missed.
func (l *lab) logTime(t *testing.T) string {
	t.Helper()
	out, err := l.docker(t, "exec", l.container("forgejo"), "date", "-u", "+%Y-%m-%dT%H:%M:%SZ")
	return strings.TrimSpace(must(t, out, err))
}

// waitForBranch waits until the forge has recorded a push. Git accepts it first.
func (l *lab) waitForBranch(t *testing.T, u *user, repo, branch, sha string) {
	t.Helper()
	waitFor(t, branch+" to reach "+sha, func() bool {
		var b struct{ Commit struct{ ID string } }
		status, body := l.do(t, u, "GET", "/api/v1/repos/"+repo+"/branches/"+branch, nil)
		return status == http.StatusOK && json.Unmarshal(body, &b) == nil && b.Commit.ID == sha
	})
}

// webClient signs in through the login form and returns a client that holds the session.
func (l *lab) webClient(t *testing.T, u *user) *http.Client {
	t.Helper()
	c := l.client()
	c.Jar, _ = cookiejar.New(nil)
	form := url.Values{"user_name": {u.name}, "password": {u.password}}
	post := func() int {
		res, err := c.PostForm(l.url(l.gitHost)+"/user/login", form)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	status := post()
	if status == http.StatusTooManyRequests {
		// All tests share an address, and the edge allows it ten attempts. After a quiet minute there are ten again.
		time.Sleep(62 * time.Second)
		status = post()
	}
	if status != http.StatusSeeOther {
		t.Fatalf("sign-in as %s = %d", u.name, status)
	}
	return c
}

// newRepo creates a private repository with one commit on main and returns its name and a checkout.
func (l *lab) newRepo(t *testing.T, owner *user, name string) (repo, dir string) {
	t.Helper()
	repo = owner.name + "/" + name
	l.api(t, owner, "POST", "/user/repos", map[string]any{"name": name, "private": true, "default_branch": "main"}, http.StatusCreated, nil)
	dir = filepath.Join(t.TempDir(), name)
	l.mustGit(t, owner, "", "init", "-q", "-b", "main", dir)
	l.commit(t, owner, dir, "README.md", "# "+name+"\n")
	l.mustGit(t, owner, dir, "remote", "add", "origin", l.httpsRemote(repo))
	l.mustGit(t, owner, dir, "push", "-q", "origin", "main")
	waitFor(t, "the forge to know that the repository isn't empty", func() bool { // a queue does that, and until then files are missing
		var made struct{ Empty bool }
		l.api(t, owner, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
		return !made.Empty
	})
	return repo, dir
}

func (l *lab) commit(t *testing.T, u *user, dir, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	l.mustGit(t, u, dir, "add", "--", file)
	l.mustGit(t, u, dir, "commit", "-q", "-m", "add "+file)
}
