package main

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
)

// commit is one in the fake forge.
type commit struct {
	parents         []string
	message, author string
	at              time.Time
	lines           int
}

// from returns the ids of a commit and of all that it is made on.
func (c *content) from(id string) map[string]bool {
	all, todo := map[string]bool{}, []string{id}
	for len(todo) > 0 {
		id, todo = todo[0], todo[1:]
		if one, found := c.commits[id]; found && !all[id] {
			all[id] = true
			todo = append(todo, one.parents...)
		}
	}
	return all
}

// page answers with a part of a list, as Forgejo does.
func page[T any](w http.ResponseWriter, r *http.Request, list []T, show func(T) any) {
	page, _ := strconv.Atoi(r.FormValue("page"))
	limit, _ := strconv.Atoi(r.FormValue("limit"))
	w.Header().Set("X-Total-Count", strconv.Itoa(len(list)))
	part := []any{}
	for _, one := range list[min(len(list), (page-1)*limit):min(len(list), page*limit)] {
		part = append(part, show(one))
	}
	answer(w, 200, part)
}

func (c *content) branches(w http.ResponseWriter, r *http.Request) {
	var names []string
	for ref := range c.refs {
		if name, branch := strings.CutPrefix(ref, "refs/heads/"); branch {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		return c.commits[c.refs["refs/heads/"+b]].at.Compare(c.commits[c.refs["refs/heads/"+a]].at)
	})
	page(w, r, names, func(name string) any {
		id := c.refs["refs/heads/"+name]
		return map[string]any{"name": name, "commit": map[string]any{"id": id, "timestamp": c.commits[id].at}}
	})
}

func (c *content) history(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("sha")
	if ref, found := c.refs[id]; found {
		id = ref
	}
	if _, found := c.commits[id]; !found {
		answer(w, 404, map[string]any{"message": "secret detail"})
		return
	}
	all := c.from(id)
	for not := range c.from(r.FormValue("not")) {
		delete(all, not)
	}
	list := slices.SortedFunc(maps.Keys(all), func(a, b string) int { return c.commits[b].at.Compare(c.commits[a].at) })
	page(w, r, list, func(id string) any {
		one := c.commits[id]
		parents := []any{}
		for _, parent := range one.parents {
			parents = append(parents, map[string]string{"sha": parent})
		}
		return map[string]any{"sha": id, "html_url": "https://forge.example/commit/" + id, "parents": parents,
			"stats":  map[string]int{"additions": one.lines, "deletions": 1},
			"commit": map[string]any{"message": one.message, "author": map[string]any{"name": one.author, "date": one.at}, "committer": map[string]any{"date": one.at}}}
	})
}

// search answers with the open pull requests of all repositories that somebody may see.
func (f *fakeForge) search(w http.ResponseWriter, r *http.Request, user int64) {
	if r.FormValue("type") != "pulls" || r.FormValue("state") != "open" || r.FormValue("sort") != "recentupdate" {
		answer(w, 422, nil)
		return
	}
	type found struct {
		pull
		repository int64
	}
	var list []found
	for id, c := range f.content {
		for _, p := range c.pulls {
			if p.state == "open" && slices.Contains(f.members[id], user) {
				list = append(list, found{p, id})
			}
		}
	}
	slices.SortFunc(list, func(a, b found) int { return b.updated.Compare(a.updated) })
	page(w, r, list, func(p found) any {
		all := p.answer()
		all["pull_request"] = map[string]any{"draft": p.draft}
		all["repository"] = map[string]any{"id": p.repository, "full_name": "owner/" + f.name(p.repository)}
		return all
	})
}

// history puts commits into a repository, one a minute. Each is "id parent[,parent] message".
func (s *server) history(repository int64, refs map[string]string, commits ...string) {
	at := time.Now().Add(-24 * time.Hour)
	s.forge.set(func() {
		c := &content{refs: map[string]string{}, commits: map[string]commit{}}
		for i, one := range commits {
			words := strings.SplitN(one, " ", 3)
			var parents []string
			if words[1] != "-" {
				parents = strings.Split(words[1], ",")
			}
			c.commits[words[0]] = commit{parents, words[2], "carol", at.Add(time.Duration(i) * time.Minute), 10}
		}
		for name, id := range refs {
			c.refs["refs/heads/"+name] = id
		}
		s.forge.content[repository] = c
	})
}

// rows are the open work on a page, as text.
func rows(body string) (list []string) {
	_, body, _ = strings.Cut(body, `<ul class="rows work">`)
	body, _, _ = strings.Cut(body, "</ul>")
	for _, row := range strings.Split(body, "</li>") {
		if text := strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(row, " ")), " "); text != "" {
			list = append(list, text)
		}
	}
	return list
}

func TestRepositoryPage(t *testing.T) {
	s := newServer(t)
	a := s.signIn(t, alice)
	id, _ := s.newAgent(t, a, "fixer")
	s.call(t, a, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	s.history(1, map[string]string{"main": "m3", "done": "d1", "agents/fixer/tide": "a2", "agents/gone/old": "g1", "topic": "t1", "a b/c?d": "q1"},
		"m1 - Begin", "d1 m1 Merged long ago", "m2 m1,d1 Merge pull request 'Do it' (#1) from done into main", "g1 m2 Left behind", "a1 m2 First", "a2 a1 Count the <b>waves</b>\n\nIn detail.",
		"m3 m2 Say more", "t1 m3 Only a branch's title", "q1 m3 A strange name", "f1 m1 In a copy")
	s.forge.set(func() {
		s.forge.content[1].pulls = []pull{
			{number: 2, state: "open", updated: time.Now().Add(-time.Hour), title: "A <i>topic</i>", from: "topic", source: 1, head: "t1", base: "m3"},
			{number: 3, state: "open", updated: time.Now(), title: "From a copy", from: "topic", source: 77, head: "f1", base: "m3"},
			{number: 1, state: "closed", merged: true, updated: time.Now(), title: "Do it", from: "done", source: 1, head: "d1", base: "m1"}}
	})
	body := s.want(t, a, "/repositories/1", 200)
	want := []string{
		"From a copy topic in carol's copy, by carol 1 commit +10 −1 3 commits behind main Review #3",
		"A &lt;i&gt;topic&lt;/i&gt; topic , by carol 1 commit +10 −1 Up to date with main Review #2",
		"A strange name a b/c?d , by carol 1 commit +10 −1 Up to date with main Compare a b/c?d and open a pull request",
		"Count the &lt;b&gt;waves&lt;/b&gt; agents/fixer/tide , by the agent fixer 2 commits +20 −2 1 commit behind main Compare agents/fixer/tide and open a pull request",
		"Left behind agents/gone/old , by carol 1 commit +10 −1 1 commit behind main Compare agents/gone/old and open a pull request",
	}
	if got := rows(body); !slices.Equal(got, want) {
		t.Errorf("open work:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, part := range []string{
		`<a class="button plain" href="` + s.forge.URL + `/owner/repo/pulls">`, `/compare/main...a%20b/c%3Fd"`, `git clone ` + s.forge.URL + `/owner/repo.git`,
		`>Say more</a>`, `>Do it</a>`, `>Begin</a>`, "See all 4", `<g class="open active" data-track="4">`, `<g class="open" data-track="5">`} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %s", part)
		}
	}
	if strings.Contains(body, "Merged long ago") || strings.Contains(body, "NaN") || strings.Contains(body, "This is what changed last") {
		t.Errorf("the page has too much: %s", body)
	}
	if n := strings.Count(body, `class="end"`); n != 2*len(want) {
		t.Errorf("%d ends of tracks in two pictures", n)
	}

	// Somebody deletes a branch between the list and its commits. The rest is still there.
	s.forge.set(func() { delete(s.forge.content[1].commits, "a2") })
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 4 {
		t.Errorf("without one branch: %q", got)
	}
	if body := s.want(t, a, "/repositories/2", 200); !strings.Contains(body, "Nothing is in it yet") || !strings.Contains(body, "git push -u origin HEAD:main") {
		t.Errorf("an empty repository: %s", body)
	}
	s.forge.set(func() { s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/commits") } })
	if body := s.want(t, a, "/repositories/1", 503); !strings.Contains(body, "The forge doesn&#39;t answer") && !strings.Contains(body, "The forge doesn't answer") {
		t.Errorf("without the forge: %s", body)
	}
}

func TestWhoSeesARepositoryPage(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	id, _ := s.newAgent(t, a, "fixer")
	for _, repository := range []int64{1, 5} {
		s.call(t, a, "PUT", fmt.Sprintf("/api/v1/repos/%d/agents/%s", repository, id), in(time.Hour), 200, apitest.Access)
		s.history(repository, map[string]string{"main": "m1", "agents/fixer/secret-plan": "a1"}, "m1 - The only commit", "a1 m1 Do the secret thing")
	}
	private := []string{"repo-1", "repo-5", "description", "fixer", "secret", "The only commit"}
	if res, body := s.request(t, s.browser(t), "GET", "/repositories/1"); res.StatusCode != 303 || res.Header.Get("Location") != "/" || strings.Contains(body, "repo-1") {
		t.Errorf("without signing in = %d to %q: %s", res.StatusCode, res.Header.Get("Location"), body)
	}

	// Whoever may not see a repository gets the same as for one that doesn't exist.
	nothing := s.want(t, b, "/repositories/999", 404)
	for _, path := range []string{"/repositories/1", "/repositories/0", "/repositories/-1", "/repositories/x", "/repositories/99999999999999999999"} {
		if body := s.want(t, b, path, 404); body != nothing {
			t.Errorf("%s differs from what isn't there: %s", path, body)
		}
	}
	for _, part := range private {
		if strings.Contains(nothing, part) {
			t.Errorf("the page for what isn't there has %q", part)
		}
	}
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	for _, part := range []string{"repo-1", "description", "by the agent fixer", "Do the secret thing", "The only commit"} {
		if !strings.Contains(s.want(t, b, "/repositories/1", 200), part) {
			t.Errorf("control: Bob may read the code now, and doesn't see %q", part)
		}
	}
	s.forge.set(func() { s.forge.members[1] = []int64{alice} })
	s.want(t, b, "/repositories/1", 404)

	// In repository 5, Bob may see only the issues. Giteon knows the agent itself, so it has to keep quiet about it.
	s.forge.set(func() { s.forge.members[5] = []int64{alice, bob} })
	var asked atomic.Int64
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/commits") || strings.HasSuffix(call, "/branches") {
				asked.Add(1)
			}
			return false
		}
	})
	body := s.want(t, b, "/repositories/5", 200)
	if !strings.Contains(body, "You can&#39;t see the code") && !strings.Contains(body, "You can't see the code") || asked.Load() != 0 {
		t.Errorf("Bob may see only the issues, and Giteon asked %d times for the code: %s", asked.Load(), body)
	}
	for _, part := range []string{"fixer", "secret", "The only commit", "git clone"} {
		if strings.Contains(body, part) {
			t.Errorf("Bob may see only the issues, and sees %q", part)
		}
	}
	if body := s.want(t, a, "/repositories/5", 200); !strings.Contains(body, "by the agent fixer") || asked.Load() == 0 {
		t.Errorf("control: Alice may see everything: %s", body)
	}
}

// A repository can have any number of branches. Giteon looks at some, and says so.
func TestRepositoryPageWithManyBranches(t *testing.T) {
	s := newServer(t)
	refs, commits := map[string]string{"main": "m1"}, []string{"m1 - Begin"}
	for i := range 70 {
		refs[fmt.Sprintf("b%d", i)] = fmt.Sprintf("c%d", i)
		commits = append(commits, fmt.Sprintf("c%d m1 Number %d", i, i))
	}
	s.history(1, refs, commits...)
	var asked atomic.Int64
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool { asked.Add(1); return false }
	})
	a := s.signIn(t, alice)
	asked.Store(0)
	body := s.want(t, a, "/repositories/1", 200)
	got := rows(body)
	if len(got) != 10 || !strings.HasPrefix(got[0], "Number 69 ") || !strings.HasPrefix(got[9], "Number 60 ") {
		t.Errorf("%d rows: %q", len(got), got)
	}
	if !strings.Contains(body, "This is what changed last") {
		t.Error("the page doesn't say that there is more")
	}
	if n := asked.Load(); n > 50 {
		t.Errorf("one page asked the forge %d times", n)
	}

	// Nor does the length of one branch matter.
	commits = []string{"m1 - Begin", "c0 m1 Number 0"}
	for i := range 99 {
		commits = append(commits, fmt.Sprintf("c%d c%d Number %d", i+1, i, i+1))
	}
	s.history(1, map[string]string{"main": "m1", "long": "c99"}, commits...)
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 1 || !strings.Contains(got[0], "100 commits Up to date with main") {
		t.Errorf("a long branch: %q", got)
	}
}

// The first page names the pull requests that a person may decide about, not all that they may see.
func TestWaitingForADecision(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	if body := s.want(t, a, "/", 200); strings.Contains(body, "Waiting for a decision") {
		t.Errorf("nothing waits: %s", body)
	}
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s.forge.set(func() {
		s.forge.members[1], s.forge.members[4] = []int64{alice, bob}, []int64{alice, bob} // Bob may read 1, and write in 4
		for id, title := range map[int64]string{1: "In <b>one</b>", 2: "In two", 4: "In four"} {
			s.forge.content[id] = &content{refs: map[string]string{"refs/heads/main": "m1"}, pulls: []pull{
				{number: 10 + id, state: "open", updated: at.Add(-time.Duration(id) * time.Minute), title: title},
				{number: 20 + id, state: "open", updated: at, title: "A draft", draft: true},
				{number: 30 + id, state: "closed", updated: at, title: "Closed"}}}
		}
	})
	waiting := func(c *http.Client) string { return strings.Join(rows(s.want(t, c, "/", 200)), "\n") }
	date := " Changed " + at.Format("2 January 2006")
	in := func(title string, id int) string {
		return fmt.Sprintf("%s owner/repo-%d , by carol%s Review #%d", title, id, date, 10+id)
	}
	if got, want := waiting(a), in("In &lt;b&gt;one&lt;/b&gt;", 1)+"\n"+in("In two", 2)+"\n"+in("In four", 4); got != want {
		t.Errorf("Alice sees\n%s\nwant\n%s", got, want)
	}
	if got, want := waiting(b), in("In four", 4); got != want {
		t.Errorf("Bob sees\n%s\nwant\n%s", got, want)
	}
	s.forge.set(func() {
		for n := range int64(9) {
			s.forge.content[4].pulls = append(s.forge.content[4].pulls, pull{number: 50 + n, state: "open", updated: at.Add(time.Duration(n) * time.Minute), title: "Another"})
		}
	})
	if got := rows(s.want(t, b, "/", 200)); len(got) != 5 || !strings.HasSuffix(got[0], "#58") {
		t.Errorf("of ten, Bob sees %q", got)
	}
}
