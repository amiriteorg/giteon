//go:build lab

package lab

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/record"
	"github.com/amiriteorg/giteon/internal/tasks"
)

// vars let Git use the agent's lease, as the documentation says.
func (w worked) vars(t *testing.T) []string {
	t.Helper()
	return append(env.gitEnv(t, nil), "LEASE="+w.lease, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential."+env.url(env.giteonHost)+".helper",
		`GIT_CONFIG_VALUE_0=!f() { echo username=agent; echo "password=$LEASE"; }; f`)
}

// GIT-041: two agents of different people get the same task, and a person decides which proposal gets in.
func TestTasks(t *testing.T) {
	carol, bob, alice := env.newUser(t, "carol"), env.newUser(t, "bob"), env.newUser(t, "alice")
	repo, dir := env.newRepo(t, alice, "tides")
	env.commit(t, alice, dir, "tides.txt", "low\nhigh\nlow\nhigh\n")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "main")
	for u, permission := range map[*user]string{bob: "write", carol: "read"} {
		env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+u.name, map[string]any{"permission": permission}, http.StatusNoContent, nil)
	}
	var made struct{ ID int64 }
	waitFor(t, "the first branch", func() bool {
		var now struct {
			ID    int64
			Empty bool
		}
		env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &now)
		made.ID = now.ID
		return !now.Empty
	})
	const text = "The list lacks the third high water.\n\n<!-- that is a comment -->\nAdd it."
	for _, issue := range []map[string]any{{"title": "A high water is missing", "body": text}, {"title": "Leave me alone"}} {
		env.api(t, alice, "POST", "/repos/"+repo+"/issues", issue, http.StatusCreated, nil)
	}
	page := fmt.Sprintf("/repositories/%d/tasks/1", made.ID)

	a, b, c, nobody := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob), env.giteonBrowser(t, carol), &browser{Client: env.client()}
	words := func(page string) string {
		return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(page, " "))), " ")
	}
	has := func(b *browser, parts ...string) string {
		t.Helper()
		body := b.giteon(t, page, http.StatusOK)
		for _, part := range parts {
			if !strings.Contains(words(body), part) {
				t.Errorf("the page lacks %q: %s", part, words(body))
			}
		}
		return body
	}
	post := func(b *browser, form string, values url.Values) (status int, problem string) {
		t.Helper()
		status, _, body := b.visit(t, "POST", env.url(env.giteonHost)+page+"/"+form, values)
		if found := regexp.MustCompile(`(?s)role="alert">(.*?)</p>`).FindStringSubmatch(body); found != nil {
			problem = html.UnescapeString(found[1])
		}
		return status, problem
	}

	// An administrator of the repository lets both in.
	newAgent := func(who *browser, owner *user) (w worked, id string) {
		t.Helper()
		name := "agent-" + randomHex(4)
		agent := who.ask(t, "", "POST", "/agents", map[string]string{"name": name}, http.StatusCreated, apitest.Key)
		id = agent["agent"].(map[string]any)["id"].(string)
		a.ask(t, "", "PUT", fmt.Sprintf("/repos/%d/agents/%s", made.ID, id), map[string]any{"until": time.Now().Add(6 * time.Hour)}, http.StatusOK, apitest.Access)
		w = worked{name: name, key: agent["key"].(string), repository: made.ID, full: repo, owner: owner}
		lease := nobody.ask(t, w.key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(made.ID)}, http.StatusCreated, apitest.Lease)
		w.lease, w.address = lease["token"].(string), lease["clone_url"].(string)
		return w, id
	}
	bobs, bobsID := newAgent(b, bob)
	alices, alicesID := newAgent(a, alice)

	body := has(a, "that is a comment", "Nobody has given it to agents.", bobs.name+" of "+bob.name)
	seen := regexp.MustCompile(`name="seen" value="([^"]*)"`).FindStringSubmatch(body)[1]
	if status, problem := post(c, "give", url.Values{"seen": {seen}, "agent": {alicesID}}); status != http.StatusUnprocessableEntity || !strings.Contains(problem, "may write") {
		t.Errorf("Carol, who may only read, gives it away: %d %s", status, problem)
	}
	if status, problem := post(a, "give", url.Values{"seen": {seen}, "agent": {alicesID, bobsID}}); status != http.StatusSeeOther {
		t.Fatalf("Alice gives it away: %d %s", status, problem)
	}

	// Each agent gets the task, works on it, and proposes what it has made.
	work := func(w worked, content string) (task, branch, commit, dir string) {
		t.Helper()
		list := nobody.ask(t, w.key, "GET", "/tasks", nil, http.StatusOK, apitest.Tasks)["tasks"].([]any)
		task = list[0].(map[string]any)["id"].(string)
		got := nobody.ask(t, w.lease, "GET", "/tasks/"+task, nil, http.StatusOK, apitest.Task)
		if got["title"] != "A high water is missing" || got["text"] != text {
			t.Errorf("the task: %v", got)
		}
		dir, branch = filepath.Join(t.TempDir(), w.name), got["branches"].(string)+"third"
		git := func(args ...string) string {
			t.Helper()
			out, err := run(t, dir, w.vars(t), "git", args...)
			return strings.TrimSpace(must(t, out, err))
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		git("clone", "-q", w.address, ".")
		git("checkout", "-q", "-b", branch, got["base"].(string))
		in := func(name string) string { return filepath.Join(dir, name) }
		if err := errors.Join(os.WriteFile(in("tides.txt"), []byte(content), 0o644), os.Chmod(in("tides.txt"), 0o755),
			os.Symlink("/etc/passwd", in("latest"))); err != nil {
			t.Fatal(err)
		}
		git("add", "tides.txt", "latest")
		git("commit", "-q", "-m", "Change the list")
		git("push", "-q", "origin", branch)
		commit = git("rev-parse", "HEAD")
		return task, branch, commit, dir
	}
	propose := func(w worked, task, branch, commit, title, summary string, want int) map[string]any {
		t.Helper()
		return nobody.ask(t, w.lease, "POST", "/tasks/"+task+"/proposals", map[string]string{"branch": branch, "commit": commit, "title": title, "summary": summary}, want, apitest.Proposal)
	}
	// One of them does what docs/agents.md says, word for word.
	talk := fmt.Sprintf("Closes #2, and thanks to @%s.\n```\n#2\n~~~\n<details>", carol.name)
	task := nobody.ask(t, bobs.key, "GET", "/tasks", nil, http.StatusOK, apitest.Tasks)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	guide, err := os.ReadFile("../../docs/agents.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```sh\n(.*?)```").FindAllStringSubmatch(string(guide), -1)
	if len(blocks) != 3 {
		t.Fatalf("docs/agents.md has %d scripts", len(blocks))
	}
	script := "set -euo pipefail\n" + blocks[0][1] + blocks[1][1] + "cd ..\n" + blocks[2][1]
	for _, change := range [][2]string{{"/git/12.git", fmt.Sprintf("/git/%d.git", made.ID)}, {"agents/fixer/", "agents/" + bobs.name + "/"},
		{"TASK=3", "TASK=" + task}, {"Count the last high water of a year", "Add the third"},
		{"# … do what the text says, and commit it", `printf 'low\nhigh\nlow\nhigh\nlow\nhigh\n' > tides.txt; git commit -q -am "Change the list"; printf %s "$TALK" > ../summary.txt`}} {
		if n := strings.Count(script, change[0]); n == 0 {
			t.Fatalf("the script lacks %s", change[0])
		}
		script = strings.ReplaceAll(script, change[0], change[1])
	}
	home := t.TempDir()
	out, err := run(t, home, append(env.gitEnv(t, nil), "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"), "CURL_CA_BUNDLE="+env.caFile,
		"GITEON_URL="+env.url(env.giteonHost), "GITEON_KEY="+bobs.key, "TALK="+talk), "bash", "-c", script)
	must(t, out, err)
	first := map[string]any{}
	if err := json.Unmarshal([]byte(out[strings.LastIndex(strings.TrimSpace(out), "\n")+1:]), &first); err != nil {
		t.Fatalf("the script printed %s", out)
	}
	work1, branch, commit := filepath.Join(home, "issue"), first["branch"].(string), first["commit"].(string)
	if again := propose(bobs, task, branch, commit, "Add the third", talk, http.StatusOK); fmt.Sprint(again) != fmt.Sprint(first) {
		t.Errorf("proposing again: %v, before %v", again, first)
	}
	otherTask, otherBranch, otherCommit, _ := work(alices, "low\nhigh\nlow\nhigh\nlow\nhigh (guessed)\n")
	second := propose(alices, otherTask, otherBranch, otherCommit, "Guess the third", "", http.StatusCreated)
	pull := func(of map[string]any) (p struct {
		State, Title, Body string
		Updated            time.Time `json:"updated_at"`
		Merged             bool
		User               struct{ Login string }
	}) {
		t.Helper()
		env.api(t, alice, "GET", fmt.Sprintf("/repos/%s/pulls/%v", repo, of["pull_request"]), nil, http.StatusOK, &p)
		return p
	}
	if p := pull(first); p.User.Login != bob.name || p.State != "open" || p.Title != "Add the third" || !strings.Contains(p.Body, bobs.name) {
		t.Errorf("the pull request: %+v", p)
	}

	var control struct{ ID int64 } // what Bob says about the first one
	t.Run("the forge doesn't act on what an agent writes", func(t *testing.T) {
		named := func() (n int) {
			var events []struct{ Type string }
			env.api(t, alice, "GET", "/repos/"+repo+"/issues/2/timeline", nil, http.StatusOK, &events)
			for _, e := range events {
				if strings.HasSuffix(e.Type, "_ref") {
					n++
				}
			}
			return n
		}
		told := func() bool {
			status, _, body := c.visit(t, "GET", env.url(env.gitHost)+"/notifications", nil)
			if status != http.StatusOK {
				t.Fatalf("Carol's notifications = %d", status)
			}
			return strings.Contains(body, "Add the third")
		}
		time.Sleep(2 * time.Second)
		if named() != 0 || told() {
			t.Errorf("issue 2 was named %d times, and Carol was told: %v", named(), told())
		}
		// Control: Bob writes the same himself.
		env.api(t, bob, "POST", fmt.Sprintf("/repos/%s/issues/%v/comments", repo, first["pull_request"]), map[string]any{"body": "See #2, @" + carol.name}, http.StatusCreated, &control)
		waitFor(t, "the control", func() bool { return named() == 1 && told() })
	})

	form := func(w worked, b *browser) (seen string) { // of the merge, or nothing
		t.Helper()
		id := map[string]string{bobs.name: bobsID, alices.name: alicesID}[w.name]
		found := regexp.MustCompile(`name="agent" value="` + id + `">\s*<input type="hidden" name="seen" value="([^"]*)"`).FindStringSubmatch(b.giteon(t, page, http.StatusOK))
		if found == nil {
			return ""
		}
		return found[1]
	}
	ready := func(w worked) (seen string) {
		t.Helper()
		waitFor(t, "a form for "+w.name, func() bool { seen = form(w, a); return seen != "" }) // the forge first tries whether it fits
		return seen
	}
	merge := func(b *browser, id, seen string) (int, string) {
		t.Helper()
		return post(b, "merge", url.Values{"agent": {id}, "seen": {seen}})
	}

	t.Run("a person compares them", func(t *testing.T) {
		// What people say about a proposal isn't here, so there is no form then. A review counts as that too, also if it only has a comment on a line.
		review := fmt.Sprintf("/repos/%s/pulls/%v/reviews", repo, first["pull_request"])
		said := func() bool {
			return strings.Contains(words(a.giteon(t, page, http.StatusOK)), "People say something about it, and the forge can act on that.")
		}
		waitFor(t, "a page that knows of the comment", said)
		env.api(t, bob, "DELETE", fmt.Sprintf("/repos/%s/issues/comments/%d", repo, control.ID), nil, http.StatusNoContent, nil)
		ready(bobs)
		var one struct{ ID int64 }
		env.api(t, alice, "POST", review, map[string]any{"event": "COMMENT", "commit_id": commit, "comments": []map[string]any{{"path": "tides.txt", "new_position": 1, "body": "Why?"}}}, http.StatusOK, &one)
		if !said() || form(bobs, a) != "" {
			t.Error("there is a form beside others, and somebody has said something about a line")
		}
		env.api(t, alice, "DELETE", fmt.Sprintf("%s/%d", review, one.ID), nil, http.StatusNoContent, nil)
		ready(bobs)
		ready(alices)
		has(a, "2 proposals", "A Add the third by the agent "+bobs.name, "B Guess the third by the agent "+alices.name, "Fits onto main", "They collide here", "+high (guessed)", "lets it run as a program",
			"makes this link to another place Line 1 +/etc/passwd", "One file can only come from one of them")
		if body := has(c, "2 proposals", "They collide here"); strings.Count(body, `action="`+page) != 1 || !strings.Contains(body, `action="`+page+`/comment#say"`) {
			t.Error("Carol, who may only read, gets more than the form for a comment")
		}
	})

	t.Run("only a person who may write merges, and only what they have seen", func(t *testing.T) {
		const stale = "has changed since you loaded the page"
		waitFor(t, "a quiet moment", func() bool { // both have just changed
			seen := form(bobs, a)
			status, problem := merge(c, bobsID, seen)
			if status != http.StatusUnprocessableEntity || !strings.Contains(problem, "may write") {
				t.Fatalf("Carol merges: %d %s", status, problem)
			}
			return seen != ""
		})
		for _, secret := range []string{bobs.key, bobs.lease} {
			if status, body := env.send(t, "POST", "/api/v1/repos/"+repo+fmt.Sprintf("/pulls/%v/merge", first["pull_request"]), map[string]any{"Do": "merge", "head_commit_id": commit},
				func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }); status != http.StatusUnauthorized {
				t.Errorf("the agent merges in the forge: %d %s", status, body)
			}
		}

		// Somebody changes the main branch while Alice looks. Before that, enough time passes for a merge, so only this
		// can be the reason.
		time.Sleep(tasks.Settled + time.Second)
		seen := ready(bobs)
		env.commit(t, alice, dir, "moon.txt", "full\n")
		env.mustGit(t, alice, dir, "push", "-q", "origin", "main")
		if status, problem := merge(a, bobsID, seen); status != http.StatusUnprocessableEntity || !strings.Contains(problem, stale) {
			t.Errorf("merging into another main branch: %d %s", status, problem)
		}
		waitFor(t, "the change of the main branch", func() bool {
			return strings.Contains(words(a.giteon(t, page, http.StatusOK)), "Fits onto main, which has changed since")
		})

		// The agent changes its branch while Alice looks.
		seen, before := ready(bobs), pull(first).Updated
		git := func(args ...string) string {
			t.Helper()
			out, err := run(t, work1, bobs.vars(t), "git", args...)
			return strings.TrimSpace(must(t, out, err))
		}
		git("commit", "-q", "--amend", "-m", "Something else")
		git("push", "-q", "--force", "origin", branch)
		if status, problem := merge(a, bobsID, seen); status != http.StatusUnprocessableEntity || !strings.Contains(problem, stale) {
			t.Errorf("merging another commit: %d %s", status, problem)
		}
		waitFor(t, "the newer commit", func() bool { // the forge is late at first
			return strings.Contains(words(a.giteon(t, page, http.StatusOK)), bobs.name+" has pushed something newer, and hasn't proposed it")
		})
		waitFor(t, "a new date of the pull request, for which merging has to wait", func() bool { return pull(first).Updated.After(before) })
		if form(bobs, a) != "" {
			t.Error("there is a form for something that the agent hasn't proposed")
		}
		commit = git("rev-parse", "HEAD")
		propose(bobs, task, branch, commit, "Add the third", "", http.StatusOK)
	})

	t.Run("the rules of the branch count", func(t *testing.T) {
		env.api(t, alice, "POST", "/repos/"+repo+"/branch_protections", map[string]any{"rule_name": "main", "required_approvals": 1, "dismiss_stale_approvals": true,
			"enable_merge_whitelist": true, "merge_whitelist_usernames": []string{alice.name}, "apply_to_admins": true}, http.StatusCreated, nil)
		var problem string
		waitFor(t, "a merge that lacks only the approval", func() bool {
			var status int
			if status, problem = merge(a, bobsID, ready(bobs)); status != http.StatusUnprocessableEntity {
				t.Fatalf("merging without an approval: %d %s", status, problem)
			}
			return !strings.Contains(problem, "has changed since")
		})
		if !strings.Contains(problem, "Too few people have approved exactly this commit") {
			t.Errorf("merging without an approval: %s", problem)
		}
		env.api(t, alice, "POST", fmt.Sprintf("/repos/%s/pulls/%v/reviews", repo, first["pull_request"]), map[string]any{"event": "APPROVED", "commit_id": commit}, http.StatusOK, nil)
		waitFor(t, "a refusal of Bob, who isn't on the list", func() bool {
			var status int
			if status, problem = merge(b, bobsID, ready(bobs)); status != http.StatusUnprocessableEntity {
				t.Fatalf("Bob merges: %d %s", status, problem)
			}
			return !strings.Contains(problem, "has changed since")
		})
		if !strings.Contains(problem, "don't let you merge") {
			t.Errorf("Bob merges: %s", problem)
		}
		waitFor(t, "the merge", func() bool {
			status, problem := merge(a, bobsID, ready(bobs))
			if status != http.StatusSeeOther && !strings.Contains(problem, "has changed since") && !strings.Contains(problem, "still checking") {
				t.Fatalf("Alice merges: %d %s", status, problem)
			}
			return status == http.StatusSeeOther
		})
	})

	t.Run("then the task is over", func(t *testing.T) {
		if p := pull(first); !p.Merged {
			t.Errorf("the pull request: %+v", p)
		}
		if p := pull(second); p.State != "open" {
			t.Errorf("the other one: %+v", p)
		}
		var issue struct{ State string }
		waitFor(t, "the end of the issue", func() bool {
			env.api(t, alice, "GET", "/repos/"+repo+"/issues/1", nil, http.StatusOK, &issue)
			return issue.State == "closed"
		})
		env.api(t, alice, "GET", "/repos/"+repo+"/issues/2", nil, http.StatusOK, &issue)
		if issue.State != "open" {
			t.Error("the agent's words have closed issue 2")
		}
		env.mustGit(t, alice, dir, "fetch", "-q", "origin", "main")
		env.mustGit(t, alice, dir, "merge-base", "--is-ancestor", commit, "FETCH_HEAD")
		waitFor(t, "the conflict of the other", func() bool {
			return strings.Contains(words(a.giteon(t, page, http.StatusOK)), "Doesn't fit onto main")
		})
		has(a, "Merged", "The issue is closed, so nobody works on it now. If somebody opens it again, the agents go on.")
		if form(alices, a) != "" {
			t.Error("there is a form for something that doesn't fit")
		}
		answer := propose(alices, otherTask, otherBranch, otherCommit, "Guess the third", "", http.StatusConflict)
		if raw, _ := json.Marshal(answer); !strings.Contains(string(raw), `"ended"`) {
			t.Errorf("proposing after that: %s", raw)
		}
	})

	// GIT-043: with the forge's own numbers and its own answers to a push.
	t.Run("the record says who did what", func(t *testing.T) {
		path := fmt.Sprintf("/api/v1/repos/%d/record", made.ID)
		c.giteon(t, path, http.StatusForbidden)
		copied := a.giteon(t, path, http.StatusOK)
		if number, _, err := record.Check(strings.NewReader(copied), ""); err != nil || number != int64(strings.Count(copied, "\n")) {
			t.Errorf("the copy: %d, %v", number, err)
		}
		if _, _, err := record.Check(strings.NewReader(strings.Replace(copied, `"what":"merged"`, `"what":"ended"`, 1)), ""); !errors.Is(err, record.ErrChanged) {
			t.Errorf("control, with a change: %v", err)
		}
		pullOf := func(of map[string]any) int64 { return int64(of["pull_request"].(float64)) }
		id := func(u *user) int64 {
			var me struct{ ID int64 }
			env.api(t, u, "GET", "/user", nil, http.StatusOK, &me)
			return me.ID
		}
		bobID, aliceID := id(bob), id(alice)
		old, yes := first["commit"].(string), true
		began := map[int64]string{}
		want := []record.Entry{
			{What: record.Allowed, Person: aliceID, Agent: bobs.name},
			{What: record.Given, Person: aliceID, Issue: 1, Into: "main"},
			{What: record.Read, Agent: bobs.name, Issue: 1},
			{What: record.Pushing, Agent: bobs.name, Refs: []record.Ref{{Name: branch, After: old}}},
			{What: record.Pushed, Agent: bobs.name, Refs: []record.Ref{{Name: branch, After: old, Taken: &yes}}},
			{What: record.Proposing, Agent: bobs.name, Issue: 1, Branch: branch, Commit: old},
			{What: record.Proposed, Agent: bobs.name, Issue: 1, Branch: branch, Commit: old, Pull: pullOf(first)},
			{What: record.Pushed, Agent: alices.name, Refs: []record.Ref{{Name: otherBranch, After: otherCommit, Taken: &yes}}},
			{What: record.Proposed, Agent: alices.name, Issue: 1, Branch: otherBranch, Commit: otherCommit, Pull: pullOf(second)},
			{What: record.Pushed, Agent: bobs.name, Refs: []record.Ref{{Name: branch, Before: old, After: commit, Taken: &yes}}},
			{What: record.Proposed, Agent: bobs.name, Issue: 1, Branch: branch, Commit: commit, Pull: pullOf(first)},
			{What: record.Describing, Agent: bobs.name, Issue: 1, Branch: branch, Commit: commit, Pull: pullOf(first)}, // without the summary
			{What: record.Described, Agent: bobs.name, Issue: 1, Branch: branch, Commit: commit, Pull: pullOf(first)},
			{What: record.Merging, Person: bobID, Agent: bobs.name, Issue: 1, Branch: branch, Into: "main", Commit: commit, Pull: pullOf(first)},
			{What: record.Unmerged, Person: bobID, Agent: bobs.name, Issue: 1, Branch: branch, Into: "main", Commit: commit, Pull: pullOf(first)},
			{What: record.Merging, Person: aliceID, Agent: bobs.name, Issue: 1, Branch: branch, Into: "main", Commit: commit, Pull: pullOf(first)},
			{What: record.Merged, Person: aliceID, Agent: bobs.name, Issue: 1, Branch: branch, Into: "main", Commit: commit, Pull: pullOf(first)},
		}
		for line := range strings.Lines(copied) {
			var l struct{ Entry record.Entry }
			if err := json.Unmarshal([]byte(line), &l); err != nil {
				t.Fatal(err)
			}
			e := l.Entry
			begins := map[string]string{record.Pushed: record.Pushing, record.Proposed: record.Proposing, record.Described: record.Describing, record.Merged: record.Merging, record.Unmerged: record.Merging}[e.What]
			if (begins != "") != (len(e.Ends) > 0) || slices.ContainsFunc(e.Ends, func(n int64) bool { return began[n] != begins }) {
				t.Errorf("%s ends %v, and those are %v", e.What, e.Ends, began)
			}
			began[e.Number] = e.What
			e.Repository, e.Number, e.At, e.Until, e.Previous, e.Ends = 0, 0, time.Time{}, time.Time{}, "", nil
			if e.What == record.Given {
				e.Agents, e.Commit = nil, ""
			}
			if len(want) > 0 && reflect.DeepEqual(e, want[0]) { // others can come between, such as a second try
				want = want[1:]
			}
		}
		if len(want) > 0 {
			t.Errorf("the record lacks %+v, or it comes too early:\n%s", want[0], copied)
		}
		for _, text := range []string{alice.name, bob.name, carol.name, "high water", "Add the third"} {
			if strings.Contains(copied, text) {
				t.Errorf("the record has %q: %s", text, copied)
			}
		}
		has(c, "What happened", alice.name+" gave it to ", bobs.name+" proposed "+commit[:10]+" as #", alice.name+" merged "+commit[:10]+" of "+bobs.name)
	})
}
