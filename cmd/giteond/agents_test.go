package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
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

	"github.com/amiriteorg/giteon/internal/apitest"
)

// serveGit gives the fake forge real repositories, number 1 and 2, with Git's own server. Like Forgejo, it knows an
// account by its token, and refuses main and hidden refs.
func (s *server) serveGit(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	for n := range 2 {
		dir := filepath.Join(root, "owner", fmt.Sprintf("repo-%d.git", n+1))
		git(t, root, nil, "init", "-q", "--bare", "-b", "main", dir)
		git(t, dir, nil, "config", "http.receivepack", "true")
		git(t, dir, nil, "config", "receive.advertisePushOptions", "true")
		work := t.TempDir()
		git(t, work, nil, "init", "-q", "-b", "main")
		git(t, work, nil, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("first of %d", n+1))
		git(t, work, nil, "push", "-q", dir, "main")
		s.forge.push(int64(n+1), "refs/heads/main", "a1")
	}
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: path, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null"},
		InheritEnv: []string{"PATH"}, Stderr: io.Discard}
	s.forge.set(func() {
		s.forge.git = func(w http.ResponseWriter, r *http.Request) {
			name, token, _ := r.BasicAuth()
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(strings.Split(r.URL.Path, "/")[2], "repo-"), ".git"), 10, 64)
			known := false
			s.forge.set(func() {
				user := s.forge.access[token]
				known = user != 0 && s.forge.users[user] == name && slices.Contains(s.forge.members[id], user)
			})
			if !known {
				http.Error(w, "secret detail", http.StatusUnauthorized)
				return
			}
			// CGI wants to know the length before it begins.
			if r.ContentLength < 0 {
				all, err := io.ReadAll(r.Body)
				if err != nil {
					return
				}
				r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(all)), int64(len(all))
				r.TransferEncoding = nil
			}
			b := *backend
			b.Env = append(slices.Clone(b.Env), "GIT_PROTOCOL="+r.Header.Get("Git-Protocol"))
			b.ServeHTTP(w, r)
		}
	})
	return root
}

// tryGit runs Git without the settings of whoever runs the tests.
func tryGit(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func git(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := tryGit(t, dir, env, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(out)
}

// gitEnv has Git trust the test's server, and use a lease as the documentation says.
func (s *server) gitEnv(t *testing.T, lease string) []string {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"GIT_SSL_CAINFO=" + ca, "LEASE=" + lease, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper",
		`GIT_CONFIG_VALUE_0=!f() { echo username=agent; echo "password=$LEASE"; }; f`}
}

// call sends JSON and checks the answer's status and form.
func (s *server) call(t *testing.T, c *http.Client, method, path, body string, status int, form string, change ...func(*http.Request)) string {
	t.Helper()
	res, got := s.request(t, c, method, path, append(change, func(r *http.Request) {
		if body != "" {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			r.Header.Set("Content-Type", "application/json")
		}
	})...)
	if res.StatusCode != status {
		t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, res.StatusCode, got, status)
	}
	if status >= 400 {
		form = apitest.Error
	}
	if form != "" {
		apitest.Load(t).Check(t, form, got)
	}
	return got
}

func withKey(key string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }
}

func in(d time.Duration) string { return `{"until": "` + time.Now().Add(d).Format(time.RFC3339) + `"}` }

func field(t *testing.T, body, name string) string {
	t.Helper()
	var all map[string]any
	if err := json.Unmarshal([]byte(body), &all); err != nil {
		t.Fatal(err)
	}
	for _, part := range strings.Split(name, ".") {
		if inner, ok := all[part].(map[string]any); ok {
			all = inner
			continue
		}
		return fmt.Sprint(all[part])
	}
	return ""
}

func (s *server) newAgent(t *testing.T, c *http.Client, name string) (id, key string) {
	t.Helper()
	body := s.call(t, c, "POST", "/api/v1/agents", `{"name": "`+name+`"}`, 201, apitest.Key)
	return field(t, body, "agent.id"), field(t, body, "key")
}

func (s *server) lease(t *testing.T, key string, repository int) (token, address string) {
	t.Helper()
	body := s.call(t, s.browser(t), "POST", "/api/v1/leases", fmt.Sprintf(`{"repository": "%d"}`, repository), 201, apitest.Lease, withKey(key))
	return field(t, body, "token"), field(t, body, "clone_url")
}

func TestAgentPushes(t *testing.T) {
	s := newServer(t)
	root := s.serveGit(t)
	c := s.signIn(t, alice)
	id, key := s.newAgent(t, c, "fixer")
	s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	token, address := s.lease(t, key, 1)
	env, dir, bare := s.gitEnv(t, token), t.TempDir(), filepath.Join(root, "owner/repo-1.git")
	git(t, dir, env, "clone", "-q", address, "work")
	work := filepath.Join(dir, "work")
	if got := git(t, work, env, "log", "-1", "--format=%s"); got != "first of 1" {
		t.Fatalf("cloned %q", got)
	}
	refs := func() string {
		return git(t, bare, nil, "for-each-ref", "--format=%(refname) %(objectname)")
	}

	// More than the API takes, and more than Git sends in one piece.
	random := make([]byte, 5<<20)
	_, _ = rand.Read(random)
	if err := os.WriteFile(filepath.Join(work, "large"), random, 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, work, env, "add", "large")
	git(t, work, env, "commit", "-q", "-m", "large")
	git(t, work, env, "push", "-q", "origin", "HEAD:refs/heads/agents/fixer/one", "HEAD:refs/heads/agents/fixer/deep/two")
	head := git(t, work, env, "rev-parse", "HEAD")
	if got := refs(); !strings.Contains(got, "refs/heads/agents/fixer/one "+head) || !strings.Contains(got, "refs/heads/agents/fixer/deep/two "+head) {
		t.Fatalf("after the push: %s", got)
	}
	git(t, work, env, "commit", "-q", "--amend", "-m", "other")
	git(t, work, env, "push", "-q", "--force", "origin", "HEAD:refs/heads/agents/fixer/one", ":refs/heads/agents/fixer/deep/two")
	head = git(t, work, env, "rev-parse", "HEAD")
	before := refs()
	if !strings.Contains(before, "refs/heads/agents/fixer/one "+head) || strings.Contains(before, "two") {
		t.Fatalf("after changing and deleting: %s", before)
	}
	git(t, dir, env, "clone", "-q", "--depth", "1", "--branch", "agents/fixer/one", address, "again")
	if got := git(t, filepath.Join(dir, "again"), env, "rev-parse", "HEAD"); got != head {
		t.Errorf("cloned %s, want %s", got, head)
	}

	// Git's own server would take every one of these.
	for _, args := range [][]string{
		{"HEAD:refs/heads/main"}, {":refs/heads/main"}, {"HEAD:refs/heads/agents/other/one"}, {"HEAD:refs/heads/agents/fixer"}, {"HEAD:refs/heads/agents/fixers/one"},
		{"HEAD:refs/tags/v1"}, {"HEAD:refs/for/main/topic"}, {"HEAD:refs/notes/commits"}, {"HEAD:refs/agents/fixer/one"},
		{"HEAD:refs/heads/agents/fixer/three", "HEAD:refs/heads/main"}, {"--mirror"},
	} {
		out, err := tryGit(t, work, env, append([]string{"push", "origin"}, args...)...)
		if err == nil || !strings.Contains(out, "this agent may only change branches that begin with agents/fixer/") {
			t.Errorf("push %v = %v: %s", args, err, out)
		}
	}
	if out, err := tryGit(t, work, env, "push", "-o", "ci.skip", "origin", "HEAD:refs/heads/agents/fixer/three"); err == nil || !strings.Contains(out, "push options are not allowed here") {
		t.Errorf("with a push option = %v: %s", err, out)
	}
	if after := refs(); after != before {
		t.Errorf("a refused push has changed something: %s", after)
	}
	if out, err := tryGit(t, work, env, "push", bare, "HEAD:refs/tags/v1"); err != nil {
		t.Errorf("control: without Giteon: %s", out)
	}
	if log := s.log.take(); strings.Contains(log, token) || strings.Contains(log, key) || strings.Contains(log, writerToken) || !strings.Contains(log, `"msg":"push"`) {
		t.Errorf("the log has a secret, or no push:\n%s", log)
	}
}

// Everything that ends a lease works at the next request.
func TestLeaseEnds(t *testing.T) {
	s := newServer(t)
	s.serveGit(t)
	a := s.signIn(t, alice)
	ask := func(user, password, repository string) (int, string) {
		t.Helper()
		res, body := s.request(t, s.browser(t), "GET", "/git/"+repository+".git/info/refs?service=git-upload-pack", func(r *http.Request) {
			if password != "" {
				r.SetBasicAuth(user, password)
			}
		})
		if res.StatusCode == 401 != (res.Header.Get("WWW-Authenticate") != "") {
			t.Errorf("%d with WWW-Authenticate %q", res.StatusCode, res.Header.Get("WWW-Authenticate"))
		}
		return res.StatusCode, body
	}
	for name, tc := range map[string]struct {
		end    func(t *testing.T, id, key, token string)
		status int
		reason string
	}{
		"control":                            {func(*testing.T, string, string, string) {}, 200, "git-upload-pack"},
		"the hour is over":                   {func(t *testing.T, _, _, _ string) { s.exec(t, "UPDATE leases SET expires_at = now()") }, 401, "not valid"},
		"the time in the repository is over": {func(t *testing.T, _, _, _ string) { s.exec(t, "UPDATE agent_access SET expires_at = now()") }, 401, "not valid"},
		"an administrator ends it":           {func(t *testing.T, id, _, _ string) { s.call(t, a, "DELETE", "/api/v1/repos/1/agents/"+id, "", 204, "") }, 401, "not valid"},
		"a new key": {func(t *testing.T, id, _, _ string) {
			s.call(t, a, "POST", "/api/v1/agents/"+id+"/key", "", 200, apitest.Key)
		}, 401, "not valid"},
		"the agent is removed": {func(t *testing.T, id, _, _ string) { s.call(t, a, "DELETE", "/api/v1/agents/"+id, "", 204, "") }, 401, "not valid"},
		"its owner may only read": {func(*testing.T, string, string, string) {
			s.forge.set(func() { s.forge.members[1] = []int64{bob, alice, writer} })
		}, 403, "owner may not write"},
		"its owner is gone": {func(*testing.T, string, string, string) {
			s.forge.set(func() { s.forge.members[1] = []int64{bob, writer} })
		}, 403, "owner may not write"},
		"its owner's account is locked": {func(*testing.T, string, string, string) {
			s.forge.set(func() { s.forge.locked = alice })
		}, 403, "owner may not write"},
		"its owner has withdrawn their consent": {func(*testing.T, string, string, string) {
			s.forge.withdraw(alice)
		}, 403, "owner has to sign in"},
		"control: its owner signs out": {func(t *testing.T, _, _, _ string) {
			if res, _ := s.request(t, a, "POST", "/auth/logout"); res.StatusCode != 303 {
				t.Fatalf("signing out = %d", res.StatusCode)
			}
			s.call(t, a, "GET", "/api/v1/me", "", 401, "")
			if err := s.people.Sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.exec(t, "UPDATE grants SET access_expires_at = now()") // and an hour passes
		}, 200, "git-upload-pack"},
		"Giteon's account is gone": {func(*testing.T, string, string, string) {
			s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
		}, 403, "administrator of it can let them in again"},
		"Giteon's account may only read": {func(*testing.T, string, string, string) {
			s.forge.set(func() { s.forge.weak = writer })
		}, 403, "administrator of it can let them in again"},
		"the forge is away": {func(*testing.T, string, string, string) { s.forge.set(func() { s.forge.status = 500 }) }, 503, "does not answer"},
		"another key for the database": {func(t *testing.T, _, _, _ string) {
			s.config.TokenKey = bytes.Repeat([]byte{9}, 32)
			s.restart(t)
		}, 401, "not valid"},
	} {
		t.Run(name, func(t *testing.T) {
			s.config.TokenKey = bytes.Repeat([]byte{7}, 32)
			s.restart(t)
			s.forge.set(func() {
				s.forge.members[1], s.forge.status, s.forge.locked, s.forge.weak = []int64{alice, bob}, 0, 0, 0
			})
			a = s.signIn(t, alice)
			id, key := s.newAgent(t, a, "agent-"+strings.ToLower(regexp.MustCompile(`[^a-zA-Z]+`).ReplaceAllString(name, "-")))
			s.call(t, a, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
			token, _ := s.lease(t, key, 1)
			if status, body := ask("agent", token, "1"); status != 200 {
				t.Fatalf("control, before: %d %s", status, body)
			}
			tc.end(t, id, key, token)
			status, body := ask("agent", token, "1")
			if status != tc.status || !strings.Contains(body, tc.reason) || strings.Contains(body, "secret detail") {
				t.Errorf("= %d %s, want %d with %q", status, body, tc.status, tc.reason)
			}
		})
	}

	// The right thing at the wrong place.
	s.config.TokenKey = bytes.Repeat([]byte{7}, 32)
	s.restart(t)
	s.forge.set(func() {
		s.forge.members[1], s.forge.status, s.forge.locked, s.forge.weak = []int64{alice, bob}, 0, 0, 0
	})
	a = s.signIn(t, alice)
	id, key := s.newAgent(t, a, "places")
	s.call(t, a, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	s.call(t, a, "PUT", "/api/v1/repos/2/agents/"+id, in(time.Hour), 200, apitest.Access)
	token, _ := s.lease(t, key, 1)
	for name, tc := range map[string]struct {
		password, repository string
		status               int
		reason               string
	}{
		"control":                         {token, "1", 200, "git-upload-pack"},
		"another repository of the agent": {token, "2", 403, "for another repository"},
		"a repository that isn't there":   {token, "99", 403, "for another repository"},
		"the key instead of a lease":      {key, "1", 401, "not valid"},
		"nothing":                         {"", "1", 401, "Use a lease"},
		"made up":                         {"giteon_lease_" + strings.Repeat("a", 52), "1", 401, "not valid"},
		"no number":                       {token, "x", 404, "no repository"},
	} {
		if status, body := ask("agent", tc.password, tc.repository); status != tc.status || !strings.Contains(body, tc.reason) {
			t.Errorf("%s = %d %s, want %d with %q", name, status, body, tc.status, tc.reason)
		}
	}
	for path, method := range map[string]string{"/api/v1/agent": "GET", "/api/v1/leases": "POST"} {
		s.call(t, s.browser(t), method, path, `{"repository": "1"}`, 401, "", withKey(token))
		s.call(t, a, method, path, `{"repository": "1"}`, 401, "") // a person's session isn't an agent
	}
	for _, path := range []string{"/api/v1/me", "/api/v1/repos/1", "/api/v1/agents"} {
		s.call(t, s.browser(t), "GET", path, "", 401, "", withKey(key))
		s.call(t, s.browser(t), "GET", path, "", 401, "", withKey(token))
	}
	// The forge knows none of them.
	for _, secret := range []string{key, token} {
		for _, address := range []string{"/api/v1/user", "/owner/repo-1.git/info/refs?service=git-upload-pack"} {
			for _, authorization := range []string{"Bearer " + secret, "Basic " + base64.StdEncoding.EncodeToString([]byte("giteon-agents:"+secret))} {
				if res, body := s.request(t, s.browser(t), "GET", s.forge.URL+address, func(r *http.Request) { r.Header.Set("Authorization", authorization) }); res.StatusCode != 401 {
					t.Errorf("the forge at %s = %d %s", address, res.StatusCode, body)
				}
			}
		}
	}
}

func TestAgentsAPI(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	s.forge.set(func() { s.forge.members[3], s.forge.members[4] = []int64{alice, bob}, []int64{alice, bob} })
	covered := map[string]bool{}
	do := func(who any, method, path, operation, body string, status int, form, contains string) string {
		t.Helper()
		covered[operation] = true
		var got string
		if key, ok := who.(string); ok {
			got = s.call(t, s.browser(t), method, path, body, status, form, withKey(key))
		} else {
			got = s.call(t, who.(*http.Client), method, path, body, status, form)
		}
		if !strings.Contains(got, contains) {
			t.Errorf("%s %s = %s, without %q", method, path, got, contains)
		}
		return got
	}
	do(a, "GET", "/api/v1/agents", "/api/v1/agents", "", 200, apitest.Agents, `{"agents":[]}`)
	id, key := s.newAgent(t, a, "fixer")
	hers, _ := s.newAgent(t, b, "bobs-agent")
	for _, name := range []string{"", "a", "Fixer", "fix er", "-fixer", "fixer-", "fix--er", "fix/er", "..", "fixér", strings.Repeat("a", 41)} {
		do(a, "POST", "/api/v1/agents", "/api/v1/agents", `{"name": "`+name+`"}`, 400, "", "small letters")
	}
	do(a, "POST", "/api/v1/agents", "/api/v1/agents", `{"name": "x1", "owner": "8"}`, 400, "", "invalid_request")
	do(b, "POST", "/api/v1/agents", "/api/v1/agents", `{"name": "fixer"}`, 409, "", "name_taken")

	// Only its owner manages an agent.
	do(b, "POST", "/api/v1/agents/"+id+"/key", "/api/v1/agents/{agent}/key", "", 404, "", "not_found")
	do(b, "DELETE", "/api/v1/agents/"+id, "/api/v1/agents/{agent}", "", 404, "", "not_found")
	do(key, "GET", "/api/v1/agent", "/api/v1/agent", "", 200, apitest.Agent, `"branches":"agents/fixer/"`)

	// Only an administrator lets one in, and only one whose owner may write.
	const access = "/api/v1/repos/{id}/agents/{agent}"
	do(a, "PUT", "/api/v1/repos/6/agents/"+id, access, in(time.Hour), 404, "", "not_found")
	do(b, "PUT", "/api/v1/repos/4/agents/"+hers, access, in(time.Hour), 403, "", "forbidden")
	do(a, "PUT", "/api/v1/repos/3/agents/"+hers, access, in(time.Hour), 403, "", "owner may not write")
	if slices.Contains(s.forge.members[3], writer) || slices.Contains(s.forge.members[4], writer) || s.count(t, "agent_access") != 0 {
		t.Error("a refused request has changed something")
	}
	for name, body := range map[string]string{"past": in(-time.Minute), "too late": in(91 * 24 * time.Hour), "missing": "{}", "no time": `{"until": "soon"}`} {
		if got := do(a, "PUT", "/api/v1/repos/4/agents/"+hers, access, body, 400, "", "invalid_request"); got == "" {
			t.Error(name)
		}
	}
	do(a, "PUT", "/api/v1/repos/4/agents/999", access, in(time.Hour), 404, "", "no such agent")
	do(a, "PUT", "/api/v1/repos/4/agents/"+hers, access, in(time.Hour), 200, apitest.Access, `"id":"4"`)
	do(a, "PUT", "/api/v1/repos/4/agents/"+id, access, in(time.Hour), 200, apitest.Access, `"id":"4"`)
	do(a, "PUT", "/api/v1/repos/4/agents/"+id, access, in(2*time.Hour), 200, apitest.Access, `"id":"4"`)
	do(b, "GET", "/api/v1/repos/4/agents", "/api/v1/repos/{id}/agents", "", 200, apitest.AgentsIn, `"name":"bobs-agent","owner":"bob"`)
	do(a, "GET", "/api/v1/agents", "/api/v1/agents", "", 200, apitest.Agents, `"repositories":[{"id":"4"`)
	if body := do(b, "GET", "/api/v1/agents", "/api/v1/agents", "", 200, apitest.Agents, `"name":"bobs-agent"`); strings.Contains(body, "fixer") {
		t.Errorf("bob sees alice's agent: %s", body)
	}

	do(key, "POST", "/api/v1/leases", "/api/v1/leases", `{"repository": "4"}`, 201, apitest.Lease, `"clone_url":"`+s.URL+`/git/4.git"`)
	for _, other := range []string{"3", "6", "99"} { // hers, bob's, and nobody's: the same answer
		do(key, "POST", "/api/v1/leases", "/api/v1/leases", `{"repository": "`+other+`"}`, 403, "", "The agent may not work in this repository.")
	}
	do(key, "POST", "/api/v1/leases", "/api/v1/leases", `{"repository": "x"}`, 400, "", "invalid_request")

	// Somebody who can see a repository, but not its code, learns nothing about its agents.
	s.forge.set(func() { s.forge.members[5] = []int64{alice, bob} })
	do(b, "GET", "/api/v1/repos/5/agents", "/api/v1/repos/{id}/agents", "", 403, "", "forbidden")
	do(a, "GET", "/api/v1/repos/5/agents", "/api/v1/repos/{id}/agents", "", 200, apitest.AgentsIn, `{"agents":[]}`)

	// The agent's owner may end it, and an administrator too. Others not.
	do(a, "DELETE", "/api/v1/repos/4/agents/"+hers, access, "", 204, "", "")
	if !slices.Contains(s.forge.members[4], writer) {
		t.Error("alice's agent has lost the repository together with bob's")
	}
	do(a, "PUT", "/api/v1/repos/4/agents/"+hers, access, in(time.Hour), 200, apitest.Access, `"id":"4"`)
	do(b, "DELETE", "/api/v1/repos/4/agents/"+id, access, "", 404, "", "not_found")
	do(b, "DELETE", "/api/v1/repos/4/agents/"+hers, access, "", 204, "", "")
	if !slices.Contains(s.forge.members[4], writer) {
		t.Error("the other agent has lost the repository")
	}
	do(a, "DELETE", "/api/v1/repos/4/agents/"+id, access, "", 204, "", "")
	if slices.Contains(s.forge.members[4], writer) {
		t.Error("the repository is still shared, without any agent")
	}
	do(a, "DELETE", "/api/v1/repos/4/agents/"+id, access, "", 404, "", "not_found")

	// The name of a removed agent stays taken, and its key ends.
	do(a, "DELETE", "/api/v1/agents/"+id, "/api/v1/agents/{agent}", "", 204, "", "")
	do(key, "GET", "/api/v1/agent", "/api/v1/agent", "", 401, "", "key of an agent")
	do(a, "POST", "/api/v1/agents", "/api/v1/agents", `{"name": "fixer"}`, 409, "", "name_taken")
	do(a, "PUT", "/api/v1/repos/4/agents/"+id, access, in(time.Hour), 404, "", "no such agent")

	for _, path := range apitest.Load(t).Paths {
		if (strings.Contains(path, "agent") || path == "/api/v1/leases") && !covered[path] {
			t.Errorf("no test for %s", path)
		}
	}
}

func TestAgentLimits(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	id, key := s.newAgent(t, c, "busy")
	s.exec(t, "INSERT INTO agents (name, owner_id, key_hash) SELECT 'x' || n, $1, sha256(n::text::bytea) FROM generate_series(1, 49) n", alice)
	s.call(t, c, "POST", "/api/v1/agents", `{"name": "one-more"}`, 429, "")
	s.exec(t, "UPDATE agents SET key_hash = NULL WHERE name = 'x7'")
	s.newAgent(t, c, "one-more")

	s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(30*time.Minute), 200, apitest.Access)
	body := s.call(t, s.browser(t), "POST", "/api/v1/leases", `{"repository": "1"}`, 201, apitest.Lease, withKey(key))
	if ends, err := time.Parse(time.RFC3339, field(t, body, "expires_at")); err != nil || time.Until(ends) > 30*time.Minute {
		t.Errorf("the lease outlives the access: %s", body)
	}
	s.exec(t, "INSERT INTO leases (id, agent_id, repository_id, expires_at) SELECT sha256(n::text::bytea), $1::text::bigint, 1, now() + interval '1 minute' FROM generate_series(1, 99) n", id)
	s.call(t, s.browser(t), "POST", "/api/v1/leases", `{"repository": "1"}`, 429, "", withKey(key))
	s.exec(t, "UPDATE leases SET expires_at = now()")
	s.exec(t, "UPDATE agent_access SET expires_at = now() + interval '1 hour'")
	s.lease(t, key, 1)
	if err := s.agents.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, "leases"); n != 1 {
		t.Errorf("%d leases are left", n)
	}
	s.exec(t, "UPDATE agent_access SET expires_at = now()")
	if err := s.agents.Sweep(t.Context()); err != nil || s.count(t, "leases")+s.count(t, "agent_access") != 0 {
		t.Errorf("something is left of an access that has ended: %v", err)
	}
}

// Whoever replaces a key must be sure that nothing made with the old one is left.
func TestNewKeyDuringALease(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	id, key := s.newAgent(t, c, "racer")
	s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	worked := 0
	for range 15 {
		var wg sync.WaitGroup
		var mu sync.Mutex
		for range 8 {
			wg.Go(func() {
				res, _ := s.request(t, s.browser(t), "POST", "/api/v1/leases", withKey(key), func(r *http.Request) {
					r.Body = io.NopCloser(strings.NewReader(`{"repository": "1"}`))
				})
				mu.Lock()
				defer mu.Unlock()
				if res.StatusCode == 201 {
					worked++
				}
			})
		}
		time.Sleep(4 * time.Millisecond)
		key = field(t, s.call(t, c, "POST", "/api/v1/agents/"+id+"/key", "", 200, apitest.Key), "key")
		wg.Wait()
		if n := s.count(t, "leases"); n != 0 {
			t.Fatalf("%d leases of the old key are left", n)
		}
	}
	if worked == 0 {
		t.Error("control: no lease was made in time")
	}
}

func TestAgentsPage(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	post := func(c *http.Client, path string, form url.Values, status int, contains string, change ...func(*http.Request)) string {
		t.Helper()
		res, body := s.request(t, c, "POST", path, append(change, func(r *http.Request) {
			r.Body = io.NopCloser(strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		})...)
		if res.StatusCode != status || !strings.Contains(body, contains) {
			t.Fatalf("POST %s = %d, want %d with %q: %s", path, res.StatusCode, status, contains, body)
		}
		return body
	}
	if body := s.want(t, a, "/agents", 200); !strings.Contains(body, "Add your first agent") {
		t.Errorf("the page without agents: %s", body)
	}
	if res, _ := s.request(t, s.browser(t), "GET", "/agents"); res.StatusCode != 303 || res.Header.Get("Location") != "/" {
		t.Errorf("without signing in = %d to %q", res.StatusCode, res.Header.Get("Location"))
	}
	post(a, "/agents", url.Values{"name": {"<b>"}}, 422, "&lt;b&gt;")
	post(a, "/agents", url.Values{"name": {"fixer"}}, 403, "", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if n := s.count(t, "agents"); n != 0 {
		t.Fatalf("%d agents after two refused forms", n)
	}
	body := post(a, "/agents", url.Values{"name": {"fixer"}}, 200, "The key of fixer")
	key := regexp.MustCompile(`giteon_agent_[a-z2-7]{52}`).FindString(body)
	s.call(t, s.browser(t), "GET", "/api/v1/agent", "", 200, apitest.Agent, withKey(key))
	if body := s.want(t, a, "/agents", 200); strings.Contains(body, "giteon_agent_") || !strings.Contains(body, "agents/fixer/") {
		t.Errorf("the page shows the key again, or not the agent: %s", body)
	}
	var id string
	if err := s.pool.QueryRow(t.Context(), "SELECT id::text FROM agents").Scan(&id); err != nil {
		t.Fatal(err)
	}
	place := url.Values{"repository": {"1"}, "days": {"90"}}
	post(b, "/agents/"+id+"/allow", place, 422, "Choose a repository")
	post(a, "/agents/"+id+"/allow", url.Values{"repository": {"1"}, "days": {"91"}}, 422, "for how long")
	post(a, "/agents/"+id+"/allow", place, 303, "")
	if body := s.want(t, a, "/agents", 200); !strings.Contains(body, "Stop it there") || !strings.Contains(body, "owner/repo-1</a> (number 1)") {
		t.Errorf("the page lacks the repository: %s", body)
	}
	s.lease(t, key, 1)
	s.forge.set(func() { s.forge.long = 1 })
	if body := s.want(t, a, "/agents", 200); !strings.Contains(body, "A repository that Giteon can't show you (number 1)") {
		t.Errorf("a repository with a long answer: %s", body)
	}
	s.forge.set(func() { s.forge.long = 0 })
	post(a, "/agents/"+id+"/disallow", url.Values{"repository": {"1"}}, 303, "")
	s.call(t, s.browser(t), "POST", "/api/v1/leases", `{"repository": "1"}`, 403, "", withKey(key))
	post(b, "/agents/"+id+"/key", nil, 422, "There is no such agent")
	post(a, "/agents/"+id+"/key", nil, 200, "The key of fixer")
	s.call(t, s.browser(t), "GET", "/api/v1/agent", "", 401, "", withKey(key))
	post(b, "/agents/"+id+"/remove", nil, 422, "There is no such agent")

	// Alice administrates a repository, and lets in an agent of Bob.
	s.forge.set(func() { s.forge.members[4] = []int64{alice, bob} })
	body = post(b, "/agents", url.Values{"name": {"bobs-agent"}}, 200, "The key of bobs-agent")
	key = regexp.MustCompile(`giteon_agent_[a-z2-7]{52}`).FindString(body)
	four, three := url.Values{"name": {"bobs-agent"}, "repository": {"4"}, "days": {"1"}}, url.Values{"name": {"bobs-agent"}, "repository": {"3"}, "days": {"1"}}
	post(b, "/agents/allow", four, 422, "Only an administrator")
	s.forge.set(func() { s.forge.members[3] = []int64{alice, bob} })
	post(a, "/agents/allow", three, 422, "owner can&#39;t write")
	post(a, "/agents/allow", url.Values{"name": {"nobodys"}, "repository": {"4"}, "days": {"1"}}, 422, "There is no such agent")
	if n := s.count(t, "agent_access"); n != 0 {
		t.Fatalf("%d agents were let in", n)
	}
	post(a, "/agents/allow", four, 303, "")
	s.lease(t, key, 4)
	const theirs = "bobs-agent of bob in "
	if body := s.want(t, a, "/agents", 200); !strings.Contains(body, theirs) {
		t.Errorf("alice doesn't see the agent that she let in: %s", body)
	}
	s.exec(t, "UPDATE agent_access SET allowed_by = 999") // another administrator
	if body := s.want(t, a, "/agents", 200); !strings.Contains(body, theirs) {
		t.Errorf("alice doesn't see an agent in her repository: %s", body)
	}
	if body := s.want(t, b, "/agents", 200); strings.Contains(body, theirs) || !strings.Contains(body, "Stop it there") {
		t.Errorf("bob's own agent: %s", body)
	}
	s.exec(t, "UPDATE agent_access SET allowed_by = $1", alice)
	s.forge.set(func() { s.forge.members[4] = []int64{bob, alice} })
	if body := s.want(t, a, "/agents", 200); strings.Contains(body, theirs) {
		t.Errorf("alice is no administrator any more, and can't stop it: %s", body)
	}
	s.forge.set(func() { s.forge.members[4] = []int64{alice, bob} })
	var other string
	if err := s.pool.QueryRow(t.Context(), "SELECT id::text FROM agents WHERE name = 'bobs-agent'").Scan(&other); err != nil {
		t.Fatal(err)
	}
	post(a, "/agents/"+other+"/disallow", url.Values{"repository": {"4"}}, 303, "")
	s.call(t, s.browser(t), "POST", "/api/v1/leases", `{"repository": "4"}`, 403, "", withKey(key))

	post(a, "/agents/"+id+"/remove", nil, 303, "")
	if body := s.want(t, a, "/agents", 200); strings.Contains(body, "agents/fixer/") {
		t.Errorf("the removed agent is still there: %s", body)
	}
}

// Giteon asks the forge as the agents' owners, so it keeps their sign-in for as long as an agent may work, and no longer.
func TestSignInOfAnAgentsOwner(t *testing.T) {
	s := newServer(t)
	grants := func(want int, when string) {
		t.Helper()
		if err := s.people.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := s.count(t, "grants"); n != want {
			t.Errorf("%s: %d sign-ins are kept, want %d", when, n, want)
		}
	}
	c := s.signIn(t, alice)
	id, _ := s.newAgent(t, c, "worker")
	s.request(t, c, "POST", "/auth/logout")
	grants(0, "signed out, and the agent may not work anywhere")

	c = s.signIn(t, alice)
	s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	s.request(t, c, "POST", "/auth/logout")
	grants(1, "signed out, and the agent may work")
	s.exec(t, "UPDATE agent_access SET expires_at = now()")
	grants(0, "the agent's time is over")

	c = s.signIn(t, alice)
	s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	s.exec(t, "UPDATE agent_access SET expires_at = now()")
	grants(1, "control: signed in, without an agent that may work")

	// Somebody else's agent, whose owner has never signed in here again.
	b := s.signIn(t, bob)
	s.forge.set(func() { s.forge.members[4] = []int64{alice, bob} })
	hers, _ := s.newAgent(t, b, "bobs-agent")
	s.request(t, b, "POST", "/auth/logout")
	if body := s.call(t, c, "PUT", "/api/v1/repos/4/agents/"+hers, in(time.Hour), 403, ""); !strings.Contains(body, "sign in to Giteon first") {
		t.Errorf("the reason is missing: %s", body)
	}
	s.signIn(t, bob)
	s.call(t, c, "PUT", "/api/v1/repos/4/agents/"+hers, in(time.Hour), 200, apitest.Access)
}

// giteond gives every request 30 seconds. A large repository over a slow line needs more, as long as something moves.
func TestSlowTransfer(t *testing.T) {
	s := newServer(t)
	root := s.serveGit(t)
	c := s.signIn(t, alice)
	id, key := s.newAgent(t, c, "patient")
	s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	token, _ := s.lease(t, key, 1)
	hurried := httptest.NewUnstartedServer(s.giteond)
	hurried.Config.ReadTimeout, hurried.Config.WriteTimeout = time.Second, time.Second
	hurried.Start()
	defer hurried.Close()

	bare := filepath.Join(root, "owner/repo-1.git")
	head := git(t, bare, nil, "rev-parse", "main")
	pack, err := exec.CommandContext(t.Context(), "git", "-C", bare, "pack-objects", "--stdout", "-q").Output() // without any object
	if err != nil {
		t.Fatal(err)
	}
	command := strings.Repeat("0", 40) + " " + head + " refs/heads/agents/patient/slow\x00report-status"
	body := fmt.Sprintf("%04x%s0000%s", len(command)+4, command, pack)
	send := func(path, authorization string) (int, string, error) {
		r, w := io.Pipe()
		go func() {
			for part := range slices.Chunk([]byte(body), len(body)/4+1) {
				_, _ = w.Write(part)
				time.Sleep(600 * time.Millisecond)
			}
			_ = w.Close()
		}()
		req, err := http.NewRequestWithContext(t.Context(), "POST", hurried.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", authorization)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		answer, err := io.ReadAll(res.Body)
		return res.StatusCode, string(answer), err
	}
	if status, answer, err := send("/git/1.git/git-receive-pack", "Bearer "+token); err != nil || status != 200 || !strings.Contains(answer, "ok refs/heads/agents/patient/slow") {
		t.Errorf("the slow push = %d %q, %v", status, answer, err)
	}
	if got := git(t, bare, nil, "rev-parse", "refs/heads/agents/patient/slow"); got != head {
		t.Errorf("the branch is at %s", got)
	}
	if status, answer, err := send("/api/v1/leases", "Bearer "+key); err == nil && status < 400 {
		t.Errorf("control: another slow request = %d %q", status, answer)
	}
	s.log.take()
}
