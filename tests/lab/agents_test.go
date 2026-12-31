//go:build lab

package lab

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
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

// ask sends JSON to Giteon: as the person of the browser, or with an agent's key and an empty browser.
func (b *browser) ask(t *testing.T, key, method, path string, body any, want int, schema string) map[string]any {
	t.Helper()
	var content io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		content = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, env.url(env.giteonHost)+"/api/v1"+path, content)
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := b.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, want, raw)
	}
	answer := map[string]any{}
	if len(raw) > 0 {
		if want >= 400 {
			schema = apitest.Error
		}
		apitest.Load(t).Check(t, schema, string(raw))
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
	}
	return answer
}

// withKey asks Giteon which agent has this key.
func (b *browser) withKey(t *testing.T, key string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", env.url(env.giteonHost)+"/api/v1/agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := b.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// newAdmin makes a site administrator. The forge lets one do something only with a second factor.
func (l *lab) newAdmin(t *testing.T) *user {
	t.Helper()
	u := &user{name: "root-" + randomHex(4), password: randomHex(16), home: t.TempDir()}
	l.forgejo(t, "admin", "user", "create", "--admin", "--username", u.name, "--password", u.password, "--email", u.name+"@example.invalid", "--must-change-password=false")
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "--context", l.dockerContext, "exec", l.container("forgejo"), "forgejo", "-c", "/run/forgejo/app.ini",
			"admin", "user", "delete", "--username", u.name).CombinedOutput(); err != nil {
			t.Errorf("could not delete the administrator %s: %s", u.name, out)
		}
	})
	b := &browser{Client: l.webClient(t, u)}
	enroll := l.url(l.gitHost) + "/user/settings/security/two_factor/enroll"
	status, _, page := b.visit(t, "GET", enroll, nil)
	found := regexp.MustCompile(`\b[A-Z2-7]{26,}\b`).FindString(page)
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(found)
	if err != nil || len(secret) == 0 {
		t.Fatalf("the page for a second factor = %d, without a secret: %v", status, err)
	}
	mac := hmac.New(sha1.New, secret)
	_ = binary.Write(mac, binary.BigEndian, time.Now().Unix()/30)
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 15
	code := fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[at:at+4])&0x7fffffff%1_000_000)
	if status, to, page := b.visit(t, "POST", enroll, url.Values{"passcode": {code}}); status != http.StatusSeeOther {
		t.Fatalf("a second factor = %d to %q: %.300s", status, to, page)
	}
	u.token = strings.TrimSpace(l.forgejo(t, "admin", "user", "generate-access-token", "--raw", "--username", u.name, "--token-name", "lab", "--scopes", "write:admin"))
	return u
}

// GIT-040: an agent works in a repository for a person, and only through Giteon.
func TestAgents(t *testing.T) {
	bob, alice := env.newUser(t, "bob"), env.newUser(t, "alice")
	repo, dir := env.newRepo(t, alice, "shared")
	hidden, _ := env.newRepo(t, alice, "hidden")
	number := func(name string) int64 {
		var made struct{ ID int64 }
		env.api(t, alice, "GET", "/repos/"+name, nil, http.StatusOK, &made)
		return made.ID
	}
	id, hiddenID := number(repo), number(hidden)
	may := func(permission string) {
		t.Helper()
		env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+bob.name, map[string]any{"permission": permission}, http.StatusNoContent, nil)
	}
	may("read")
	a, b, nobody := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob), &browser{Client: env.client()}

	name := "agent-" + randomHex(4)
	made := b.ask(t, "", "POST", "/agents", map[string]string{"name": name}, http.StatusCreated, apitest.Key)
	key, agent := made["key"].(string), made["agent"].(map[string]any)["id"].(string)
	access := fmt.Sprintf("/repos/%d/agents/%s", id, agent)
	until := map[string]any{"until": time.Now().Add(time.Hour)}
	writer := func(want int) {
		t.Helper()
		if status, body := env.do(t, alice, "GET", "/api/v1/repos/"+repo+"/collaborators/giteon-agents", nil); status != want {
			t.Errorf("whether Giteon's account for agents may write = %d %s, want %d", status, body, want)
		}
	}
	b.ask(t, "", "PUT", access, until, http.StatusForbidden, "")
	a.ask(t, "", "PUT", access, until, http.StatusForbidden, "") // Bob may only read
	writer(http.StatusNotFound)
	may("write")
	a.ask(t, "", "PUT", access, until, http.StatusOK, apitest.Access)
	writer(http.StatusNoContent)

	nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(hiddenID)}, http.StatusForbidden, "")
	lease := nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(id)}, http.StatusCreated, apitest.Lease)
	token, address := lease["token"].(string), lease["clone_url"].(string)
	vars := append(env.gitEnv(t, nil), "LEASE="+token, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper",
		`GIT_CONFIG_VALUE_0=!f() { echo username=agent; echo "password=$LEASE"; }; f`)
	git := func(dir string, args ...string) (string, error) {
		t.Helper()
		return run(t, dir, vars, "git", args...)
	}
	mustGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		return strings.TrimSpace(must(t, out, err))
	}
	work := filepath.Join(t.TempDir(), "work")
	mustGit("", "clone", "-q", address, work)
	branch := lease["branches"].(string) + "large"

	t.Run("it pushes to its own branches", func(t *testing.T) {
		large := make([]byte, 5<<20) // more than Git sends in one piece
		_, _ = rand.Read(large)
		if err := os.WriteFile(filepath.Join(work, "large"), large, 0o600); err != nil {
			t.Fatal(err)
		}
		mustGit(work, "add", "large")
		mustGit(work, "commit", "-q", "-m", "large")
		mustGit(work, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
		env.waitForBranch(t, alice, repo, branch, mustGit(work, "rev-parse", "HEAD"))
		mustGit(work, "commit", "-q", "--amend", "-m", "other")
		mustGit(work, "push", "-q", "--force", "origin", "HEAD:refs/heads/"+branch)
		env.waitForBranch(t, alice, repo, branch, mustGit(work, "rev-parse", "HEAD"))
		for _, version := range []string{"0", "2"} {
			if out := mustGit(work, "-c", "protocol.version="+version, "ls-remote", "origin", "refs/heads/"+branch); !strings.Contains(out, branch) {
				t.Errorf("version %s of the protocol: %s", version, out)
			}
			mustGit(t.TempDir(), "-c", "protocol.version="+version, "clone", "-q", "--depth", "1", "--branch", branch, address, "x")
		}
	})

	t.Run("it can change nothing else", func(t *testing.T) {
		for _, ref := range []string{"refs/heads/main", "refs/heads/agents/other/x", "refs/tags/v1", "refs/for/main/topic", "refs/notes/x"} {
			out, err := git(work, "push", "origin", "HEAD:"+ref)
			gitRefused(t, "a push to "+ref, "this agent may only change branches that begin with agents/"+name+"/", out, err)
		}
		out, err := git(work, "push", "-o", "ci.skip", "origin", "HEAD:refs/heads/"+branch+"-2") // a new branch, or Git has nothing to send
		gitRefused(t, "a push option", "push options are not allowed here", out, err)
		env.mustGit(t, alice, dir, "push", "-q", "origin", "main:refs/tags/v1") // control: the forge takes it from Alice
		if status, _, body := nobody.visit(t, "POST", address+"/info/lfs/objects/batch", nil); status != http.StatusNotFound || !strings.Contains(body, "LFS") {
			t.Errorf("large files = %d %s", status, body)
		}
	})

	t.Run("the forge knows neither its key nor its lease", func(t *testing.T) {
		try := func(secret string, want int) {
			t.Helper()
			for path, method := range map[string]string{
				"/api/v1/repos/" + repo: "GET", "/" + repo + ".git/info/refs?service=git-upload-pack": "GET", "/" + repo + ".git/info/refs?service=git-receive-pack": "GET",
				"/" + repo + "/raw/branch/main/README.md": "GET", "/v2/token": "GET", "/" + repo + ".git/info/lfs/objects/batch": "POST"} {
				for _, as := range []string{"giteon-agents", bob.name, alice.name} {
					status, body := env.send(t, method, path, map[string]any{"operation": "download", "objects": []any{}}, func(r *http.Request) {
						r.SetBasicAuth(as, secret)
						if method == "POST" {
							r.Header.Set("Accept", "application/vnd.git-lfs+json")
							r.Header.Set("Content-Type", "application/vnd.git-lfs+json")
						}
					})
					if (status == http.StatusOK) != (want == http.StatusOK) && as == alice.name || want != http.StatusOK && status < 300 {
						t.Errorf("%s %s as %s = %d %.200s, want %d", method, path, as, status, body, want)
					}
				}
			}
			for _, kind := range []string{"Bearer ", "token "} {
				if status, _ := env.send(t, "GET", "/api/v1/repos/"+repo, nil, func(r *http.Request) { r.Header.Set("Authorization", kind+secret) }); status != want {
					t.Errorf("the forge's API with %q = %d, want %d", kind, status, want)
				}
			}
		}
		try(alice.token, http.StatusOK)
		try(key, http.StatusUnauthorized)
		try(token, http.StatusUnauthorized)
	})

	t.Run("it loses the access together with its owner", func(t *testing.T) {
		works := func(reason string) {
			t.Helper()
			out, err := git(work, "ls-remote", "origin", "refs/heads/main")
			if reason != "" {
				gitRefused(t, "its owner lost the right", reason, out, err)
			} else {
				must(t, out, err)
			}
		}
		works("")
		may("read")
		works("owner may not write")
		may("write")
		works("")
		root := env.newAdmin(t)
		lock := func(locked bool) {
			t.Helper()
			env.api(t, root, "PATCH", "/admin/users/"+bob.name, map[string]any{"source_id": 0, "login_name": "", "prohibit_login": locked}, http.StatusOK, nil)
		}
		lock(true)
		works("owner may not write")
		lock(false)
		works("")
		if status, _, _ := b.visit(t, "POST", env.url(env.giteonHost)+"/auth/logout", url.Values{}); status != http.StatusSeeOther {
			t.Fatalf("signing out = %d", status)
		}
		b.giteon(t, "/api/v1/me", http.StatusUnauthorized)
		works("") // the page says so
		b = env.giteonBrowser(t, bob)
		b.withdraw(t)
		works("owner has to sign in")
		if status, body, _ := b.signInToGiteon(t, true); status != http.StatusSeeOther {
			t.Fatalf("signing in again = %d %s", status, body)
		}
		works("")
	})

	t.Run("a team that may only write issues", func(t *testing.T) {
		org := "org-" + randomHex(4)
		owner := &user{name: alice.name, token: strings.TrimSpace(env.forgejo(t, "admin", "user", "generate-access-token", "--raw",
			"--username", alice.name, "--token-name", "organizations", "--scopes", "write:organization,write:repository"))}
		env.api(t, owner, "POST", "/orgs", map[string]any{"username": org, "visibility": "private"}, http.StatusCreated, nil)
		var project, team struct{ ID int64 }
		env.api(t, owner, "POST", "/orgs/"+org+"/repos", map[string]any{"name": "project", "private": true, "auto_init": true}, http.StatusCreated, &project)
		units := func(code string) map[string]any {
			return map[string]any{"name": "helpers", "includes_all_repositories": true, "units_map": map[string]string{"repo.code": code, "repo.issues": "write"}}
		}
		env.api(t, owner, "POST", "/orgs/"+org+"/teams", units("read"), http.StatusCreated, &team)
		env.api(t, owner, "PUT", fmt.Sprintf("/teams/%d/members/%s", team.ID, bob.name), nil, http.StatusNoContent, nil)
		place := fmt.Sprintf("/repos/%d/agents/%s", project.ID, agent)
		a.ask(t, "", "PUT", place, until, http.StatusForbidden, "")
		env.api(t, owner, "PATCH", fmt.Sprintf("/teams/%d", team.ID), units("write"), http.StatusOK, nil)
		a.ask(t, "", "PUT", place, until, http.StatusOK, apitest.Access)
		env.api(t, owner, "DELETE", "/repos/"+org+"/project", nil, http.StatusNoContent, nil)
		env.api(t, owner, "DELETE", "/orgs/"+org, nil, http.StatusNoContent, nil)
	})

	a.ask(t, "", "DELETE", access, nil, http.StatusNoContent, "")
	writer(http.StatusNotFound)
	out, err := git(work, "ls-remote", "origin")
	gitRefused(t, "after its time in the repository", "This lease is not valid", out, err)
	for _, service := range []string{"giteond", "forgejo", "traefik"} {
		out, err := env.docker(t, "logs", "--since", "10m", env.container(service))
		if must(t, out, err); strings.Contains(out, key) || strings.Contains(out, token) {
			t.Errorf("the log of %s has the key or the lease", service)
		}
	}
}
