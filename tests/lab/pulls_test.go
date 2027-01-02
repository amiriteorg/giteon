//go:build lab

package lab

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/record"
	"github.com/amiriteorg/giteon/internal/tasks"
)

// GIT-022: people read a pull request and what others say about it, and merge exactly what they have seen.
func TestPullRequestPage(t *testing.T) {
	// The owner comes last, so that cleaning up begins with the repository.
	bob, carol, dave, alice := env.newUser(t, "bob"), env.newUser(t, "carol"), env.newUser(t, "dave"), env.newUser(t, "alice")
	repo, dir := env.newRepo(t, alice, "ferry")
	for u, right := range map[*user]string{bob: "write", carol: "read"} {
		env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+u.name, map[string]any{"permission": right}, http.StatusNoContent, nil)
	}
	env.api(t, alice, "POST", "/repos/"+repo+"/branch_protections", map[string]any{
		"rule_name": "main", "enable_push": true, "required_approvals": 1, "dismiss_stale_approvals": true,
	}, http.StatusCreated, nil)
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)

	env.mustGit(t, bob, dir, "switch", "-q", "-c", "timetable")
	push := func(text string) string {
		t.Helper()
		env.commit(t, bob, dir, "times.txt", text)
		env.mustGit(t, bob, dir, "push", "-q", "origin", "timetable")
		id := strings.TrimSpace(env.mustGit(t, bob, dir, "rev-parse", "HEAD"))
		env.waitForBranch(t, bob, repo, "timetable", id)
		return id
	}
	first := push("08:00\n09:00 <b>daily</b>\n")
	var pr struct{ Number int64 }
	env.api(t, bob, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": "Sail at nine", "head": "timetable", "base": "main", "body": "## Why\n\nSee the [times](times.txt#L2).\n"}, http.StatusCreated, &pr)
	pull := fmt.Sprintf("/repos/%s/pulls/%d", repo, pr.Number)
	env.api(t, carol, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", repo, pr.Number), map[string]any{"body": "Is it **safe**?"}, http.StatusCreated, nil)
	approve := func(commit string) {
		t.Helper()
		env.api(t, alice, "POST", pull+"/reviews", map[string]any{"event": "APPROVED", "commit_id": commit, "body": "Good.",
			"comments": []map[string]any{{"path": "times.txt", "new_position": 2, "body": "Every day?"}}}, http.StatusOK, nil)
	}

	page := fmt.Sprintf("/repositories/%d/pulls/%d", made.ID, pr.Number)
	a, b, c, d := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob), env.giteonBrowser(t, carol), env.giteonBrowser(t, dave)
	plain := func(body string) string {
		return html.UnescapeString(strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")), " "))
	}
	form := regexp.MustCompile(`action="` + page + `/merge"[^>]*>\s*<input type="hidden" name="seen" value="([^"]+)"`)
	seen := func(of *browser) string {
		t.Helper()
		if found := form.FindStringSubmatch(of.giteon(t, page, http.StatusOK)); found != nil {
			return found[1]
		}
		return ""
	}
	merge := func(of *browser, seen string) (int, string) {
		t.Helper()
		status, _, body := of.visit(t, "POST", env.url(env.giteonHost)+page+"/merge", url.Values{"seen": {seen}})
		if found := regexp.MustCompile(`(?s)role="alert">(.*?)</p>`).FindStringSubmatch(body); found != nil {
			body = found[1]
		}
		return status, body
	}
	// Giteon merges nothing that has changed in the last seconds.
	settle := func() { time.Sleep(tasks.Settled + time.Second) }
	isOpen := func() bool {
		t.Helper()
		var now struct{ Merged bool }
		env.api(t, alice, "GET", pull, nil, http.StatusOK, &now)
		return !now.Merged
	}

	// The forge looks for conflicts first.
	waitFor(t, "a form for who may write", func() bool { return seen(b) != "" })
	body := b.giteon(t, page, http.StatusOK)
	for _, part := range []string{
		`<h3 id="in-why">Why</h3>`, fmt.Sprintf(`href="/repositories/%d/files/times.txt?at=%s#L2"`, made.ID, first), "Is it <strong>safe</strong>?",
		fmt.Sprintf(`href="/repositories/%d/commits/%s"`, made.ID, first), "09:00 &lt;b&gt;daily&lt;/b&gt;",
	} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %s: %s", part, body)
		}
	}
	for _, part := range []string{"Sail at nine", " by " + bob.name + ", ", "timetable is meant for main .", "It fits.", "1 commit", "1 file +2 −0", carol.name + " wrote, "} {
		if !strings.Contains(plain(body), part) {
			t.Errorf("the page lacks %q: %s", part, plain(body))
		}
	}

	// Carol may only read, and Dave gets nothing.
	if body := c.giteon(t, page, http.StatusOK); !strings.Contains(body, "Sail at nine") || strings.Contains(body, "Merge") {
		t.Errorf("who may only read gets: %s", plain(body))
	}
	if body := d.giteon(t, page, http.StatusNotFound); strings.Contains(body, "Sail") {
		t.Errorf("somebody else gets: %s", plain(body))
	}
	nobody := &browser{Client: env.client()}
	if status, to, body := nobody.visit(t, "GET", env.url(env.giteonHost)+page, nil); status != http.StatusSeeOther || to != "/auth/login" || strings.Contains(body, "Sail") {
		t.Errorf("without a session = %d to %q: %s", status, to, body)
	}

	// The forge's rule counts here too.
	settle()
	if status, problem := merge(b, seen(b)); status != http.StatusUnprocessableEntity || !strings.Contains(problem, "Too few people have approved") || !isOpen() {
		t.Errorf("merging without an approval = %d %s", status, problem)
	}
	approve(first)
	before := seen(b)
	if text := plain(b.giteon(t, page, http.StatusOK)); !strings.Contains(text, alice.name+" approves it, ") || !strings.Contains(text, "1 comment on single lines") {
		t.Errorf("after the review: %s", text)
	}

	// What comes after somebody has looked, and after somebody has approved, isn't merged.
	second := push("08:00\n10:00\n")
	waitFor(t, "a form for the new commit", func() bool { now := seen(b); return now != "" && now != before })
	settle()
	if status, problem := merge(b, before); status != http.StatusUnprocessableEntity || !strings.Contains(problem, "has changed since you loaded the page") || !isOpen() {
		t.Errorf("merging what has changed = %d %s", status, problem)
	}
	if status, problem := merge(b, seen(b)); status != http.StatusUnprocessableEntity || !strings.Contains(problem, "Too few people have approved") || !isOpen() {
		t.Errorf("merging what nobody has approved = %d %s", status, problem)
	}
	if text := plain(b.giteon(t, page, http.StatusOK)); !strings.Contains(text, "approves it, which doesn't count any more, ") || !strings.Contains(text, "That was about an earlier commit") || !strings.Contains(text, "2 commits") {
		t.Errorf("after another push: %s", text)
	}
	approve(second)
	settle()
	now := seen(b)

	// The forge acts on what people say too. So what somebody says after that isn't merged either, until Bob has seen it.
	var issue struct{ Number int64 }
	env.api(t, alice, "POST", "/repos/"+repo+"/issues", map[string]any{"title": "When does it sail?"}, http.StatusCreated, &issue)
	env.api(t, alice, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", repo, pr.Number), map[string]any{"body": fmt.Sprintf("Closes #%d", issue.Number)}, http.StatusCreated, nil)
	settle()
	if status, problem := merge(b, now); status != http.StatusUnprocessableEntity || !strings.Contains(problem, "has changed since you loaded the page") || !isOpen() {
		t.Errorf("merging after another comment = %d %s", status, problem)
	}
	now = seen(b)
	if status, problem := merge(c, now); status != http.StatusUnprocessableEntity || problem != "Only people who may write to this repository can do that." || !isOpen() {
		t.Errorf("merging as who may only read = %d %s", status, problem)
	}
	if status, _ := merge(d, now); status != http.StatusNotFound || !isOpen() {
		t.Errorf("merging as somebody else = %d", status)
	}
	if status, _ := merge(nobody, now); status != http.StatusSeeOther || !isOpen() {
		t.Errorf("merging without a session = %d", status)
	}
	if status, problem := merge(b, now); status != http.StatusSeeOther || isOpen() {
		t.Fatalf("merging = %d %s", status, problem)
	}
	env.mustGit(t, alice, dir, "fetch", "-q", "origin", "main")
	env.mustGit(t, alice, dir, "merge-base", "--is-ancestor", second, "FETCH_HEAD")
	waitFor(t, "the end of the issue that the comment names", func() bool {
		var now struct{ State string }
		env.api(t, alice, "GET", fmt.Sprintf("/repos/%s/issues/%d", repo, issue.Number), nil, http.StatusOK, &now)
		return now.State == "closed"
	})

	// The page stays, also without the branch.
	env.mustGit(t, bob, dir, "push", "-q", "origin", "--delete", "timetable")
	waitFor(t, "the page to show what was merged", func() bool {
		text := plain(c.giteon(t, page, http.StatusOK))
		return strings.Contains(text, bob.name+" merged it, ") && strings.Contains(text, "2 commits") && strings.Contains(text, "1 file +2 −0") && strings.Contains(text, "Is it safe ?")
	})
	if seen(b) != "" {
		t.Error("there is still a form")
	}

	// The record says it too, and that no agent has made this.
	var me struct{ ID int64 }
	env.api(t, bob, "GET", "/user", nil, http.StatusOK, &me)
	copied, merged := a.giteon(t, fmt.Sprintf("/api/v1/repos/%d/record", made.ID), http.StatusOK), 0
	for line := range strings.Lines(copied) {
		var l struct{ Entry record.Entry }
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if e := l.Entry; e.What == record.Merged {
			if merged++; e.Person != me.ID || e.Pull != pr.Number || e.Commit != second || e.Into != "main" || e.Agent != "" || e.Issue != 0 {
				t.Errorf("the record says %+v", e)
			}
		}
	}
	if merged != 1 {
		t.Errorf("the record has %d merges: %s", merged, copied)
	}
}
