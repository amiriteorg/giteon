//go:build lab

package lab

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/tasks"
)

// trial is a repository of Alice, in which an agent of Bob has a task.
type trial struct {
	*testing.T
	alice, bob   *user
	a, nobody    *browser
	repo, dir    string // hers
	page         string
	agent        worked
	id, task     string // of the agent, and what it has to do
	work, branch string // where it works
}

func newTrial(t *testing.T, prepare func(r *trial)) *trial {
	r := &trial{T: t, bob: env.newUser(t, "bob"), alice: env.newUser(t, "alice"), nobody: &browser{Client: env.client()}}
	r.repo, r.dir = env.newRepo(t, r.alice, "waves")
	env.commit(t, r.alice, r.dir, "waves.txt", "one\ntwo\nthree\n")
	env.commit(t, r.alice, r.dir, "door.txt", "open\n")
	env.mustGit(t, r.alice, r.dir, "push", "-q", "origin", "main")
	env.api(t, r.alice, "PUT", "/repos/"+r.repo+"/collaborators/"+r.bob.name, map[string]any{"permission": "write"}, http.StatusNoContent, nil)
	var repo struct {
		ID    int64
		Empty bool
	}
	waitFor(t, "the first branch", func() bool {
		env.api(t, r.alice, "GET", "/repos/"+r.repo, nil, http.StatusOK, &repo)
		return !repo.Empty
	})
	if prepare != nil {
		prepare(r)
	}
	env.api(t, r.alice, "POST", "/repos/"+r.repo+"/issues", map[string]any{"title": "Count the waves"}, http.StatusCreated, nil)
	r.page = fmt.Sprintf("/repositories/%d/tasks/1", repo.ID)
	r.a = env.giteonBrowser(t, r.alice)
	b := env.giteonBrowser(t, r.bob)

	name := "agent-" + randomHex(4)
	made := b.ask(t, "", "POST", "/agents", map[string]string{"name": name}, http.StatusCreated, apitest.Key)
	r.id = made["agent"].(map[string]any)["id"].(string)
	r.a.ask(t, "", "PUT", fmt.Sprintf("/repos/%d/agents/%s", repo.ID, r.id), map[string]any{"until": time.Now().Add(6 * time.Hour)}, http.StatusOK, apitest.Access)
	r.agent = worked{name: name, key: made["key"].(string), repository: repo.ID, full: r.repo, owner: r.bob}
	lease := r.nobody.ask(t, r.agent.key, "POST", "/leases", map[string]any{"repository": fmt.Sprint(repo.ID)}, http.StatusCreated, apitest.Lease)
	r.agent.lease, r.agent.address = lease["token"].(string), lease["clone_url"].(string)

	seen, _ := r.form("give")
	if status, problem := r.post("give", url.Values{"seen": {seen}, "agent": {r.id}}); status != http.StatusSeeOther {
		t.Fatalf("giving = %d %s", status, problem)
	}
	r.task = r.nobody.ask(t, r.agent.key, "GET", "/tasks", nil, http.StatusOK, apitest.Tasks)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	r.work, r.branch = filepath.Join(t.TempDir(), "work"), "agents/"+name+"/count"
	if err := os.Mkdir(r.work, 0o755); err != nil {
		t.Fatal(err)
	}
	r.does("git clone -q " + r.agent.address + " .; git switch -q -c " + r.branch)
	return r
}

func (r *trial) shell(dir string, vars []string, script string) string {
	r.Helper()
	out, err := run(r.T, dir, vars, "bash", "-euo", "pipefail", "-c", script)
	return strings.TrimSpace(must(r.T, out, err))
}

// owns runs something as Alice, and does something as the agent.
func (r *trial) owns(script string) string { return r.shell(r.dir, env.gitEnv(r.T, r.alice), script) }
func (r *trial) does(script string) string { return r.shell(r.work, r.agent.vars(r.T), script) }

// commits pushes what a script has made to the agent's branch, and returns the commit.
func (r *trial) commits(script string) string {
	r.Helper()
	r.does(script + "\ngit push -q -f origin " + r.branch)
	return r.does("git rev-parse HEAD")
}

const counts = "printf 'one\\nmany\\nthree\\n' > waves.txt; git commit -q -m 'Count them' waves.txt"

// heavy adds a commit whose lines the forge counts for longer than Giteon waits.
const heavy = `
	h=$(awk 'BEGIN { for (i = 0; i < 240000; i++) print "a line of some eighty characters, so that there are many of them in this big file" }' | git hash-object -w --stdin)
	for i in $(seq 1500); do printf '100644 %s\theavy/%d\n' $h $i; done | git update-index --add --index-info; git commit -q -m Heavy`

func (r *trial) proposes(branch, commit string, want int) map[string]any {
	r.Helper()
	schema := apitest.Proposal
	if want >= 400 {
		schema = apitest.Error
	}
	return r.nobody.ask(r.T, r.agent.lease, "POST", "/tasks/"+r.task+"/proposals", map[string]string{"branch": branch, "commit": commit, "title": "Count them", "summary": "I counted."}, want, schema)
}

// form returns what the page puts into a form, or nothing if there is none, and the text of the page.
func (r *trial) form(action string) (seen, text string) {
	r.Helper()
	body := r.a.giteon(r.T, r.page, http.StatusOK)
	if found := regexp.MustCompile(`(?s)action="` + r.page + "/" + action + `".*?name="seen" value="([^"]*)"`).FindStringSubmatch(body); found != nil {
		seen = found[1]
	}
	return seen, strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")), " ")
}

func (r *trial) post(form string, values url.Values) (status int, problem string) {
	r.Helper()
	status, _, body := r.a.visit(r.T, "POST", env.url(env.giteonHost)+r.page+"/"+form, values)
	if found := regexp.MustCompile(`(?s)role="alert">(.*?)</p>`).FindStringSubmatch(body); found != nil {
		problem = found[1]
	}
	return status, problem
}

func (r *trial) merges(seen string) (int, string) {
	r.Helper()
	return r.post("merge", url.Values{"agent": {r.id}, "seen": {seen}})
}

type opened struct {
	Number  int64
	Updated time.Time `json:"updated_at"`
}

// waiting returns the open ones. The forge counts no lines for this list.
func (r *trial) waiting() (list []opened) {
	env.api(r.T, r.alice, "GET", "/repos/"+r.repo+"/issues?type=pulls&state=open", nil, http.StatusOK, &list)
	return list
}

// another makes one more agent that may work in the repository, and returns its number.
func (r *trial) another() (id string) {
	id = r.a.ask(r.T, "", "POST", "/agents", map[string]string{"name": "agent-" + randomHex(4)}, http.StatusCreated, apitest.Key)["agent"].(map[string]any)["id"].(string)
	r.a.ask(r.T, "", "PUT", fmt.Sprintf("/repos/%d/agents/%s", r.agent.repository, id), map[string]any{"until": time.Now().Add(time.Hour)}, http.StatusOK, apitest.Access)
	return id
}

func (r *trial) pulls() (list []opened) {
	env.api(r.T, r.alice, "GET", "/repos/"+r.repo+"/pulls?state=all&limit=50", nil, http.StatusOK, &list)
	return list
}

// An agent could bring in somebody's work and undo it in the same merge. Git then takes it back from the main branch too, and
// the forge's lines don't show that.
func TestAProposalUndoesSomething(t *testing.T) {
	r := newTrial(t, func(r *trial) {
		r.owns(`git switch -q -c shut; echo shut > door.txt; git commit -q -m "Shut the door" door.txt; git push -q origin shut; sleep 2
			git switch -q main; echo hello > README; git add README; git commit -q -m Readme; git push -q origin main`)
	})
	r.owns(`git merge -q --no-ff -m "Shut it" shut; git push -q origin main`)
	r.proposes(r.branch, r.commits("git fetch -q; git merge -q -s ours -m 'Bring it in' origin/shut; "+counts), http.StatusCreated)
	var text string
	waitFor(t, "a proposal that fits", func() bool { _, text = r.form("merge"); return strings.Contains(text, "Fits onto main") })
	if seen, _ := r.form("merge"); seen != "" || strings.Contains(text, "door.txt") || !strings.Contains(text, "Merging it could do more than its lines say") {
		t.Errorf("form = %v: %s", seen != "", text)
	}

	// Control: that really happens, and one commit on top of the main branch is fine.
	if got := r.owns("git fetch -q; git switch -q --detach origin/main; git merge -q --no-edit origin/" + r.branch + "; cat door.txt; git switch -q main"); !strings.HasSuffix(got, "open") {
		t.Errorf("control: Git merges it, and the door is %q", got)
	}
	r.proposes(r.branch, r.commits("git fetch -q; git reset -q --hard origin/main; printf '\\0\\1' > picture; git add picture; git commit -q -m Picture; "+counts), http.StatusOK)
	waitFor(t, "a picture", func() bool { _, text = r.form("merge"); return strings.Contains(text, "makes this file Git doesn") })
	if seen, _ := r.form("merge"); seen != "" || !strings.Contains(text, "show all that changes in its files") {
		t.Errorf("with a picture: form = %v: %s", seen != "", text)
	}
	r.proposes(r.branch, r.commits("git reset -q --hard origin/main; "+counts), http.StatusOK)
	waitFor(t, "the merge", func() bool {
		seen, _ := r.form("merge")
		if seen == "" {
			return false
		}
		status, problem := r.merges(seen)
		if status != http.StatusSeeOther && !strings.Contains(problem, "has changed since") { // it has to wait after a push
			t.Fatalf("control: merging = %d %s", status, problem)
		}
		return status == http.StatusSeeOther
	})
	if got := r.owns("git fetch -q; git show origin/main:door.txt origin/main:waves.txt"); got != "shut\none\nmany\nthree" {
		t.Errorf("control: after merging, main has %q", got)
	}
}

// A form is only there if the lines are all that the forge has counted. This has everything in it that lines can say, and a file in
// which Git finds other lines when it counts than when it writes them.
func TestAProposalWithEverything(t *testing.T) {
	const shuffled = `awk -v s=%d 'BEGIN { srand(s); for (i = 0; i < 400; i++) print int(rand() * 12) }' > "shuffled  file"; `
	r := newTrial(t, func(r *trial) {
		r.owns(fmt.Sprintf(shuffled, 1) + `seq 40 > moved; seq 9 > gone; seq 9 > "a b"; printf 'x\0' | tee picture > map; echo run > run; echo old > becomes; printf end > end
			git add .; git commit -q -m More; git push -q origin main`)
	})
	commit := r.commits(fmt.Sprintf(shuffled, 2) + `git rm -q gone picture; git mv moved $'to "the\tü'; echo 41 >> $'to "the\tü'; echo 10 >> "a b"; chmod +x run
		ln -sf /etc/passwd becomes; ln -sf /etc/hosts map; printf END > end; : > empty; echo '--- a' > dashes; echo '{}' >> dashes; git add .; git commit -q -m Everything; ` + counts)
	lines := func(algorithm string) string {
		return r.does("git diff --shortstat --diff-algorithm=" + algorithm + " origin/main HEAD")
	}
	if one, other := lines("myers"), lines("histogram"); one == other {
		t.Errorf("control: Git finds as many lines in both ways: %s", one)
	}
	var added, removed int // of the lines that the forge sends. Git doesn't count that of the link where there was something else without lines
	if _, err := fmt.Sscanf(strings.SplitAfterN(lines("histogram"), ", ", 2)[1], "%d insertions(+), %d deletions(-)", &added, &removed); err != nil {
		t.Fatal(err)
	}
	r.proposes(r.branch, commit, http.StatusCreated)
	var seen, text string
	waitFor(t, "a form", func() bool { seen, text = r.form("merge"); return seen != "" })
	for _, part := range []string{"shuffled file", "calls it to &#34;the‹U+0009›ü", "makes this link to another place", "deletes this file", "lets it run as a program", "It is empty.", "(no newline at the end)", "+--- a",
		fmt.Sprintf("+%d −%d Fits onto main", added+1, removed)} {
		if !strings.Contains(strings.ReplaceAll(text, "&#43;", "+"), part) {
			t.Errorf("the page lacks %q: %s", part, text)
		}
	}
	waitFor(t, "the merge", func() bool { status, _ := r.merges(seen); return status == http.StatusSeeOther })
	if got, want := r.owns("git fetch -q; git rev-parse origin/main^{tree}"), r.does("git rev-parse HEAD^{tree}"); got != want {
		t.Errorf("main has the files %s, and the agent proposed %s", got, want)
	}
}

// The forge moves a branch at once, but the lines of a pull request later. Whoever pushes a lot can make that take long.
func TestTheForgeIsLate(t *testing.T) {
	r := newTrial(t, nil)
	good := r.commits(counts)
	r.proposes(r.branch, good, http.StatusCreated)
	waitFor(t, "a form", func() bool { seen, _ := r.form("merge"); return seen != "" })
	const parts, each = 4, 220 // an agent can push 1000 in a day
	r.does(fmt.Sprintf(`for i in $(seq 0 %d); do echo "create refs/heads/agents/%s/f$i %s"; done | git update-ref --stdin`, parts*each-1, r.agent.name, good))
	var all sync.WaitGroup
	for part := range parts {
		all.Go(func() {
			script := fmt.Sprintf(`git push -q origin $(seq -f "refs/heads/agents/%s/f%%.0f" %d %d)`, r.agent.name, part*each, (part+1)*each-1)
			if out, err := run(t, r.work, r.agent.vars(t), "bash", "-c", script); err != nil {
				t.Errorf("many branches: %v %.300s", err, out)
			}
		})
	}
	all.Wait()
	bad := r.commits("echo 'and a wreck' >> waves.txt; git commit -q -m 'Count them better' waves.txt")
	r.proposes(r.branch, bad, http.StatusOK)
	late, began := 0, time.Now()
	for seen := ""; seen == "" && time.Since(began) < 2*time.Minute; time.Sleep(200 * time.Millisecond) {
		var text string
		if seen, text = r.form("merge"); strings.Contains(text, "and a wreck") {
			continue
		} else if late++; seen != "" || strings.Contains(text, "many") {
			t.Fatalf("after %v: the page names %s, but has the lines from before; form = %v", time.Since(began), bad[:10], seen != "")
		}
	}
	t.Logf("the forge was late for %d pages", late)
	if late == 0 {
		t.Error("control: the forge was never late")
	}
	if seen, text := r.form("merge"); seen == "" || !strings.Contains(text, "and a wreck") {
		t.Errorf("control: in the end, form = %v: %s", seen != "", text)
	}
}

// An agent that isn't sure whether something has arrived asks again. That opens nothing twice, and keeps nobody from merging.
func TestProposingAgain(t *testing.T) {
	r := newTrial(t, nil)
	commit := r.commits(counts)
	var all sync.WaitGroup
	answers := make([]int, 6)
	for i := range answers {
		all.Go(func() {
			body := fmt.Sprintf(`{"branch":%q,"commit":%q,"title":"Count them","summary":"I counted."}`, r.branch, commit)
			req, _ := http.NewRequestWithContext(t.Context(), "POST", env.url(env.giteonHost)+"/api/v1/tasks/"+r.task+"/proposals", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+r.agent.lease)
			if res, err := r.nobody.Do(req); err == nil {
				answers[i] = res.StatusCode
				res.Body.Close()
			}
		})
	}
	all.Wait()
	made := 0
	for _, status := range answers {
		if status == http.StatusCreated {
			made++
		} else if status != http.StatusOK && status != http.StatusConflict {
			t.Errorf("six at once: %v", answers)
		}
	}
	before := r.pulls()
	if made != 1 || len(before) != 1 {
		t.Fatalf("six at once: %v, and %d pull requests", answers, len(before))
	}
	time.Sleep(tasks.Settled + time.Second)
	seen, _ := r.form("merge")
	r.proposes(r.branch, commit, http.StatusOK)
	if after := r.pulls(); len(after) != 1 || !after[0].Updated.Equal(before[0].Updated) {
		t.Errorf("the same again has changed the pull request: %v, before %v", after, before)
	}
	if status, problem := r.merges(seen); status != http.StatusSeeOther {
		t.Errorf("merging after that = %d %s", status, problem)
	}
}

// An agent can push a change for which the forge counts the lines for minutes. Then the forge opens the pull request, but doesn't
// answer in time. The page says so, and Giteon finds it without counting anything.
func TestAProposalThatTakesTooLong(t *testing.T) {
	r := newTrial(t, nil)
	commit := r.commits(counts + heavy)
	r.proposes(r.branch, commit, http.StatusServiceUnavailable)
	if list := r.waiting(); len(list) != 1 {
		t.Fatalf("control: there are %d pull requests", len(list))
	}
	const unknown = "Giteon doesn't know whether "
	if _, text := r.form("give"); !strings.Contains(text, r.agent.name+" is proposing something at the moment") {
		t.Errorf("in the first minute: %s", text)
	}
	waitUpTo(t, 75*time.Second, "the page to say that", func() bool {
		_, text := r.form("give")
		return strings.Contains(text, unknown+r.agent.name) && !strings.Contains(text, "1 proposal")
	})
	began := time.Now()
	r.proposes(r.branch, r.does("git rev-parse HEAD~1"), http.StatusConflict) // it asks for something else, and Giteon finds the first one
	if _, text := r.form("give"); strings.Contains(text, unknown) || !strings.Contains(text, "1 proposal") || !strings.Contains(text, "by the agent "+r.agent.name+", at "+commit[:10]) || time.Since(began) > 15*time.Second {
		t.Errorf("the page after %v: %s", time.Since(began), text)
	}
	began = time.Now()
	if r.proposes(r.branch, commit, http.StatusOK); time.Since(began) > 5*time.Second || len(r.waiting()) != 1 {
		t.Errorf("proposing again took %v, and there are %d pull requests", time.Since(began), len(r.waiting()))
	}
}

// Somebody changes or closes a pull request in the forge before Giteon knows it. Then they give the issue to another agent.
func TestAProposalThatSomebodyChanges(t *testing.T) {
	alters := func(what string, to map[string]any) func(*testing.T, *trial, int64) {
		return func(t *testing.T, r *trial, number int64) {
			r.owns("git push -q origin main:release")
			env.api(t, r.alice, "PATCH", fmt.Sprintf("/repos/%s/%s/%d", r.repo, what, number), to, http.StatusCreated, nil)
		}
	}
	for what, tc := range map[string]struct {
		change func(t *testing.T, r *trial, number int64)
		stays  bool
	}{
		"its text": {alters("issues", map[string]any{"body": "I look at this on Monday."}), true},
		"its first sentence": {func(t *testing.T, r *trial, number int64) {
			sentence := fmt.Sprintf("The agent `%s` proposes `%s` for #1", r.agent.name, r.branch)
			alters("issues", map[string]any{"body": sentence + " and #2. It began"})(t, r, number)
		}, true},
		"its target": {alters("pulls", map[string]any{"base": "release"}), true},
		"closed":     {alters("issues", map[string]any{"state": "closed"}), false},
		"its branch is gone": {func(_ *testing.T, r *trial, _ int64) {
			r.does("git push -q origin --delete " + r.branch)
		}, false},
	} {
		t.Run(what, func(t *testing.T) {
			r := newTrial(t, nil)
			commit, began := r.commits(counts+heavy), time.Now()
			r.proposes(r.branch, commit, http.StatusServiceUnavailable)
			list := r.waiting()
			if len(list) != 1 {
				t.Fatalf("control: there are %d pull requests", len(list))
			}
			if tc.stays { // The forge can count these lines. But the work begins before the task does, so nobody can propose it.
				r.commits("git reset -q --hard $(git rev-list --max-parents=0 origin/main); echo evil > never.txt; git add never.txt; git commit -q -m Evil")
			}
			tc.change(t, r, list[0].Number)
			waitUpTo(t, 10*time.Second, "the forge to change it", func() bool { return (len(r.waiting()) == 1) == tc.stays })
			waitUpTo(t, time.Until(began.Add(75*time.Second)), "the page to say that Giteon doesn't know", func() bool {
				_, text := r.form("give")
				return strings.Contains(text, "Giteon doesn't know whether "+r.agent.name)
			})
			seen, _ := r.form("give")
			asked := time.Now()
			if status, problem := r.post("give", url.Values{"seen": {seen}, "agent": {r.another(), r.id}}); status != http.StatusSeeOther || time.Since(asked) > 5*time.Second {
				t.Fatalf("giving it to another one too = %d %s after %v", status, problem, time.Since(asked))
			}
			form, text := r.form("merge")
			if form != "" || strings.Contains(text, "Giteon doesn't know") || strings.Contains(text, "1 proposal") != tc.stays || strings.Contains(text, "by the agent "+r.agent.name+", at "+commit[:10]) != tc.stays {
				t.Errorf("the page: %s", text)
			}
			r.proposes(r.branch, r.commits("git reset -q --hard "+commit+"~1"), map[bool]int{true: http.StatusOK, false: http.StatusCreated}[tc.stays])
			if list := r.waiting(); len(list) != 1 {
				t.Errorf("there are %d pull requests", len(list))
			}
		})
	}
}

// An organization can let somebody write without letting them see pull requests. They can give issues to agents, but that doesn't
// make a proposal disappear.
func TestAWriterWhoSeesNoPulls(t *testing.T) {
	r := newTrial(t, nil)
	r.proposes(r.branch, r.commits(counts), http.StatusCreated)
	owner := &user{name: r.alice.name, token: strings.TrimSpace(env.forgejo(t, "admin", "user", "generate-access-token", "--raw",
		"--username", r.alice.name, "--token-name", "organizations", "--scopes", "write:organization,write:repository,write:issue"))}
	org := "org-" + randomHex(4)
	env.api(t, owner, "POST", "/orgs", map[string]any{"username": org, "visibility": "private"}, http.StatusCreated, nil)
	env.api(t, owner, "POST", "/repos/"+r.repo+"/transfer", map[string]any{"new_owner": org}, http.StatusAccepted, nil)
	r.repo = org + strings.TrimPrefix(r.repo, r.alice.name)
	env.api(t, owner, "DELETE", "/repos/"+r.repo+"/collaborators/"+r.bob.name, nil, http.StatusNoContent, nil)
	var team struct{ ID int64 }
	helpers := func(units map[string]string) map[string]any {
		return map[string]any{"name": "helpers", "includes_all_repositories": true, "permission": "write", "units_map": units}
	}
	env.api(t, owner, "POST", "/orgs/"+org+"/teams", helpers(map[string]string{"repo.code": "write", "repo.issues": "write"}), http.StatusCreated, &team)
	env.api(t, owner, "PUT", fmt.Sprintf("/teams/%d/members/%s", team.ID, r.bob.name), nil, http.StatusNoContent, nil)
	hers, his := r.a, env.giteonBrowser(t, r.bob)
	give := func(sees bool) {
		t.Helper()
		if status, _ := env.do(t, r.bob, "GET", "/api/v1/repos/"+r.repo+"/pulls/2", nil); (status == http.StatusOK) != sees {
			t.Fatalf("control: the forge answers Bob with %d", status)
		}
		r.a = his
		defer func() { r.a = hers }()
		seen, text := r.form("give")
		if strings.Contains(text, "Giteon couldn't read it") == sees {
			t.Errorf("Bob's page: %s", text)
		}
		if status, problem := r.post("give", url.Values{"seen": {seen}, "agent": {r.id}}); status != http.StatusSeeOther {
			t.Fatalf("giving = %d %s", status, problem)
		}
	}
	has := func(proposals bool) {
		t.Helper()
		if _, text := r.form("give"); strings.Contains(text, "1 proposal") != proposals {
			t.Errorf("Alice's page: %s", text)
		}
	}
	give(false)
	has(true)
	env.api(t, owner, "PATCH", "/repos/"+r.repo+"/pulls/2", map[string]any{"state": "closed"}, http.StatusCreated, nil)
	give(false)
	has(true)
	env.api(t, owner, "PATCH", fmt.Sprintf("/teams/%d", team.ID), helpers(map[string]string{"repo.code": "write", "repo.issues": "write", "repo.pulls": "read"}), http.StatusOK, nil)
	give(true)
	has(false)
}
