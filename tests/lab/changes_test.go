//go:build lab

package lab

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
)

type changeList struct {
	Changes []struct {
		Kind, Name    string
		Before, After *string
	}
	Cursor string
}

func (b *browser) changes(t *testing.T, repository int64, after string) changeList {
	t.Helper()
	body := b.giteon(t, fmt.Sprintf("/api/v1/repos/%d/changes?limit=50&after=%s", repository, after), http.StatusOK)
	apitest.Load(t).Check(t, apitest.Changes, body)
	var list changeList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func (l changeList) lines() []string {
	var lines []string
	short := func(v *string) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.10s", *v)
	}
	for _, c := range l.Changes {
		lines = append(lines, c.Name+" "+short(c.Before)+" "+short(c.After))
	}
	slices.Sort(lines)
	return lines
}

// GIT-021: Giteon notices what happens in a repository, through the forge's messages and without them.
func TestChanges(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	repo, dir := env.newRepo(t, alice, "watched")
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	a, b := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob)
	path := fmt.Sprintf("/api/v1/repos/%d/following", made.ID)
	do := func(who *browser, method string, want int) string {
		t.Helper()
		status, _, body := who.visit(t, method, env.url(env.giteonHost)+path, nil)
		if status != want {
			t.Fatalf("%s = %d %s, want %d", method, status, body, want)
		}
		return body
	}
	waitForState := func(state string) string {
		t.Helper()
		var body string
		waitFor(t, "the state "+state, func() bool {
			_, _, body = a.visit(t, "GET", env.url(env.giteonHost)+path, nil)
			return strings.Contains(body, `"state":"`+state+`"`)
		})
		return body
	}
	sql := func(query string) string {
		t.Helper()
		out, err := env.docker(t, "exec", "-u", "postgres", env.container("postgres"), "psql", "-d", "giteon", "-qAtc", query)
		return strings.TrimSpace(must(t, out, err))
	}

	do(a, "GET", http.StatusConflict)
	env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+bob.name, map[string]any{"permission": "write"}, http.StatusNoContent, nil)
	do(b, "PUT", http.StatusForbidden)
	apitest.Load(t).Check(t, apitest.Following, do(a, "PUT", http.StatusOK))
	waitForState("following")
	if list := a.changes(t, made.ID, "0"); len(list.Changes) != 0 {
		t.Errorf("the first look is not a change: %v", list.lines())
	}
	// Giteon looks again every ten minutes. Until then, whatever it notices came from a message.
	if left := sql(fmt.Sprintf("SELECT due_at > now() + interval '8 minutes' FROM followed WHERE repository_id = %d", made.ID)); left != "t" {
		t.Fatalf("control: the next look comes too soon (%s)", left)
	}

	before := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))
	env.commit(t, alice, dir, "one.txt", "1")
	env.mustGit(t, alice, dir, "tag", "v1")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "main", "main:refs/heads/topic", "v1")
	after := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))
	want := []string{"refs/heads/main " + before[:10] + " " + after[:10], "refs/heads/topic - " + after[:10], "refs/tags/v1 - " + after[:10]}
	start, cursor := time.Now(), ""
	wait := func(want []string) {
		t.Helper()
		var list changeList
		waitFor(t, "the changes "+strings.Join(want, ", "), func() bool {
			list = a.changes(t, made.ID, cmp.Or(cursor, "0"))
			return len(list.Changes) >= len(want)
		})
		slices.Sort(want)
		if got := list.lines(); !slices.Equal(got, want) {
			t.Errorf("changes %q, want %q", got, want)
		}
		cursor = list.Cursor
	}
	wait(want)
	t.Logf("noticed after %s", time.Since(start).Round(time.Millisecond))

	// A pull request, from its beginning to its end.
	env.mustGit(t, alice, dir, "switch", "-q", "topic")
	env.commit(t, alice, dir, "two.txt", "2")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "topic")
	head := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))
	wait([]string{"refs/heads/topic " + after[:10] + " " + head[:10]})
	var pull struct {
		Number  int64
		Created string `json:"created_at"`
	}
	env.api(t, alice, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": "Two", "head": "topic", "base": "main"}, http.StatusCreated, &pull)
	number := fmt.Sprint(pull.Number)
	wait([]string{number + " - open", "refs/pull/" + number + "/head - " + head[:10]})
	waitFor(t, "the merge", func() bool {
		status, _ := env.do(t, alice, "POST", "/api/v1/repos/"+repo+"/pulls/"+number+"/merge", map[string]any{"Do": "fast-forward-only", "head_commit_id": head})
		return status == http.StatusOK
	})
	wait([]string{number + " open merged", "refs/heads/main " + after[:10] + " " + head[:10]})

	// The forge lets an administrator close one with the time of its creation, and delete one. Neither has a newer time.
	t.Run("pull requests in the past", func(t *testing.T) {
		look := func() {
			t.Helper()
			sql(fmt.Sprintf("UPDATE followed SET due_at = now(), pulls_read_at = now() - interval '25 hours' WHERE repository_id = %d", made.ID))
		}
		env.mustGit(t, alice, dir, "push", "-q", "origin", "topic~:refs/heads/past")
		wait([]string{"refs/heads/past - " + after[:10]})
		env.commit(t, alice, dir, "three.txt", "3")
		third := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))
		env.mustGit(t, alice, dir, "push", "-q", "origin", "topic:refs/heads/past")
		wait([]string{"refs/heads/past " + after[:10] + " " + third[:10]})
		env.api(t, alice, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": "Three", "head": "past", "base": "main"}, http.StatusCreated, &pull)
		number := fmt.Sprint(pull.Number)
		wait([]string{number + " - open", "refs/pull/" + number + "/head - " + third[:10]})
		env.api(t, alice, "PATCH", "/repos/"+repo+"/issues/"+number, map[string]any{"state": "closed", "updated_at": pull.Created}, http.StatusCreated, nil)
		look()
		wait([]string{number + " open closed"})
		env.api(t, alice, "DELETE", "/repos/"+repo+"/issues/"+number, nil, http.StatusNoContent, nil)
		sql(fmt.Sprintf("UPDATE followed SET due_at = now() WHERE repository_id = %d", made.ID))
		wait([]string{number + " closed -", "refs/pull/" + number + "/head " + third[:10] + " -"})
		env.mustGit(t, alice, dir, "reset", "-q", "--hard", "HEAD~")
	})

	t.Run("a pull request that is too long", func(t *testing.T) {
		env.mustGit(t, alice, dir, "push", "-q", "origin", "topic:refs/heads/long")
		wait([]string{"refs/heads/long - " + head[:10]})
		env.commit(t, alice, dir, "four.txt", "4")
		fourth := strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", "HEAD"))
		env.mustGit(t, alice, dir, "push", "-q", "origin", "topic:refs/heads/long")
		wait([]string{"refs/heads/long " + head[:10] + " " + fourth[:10]})
		// In the forge's JSON, each of these needs six bytes.
		env.api(t, alice, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": "Long", "head": "long", "base": "main", "body": strings.Repeat("<", 1_500_000)}, http.StatusCreated, nil)
		number := fmt.Sprint(pull.Number + 1) // the answer is too long for this test too
		// The forge's message about it has the same text, so giteond refuses that too.
		sql(fmt.Sprintf("UPDATE followed SET due_at = now() WHERE repository_id = %d", made.ID)) // ten minutes later
		wait([]string{"refs/pull/" + number + "/head - " + fourth[:10]})
		if body := waitForState("late"); !strings.Contains(body, `"pull_requests"`) {
			t.Errorf("the reason is missing: %s", body)
		}
		env.api(t, alice, "PATCH", "/repos/"+repo+"/pulls/"+number, map[string]any{"body": "short"}, http.StatusCreated, nil)
		sql(fmt.Sprintf("UPDATE followed SET due_at = now(), pulls_wait = NULL WHERE repository_id = %d", made.ID))
		wait([]string{number + " - open"})
		waitForState("following")
		env.mustGit(t, alice, dir, "push", "-q", "origin", ":refs/heads/long")
		env.mustGit(t, alice, dir, "reset", "-q", "--hard", "HEAD~")
		wait([]string{"refs/heads/long " + fourth[:10] + " -", number + " open closed"})
	})

	t.Run("messages are lost", func(t *testing.T) {
		out, err := env.docker(t, "stop", env.container("giteond"))
		must(t, out, err)
		started := false
		start := func() {
			if !started {
				out, err := env.docker(t, "start", env.container("giteond"))
				must(t, out, err)
				started = true
			}
		}
		t.Cleanup(start)
		env.mustGit(t, alice, dir, "push", "-q", "origin", ":refs/heads/topic")
		time.Sleep(7 * time.Second) // longer than the forge tries to deliver
		start()
		waitUpTo(t, time.Minute, "giteond", func() bool {
			status, _, _ := a.visit(t, "GET", env.url(env.giteonHost)+"/healthz", nil)
			return status == http.StatusOK
		})
		time.Sleep(3 * time.Second)
		if list := a.changes(t, made.ID, cursor); len(list.Changes) != 0 {
			t.Errorf("control: the message was not lost: %v", list.lines())
		}
		sql(fmt.Sprintf("UPDATE followed SET due_at = now() WHERE repository_id = %d", made.ID)) // ten minutes later
		wait([]string{"refs/heads/topic " + head[:10] + " -"})
	})

	t.Run("nobody else can send messages", func(t *testing.T) {
		for _, address := range []string{"/internal/webhooks/forge/", "//internal/webhooks/forge/", "/%69nternal/webhooks/forge/", "/x/../internal/webhooks/forge/"} {
			status, to, body := (&browser{Client: env.client()}).visit(t, "POST", env.url(env.giteonHost)+address+fmt.Sprint(made.ID), url.Values{})
			if status != http.StatusNotFound || strings.Contains(body, "correlation_id") {
				t.Errorf("%s from outside = %d %s: %s", address, status, to, body)
			}
		}
		out, err := env.docker(t, "exec", env.container("forgejo"), "curl", "-s", "-o", "/dev/null", "-w", "%{http_code}", "-d", "x",
			"-H", "X-Forgejo-Signature: 00", fmt.Sprintf("http://giteond:8000/internal/webhooks/forge/%d", made.ID))
		if got := must(t, out, err); got != "401" {
			t.Errorf("from inside, with a wrong signature = %s", got)
		}
	})

	t.Run("access is taken away", func(t *testing.T) {
		b.changes(t, made.ID, "0")
		env.api(t, alice, "DELETE", "/repos/"+repo+"/collaborators/"+bob.name, nil, http.StatusNoContent, nil)
		b.giteon(t, strings.TrimSuffix(path, "following")+"changes", http.StatusNotFound)
		env.api(t, alice, "DELETE", "/repos/"+repo+"/collaborators/giteon", nil, http.StatusNoContent, nil)
		env.mustGit(t, alice, dir, "push", "-q", "origin", "HEAD:refs/heads/later")
		if body := waitForState("late"); !strings.Contains(body, `"not_shared"`) {
			t.Errorf("the reason is missing: %s", body)
		}
		do(a, "PUT", http.StatusOK)
		waitForState("following")
		wait([]string{"refs/heads/later - " + head[:10]})
	})

	t.Run("pull requests are switched off", func(t *testing.T) {
		env.api(t, alice, "PATCH", "/repos/"+repo, map[string]any{"has_pull_requests": false}, http.StatusOK, nil)
		if status, _ := env.do(t, alice, "GET", "/api/v1/repos/"+repo+"/pulls", nil); status != http.StatusNotFound {
			t.Fatalf("control: the forge still lists pull requests: %d", status)
		}
		env.mustGit(t, alice, dir, "push", "-q", "origin", ":refs/heads/later")
		wait([]string{"refs/heads/later " + head[:10] + " -"})
		waitForState("following")
	})

	t.Run("an empty repository", func(t *testing.T) {
		name := "empty-" + randomHex(3)
		var empty struct {
			ID       int64
			FullName string `json:"full_name"`
		}
		env.api(t, alice, "POST", "/user/repos", map[string]any{"name": name, "private": true}, http.StatusCreated, &empty)
		following := fmt.Sprintf("%s/api/v1/repos/%d/following", env.url(env.giteonHost), empty.ID)
		if status, _, body := a.visit(t, "PUT", following, nil); status != http.StatusOK {
			t.Fatalf("follow = %d %s", status, body)
		}
		waitFor(t, "the first look", func() bool {
			_, _, body := a.visit(t, "GET", following, nil)
			return strings.Contains(body, `"state":"following"`)
		})
		var lines []string
		for _, ref := range []string{"refs/tags/v1", "refs/heads/main"} { // a tag without a branch is still an empty repository
			env.mustGit(t, alice, dir, "push", "-q", strings.Replace(strings.TrimSpace(env.mustGit(t, alice, dir, "remote", "get-url", "origin")), repo, empty.FullName, 1), "v1^{commit}:"+ref)
			lines = append(lines, ref+" - "+after[:10])
			slices.Sort(lines)
			waitFor(t, ref, func() bool { return slices.Equal(a.changes(t, empty.ID, "0").lines(), lines) })
		}
	})

	do(a, "DELETE", http.StatusNoContent)
	do(a, "GET", http.StatusConflict)
	var hooks []any
	env.api(t, alice, "GET", "/repos/"+repo+"/hooks", nil, http.StatusOK, &hooks)
	if status, _ := env.do(t, alice, "GET", "/api/v1/repos/"+repo+"/collaborators/giteon", nil); len(hooks) != 0 || status != http.StatusNotFound {
		t.Errorf("after unfollowing, %d hooks are left, and Giteon's account = %d", len(hooks), status)
	}
}
