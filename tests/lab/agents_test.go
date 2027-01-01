//go:build lab

package lab

import (
	"bytes"
	"context"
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
	"github.com/amiriteorg/giteon/internal/record"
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
	filled := func(u *user, name string) { // the forge notices the first branch about a second later
		t.Helper()
		waitFor(t, "the first branch of "+name, func() bool {
			var now struct{ Empty bool }
			env.api(t, u, "GET", "/repos/"+name, nil, http.StatusOK, &now)
			return !now.Empty
		})
	}
	filled(alice, repo)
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
	b.ask(t, "", "PUT", access, until, http.StatusForbidden, "")
	a.ask(t, "", "PUT", access, until, http.StatusForbidden, "") // Bob may only read
	may("write")
	a.ask(t, "", "PUT", access, until, http.StatusOK, apitest.Access)

	nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(hiddenID)}, http.StatusForbidden, "")
	lease := nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(id)}, http.StatusCreated, apitest.Lease)
	token, address := lease["token"].(string), lease["clone_url"].(string)
	vars := worked{lease: token}.vars(t)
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

	// Git deletes a branch wherever it is if it doesn't know the commit that the client names, so Giteon asks the forge first (GIT-043).
	t.Run("it deletes its own branches, where they are", func(t *testing.T) {
		gone, head := branch+"-gone", mustGit(work, "rev-parse", "HEAD")
		mustGit(work, "push", "-q", "origin", "HEAD:refs/heads/"+gone)
		const nothing = "0000000000000000000000000000000000000000"
		command := strings.Repeat("1", 40) + " " + nothing + " refs/heads/" + gone + "\x00report-status"
		req, err := http.NewRequestWithContext(t.Context(), "POST", address+"/git-receive-pack", strings.NewReader(fmt.Sprintf("%04x%s0000", len(command)+4, command)))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("agent", token)
		req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
		res, err := nobody.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if body, err := io.ReadAll(res.Body); err != nil || !strings.Contains(string(body), "ng refs/heads/"+gone+" it is at another commit") {
			t.Errorf("deleting it at another commit = %d %s, %v", res.StatusCode, body, err)
		}
		if out := mustGit(work, "ls-remote", "origin", "refs/heads/"+gone); !strings.HasPrefix(out, head) {
			t.Errorf("after that it is at %q, want %s", out, head)
		}
		mustGit(work, "push", "-q", "--delete", "origin", gone) // control
		if out := mustGit(work, "ls-remote", "origin", "refs/heads/"+gone); out != "" {
			t.Errorf("it is still there: %s", out)
		}
	})

	// said counts the branches with this beginning that somebody has asked to change, and those that the forge took or didn't take.
	said := func(t *testing.T, prefix string) (asked, yes, no int) {
		t.Helper()
		for line := range strings.Lines(a.giteon(t, fmt.Sprintf("/api/v1/repos/%d/record", id), http.StatusOK)) {
			var one struct{ Entry record.Entry }
			if err := json.Unmarshal([]byte(line), &one); err != nil {
				t.Fatal(err)
			}
			for _, r := range one.Entry.Refs {
				switch {
				case !strings.HasPrefix(r.Name, prefix):
				case one.Entry.What == record.Pushing:
					asked++
				case r.Taken != nil && *r.Taken:
					yes++
				case r.Taken != nil:
					no++
				}
			}
		}
		return asked, yes, no
	}
	// makes is the list of a push that makes branches.
	makes := func(head string, branches ...string) (list string) {
		for i, name := range branches {
			command := fmt.Sprintf("%s %s refs/heads/%s", strings.Repeat("0", 40), head, name)
			if i == 0 {
				command += "\x00report-status"
			}
			list += fmt.Sprintf("%04x%s", len(command)+4, command)
		}
		return list + "0000"
	}
	packed := func(t *testing.T) string { // nothing new, as the forge has the commit already
		t.Helper()
		pack, err := exec.CommandContext(t.Context(), "git", "-C", work, "pack-objects", "--stdout", "-q").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(pack)
	}

	// The forge works on what comes, so it has to say how a push ended that stops before its end (GIT-043).
	t.Run("a push that stops has an end in the record", func(t *testing.T) {
		head, pack := mustGit(work, "rev-parse", "HEAD"), packed(t)
		for _, tc := range []struct {
			name, pack string
			taken      bool
		}{{"after its list", "", false}, {"in the middle", pack[:len(pack)/2], false}, {"without an end", pack, false}, {"after one byte more", pack + "x", true}} {
			ref := branch + "-" + strings.ReplaceAll(tc.name, " ", "-")
			body, in := io.Pipe()
			ctx, hangUp := context.WithCancel(t.Context())
			req, err := http.NewRequestWithContext(ctx, "POST", address+"/git-receive-pack", body)
			if err != nil {
				t.Fatal(err)
			}
			req.SetBasicAuth("agent", token)
			req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
			done := make(chan struct{})
			go func() {
				defer close(done)
				if res, err := nobody.Do(req); err == nil {
					_ = res.Body.Close()
				}
			}()
			_, _ = io.WriteString(in, makes(head, ref)+tc.pack)
			waitFor(t, "the push "+tc.name, func() bool { asked, _, _ := said(t, ref); return asked == 1 })
			time.Sleep(time.Second)
			if _, yes, no := said(t, ref); yes+no > 0 {
				t.Errorf("control: a push %s has ended by itself", tc.name)
			}
			hangUp()
			_ = in.CloseWithError(io.ErrUnexpectedEOF) // ends the client here, and isn't sent
			<-done
			waitFor(t, "the end of the push "+tc.name, func() bool { _, yes, no := said(t, ref); return yes+no == 1 })
			if _, yes, _ := said(t, ref); (yes == 1) != tc.taken {
				t.Errorf("%s: the forge took it: %v", tc.name, yes == 1)
			}
			if out := mustGit(work, "ls-remote", "origin", "refs/heads/"+ref); (out != "") != tc.taken {
				t.Errorf("%s: the branch is %q", tc.name, out)
			}
		}
	})

	// The forge hangs up after its answer if it doesn't want the rest. An agent that takes its time must not keep the answer's end from Giteon.
	t.Run("much more than a push has an end in the record too", func(t *testing.T) {
		var branches []string
		for i := range 180 { // the forge says more about these than Giteon reads at once
			branches = append(branches, fmt.Sprintf("%s-more-%0150d", branch, i))
		}
		body, in := io.Pipe()
		req, err := http.NewRequestWithContext(t.Context(), "POST", address+"/git-receive-pack", body)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("agent", token)
		req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
		done := make(chan struct{})
		go func() {
			defer close(done)
			if res, err := nobody.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
			}
		}()
		sent, all := make(chan struct{}), makes(mustGit(work, "rev-parse", "HEAD"), branches...)+packed(t)+strings.Repeat("x", 1_500_000)
		go func() {
			defer close(sent)
			_, _ = io.WriteString(in, all)
		}()
		waitFor(t, "the branches", func() bool {
			return strings.Count(mustGit(work, "ls-remote", "origin", "refs/heads/"+branch+"-more-*"), "\n") == len(branches)-1 // the last line has no end
		})
		time.Sleep(5 * time.Second) // the forge has answered and hung up
		go func() {
			<-sent
			for range 20 {
				if _, err := io.WriteString(in, "x"); err != nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			_ = in.CloseWithError(io.ErrUnexpectedEOF)
		}()
		<-done
		_ = body.Close() // whoever still writes ends too
		waitFor(t, "the end of the push", func() bool { _, yes, no := said(t, branch+"-more-"); return yes+no > 0 })
		if asked, yes, no := said(t, branch+"-more-"); asked != len(branches) || yes != len(branches) || no != 0 {
			t.Errorf("of %d branches, the record says that the forge took %d and not %d", asked, yes, no)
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

		// The default branch, also if its name begins as the agent's branches do.
		byDefault := func(name string) {
			t.Helper()
			env.api(t, alice, "PATCH", "/repos/"+repo, map[string]any{"default_branch": name}, http.StatusOK, nil)
		}
		byDefault(branch)
		mustGit(work, "commit", "-q", "--amend", "-m", "for the default branch")
		out, err = git(work, "push", "--force", "origin", "HEAD:refs/heads/"+branch)
		gitRefused(t, "a push to the default branch", "which only people can change", out, err)
		byDefault("main")
		mustGit(work, "push", "-q", "--force", "origin", "HEAD:refs/heads/"+branch) // control
	})

	t.Run("it can't make the first branch of a repository", func(t *testing.T) {
		var made struct{ ID int64 }
		env.api(t, bob, "POST", "/user/repos", map[string]any{"name": "empty", "private": true}, http.StatusCreated, &made)
		b.ask(t, "", "PUT", fmt.Sprintf("/repos/%d/agents/%s", made.ID, agent), until, http.StatusOK, apitest.Access)
		lease := nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(made.ID)}, http.StatusCreated, apitest.Lease)
		push := func() (string, error) {
			return run(t, work, append(vars, "LEASE="+lease["token"].(string)), "git", "push", lease["clone_url"].(string), "HEAD:refs/heads/"+branch)
		}
		out, err := push()
		gitRefused(t, "the first branch", "only a person can push its first branch", out, err)
		env.mustGit(t, bob, dir, "push", "-q", env.httpsRemote(bob.name+"/empty"), "main")
		filled(bob, bob.name+"/empty")
		out, err = push()
		must(t, out, err)
	})

	// The forge comments on issues that a commit message names, in any repository, with the rights of whoever pushed.
	t.Run("its commit messages reach no further than its owner", func(t *testing.T) {
		own := bob.name + "/own"
		env.api(t, bob, "POST", "/user/repos", map[string]any{"name": "own", "private": true, "auto_init": true}, http.StatusCreated, nil)
		message := "Look"
		for name, u := range map[string]*user{repo: alice, hidden: alice, own: bob} {
			env.api(t, u, "POST", "/repos/"+name+"/issues", map[string]any{"title": "An issue"}, http.StatusCreated, nil)
			message += ", closes " + name + "#1"
		}
		// comments returns who has named the issue in a commit, and whether it is still open.
		comments := func(u *user, name string) (by []string, open bool) {
			t.Helper()
			var events []struct {
				Type string
				User struct{ Login string }
			}
			env.api(t, u, "GET", "/repos/"+name+"/issues/1/timeline", nil, http.StatusOK, &events)
			for _, e := range events {
				if e.Type == "commit_ref" {
					by = append(by, e.User.Login)
				}
			}
			var issue struct{ State string }
			env.api(t, u, "GET", "/repos/"+name+"/issues/1", nil, http.StatusOK, &issue)
			return by, issue.State == "open"
		}
		mustGit(work, "commit", "-q", "--amend", "-m", message)
		mustGit(work, "push", "-q", "origin", "HEAD:refs/heads/"+branch+"-names")
		for name, u := range map[string]*user{repo: alice, own: bob} { // control: Bob may do that
			waitFor(t, "a comment in "+name, func() bool { by, _ := comments(u, name); return len(by) > 0 })
			if by, open := comments(u, name); by[0] != bob.name || !open {
				t.Errorf("the issue in %s was named by %q, and is open: %v", name, by, open)
			}
		}
		time.Sleep(2 * time.Second)
		if by, open := comments(alice, hidden); len(by) != 0 || !open {
			t.Errorf("the agent of somebody who can't see %s has named its issue as %q, and it is open: %v", hidden, by, open)
		}
		env.mustGit(t, alice, dir, "commit", "-q", "--allow-empty", "-m", "Look at "+hidden+"#1")
		env.mustGit(t, alice, dir, "push", "-q", "origin", "HEAD:refs/heads/alices")
		waitFor(t, "control: Alice names it", func() bool { by, _ := comments(alice, hidden); return len(by) == 1 && by[0] == alice.name })
	})

	t.Run("the forge knows neither its key nor its lease", func(t *testing.T) {
		try := func(secret string, want int) {
			t.Helper()
			for path, method := range map[string]string{
				"/api/v1/repos/" + repo: "GET", "/" + repo + ".git/info/refs?service=git-upload-pack": "GET", "/" + repo + ".git/info/refs?service=git-receive-pack": "GET",
				"/" + repo + "/raw/branch/main/README.md": "GET", "/v2/token": "GET", "/" + repo + ".git/info/lfs/objects/batch": "POST"} {
				for _, as := range []string{"oauth2", bob.name, alice.name} {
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

	// Traefik sends the requests of many people over the same connection.
	t.Run("others go on when its time is over in the middle of a push", func(t *testing.T) {
		var branches []string
		for i := range 300 { // the forge takes some seconds for these
			branches = append(branches, fmt.Sprintf("%s-%d", branch, i))
		}
		all := makes(mustGit(work, "rev-parse", "HEAD"), branches...) + packed(t)
		a.ask(t, "", "PUT", access, map[string]any{"until": time.Now().Add(2 * time.Second)}, http.StatusOK, apitest.Access)
		defer a.ask(t, "", "PUT", access, until, http.StatusOK, apitest.Access)
		lease := nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(id)}, http.StatusCreated, apitest.Lease)
		req, err := http.NewRequestWithContext(t.Context(), "POST", address+"/git-receive-pack", strings.NewReader(all))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
		req.SetBasicAuth("agent", lease["token"].(string))
		began := time.Now()
		res, err := nobody.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		// All of it has come in time, so the forge has five seconds more.
		took, done := time.Since(began), res.StatusCode == http.StatusOK && strings.Count(string(raw), "ok refs/heads/") == len(branches)
		if err != nil || took < 2*time.Second || !done && (res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(raw), "not valid")) {
			t.Fatalf("control: the push = %d %.200q after %v, %v", res.StatusCode, raw, took, err)
		}
		t.Logf("the forge was done in time: %v, after %v", done, took.Round(10*time.Millisecond))
		if _, yes, no := said(t, branch+"-29"); done && yes != 11 || !done && yes > 0 || no > 0 { // 29 and 290 to 299
			t.Errorf("the record says yes for %d of 11 branches, and no for %d", yes, no)
		}
		for range 20 {
			b.giteon(t, "/api/v1/me", http.StatusOK)
		}
	})

	t.Run("a running push ends with its access", func(t *testing.T) {
		lease := nobody.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(id)}, http.StatusCreated, apitest.Lease)
		type outcome struct {
			status int
			text   string
			err    error
		}
		head, pushes := mustGit(work, "rev-parse", "HEAD"), map[string]string{"-late": "PACK", "-long": packed(t) + "x"} // the forge needs no more of the second one
		running := map[string]chan outcome{}
		for end, rest := range pushes {
			body, in := io.Pipe()
			defer in.Close()
			req, err := http.NewRequestWithContext(t.Context(), "POST", address+"/git-receive-pack", body)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
			req.SetBasicAuth("agent", lease["token"].(string))
			done := make(chan outcome, 1)
			running[end] = done
			go func() {
				res, err := nobody.Do(req)
				if err != nil {
					done <- outcome{err: err}
					return
				}
				defer res.Body.Close()
				raw, err := io.ReadAll(res.Body)
				done <- outcome{res.StatusCode, string(raw), err}
			}()
			_, _ = io.WriteString(in, makes(head, branch+end)+rest)
		}
		time.Sleep(15 * time.Second) // longer than Giteon takes to look again
		for end, done := range running {
			if len(done) > 0 {
				t.Fatalf("control: the push %s has ended by itself: %+v", end, <-done)
			}
		}
		a.ask(t, "", "DELETE", access, nil, http.StatusNoContent, "")
		for end, done := range running {
			select {
			case got := <-done: // although nothing more is sent
				if got.err != nil || got.status != http.StatusUnauthorized || !strings.Contains(got.text, "not valid") {
					t.Errorf("the push %s = %+v", end, got)
				}
			case <-time.After(25 * time.Second):
				t.Errorf("the push %s goes on", end)
			}
			// The forge could still say what it has done with them.
			if _, yes, no := said(t, branch+end); yes+no != 1 || (yes == 1) != (end == "-long") {
				t.Errorf("the record of the push %s says yes %d times, and no %d times", end, yes, no)
			}
		}
	})

	out, err := git(work, "ls-remote", "origin")
	gitRefused(t, "after its time in the repository", "This lease is not valid", out, err)
	for _, service := range []string{"giteond", "forgejo", "traefik"} {
		out, err := env.docker(t, "logs", "--since", "10m", env.container(service))
		if must(t, out, err); strings.Contains(out, key) || strings.Contains(out, token) {
			t.Errorf("the log of %s has the key or the lease", service)
		}
	}
}

// worked is an agent with everything it needs.
type worked struct {
	name, key, lease string
	repository       int64
	full, address    string // of the repository
	owner            *user
}

// newAgent makes one that may work in a repository, with a lease that has begun.
func (l *lab) newAgent(t *testing.T, b *browser, repository int64, full string, owner *user) worked {
	t.Helper()
	name := "agent-" + randomHex(4)
	agent := b.ask(t, "", "POST", "/agents", map[string]string{"name": name}, http.StatusCreated, apitest.Key)
	key := agent["key"].(string)
	b.ask(t, "", "PUT", fmt.Sprintf("/repos/%d/agents/%s", repository, agent["agent"].(map[string]any)["id"]), map[string]any{"until": time.Now().Add(6 * time.Hour)}, http.StatusOK, apitest.Access)
	lease := b.ask(t, key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(repository)}, http.StatusCreated, apitest.Lease)
	return worked{name, key, lease["token"].(string), repository, full, lease["clone_url"].(string), owner}
}
