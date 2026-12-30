//go:build lab

package lab

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	mathrand "math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// GIT-012: clone and push over HTTPS and SSH, LFS, and no access for anyone else.
func TestPrivateRepositoryAccess(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	env.allowSSH(t, alice)
	env.allowSSH(t, bob)
	repo, dir := env.newRepo(t, alice, "corpus")

	t.Run("owner clones over SSH and pushes over SSH", func(t *testing.T) {
		clone := filepath.Join(t.TempDir(), "clone")
		env.mustGit(t, alice, "", "clone", "-q", env.sshRemote(repo), clone)
		env.mustGit(t, alice, clone, "switch", "-q", "-c", "via-ssh")
		env.commit(t, alice, clone, "ssh.txt", "pushed over ssh\n")
		env.mustGit(t, alice, clone, "push", "-q", "origin", "via-ssh")
		refs := env.mustGit(t, alice, "", "ls-remote", env.httpsRemote(repo), "refs/heads/via-ssh")
		head := strings.TrimSpace(env.mustGit(t, alice, clone, "rev-parse", "HEAD"))
		if !strings.HasPrefix(refs, head) {
			t.Fatalf("HTTPS shows %q, pushed %s over SSH", refs, head)
		}
	})

	t.Run("LFS object survives a round trip", func(t *testing.T) {
		blob := make([]byte, 5<<20)
		for i := range blob {
			blob[i] = byte(i * 31 >> 3)
		}
		sum := sha256.Sum256(blob)
		oid := hex.EncodeToString(sum[:])
		env.mustGit(t, alice, dir, "lfs", "install", "--local")
		env.mustGit(t, alice, dir, "lfs", "track", "*.bin")
		env.mustGit(t, alice, dir, "add", ".gitattributes")
		env.commit(t, alice, dir, "asset.bin", string(blob))
		env.mustGit(t, alice, dir, "push", "-q", "origin", "main")
		if pointer := env.mustGit(t, alice, dir, "cat-file", "-p", "HEAD:asset.bin"); !strings.Contains(pointer, oid) {
			t.Fatalf("Git holds %d bytes instead of an LFS pointer", len(pointer))
		}

		clone := filepath.Join(t.TempDir(), "clone")
		env.mustGit(t, alice, "", "clone", "-q", env.httpsRemote(repo), clone)
		env.mustGit(t, alice, clone, "lfs", "install", "--local")
		env.mustGit(t, alice, clone, "lfs", "pull")
		got, err := os.ReadFile(filepath.Join(clone, "asset.bin"))
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(got) != sum {
			t.Fatal("the downloaded LFS object differs from the uploaded one")
		}

		batch := func(op string) map[string]any {
			return map[string]any{"operation": op, "transfers": []string{"basic"},
				"objects": []map[string]any{{"oid": oid, "size": len(blob)}}}
		}
		for _, op := range []string{"download", "upload"} {
			if status, body := env.lfs(t, alice, repo, batch(op)); status != http.StatusOK {
				t.Fatalf("control: LFS %s by the owner = %d: %s", op, status, body)
			}
		}
		for who, u := range map[string]*user{"outsider": bob, "anonymous": nil} {
			for _, op := range []string{"download", "upload"} {
				status, body := env.lfs(t, u, repo, batch(op))
				if status != http.StatusUnauthorized {
					t.Errorf("LFS %s by %s = %d, want 401: %s", op, who, status, body)
				}
			}
		}
	})

	t.Run("outsiders and anonymous users are refused everywhere", func(t *testing.T) {
		apiPaths := []string{"", "/contents/README.md", "/branches", "/issues", "/raw/README.md"}
		webPaths := []string{"", "/raw/branch/main/README.md", "/archive/main.zip", "/issues", "/commits/branch/main"}
		for _, path := range apiPaths {
			if status, _ := env.do(t, alice, "GET", "/api/v1/repos/"+repo+path, nil); status != http.StatusOK {
				t.Errorf("control: GET %s by the owner = %d", path, status)
			}
			if status, _ := env.do(t, bob, "GET", "/api/v1/repos/"+repo+path, nil); status != http.StatusNotFound {
				t.Errorf("GET API %s by an outsider = %d, want 404", path, status)
			}
			if status, _ := env.do(t, nil, "GET", "/api/v1/repos/"+repo+path, nil); status != http.StatusForbidden {
				t.Errorf("anonymous GET API %s = %d, want 403", path, status)
			}
		}
		owner, outsider := env.webClient(t, alice), env.webClient(t, bob)
		for _, path := range webPaths {
			for who, tc := range map[string]struct {
				client *http.Client
				want   int
			}{"owner": {owner, http.StatusOK}, "outsider": {outsider, http.StatusNotFound}, "anonymous": {env.client(), http.StatusSeeOther}} {
				res, err := tc.client.Get(env.url(env.gitHost) + "/" + repo + path)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != tc.want {
					t.Errorf("GET web %s by %s = %d, want %d", path, who, res.StatusCode, tc.want)
				}
			}
		}
		for name, tc := range map[string]struct {
			u           *user
			remote      string
			read, write string
		}{
			"outsider over HTTPS":  {bob, env.httpsRemote(repo), "Repository not found", "Repository not found"},
			"outsider over SSH":    {bob, env.sshRemote(repo), "is not authorized to read", "is not authorized to write"},
			"anonymous over HTTPS": {nil, env.httpsRemote(repo), "could not read Username", "could not read Username"},
			"anonymous over SSH":   {nil, env.sshRemote(repo), "Permission denied (publickey)", "Permission denied (publickey)"},
		} {
			out, err := env.git(t, tc.u, "", "ls-remote", tc.remote)
			gitRefused(t, "list refs, "+name, tc.read, out, err)
			out, err = env.git(t, tc.u, dir, "push", tc.remote, "HEAD:refs/heads/intruder")
			gitRefused(t, "push, "+name, tc.write, out, err)
		}
		if refs := env.mustGit(t, alice, "", "ls-remote", env.httpsRemote(repo)); strings.Contains(refs, "intruder") {
			t.Fatal("an unauthorized push created a ref")
		}
	})

	t.Run("a revoked token stops working at once", func(t *testing.T) {
		env.mustGit(t, alice, "", "ls-remote", env.httpsRemote(repo))
		// A stolen token can't be used to manage tokens. Only somebody who is signed in can do that.
		if status, _ := env.do(t, alice, "DELETE", "/api/v1/users/"+alice.name+"/tokens/lab", nil); status != http.StatusUnauthorized {
			t.Errorf("a token could delete a token (%d)", status)
		}
		signedIn := env.webClient(t, alice)
		res, err := signedIn.Get(env.url(env.gitHost) + "/user/settings/applications")
		if err != nil {
			t.Fatal(err)
		}
		page, err := io.ReadAll(res.Body)
		res.Body.Close()
		button := regexp.MustCompile(`data-url="([^"]*/tokens/delete)" data-id="(\d+)"`).FindAllSubmatch(page, -1)
		if err != nil || len(button) != 1 {
			t.Fatalf("the page does not list one token: %q (%v)", button, err)
		}
		if res, err = signedIn.PostForm(env.url(env.gitHost)+string(button[0][1]), url.Values{"id": {string(button[0][2])}}); err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		out, err := env.git(t, alice, "", "ls-remote", env.httpsRemote(repo))
		gitRefused(t, "a revoked token", "could not read Username", out, err) // Git was asked to sign in
	})
}

func (l *lab) lfs(t *testing.T, u *user, repo string, body any) (int, []byte) {
	t.Helper()
	return l.send(t, "POST", "/"+repo+".git/info/lfs/objects/batch", body, func(r *http.Request) {
		r.Header.Set("Accept", "application/vnd.git-lfs+json")
		r.Header.Set("Content-Type", "application/vnd.git-lfs+json")
		if u != nil {
			r.Header.Set("Authorization", u.basicToken())
		}
	})
}

// GIT-012: main only moves through a reviewed pull request. While the rule stands, that binds the
// repository's owner too.
//
// Forgejo 15.0.15 voids old approvals in the background after a push, so for a fraction of a second an
// approval still counts for a commit nobody reviewed. Three things close that gap, and all are tested
// here: whoever pushes is not on the merge allowlist, cannot change the rule, and every merge names the
// reviewed commit. See docs/adr/0001-forge-and-pins.md.
func TestProtectedBranch(t *testing.T) {
	// The owner comes last, so cleanup deletes the repository first. Forgejo 15 crashes when it deletes a
	// user who still has a pull request in it.
	alice, carol, bob, owner := env.newUser(t, "alice"), env.newUser(t, "carol"), env.newUser(t, "bob"), env.newUser(t, "owner")
	env.allowSSH(t, alice)
	repo, ownerDir := env.newRepo(t, owner, "guarded")
	for _, u := range []*user{alice, carol} {
		env.api(t, owner, "PUT", "/repos/"+repo+"/collaborators/"+u.name, map[string]any{"permission": "write"}, http.StatusNoContent, nil)
	}
	dir := filepath.Join(t.TempDir(), "guarded")
	env.mustGit(t, alice, "", "clone", "-q", env.httpsRemote(repo), dir)
	protections := "/repos/" + repo + "/branch_protections"
	env.api(t, owner, "POST", protections, map[string]any{
		"rule_name": "main", "enable_push": false, "required_approvals": 1,
		"dismiss_stale_approvals": true, "block_on_rejected_reviews": true, "apply_to_admins": true,
		"enable_merge_whitelist": true, "merge_whitelist_usernames": []string{carol.name},
	}, http.StatusCreated, nil)

	push := func(content string) string {
		env.commit(t, alice, dir, "feature.txt", content)
		env.mustGit(t, alice, dir, "push", "-q", "origin", "HEAD:refs/heads/feature")
		return strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))
	}
	head := push("one\n")
	const protected = "Not allowed to push to protected branch main"
	out, err := env.git(t, alice, dir, "push", "origin", "HEAD:refs/heads/main")
	gitRefused(t, "a direct push to main", protected, out, err)
	out, err = env.git(t, alice, dir, "push", "--force", env.sshRemote(repo), "HEAD:refs/heads/main")
	gitRefused(t, "a forced push to main over SSH", protected, out, err)
	env.commit(t, owner, ownerDir, "direct.txt", "by the owner\n")
	out, err = env.git(t, owner, ownerDir, "push", "origin", "HEAD:refs/heads/main")
	gitRefused(t, "a direct push to main by the owner", protected, out, err)
	env.waitForBranch(t, alice, repo, "feature", head)

	// Someone who can change the rule is not bound by it, so pushing must not come with that right.
	for what, tc := range map[string]struct {
		method, path string
		body         any
	}{
		"change the rule":       {"PATCH", protections + "/main", map[string]any{"required_approvals": 0}},
		"delete the rule":       {"DELETE", protections + "/main", nil},
		"add a rule":            {"POST", protections, map[string]any{"rule_name": "ma*", "enable_push": true}},
		"make themselves admin": {"PUT", "/repos/" + repo + "/collaborators/" + alice.name, map[string]any{"permission": "admin"}},
	} {
		if status, body := env.do(t, alice, tc.method, "/api/v1"+tc.path, tc.body); status != http.StatusForbidden {
			t.Errorf("%s with write access = %d, want 403: %s", what, status, body)
		}
	}
	env.api(t, owner, "PATCH", protections+"/main", map[string]any{"required_approvals": 1}, http.StatusOK, nil) // control

	var pr struct {
		Number int `json:"number"`
	}
	env.api(t, alice, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": "feature", "head": "feature", "base": "main"}, http.StatusCreated, &pr)
	pull := "/api/v1/repos/" + repo + "/pulls/" + itoa(pr.Number)
	merge := func(u *user, sha string) string {
		status, body := env.do(t, u, "POST", pull+"/merge", map[string]any{"Do": "merge", "head_commit_id": sha})
		return itoa(status) + " " + string(body)
	}
	// The reason matters: a merge that is refused only because a background check is still running
	// says nothing about the protection.
	refused := func(what, got, reason string) {
		t.Helper()
		if strings.HasPrefix(got, "2") || !strings.Contains(got, reason) {
			t.Fatalf("%s: got %s; want a refusal that says %q", what, got, reason)
		}
	}
	approve := func(u *user, sha string) int {
		status, _ := env.do(t, u, "POST", pull+"/reviews", map[string]any{"event": "APPROVED", "commit_id": sha})
		return status
	}
	settled := func() {
		waitFor(t, "the conflict check", func() bool {
			var p struct{ Mergeable bool }
			env.api(t, alice, "GET", strings.TrimPrefix(pull, "/api/v1"), nil, http.StatusOK, &p)
			return p.Mergeable
		})
	}

	settled()
	refused("merge without an approval", merge(carol, head), "approvals")
	if s := approve(alice, head); s != http.StatusUnprocessableEntity {
		t.Fatalf("the author approving their own pull request = %d, want 422", s)
	}
	if s := approve(bob, head); s != http.StatusNotFound {
		t.Fatalf("an outsider reviewing a private pull request = %d, want 404", s)
	}
	if s := approve(carol, head); s != http.StatusOK {
		t.Fatalf("the reviewer could not approve (%d)", s)
	}

	// New code after an approval: the author and the owner stay locked out, and the reviewer can't merge a
	// commit other than the one they name.
	for i := range 4 {
		reviewed := head
		head = push(strings.Repeat("changed\n", i+1))
		refused("merge of new code by the author", merge(alice, head), "User not allowed to merge PR")
		refused("merge of new code by the owner", merge(owner, head), "User not allowed to merge PR")
		if got := merge(carol, reviewed); strings.HasPrefix(got, "2") {
			t.Fatalf("round %d: a merge of the reviewed commit took the newer one instead: %s", i, got)
		}
		env.waitForBranch(t, alice, repo, "feature", head)
		waitFor(t, "the old approval to be dismissed", func() bool {
			var reviews []struct{ Dismissed bool }
			env.api(t, alice, "GET", strings.TrimPrefix(pull, "/api/v1")+"/reviews", nil, http.StatusOK, &reviews)
			return len(reviews) > 0 && reviews[len(reviews)-1].Dismissed
		})
		settled()
		refused("merge on a dismissed approval", merge(carol, head), "approvals")
		if s := approve(carol, head); s != http.StatusOK {
			t.Fatalf("round %d: the reviewer could not approve again (%d)", i, s)
		}
		// Everything else is in order here, so only the commit id can stop this one.
		settled()
		refused("merge that names an older commit", merge(carol, reviewed), "head out of date")
	}

	refused("merge by the author", merge(alice, head), "User not allowed to merge PR")
	refused("merge by an outsider", merge(bob, head), "404")
	settled() // a refused merge starts a new conflict check
	if got := merge(carol, head); !strings.HasPrefix(got, "200") {
		t.Fatalf("the approved merge failed: %s", got)
	}
	env.mustGit(t, alice, dir, "fetch", "-q", "origin", "main")
	env.mustGit(t, alice, dir, "merge-base", "--is-ancestor", head, "FETCH_HEAD")
}

// GIT-012: nobody can create an account, and nothing is visible without signing in.
func TestRegistrationIsClosed(t *testing.T) {
	const form = "user_name=mallory&email=m%40example.invalid&password=Password123!&retype=Password123!"
	status, body := env.do(t, nil, "GET", "/user/sign_up", nil)
	if status == http.StatusOK && strings.Contains(string(body), `name="password"`) {
		t.Error("the sign-up page offers a form")
	}
	values, err := url.ParseQuery(form)
	if err != nil {
		t.Fatal(err)
	}
	res, err := env.client().PostForm(env.url(env.gitHost)+"/user/sign_up", values)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("sign-up = %d, want 403", res.StatusCode)
	}
	if out := env.forgejo(t, "admin", "user", "list"); strings.Contains(out, "mallory") {
		t.Fatal("anonymous sign-up created an account")
	}

	// Control: the same form creates an account on the same image when registration is open.
	image, err := env.docker(t, "inspect", "--format", "{{.Config.Image}}", env.container("forgejo"))
	must(t, image, err)
	id, err := env.docker(t, "run", "--detach", "--rm", "--network", "none", "-e", "FORGEJO__security__INSTALL_LOCK=true",
		"-e", "FORGEJO__database__DB_TYPE=sqlite3", "-e", "FORGEJO__service__DISABLE_REGISTRATION=false", strings.TrimSpace(image))
	id = strings.TrimSpace(must(t, id, err))
	env.dockerLater(t, "kill", id)
	waitFor(t, "the control instance", func() bool {
		_, err := env.docker(t, "exec", id, "wget", "-qO", "/dev/null", "http://127.0.0.1:3000/api/healthz")
		return err == nil
	})
	out, err := env.docker(t, "exec", id, "sh", "-c", "wget -qO /dev/null --post-data '"+form+"' http://127.0.0.1:3000/user/sign_up; forgejo admin user list")
	if must(t, out, err); !strings.Contains(out, "mallory") {
		t.Errorf("control: the form creates no account even when registration is open, so this proves nothing: %s", out)
	}

	alice := env.newUser(t, "alice")
	signedIn := env.webClient(t, alice)
	for _, path := range []string{"/explore/repos", "/explore/users"} {
		if status, _ := env.do(t, nil, "GET", path, nil); status != http.StatusSeeOther {
			t.Errorf("anonymous GET %s = %d, want a redirect to the sign-in page", path, status)
		}
		res, err := signedIn.Get(env.url(env.gitHost) + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("control: GET %s signed in = %d", path, res.StatusCode)
		}
	}
	for _, path := range []string{"/api/v1/repos/search", "/api/v1/users/search"} {
		if status, _ := env.do(t, nil, "GET", path, nil); status != http.StatusForbidden {
			t.Errorf("anonymous GET %s = %d, want 403", path, status)
		}
		if status, _ := env.do(t, alice, "GET", path, nil); status != http.StatusOK {
			t.Errorf("control: GET %s signed in = %d", path, status)
		}
	}
}

// GIT-011: guessing passwords is slow. Only the web forms take one, and from one address only ten in a minute.
// Nothing else that this address does is slowed down, and neither is anybody else.
func TestPasswordGuessing(t *testing.T) {
	alice := env.newUser(t, "alice")
	repo, _ := env.newRepo(t, alice, "guarded")

	// Tokens and passwords come in the same header, but only a token is accepted there.
	for _, path := range []string{"/api/v1/user", "/v2/token", "/" + repo + ".git/info/refs?service=git-upload-pack"} {
		for _, tc := range []struct {
			what, secret string
			want         int
		}{{"control: a token", alice.token, http.StatusOK}, {"the right password", alice.password, http.StatusUnauthorized}} {
			status, body := env.send(t, "GET", path, nil, func(r *http.Request) { r.SetBasicAuth(alice.name, tc.secret) })
			if status != tc.want {
				t.Errorf("%s for %s = %d, want %d: %.200s", tc.what, path, status, tc.want, body)
			}
		}
	}

	attempt := func(path, password string) string {
		t.Helper()
		out, err := run(t, "", nil, curl(t), "--cacert", env.caFile, "-sS", "--max-time", "15", "-o", "/dev/null", "-w", "%{http_code} %header{location}",
			"--path-as-is", "-H", "X-Forwarded-For: 192.0.2."+strconv.Itoa(mathrand.IntN(250)),
			"-d", "user_name="+alice.name, "-d", "password="+password, env.url(env.gitHost)+path)
		return strings.TrimSpace(must(t, out, err))
	}
	signedIn := env.webClient(t, alice)
	time.Sleep(7 * time.Second) // that may have been the last of the ten; every six seconds there is one more
	if got := attempt("/user/settings/account", "wrong"); got == "429" {
		t.Errorf("control: below the limit, the form for a new password = %s", got)
	}
	time.Sleep(62 * time.Second) // other tests sign in too; afterwards there are ten again
	guess := func() (wrong int) {
		for attempt("/user/login", "wrong") == "200" { // the form again, with a message
			if wrong++; wrong > 50 {
				t.Fatal("fifty wrong passwords in a row, and no end")
			}
		}
		return wrong
	}
	if wrong := guess(); wrong < 9 || wrong > 11 {
		t.Errorf("%d wrong passwords before the limit, want ten", wrong)
	}
	// Traefik forgets an address that is quiet for long enough, so a pause must not bring ten new attempts.
	time.Sleep(8 * time.Second)
	if wrong := guess(); wrong > 1 {
		t.Errorf("after a pause of 8 seconds, %d more wrong passwords", wrong)
	}
	// All these lead to the form.
	for _, path := range []string{"/user/login", "//user/login", "/user//login", "/user/login/", "/user/./login", "/user/%6Cogin", "/%75ser/login",
		"/user/settings/account", "/user/two_factor", "/user/two_factor/scratch", "/user/webauthn/assertion", "/user/activate", "/user/recover_account", "/user/link_account_signin"} {
		if got := attempt(path, alice.password); got != "429" {
			t.Errorf("beyond the limit, POST %s = %s", path, got)
		}
	}
	// At the same time.
	out, err := env.docker(t, "exec", env.container("forgejo"), "curl", "-sk", "--max-time", "15", "-o", "/dev/null", "-w", "%{http_code}",
		"--connect-to", "::traefik:8443", "-d", "user_name="+alice.name, "-d", "password="+alice.password, env.url(env.gitHost)+"/user/login")
	if must(t, out, err) != "303" {
		t.Errorf("somebody else signs in: %s", out)
	}
	if status, _ := env.do(t, nil, "GET", "/user/login", nil); status != http.StatusOK {
		t.Errorf("the page itself = %d", status)
	}
	env.api(t, alice, "GET", "/user", nil, http.StatusOK, nil)
	settings := func() int {
		t.Helper()
		res, err := signedIn.Get(env.url(env.gitHost) + "/user/settings")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := settings(); got != http.StatusOK {
		t.Errorf("control: a page for somebody who is signed in = %d", got)
	}
	for _, path := range []string{"/user/settings", "/user/logout"} { // saves the profile, and signs out
		res, err := signedIn.PostForm(env.url(env.gitHost)+path, url.Values{"name": {alice.name}})
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode == http.StatusTooManyRequests {
			t.Errorf("POST %s counts as an attempt to sign in", path)
		}
	}
	if got := settings(); got != http.StatusSeeOther {
		t.Errorf("after signing out, the same page = %d", got)
	}
	if got := attempt("/user/login", alice.password); got != "429" {
		t.Errorf("control: this address is still over the limit, but gets %s", got)
	}
	time.Sleep(62 * time.Second)
	if got := attempt("/user/login", alice.password); got != "303 /" {
		t.Errorf("a minute later, the right password = %s", got)
	}
}

// GIT-014: Forgejo shares a network with the monitoring, so it must refuse to call it for a user's webhook.
func TestWebhooksCannotReachInside(t *testing.T) {
	alice := env.newUser(t, "alice")
	repo, dir := env.newRepo(t, alice, "hooked")
	env.waitForBranch(t, alice, repo, "main", strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD")))
	for _, target := range []string{"blackbox:9115", "prometheus:9090", "traefik:8082"} {
		// Control: without Forgejo's own check, the address would answer.
		out, err := env.docker(t, "exec", env.container("forgejo"), "wget", "-q", "-O", "/dev/null", "http://"+target+"/metrics")
		must(t, out, err)
		var hook struct{ ID int }
		env.api(t, alice, "POST", "/repos/"+repo+"/hooks", map[string]any{"type": "forgejo", "active": true, "events": []string{"push"},
			"config": map[string]string{"url": "http://" + target + "/metrics", "content_type": "json"}}, http.StatusCreated, &hook)
		since := env.logTime(t)
		env.api(t, alice, "POST", "/repos/"+repo+"/hooks/"+strconv.Itoa(hook.ID)+"/tests", nil, http.StatusNoContent, nil)
		waitFor(t, "Forgejo to refuse "+target, func() bool {
			out, err := env.docker(t, "logs", "--since", since, env.container("forgejo"))
			host, _, _ := strings.Cut(target, ":")
			return strings.Contains(must(t, out, err), "webhook can only call allowed HTTP servers (check your webhook.ALLOWED_HOST_LIST setting), deny '"+host+"(")
		})
	}
}
