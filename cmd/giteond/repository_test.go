package main

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/web"
)

// commit is one in the fake forge.
type commit struct {
	parents         []string
	message, author string
	at, began       time.Time // the forge has two dates, and people choose both
	odd             bool      // the forge's answer about it can't be read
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
		return map[string]any{"name": name, "commit": map[string]any{"id": id, "timestamp": c.commits[id].began}}
	})
}

func (c *content) history(w http.ResponseWriter, r *http.Request) {
	id := cmp.Or(r.FormValue("sha"), "refs/heads/main") // without one, the forge takes the default branch
	id, without := cmp.Or(c.refs[id], id), cmp.Or(c.refs[r.FormValue("not")], r.FormValue("not"))
	if r.FormValue("stat") != "false" { // it would compare every commit, which can take seconds
		answer(w, 422, nil)
		return
	}
	if _, found := c.commits[id]; !found {
		answer(w, 404, map[string]any{"message": "secret detail"})
		return
	}
	if _, found := c.commits[without]; !found && without != "" {
		answer(w, 500, map[string]any{"message": "secret detail"})
		return
	}
	all := c.from(id)
	for not := range c.from(without) {
		delete(all, not)
	}
	list := slices.SortedFunc(maps.Keys(all), func(a, b string) int { return c.commits[b].at.Compare(c.commits[a].at) })
	limit, _ := strconv.Atoi(r.FormValue("limit"))
	if slices.ContainsFunc(list[:min(len(list), limit)], func(id string) bool { return c.commits[id].odd }) {
		w.Header().Set("X-Total-Count", strconv.Itoa(len(list)))
		_, _ = w.Write([]byte(`[{"created":,`))
		return
	}
	page(w, r, list, func(id string) any {
		one := c.commits[id]
		parents := []any{}
		for _, parent := range one.parents {
			parents = append(parents, map[string]string{"sha": parent})
		}
		return map[string]any{"sha": id, "html_url": "https://forge.example/commit/" + id, "parents": parents,
			"commit": map[string]any{"message": one.message, "author": map[string]any{"name": one.author, "date": one.began}, "committer": map[string]any{"date": one.at}}}
	})
}

// between answers with a pull request from one branch into another, open or not. For its last commit, Forgejo asks the
// branch, also after the merge.
func (c *content) between(w http.ResponseWriter, r *http.Request) {
	for _, p := range c.pulls {
		if p.from == r.PathValue("head") && r.PathValue("base") == "main" && p.source != 77 {
			p.head = c.refs["refs/heads/"+p.from]
			answer(w, 200, p.answer())
			return
		}
	}
	answer(w, 404, map[string]any{"message": "secret detail"})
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
			when := at.Add(time.Duration(i) * time.Minute)
			c.commits[words[0]] = commit{parents: parents, message: words[2], author: "carol", at: when, began: when}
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
		c := s.forge.content[1]
		c.pulls = []pull{
			{number: 2, state: "open", updated: time.Now().Add(-time.Hour), title: "A <i>topic</i>", from: "topic", source: 1, head: "t1", base: "m3", added: 7},
			{number: 3, state: "open", updated: time.Now(), title: "From a copy", from: "topic", source: 77, head: "f1", base: "m3", draft: true},
			{number: 4, state: "open", updated: time.Now().Add(-2 * time.Hour), title: "The same branch again", from: "topic", source: 1, head: "t1", base: "m3"},
			{number: 5, state: "open", updated: time.Now().Add(-3 * time.Hour), title: "Into a branch that is gone", from: "agents/fixer/tide", source: 77, head: "f1"},
			{number: 6, state: "open", updated: time.Now().Add(-4 * time.Hour), title: "From a branch that is gone", from: "gone", source: 77, base: "m3"},
			{number: 1, state: "closed", merged: true, updated: time.Now(), title: "Do it", from: "done", source: 1, head: "d1", base: "m1"}}
		began := c.commits["q1"] // amended long after its author began, so the forge's list has an old date
		began.began, began.author = began.at.AddDate(0, -9, 0), "the agent fixer"
		c.commits["q1"] = began
	})
	body := s.want(t, a, "/repositories/1", 200)
	want := []string{
		"A From a copy topic in a copy, by carol 1 commit 3 commits behind main See draft #3",
		"B A &lt;i&gt;topic&lt;/i&gt; topic , by carol 1 commit +7 −0 Up to date with main Review #2",
		"C The same branch again topic , by carol 1 commit Up to date with main Review #4",
		"D Into a branch that is gone agents/fixer/tide in a copy, by carol 1 commit 3 commits behind main Review #5",
		"From a branch that is gone gone in a copy, by carol Giteon couldn&#39;t read its commits Review #6",
		"E A strange name a b/c?d , last commit by “the agent fixer” 1 commit Up to date with main Compare a b/c?d and open a pull request",
		"F Count the &lt;b&gt;waves&lt;/b&gt; agents/fixer/tide , by the agent fixer 2 commits 1 commit behind main Compare agents/fixer/tide and open a pull request",
		"G Left behind agents/gone/old , last commit by “carol” 1 commit 1 commit behind main Compare agents/gone/old and open a pull request",
	}
	got := rows(strings.ReplaceAll(body, "couldn't", "couldn&#39;t"))
	if !slices.Equal(got, want) {
		t.Errorf("open work:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, part := range []string{
		`<a class="button plain" href="` + s.forge.URL + `/owner/repo/pulls">`, `/compare/main...a%20b/c%3Fd"`, `git clone ` + s.forge.URL + `/owner/repo.git`,
		`>Say more</a>`, `>Do it</a>`, `>Begin</a>`, "See all 4", `<g class="open active" data-track="F">`, `<g class="open" data-track="G">`, ">Let one in</a>"} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %s", part)
		}
	}
	for _, part := range []string{"Merged long ago", "NaN", "only at what changed last", "missing here", "Everything is merged", "/owner/repo/issues"} {
		if strings.Contains(body, part) {
			t.Errorf("the page has %q", part)
		}
	}
	if n := strings.Count(body, `class="end"`); n != 2*7 {
		t.Errorf("%d ends of tracks in two pictures", n)
	}

	// Somebody deletes a branch between the list and its commits. The rest is still there.
	s.forge.set(func() { delete(s.forge.content[1].commits, "a2") })
	if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != len(want)-1 || strings.Contains(body, "missing here") {
		t.Errorf("without one branch: %q", rows(body))
	}
	if body := s.want(t, a, "/repositories/2", 200); !strings.Contains(body, "Nothing is in it yet") || !strings.Contains(body, "git push -u origin HEAD:main") {
		t.Errorf("an empty repository: %s", body)
	}

	// A person who may read only has no administrator's link.
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	if body := s.want(t, s.signIn(t, bob), "/repositories/1", 200); strings.Contains(body, "Let one in") || !strings.Contains(body, "Your agents") {
		t.Errorf("Bob is no administrator: %s", body)
	}
}

// Whoever may open a pull request decides what the forge has to read for it, and the forge can't read everything. That
// must not take the page away from others.
func TestOddThingsAreOnlyMissing(t *testing.T) {
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = time.Second
	s := newServer(t)
	a := s.signIn(t, alice)
	fill := func(change func(c *content)) {
		s.history(1, map[string]string{"main": "m2", "odd": "o1", "good": "g1"}, "m1 - Begin", "m2 m1 Go on", "o1 m2 Odd", "g1 m2 Good", "p1 m1 Asked for")
		s.forge.set(func() {
			s.forge.refuse = nil
			s.forge.content[1].pulls = []pull{{number: 1, state: "open", updated: time.Now(), title: "A question", from: "x", source: 77, head: "p1", base: "m2"}}
			change(s.forge.content[1])
		})
	}
	odd := func(id string) func(c *content) {
		return func(c *content) { one := c.commits[id]; one.odd = true; c.commits[id] = one }
	}
	const question, unread = "A question x in a copy, by carol 1 commit 1 commit behind main Review #1", "A question x in a copy, by carol Giteon couldn't read its commits Review #1"
	const good, bad = "Good good , last commit by “carol” 1 commit Up to date with main Compare good and open a pull request", "Odd odd , last commit by “carol” 1 commit Up to date with main Compare odd and open a pull request"
	for name, c := range map[string]struct {
		change func(c *content)
		rows   []string
		has    string
		lacks  string
	}{
		"nothing (control)":       {func(*content) {}, []string{"A " + question, "B " + good, "C " + bad}, "Go on", "couldn't read"},
		"a pull request's commit": {odd("p1"), []string{unread, "A " + good, "B " + bad}, "Go on", "missing here"},
		"a branch's commit":       {odd("o1"), []string{"A " + question, "B " + good}, "One branch is missing here", "Everything is merged"},
		"too much about one": {func(c *content) {
			one := c.commits["o1"]
			one.parents = append(one.parents, slices.Repeat([]string{"unknown"}, 20000)...)
			c.commits["o1"] = one
		}, []string{"A " + question, "B " + good, "odd odd 1 commit Up to date with main Compare odd and open a pull request"}, "Go on", "couldn't read"},
		"the main line": {odd("m2"), []string{unread, good, bad}, "Look at it in the forge", "<svg class=\"tracks"},
		"the only work": {func(c *content) {
			odd("o1")(c)
			c.pulls = nil
			delete(c.refs, "refs/heads/good")
		}, nil, "One branch is missing here", "Everything is merged"},
		"no main line": {func(c *content) { delete(c.refs, "refs/heads/main") }, []string{"A question x in a copy, by carol"}, "2 branches are missing here", "Everything is merged"},
	} {
		t.Run(name, func(t *testing.T) {
			fill(c.change)
			body := s.want(t, a, "/repositories/1", 200)
			got := rows(body)
			if len(got) != len(c.rows) {
				t.Fatalf("%d rows, want %d: %q", len(got), len(c.rows), got)
			}
			for i, row := range c.rows {
				if !strings.HasPrefix(got[i], row) {
					t.Errorf("row %d is %q, want %q", i, got[i], row)
				}
			}
			if !strings.Contains(body, c.has) || strings.Contains(body, c.lacks) {
				t.Errorf("the page should have %q, and not %q: %s", c.has, c.lacks, body)
			}
		})
	}
	for name, path := range map[string]string{"the branches": "/branches", "the pull requests": "/pulls"} {
		t.Run(name, func(t *testing.T) {
			fill(func(*content) {
				s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, path) }
			})
			if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, "only at what changed last") || strings.Contains(body, "Everything is merged") || !strings.Contains(body, "Go on") {
				t.Errorf("without %s: %s", name, body)
			}
		})
	}
	t.Run("slow answers", func(t *testing.T) {
		slow := make(chan struct{})
		fill(func(*content) {
			var n atomic.Int64
			s.forge.refuse = func(call string) bool {
				if strings.HasSuffix(call, "/commits") && n.Add(1) > 1 { // the main line is quick
					<-slow
				}
				return false
			}
		})
		start := time.Now()
		body := s.want(t, a, "/repositories/1", 200)
		close(slow)
		if took := time.Since(start); took > 5*time.Second || !strings.Contains(body, "2 branches are missing here") || !strings.HasPrefix(rows(body)[0], unread) {
			t.Errorf("after %v: %s", took, body)
		}
	})
	fill(func(*content) {
		s.forge.refuse = func(call string) bool { return strings.Contains(call, "/repos/owner/") }
	})
	if body := s.want(t, a, "/repositories/1", 503); !strings.Contains(body, "The forge doesn") {
		t.Errorf("without the forge: %s", body)
	}
}

// Nobody may read "Everything is merged" when it isn't.
func TestWhatIsMerged(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	refs, commits := map[string]string{"main": "m1"}, []string{"m0 - Begin", "x0 m0 Not merged"}
	last := "m0"
	for i := range 45 {
		commits = append(commits, fmt.Sprintf("c%d %s Number %d", i, last, i))
		last = fmt.Sprintf("c%d", i)
		refs[fmt.Sprintf("b%d", i)] = last
	}
	s.history(1, refs, append(commits, "m1 "+last+" All of it")...)
	if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, "Everything is merged") || !strings.Contains(body, "Nothing is open") {
		t.Errorf("control: everything is merged: %s", body)
	}
	s.forge.push(1, "refs/heads/old", "x0")
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 1 || !strings.HasPrefix(got[0], "A Not merged") {
		t.Errorf("one old branch among 45 merged ones: %q", got)
	}
	for i := range 10 {
		s.forge.push(1, fmt.Sprintf("refs/heads/more%d", i), last)
	}
	if body := s.want(t, a, "/repositories/1", 200); strings.Contains(body, "Everything is merged") || !strings.Contains(body, "only at what changed last") {
		t.Errorf("one older branch than Giteon hears of: %s", body)
	}

	// A squash or a rebase leaves other commits on the main line than on the branch.
	s.history(1, map[string]string{"main": "m2", "squashed": "s2"}, "m1 - Begin", "s1 m1 One", "s2 s1 Two", "m2 m1 One and two (#1)")
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 1 {
		t.Errorf("control: before the merge: %q", got)
	}
	s.forge.set(func() {
		c := s.forge.content[1]
		c.pulls = []pull{{number: 1, state: "closed", merged: true, from: "squashed", source: 1, base: "m1"}}
		c.refs["refs/pull/1/head"] = "s2"
	})
	if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, "Everything is merged") {
		t.Errorf("after a squash: %q", rows(body))
	}
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits["s3"] = commit{parents: []string{"s2"}, message: "Three", at: time.Now()}
		c.refs["refs/heads/squashed"] = "s3"
	})
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 1 || !strings.HasPrefix(got[0], "A Three") {
		t.Errorf("somebody went on after the squash: %q", got)
	}

	// Such branches don't hide older work, and the page says when it doesn't show all.
	refs, commits = map[string]string{"main": "m1"}, []string{"m1 - Begin"}
	for i := range 12 {
		refs[fmt.Sprintf("b%d", i)] = fmt.Sprintf("c%d", i)
		commits = append(commits, fmt.Sprintf("c%d m1 Number %d", i, i))
	}
	s.history(1, refs, commits...)
	merge := func(from, to int) {
		s.forge.set(func() {
			c := s.forge.content[1]
			for i := from; i <= to; i++ {
				c.pulls = append(c.pulls, pull{number: int64(i + 1), state: "closed", merged: true, from: fmt.Sprintf("b%d", i), source: 1, base: "m1"})
				c.refs[fmt.Sprintf("refs/pull/%d/head", i+1)] = fmt.Sprintf("c%d", i)
			}
		})
	}
	const more = "only at what changed last"
	if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 10 || !strings.Contains(body, more) {
		t.Errorf("twelve open branches: %s", body)
	}
	merge(11, 11)
	if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 10 || !strings.Contains(body, more) || !strings.HasPrefix(rows(body)[0], "A Number 10 ") {
		t.Errorf("eleven open branches: %s", body)
	}
	merge(2, 10)
	if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 2 || strings.Contains(body, more) {
		t.Errorf("two open branches, older than ten that were merged: %s", body)
	}

	// Bob may read the code, and not see the pull requests. The forge says that they aren't there.
	s.history(1, map[string]string{"main": "m1"}, "m1 - Begin", "p1 m1 Asked for")
	s.forge.set(func() {
		s.forge.members[1] = []int64{alice, bob}
		s.forge.content[1].blind = bob
		s.forge.content[1].pulls = []pull{{number: 1, state: "open", updated: time.Now(), title: "A question", from: "x", source: 77, head: "p1", base: "m1"}}
	})
	s.forge.push(1, "refs/heads/work", "p1")
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/pulls/main/work") {
				t.Error("Giteon has asked for a pull request that Bob may not see")
			}
			return false
		}
	})
	if body := s.want(t, b, "/repositories/1", 200); len(rows(body)) != 1 || strings.Contains(body, "Everything is merged") || strings.Contains(body, "A question") || !strings.Contains(body, "see the pull requests of this repository") || strings.Contains(body, "/pulls\"") {
		t.Errorf("Bob can't see the pull requests: %s", body)
	}
	s.forge.set(func() { s.forge.refuse = nil })
	if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, "A question") || strings.Contains(body, "see the pull requests of this repository") {
		t.Errorf("control: Alice can: %s", body)
	}
}

// Names of branches can contain commands, and people copy what stands here into their shell.
func TestCommandsToCopy(t *testing.T) {
	s := newServer(t)
	a := s.signIn(t, alice)
	for name, want := range map[string]string{"main": "HEAD:main", "x$(id)": "&#39;HEAD:x$(id)&#39;", "it's`id`": "&#39;HEAD:it&#39;\\&#39;&#39;s`id`&#39;", "a;b": "&#39;HEAD:a;b&#39;"} {
		s.forge.set(func() { s.forge.main[2] = name })
		if body := s.want(t, a, "/repositories/2", 200); !strings.Contains(body, "git push -u origin "+want+"</pre>") {
			t.Errorf("for %s: %s", name, body)
		}
	}
	s.forge.set(func() { s.forge.main[1] = "x#1" })
	s.history(1, map[string]string{"x#1": "m1"}, "m1 - Begin")
	if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, `/commits/branch/x%231"`) {
		t.Errorf("the address of the history: %s", body)
	}
}

// The page takes many questions to the forge. One person can't keep it busy for the others.
func TestPagesAtOnce(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	refs, commits := map[string]string{"main": "m1"}, []string{"m1 - Begin"}
	for i := range 20 {
		refs[fmt.Sprintf("b%d", i)] = fmt.Sprintf("c%d", i)
		commits = append(commits, fmt.Sprintf("c%d m1 Number %d", i, i))
	}
	s.history(1, refs, commits...)
	s.history(6, map[string]string{"main": "m1"}, "m1 - Begin")
	var now, most atomic.Int64
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/commits") {
				if n := now.Add(1); n > most.Load() {
					most.Store(n)
				}
				time.Sleep(3 * time.Millisecond)
				now.Add(-1)
			}
			return false
		}
	})
	s.want(t, a, "/repositories/1", 200)
	if n := most.Load(); n < 2 || n > 4 {
		t.Errorf("one page asked %d things at once", n)
	}

	hold, waiting := make(chan struct{}), make(chan struct{}, 100)
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "repo-1/branches") {
				waiting <- struct{}{}
				<-hold
			}
			return false
		}
	})
	var pages sync.WaitGroup
	for range 3 {
		pages.Go(func() { s.want(t, a, "/repositories/1", 200) })
	}
	for range 3 {
		<-waiting
	}
	res, body := s.request(t, a, "GET", "/repositories/1")
	if res.StatusCode != 429 || res.Header.Get("Retry-After") == "" || !strings.Contains(body, "Too many pages at once") || !strings.Contains(body, `href="/repositories/1"`) {
		t.Errorf("a fourth page of Alice = %d %s", res.StatusCode, body)
	}
	s.want(t, b, "/repositories/6", 200)
	close(hold)
	pages.Wait()
	s.want(t, a, "/repositories/1", 200)
}

// The forge's page about a repository leads here, and not everybody who sees that is signed in to Giteon.
func TestSignInForARepository(t *testing.T) {
	s := newServer(t)
	s.history(1, map[string]string{"main": "m1"}, "m1 - Begin")
	c := s.browser(t)
	res, _ := s.request(t, c, "GET", "/repositories/1")
	if to := res.Header.Get("Location"); res.StatusCode != 303 || to != "/auth/login" {
		t.Fatalf("without signing in = %d to %q", res.StatusCode, to)
	}
	res, _ = s.request(t, c, "GET", s.start(t, c, alice))
	if to := res.Header.Get("Location"); res.StatusCode != 303 || to != "/repositories/1" {
		t.Errorf("signing in leads to %q (%d)", to, res.StatusCode)
	}
	s.want(t, c, "/repositories/1", 200)
	s.signInWith(t, c, alice) // later, it leads to the first page again
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/branches") { // the sign-in ends while Giteon reads the repository
				s.forge.set(func() { clear(s.forge.access) })
			}
			return false
		}
	})
	if res, body := s.request(t, c, "GET", "/repositories/1"); res.StatusCode != 303 || res.Header.Get("Location") != "/auth/login" {
		t.Errorf("a sign-in that ended = %d: %s", res.StatusCode, body)
	}
	s.forge.set(func() { s.forge.refuse = nil })

	// Nobody can use this to send people elsewhere.
	for _, value := range []string{"//evil.example", "https://evil.example", "1/../../evil", "-1", "0", ""} {
		c := s.browser(t)
		back := s.start(t, c, alice)
		res, _ := s.request(t, c, "GET", back, func(r *http.Request) {
			for _, cookie := range c.Jar.Cookies(r.URL) {
				r.AddCookie(cookie)
			}
			r.AddCookie(&http.Cookie{Name: "__Host-giteon-wanted", Value: value})
		})
		if to := res.Header.Get("Location"); res.StatusCode != 303 || to != "/" {
			t.Errorf("with %q, signing in leads to %q (%d)", value, to, res.StatusCode)
		}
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
	if res, body := s.request(t, s.browser(t), "GET", "/repositories/1"); res.StatusCode != 303 || res.Header.Get("Location") != "/auth/login" || strings.Contains(body, "repo-1") {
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

	// An agent can do what its owner may. Bob owns one, and then may only read the repository.
	other, _ := s.newAgent(t, b, "helper")
	s.history(3, map[string]string{"main": "m1", "agents/helper/x": "a1"}, "m1 - Begin", "a1 m1 Help")
	s.forge.set(func() { s.forge.members[3] = []int64{bob, alice} })
	s.call(t, b, "PUT", "/api/v1/repos/3/agents/"+other, in(time.Hour), 200, apitest.Access)
	for _, c := range []*http.Client{a, b} {
		if body := s.want(t, c, "/repositories/3", 200); !strings.Contains(body, "by the agent helper") || !strings.Contains(body, "helper <span>until") {
			t.Errorf("control: the agent may work: %s", body)
		}
	}
	if body := s.want(t, b, "/", 200); !strings.Contains(body, "repo-3") || !strings.Contains(body, "</span>helper</a>") {
		t.Errorf("control: Bob's agent may work: %s", body)
	}
	s.forge.set(func() { s.forge.members[3] = []int64{alice, bob} })
	for _, c := range []*http.Client{a, b} {
		if body := s.want(t, c, "/repositories/3", 200); strings.Contains(body, "by the agent helper") || strings.Contains(body, "helper <span>until") || !strings.Contains(body, "None may work here") {
			t.Errorf("the agent of somebody who may not write any more: %s", body)
		}
	}
	if body := s.want(t, b, "/", 200); !strings.Contains(body, "repo-3") || strings.Contains(body, "</span>helper</a>") {
		t.Errorf("Bob's agent may not work any more: %s", body)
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
	if len(got) != 10 || !strings.HasPrefix(got[0], "A Number 69 ") || !strings.HasPrefix(got[9], "J Number 60 ") {
		t.Errorf("%d rows: %q", len(got), got)
	}
	if !strings.Contains(body, "only at what changed last") {
		t.Error("the page doesn't say that there is more")
	}
	if n := asked.Load(); n > 90 {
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
