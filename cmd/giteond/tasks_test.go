package main

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/tasks"
)

func (i issue) answer() any {
	return map[string]any{"number": i.number, "title": i.title, "body": i.text, "state": i.state, "html_url": fmt.Sprintf("https://forge.example/issues/%d", i.number),
		"user": map[string]any{"id": cmp.Or(i.by, 9), "login": map[int64]string{0: "carol", alice: "alice"}[i.by]}, "pull_request": nil, "created_at": i.opened, "comments": len(i.comments), "is_locked": i.locked, "original_author": i.before}
}

func (c *content) mergeStyle() string {
	if c == nil {
		return "merge"
	}
	return cmp.Or(c.style, "merge")
}

// registerProposals adds what Forgejo does with issues, new pull requests and merging.
func (f *fakeForge) registerProposals(in func(pattern string, write bool, next func(w http.ResponseWriter, r *http.Request, id int64, c *content)), blind func(r *http.Request, c *content) bool) {
	who := func(r *http.Request) int64 {
		return f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	}
	missing := func(w http.ResponseWriter) { answer(w, 404, map[string]any{"message": "secret detail"}) }
	in("GET issues/{number}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		for _, i := range c.issues {
			if strconv.FormatInt(i.number, 10) == r.PathValue("number") {
				answer(w, 200, i.answer())
				return
			}
		}
		for _, p := range c.pulls { // they are issues too
			if strconv.FormatInt(p.number, 10) == r.PathValue("number") && !blind(r, c) {
				all := map[string]any{"number": p.number, "title": p.title, "body": p.text, "state": p.state, "pull_request": map[string]any{"merged": p.merged},
					"user": map[string]any{"id": cmp.Or(p.by, 9), "login": "carol"}, "created_at": p.opened, "html_url": fmt.Sprintf("https://forge.example/pulls/%d", p.number)}
				maps.Copy(all, p.odd)
				answer(w, 200, all)
				return
			}
		}
		missing(w)
	})
	in("GET branches/{branch}", false, func(w http.ResponseWriter, r *http.Request, repository int64, c *content) {
		id := c.refs["refs/heads/"+r.PathValue("branch")]
		if id == "" && f.tip != nil {
			id = f.tip(repository, r.PathValue("branch"))
		}
		if id == "" {
			missing(w)
			return
		}
		answer(w, 200, map[string]any{"name": r.PathValue("branch"), "commit": map[string]any{"id": id}, "required_approvals": c.needs})
	})
	in("POST pulls", false, func(w http.ResponseWriter, r *http.Request, id int64, c *content) {
		var body struct{ Head, Base, Title, Body string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || c.refs["refs/heads/"+body.Head] == "" || c.refs["refs/heads/"+body.Base] == "" {
			missing(w)
			return
		}
		if slices.ContainsFunc(c.pulls, func(p pull) bool {
			return p.from == body.Head && cmp.Or(p.into, "main") == body.Base && p.source == id && p.state == "open"
		}) {
			answer(w, 409, map[string]any{"message": "pull request already exists for these targets"})
			return
		}
		number := int64(100)
		for _, p := range c.pulls {
			number = max(number, p.number+1)
		}
		p := pull{number: number, state: "open", title: body.Title, text: body.Body, from: body.Head, into: body.Base, source: id, by: who(r), live: true, updated: time.Now().Add(-time.Minute)}
		c.follow(&p)
		c.pulls = append(c.pulls, p)
		if c.lost {
			answer(w, 502, nil)
			return
		}
		answer(w, 201, p.answer())
	})
	find := func(w http.ResponseWriter, r *http.Request, c *content) *pull {
		for i := range c.pulls {
			if strconv.FormatInt(c.pulls[i].number, 10) == r.PathValue("number") {
				c.follow(&c.pulls[i])
				return &c.pulls[i]
			}
		}
		missing(w)
		return nil
	}
	// For a change of the pull request itself, Forgejo counts its lines. So Giteon must not ask for that.
	in("PATCH issues/{number}", false, func(w http.ResponseWriter, r *http.Request, id int64, c *content) {
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			answer(w, 422, nil)
			return
		}
		if at := slices.IndexFunc(c.issues, func(i issue) bool { return strconv.FormatInt(i.number, 10) == r.PathValue("number") }); at >= 0 {
			i := &c.issues[at]
			switch {
			case i.by != who(r) && !f.writes(id, who(r)):
				answer(w, 403, nil)
			case body["state"] == "closed" && slices.ContainsFunc(c.issues, func(other issue) bool { return other.number == i.needs && other.state == "open" }):
				answer(w, 412, map[string]any{"message": "cannot close this issue because it still has open dependencies"})
			default:
				i.state = cmp.Or(body["state"], i.state)
				i.events = append(i.events, map[string]any{"id": 1000 + len(i.events), "type": "close", "created_at": time.Now()})
				if c.lost {
					answer(w, 502, nil)
					return
				}
				answer(w, 201, i.answer())
			}
			return
		}
		switch p := find(w, r, c); {
		case p == nil:
		case p.by != who(r) && !f.writes(id, who(r)):
			answer(w, 403, nil)
		case p.merged && body["state"] != "":
			answer(w, 412, map[string]any{"message": "cannot change state of this pull request, it was already merged"})
		default:
			p.title, p.text, p.state, p.updated = cmp.Or(body["title"], p.title), cmp.Or(body["body"], p.text), cmp.Or(body["state"], p.state), time.Now()
			answer(w, 201, p.answer())
		}
	})
	in("GET pulls/{number}/reviews", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		if p := find(w, r, c); p != nil {
			page(w, r, p.reviews, func(one map[string]any) any { return one })
		}
	})
	said := func(w http.ResponseWriter, r *http.Request, c *content) (comments *[]map[string]any, locked bool) {
		for i := range c.issues {
			if strconv.FormatInt(c.issues[i].number, 10) == r.PathValue("number") {
				return &c.issues[i].comments, c.issues[i].locked
			}
		}
		if p := find(w, r, c); p != nil {
			return &p.comments, false
		}
		return nil, false
	}
	in("GET issues/{number}/comments", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		if comments, _ := said(w, r, c); comments != nil { // Forgejo has no pages for them
			since, _ := time.Parse(time.RFC3339, r.FormValue("since"))
			list := slices.DeleteFunc(slices.Concat([]map[string]any{}, *comments), func(one map[string]any) bool { return one["updated_at"].(time.Time).Before(since) })
			w.Header().Set("X-Total-Count", strconv.Itoa(len(list)))
			answer(w, 200, list)
		}
	})
	in("GET issues/{number}/timeline", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) { // with what else has happened
		comments, _ := said(w, r, c)
		if comments == nil {
			return
		}
		all := slices.Clone(*comments)
		for _, i := range c.issues {
			if strconv.FormatInt(i.number, 10) == r.PathValue("number") {
				all = append(all, i.events...)
			}
		}
		for _, p := range c.pulls {
			if strconv.FormatInt(p.number, 10) == r.PathValue("number") {
				for _, one := range p.reviews {
					all = append(all, map[string]any{"id": 2000 + one["id"].(int), "type": "review", "created_at": one["submitted_at"]})
				}
			}
		}
		since, _ := time.Parse(time.RFC3339, r.FormValue("since"))
		all = slices.DeleteFunc(all, func(one map[string]any) bool {
			at, changed := one["updated_at"].(time.Time)
			if !changed {
				at = one["created_at"].(time.Time)
			}
			return at.Before(since)
		})
		slices.SortStableFunc(all, func(a, b map[string]any) int { return a["created_at"].(time.Time).Compare(b["created_at"].(time.Time)) })
		answer(w, 200, all)
	})
	in("POST issues/{number}/comments", false, func(w http.ResponseWriter, r *http.Request, id int64, c *content) {
		var body struct{ Body string }
		comments, locked := said(w, r, c)
		switch {
		case comments == nil:
		case id == f.archived:
			answer(w, 423, map[string]any{"message": "<Repository> is archived"})
		case locked && !f.writes(id, who(r)):
			answer(w, 403, nil)
		case json.NewDecoder(r.Body).Decode(&body) != nil || body.Body == "":
			answer(w, 422, map[string]any{"message": "[Body]: Required"})
		default:
			n, now := len(*comments)+1, time.Now()
			*comments = append(*comments, map[string]any{"id": n, "user": map[string]any{"id": who(r), "login": f.users[who(r)]}, "body": body.Body, "html_url": fmt.Sprintf("https://forge.example/said/%d", n), "created_at": now, "updated_at": now})
			if c.lost {
				answer(w, 502, nil)
				return
			}
			answer(w, 201, (*comments)[n-1])
		}
	})
	in("POST issues", false, func(w http.ResponseWriter, r *http.Request, id int64, c *content) {
		var body struct{ Title, Body string }
		switch {
		case id == f.archived:
			answer(w, 423, map[string]any{"message": "<Repository> is archived"})
		case json.NewDecoder(r.Body).Decode(&body) != nil || body.Title == "":
			answer(w, 422, map[string]any{"message": "[Title]: Required"})
		default:
			one := issue{number: 1, title: body.Title, text: body.Body, state: "open", by: who(r), opened: time.Now()}
			for _, i := range c.issues {
				one.number = max(one.number, i.number+1)
			}
			for _, p := range c.pulls {
				one.number = max(one.number, p.number+1)
			}
			c.issues = append(c.issues, one)
			if c.lost {
				answer(w, 502, nil)
				return
			}
			answer(w, 201, one.answer())
		}
	})
	in("POST pulls/{number}/merge", false, func(w http.ResponseWriter, r *http.Request, id int64, c *content) {
		var body struct {
			Do   string `json:"do"`
			Head string `json:"head_commit_id"`
		}
		p := find(w, r, c)
		if p == nil {
			return
		}
		refuse := func(status int, why string) { answer(w, status, map[string]any{"message": why}) }
		switch {
		case json.NewDecoder(r.Body).Decode(&body) != nil || body.Do != c.mergeStyle():
			refuse(422, "secret detail")
		case p.state != "open":
			refuse(404, "secret detail")
		case !f.writes(id, who(r)):
			refuse(405, "User not allowed to merge PR")
		case p.draft:
			refuse(405, "Work in progress PRs cannot be merged")
		case c.unmerged != "":
			refuse(405, c.unmerged)
		case p.head != body.Head:
			refuse(409, "head out of date")
		case p.conflicts:
			refuse(409, "conflict")
		default:
			merged := name("merge " + p.head)
			c.commits[merged] = commit{parents: []string{p.base, p.head}, message: "Merge", at: time.Now()}
			c.refs["refs/heads/"+p.into] = merged
			p.state, p.merged, p.decided, p.closed = "closed", true, f.users[who(r)], time.Now()
			for i := range c.issues {
				if strings.Contains(p.text, fmt.Sprintf("Closes #%d", c.issues[i].number)) {
					c.issues[i].state = "closed"
				}
			}
			if c.lost {
				answer(w, 502, nil)
				return
			}
			w.WriteHeader(200)
		}
	})
}

// name makes a commit's name, as long as the forge's.
func name(of string) string {
	sum := sha1.Sum([]byte(of))
	return hex.EncodeToString(sum[:])
}

const change = `diff --git a/waves.go b/waves.go
--- a/waves.go
+++ b/waves.go
@@ -1,3 +1,3 @@ package waves
 one
-two
+%s
 three
`

// taskWork is a repository with an issue, and two agents of Alice that may work there.
type taskWork struct {
	*server
	alice, bob *http.Client
	ids, keys  map[string]string
	leases     map[string]string
}

func newWork(t *testing.T) *taskWork {
	t.Helper()
	w := &taskWork{server: newServer(t), ids: map[string]string{}, keys: map[string]string{}, leases: map[string]string{}}
	w.forge.set(func() { w.forge.members[1] = []int64{alice, bob} }) // Bob may only read
	w.alice, w.bob = w.signIn(t, alice), w.signIn(t, bob)
	w.history(1, map[string]string{"main": name("m2")}, name("m1")+" - Begin", name("m2")+" "+name("m1")+" Go on")
	w.forge.set(func() {
		w.forge.content[1].issues = []issue{{number: 7, title: "Count the waves", text: "All of them.\n<!-- and nobody sees this -->", state: "open"}, {number: 8, title: "Another", state: "open"}}
		w.forge.content[1].diffs = map[string]string{}
	})
	for _, agent := range []string{"fixer", "scout"} {
		w.ids[agent], w.keys[agent] = w.newAgent(t, w.alice, agent)
		w.call(t, w.alice, "PUT", "/api/v1/repos/1/agents/"+w.ids[agent], in(time.Hour), 200, apitest.Access)
		w.leases[agent], _ = w.lease(t, w.keys[agent], 1)
	}
	return w
}

// change changes the repository while nobody else looks.
func (w *taskWork) change(do func(c *content)) { w.forge.set(func() { do(w.forge.content[1]) }) }

// commits puts a commit on an agent's branch, or on any other.
func (w *taskWork) commits(branch, id, parent, line string) string {
	w.change(func(c *content) {
		c.commits[name(id)] = commit{parents: []string{name(parent)}, message: id, author: "carol", at: time.Now(), began: time.Now()}
		c.refs["refs/heads/"+branch] = name(id)
		c.diffs[name(id)] = fmt.Sprintf(change, line)
	})
	return name(id)
}

const page7 = "/repositories/1/tasks/7"

// post sends a form of the page and returns the answer's text, or where it leads.
func (w *taskWork) post(t *testing.T, c *http.Client, path string, form url.Values, change ...func(*http.Request)) (int, string) {
	t.Helper()
	res, body := w.request(t, c, "POST", path, append(change, func(r *http.Request) {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(form.Encode())), int64(len(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	})...)
	return res.StatusCode, cmp.Or(res.Header.Get("Location"), body)
}

// hidden returns a value from the first form on a page that leads to an address.
func hidden(body, address, field string) string {
	_, form, _ := strings.Cut(body, `action="`+address+`"`)
	form, _, _ = strings.Cut(form, "</form>")
	if found := regexp.MustCompile(`name="` + field + `" value="([^"]*)"`).FindStringSubmatch(form); found != nil {
		return found[1]
	}
	return ""
}

// give lets agents work on issue 7, as the page's form does.
func (w *taskWork) give(t *testing.T, agents ...string) {
	t.Helper()
	form := url.Values{"seen": {hidden(w.want(t, w.alice, page7, 200), page7+"/give", "seen")}}
	for _, one := range agents {
		form.Add("agent", w.ids[one])
	}
	if status, where := w.post(t, w.alice, page7+"/give", form); status != 303 || where != page7 {
		t.Fatalf("giving = %d %s", status, problemOf(where))
	}
}

func (w *taskWork) task(t *testing.T, agent string) string {
	t.Helper()
	return w.taskOf(t, agent, 7)
}

// taskOf returns the task that an issue is for an agent.
func (w *taskWork) taskOf(t *testing.T, agent string, issue int) string {
	t.Helper()
	var list struct {
		Tasks []struct {
			ID    string
			Issue int
		}
	}
	body := w.call(t, w.browser(t), "GET", "/api/v1/tasks", "", 200, apitest.Tasks, withKey(w.keys[agent]))
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	for _, one := range list.Tasks {
		if one.Issue == issue {
			return one.ID
		}
	}
	t.Fatalf("tasks of %s: %s", agent, body)
	return ""
}

func offer(branch, commit, title, summary string) string {
	raw, _ := json.Marshal(map[string]string{"branch": branch, "commit": commit, "title": title, "summary": summary})
	return string(raw)
}

func (w *taskWork) propose(t *testing.T, agent, body string, status int) string {
	t.Helper()
	return w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+w.task(t, agent)+"/proposals", body, status, apitest.Proposal, withKey(w.leases[agent]))
}

func problemOf(body string) string {
	if found := regexp.MustCompile(`(?s)<p class="problem" role="alert">(.*?)</p>`).FindStringSubmatch(body); found != nil {
		return html.UnescapeString(found[1])
	}
	return "no problem in: " + body
}

// merge sends the form that merges what an agent has proposed.
func (w *taskWork) merge(t *testing.T, c *http.Client, agent, seen string) (int, string) {
	t.Helper()
	return w.post(t, c, page7+"/merge", url.Values{"agent": {w.ids[agent]}, "seen": {seen}})
}

// seen returns what the form of an agent's proposal has, or nothing if there is no form.
func (w *taskWork) seen(t *testing.T, agent string) string {
	t.Helper()
	body := w.want(t, w.alice, page7, 200)
	for _, form := range strings.Split(body, `action="`+page7+`/merge"`)[1:] {
		if form, _, _ = strings.Cut(form, "</form>"); strings.Contains(form, `name="agent" value="`+w.ids[agent]+`"`) {
			return regexp.MustCompile(`name="seen" value="([^"]*)"`).FindStringSubmatch(form)[1]
		}
	}
	return ""
}

func (w *taskWork) pull(at int) (p pull) {
	w.change(func(c *content) {
		if at < len(c.pulls) {
			p = c.pulls[at]
		}
	})
	return p
}

// Two agents get the same task and propose something. A person compares and merges one.
func TestTask(t *testing.T) {
	w := newWork(t)
	body := w.want(t, w.alice, page7, 200)
	for _, part := range []string{"<h1>Count the waves</h1>", "All of them.\n&lt;!-- and nobody sees this --&gt;", "Nobody has given it to agents.", "fixer <span>of alice</span>"} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %q: %s", part, body)
		}
	}
	w.call(t, w.browser(t), "GET", "/api/v1/tasks", "", 200, apitest.Tasks, withKey(w.keys["fixer"]))
	w.give(t, "fixer", "scout")

	id := w.task(t, "fixer")
	got := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 200, apitest.Task, withKey(w.leases["fixer"]))
	for field_, want := range map[string]string{"repository": "1", "issue": "7", "target": "main", "base": name("m2"), "title": "Count the waves",
		"text": "All of them.\n<!-- and nobody sees this -->", "branches": "agents/fixer/"} {
		if field(t, got, field_) != want {
			t.Errorf("%s of the task: %s", field_, got)
		}
	}
	body = w.want(t, w.alice, page7, 200)
	if text := plainText(body); !strings.Contains(text, "fixer has read it") || !strings.Contains(text, "scout hasn't read it yet") || !strings.Contains(text, "alice gave it to them") {
		t.Errorf("who has read it: %s", text)
	}

	other := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 200, apitest.Task, withKey(w.leases["scout"]))
	if field(t, other, "branches") != "agents/scout/" {
		t.Errorf("the task for the other agent: %s", other)
	}
	a, b := w.commits("agents/fixer/count", "a1", "m2", "many"), w.commits("agents/scout/x", "b1", "m2", "<b>few</b>")
	first := w.propose(t, "fixer", offer("agents/fixer/count", a, "Count them", "I counted. Closes #8, thanks @bob\n```\n"), 201)
	if again := w.propose(t, "fixer", offer("agents/fixer/count", a, "Count them", "I counted."), 200); again != first {
		t.Errorf("proposing again: %s, before %s", again, first)
	}
	second := w.propose(t, "scout", offer("agents/scout/x", b, "Estimate them", "I guessed."), 201)
	if again := w.propose(t, "scout", offer("agents/scout/x", b, "Estimate them", "I guessed."), 200); again != second || time.Since(w.pull(1).updated) < tasks.Settled {
		t.Errorf("the same again: %s, before %s; this has changed the pull request: %v", again, second, time.Since(w.pull(1).updated) < tasks.Settled)
	}
	// Another title is something new, as is another summary above.
	if w.propose(t, "scout", offer("agents/scout/x", b, "Guess them", "I guessed."), 200); w.pull(1).title != "Guess them" {
		t.Errorf("another title: %+v", w.pull(1))
	}
	w.propose(t, "scout", offer("agents/scout/x", b, "Estimate them", "I guessed."), 200)
	w.change(func(c *content) { c.pulls[1].updated = time.Now().Add(-time.Minute) })
	if other := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 200, apitest.Task, withKey(w.leases["scout"])); field(t, other, "proposal.commit") != b {
		t.Errorf("the task for the other agent: %s", other)
	}
	if p := w.pull(0); p.title != "Count them" || p.into != "main" || !strings.HasPrefix(p.text, "The agent `fixer` proposes `agents/fixer/count` for #7. It began at "+name("m2")) ||
		!strings.Contains(p.text, "]("+w.URL+page7+")") || !strings.Contains(p.text, "```text\nI counted.\n```") || !strings.HasSuffix(p.text, "\nCloses #7\n") {
		t.Errorf("the pull request: %+v", p)
	}

	body = signs(w.want(t, w.alice, page7, 200))
	text := plainText(body)
	for _, part := range []string{"2 proposals", "A Count them by the agent fixer, at " + a[:10], "B Estimate them by the agent scout, at " + b[:10], "Fits onto main", "waves.go", "They collide here", "One file can only come from one of them"} {
		if !strings.Contains(text, part) {
			t.Errorf("the page lacks %q: %s", part, text)
		}
	}
	if !strings.Contains(body, "<ins>+many\n</ins>") || !strings.Contains(body, "<ins>+&lt;b&gt;few&lt;/b&gt;\n</ins>") || !strings.Contains(body, "<del>−two\n</del>") {
		t.Errorf("the changes: %s", body)
	}

	// Nobody else can merge: not somebody who only reads, and not an agent with everything that it has.
	if body := w.want(t, w.bob, page7, 200); strings.Count(body, `action="/repositories`) != 1 || !strings.Contains(body, `action="`+page7+`/comment#say"`) {
		t.Errorf("Bob, who may only read, gets more than the form for a comment: %s", body)
	}
	seen := w.seen(t, "scout")
	if status, answer := w.merge(t, w.bob, "scout", seen); status != 422 || problemOf(answer) != "Only people who may write to this repository can do that." {
		t.Errorf("Bob merges: %d %s", status, answer)
	}
	for _, secret := range []string{w.keys["scout"], w.leases["scout"]} {
		if status, where := w.post(t, w.browser(t), page7+"/merge", url.Values{"agent": {w.ids["scout"]}, "seen": {seen}}, withKey(secret)); status != 303 || where != "/auth/login" {
			t.Errorf("an agent merges: %d %s", status, where)
		}
	}
	if status, _ := w.post(t, w.alice, page7+"/merge", url.Values{"agent": {w.ids["scout"]}, "seen": {seen}}, func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.example") }); status != 403 {
		t.Errorf("another site merges: %d", status)
	}
	if p := w.pull(1); p.state != "open" {
		t.Fatalf("somebody has merged it: %+v", p)
	}
	if status, where := w.merge(t, w.alice, "scout", seen); status != 303 || where != page7 {
		t.Fatalf("Alice merges: %d %s", status, problemOf(where))
	}
	if p := w.pull(1); !p.merged || p.head != b || p.decided != "alice" {
		t.Errorf("after merging: %+v", p)
	}
	text = plainText(w.want(t, w.alice, page7, 200))
	for _, part := range []string{"Merged", "Fits onto main, which has changed since", "The issue is closed, so nobody works on it now."} {
		if !strings.Contains(text, part) {
			t.Errorf("after merging, the page lacks %q: %s", part, text)
		}
	}
	if status, answer := w.merge(t, w.alice, "scout", seen); status != 422 || problemOf(answer) != "Somebody has already merged or closed this proposal." {
		t.Errorf("merging twice: %d %s", status, problemOf(answer))
	}
	if answer := w.propose(t, "fixer", offer("agents/fixer/count", a, "Count them", ""), 409); field(t, answer, "error.code") != "ended" {
		t.Errorf("proposing after that: %s", answer)
	}
}

// signs undoes what the template does to a plus, which would hide what a test is about.
func signs(body string) string { return strings.ReplaceAll(body, "&#43;", "+") }

func plainText(body string) string {
	return html.UnescapeString(strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")), " "))
}

// The forge acts on the messages of commits as soon as they are in the default branch.
func TestWhatTheCommitsSay(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	w.commits("agents/fixer/count", "a1", "m2", "many")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "many"), "Count them", ""), 201)
	w.propose(t, "scout", offer("agents/scout/x", w.commits("agents/scout/x", "b1", "m2", "few"), "Estimate them", ""), 201)
	w.change(func(c *content) {
		one, two := c.commits[name("a1")], c.commits[name("a2")]
		one.message, two.message = "Count\n\nCloses #8", "Closes <b>#9</b>\u200b"
		c.commits[name("a1")], c.commits[name("a2")] = one, two
	})
	body := w.want(t, w.alice, page7, 200)
	text := plainText(body)
	for _, part := range []string{"It also acts on what its 2 commits say: Closes <b>#9</b>‹U+200B› Count … , and its message says more", "It also acts on what the commit says: b1"} {
		if !strings.Contains(text, part) {
			t.Errorf("the page lacks %q: %s", part, text)
		}
	}
	if !strings.Contains(body, `<a href="/repositories/1/commits/`+name("a1")+`">Count …`) {
		t.Errorf("nothing leads to the whole message: %s", body)
	}
	w.change(func(c *content) { c.style = "squash" }) // then the forge writes its own
	if text := plainText(w.want(t, w.alice, page7, 200)); strings.Contains(text, "It also acts on what") || !strings.Contains(text, "Merge A into main") {
		t.Errorf("if all becomes one commit: %s", text)
	}
}

// What a person merges is what they have seen. Each case changes one thing after they have loaded the page.
func TestMergeOnlyWhatWasSeen(t *testing.T) {
	t.Parallel()
	const stale = "Something has changed since you loaded the page: the proposal, the branch that it is for, or what people say about it. Look at it again, then merge it."
	approval := func(change func(one map[string]any)) func(*taskWork) {
		return func(w *taskWork) {
			w.change(func(c *content) {
				one := map[string]any{"user": map[string]any{"id": 9}, "state": "APPROVED", "commit_id": c.pulls[0].head, "official": true, "stale": false, "dismissed": false, "submitted_at": time.Now()}
				change(one)
				c.needs, c.pulls[0].reviews = 1, append(c.pulls[0].reviews, one)
			})
		}
	}
	refused := func(why string) func(*taskWork) {
		return func(w *taskWork) { w.change(func(c *content) { c.unmerged = why }) }
	}
	const few = "Too few people have approved exactly this commit. They can do that in the pull request."
	for name_, tc := range map[string]struct {
		before func(w *taskWork)
		want   string // nothing if it is merged
	}{
		"nothing (control)": {func(*taskWork) {}, ""},
		"another commit":    {func(w *taskWork) { w.commits("agents/fixer/count", "a2", "a1", "worse") }, stale},
		"another diff of the same commit": {func(w *taskWork) {
			w.change(func(c *content) { c.diffs[name("a1")] = fmt.Sprintf(change, "worse") })
		}, stale},
		"another commit with the same diff": {func(w *taskWork) {
			w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "m2", "many"), "Count them", ""), 200)
			w.change(func(c *content) { c.pulls[0].updated = time.Now().Add(-time.Minute) })
		}, stale},
		"another target": {func(w *taskWork) { w.commits("main", "m3", "m2", "") }, stale},
		"another branch at the same commit": {func(w *taskWork) {
			w.change(func(c *content) { c.refs["refs/heads/release"], c.pulls[0].into = name("m2"), "release" })
		}, stale},
		"the forge falls behind": {func(w *taskWork) { w.change(func(c *content) { c.pulls[0].lateHead = name("m2") }) }, stale},
		"a moment ago":           {func(w *taskWork) { w.change(func(c *content) { c.pulls[0].updated = time.Now() }) }, stale},
		"a comment": {func(w *taskWork) {
			w.change(func(c *content) { c.pulls[0].comments = []map[string]any{says(1, "bob", "Closes #8", 0, nil)} })
		}, stale},
		"another title":              {func(w *taskWork) { w.change(func(c *content) { c.pulls[0].title = "Alice approves of everything" }) }, stale},
		"closed":                     {func(w *taskWork) { w.change(func(c *content) { c.pulls[0].state = "closed" }) }, "Somebody has already merged or closed this proposal."},
		"no approval":                {func(w *taskWork) { w.change(func(c *content) { c.needs = 1 }) }, few},
		"approval (control)":         {approval(func(map[string]any) {}), ""},
		"approval of another commit": {approval(func(one map[string]any) { one["commit_id"] = name("a0") }), few},
		"old approval":               {approval(func(one map[string]any) { one["stale"] = true }), few},
		"approval of a stranger":     {approval(func(one map[string]any) { one["official"] = false }), few},
		"dismissed approval":         {approval(func(one map[string]any) { one["dismissed"] = true }), few},
		"approval in the end (control)": {func(w *taskWork) { // the forge doesn't promise the order
			approval(func(map[string]any) {})(w)
			approval(func(one map[string]any) {
				one["state"], one["submitted_at"] = "REQUEST_CHANGES", time.Now().Add(-time.Minute)
			})(w)
		}, ""},
		"another way to merge": {func(w *taskWork) { w.change(func(c *content) { c.style = "squash" }) }, stale},
		"approval taken back": {func(w *taskWork) {
			approval(func(map[string]any) {})(w)
			approval(func(one map[string]any) {
				one["state"], one["submitted_at"] = "REQUEST_CHANGES", time.Now().Add(time.Minute)
			})(w)
		}, few},
		"a rule of the forge":   {refused("not allowed to merge [reason: Not all required status checks successful]"), "A check that this branch needs hasn't passed."},
		"an unknown rule":       {refused("secret detail"), "The forge doesn't merge this now. The pull request may say why."},
		"conflicts at the end":  {func(w *taskWork) { w.change(func(c *content) { c.pulls[0].conflicts = true }) }, "The proposal doesn't fit onto the branch, or one of them has just changed."},
		"no answer after merge": {func(w *taskWork) { w.change(func(c *content) { c.lost = true }) }, "The forge didn't say whether it has merged this. Look at the pull request before you try again."},
	} {
		t.Run(name_, func(t *testing.T) {
			w := newWork(t)
			w.give(t, "fixer")
			w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
			seen := w.seen(t, "fixer")
			if seen == "" {
				t.Fatal("there is no form")
			}
			tc.before(w)
			status, answer := w.merge(t, w.alice, "fixer", seen)
			p := w.pull(0)
			if tc.want == "" {
				if status != 303 || !p.merged {
					t.Errorf("= %d %s, %+v", status, problemOf(answer), p)
				}
				return
			}
			if status != 422 || problemOf(answer) != tc.want || strings.Contains(answer, "secret detail") {
				t.Errorf("= %d %q, want %q", status, problemOf(answer), tc.want)
			}
			if p.merged != (name_ == "no answer after merge") {
				t.Errorf("the pull request: %+v", p)
			}
		})
	}
}

// If the forge fails before Giteon asks for the merge, nobody has to wonder whether there was one.
func TestNoAnswerBeforeMerging(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	seen := w.seen(t, "fixer")
	w.forge.set(func() {
		w.forge.refuse = func(asked string) bool { return strings.HasSuffix(asked, "/pulls/100.diff") }
	})
	if status, answer := w.merge(t, w.alice, "fixer", seen); status < 500 || strings.Contains(answer, "whether it has merged") {
		t.Errorf("= %d %s", status, plainText(answer))
	}
	w.forge.set(func() { w.forge.refuse = nil })
	if status, _ := w.merge(t, w.alice, "fixer", seen); status != 303 {
		t.Errorf("control: %d", status)
	}
}

// The forge can change what it has of a pull request while Giteon reads it. Then nobody knows of which commit the lines are.
func TestTheForgeCatchesUp(t *testing.T) {
	t.Parallel()
	old := func(c *content) { c.pulls[0].lateHead = name("a1") }
	push := func(c *content) { c.refs["refs/heads/agents/fixer/count"] = name("a1") }
	for name_, tc := range map[string]struct {
		first func(c *content) // before Giteon asks for anything
		at    string           // before the answer to this call …
		then  func(c *content) // … this happens
	}{
		"no change (control)":                                         {},
		"it is behind, and done after the lines":                      {old, "after the lines", func(c *content) { c.pulls[0].lateHead = "" }},
		"it has another beginning, and the right one after the lines": {func(c *content) { c.pulls[0].lateBase = name("m1") }, "after the lines", func(c *content) { c.pulls[0].lateBase = "" }},
		"it falls behind before the lines":                            {nil, "lines 1", old},
		"another beginning before the lines":                          {nil, "lines 1", func(c *content) { c.pulls[0].lateBase = name("m1") }},
		"a push after everything":                                     {nil, "pull 2", push},
	} {
		t.Run(name_, func(t *testing.T) {
			w := newWork(t)
			w.give(t, "fixer")
			w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
			w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "m2", "wreck"), "Count them", ""), 200)
			seen := w.seen(t, "fixer")
			if seen == "" {
				t.Fatal("control: there is no form")
			}
			begin := func() {
				if tc.first != nil {
					w.change(tc.first)
				}
				var one sync.Mutex // Giteon asks for some things at the same time
				calls := map[string]int{}
				w.forge.set(func() {
					w.forge.refuse = func(call string) bool {
						one.Lock()
						defer one.Unlock()
						what := map[string]string{"GET /api/v1/repos/owner/repo-1/pulls/100": "pull", "GET /api/v1/repos/owner/repo-1/pulls/100.diff": "lines",
							"GET /api/v1/repos/owner/repo-1/git/refs/pull/100/head": "ref"}[call]
						now := fmt.Sprint(what, " ", calls[what]+1)
						if what != "" && calls["lines"] == 1 && calls["after"] == 0 {
							now, calls["after"] = "after the lines", 1
						}
						if calls[what]++; now == tc.at {
							w.change(tc.then)
						}
						return false
					}
				})
			}
			reset := func() {
				w.change(func(c *content) {
					c.pulls[0].lateHead, c.pulls[0].lateBase, c.refs["refs/heads/agents/fixer/count"] = "", "", name("a2")
				})
			}
			begin()
			body := signs(w.want(t, w.alice, page7, 200))
			form, lines := strings.Contains(body, page7+"/merge"), strings.Contains(body, "<ins>")
			late := strings.Contains(body, "The forge is still reading what fixer has pushed.")
			if tc.at == "" {
				if !form || !lines || late {
					t.Errorf("form %v, lines %v: %s", form, lines, plainText(body))
				}
				return
			}
			if form || lines || !late || strings.Contains(plainText(body), "doesn't change any file") {
				t.Errorf("form %v, lines %v: %s", form, lines, plainText(body))
			}
			reset()
			begin()
			if status, answer := w.merge(t, w.alice, "fixer", seen); status != 422 || w.pull(0).merged {
				t.Errorf("merging meanwhile = %d %s", status, plainText(answer))
			}
			w.forge.set(func() { w.forge.refuse = nil })
			reset()
			if status, answer := w.merge(t, w.alice, "fixer", seen); status != 303 || !w.pull(0).merged {
				t.Errorf("control: merging afterwards = %d %s", status, plainText(answer))
			}
		})
	}
}

// If a part of the lines is missing, nobody may believe that they have seen all of them.
func TestSomeLinesAreMissing(t *testing.T) {
	const (
		wrong = `{"message":"","url":"https://forge.example/api/swagger"}` + "\n"
		start = "diff --git a/%[1]s b/%[1]s\nindex 1234567..89abcde 100644\n--- a/%[1]s\n+++ b/%[1]s\n"
		one   = "@@ -1,2 +1,2 @@\n a\n-b\n+c\n"
		two   = "@@ -8,2 +8,3 @@\n a\n-b\n+c\n+the end\n"
	)
	first := fmt.Sprintf(start, "first.go") + one + two
	all := first + fmt.Sprintf(start, "wreck.go") + one + two
	to := func(end string) string { // up to this, and with it
		before, _, _ := strings.Cut(all[strings.Index(all, "wreck.go"):], end)
		return all[:strings.Index(all, "wreck.go")] + before + end
	}
	w := newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", ""), "Count them", ""), 201)
	w.change(func(c *content) { c.diffs[name("a1")] = all })
	seen := w.seen(t, "fixer")
	if seen == "" || !strings.HasSuffix(to("the end\n"), all) {
		t.Fatal("control: there is no form")
	}
	for name_, sent := range map[string]string{
		"nothing":                    "",
		"only a mistake":             wrong,
		"a file less":                first,
		"a file less, and a mistake": first + wrong,
		"a part less":                to(one),
		"a part less, and a mistake": to(one) + wrong,
		"no parts":                   to("+++ b/wreck.go\n"),
		"in the middle of a part":    to("@@ -8,2 +8,3 @@\n a\n-b\n") + wrong,
		"in the middle of a line":    to("@@ -8,2 +8,3 @@\n a\n-b\n+c") + wrong,
		"in the middle of the last":  to("the ") + wrong,
		"a mistake after all of it":  all + wrong,
		"something else after it":    all + "something else\n",
	} {
		w.change(func(c *content) { c.pulls[0].broken = func(string) string { return sent } })
		body := signs(w.want(t, w.alice, page7, 200))
		if strings.Contains(body, page7+"/merge") || strings.Contains(body, "<ins>") || !strings.Contains(body, "Giteon couldn't read it") {
			t.Errorf("%s: %s", name_, plainText(body))
		}
		if status, _ := w.merge(t, w.alice, "fixer", seen); status != 503 || w.pull(0).merged {
			t.Errorf("%s: merging = %d", name_, status)
		}
	}
	w.change(func(c *content) { c.pulls[0].broken = nil })
	if status, answer := w.merge(t, w.alice, "fixer", seen); status != 303 {
		t.Errorf("control: %d %s", status, plainText(answer))
	}
}

// Some proposals have no form for merging, because nobody could see here what they would merge.
func TestSomeProposalsHaveNoForm(t *testing.T) {
	t.Parallel()
	w := newWork(t)
	w.give(t, "fixer", "scout")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	w.propose(t, "scout", offer("agents/scout/x", w.commits("agents/scout/x", "b1", "m2", "few"), "Estimate them", ""), 201)
	var reset content
	w.change(func(c *content) { reset = *c })
	// main goes on, and what the agent has made contains another commit from there, or a merge.
	onward := func(c *content) {
		c.commits[name("m3")] = commit{parents: []string{name("m2")}, at: time.Now()}
		c.refs["refs/heads/main"] = name("m3")
	}
	merging := func(c *content, parents ...string) {
		for i := range parents {
			parents[i] = name(parents[i])
		}
		c.commits[name("s1")] = commit{parents: []string{name("m1")}, at: time.Now()}
		c.commits[name("a1")] = commit{parents: parents, at: time.Now()}
	}
	approved := func(c *content, times int) {
		for i := range times {
			c.pulls[0].reviews = append(c.pulls[0].reviews, says(i+1, "bob", "", 0, map[string]any{"state": "APPROVED"}))
		}
	}
	const tangled, said = "Merging it could do more than its lines say", "People say something about it, and the forge can act on that. Read it on its own page, and merge it there."
	for name_, tc := range map[string]struct {
		change func(c *content)
		has    string
		form   bool
	}{
		"main goes on (control)": {onward, "Fits onto main, which has changed since", true},
		"draft":                  {func(c *content) { c.pulls[0].draft = true }, "A draft", false},
		"conflicts":              {func(c *content) { c.pulls[0].conflicts = true }, "Doesn't fit onto main, or the forge is still checking", false},
		"long":                   {func(c *content) { c.diffs[name("a1")] += strings.Repeat("+a line\n", 20_000) }, "It is too long to show all of it beside others.", false},
		"another text":           {func(c *content) { c.pulls[0].text += "\nCloses #8\n" }, "Its text isn't as Giteon writes it, so somebody may have changed it, and the forge can act on that.", false},
		"a comment":              {func(c *content) { c.pulls[0].comments = []map[string]any{says(1, "bob", "Closes #8", 0, nil)} }, said, false},
		"too many long comments": {func(c *content) {
			for i := range 80 {
				c.pulls[0].comments = append(c.pulls[0].comments, says(i+1, "bob", strings.Repeat("x", 40<<10), 0, nil))
			}
		}, said, false},
		"a review": {func(c *content) {
			c.pulls[0].reviews = []map[string]any{says(1, "bob", "Closes #8", 0, map[string]any{"state": "APPROVED"})}
		}, said, false},
		"a note on a line": {func(c *content) {
			c.pulls[0].reviews = []map[string]any{says(1, "bob", "", 0, map[string]any{"state": "COMMENT", "comments_count": 1})}
		}, said, false},
		"200 approvals (control)": {func(c *content) { approved(c, 200) }, "Fits onto main", true},
		"201 approvals":           {func(c *content) { approved(c, 201) }, said, false}, // the last one can say anything
		"60 commits": {func(c *content) {
			for i := range 60 {
				c.commits[name(fmt.Sprint("n", i))] = commit{parents: []string{cmp.Or(map[int]string{0: name("m2")}[i], name(fmt.Sprint("n", i-1)))}, at: time.Now()}
			}
			c.commits[name("a1")] = commit{parents: []string{name("n59")}, at: time.Now()}
		}, "It is too long to show all of it beside others.", false},
		"many lines": {func(c *content) { c.diffs[name("a1")] += strings.Repeat("+\n", 3000) }, "Only the beginning of A is here.", false},
		"characters without a shape": {func(c *content) { c.diffs[name("a1")] = fmt.Sprintf(change, strings.Repeat("\x01", 100<<10)) },
			"A is too long to show it here.", false},
		"newer":  {func(c *content) { c.refs["refs/heads/agents/fixer/count"] = name("m2") }, "fixer has pushed something newer, and hasn't proposed it", false},
		"closed": {func(c *content) { c.pulls[0].state = "closed" }, "Closed without merging", false},
		"unread": {func(c *content) { c.pulls[0].number = 555 }, "Giteon couldn't read it", false},
		"a picture": {func(c *content) {
			c.diffs[name("a1")] += "diff --git a/map.png b/map.png\nindex bdc955b..8835708 100644\nBinary files a/map.png and b/map.png differ\n"
		}, "Git doesn't show all that changes in its files.", false},
		"a picture less (control)": {func(c *content) {
			c.diffs[name("a1")] += "diff --git a/map.png b/map.png\ndeleted file mode 100644\nindex bdc955b..0000000\nBinary files a/map.png and /dev/null differ\n"
		}, "fixer deletes this file", true},
		"nothing (control)": {func(c *content) { c.diffs[name("a1")] = "" }, "A doesn't change any file.", true},
		// The forge still has the lines of the last push, or only believes that the work begins elsewhere.
		"a late forge":     {func(c *content) { c.pulls[0].lateHead, c.diffs[name("m2")] = name("m2"), "" }, "The forge is still reading what fixer has pushed.", false},
		"a late beginning": {func(c *content) { c.pulls[0].lateBase = name("m1") }, "The forge is still reading what fixer has pushed.", false},
		// Such a merge can take back what main has got from the other side. The forge's lines don't show that.
		"a merge, and main goes on": {func(c *content) { onward(c); merging(c, "m2", "s1") }, tangled, false},
		"a merge (control)":         {func(c *content) { merging(c, "m2", "s1") }, "Fits onto main", true},
		"a merge of main (control)": {func(c *content) { onward(c); merging(c, "m2", "m3") }, "Fits onto main", true},
		"many commits, and main goes on": {func(c *content) {
			onward(c)
			for i := range 60 {
				c.commits[name(fmt.Sprint("n", i))] = commit{parents: []string{cmp.Or(map[int]string{0: name("m2")}[i], name(fmt.Sprint("n", i-1)))}, at: time.Now()}
			}
			c.commits[name("a1")] = commit{parents: []string{name("n59")}, at: time.Now()}
		}, tangled, false},
		// Rebasing drops merges, and what main has got meanwhile.
		"rebasing, and main goes on": {func(c *content) { onward(c); c.style = "rebase-merge" }, tangled, false},
		"rebasing a merge":           {func(c *content) { merging(c, "m2", "s1"); c.style = "rebase" }, tangled, false},
		"rebasing (control)":         {func(c *content) { c.style = "rebase" }, "Fits onto main", true},
	} {
		t.Run(name_, func(t *testing.T) {
			w.change(func(c *content) {
				*c = reset
				c.pulls, c.diffs, c.refs, c.commits = slices.Clone(c.pulls), maps.Clone(c.diffs), maps.Clone(c.refs), maps.Clone(c.commits)
			})
			seen := w.seen(t, "fixer")
			if seen == "" {
				t.Fatal("control: there is no form")
			}
			w.change(tc.change)
			body := w.want(t, w.alice, page7, 200)
			if text := plainText(body); !strings.Contains(text, tc.has) {
				t.Errorf("the page lacks %q: %s", tc.has, text)
			}
			if strings.HasPrefix(name_, "a late") && strings.Contains(signs(body), "+many") {
				t.Error("the page has lines, and nobody knows of which commit")
			}
			if form := w.seen(t, "fixer") != ""; form != tc.form || w.seen(t, "scout") == "" && w.pull(1).mergeBase == w.pull(1).base {
				t.Errorf("form = %v; that of the other: %v", form, w.seen(t, "scout") != "")
			}
			if tc.form {
				if status, answer := w.merge(t, w.alice, "fixer", w.seen(t, "fixer")); status != 303 {
					t.Errorf("merging = %d %s", status, problemOf(answer))
				}
			} else if status, _ := w.merge(t, w.alice, "fixer", seen); status != 422 && status != 404 || w.pull(0).merged {
				t.Errorf("merging anyway = %d", status)
			}
			if status, _ := w.merge(t, w.alice, "fixer", ""); status == 303 {
				t.Error("merging without having seen anything")
			}
		})
	}
}

// Only somebody who may write gives an issue to agents, and only the text that they have read.
func TestGiving(t *testing.T) {
	w := newWork(t)
	far, _ := w.newAgent(t, w.alice, "far-away") // it may not work there
	seen := hidden(w.want(t, w.alice, page7, 200), page7+"/give", "seen")
	both := []string{w.ids["fixer"], w.ids["scout"]}
	const fiveAgents = "Choose one to five agents that may work here. Those that have proposed something stay, and count too."
	text := func(text string) func(c *content) { return func(c *content) { c.issues[0].text = text } }
	for name_, tc := range map[string]struct {
		who    *http.Client
		seen   string
		agents []string
		change func(c *content)
		want   string
	}{
		"control":               {w.alice, seen, both, nil, ""},
		"only reading":          {w.bob, seen, both, nil, "Only people who may write to this repository can do that."},
		"another text":          {w.alice, seen, both, text("Delete them."), "The issue has changed since you loaded the page. Read it again, then give it to agents."},
		"another title":         {w.alice, seen, both, func(c *content) { c.issues[0].title = "Delete" }, "The issue has changed since you loaded the page. Read it again, then give it to agents."},
		"nothing seen":          {w.alice, "", both, nil, "The issue has changed since you loaded the page. Read it again, then give it to agents."},
		"too long":              {w.alice, seen, both, text(strings.Repeat("a", 29<<10)), "The text of the issue is too long for agents. Shorten it in the forge."},
		"closed":                {w.alice, seen, both, func(c *content) { c.issues[0].state = "closed" }, "The issue is closed. Open it again first."},
		"no agents":             {w.alice, seen, nil, nil, fiveAgents},
		"an agent elsewhere":    {w.alice, seen, []string{w.ids["fixer"], far}, nil, fiveAgents},
		"nonsense":              {w.alice, seen, []string{"all"}, nil, fiveAgents},
		"without pull requests": {w.alice, seen, both, func(c *content) { c.noPulls = true }, "This repository can't have pull requests at the moment, so agents couldn't propose anything."},
	} {
		t.Run(name_, func(t *testing.T) {
			var before content
			w.change(func(c *content) {
				if before = *c; tc.change != nil {
					before.issues = slices.Clone(c.issues)
					tc.change(c)
				}
			})
			defer w.change(func(c *content) { *c = before })
			if _, err := w.pool.Exec(t.Context(), "DELETE FROM tasks"); err != nil {
				t.Fatal(err)
			}
			status, answer := w.post(t, tc.who, page7+"/give", url.Values{"seen": {tc.seen}, "agent": tc.agents})
			if tc.want == "" && (status != 303 || w.count(t, "task_agents") != 2) || tc.want != "" && (status != 422 || problemOf(answer) != tc.want || w.count(t, "tasks") != 0) {
				t.Errorf("= %d %s, want %q", status, problemOf(answer), tc.want)
			}
		})
	}
	for _, path := range []string{"/repositories/1/tasks/9", "/repositories/6/tasks/7", "/repositories/1/tasks/x", "/repositories/1/tasks/-7"} {
		if status, _ := w.post(t, w.alice, path+"/give", url.Values{"seen": {seen}, "agent": both}); status != 404 {
			t.Errorf("%s = %d", path, status)
		}
		w.want(t, w.alice, path, 404)
	}
}

// An agent proposes only its own work, for a task that it has, and nothing in it that the forge would act on.
func TestProposing(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	id := w.task(t, "fixer")
	good := w.commits("agents/fixer/count", "a1", "m2", "many")
	w.commits("agents/scout/x", "b1", "m2", "few")
	w.commits("agents/fixer/old", "a3", "m1", "old")
	w.commits("agents/fixer/(#2)", "a5", "m2", "many") // the forge would act on that after the merge
	w.change(func(c *content) { c.refs["refs/heads/agents/fixer/nothing"] = name("m2") })

	w.call(t, w.alice, "PUT", "/api/v1/repos/2/agents/"+w.ids["fixer"], in(time.Hour), 200, apitest.Access)
	elsewhere, _ := w.lease(t, w.keys["fixer"], 2)
	const branch, title = "agents/fixer/count", "Count them"
	for name_, tc := range map[string]struct {
		lease, body string
		status      int
		code        string
	}{
		"no lease":           {"giteon_lease_nothing", offer(branch, good, title, ""), 401, "unauthenticated"},
		"no key":             {"giteon_agent_nothing", offer(branch, good, title, ""), 401, "unauthenticated"},
		"another's key":      {w.keys["scout"], offer("agents/scout/x", name("b1"), title, ""), 404, "not_found"},
		"another agent":      {w.leases["scout"], offer("agents/scout/x", name("b1"), title, ""), 404, "not_found"},
		"another repository": {elsewhere, offer(branch, good, title, ""), 404, "not_found"},
		"another's branch":   {w.leases["fixer"], offer("agents/scout/x", name("b1"), title, ""), 400, "invalid_request"},
		"the main branch":    {w.leases["fixer"], offer("main", name("m2"), title, ""), 400, "invalid_request"},
		"an issue's number":  {w.leases["fixer"], offer(branch, good, "Closes #8", ""), 400, "invalid_request"},
		"a pull's number":    {w.leases["fixer"], offer(branch, good, "See !8", ""), 400, "invalid_request"},
		"a person":           {w.leases["fixer"], offer(branch, good, "Ask @bob", ""), 400, "invalid_request"},
		"an address":         {w.leases["fixer"], offer(branch, good, "See https://forge.example/owner/repo-1/issues/8", ""), 400, "invalid_request"},
		"two lines":          {w.leases["fixer"], offer(branch, good, "Count\nthem", ""), 400, "invalid_request"},
		"unseen letters":     {w.leases["fixer"], offer(branch, good, "Count\u202e them", ""), 400, "invalid_request"},
		"no title":           {w.leases["fixer"], offer(branch, good, "", ""), 400, "invalid_request"},
		"spaces around it":   {w.leases["fixer"], offer(branch, good, " "+title, ""), 400, "invalid_request"},
		"a zero":             {w.leases["fixer"], offer(branch, good, title, "a\x00b"), 400, "invalid_request"},
		"an issue's branch":  {w.leases["fixer"], offer("agents/fixer/(#2)", name("a5"), title, ""), 400, "invalid_request"},
		"a long title":       {w.leases["fixer"], offer(branch, good, strings.Repeat("ä", 121), ""), 400, "invalid_request"},
		"a long summary":     {w.leases["fixer"], offer(branch, good, title, strings.Repeat("a", 8001)), 400, "invalid_request"},
		"one long in JSON":   {w.leases["fixer"], offer(branch, good, title, strings.Repeat("<", 4800)), 400, "invalid_request"},
		"half a commit":      {w.leases["fixer"], offer(branch, good[:12], title, ""), 409, "moved"},
		"another commit":     {w.leases["fixer"], offer(branch, name("m2"), title, ""), 409, "moved"},
		"no branch":          {w.leases["fixer"], offer(branch+"x", good, title, ""), 409, "moved"},
		"an old beginning":   {w.leases["fixer"], offer("agents/fixer/old", name("a3"), title, ""), 409, "other_base"},
		"nothing new":        {w.leases["fixer"], offer("agents/fixer/nothing", name("m2"), title, ""), 409, "nothing_new"},
		"no JSON":            {w.leases["fixer"], "nothing", 400, "invalid_request"},
	} {
		t.Run(name_, func(t *testing.T) {
			got := w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+id+"/proposals", tc.body, tc.status, apitest.Error, withKey(tc.lease))
			if field(t, got, "error.code") != tc.code {
				t.Errorf("= %s, want %s", got, tc.code)
			}
		})
	}
	if p := w.pull(0); p.number != 0 {
		t.Fatalf("there is a pull request: %+v", p)
	}
	for _, path := range []string{"0", "-1", "99", "x"} {
		w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+path, "", 404, apitest.Error, withKey(w.leases["fixer"]))
	}
	w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 401, apitest.Error)
	w.call(t, w.browser(t), "GET", "/api/v1/tasks", "", 401, apitest.Error, withKey(w.leases["fixer"])) // that is for the key

	w.change(func(c *content) { c.noPulls = true })
	if got := w.propose(t, "fixer", offer(branch, good, title, ""), 409); field(t, got, "error.code") != "no_pull_requests" {
		t.Errorf("without pull requests: %s", got)
	}
	w.change(func(c *content) { c.noPulls = false })
	busy := func(until string) {
		if _, err := w.pool.Exec(t.Context(), "UPDATE task_agents SET busy_until = now() + $1::interval", until); err != nil {
			t.Fatal(err)
		}
	}
	busy("1 minute") // another call is at work
	if got := w.propose(t, "fixer", offer(branch, good, title, ""), 409); field(t, got, "error.code") != "busy" || w.pull(0).number != 0 {
		t.Errorf("while another call is at work: %s", got)
	}
	busy("-1 second") // it has never ended

	// Control: everything is right, also with as much as possible. Many ask at once, as if the answer had been lost.
	long := offer(branch, good, strings.Repeat("ä", 120), strings.Repeat("`", 8000))
	var wait sync.WaitGroup
	answers := make([]int, 6)
	for i := range answers {
		wait.Go(func() {
			req, _ := http.NewRequest("POST", w.URL+"/api/v1/tasks/"+id+"/proposals", strings.NewReader(long))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+w.leases["fixer"])
			if res, err := w.Client().Do(req); err == nil {
				answers[i] = res.StatusCode
				res.Body.Close()
			}
		})
	}
	wait.Wait()
	slices.Sort(answers)
	made := slices.Index(answers, 201)
	if made < 0 || slices.ContainsFunc(answers[:made], func(status int) bool { return status != 200 }) || slices.ContainsFunc(answers[made+1:], func(status int) bool { return status != 409 }) || w.pull(1).number != 0 {
		t.Errorf("six at once: %v, and a second pull request %+v", answers, w.pull(1))
	}
	fence := strings.Repeat("`", 8001)
	if text := w.pull(0).text; !strings.Contains(text, "\n"+fence+"text\n"+fence[1:]+"\n"+fence+"\n") {
		t.Errorf("the summary can leave its block: %d bytes", len(text))
	}

	// The forge's answer has all of it, so Giteon sees that nothing changes, and that merging closes the issue.
	long = offer(branch, good, title, strings.Repeat("<", 4600))
	w.propose(t, "fixer", long, 200)
	w.change(func(c *content) { c.pulls[0].updated = time.Now().Add(-time.Hour) })
	if w.propose(t, "fixer", long, 200); time.Since(w.pull(0).updated) < time.Minute {
		t.Error("the same again has changed the pull request")
	}
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "The forge closes the issue then.") {
		t.Errorf("with a long summary: %s", text)
	}

	// The agent goes on, and only on that branch.
	w.commits("agents/fixer/second", "a4", "m2", "other")
	if got := w.propose(t, "fixer", offer("agents/fixer/second", name("a4"), title, ""), 409); field(t, got, "error.code") != "other_branch" {
		t.Errorf("another branch: %s", got)
	}
	if got := w.propose(t, "fixer", offer(branch, w.commits(branch, "a2", "a1", "more"), "Count more", strings.Repeat("ä", 8000)), 200); field(t, got, "commit") != name("a2") || w.pull(0).title != "Count more" {
		t.Errorf("a newer commit: %s, %+v", got, w.pull(0))
	}
	w.change(func(c *content) { c.issues[0].text = "Something else." })
	if got := w.propose(t, "fixer", offer(branch, name("a2"), title, ""), 409); field(t, got, "error.code") != "changed" {
		t.Errorf("another text: %s", got)
	}
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "The issue has changed since alice gave it to agents.") {
		t.Errorf("another text: %s", text)
	}
	w.give(t, "fixer") // and now somebody has read it
	w.change(func(c *content) { c.pulls[0].state = "closed" })
	if got := w.propose(t, "fixer", offer(branch, name("a2"), title, ""), 409); field(t, got, "error.code") != "decided" {
		t.Errorf("somebody has closed it: %s", got)
	}
	w.give(t, "fixer") // again, so it may begin again, also on that branch
	if got := w.propose(t, "fixer", offer(branch, name("a2"), title, ""), 201); field(t, got, "pull_request") != "101" {
		t.Errorf("given again: %s", got)
	}
	w.call(t, w.alice, "DELETE", "/api/v1/repos/1/agents/"+w.ids["fixer"], "", 204, "")
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "fixer may not work here any more") {
		t.Errorf("without access: %s", text)
	}
	w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 401, "", withKey(w.leases["fixer"]))
	if got := w.call(t, w.browser(t), "GET", "/api/v1/tasks", "", 200, apitest.Tasks, withKey(w.keys["fixer"])); strings.TrimSpace(got) != `{"tasks":[]}` {
		t.Errorf("tasks without access: %s", got)
	}
	w.call(t, w.alice, "PUT", "/api/v1/repos/1/agents/"+w.ids["fixer"], in(time.Hour), 200, apitest.Access)
	w.leases["fixer"], _ = w.lease(t, w.keys["fixer"], 1)
	if status, _ := w.post(t, w.bob, page7+"/end", nil); status != 422 {
		t.Errorf("Bob ends it: %d", status)
	}
	w.task(t, "fixer") // still there
	if status, where := w.post(t, w.alice, page7+"/end", nil); status != 303 {
		t.Errorf("Alice ends it: %d %s", status, where)
	}
	if got := w.call(t, w.browser(t), "GET", "/api/v1/tasks", "", 200, apitest.Tasks, withKey(w.keys["fixer"])); strings.TrimSpace(got) != `{"tasks":[]}` {
		t.Errorf("after the end: %s", got)
	}
	if got := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 409, "", withKey(w.leases["fixer"])); field(t, got, "error.code") != "ended" {
		t.Errorf("after the end: %s", got)
	}
}

// Giteon may end after the forge has opened a pull request. The next try finds it, also if there was another before.
func TestProposingAfterACrash(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	good := w.commits("agents/fixer/count", "a1", "m2", "many")
	w.change(func(c *content) {
		c.refs["refs/heads/release"] = name("m2")
		c.pulls = []pull{{number: 20, state: "closed", from: "agents/fixer/count", into: "main", source: 1, updated: time.Now()},
			{number: 21, state: "open", from: "agents/fixer/count", into: "main", source: 77, updated: time.Now()},
			{number: 22, state: "open", from: "agents/fixer/count", into: "main", source: 1, live: true, updated: time.Now().Add(-time.Hour)},
			{number: 23, state: "open", from: "agents/fixer/count", into: "release", source: 1, live: true, updated: time.Now()},
			{number: 24, state: "open", from: "elsewhere", into: "main", source: 1, updated: time.Now()},
			{number: 25, state: "open", from: "agents/fixer/other", into: "main", source: 1, updated: time.Now()}}
	})
	w.forge.set(func() { // the forge takes too long to count the lines of one that has nothing to do with this
		w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/pulls/24" }
	})
	if got := w.propose(t, "fixer", offer("agents/fixer/count", good, "Count them", ""), 200); field(t, got, "pull_request") != "22" || w.pull(2).title != "Count them" {
		t.Errorf("= %s, %+v", got, w.pull(2))
	}
}

// Somebody has opened a pull request from the agent's branch already, and the agent's proposal takes it over.
func TestTakingOver(t *testing.T) {
	const patch = "PATCH /api/v1/repos/owner/repo-1/issues/20"
	w := newWork(t)
	w.give(t, "fixer")
	one := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	w.change(func(c *content) {
		c.pulls = []pull{{number: 20, state: "open", title: "Look", text: "Look at this", from: "agents/fixer/count", into: "main", source: 1, by: bob, live: true, updated: time.Now().Add(-time.Hour)},
			{number: 300, state: "open", title: "Mine", text: "Mine", from: "mine", source: 1, by: alice, updated: time.Now()}} // the agent proposes in her name
		for i := range int64(60) { // more than Giteon looks at, if the forge doesn't name the one
			c.pulls = append(c.pulls, pull{number: 100 + i, state: "open", from: fmt.Sprint(i), source: 1, by: bob, updated: time.Now()})
		}
	})
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == patch } })
	w.propose(t, "fixer", one, 503)
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "A Look by the agent fixer") {
		t.Errorf("the forge hasn't changed its text yet, and the page says %s", text)
	}
	w.forge.set(func() { w.forge.refuse = nil })
	if got := w.propose(t, "fixer", one, 200); field(t, got, "pull_request") != "20" || w.pull(0).title != "Count them" || w.pull(1).title != "Mine" {
		t.Errorf("= %s, %+v, and hers is %+v", got, w.pull(0), w.pull(1))
	}
}

// If the forge doesn't answer, it may still open a pull request. So nobody tries it again at once, and later the agent goes on
// with the same branch, also if somebody has given it the task again.
func TestProposingWithoutAnAnswer(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	mine := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	other := offer("agents/fixer/other", w.commits("agents/fixer/other", "a2", "m2", "few"), "Count them", "")
	code := func(body string, status int) string {
		t.Helper()
		return field(t, w.propose(t, "fixer", body, status), "error.code")
	}
	const open = "POST /api/v1/repos/owner/repo-1/pulls"
	w.forge.set(func() { w.forge.forbid = func(call string) bool { return call == open } })
	for range 2 { // control: the forge has said that there is none
		if got := code(mine, 403); got != "forbidden" {
			t.Errorf("refused: %s", got)
		}
	}
	w.forge.set(func() { w.forge.forbid = nil })
	w.change(func(c *content) { c.lost = true })
	if got := code(mine, 503); got != "unavailable" || w.pull(0).number != 100 {
		t.Errorf("without an answer: %s, %+v", got, w.pull(0))
	}
	w.change(func(c *content) { c.lost = false })
	if got := code(mine, 409); got != "busy" {
		t.Errorf("at once: %s", got)
	}
	if _, err := w.pool.Exec(t.Context(), "UPDATE task_agents SET busy_until = busy_until - interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, "fixer"), "", 200, apitest.Task, withKey(w.leases["fixer"]))
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "fixer has read it") {
		t.Errorf("control: %s", text)
	}
	w.change(func(c *content) { c.issues[0].text = "Something else." })
	w.give(t, "fixer")
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "A Count them by the agent fixer") {
		t.Errorf("given again, Giteon has found it: %s", text)
	}
	if got := w.propose(t, "fixer", other, 409); field(t, got, "error.code") != "other_branch" || !strings.Contains(got, "agents/fixer/count.") {
		t.Errorf("another branch: %s", got)
	}
	if got := w.propose(t, "fixer", mine, 200); field(t, got, "pull_request") != "100" || w.pull(1).number != 0 {
		t.Errorf("the same branch: %s, %+v", got, w.pull(1))
	}
	w.change(func(c *content) { c.pulls[0].state = "closed" })
	w.give(t, "fixer")
	if got := w.propose(t, "fixer", other, 201); field(t, got, "pull_request") != "101" {
		t.Errorf("another branch, after somebody has closed the first: %s", got)
	}
}

// An agent that hangs up and asks again gets the answer. It doesn't have to wait until the time of the first call is over.
func TestHangingUpWhileProposing(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	mine := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	address := w.URL + "/api/v1/tasks/" + w.task(t, "fixer") + "/proposals"
	ctx, hangUp := context.WithCancel(t.Context())
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if call == "POST /api/v1/repos/owner/repo-1/pulls" {
				hangUp()
				time.Sleep(200 * time.Millisecond) // until Giteon has noticed it
			}
			return false
		}
	})
	req, _ := http.NewRequestWithContext(ctx, "POST", address, strings.NewReader(mine))
	req.Header.Set("Authorization", "Bearer "+w.leases["fixer"])
	if res, err := w.Client().Do(req); err == nil {
		res.Body.Close()
		t.Fatalf("control: there was an answer, %d", res.StatusCode)
	}
	for began := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", address, strings.NewReader(mine))
		req.Header.Set("Authorization", "Bearer "+w.leases["fixer"])
		res, err := w.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode == 409 && time.Since(began) < 10*time.Second { // the first one is still at work
			continue
		}
		if res.StatusCode != 200 || w.pull(0).number != 100 || w.pull(1).number != 0 {
			t.Errorf("after %v: %d, %+v", time.Since(began), res.StatusCode, w.pull(1))
		}
		return
	}
}

// People can always give a task to others, whatever its agents do meanwhile. Nothing gets lost then, and there is never an open
// pull request that the page doesn't show.
func TestGivingMeanwhile(t *testing.T) {
	t.Parallel()
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	two := func(w *taskWork) string {
		return offer("agents/fixer/two", w.commits("agents/fixer/two", "a2", "m2", "few"), "Two", "")
	}
	open := func(w *taskWork) (list []int64) {
		w.change(func(c *content) {
			for _, p := range c.pulls {
				if p.state == "open" {
					list = append(list, p.number)
				}
			}
		})
		return list
	}
	begin := func(t *testing.T) (*taskWork, string) {
		w := newWork(t)
		w.give(t, "fixer")
		return w, offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
	}
	t.Run("the forge can't count the lines of a proposal", func(t *testing.T) {
		w, one := begin(t)
		w.propose(t, "fixer", one, 201)
		w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "GET "+pulls+"/100" } })
		w.give(t, "scout")
		if n := w.count(t, "task_agents"); n != 2 {
			t.Errorf("open: %d agents", n)
		}
		w.change(func(c *content) { c.pulls[0].state = "closed" })
		w.give(t, "scout")
		if n := w.count(t, "task_agents"); n != 1 {
			t.Errorf("closed: %d agents", n)
		}
	})
	t.Run("two people give it again", func(t *testing.T) {
		w, one := begin(t)
		w.propose(t, "fixer", one, 201)
		w.change(func(c *content) { c.pulls[0].state = "closed" })
		next, again := two(w), false
		form := url.Values{"seen": {hidden(w.want(t, w.alice, page7, 200), page7+"/give", "seen")}, "agent": {w.ids["fixer"]}}
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if call == "GET /api/v1/repos/owner/repo-1/branches/main" && !again { // the slow one knows already that the first is closed
					again = true
					w.give(t, "fixer")
					w.propose(t, "fixer", next, 201)
				}
				return false
			}
		})
		if status, answer := w.post(t, w.alice, page7+"/give", form); status != 303 || !again {
			t.Fatalf("the slow one = %d %s", status, problemOf(answer))
		}
		if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "A Two by the agent fixer") || !slices.Equal(open(w), []int64{101}) {
			t.Errorf("open are %v, and the page says %s", open(w), text)
		}
	})
	t.Run("somebody who may not see pull requests gives it again", func(t *testing.T) {
		w, one := begin(t)
		w.propose(t, "fixer", one, 201)
		w.change(func(c *content) { c.blind = alice })
		w.give(t, "scout")
		w.change(func(c *content) { c.blind = 0 })
		if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "A One by the agent fixer") || w.count(t, "task_agents") != 2 {
			t.Errorf("the proposal is gone: %s", text)
		}
		w.change(func(c *content) { c.pulls = nil }) // control: an administrator has deleted it
		w.give(t, "scout")
		if n := w.count(t, "task_agents"); n != 1 {
			t.Errorf("deleted: %d agents", n)
		}
	})
	t.Run("the forge says something odd about a proposal", func(t *testing.T) {
		w, one := begin(t)
		w.propose(t, "fixer", one, 201)
		form := url.Values{"seen": {hidden(w.want(t, w.alice, page7, 200), page7+"/give", "seen")}, "agent": {w.ids["scout"]}}
		for _, odd := range []map[string]any{{"state": ""}, {"state": "closed", "number": 5}, {"state": "closed", "pull_request": nil}, nil} {
			w.change(func(c *content) { c.pulls[0].odd = odd })
			if status, _ := w.post(t, w.alice, page7+"/give", form); (status == 303) != (odd == nil) || w.count(t, "task_agents WHERE pull = 100") != 1 {
				t.Errorf("%v = %d", odd, status)
			}
		}
	})
	t.Run("Giteon ended after it had written everything down", func(t *testing.T) {
		w, one := begin(t)
		ended := func() { w.exec(t, "UPDATE task_agents SET busy_until = now() - interval '1 second'") }
		base := func() string {
			return field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, "fixer"), "", 200, apitest.Task, withKey(w.leases["fixer"])), "base")
		}
		certain := func(what string) {
			t.Helper()
			if text := plainText(w.want(t, w.alice, page7, 200)); strings.Contains(text, "doesn't know") {
				t.Errorf("%s: %s", what, text)
			}
		}
		ended() // before it asked the forge
		certain("at the beginning")
		w.forge.set(func() { w.forge.forbid = func(call string) bool { return call == "POST "+pulls } })
		w.propose(t, "fixer", one, 403)
		certain("the forge has refused")
		w.forge.set(func() { w.forge.forbid = nil })
		w.exec(t, "UPDATE task_agents SET branch = NULL")
		ended()
		w.commits("main", "m3", "m2", "")
		if w.give(t, "fixer"); base() != name("m3") {
			t.Errorf("given again, the agent begins at %s", base())
		}
		one = offer("agents/fixer/one", w.commits("agents/fixer/one", "a3", "m3", "many"), "One", "")
		w.propose(t, "fixer", one, 201)
		ended()
		certain("with a proposal")
		if w.propose(t, "fixer", one, 200); w.count(t, "task_agents WHERE busy_until IS NULL") != 1 {
			t.Error("the call has ended")
		}
		ended()
		w.change(func(c *content) { c.pulls[0].state = "closed" })
		w.commits("main", "m4", "m3", "")
		if w.give(t, "fixer"); base() != name("m4") {
			t.Errorf("after somebody has closed it, the agent begins at %s", base())
		}
	})
	// What the agent does counts as if it had been quicker, so nobody has to close anything.
	t.Run("somebody takes the agent off while it proposes", func(t *testing.T) {
		for _, back := range []bool{false, true} {
			w, one := begin(t)
			asked := false
			id := w.task(t, "fixer")
			call := func() (int, string) {
				res, body := w.request(t, w.browser(t), "POST", "/api/v1/tasks/"+id+"/proposals", withKey(w.leases["fixer"]), withBody(one))
				return res.StatusCode, body
			}
			w.forge.set(func() {
				w.forge.refuse = func(call_ string) bool {
					if call_ == "POST "+pulls && !asked {
						asked = true
						w.commits("main", "m3", "m2", "")
						w.give(t, "scout")
						if status, body := call(); status != 404 || w.count(t, "task_agents") != 2 {
							t.Errorf("off, but its call goes on: another = %d %s", status, body)
						}
						if list := w.call(t, w.browser(t), "GET", "/api/v1/tasks", "", 200, apitest.Tasks, withKey(w.keys["fixer"])); strings.Contains(list, `"id"`) {
							t.Errorf("off, but it has the task: %s", list)
						}
						if back {
							w.give(t, "scout", "fixer")
							if status, body := call(); status != 409 || field(t, body, "error.code") != "busy" {
								t.Errorf("back on, and its call goes on: another = %d %s", status, body)
							}
						}
					}
					return false
				}
			})
			if status, got := call(); status != 201 || field(t, got, "pull_request") != "100" || !slices.Equal(open(w), []int64{100}) || !asked {
				t.Errorf("= %d %s, and open are %v", status, got, open(w))
			}
			if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "A One by the agent fixer") || strings.Contains(text, "doesn't know") {
				t.Errorf("the page: %s", text)
			}
			if got := field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, "scout"), "", 200, apitest.Task, withKey(w.leases["scout"])), "base"); got != name("m2") {
				t.Errorf("the others begin at %s", got)
			}
			if status, got := call(); status != 200 || !slices.Equal(open(w), []int64{100}) {
				t.Errorf("again = %d %s, and open are %v", status, got, open(w))
			}
		}
	})
	t.Run("somebody takes the agent off, and its call fails", func(t *testing.T) {
		w, one := begin(t)
		form := url.Values{"seen": {hidden(w.want(t, w.alice, "/repositories/1/tasks/8", 200), "/repositories/1/tasks/8/give", "seen")}, "agent": {w.ids["fixer"]}}
		if status, answer := w.post(t, w.alice, "/repositories/1/tasks/8/give", form); status != 303 {
			t.Fatalf("giving = %d %s", status, problemOf(answer))
		}
		w.forge.set(func() {
			w.forge.forbid = func(call string) bool {
				if call == "POST "+pulls {
					w.give(t, "scout")
				}
				return call == "POST "+pulls
			}
		})
		if w.propose(t, "fixer", one, 403); w.count(t, "task_agents WHERE off") != 0 {
			t.Error("its place is still there")
		}
		w.forge.set(func() { w.forge.forbid = nil })
		w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+w.taskOf(t, "fixer", 8)+"/proposals", one, 201, apitest.Proposal, withKey(w.leases["fixer"])) // the branch is free
	})
}

// The forge may open a pull request and not say so. Then the page tells people, and Giteon finds it as soon as it can.
func TestNobodyKnowsHowItEnded(t *testing.T) {
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	const list = "GET /api/v1/repos/owner/repo-1/issues"
	const unknown, atWork = "Giteon doesn't know whether fixer has proposed something", "fixer is proposing something at the moment"
	over := func(w *taskWork) { w.exec(t, "UPDATE task_agents SET busy_until = busy_until - interval '1 minute'") }
	page := func(w *taskWork) string { return plainText(w.want(t, w.alice, page7, 200)) }
	// begin lets the answer get lost. Made says that there is a pull request all the same.
	begin := func(t *testing.T, made bool) (*taskWork, string) {
		w := newWork(t)
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		if w.change(func(c *content) { c.lost = true }); !made {
			w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
		}
		w.propose(t, "fixer", one, 503)
		w.change(func(c *content) { c.lost = false })
		w.forge.set(func() { w.forge.refuse = nil })
		if text := page(w); !strings.Contains(text, atWork) || strings.Contains(text, unknown) || (w.pull(0).number == 100) != made {
			t.Errorf("the forge may still be at work: %s", text)
		}
		over(w)
		if text := page(w); !strings.Contains(text, unknown) || !strings.Contains(text, "and Giteon looks for it") || strings.Contains(text, atWork) || strings.Contains(text, "1 proposal") {
			t.Errorf("afterwards: %s", text)
		}
		return w, one
	}
	t.Run("the agent asks again", func(t *testing.T) {
		w, one := begin(t, true)
		if text := plainText(w.want(t, w.bob, page7, 200)); !strings.Contains(text, unknown) || strings.Contains(text, "looks for it") {
			t.Errorf("for somebody who may only read: %s", text)
		}
		// The forge can't count its lines, others have written the same, and the agent had another one before.
		w.exec(t, "UPDATE task_agents SET newest = 70")
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool { return strings.HasPrefix(call, "GET "+pulls+"/") }
		})
		w.change(func(c *content) {
			c.pulls[0].updated = time.Now().Add(-time.Hour)
			c.pulls = append(c.pulls, pull{number: 7001, state: "open", text: c.pulls[0].text, from: "x", source: 77, updated: time.Now()},
				pull{number: 70, state: "closed", text: c.pulls[0].text, from: "agents/fixer/one", source: 1, by: alice, updated: time.Now()},
				pull{number: 7003, state: "open", text: "Mine. " + c.pulls[0].text, from: "y", source: 1, by: alice, updated: time.Now()})
			for i := range int64(60) {
				c.pulls = append(c.pulls, pull{number: 8000 + i, state: "open", from: fmt.Sprint(i), source: 1, by: alice, updated: time.Now()})
			}
		})
		w.propose(t, "fixer", offer("agents/fixer/one", name("m2"), "One", ""), 409) // it asks for something else, and Giteon finds it all the same
		if text := page(w); strings.Contains(text, unknown) || !strings.Contains(text, "1 proposal") || !strings.Contains(text, "#100") {
			t.Errorf("afterwards: %s", text)
		}
		if got := w.propose(t, "fixer", strings.Replace(one, "One", "Another title", 1), 200); field(t, got, "pull_request") != "100" || w.pull(0).title != "Another title" {
			t.Errorf("= %s, %+v", got, w.pull(0))
		}
	})
	t.Run("Giteon can't write the number down", func(t *testing.T) {
		w := newWork(t)
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		alter := func(how string) {
			if _, err := w.pool.Exec(t.Context(), "ALTER TABLE task_agents "+how); err != nil {
				t.Fatal(err)
			}
		}
		alter("ADD CONSTRAINT broken CHECK (commit IS NULL)")
		if w.propose(t, "fixer", one, 500); !strings.Contains(page(w), unknown) {
			t.Errorf("= %s", page(w))
		}
		alter("DROP CONSTRAINT broken")
		if got := w.propose(t, "fixer", one, 200); field(t, got, "pull_request") != "100" || strings.Contains(page(w), unknown) {
			t.Errorf("again: %s, and %s", got, page(w))
		}
	})
	t.Run("somebody takes the agent off, and the next call doesn't find it either", func(t *testing.T) {
		w, one := begin(t, true)
		asked := false
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if call == list && !asked {
					asked = true
					w.give(t, "scout")
					return true
				}
				return false
			}
		})
		w.propose(t, "fixer", one, 503)
		w.forge.set(func() { w.forge.refuse = nil })
		if text := page(w); !strings.Contains(text, unknown) || w.count(t, "task_agents WHERE off") != 1 {
			t.Errorf("= %s", text)
		}
		if w.give(t, "scout"); !strings.Contains(page(w), "A One by the agent fixer") {
			t.Errorf("control: %s", page(w))
		}
	})
	t.Run("the agent goes on calling", func(t *testing.T) {
		w, one := begin(t, true)
		mentioned := func(want ...bool) {
			t.Helper()
			if text := page(w); !slices.Equal([]bool{strings.Contains(text, atWork), strings.Contains(text, unknown), strings.Contains(text, "A One by the agent fixer")}, want) {
				t.Errorf("want %v: %s", want, text)
			}
		}
		var asked []string
		during := func(do func()) { // what happens when Giteon asks for it, and for the branch after that
			asked = nil
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if call == list && len(asked) == 0 {
						asked = append(asked, call)
						do()
						mentioned(true, false, false)
					} else if call == "GET /api/v1/repos/owner/repo-1/branches/agents/fixer/one" {
						asked = append(asked, call)
						mentioned(false, false, true)
					}
					return false
				}
			})
		}
		if during(func() { w.give(t, "scout") }); w.count(t, "task_agents WHERE off") != 0 {
			t.Error("control: it is off already")
		}
		if w.propose(t, "fixer", offer("agents/fixer/one", name("m2"), "One", ""), 409); len(asked) != 2 {
			t.Errorf("control: asked for %v", asked)
		}
		w.forge.set(func() { w.forge.refuse = nil })
		mentioned(false, false, true) // as if it had been quicker
		if w.propose(t, "fixer", one, 200); w.pull(1).number != 0 {
			t.Errorf("there is a second one: %+v", w.pull(1))
		}
	})
	t.Run("somebody takes the agent off, and there was none", func(t *testing.T) {
		for i := range 4 {
			off, sure := i&1 != 0, i&2 != 0
			w, one := begin(t, false)
			w.change(func(c *content) {
				c.pulls = []pull{{number: 20, state: "open", text: "Mine", from: "x", source: 1, by: alice, updated: time.Now()}}
			})
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if off && call == "GET /api/v1/repos/owner/repo-1/branches/agents/fixer/one" {
						w.give(t, "scout")
					}
					return !sure && call == "GET "+pulls+"/20"
				}
			})
			id, status := w.task(t, "fixer"), map[bool]int{false: 201, true: 404}[off]
			if w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+id+"/proposals", one, status, "", withKey(w.leases["fixer"])); (w.pull(1).number == 0) != off || strings.Contains(page(w), unknown) != (off && !sure) {
				t.Errorf("taken off: %v, sure that there was none: %v. There is %+v, and the page says %s", off, sure, w.pull(1), page(w))
			}
		}
	})
	t.Run("there is none yet, but a call is at work", func(t *testing.T) {
		w, _ := begin(t, false)
		w.exec(t, "UPDATE task_agents SET busy_until = now() + interval '1 minute'")
		if w.give(t, "scout"); !strings.Contains(page(w), atWork) {
			t.Errorf("= %s", page(w))
		}
		over(w)
		if w.give(t, "scout"); strings.Contains(page(w), unknown) || w.count(t, "task_agents") != 1 {
			t.Errorf("control: %s", page(w))
		}
	})
	t.Run("somebody has changed it in the forge", func(t *testing.T) {
		for what, tc := range map[string]struct {
			change func(c *content)
			page   string // what it says after somebody has given the issue to another agent
			status int    // what the agent gets if it asks again, and nobody has given the issue
			answer string // the number of the pull request, or the code
		}{
			"nothing":  {func(*content) {}, "by the agent fixer", 200, "100"},
			"its text": {func(c *content) { c.pulls[0].text = "Later.\n\n" + c.pulls[0].text }, "by the agent fixer", 200, "100"},
			"its first sentence": {func(c *content) {
				c.pulls[0].text = strings.Replace(c.pulls[0].text, "for #7.", "for #7 and #8.", 1)
			}, "by the agent fixer", 200, "100"},
			"its first sentence, into that of another agent": {func(c *content) {
				c.pulls[0].text = "The agent `scout` proposes `agents/scout/one` for #7. It began"
			}, "by the agent fixer", 200, "100"},
			"its target":           {func(c *content) { c.pulls[0].into = "release" }, "by the agent fixer", 200, "100"},
			"its text and target":  {func(c *content) { c.pulls[0].text, c.pulls[0].into = "Mine", "release" }, "by the agent fixer", 200, "100"},
			"closed":               {func(c *content) { c.pulls[0].state = "closed" }, "", 409, "decided"},
			"its text, and closed": {func(c *content) { c.pulls[0].text, c.pulls[0].state = "Mine", "closed" }, "", 201, "101"},
			"gone, and its branch": {func(c *content) { c.pulls[0].state = "closed"; delete(c.refs, "refs/heads/agents/fixer/one") }, "", 409, "moved"},
			"somebody else's":      {func(c *content) { c.pulls[0].by = bob }, "", 200, "100"}, // the agent takes it over
			"deleted":              {func(c *content) { c.pulls = nil }, "", 201, "100"},
		} {
			w, one := begin(t, true)
			w.change(func(c *content) { c.refs["refs/heads/release"] = name("m2"); tc.change(c) })
			w.commits("main", "m3", "m2", "")
			w.give(t, "scout")
			text := page(w)
			if strings.Contains(text, unknown) || strings.Contains(text, atWork) || strings.Contains(text, "by the agent fixer") != (tc.page != "") || w.count(t, "task_agents WHERE offered IS NOT NULL") != 0 {
				t.Errorf("%s, given again: %s", what, text)
			}
			base := field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, "scout"), "", 200, apitest.Task, withKey(w.leases["scout"])), "base")
			if begins := map[bool]string{true: "m3", false: "m2"}[tc.page == ""]; base != name(begins) {
				t.Errorf("%s: the other one begins at %s", what, base)
			}
			w, one = begin(t, true)
			w.change(func(c *content) { c.refs["refs/heads/release"] = name("m2"); tc.change(c) })
			got := w.propose(t, "fixer", one, tc.status)
			if number, code := field(t, got, "pull_request"), field(t, got, "error.code"); number != tc.answer && code != tc.answer {
				t.Errorf("%s, asked again: %s", what, got)
			}
		}
	})
	t.Run("the agent's owner has opened another one", func(t *testing.T) {
		const asks = "GET " + pulls + "/20"
		var given chan struct{}
		refuses := func(call string) bool { return call == asks }
		for what, tc := range map[string]struct {
			change func(p *pull)
			refuse func(call string) bool
			newest int // before the agent's call
			sure   bool
			known  int // as another agent's proposal, in this repository
		}{
			"from another branch":                                 {func(*pull) {}, nil, 0, true, 0},
			"and the forge can't say from where":                  {func(*pull) {}, refuses, 0, false, 0},
			"and the forge counts its lines for too long":         {func(*pull) {}, func(call string) bool { return call == asks && <-given != struct{}{} }, 0, false, 0},
			"from this branch, in another repository":             {func(p *pull) { p.from, p.source = "agents/fixer/one", 77 }, nil, 0, true, 0},
			"closed, so the forge needn't say from where":         {func(p *pull) { p.state = "closed" }, refuses, 0, true, 0},
			"and it only says that it is from another agent":      {func(p *pull) { p.text = "The agent `scout` proposes `agents/scout/one` for #7. It began" }, refuses, 0, false, 0},
			"from another agent, so the forge needn't say either": {func(*pull) {}, refuses, 0, true, 1},
			"earlier, so the forge needn't say either":            {func(*pull) {}, refuses, 20, true, 0},
			"from another agent, but in another repository":       {func(*pull) {}, refuses, 0, false, 2},
		} {
			w, _ := begin(t, false)
			given = make(chan struct{})
			w.change(func(c *content) {
				c.pulls = []pull{{number: 20, state: "open", text: "Mine", from: "x", source: 1, by: alice, updated: time.Now()}}
				tc.change(&c.pulls[0])
			})
			w.exec(t, fmt.Sprintf("UPDATE task_agents SET newest = %d", tc.newest))
			if tc.known == 2 {
				w.exec(t, "INSERT INTO tasks (repository_id, issue, text_hash, target, base, given_by, expires_at) SELECT 2, issue, text_hash, target, base, given_by, expires_at FROM tasks")
			}
			if tc.known > 0 {
				w.exec(t, `INSERT INTO task_agents (task_id, repository_id, agent_id, branch, commit, pull, proposed_at)
					SELECT id, repository_id, $1, 'agents/scout/one', $2, 20, now() FROM tasks WHERE repository_id = $3`, w.ids["scout"], name("m2"), tc.known)
			}
			w.forge.set(func() { w.forge.refuse = tc.refuse })
			began := time.Now()
			w.give(t, "scout")
			if close(given); strings.Contains(page(w), unknown) == tc.sure || strings.Contains(page(w), "by the agent fixer") || time.Since(began) > 6*time.Second {
				t.Errorf("%s, after %s: %s", what, time.Since(began), page(w))
			}
		}
	})
	t.Run("the agent asks for something invalid", func(t *testing.T) {
		w, one := begin(t, true)
		if w.propose(t, "fixer", strings.Replace(one, "One", "See #1", 1), 400); !strings.Contains(page(w), unknown) {
			t.Errorf("= %s", page(w))
		}
	})
	// Scout works on another issue. Somebody writes the first sentence of its pull request into one of fixer's.
	t.Run("another one has its sentence", func(t *testing.T) {
		const page8 = "/repositories/1/tasks/8"
		both := func(t *testing.T) (w *taskWork, two string) {
			w = newWork(t)
			w.give(t, "fixer")
			form := url.Values{"seen": {hidden(w.want(t, w.alice, page8, 200), page8+"/give", "seen")}, "agent": {w.ids["scout"]}}
			if status, answer := w.post(t, w.alice, page8+"/give", form); status != 303 {
				t.Fatalf("giving = %d %s", status, problemOf(answer))
			}
			return w, offer("agents/scout/two", w.commits("agents/scout/two", "b1", "m2", "few"), "Two", "")
		}
		scouts := func(w *taskWork, two string, status int) string {
			return field(t, w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+w.taskOf(t, "scout", 8)+"/proposals", two, status, cmp.Or(map[int]string{503: apitest.Error}[status], apitest.Proposal), withKey(w.leases["scout"])), "pull_request")
		}
		fixers := func(w *taskWork, status int) {
			w.propose(t, "fixer", offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", ""), status)
		}
		swap := func(w *taskWork, at int) {
			w.change(func(c *content) { c.pulls[at].text = "The agent `scout` proposes `agents/scout/two` for #8. It began" })
		}
		pages := func(w *taskWork, seven, eight string) {
			t.Helper()
			if one, two := page(w), plainText(w.want(t, w.alice, page8, 200)); !strings.Contains(one, seven) || !strings.Contains(two, eight) {
				t.Errorf("want %q and %q: %s\n%s", seven, eight, one, two)
			}
		}

		// Scout's own is older, and the answer about it got lost.
		w, two := both(t)
		w.change(func(c *content) { c.lost = true })
		scouts(w, two, 503)
		w.change(func(c *content) { c.lost = false })
		fixers(w, 201)
		over(w)
		swap(w, 1)
		if got := scouts(w, two, 200); got != "100" {
			t.Errorf("scout's is #%s", got)
		}
		pages(w, "#101", "#100")

		// A person has opened the one from scout's branch.
		w, two = both(t)
		w.change(func(c *content) {
			c.pulls = []pull{{number: 90, state: "open", title: "Mine", text: "Mine", from: "agents/scout/two", source: 1, by: alice, updated: time.Now()}}
		})
		fixers(w, 201)
		swap(w, 1)
		if got := scouts(w, two, 200); got != "90" || w.pull(1).title != "One" {
			t.Errorf("scout's is #%s, and fixer's is %+v", got, w.pull(1))
		}
		pages(w, "#100", "#90")

		// Giteon doesn't know fixer's. It can't see that it isn't scout's, but nobody can merge it.
		w, two = both(t)
		w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
		scouts(w, two, 503)
		w.forge.set(func() { w.forge.refuse = nil })
		w.change(func(c *content) { c.lost = true })
		fixers(w, 503)
		w.change(func(c *content) { c.lost = false })
		over(w)
		swap(w, 0)
		form := url.Values{"seen": {hidden(w.want(t, w.alice, page8, 200), page8+"/give", "seen")}, "agent": {w.ids["scout"], w.ids["fixer"]}}
		if status, answer := w.post(t, w.alice, page8+"/give", form); status != 303 {
			t.Fatalf("giving again = %d %s", status, problemOf(answer))
		}
		if pages(w, unknown, "scout has pushed something newer"); strings.Contains(w.want(t, w.alice, page8, 200), page8+"/merge") {
			t.Error("somebody can merge what scout hasn't proposed")
		}
	})
	t.Run("the forge refuses the next one", func(t *testing.T) {
		for _, sure := range []bool{false, true} {
			w, one := begin(t, false)
			w.change(func(c *content) {
				c.pulls = []pull{{number: 20, state: "open", text: "Mine", from: "x", source: 1, by: alice, updated: time.Now()}}
			})
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool { return !sure && call == "GET "+pulls+"/20" }
				w.forge.forbid = func(call string) bool { return call == "POST "+pulls }
			})
			if w.propose(t, "fixer", one, 403); strings.Contains(page(w), unknown) == sure {
				t.Errorf("sure that there was none before: %v, and the page says %s", sure, page(w))
			}
		}
	})
	t.Run("the forge refuses the next one, and nobody was sure before", func(t *testing.T) {
		w, one := begin(t, true)
		w.change(func(c *content) {
			c.refs["refs/heads/release"] = name("m2")
			c.pulls[0].text, c.pulls[0].into = "Mine", "release"
		})
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool { return call == "GET "+pulls+"/100" }
			w.forge.forbid = func(call string) bool { return call == "POST "+pulls }
		})
		w.propose(t, "fixer", one, 403)
		w.forge.set(func() { w.forge.refuse, w.forge.forbid = nil, nil })
		if w.give(t, "scout"); !strings.Contains(page(w), "by the agent fixer") {
			t.Errorf("= %s", page(w))
		}
	})
	t.Run("another agent asks", func(t *testing.T) {
		w, _ := begin(t, true)
		w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == list } })
		w.give(t, "scout")
		w.forge.set(func() { w.forge.refuse = nil })
		w.propose(t, "scout", offer("agents/scout/one", w.commits("agents/scout/one", "b1", "m2", "few"), "Two", ""), 201)
		if text := page(w); !strings.Contains(text, unknown) || !strings.Contains(text, "A Two by the agent scout") {
			t.Errorf("= %s", text)
		}
	})
	t.Run("the agent had one before, which somebody has closed", func(t *testing.T) {
		w := newWork(t)
		w.change(func(c *content) {
			c.pulls = []pull{{number: 20, state: "closed", text: "The agent `fixer` proposes `agents/fixer/one` for #7.", from: "agents/fixer/one", source: 1, by: alice, updated: time.Now()}}
		})
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
		w.propose(t, "fixer", one, 503)
		over(w)
		w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == list } })
		w.propose(t, "fixer", one, 503)
		w.forge.set(func() { w.forge.refuse = nil })
		w.propose(t, "fixer", one, 201)
	})
	t.Run("the forge doesn't say which one is the last", func(t *testing.T) {
		w := newWork(t)
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == list } })
		if w.propose(t, "fixer", one, 503); w.pull(0).number != 0 || strings.Contains(page(w), atWork) || strings.Contains(page(w), unknown) {
			t.Errorf("it has asked for one all the same: %+v, %s", w.pull(0), page(w))
		}
	})
	t.Run("another one is open before the agent asks", func(t *testing.T) {
		w := newWork(t)
		w.change(func(c *content) {
			c.pulls = []pull{{number: 30, state: "open", text: "Mine", from: "x", source: 1, by: alice, updated: time.Now()}}
		})
		w.give(t, "fixer")
		w.change(func(c *content) { c.lost = true })
		w.propose(t, "fixer", offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", ""), 503)
		over(w)
		if w.count(t, "task_agents WHERE newest = 30") != 1 {
			t.Error("Giteon hasn't written down which one was the last")
		}
		if w.give(t, "scout"); !strings.Contains(page(w), "A One by the agent fixer") {
			t.Errorf("= %s", page(w))
		}
	})
	t.Run("somebody has changed its text", func(t *testing.T) {
		for _, text := range []string{"", "Mine, for #7", "Mine\r\n\r\nCloses #7\r\n", "```text\nCloses #7\n```\n"} {
			w, _ := begin(t, true)
			w.change(func(c *content) { c.pulls[0].text = cmp.Or(text, c.pulls[0].text) })
			w.give(t, "scout")
			ours := text == ""
			if text := page(w); (w.seen(t, "fixer") != "") != ours || strings.Contains(text, "The forge closes the issue then.") != ours || strings.Contains(text, "Its text isn't as Giteon writes it") == ours {
				t.Errorf("as Giteon has written it: %v, and the page says %s", ours, text)
			}
		}
	})
	t.Run("the list changes while Giteon reads it", func(t *testing.T) {
		for what, tc := range map[string]struct {
			change func(c *content)
			finds  bool
		}{
			"nothing happens":     {func(*content) {}, true},
			"somebody closes one": {func(c *content) { c.pulls[5].state = "closed" }, true},
			"somebody opens one": {func(c *content) {
				c.pulls = append(c.pulls, pull{number: 9000, state: "open", from: "x", source: 1, by: bob, updated: time.Now()})
			}, true},
			"somebody deletes one": {func(c *content) { c.pulls = slices.Delete(c.pulls, 5, 6) }, false},
		} {
			w, _ := begin(t, true)
			w.change(func(c *content) {
				for i := range int64(50) {
					c.pulls = append(c.pulls, pull{number: 8000 + i, state: "open", from: fmt.Sprint(i), source: 1, by: bob, updated: time.Now()})
				}
			})
			asked := 0
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if call == list {
						if asked++; asked == 3 { // the page has asked first
							w.change(tc.change)
						}
					}
					return false
				}
			})
			for _, finds := range []bool{tc.finds, true} {
				w.give(t, "scout")
				if text := page(w); strings.Contains(text, "A One by the agent fixer") != finds || strings.Contains(text, unknown) == finds {
					t.Errorf("%s, asked %d times: %s", what, asked, text)
				}
			}
		}
	})
	t.Run("the agent pushes something that it can't propose", func(t *testing.T) {
		w, one := begin(t, true)
		never := w.commits("agents/fixer/one", "a9", "m1", "evil") // begins before the task
		w.change(func(c *content) { c.pulls[0].mergeBase = ""; c.follow(&c.pulls[0]) })
		if got := field(t, w.propose(t, "fixer", offer("agents/fixer/one", never, "One", ""), 409), "error.code"); got != "other_base" {
			t.Errorf("control: %s", got)
		}
		var offered struct{ Commit string }
		if err := json.Unmarshal([]byte(one), &offered); err != nil {
			t.Fatal(err)
		}
		w.give(t, "fixer")
		if text := page(w); !strings.Contains(text, "by the agent fixer, at "+offered.Commit[:10]) || !strings.Contains(text, "fixer has pushed something newer") || w.seen(t, "fixer") != "" {
			t.Errorf("the page: %s", text)
		}
	})
	t.Run("somebody else finds it while Giteon looks for it", func(t *testing.T) {
		w, _ := begin(t, true)
		var asked atomic.Int32
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if call == list && asked.Add(1) == 2 { // the page has asked first
					w.exec(t, "UPDATE task_agents SET commit = offered, pull = 100, proposed_at = now(), offered = NULL, newest = NULL")
				}
				return false
			}
		})
		if w.give(t, "scout"); !strings.Contains(page(w), "A One by the agent fixer") {
			t.Errorf("= %s", page(w))
		}
	})
	t.Run("there is one that Giteon has forgotten, and the forge can't count its lines", func(t *testing.T) {
		w := newWork(t)
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		w.change(func(c *content) {
			c.pulls = []pull{{number: 20, state: "closed", from: "agents/fixer/one", source: 1, by: alice, updated: time.Now()},
				{number: 21, state: "open", text: "The agent `fixer` proposes `agents/fixer/one` for #7.", from: "agents/fixer/one", source: 1, by: alice, updated: time.Now()},
				{number: 22, state: "open", text: "The agent `fixer` proposes `agents/fixer/one` for #7.", from: "x", source: 1, by: bob, updated: time.Now()}}
		})
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool { return strings.HasPrefix(call, "GET "+pulls+"/") }
		})
		if got := w.propose(t, "fixer", one, 200); field(t, got, "pull_request") != "21" {
			t.Errorf("= %s", got)
		}
	})
	t.Run("another call begins while Giteon looks for it", func(t *testing.T) {
		w, _ := begin(t, false)
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if call == "GET /api/v1/repos/owner/repo-1/issues" {
					w.exec(t, "UPDATE task_agents SET busy_until = now() + interval '9 minutes'")
				}
				return false
			}
		})
		if w.give(t, "scout"); w.count(t, "task_agents WHERE off AND offered IS NOT NULL AND busy_until > now() + interval '8 minutes'") != 1 {
			t.Error("the other call has lost its place")
		}
	})
	t.Run("there is none, and giving it fails after that", func(t *testing.T) {
		w, _ := begin(t, false)
		w.change(func(c *content) { c.blind = alice })
		w.give(t, "scout")
		form := url.Values{"seen": {hidden(w.want(t, w.alice, page7, 200), page7+"/give", "seen")}, "agent": {w.ids["scout"]}}
		w.change(func(c *content) { c.blind = 0 })
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/branches/main" }
		})
		if status, _ := w.post(t, w.alice, page7+"/give", form); status < 500 || w.count(t, "task_agents WHERE off AND offered IS NULL") != 1 {
			t.Errorf("= %d, and the agent is back", status)
		}
		w.forge.set(func() { w.forge.refuse = nil })
		if w.give(t, "scout"); w.count(t, "task_agents") != 1 {
			t.Error("control: it is still there")
		}
	})
	t.Run("somebody gives it to others", func(t *testing.T) {
		w, _ := begin(t, true)
		w.change(func(c *content) { c.blind = alice })
		w.commits("main", "m3", "m2", "")
		w.give(t, "scout")
		if got := field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, "scout"), "", 200, apitest.Task, withKey(w.leases["scout"])), "base"); got != name("m2") {
			t.Errorf("the other begins at %s", got)
		}
		if text := page(w); strings.Contains(text, unknown) {
			t.Errorf("somebody who may not see pull requests hears: %s", text)
		}
		w.change(func(c *content) { c.blind = 0 })
		if text := page(w); !strings.Contains(text, unknown) || strings.Contains(text, "fixer hasn't read it") {
			t.Errorf("given by somebody who may not see pull requests: %s", text)
		}
		w.give(t, "scout")
		if text := page(w); strings.Contains(text, unknown) || !strings.Contains(text, "A One by the agent fixer") || w.seen(t, "fixer") == "" {
			t.Errorf("given by somebody who may: %s", text)
		}
	})
	t.Run("there is none", func(t *testing.T) {
		w, _ := begin(t, false)
		w.change(func(c *content) { // somebody else writes the same
			c.pulls = []pull{{number: 20, state: "open", text: "The agent `fixer` proposes `agents/fixer/one` for #7.", from: "x", source: 77, updated: time.Now()}}
		})
		w.give(t, "scout")
		if text := page(w); strings.Contains(text, unknown) || strings.Contains(text, "proposal") || w.count(t, "task_agents") != 1 {
			t.Errorf("= %s", text)
		}
	})
	t.Run("there are many older ones", func(t *testing.T) {
		w, _ := begin(t, false)
		w.change(func(c *content) {
			for i := range int64(600) {
				c.pulls = append(c.pulls, pull{number: 1000 + i, state: "closed", from: fmt.Sprint(i), source: 1, by: alice, updated: time.Now()})
			}
		})
		w.exec(t, "UPDATE task_agents SET newest = 1599")
		if w.give(t, "scout"); strings.Contains(page(w), unknown) {
			t.Errorf("= %s", page(w))
		}
	})
	t.Run("there are too many", func(t *testing.T) {
		w, _ := begin(t, true)
		w.change(func(c *content) {
			c.pulls[0].into = "release" // the forge's address for the two branches doesn't help
			for i := range int64(500) {
				c.pulls = append(c.pulls, pull{number: 8000 + i, state: "open", from: fmt.Sprint(i), source: 1, by: alice, updated: time.Now()})
			}
		})
		if w.give(t, "scout"); !strings.Contains(page(w), unknown) {
			t.Errorf("= %s", page(w))
		}
		w.change(func(c *content) {
			c.pulls = append(c.pulls[1:2], c.pulls[0])
			c.pulls[0].long, c.pulls[1].by = true, 9
		})
		if w.give(t, "scout"); !strings.Contains(page(w), unknown) {
			t.Errorf("the forge says too much about one: %s", page(w))
		}
		w.change(func(c *content) { c.pulls[0].long, c.pulls[1].by = false, alice })
		if w.give(t, "scout"); strings.Contains(page(w), unknown) || !strings.Contains(page(w), "1 proposal") {
			t.Errorf("control: %s", page(w))
		}
	})
}

// An agent that calls all the time keeps nobody at an old commit. Only a call that has asked the forge already does.
func TestGivingAfterTheAgentHasLooked(t *testing.T) {
	for what, tc := range map[string]struct {
		during string // the call to the forge while which somebody gives the issue
		to     string // and to whom
		status int
		code   string
		base   string
	}{
		"before it asks the forge, to another one":   {"GET /api/v1/repos/owner/repo-1/branches/agents/fixer/one", "scout", 404, "not_found", "m3"},
		"before it asks the forge, to it again":      {"GET /api/v1/repos/owner/repo-1/branches/agents/fixer/one", "fixer", 409, "other_base", "m3"},
		"when it has asked":                          {"POST /api/v1/repos/owner/repo-1/pulls", "scout", 201, "<nil>", "m2"},
		"before it asks the forge, somebody ends it": {"GET /api/v1/repos/owner/repo-1/branches/agents/fixer/one", "", 409, "ended", ""},
	} {
		w := newWork(t)
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if call == tc.during {
					tc.during = ""
					if w.commits("main", "m3", "m2", ""); tc.to != "" {
						w.give(t, tc.to)
					} else if status, where := w.post(t, w.alice, page7+"/end", url.Values{}); status != 303 {
						t.Errorf("ending = %d %s", status, problemOf(where))
					}
				}
				return false
			}
		})
		id := w.task(t, "fixer")
		res, got := w.request(t, w.browser(t), "POST", "/api/v1/tasks/"+id+"/proposals", withKey(w.leases["fixer"]), withBody(one))
		if res.StatusCode != tc.status || field(t, got, "error.code") != tc.code || (w.pull(0).number == 0) != (tc.status != 201) || tc.during != "" {
			t.Errorf("%s = %d %s, %+v", what, res.StatusCode, got, w.pull(0))
		}
		if tc.to == "" {
			continue
		} else if base := field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, tc.to), "", 200, apitest.Task, withKey(w.leases[tc.to])), "base"); base != name(tc.base) {
			t.Errorf("%s: %s begins at %s", what, tc.to, base)
		}
	}
}

// Somebody gives the issue in the same moment in which a call is about to ask the forge. The call waits, and sees what they did.
func TestGivingInTheSameMoment(t *testing.T) {
	for what, want := range map[string]string{"nothing": "201 <nil>", "base = '" + name("m3") + "'": "409 other_base", "expires_at = clock_timestamp()": "409 ended"} {
		w := newWork(t)
		w.give(t, "fixer")
		one := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "One", "")
		giving, err := w.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := giving.Exec(t.Context(), "UPDATE tasks SET given_at = now()"); err != nil {
			t.Fatal(err)
		}
		id, answer := w.task(t, "fixer"), make(chan string)
		go func() {
			res, got := w.request(t, w.browser(t), "POST", "/api/v1/tasks/"+id+"/proposals", withKey(w.leases["fixer"]), withBody(one))
			answer <- fmt.Sprint(res.StatusCode, " ", field(t, got, "error.code"))
		}()
		waits := false
		for range 500 {
			if err := w.pool.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database())").Scan(&waits); err != nil {
				t.Fatal(err)
			} else if waits {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if what != "nothing" {
			if _, err := giving.Exec(t.Context(), "UPDATE tasks SET "+what); err != nil {
				t.Fatal(err)
			}
		}
		if err := giving.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := <-answer; got != want || !waits || (w.pull(0).number == 0) != (what != "nothing") {
			t.Errorf("%s has changed, the call waited: %v. It got %s, %+v", what, waits, got, w.pull(0))
		}
	}
}

// withBody sends this as JSON.
func withBody(body string) func(*http.Request) {
	return func(r *http.Request) {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/json")
	}
}

// The forge has one pull request for a branch. If it were for two tasks, one would show what belongs to the other.
func TestOneBranchForEachTask(t *testing.T) {
	const page8 = "/repositories/1/tasks/8"
	w := newWork(t)
	w.give(t, "fixer")
	form := url.Values{"seen": {hidden(w.want(t, w.alice, page8, 200), page8+"/give", "seen")}, "agent": {w.ids["fixer"]}}
	if status, answer := w.post(t, w.alice, page8+"/give", form); status != 303 {
		t.Fatalf("giving = %d %s", status, problemOf(answer))
	}
	one, two := offer("agents/fixer/one", w.commits("agents/fixer/one", "a1", "m2", "many"), "Count them", ""),
		offer("agents/fixer/two", w.commits("agents/fixer/two", "a2", "m2", "few"), "Something else", "")
	propose := func(issue int, body string, status int) string {
		t.Helper()
		return w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+w.taskOf(t, "fixer", issue)+"/proposals", body, status, "", withKey(w.leases["fixer"]))
	}
	propose(7, one, 201)
	if got := propose(8, one, 409); field(t, got, "error.code") != "other_task" || w.pull(1).number != 0 || w.pull(0).title != "Count them" {
		t.Errorf("the same branch: %s, %+v", got, w.pull(0))
	}
	if got := propose(8, two, 201); field(t, got, "pull_request") != "101" {
		t.Errorf("control, another branch: %s", got)
	}
	// In another repository, a branch can have the same name.
	if _, err := w.pool.Exec(t.Context(), `WITH t AS (INSERT INTO tasks (repository_id, issue, text_hash, target, base, given_by, expires_at)
		VALUES (2, 1, '', 'main', '', 1, now()) RETURNING id) INSERT INTO task_agents (task_id, repository_id, agent_id, branch) SELECT id, 2, $1, 'agents/fixer/one' FROM t`, w.ids["fixer"]); err != nil {
		t.Errorf("control, another repository: %v", err)
	}
}

// Other calls and other people can change something while an agent proposes.
func TestProposingMeanwhile(t *testing.T) {
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	for name_, tc := range map[string]struct {
		at     string // before the answer to this …
		change string // … the database changes like this
		status int
		code   string
		after  string // what is true then
	}{
		"nothing (control)":             {"", "", 201, "", "commit IS NOT NULL AND busy_until IS NULL"},
		"another call was quicker":      {"GET /api/v1/repos/owner/repo-1/issues/7", "branch = 'agents/fixer/count', commit = $1, pull = 20, proposed_at = now()", 409, "decided", "pull = 20 AND busy_until IS NULL"},
		"somebody gives it to it again": {"POST " + pulls, "branch = NULL, offered = NULL, newest = NULL, commit = $1 || NULL", 404, "not_found", "commit IS NULL AND branch IS NULL"},
		"its time is over before it asks the forge": {"GET /api/v1/repos/owner/repo-1/branches/agents/fixer/count",
			"busy_until = now() + interval '9 minutes', read_at = coalesce(read_at, now() + length($1::text) * interval '0')", 404, "not_found", "busy_until > now() + interval '8 minutes' AND branch IS NULL"},
		"its time is over, and another call has begun": {"POST " + pulls, "busy_until = now() + interval '9 minutes', read_at = coalesce(read_at, now() + length($1::text) * interval '0')", 201, "", "busy_until > now() + interval '8 minutes'"},
	} {
		t.Run(name_, func(t *testing.T) {
			w := newWork(t)
			w.give(t, "fixer")
			good := w.commits("agents/fixer/count", "a1", "m2", "many")
			w.change(func(c *content) {
				c.pulls = []pull{{number: 20, state: "closed", from: "agents/fixer/old", into: "main", source: 1, updated: time.Now()}}
			})
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if call == tc.at {
						if _, err := w.pool.Exec(t.Context(), "UPDATE task_agents SET "+tc.change, good); err != nil {
							t.Error(err)
						}
					}
					return false
				}
			})
			got := w.propose(t, "fixer", offer("agents/fixer/count", good, "Count them", ""), tc.status)
			if tc.code != "" && field(t, got, "error.code") != tc.code {
				t.Errorf("= %s", got)
			}
			var fine bool
			if err := w.pool.QueryRow(t.Context(), "SELECT "+tc.after+" FROM task_agents").Scan(&fine); err != nil || !fine {
				t.Errorf("afterwards: %v, %v", fine, err)
			}
		})
	}
}

// All agents of a task begin at the same commit. It can only change as long as nobody has proposed anything.
func TestTheBeginningStays(t *testing.T) {
	w := newWork(t)
	base := func(agent string) string {
		return field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, agent), "", 200, apitest.Task, withKey(w.leases[agent])), "base")
	}
	w.give(t, "fixer")
	w.commits("main", "m3", "m2", "")
	if got := base("fixer"); got != name("m2") {
		t.Errorf("at first: %s", got)
	}
	has := func() bool {
		return !strings.Contains(plainText(w.want(t, w.alice, page7, 200)), "fixer hasn't read it yet")
	}
	if !has() {
		t.Error("control: it has read the task, and the page doesn't say so")
	}
	if w.give(t, "fixer"); has() {
		t.Error("given again, it still counts as read")
	}
	if got := base("fixer"); got != name("m3") {
		t.Errorf("control: given again without a proposal, it is %s", got)
	}
	good := w.commits("agents/fixer/count", "a1", "m3", "many")
	w.propose(t, "fixer", offer("agents/fixer/count", good, "Count them", "one\r\ntwo"), 201)
	if text := w.pull(0).text; !strings.Contains(text, "\none\ntwo\n") {
		t.Errorf("the text: %q", text)
	}
	w.commits("main", "m4", "a1", "") // it has the proposal's commit, and the pull request is still open
	w.give(t, "fixer", "scout")
	if one, two := base("fixer"), base("scout"); one != name("m3") || two != name("m3") {
		t.Errorf("with a proposal: %s and %s", one, two)
	}
	w.propose(t, "fixer", offer("agents/fixer/count", good, "Count them", "one\r\ntwo"), 200) // again, although nothing is new
	if _, err := w.pool.Exec(t.Context(), "UPDATE tasks SET base = $1", name("gone")); err != nil {
		t.Fatal(err)
	}
	if got := w.propose(t, "scout", offer("agents/scout/x", w.commits("agents/scout/x", "b1", "m3", "few"), "Count them", ""), 409); field(t, got, "error.code") != "other_base" {
		t.Errorf("the forge doesn't have the beginning any more: %s", got)
	}
}

// Text can hide something from people that an agent reads, and a change can hide something from whoever merges it.
func TestNothingIsHidden(t *testing.T) {
	w := newWork(t)
	w.change(func(c *content) { c.issues[0].text = "Count.\u200bHidden\U000e0041" })
	if body := signs(w.want(t, w.alice, page7, 200)); !strings.Contains(body, "Count.‹U+200B›Hidden‹U+E0041›") || !strings.Contains(body, "There are characters in it that nobody would see") {
		t.Errorf("the issue: %s", body)
	}
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "if a \u202e} \u2066then"), "Count them", ""), 201)
	if body := signs(w.want(t, w.alice, page7, 200)); !strings.Contains(body, "<ins>+if a ‹U+202E›} ‹U+2066›then\n</ins>") {
		t.Errorf("the change: %s", body)
	}
	w.change(func(c *content) {
		c.pulls[0].title, c.issues[0].title = "Count\u202e", "Waves\u202e"
		c.diffs[name("a1")] = "diff --git \"a/wa\\tves\\342\\200\\256.go\" \"b/new\\342\\200\\256.go\"\nsimilarity index 90%\nrename from \"wa\\tves\\342\\200\\256.go\"\nrename to \"new\\342\\200\\256.go\"\n" +
			"@@ -1 +1 @@ package\u202e waves\n-a\n+b\u00a0c\r\n"
	})
	body, list := signs(w.want(t, w.alice, page7, 200)), signs(w.want(t, w.alice, "/repositories/1", 200))
	for _, part := range []string{"Count‹U+202E›</a>", "<h1>Waves‹U+202E›</h1>", "<code>wa‹U+0009›ves‹U+202E›.go</code>", "<code>new‹U+202E›.go</code>", "package‹U+202E› waves", "<ins>+b‹U+00A0›c␍\n</ins>"} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %q: %s", part, body)
		}
	}
	if !strings.Contains(list, "Waves‹U+202E›") {
		t.Errorf("the list: %s", list)
	}

	// Nor can the name of a branch say that somebody merges into another one.
	const odd = "main\u202enot"
	w = newWork(t)
	w.forge.set(func() { w.forge.main[1] = odd })
	w.change(func(c *content) { c.refs["refs/heads/"+odd] = name("m2") })
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	body = w.want(t, w.alice, page7, 200)
	if strings.Contains(body, odd) {
		t.Errorf("the page has the name as it is: %s", body)
	}
	for _, part := range []string{"Fits onto main‹U+202E›not", "into main‹U+202E›not, in your name", "Merge A into main‹U+202E›not", "the last commit on main‹U+202E›not", "on main‹U+202E›not "} {
		if !strings.Contains(plainText(body), part) {
			t.Errorf("the page lacks %q: %s", part, plainText(body))
		}
	}
	w.commits(odd, "m3", "m2", "")
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Fits onto main‹U+202E›not, which has changed since") {
		t.Errorf("if the branch goes on: %s", text)
	}
	w.change(func(c *content) { c.pulls[0].conflicts = true })
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Doesn't fit onto main‹U+202E›not, or") {
		t.Errorf("if it doesn't fit: %s", text)
	}
	w.change(func(c *content) { // a merge in a repository that rebases
		c.style, c.commits[name("s1")] = "rebase", commit{parents: []string{name("m1")}, at: time.Now()}
		c.commits[name("a1")] = commit{parents: []string{name("m2"), name("s1")}, at: time.Now()}
	})
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "onto the last commit on main‹U+202E›not as one commit") {
		t.Errorf("why nobody can merge it: %s", text)
	}
}

// Proposals that begin at different commits can't stand side by side, and files that go together don't collide.
func TestComparing(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	w.propose(t, "scout", offer("agents/scout/x", w.commits("agents/scout/x", "b1", "m2", "many"), "The same", ""), 201)
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "They do the same") || strings.Contains(text, "collide") {
		t.Errorf("the same twice: %s", text)
	}
	w.change(func(c *content) {
		c.diffs[name("b1")] = strings.ReplaceAll(fmt.Sprintf(change, "many"), "waves.go", "foam.go")
	})
	if text := plainText(w.want(t, w.alice, page7, 200)); strings.Contains(text, "They do the same") || strings.Contains(text, "collide") || !strings.Contains(text, "foam.go") {
		t.Errorf("two files: %s", text)
	}
	other := fmt.Sprintf(change, "few")
	for _, file := range []string{"a.go", "b.go", "c.go"} {
		other += strings.ReplaceAll(fmt.Sprintf(change, "many"), "waves.go", file)
	}
	w.change(func(c *content) { c.diffs[name("b1")] = other })
	open := regexp.MustCompile(`(?s)<details open>.*?</details>`).FindAllString(w.want(t, w.alice, page7, 200), -1)
	if len(open) != 1 || !strings.Contains(open[0], "They collide here") || !strings.Contains(open[0], "waves.go") {
		t.Errorf("four files, and one collides: %q", open)
	}
	w.change(func(c *content) {
		c.diffs[name("b1")] = strings.ReplaceAll(fmt.Sprintf(change, "many"), "waves.go", "foam.go")
	})
	w.commits("main", "m3", "m2", "")
	w.change(func(c *content) {
		one := c.commits[name("b1")]
		one.parents = append(one.parents, name("m3"))
		c.commits[name("b1")] = one
	})
	text := plainText(w.want(t, w.alice, page7, 200))
	first, second := strings.Index(text, "What A changes"), strings.Index(text, "What B changes This begins at another commit, so nothing is compared with the others")
	if first < 0 || second < first || strings.Index(text, "waves.go") < first || strings.Index(text, "waves.go") > second || strings.Index(text, "foam.go") < second {
		t.Errorf("two beginnings: %s", text)
	}
	if w.seen(t, "scout") == "" {
		t.Error("two beginnings: all of B is on the page, and nobody can merge it")
	}
}

// Five agents can work on a task. Those that have proposed something stay when somebody chooses others.
func TestFiveAgents(t *testing.T) {
	w := newWork(t)
	names := []string{"fixer", "scout"}
	for i := range 4 {
		one := fmt.Sprint("more-", i)
		w.ids[one], w.keys[one] = w.newAgent(t, w.alice, one)
		w.call(t, w.alice, "PUT", "/api/v1/repos/1/agents/"+w.ids[one], in(time.Hour), 200, apitest.Access)
		w.leases[one], _ = w.lease(t, w.keys[one], 1)
		names = append(names, one)
	}
	give := func(agents ...string) string {
		form := url.Values{"seen": {hidden(w.want(t, w.alice, page7, 200), page7+"/give", "seen")}}
		for _, one := range agents {
			form.Add("agent", w.ids[one])
		}
		status, answer := w.post(t, w.alice, page7+"/give", form)
		if status == 303 {
			return ""
		}
		return problemOf(answer)
	}
	if why := give(names...); !strings.HasPrefix(why, "Choose one to five") || w.count(t, "tasks") != 0 {
		t.Errorf("six: %q", why)
	}
	if why := give(names[:5]...); why != "" || w.count(t, "task_agents") != 5 {
		t.Errorf("five: %q", why)
	}
	if why := give(names[5]); why != "" || w.count(t, "task_agents") != 1 {
		t.Errorf("another one instead of them: %q", why)
	}
	w.give(t, names[:5]...)
	w.exec(t, "UPDATE task_agents SET busy_until = now() + interval '1 minute', branch = 'agents/fixer/x', offered = 'a1', newest = 0 WHERE agent_id = $1", w.ids["fixer"])
	if why := give(names[1:]...); why != "" || w.count(t, "task_agents") != 6 {
		t.Errorf("five others, while the call of one goes on: %q", why)
	}
	w.exec(t, "UPDATE task_agents SET busy_until = NULL, offered = NULL, newest = NULL")
	w.give(t, names[:5]...)
	w.propose(t, "fixer", offer("agents/fixer/x", w.commits("agents/fixer/x", "a1", "m2", "many"), "Mine", ""), 201)
	if why := give(names[1:]...); !strings.HasPrefix(why, "Choose one to five") || w.count(t, "task_agents") != 5 {
		t.Errorf("five others: %q, now %d", why, w.count(t, "task_agents"))
	}
	if why := give(names[2:]...); why != "" || w.count(t, "task_agents") != 5 {
		t.Errorf("four others: %q, now %d", why, w.count(t, "task_agents"))
	}
}

// What the lines of a diff don't say has to be there in words.
func TestMoreThanLines(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	const one = "diff --git a/plain%d b/plain%d\nindex 1234567..89abcde 100644\n--- a/plain%d\n+++ b/plain%d\n@@ -1 +1 @@\n-a\n+b\n"
	var plain strings.Builder
	for i := range 4 {
		plain.WriteString(strings.ReplaceAll(one, "%d", strconv.Itoa(i)))
	}
	for _, c := range []struct{ diff, says string }{
		{"diff --git a/x b/x\nold mode 100644\nnew mode 100755\n", "lets it run as a program Its text stays the same."},
		{"diff --git a/x b/x\nold mode 100755\nnew mode 100644\n", "stops it from running as a program Its text stays the same."},
		{"diff --git a/x b/y\nold mode 100644\nnew mode 100755\nsimilarity index 100%\nrename from x\nrename to y\n", "calls it y and lets it run as a program Its text stays the same."},
		{"diff --git a/x b/x\nnew file mode 100755\nindex 0000000..e69de29\n", "makes this program It is empty."},
		{"diff --git a/x b/x\nnew file mode 120000\nindex 0000000..3594e94\n--- /dev/null\n+++ b/x\n@@ -0,0 +1 @@\n+/etc/passwd\n\\ No newline at end of file\n",
			"makes this link to another place Line 1 +/etc/passwd"},
		{"diff --git a/x b/x\nold mode 100644\nnew mode 100755\nindex 587be6b..b77b4eb\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-x\n+x\n\\ No newline at end of file\n",
			"lets it run as a program Line 1 −x +x (no newline at the end)"},
		{"diff --git a/x b/x\nindex f8dc9f2..e0e6347 120000\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n", "changes where this link leads Line 1 −a +b"},
		{"diff --git a/x b/x\nindex bdc955b..8835708 100644\nBinary files a/x and b/x differ\n", "Git doesn't show what is in it, as with a picture. Look at it in the forge."},
	} {
		w.change(func(now *content) { now.diffs[name("a1")] = plain.String() + c.diff })
		_, text := w.request(t, w.alice, "GET", page7)
		var open []string
		for _, one := range regexp.MustCompile(`(?s)<details open>.*?</details>`).FindAllString(text, -1) {
			open = append(open, plainText(one))
		}
		if len(open) != 1 || !strings.HasSuffix(open[0], c.says) {
			t.Errorf("open is %q, want one that ends with %q", open, c.says)
		}
	}
	// Control: nothing is open if there is nothing that somebody could miss.
	w.change(func(now *content) { now.diffs[name("a1")] = plain.String() })
	if _, text := w.request(t, w.alice, "GET", page7); strings.Contains(text, "<details open>") || !strings.Contains(text, "plain3") {
		t.Errorf("without anything special: %s", plainText(text))
	}
	// The end of a long diff is missing, and with it a part of the last file.
	w.change(func(now *content) {
		now.diffs[name("a1")] = plain.String() + "diff --git a/long b/long\nnew file mode 100644\n--- /dev/null\n+++ b/long\n@@ -0,0 +1,9999 @@\n" + strings.Repeat("+x\n", 9999)
	})
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "plain3") || strings.Contains(text, "+x") || strings.Count(text, "the beginning") != 1 || !strings.Contains(text, "Only the beginning of A is here") {
		t.Errorf("a long one: %.2000s", text)
	}
	// If the limit lies between two files, all of the first one is there. One line more, and a part of it is missing.
	for lines, first := range map[int]string{2994: "long A +2994 −0", 2995: "long A the beginning"} {
		w.change(func(now *content) {
			now.diffs[name("a1")] = fmt.Sprintf("diff --git a/long b/long\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/long\n@@ -0,0 +1,%d @@\n", lines) + strings.Repeat("+x\n", lines) + plain.String()
		})
		if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, first) || strings.Contains(text, "plain0") || !strings.Contains(text, "Only the beginning of A is here") {
			t.Errorf("a file of %d lines and others: %.1000s", lines, text)
		}
	}
	// Nor is there half a line at the end.
	long := strings.Repeat("x", 99)
	w.change(func(now *content) {
		now.diffs[name("a1")] = "diff --git a/long b/long\nnew file mode 100644\n--- /dev/null\n+++ b/long\n@@ -0,0 +1,2000 @@\n" + strings.Repeat("+"+long+"\n", 2000)
	})
	_, added, _ := strings.Cut(signs(w.want(t, w.alice, page7, 200)), "<ins>")
	added, _, _ = strings.Cut(added, "</ins>")
	if rest := strings.ReplaceAll(added, "+"+long+"\n", ""); rest != "" || added == "" {
		t.Errorf("a long file ends with %q", rest)
	}
	// If not even its first line fits, the page doesn't say that there is none. Nor does it know whether two such files are the same.
	w.give(t, "scout")
	w.propose(t, "scout", offer("agents/scout/count", w.commits("agents/scout/count", "b1", "m2", "many"), "Count them", ""), 201)
	for head, does := range map[string]string{"new file mode 100644\n--- /dev/null\n+++ b/long\n@@ -0,0 +1 @@\n": " makes this file", "--- a/long\n+++ b/long\n@@ -0,0 +1 @@\n": ""} {
		w.change(func(now *content) {
			for commit, letter := range map[string]string{"a1": "a", "b1": "b"} {
				now.diffs[name(commit)] = "diff --git a/long b/long\n" + head + "+" + strings.Repeat(letter, 200<<10) + "\n"
			}
		})
		text := plainText(w.want(t, w.alice, page7, 200))
		if want := "long A the beginning B the beginning A fixer" + does + " What changes in it isn't here. B scout" + does + " What changes in it isn't here. Only the beginning of A is here."; !strings.Contains(text, want) || strings.Contains(text, "They do the same") {
			t.Errorf("of one long line, the page says: %s", text)
		}
	}
}

// The page of a repository leads to its issues, and a link to a task still works after signing in.
func TestWaysToATask(t *testing.T) {
	w := newWork(t)
	const list = `(?s)<section class="to-do".*?</section>`
	todo := func(c *http.Client) string {
		return plainText(regexp.MustCompile(list).FindString(w.want(t, c, "/repositories/1", 200)))
	}
	if got, want := todo(w.alice), "Issues Count the waves #7 by carol Give to agents #7 Another #8 by carol Give to agents #8"; got != want {
		t.Errorf("issues: %q, want %q", got, want)
	}
	if got, want := todo(w.bob), "Issues Count the waves #7 by carol See #7 Another #8 by carol See #8"; got != want {
		t.Errorf("issues for Bob: %q, want %q", got, want)
	}
	w.change(func(c *content) { slices.Reverse(c.issues) })
	w.give(t, "fixer", "scout")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	if got, want := todo(w.alice), "Issues Count the waves #7 by carol fixer, scout 1 proposal Compare #7 Another #8 by carol Give to agents #8"; got != want {
		t.Errorf("issues: %q, want %q", got, want)
	}
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/issues" }
	})
	if got := todo(w.alice); got != "Issues Giteon couldn't read the issues. See them in the forge" {
		t.Errorf("without them: %q", got)
	}
	w.forge.set(func() {
		w.forge.refuse = nil
		w.forge.forbid = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/issues" }
	})
	if got := todo(w.alice); got != "" {
		t.Errorf("for somebody who may not see issues: %q", got)
	}
	w.forge.set(func() { w.forge.forbid = nil })

	c := w.browser(t)
	res, _ := w.request(t, c, "GET", page7)
	if res.StatusCode != 303 || res.Header.Get("Location") != "/auth/login" {
		t.Fatalf("signed out = %d", res.StatusCode)
	}
	if res, _ := w.request(t, c, "GET", w.start(t, c, alice)); res.Header.Get("Location") != page7 {
		t.Errorf("after signing in: %s", res.Header.Get("Location"))
	}
	w.want(t, c, page7, 200)
}

// If the forge is slow with one proposal, the rest of the page is still there.
func TestATaskWithoutSomeAnswers(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	w.propose(t, "scout", offer("agents/scout/x", w.commits("agents/scout/x", "b1", "m2", "few"), "Estimate them", ""), 201)
	if w.seen(t, "fixer") == "" {
		t.Error("control: there is no form")
	}
	for _, call := range []string{"GET /api/v1/repos/owner/repo-1/pulls/100", "GET /api/v1/repos/owner/repo-1/pulls/100.diff",
		"GET /api/v1/repos/owner/repo-1/pulls/100/reviews", "GET /api/v1/repos/owner/repo-1/issues/100/comments"} {
		w.forge.set(func() { w.forge.refuse = func(asked string) bool { return asked == call } })
		if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Giteon couldn't read it") || !strings.Contains(text, "B Estimate them") || !strings.Contains(text, "+few") {
			t.Errorf("without %s: %s", call, text)
		}
		if w.seen(t, "fixer") != "" || w.seen(t, "scout") == "" {
			t.Errorf("without %s, the forms are wrong", call)
		}
	}
	w.forge.set(func() { w.forge.refuse = func(asked string) bool { return strings.HasSuffix(asked, "/issues/7") } })
	w.want(t, w.alice, page7, 503)
}
