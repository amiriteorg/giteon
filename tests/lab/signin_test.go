//go:build lab

package lab

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
)

// browser is somebody's browser. It is signed in to the forge, and remembers everything that Giteon sent.
type browser struct {
	*http.Client
	seen strings.Builder
}

func (b *browser) visit(t *testing.T, method, address string, form url.Values) (int, string, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, address, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := b.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(address, env.url(env.giteonHost)+"/") {
		_ = res.Header.Write(&b.seen)
		b.seen.Write(body)
	}
	return res.StatusCode, res.Header.Get("Location"), string(body)
}

func (b *browser) giteon(t *testing.T, path string, want int) string {
	t.Helper()
	status, _, body := b.visit(t, "GET", env.url(env.giteonHost)+path, nil)
	if status != want {
		t.Errorf("GET %s = %d, want %d: %s", path, status, want, body)
	}
	return body
}

var consentField = regexp.MustCompile(`name="(client_id|state|scope|nonce|redirect_uri)" value="([^"]*)"`)

// signInToGiteon goes through the forge's own pages. It returns the last answer and whether the forge asked for
// consent.
func (b *browser) signInToGiteon(t *testing.T, consent bool) (status int, body string, asked bool) {
	t.Helper()
	_, to, _ := b.visit(t, "GET", env.url(env.giteonHost)+"/auth/login", nil)
	if !strings.HasPrefix(to, env.url(env.gitHost)+"/login/oauth/authorize?") {
		t.Fatalf("signing in leads to %q", to)
	}
	back, asked := b.authorize(t, to, consent)
	status, _, body = b.visit(t, "GET", back, nil)
	return status, body, asked
}

// authorize opens the forge's page for consent, and returns where that leads.
func (b *browser) authorize(t *testing.T, to string, consent bool) (back string, asked bool) {
	t.Helper()
	status, back, page := b.visit(t, "GET", to, nil)
	if status == http.StatusOK {
		asked = true
		form := url.Values{"granted": {fmt.Sprint(consent)}}
		for _, field := range consentField.FindAllStringSubmatch(page, -1) {
			form.Set(field[1], html.UnescapeString(field[2]))
		}
		_, back, page = b.visit(t, "POST", env.url(env.gitHost)+"/login/oauth/grant", form)
	}
	if !strings.HasPrefix(back, env.url(env.giteonHost)+"/auth/callback?") {
		t.Fatalf("the forge leads back to %q: %s", back, page)
	}
	return back, asked
}

// registration returns what giteond uses to get tokens from the forge.
func registration(t *testing.T) (id, secret string) {
	t.Helper()
	id, secret, _ = strings.Cut(labSecret(t, "giteon_oauth_client"), ":")
	return id, secret
}

func labSecret(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "secrets", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// withdraw takes back the person's consent, in the forge's settings.
func (b *browser) withdraw(t *testing.T) {
	t.Helper()
	_, _, body := b.visit(t, "GET", env.url(env.gitHost)+"/user/settings/applications", nil)
	revoke := regexp.MustCompile(`/user/settings/applications/oauth2/\d+/revoke/(\d+)`).FindStringSubmatch(body)
	if revoke == nil {
		t.Fatal("the forge doesn't list Giteon among the person's applications")
	}
	if status, _, body := b.visit(t, "POST", env.url(env.gitHost)+revoke[0], url.Values{"id": {revoke[1]}}); status != http.StatusOK {
		t.Fatalf("withdraw = %d: %s", status, body)
	}
}

func (l *lab) giteonBrowser(t *testing.T, u *user) *browser {
	t.Helper()
	b := &browser{Client: l.webClient(t, u)}
	if status, body, _ := b.signInToGiteon(t, true); status != http.StatusSeeOther {
		t.Fatalf("%s signs in to Giteon = %d: %s", u.name, status, body)
	}
	return b
}

// GIT-020: people sign in with their forge account and see exactly what the forge lets them see, now.
func TestSignInToGiteon(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	repo, _ := env.newRepo(t, alice, "corpus")
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	path := fmt.Sprintf("/api/v1/repos/%d", made.ID)

	a, b := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob)
	spec := apitest.Load(t)
	me := a.giteon(t, "/api/v1/me", http.StatusOK)
	spec.Check(t, apitest.Person, me)
	if !strings.Contains(me, `"name":"`+alice.name+`"`) {
		t.Errorf("Alice is %s", me)
	}
	spec.Check(t, apitest.List, a.giteon(t, "/api/v1/repos", http.StatusOK))
	spec.Check(t, apitest.Error, b.giteon(t, path, http.StatusNotFound))
	answer := a.giteon(t, path, http.StatusOK)
	spec.Check(t, apitest.Repository, answer)
	var got map[string]any
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"name": repo, "private": true, "default_branch": "main", "object_format": "sha1",
		"permission": "admin", "clone_url": env.httpsRemote(repo), "ssh_url": env.sshRemote(repo)} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}

	t.Run("access follows the forge", func(t *testing.T) {
		check := func(status int) {
			t.Helper()
			b.giteon(t, path, status)
			for _, list := range []string{"/", "/api/v1/repos"} {
				if sees := strings.Contains(b.giteon(t, list, http.StatusOK), repo); sees != (status == http.StatusOK) {
					t.Errorf("Bob sees the repository in %s: %v", list, sees)
				}
			}
			a.giteon(t, path, http.StatusOK)
		}
		check(http.StatusNotFound)
		env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+bob.name, map[string]any{"permission": "read"}, http.StatusNoContent, nil)
		check(http.StatusOK)
		env.api(t, alice, "DELETE", "/repos/"+repo+"/collaborators/"+bob.name, nil, http.StatusNoContent, nil)
		check(http.StatusNotFound)
		(&browser{Client: env.client()}).giteon(t, path, http.StatusUnauthorized)
	})

	t.Run("a second browser, and new tokens for both", func(t *testing.T) {
		second := &browser{Client: env.webClient(t, alice)}
		if status, body, asked := second.signInToGiteon(t, true); status != http.StatusSeeOther || asked {
			t.Fatalf("= %d, asked for consent again: %v: %s", status, asked, body)
		}
		for _, each := range []*browser{a, second, a} {
			// The real ones last an hour.
			out, err := env.docker(t, "exec", "-u", "postgres", env.container("postgres"), "psql", "-d", "giteon", "-qAtc",
				"UPDATE grants SET access_expires_at = now() RETURNING 1")
			if must(t, out, err) == "" {
				t.Fatal("control: there are no tokens to replace")
			}
			each.giteon(t, path, http.StatusOK)
		}
	})

	t.Run("withdrawing consent ends every session", func(t *testing.T) {
		forge := &browser{Client: env.webClient(t, alice)}
		forge.withdraw(t)
		a.giteon(t, path, http.StatusUnauthorized)

		lost := env.giteonBrowser(t, alice)
		forge.withdraw(t)
		again := env.giteonBrowser(t, alice)
		again.giteon(t, path, http.StatusOK)
		lost.giteon(t, path, http.StatusUnauthorized)
	})

	// The address where giteond trades codes for tokens is open to everybody, and Forgejo compares a secret each time.
	t.Run("a flood of nonsense is limited", func(t *testing.T) {
		post := func() int {
			status, _, _ := (&browser{Client: env.client()}).visit(t, "POST", env.url(env.gitHost)+"/login/oauth/access_token",
				url.Values{"grant_type": {"authorization_code"}, "client_id": {"x"}, "code": {"x"}})
			return status
		}
		back := func() int {
			status, _, _ := (&browser{Client: env.client()}).visit(t, "GET", env.url(env.giteonHost)+"/auth/callback?code=x&state=x", nil)
			return status
		}
		time.Sleep(12 * time.Second) // forget the sign-ins before this
		for name, request := range map[string]func() int{"the forge's tokens": post, "giteond's callback": back} {
			allowed := 0
			for request() == http.StatusBadRequest {
				if allowed++; allowed > 60 {
					break
				}
			}
			if status := request(); allowed < 29 || allowed > 33 || status != http.StatusTooManyRequests {
				t.Errorf("%s: %d requests before the limit, then %d; want 30, then 429", name, allowed, status)
			}
		}
		b.giteon(t, "/api/v1/me", http.StatusOK) // the rest goes on
		time.Sleep(12 * time.Second)
	})

	t.Run("without consent", func(t *testing.T) {
		carol := env.newUser(t, "carol")
		c := &browser{Client: env.webClient(t, carol)}
		if status, body, asked := c.signInToGiteon(t, false); status != http.StatusForbidden || !asked || !strings.Contains(body, "let it act for you") {
			t.Errorf("= %d, asked %v: %s", status, asked, body)
		}
		c.giteon(t, "/api/v1/me", http.StatusUnauthorized)
	})

	// Anybody can send a link to the forge's page that asks for less than Giteon needs. The forge keeps to that.
	t.Run("consent to too little", func(t *testing.T) {
		dave := env.newUser(t, "dave")
		id, _ := registration(t)
		d := &browser{Client: env.webClient(t, dave)}
		for _, scope := range []string{"read:user", "openid read:user"} {
			d.authorize(t, env.url(env.gitHost)+"/login/oauth/authorize?"+url.Values{"client_id": {id}, "response_type": {"code"}, "state": {"x"},
				"redirect_uri": {env.url(env.giteonHost) + "/auth/callback"}, "scope": {scope}}.Encode(), true)
			status, body, asked := d.signInToGiteon(t, true)
			if status == http.StatusSeeOther {
				body = d.giteon(t, "/", http.StatusForbidden)
			}
			if asked || !strings.Contains(body, "revoke Giteon&#39;s access") {
				t.Errorf("%s: = %d, asked again %v: %s", scope, status, asked, body)
			}
			d.withdraw(t)
			if status, body, _ := d.signInToGiteon(t, true); status != http.StatusSeeOther {
				t.Errorf("%s: after following the advice = %d: %s", scope, status, body)
			}
			d.giteon(t, "/", http.StatusOK)
			d.withdraw(t)
		}
	})

	t.Run("a deleted account", func(t *testing.T) {
		b.giteon(t, "/api/v1/me", http.StatusOK)
		env.forgejo(t, "admin", "user", "delete", "--purge", "--username", bob.name)
		b.giteon(t, "/api/v1/me", http.StatusUnauthorized)
	})

	t.Run("no secret reaches a browser", func(t *testing.T) {
		if !strings.Contains(a.seen.String(), repo) {
			t.Fatal("control: nothing was recorded")
		}
		files, err := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "secrets", "*"))
		if err != nil || len(files) < 11 {
			t.Fatalf("found %d secret files (%v)", len(files), err)
		}
		for _, f := range files {
			content, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			_, secret, both := strings.Cut(strings.TrimSpace(string(content)), ":") // the client's id is public
			if !both {
				secret = strings.TrimSpace(string(content))
			}
			if len(secret) < 32 || strings.Contains(a.seen.String()+b.seen.String(), secret) {
				t.Errorf("%s was sent to a browser, or is too short to look for", filepath.Base(f))
			}
		}
		if token := regexp.MustCompile(`eyJ[\w-]+\.[\w-]+\.[\w-]+`).FindString(a.seen.String() + b.seen.String()); token != "" {
			t.Error("a browser got something that looks like one of the forge's tokens")
		}
	})
}

// GIT-020: after a break-in, one command ends whatever a thief of Giteon's secrets and of a person's tokens has.
func TestSignOutEverybody(t *testing.T) {
	alice := env.newUser(t, "alice")
	b := env.giteonBrowser(t, alice)
	id, secret := registration(t)
	type tokens struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	ask := func(id, secret string, form url.Values) (int, tokens, string) {
		t.Helper()
		form.Set("client_id", id)
		form.Set("client_secret", secret)
		status, _, body := (&browser{Client: env.client()}).visit(t, "POST", env.url(env.gitHost)+"/login/oauth/access_token", form)
		var got tokens
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("= %d %s", status, body)
		}
		return status, got, body
	}
	callback := env.url(env.giteonHost) + "/auth/callback"
	back, _ := b.authorize(t, env.url(env.gitHost)+"/login/oauth/authorize?"+url.Values{"client_id": {id}, "response_type": {"code"},
		"state": {"x"}, "redirect_uri": {callback}}.Encode(), true)
	returned, err := url.Parse(back)
	if err != nil {
		t.Fatal(err)
	}
	_, stolen, _ := ask(id, secret, url.Values{"grant_type": {"authorization_code"}, "code": {returned.Query().Get("code")}, "redirect_uri": {callback}})
	giteon, thief := &user{token: labSecret(t, "giteon_forge_token")}, &user{}

	// Tokens of other kinds, signed with secrets from the same folder.
	repo, dir := env.newRepo(t, alice, "corpus")
	image := func(token string) int {
		t.Helper()
		status, _ := env.send(t, "GET", "/v2/", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
		return status
	}
	var forImages struct{ Token string }
	if status, body := env.send(t, "GET", "/v2/token", nil, func(r *http.Request) { r.SetBasicAuth(alice.name, alice.token) }); json.Unmarshal(body, &forImages) != nil || forImages.Token == "" {
		t.Fatalf("a token for images = %d %s", status, body)
	}
	files := func(authorization string) int {
		t.Helper()
		status, _ := env.send(t, "POST", "/"+repo+".git/info/lfs/objects/batch", map[string]any{"operation": "upload",
			"objects": []map[string]any{{"oid": strings.Repeat("a", 64), "size": 1}}}, func(r *http.Request) {
			r.Header.Set("Accept", "application/vnd.git-lfs+json")
			r.Header.Set("Content-Type", "application/vnd.git-lfs+json")
			r.Header.Set("Authorization", authorization)
		})
		return status
	}
	env.allowSSH(t, alice)
	forFiles := func() string { // as git-lfs gets it
		t.Helper()
		out, err := run(t, "", env.gitEnv(t, alice), "sh", "-c", "$GIT_SSH_COMMAND -p "+env.sshPort+" git@"+env.gitHost+" git-lfs-authenticate "+repo+".git upload")
		var got struct{ Header map[string]string }
		if err := json.Unmarshal([]byte(must(t, out, err)), &got); err != nil || got.Header["Authorization"] == "" {
			t.Fatalf("a token for large files: %v", err)
		}
		return got.Header["Authorization"]
	}
	stolenForFiles := forFiles()
	check := func(want int) {
		t.Helper()
		for name, u := range map[string]*user{"Alice's token": thief, "Giteon's own token": giteon} {
			if status, body := env.do(t, u, "GET", "/api/v1/user", nil); status != want {
				t.Errorf("%s: %d, want %d: %s", name, status, want, body)
			}
		}
		b.giteon(t, "/api/v1/me", want)
	}
	refresh := func(id, secret string) (int, tokens, string) {
		return ask(id, secret, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {stolen.Refresh}})
	}
	status, next, body := refresh(id, secret)
	if stolen = next; status != http.StatusOK || next.Refresh == "" {
		t.Fatalf("control: the stolen refresh token = %d %s", status, body)
	}
	thief.token = stolen.Access
	check(http.StatusOK)
	if i, f := image(forImages.Token), files(stolenForFiles); i != http.StatusOK || f != http.StatusOK {
		t.Fatalf("control: the token for images = %d, the one for large files = %d", i, f)
	}

	out, err := run(t, env.root, nil, filepath.Join(env.root, "infra/scripts/lab.sh"), "sign-out-everybody", "--yes")
	must(t, out, err)
	check(http.StatusUnauthorized)
	if i, f := image(forImages.Token), files(stolenForFiles); i != http.StatusUnauthorized || f != http.StatusUnauthorized {
		t.Errorf("the token for images = %d, the one for large files = %d, want 401", i, f)
	}
	if status, _, body := refresh(id, secret); status != http.StatusBadRequest || !strings.Contains(body, "invalid_client") {
		t.Errorf("the stolen refresh token with the old secret = %d %s", status, body)
	}
	// Even if the thief comes back for the new secret.
	if status, _, body := refresh(registration(t)); status != http.StatusBadRequest || !strings.Contains(body, "unable to parse refresh token") {
		t.Errorf("the stolen refresh token with the new secret = %d %s", status, body)
	}
	if status, body, asked := b.signInToGiteon(t, true); status != http.StatusSeeOther || !asked {
		t.Errorf("Alice signs in again = %d, asked for consent %v: %s", status, asked, body)
	}
	b.giteon(t, "/api/v1/me", http.StatusOK)
	// Git goes on with Alice's own keys, over both ways, and so do large files.
	env.commit(t, alice, dir, "after.txt", "x")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "main")
	env.mustGit(t, alice, "", "clone", "-q", env.sshRemote(repo), filepath.Join(t.TempDir(), "clone"))
	if status := files(forFiles()); status != http.StatusOK {
		t.Errorf("a new token for large files = %d", status)
	}
}

// GIT-020: Giteon's own account in the forge can do nothing but keep its registration.
func TestGiteonsAccountIsOrdinary(t *testing.T) {
	giteon := &user{name: "giteon", token: labSecret(t, "giteon_forge_token")}
	alice := env.newUser(t, "alice")
	repo, _ := env.newRepo(t, alice, "corpus")
	var me struct {
		Login   string
		IsAdmin bool `json:"is_admin"`
	}
	env.api(t, giteon, "GET", "/user", nil, http.StatusOK, &me)
	if me.Login != "giteon" || me.IsAdmin {
		t.Errorf("the account is %+v", me)
	}
	for _, path := range []string{"/repos/" + repo, "/user/repos", "/admin/users"} {
		if status, body := env.do(t, giteon, "GET", "/api/v1"+path, nil); status != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403: %s", path, status, body)
		}
	}
}

// GIT-020: "lab.sh up" registers Giteon with the forge, and copes with whatever it finds there.
func TestRegistration(t *testing.T) {
	project := "giteon-restore-" + randomHex(3) // the only names that "destroy" takes, besides the lab's own
	state := filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "test-"+randomHex(4))
	vars := []string{"GITEON_PROJECT=" + project, "GITEON_STATE_DIR=" + state, "FORGEJO_TWO_FACTOR=none", "GITEON_EDGE=off", "GITEON_MONITORING=off", "GIT_SSH_PORT=12223",
		"EDGE_SUBNET=172.30.14.0/24", "EDGE_DYNAMIC_RANGE=172.30.14.128/25", "EDGE_PROXY_IP=172.30.14.2", "GITEON_BACKUP_KEYS_DIR=" + state + "/keys"}
	script := func(name string, more []string, args ...string) (string, error) {
		return run(t, env.root, append(vars, more...), filepath.Join(env.root, "infra/scripts", name), args...)
	}
	t.Cleanup(func() {
		cmd := exec.Command(filepath.Join(env.root, "infra/scripts/lab.sh"), "destroy", "--yes")
		cmd.Env = append(os.Environ(), vars...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("cleanup: %v: %s", err, out)
		}
		_ = os.RemoveAll(state)
	})
	up := func(more ...string) {
		t.Helper()
		out, err := script("lab.sh", more, "up")
		must(t, out, err)
	}
	container := func() string {
		t.Helper()
		out, err := env.docker(t, "inspect", "--format", "{{.Id}} {{.State.Health.Status}}", project+"-giteond-1")
		return must(t, out, err)
	}
	// client returns the registration, after asking the forge whether it knows the secret.
	client := func() (id, secret string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(state, "secrets/giteon_oauth_client"))
		if err != nil {
			t.Fatal(err)
		}
		id, secret, _ = strings.Cut(string(raw), ":")
		for given, want := range map[string]string{secret: "client is not authorized", "control": "invalid client secret"} {
			cmd := exec.Command("docker", "--context", env.dockerContext, "exec", "-i", project+"-forgejo-1", "curl", "-s", "--data", "@-", "http://127.0.0.1:3000/login/oauth/access_token")
			cmd.Stdin = strings.NewReader(url.Values{"grant_type": {"authorization_code"}, "code": {"x"}, "client_id": {id}, "client_secret": {given}}.Encode())
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), want) {
				t.Errorf("the forge says %s (%v), want %q", out, err, want)
			}
		}
		return id, secret
	}
	// reader checks the token with which giteond looks at repositories: whose it is, and that it can only read.
	reader := func(account string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(state, "secrets/giteon_reader"))
		if err != nil {
			t.Fatal(err)
		}
		name, token, _ := strings.Cut(string(raw), ":")
		if name != account {
			t.Errorf("the reader is %s, want %s", name, account)
		}
		for request, want := range map[string]string{"GET repos/search": "200", "POST user/repos": "403", "GET user": "403"} {
			method, path, _ := strings.Cut(request, " ")
			cmd := exec.Command("docker", "--context", env.dockerContext, "exec", "-i", project+"-forgejo-1", "curl", "-s", "-o", "/dev/null", "-w", "%{http_code}",
				"--config", "-", "-X", method, "http://127.0.0.1:3000/api/v1/"+path)
			cmd.Stdin = strings.NewReader("header = \"Authorization: token " + token + "\"\n")
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Errorf("%s with the reader's token = %s (%v), want %s", request, out, err, want)
			}
		}
	}

	// writer returns the account that passes on what agents do, after asking the forge whether the token is its own.
	writer := func(want string) (token string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(state, "secrets/giteon_writer"))
		if err != nil {
			t.Fatal(err)
		}
		name, token, _ := strings.Cut(string(raw), ":")
		cmd := exec.Command("docker", "--context", env.dockerContext, "exec", "-i", project+"-forgejo-1", "curl", "-s", "--config", "-", "http://127.0.0.1:3000/api/v1/user")
		cmd.Stdin = strings.NewReader("header = \"Authorization: token " + token + "\"\n")
		out, err := cmd.CombinedOutput()
		if err != nil || name != want || !strings.Contains(string(out), `"login":"`+want+`"`) || !strings.Contains(string(out), `"restricted":true`) {
			t.Errorf("the account for agents is %q, want %s; the forge says %s (%v)", name, want, out, err)
		}
		return token
	}

	up()
	id, secret := client()
	reader("giteon")
	forAgents := writer("giteon-agents")
	before := container()
	up()
	if sameID, same := client(); sameID != id || same != secret || container() != before {
		t.Error("a second run changed something")
	}

	// Another address needs another registration, and giteond has to learn the new secret.
	up("GITEON_HOST=other.localhost")
	if sameID, other := client(); sameID != id || other == secret || container() == before {
		t.Errorf("another address: same id %v, same secret %v, same giteond %v", sameID == id, other == secret, container() == before)
	}
	up()

	// An installation from before GIT-021 has no reader.
	before = container()
	if err := os.Remove(filepath.Join(state, "secrets/giteon_reader")); err != nil {
		t.Fatal(err)
	}
	up()
	reader("giteon")
	if container() == before {
		t.Error("giteond has not learned the reader's new token")
	}

	users := func(args ...string) string {
		t.Helper()
		out, err := env.docker(t, append([]string{"exec", project + "-forgejo-1", "forgejo", "-c", "/run/forgejo/app.ini", "admin", "user"}, args...)...)
		return must(t, out, err)
	}

	// One from before GIT-040 has no account for agents either.
	before = container()
	users("delete", "--username", "giteon-agents")
	lose := func() {
		t.Helper()
		if err := os.Remove(filepath.Join(state, "secrets/giteon_writer")); err != nil {
			t.Fatal(err)
		}
	}
	lose()
	up()
	if writer("giteon-agents") == forAgents || container() == before {
		t.Error("giteond has not learned the new token for agents")
	}
	lose()
	if out, err := script("lab.sh", nil, "up"); err == nil || !strings.Contains(out, "no valid token for Giteon's account giteon-agents ") || !strings.Contains(out, "sign-out-everybody") {
		t.Errorf("without the token for agents: %v: %s", err, out)
	}
	users("delete", "--username", "giteon-agents")
	up()

	// The token is lost, or the name is taken: Giteon must use neither account, and must leave everything as it runs.
	before = container()
	token := filepath.Join(state, "secrets/giteon_forge_token")
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	if out, err := script("lab.sh", nil, "up"); err == nil || !strings.Contains(out, "no valid token for Giteon's account giteon ") || !strings.Contains(out, "sign-out-everybody") {
		t.Errorf("without the token: %v: %s", err, out)
	}
	users("create", "--admin", "--username", "eve", "--email", "eve@example.invalid", "--random-password", "--must-change-password=false")
	eve := strings.TrimSpace(users("generate-access-token", "--raw", "--username", "eve", "--token-name", "all", "--scopes", "all"))
	if out, err := script("lab.sh", []string{"GITEON_FORGE_ACCOUNT=eve"}, "up"); err == nil || !strings.Contains(out, "can't make the account eve") || !strings.Contains(out, "GITEON_FORGE_ACCOUNT") {
		t.Errorf("with a person's name: %v: %s", err, out)
	}
	if after := container(); after != before || !strings.Contains(after, "healthy") {
		t.Errorf("giteond was %s and is %s", before, after)
	}
	out, err := script("backup.sh", nil, "keys")
	must(t, out, err)
	if out, err = script("backup.sh", nil); err != nil || !strings.Contains(out, "there is no giteon_forge_token") {
		t.Errorf("a backup without the forge's token: %v: %s", err, out)
	}
	up("GITEON_FORGE_ACCOUNT=giteon-app")
	id, secret = client()
	reader("giteon-app")
	writer("giteon-agents") // it still works

	// The forge refuses the change halfway. giteond must still be able to start, and the next try has to finish.
	good, err := os.ReadFile(token)
	if err != nil {
		t.Fatal(err)
	}
	give := func(content string) {
		t.Helper()
		if err := errors.Join(os.Remove(token), os.WriteFile(token, []byte(content), 0o444)); err != nil {
			t.Fatal(err)
		}
	}
	give(strings.TrimSpace(users("generate-access-token", "--raw", "--username", "giteon-app", "--token-name", "reads-only", "--scopes", "read:user")))
	if out, err := script("lab.sh", []string{"GITEON_HOST=other.localhost"}, "up"); err == nil || !strings.Contains(out, "could not register Giteon") {
		t.Errorf("control: the change was not refused: %v: %s", err, out)
	}
	out, err = script("backup.sh", nil)
	must(t, out, err)
	if after := container(); !strings.Contains(after, "healthy") {
		t.Errorf("after a backup, giteond is %s", after)
	}
	give(string(good))
	up()
	if sameID, other := client(); sameID != id || other == secret {
		t.Errorf("after the repair: same id %v, same secret %v", sameID == id, other == secret)
	}

	// After a break-in, no account of Giteon's own may stay: not the one from before, and not one that has another address
	// now. Eve, an administrator, tries to keep the first by adding it to her organization. A backup has just stopped
	// the forge.
	api := func(method, path, body string) string {
		t.Helper()
		cmd := exec.Command("docker", "--context", env.dockerContext, "exec", "-i", project+"-forgejo-1", "curl", "-sS", "--fail-with-body", "-X", method,
			"-H", "Authorization: token "+eve, "-H", "Content-Type: application/json", "--data", body, "http://127.0.0.1:3000/api/v1"+path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, out)
		}
		return string(out)
	}
	api("POST", "/orgs", `{"username":"trap"}`)
	var team struct{ ID int }
	if err := json.Unmarshal([]byte(api("POST", "/orgs/trap/teams", `{"name":"held","permission":"read","units":["repo.code"]}`)), &team); err != nil {
		t.Fatal(err)
	}
	member := fmt.Sprintf("/teams/%d/members/giteon", team.ID)
	api("PUT", member, "")
	api("PATCH", "/admin/users/giteon-app", `{"source_id":0,"login_name":"","email":"moved@example.invalid"}`)
	api("PATCH", "/admin/users/giteon-agents", `{"source_id":0,"login_name":"","email":"moved-too@example.invalid"}`)
	if list := users("list"); strings.Count(list, "@giteond.invalid") != 1 || strings.Count(list, "@example.invalid") != 3 {
		t.Fatalf("control: giteon-app and giteon-agents have other addresses, and giteon has not:\n%s", list)
	}
	out, err = env.docker(t, "stop", project+"-forgejo-1")
	must(t, out, err)
	account := []string{"GITEON_FORGE_ACCOUNT=giteon-app"}
	if out, err := script("lab.sh", account, "sign-out-everybody", "--yes"); err == nil || !strings.Contains(out, "does not delete giteon, which") {
		t.Errorf("with an account that the forge keeps: %v: %s", err, out)
	}
	if out, err := env.docker(t, "inspect", "--format", "{{.State.Running}}", project+"-giteond-1"); strings.TrimSpace(must(t, out, err)) != "false" {
		t.Errorf("giteond still uses the old registration")
	}
	api("DELETE", member, "")
	out, err = script("lab.sh", account, "sign-out-everybody", "--yes")
	must(t, out, err)
	if list := users("list"); strings.Contains(list, " giteon ") || strings.Contains(list, " giteon-agents ") || strings.Count(list, "@giteond.invalid") != 2 || !strings.Contains(list, " eve ") {
		t.Errorf("the forge has these accounts, want a new giteon-app, a new giteon-app-agents and Eve:\n%s", list)
	}
	writer("giteon-app-agents")
	if other, _ := client(); other == id {
		t.Error("the old registration is still in use")
	}
	id, _ = client()

	// A new forge finds the folder of an earlier one.
	out, err = script("lab.sh", nil, "destroy", "--yes")
	must(t, out, err)
	if _, err := os.Stat(token); err != nil {
		t.Error("destroy deleted a secret, which may belong to another installation")
	}
	up()
	if other, _ := client(); other == id {
		t.Error("the registration is still the old forge's")
	}
}
