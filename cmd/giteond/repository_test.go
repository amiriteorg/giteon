package main

import (
	"cmp"
	"crypto/sha1"
	"fmt"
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
	"github.com/amiriteorg/giteon/internal/web"
)

// commit is one in the fake forge.
type commit struct {
	parents         []string
	message, author string
	at, began       time.Time // the forge has two dates, and people choose both
	odd             bool      // the forge's answer about it can't be read
	how             string    // what else is odd about that answer: it is "long", the commit is "nameless", or it is "gone" from all lists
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
	if r.FormValue("stat") != "false" || r.FormValue("files") != "false" || r.FormValue("verification") != "false" { // it would compare every commit, which can take seconds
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
	maps.DeleteFunc(all, func(id string, _ bool) bool { return c.commits[id].how == "gone" })
	list := slices.SortedFunc(maps.Keys(all), func(a, b string) int { return c.commits[b].at.Compare(c.commits[a].at) })
	if path := r.FormValue("path"); path != "" {
		path, plain := strings.CutPrefix(path, ":(literal)")
		if !plain { // Git would take some names for a pattern
			answer(w, 422, nil)
			return
		}
		list = slices.DeleteFunc(list, func(id string) bool { return !c.changes(id, path) })
		if r.Form.Set("limit", "50"); len(list) == 0 { // whatever somebody asks for
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
	}
	limit, _ := strconv.Atoi(r.FormValue("limit"))
	number, _ := strconv.Atoi(r.FormValue("page"))
	if slices.ContainsFunc(list[min(len(list), (number-1)*limit):min(len(list), number*limit)], func(id string) bool { return c.commits[id].odd }) {
		w.Header().Set("X-Total-Count", strconv.Itoa(len(list)))
		_, _ = w.Write([]byte(`[{"created":,`))
		return
	}
	page(w, r, list, func(id string) any { return c.commits[id].answer(id) })
}

func (c commit) answer(id string) map[string]any {
	parents := []any{}
	for _, parent := range c.parents {
		parents = append(parents, map[string]string{"sha": parent})
	}
	if c.how == "nameless" {
		id = ""
	}
	return map[string]any{"sha": id, "html_url": "https://forge.example/commit/" + id, "parents": parents, "labels": tooMuch(c.how == "long"),
		"commit": map[string]any{"message": c.message, "author": map[string]any{"name": c.author, "date": c.began}, "committer": map[string]any{"date": c.at}}}
}

// between answers with a pull request from one branch into another, open or not. For its last commit, Forgejo asks the
// branch, also after the merge.
func (c *content) between(w http.ResponseWriter, r *http.Request) {
	for _, p := range c.pulls {
		if p.from == r.PathValue("head") && r.PathValue("base") == cmp.Or(p.into, "main") && p.source != 77 {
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
	visible := maps.Clone(f.content)
	maps.DeleteFunc(visible, func(id int64, _ *content) bool { return !slices.Contains(f.members[id], user) })
	f.listed(w, r, visible)
}

// listed answers with pull requests as Forgejo lists issues: without the branches.
func (f *fakeForge) listed(w http.ResponseWriter, r *http.Request, repositories map[int64]*content) {
	type found struct {
		pull
		repository int64
	}
	var list []found
	for id, c := range repositories {
		for _, p := range c.pulls {
			if state := r.FormValue("state"); p.state == cmp.Or(state, "open") || state == "all" {
				list = append(list, found{p, id})
			}
		}
	}
	slices.SortStableFunc(list, func(a, b found) int {
		if r.FormValue("sort") == "latest" {
			return cmp.Compare(b.number, a.number)
		}
		return b.updated.Compare(a.updated)
	})
	page(w, r, list, func(p found) any {
		all := p.answer()
		for _, missing := range []string{"head", "base", "draft", "merged", "additions", "deletions"} {
			delete(all, missing)
		}
		all["pull_request"] = map[string]any{"draft": p.draft, "merged": p.merged}
		all["comments"], all["original_author"] = len(p.comments), p.odd["original_author"]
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
			{number: 4, state: "open", updated: time.Now().Add(-2 * time.Hour), title: "The same branch again", from: "topic", source: 1, head: "t1", base: "m3", odd: map[string]any{"original_author": "trudy"}},
			{number: 5, state: "open", updated: time.Now().Add(-3 * time.Hour), title: "Into a branch that is gone", from: "agents/fixer/tide", source: 77, head: "f1", into: "release-1"},
			{number: 6, state: "open", updated: time.Now().Add(-4 * time.Hour), title: "From a branch that is gone", from: "refs/pull/6/head", source: 77, head: "f1", base: "m3"},
			{number: 1, state: "closed", merged: true, updated: time.Now(), title: "Do it", from: "done", source: 1, head: "d1", base: "m1"}}
		began := c.commits["q1"] // amended long after its author began, so the forge's list has an old date
		began.began, began.author = began.at.AddDate(0, -9, 0), "the agent fixer"
		c.commits["q1"] = began
	})
	body := s.want(t, a, "/repositories/1", 200)
	want := []string{
		"A From a copy topic in a copy, by carol 1 commit 3 commits behind main See draft #3",
		"B A &lt;i&gt;topic&lt;/i&gt; topic , by carol 1 commit +7 −0 Up to date with main Review #2",
		"C The same branch again topic , by “trudy” on another server 1 commit Up to date with main Review #4",
		"D Into a branch that is gone agents/fixer/tide in a copy, by carol 1 commit release-1 is gone Review #5",
		"E From a branch that is gone by carol 1 commit 3 commits behind main Review #6",
		"F A strange name a b/c?d , last commit by “the agent fixer” 1 commit Up to date with main Compare a b/c?d and open a pull request",
		"G Count the &lt;b&gt;waves&lt;/b&gt; agents/fixer/tide , by the agent fixer 2 commits 1 commit behind main Compare agents/fixer/tide and open a pull request",
		"H Left behind agents/gone/old , last commit by “carol” 1 commit 1 commit behind main Compare agents/gone/old and open a pull request",
	}
	got := rows(strings.ReplaceAll(body, "couldn't", "couldn&#39;t"))
	if !slices.Equal(got, want) {
		t.Errorf("open work:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, part := range []string{
		`<a class="button plain" href="/repositories/1/pulls">`, `/compare/main...a%20b/c%3Fd"`, `git clone ` + s.forge.URL + `/owner/repo.git`,
		`>Say more</a>`, `>Do it</a>`, `>Begin</a>`, "See all 4", `<g class="open active" data-track="G">`, `<g class="open" data-track="H">`, ">Let one in</a>"} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %s", part)
		}
	}
	for _, part := range []string{"Merged long ago", "NaN", "shows ten at most", "missing here", "Everything is merged", "/owner/repo/issues"} {
		if strings.Contains(body, part) {
			t.Errorf("the page has %q", part)
		}
	}
	if n := strings.Count(body, `class="end"`); n != 2*8 {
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
	s := newServer(t)
	hurry := func(t *testing.T) { // but not so much that a busy computer can't do it
		longest := web.LongestLook
		web.LongestLook = 3 * time.Second
		t.Cleanup(func() { web.LongestLook = longest })
	}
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
	const letters = "a letter is work in this list"
	const good, bad = "Good good , last commit by “carol” 1 commit Up to date with main Compare good and open a pull request", "Odd odd , last commit by “carol” 1 commit Up to date with main Compare odd and open a pull request"
	for name, c := range map[string]struct {
		change func(c *content)
		rows   []string
		has    string
		lacks  string
	}{
		"nothing (control)":       {func(*content) {}, []string{"A " + question, "B " + good, "C " + bad}, "Go on", "couldn't read"},
		"a pull request's commit": {odd("p1"), []string{unread, "A " + good, "B " + bad}, "Go on", "missing here"},
		"a branch's commit":       {odd("o1"), []string{"A " + question, "B " + good}, "One branch or pull request is missing here", "Everything is merged"},
		"too much about one": {func(c *content) {
			one := c.commits["o1"]
			one.parents = append(one.parents, slices.Repeat([]string{strings.Repeat("a", 30<<10)}, 80)...)
			c.commits["o1"] = one
		}, []string{"A " + question, "B " + good, "odd odd 1 commit Up to date with main Compare odd and open a pull request"}, "Go on", "couldn't read"},
		"the main line": {odd("m2"), []string{unread, good, bad}, "Look at it in the forge", "<svg class=\"tracks"},
		"the only work": {func(c *content) {
			odd("o1")(c)
			c.pulls = nil
			delete(c.refs, "refs/heads/good")
		}, nil, "One branch or pull request is missing here", "Everything is merged"},
		"no main line": {func(c *content) { delete(c.refs, "refs/heads/main") }, []string{"A question x in a copy, by carol"}, "2 branches or pull requests are missing here", "Everything is merged"},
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
			if strings.Contains(body, letters) != strings.Contains(body, `class="end"`) {
				t.Errorf("the explanation of the letters: %s", body)
			}
			if !strings.Contains(body, c.has) || strings.Contains(body, c.lacks) {
				t.Errorf("the page should have %q, and not %q: %s", c.has, c.lacks, body)
			}
		})
	}
	for name, c := range map[string]struct {
		paths []string
		rows  int
		has   string
	}{
		"the branches":                      {[]string{"/branches"}, 1, "read the branches, so there may be more"},
		"the pull requests":                 {[]string{"/issues"}, 2, "read the pull requests, so there may be more"},
		"both":                              {[]string{"/branches", "/issues"}, 0, "read the branches and the pull requests, so there may be more"},
		"what a pull request asks for":      {[]string{"/pulls/1"}, 3, "Their titles are here"},
		"one that may have merged a branch": {[]string{"/pulls/main/good"}, 3, "Some of this may be merged already"},
		"all commits, and what a pull request asks for": {[]string{"/pulls/1", "/repo-1/commits"}, 1, "Their titles are here"},
	} {
		t.Run(name, func(t *testing.T) {
			fill(func(content *content) {
				s.forge.refuse = func(call string) bool {
					return slices.ContainsFunc(c.paths, func(path string) bool { return strings.HasSuffix(call, path) })
				}
			})
			body := s.want(t, a, "/repositories/1", 200)
			if len(rows(body)) != c.rows || !strings.Contains(body, c.has) || strings.Contains(body, "Everything is merged") || strings.Contains(body, "shows ten at most") {
				t.Errorf("without %s, %d rows, want %d: %s", name, len(rows(body)), c.rows, body)
			}
		})
	}
	for name, paths := range map[string][]string{"control": nil, "the branches": {"/branches"}, "the pull requests": {"/issues"}} {
		t.Run("nothing open, without "+name, func(t *testing.T) {
			fill(func(content *content) {
				content.pulls, content.refs = nil, map[string]string{"refs/heads/main": "m2"}
				s.forge.refuse = func(call string) bool {
					return slices.ContainsFunc(paths, func(path string) bool { return strings.HasSuffix(call, path) })
				}
			})
			if body := s.want(t, a, "/repositories/1", 200); strings.Contains(body, "Everything is merged") != (paths == nil) {
				t.Errorf("= %s", body)
			}
		})
	}
	t.Run("titles only, and one that says too much", func(t *testing.T) {
		fill(func(c *content) {
			delete(c.refs, "refs/heads/odd")
			delete(c.refs, "refs/heads/good")
			c.pulls = append(c.pulls, pull{number: 2, state: "open", updated: time.Now(), title: "Too much", long: true})
			c.pulls[0].draft = true
			s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/pulls/1") }
		})
		body := s.want(t, a, "/repositories/1", 200)
		if got := rows(body); len(got) != 1 || !strings.HasSuffix(got[0], "See draft #1") || !strings.Contains(body, "One branch or pull request is missing here") || !strings.Contains(body, "Their titles are here") {
			t.Errorf("= %s", body)
		}
		s.forge.set(func() { s.forge.content[1].pulls = s.forge.content[1].pulls[1:] })
		if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 0 || strings.Contains(body, "Their titles are here") || strings.Contains(body, "Everything is merged") {
			t.Errorf("without any title: %s", body)
		}
		s.forge.set(func() { s.forge.content[1].pulls = nil })
		if body := s.want(t, a, "/repositories/1", 200); strings.Contains(body, "Their titles are here") || !strings.Contains(body, "Everything is merged") {
			t.Errorf("without any pull request: %s", body)
		}
	})
	t.Run("nobody may see the pull requests for a moment", func(t *testing.T) { // that is no answer to whether there are any
		fill(func(*content) {
			s.forge.refuse = nil
			s.forge.forbid = func(call string) bool {
				return strings.HasSuffix(call, "/repo-1/issues")
			}
		})
		defer s.forge.set(func() { s.forge.forbid = nil })
		if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, "read the pull requests, so there may be more") || strings.Contains(body, "You can't see the pull requests") {
			t.Errorf("= %s", body)
		}
	})
	t.Run("nothing but one that says too much", func(t *testing.T) {
		fill(func(c *content) {
			delete(c.refs, "refs/heads/odd")
			delete(c.refs, "refs/heads/good")
			c.pulls[0].long = true
		})
		if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 0 || !strings.Contains(body, "One branch or pull request is missing here") || strings.Contains(body, "Everything is merged") {
			t.Errorf("= %s", body)
		}
	})
	// The forge compares two branches for each pull request, and a large change takes it seconds.
	for _, path := range []string{"/pulls/1", "/pulls/main/good"} {
		t.Run("a slow answer to "+path, func(t *testing.T) {
			hurry(t)
			slow := make(chan struct{})
			fill(func(*content) {
				s.forge.refuse = func(call string) bool {
					if strings.HasSuffix(call, path) {
						<-slow
					}
					return false
				}
			})
			got := rows(s.want(t, a, "/repositories/1", 200))
			close(slow)
			want := []string{"A question by carol Giteon couldn't read its commits Review #1", "A " + strings.Split(good, " Compare")[0], "B " + strings.Split(bad, " Compare")[0]}
			if path != "/pulls/1" { // one of them can be in the list already then, and nobody should open another
				want = []string{"A " + question, "B " + good, "C " + bad}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%q, want %q", got, want)
			}
		})
	}
	t.Run("long texts on the main line", func(t *testing.T) {
		commits := []string{"m1 - Begin"}
		for i := 2; i <= 20; i++ {
			commits = append(commits, fmt.Sprintf("m%d m%d Number %d %s", i, i-1, i, strings.Repeat("x", 40<<10)))
		}
		s.history(1, map[string]string{"main": "m20"}, commits...)
		if body := s.want(t, a, "/repositories/1", 200); strings.Count(body, ">Number ") != 8 || !strings.Contains(body, "See all 20") || !strings.Contains(body, `<svg class="tracks`) {
			t.Errorf("= %s", body)
		}
	})
	t.Run("slow answers", func(t *testing.T) {
		hurry(t)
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
		if took := time.Since(start); took > 10*time.Second || !strings.Contains(body, "2 branches or pull requests are missing here") || !strings.HasPrefix(rows(body)[0], unread) {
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
	if body := s.want(t, a, "/repositories/1", 200); strings.Contains(body, "Everything is merged") || !strings.Contains(body, "shows ten at most") {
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
	const more = "shows ten at most"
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

	// Somebody has closed this one without merging it.
	s.history(1, map[string]string{"main": "m1", "refused": "r1"}, "m1 - Begin", "r1 m1 Not like this")
	s.forge.set(func() {
		c := s.forge.content[1]
		c.pulls = []pull{{number: 1, state: "closed", from: "refused", source: 1, base: "m1"}}
		c.refs["refs/pull/1/head"] = "r1"
	})
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 1 || !strings.HasPrefix(got[0], "A Not like this") {
		t.Errorf("the branch of a refused pull request: %q", got)
	}

	// The dates of commits are what their authors write. They don't hide what waits for a decision.
	refs, commits = map[string]string{"main": "m1"}, []string{"m1 - Begin", "p1 m1 Asked for"}
	for i := range 11 {
		refs[fmt.Sprintf("b%d", i)] = fmt.Sprintf("c%d", i)
		commits = append(commits, fmt.Sprintf("c%d m1 Number %d", i, i))
	}
	s.history(1, refs, commits...)
	s.forge.set(func() {
		c := s.forge.content[1]
		for i := range 11 {
			one := c.commits[fmt.Sprintf("c%d", i)]
			one.at = time.Now().AddDate(50, 0, 0)
			c.commits[fmt.Sprintf("c%d", i)] = one
		}
		c.pulls = []pull{{number: 1, state: "open", updated: time.Now(), title: "A question", from: "x", source: 77, head: "p1", base: "m1"}}
	})
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 10 || !strings.HasPrefix(got[0], "A A question") {
		t.Errorf("a pull request, and branches from the future: %q", got)
	}

	// Bob may read the code, and not see the pull requests. The forge says that they aren't there.
	s.history(1, map[string]string{"main": "m1"}, "m1 - Begin", "p1 m1 Asked for")
	s.forge.set(func() {
		s.forge.members[1] = []int64{alice, bob}
		s.forge.content[1].blind = bob
		s.forge.content[1].pulls = []pull{{number: 1, state: "open", updated: time.Now(), title: "A question", from: "x", source: 77, head: "p1", base: "m1"}}
	})
	if body := s.want(t, b, "/repositories/1", 200); strings.Contains(body, "Everything is merged") || !strings.Contains(body, "see the pull requests of this repository") {
		t.Errorf("Bob is told that nothing is open: %s", body)
	}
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
	s.history(1, map[string]string{"x#1": "m1", "y#2": "y1"}, "m1 - Begin", "y1 m1 More")
	if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, `/compare/x%231...y%232"`) {
		t.Errorf("the address for comparing: %s", body)
	}
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits["m1"] = commit{message: "Begin", odd: true}
	})
	if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, `/commits/branch/x%231"`) {
		t.Errorf("the address of a history that Giteon can't read: %s", body)
	}
	// Without pull requests, there is no use in comparing.
	s.forge.set(func() { s.forge.content[1].noPulls = true })
	if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 1 || strings.Contains(body, "/compare/") || strings.Contains(body, "/pulls") {
		t.Errorf("without pull requests: %s", body)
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
			if strings.HasSuffix(call, "repo-1/branches") || strings.HasSuffix(call, "repo-1/issues") {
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
	for range 2 * 3 { // nobody reads LongestLook any more until they go on
		<-waiting
	}
	longest := web.LongestLook
	web.LongestLook = 300 * time.Millisecond
	defer func() { web.LongestLook = longest }()
	res, body := s.request(t, a, "GET", "/repositories/1")
	if res.StatusCode != 429 || res.Header.Get("Retry-After") == "" || !strings.Contains(body, "Too many pages at once") || !strings.Contains(body, `href="/repositories/1"`) {
		t.Errorf("a fourth page of Alice = %d %s", res.StatusCode, body)
	}
	if _, body := s.request(t, a, "GET", "/repositories/1/files/a%20b?at=c%26d"); !strings.Contains(body, `href="/repositories/1/files/a%20b?at=c%26d"`) {
		t.Errorf("to try a page of a file again, Alice gets %s", body)
	}
	// A form would lead to an address that only takes forms.
	res, body = s.request(t, a, "POST", "/repositories/1/tasks/7/give")
	if res.StatusCode != 429 || !strings.Contains(body, `href="/repositories/1/tasks/7"`) {
		t.Errorf("after a form, Alice gets %d %s", res.StatusCode, body)
	}
	s.want(t, b, "/repositories/6", 200)
	web.LongestLook = longest
	pages.Go(func() { s.want(t, a, "/repositories/1", 200) }) // waits for a place, and gets one
	time.Sleep(100 * time.Millisecond)
	close(hold)
	pages.Wait()
}

// When many open pages, each has to wait longer than one page takes. That is slow, but it is no reason to refuse one.
func TestPagesWait(t *testing.T) {
	s := newServer(t)
	a := s.signIn(t, alice)
	s.history(1, map[string]string{"main": "m1"}, "m1 - Begin")
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = 3 * time.Second
	hold, held := make(chan struct{}), make(chan struct{}, 4)
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if call == "GET /api/v1/repositories/1" {
				held <- struct{}{}
				<-hold
			}
			return false
		}
	})
	var pages sync.WaitGroup
	defer pages.Wait()
	for range 3 { // as many as one person can have at once
		pages.Go(func() { s.want(t, a, "/repositories/1", 200) })
	}
	for range 3 {
		<-held
	}
	pages.Go(func() { s.want(t, a, "/repositories/1", 200) })
	time.Sleep(web.LongestLook / 2)
	if len(held) != 0 {
		t.Error("a fourth page of Alice didn't wait")
	}
	close(hold)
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
	// Giteon doesn't lead there by itself, because that would go in a circle if the forge refuses the new tokens too.
	if res, body := s.request(t, c, "GET", "/repositories/1"); res.StatusCode != 401 || !strings.Contains(body, `href="/auth/login"`) {
		t.Errorf("a sign-in that ended = %d: %s", res.StatusCode, body)
	}
	s.forge.set(func() { s.forge.refuse = nil })
	back, _ := url.Parse(s.start(t, c, alice))
	back.RawQuery = url.Values{"state": back.Query()["state"], "error": {"access_denied"}}.Encode()
	if res, body := s.request(t, c, "GET", back.String()); res.StatusCode != 403 {
		t.Errorf("a sign-in that Alice declines = %d: %s", res.StatusCode, body)
	}
	if res, _ := s.request(t, c, "GET", s.start(t, c, alice)); res.Header.Get("Location") != "/repositories/1" {
		t.Errorf("the next try leads to %q", res.Header.Get("Location"))
	}

	// Nobody can use this to send people elsewhere.
	for _, value := range []string{"//evil.example", "https://evil.example", "1/../../evil", "-1", "0", "", "1/files/../../../evil", "1/files/%2e%2e/%2e%2e/evil", "1/commits/%252e%252e/%252e%252e/%252e%252e/evil", "1/other", "1/files%0d%0aX-Evil:1", "1/files evil", "1.2", "%zz", "1/files/%23/a", "1/files/%5c%5cevil.example", "1/files?%5c%5cevil.example"} {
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

	// Nor can anybody work in an archived repository.
	s.forge.set(func() { s.forge.members[3] = []int64{bob, alice} })
	page, first := s.want(t, b, "/repositories/3", 200), s.want(t, b, "/", 200)
	if !strings.Contains(page, "by the agent helper") || !strings.Contains(page, "/compare/") || !strings.Contains(page, `/issues"`) || strings.Contains(page, "archived") || !strings.Contains(first, "</span>helper</a>") {
		t.Errorf("control: it isn't archived: %s", page)
	}
	s.forge.set(func() { s.forge.archived = 3 })
	page, first = s.want(t, b, "/repositories/3", 200), s.want(t, b, "/", 200)
	if len(rows(page)) != 1 || strings.Contains(page, "by the agent helper") || strings.Contains(page, "/compare/") || strings.Contains(page, `href="/agents">Let`) || !strings.Contains(page, "It is archived") || strings.Contains(first, "</span>helper</a>") {
		t.Errorf("an archived repository: %s", page)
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
	if !strings.Contains(body, "shows ten at most") {
		t.Error("the page doesn't say that there is more")
	}
	if n := asked.Load(); n > 40 {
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
	s.forge.set(func() { s.forge.content[4].pulls[0].odd = map[string]any{"original_author": "trudy"} })
	if got, want := waiting(b), strings.Replace(in("In four", 4), "carol", "“trudy” on another server", 1); got != want {
		t.Errorf("Bob sees\n%s\nwant\n%s", got, want)
	}
	s.forge.set(func() {
		for n := range int64(9) {
			s.forge.content[4].pulls = append(s.forge.content[4].pulls, pull{number: 50 + n, state: "open", updated: at.Add(time.Duration(n) * time.Minute), title: "Another"})
		}
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 5 || !strings.HasSuffix(rows(body)[0], "#58") || !strings.Contains(body, "There may be more") {
		t.Errorf("of ten, Bob sees %s", body)
	}

	// Others can fill the forge's list with what Bob may not decide about.
	s.forge.set(func() {
		s.forge.content[4].pulls = s.forge.content[4].pulls[:1]
		for n := range int64(49) {
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: 100 + n, state: "open", updated: at.Add(time.Hour), title: "Noise"})
		}
		s.forge.content[1].pulls = s.forge.content[1].pulls[3:]
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 1 || strings.Contains(body, "may be") {
		t.Errorf("control: with 49 others, Bob sees %s", body)
	}
	s.forge.set(func() {
		s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: 200, state: "open", updated: at.Add(time.Hour), title: "Noise"})
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 0 || !strings.Contains(body, "There may be others") {
		t.Errorf("with 50 others, Bob sees %s", body)
	}

	// The forge can say too much about one.
	const others = "There may be others"
	s.forge.set(func() {
		s.forge.content[1].pulls = nil
		s.forge.content[4].pulls = []pull{{number: 1, state: "open", updated: at, title: "Too much", long: true}}
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 0 || !strings.Contains(body, others) {
		t.Errorf("with one that says too much, Bob sees %s", body)
	}
	s.forge.set(func() { s.forge.content[4].pulls = nil })
	if body := s.want(t, b, "/", 200); strings.Contains(body, "Waiting for a decision") {
		t.Errorf("control: nothing waits any more: %s", body)
	}

	// Giteon reads 50 repositories. It can't tell whether Bob may write in the others.
	s.forge.set(func() {
		for id := range int64(60) {
			s.forge.members[100+id] = []int64{bob}
		}
		s.forge.content[159] = &content{refs: map[string]string{}, pulls: []pull{{number: 1, state: "open", updated: at, title: "Far away"}}}
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 0 || !strings.Contains(body, others) {
		t.Errorf("one waits in a repository that Giteon hasn't read: %s", body)
	}
	members := s.forge.members
	s.forge.set(func() { // nor if he may not write in any of the 50
		s.forge.members = map[int64][]int64{}
		for id := range int64(60) {
			s.forge.members[100+id] = []int64{alice, bob}
		}
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 0 || !strings.Contains(body, others) {
		t.Errorf("he may only read the 50 that Giteon has read: %s", body)
	}
	s.forge.set(func() {
		s.forge.members = members
		s.forge.content[120] = s.forge.content[159]
		delete(s.forge.content, 159)
	})
	if body := s.want(t, b, "/", 200); len(rows(body)) != 1 || strings.Contains(body, "may be") {
		t.Errorf("control: one waits in a repository that Giteon has read: %s", body)
	}
	s.forge.set(func() {
		for id := range int64(60) {
			delete(s.forge.members, 100+id)
		}
	})

	// Whatever happens to this list, the rest of the page is there.
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = 600 * time.Millisecond
	slow := make(chan struct{})
	defer close(slow)
	for name, refuse := range map[string]func(){"no answer": func() {}, "a slow answer": func() { <-slow }} {
		s.forge.set(func() {
			s.forge.refuse = func(call string) bool {
				if !strings.HasSuffix(call, "/issues/search") {
					return false
				}
				refuse()
				return true
			}
		})
		start := time.Now()
		if body := s.want(t, b, "/", 200); !strings.Contains(body, "read them. You can see them in the forge") || !strings.Contains(body, "repo-4") || time.Since(start) > 5*time.Second {
			t.Errorf("%s, after %v: %s", name, time.Since(start), body)
		}
	}

	// Unless the forge doesn't know this person any more.
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/issues/search") {
				s.forge.set(func() { clear(s.forge.access) })
			}
			return false
		}
	})
	if body := s.want(t, b, "/", 200); strings.Contains(body, "repo-4") || strings.Contains(body, "read them. You") {
		t.Errorf("a sign-in that ended: %s", body)
	}
}

// oid turns the short names of commits in a list for history into ids as Git has them.
func oid(name string) string { return fmt.Sprintf("%x", sha1.Sum([]byte(name))) }

func withIDs(refs map[string]string, commits []string) (map[string]string, []string) {
	named, list := map[string]string{}, []string{}
	for ref, id := range refs {
		named[ref] = oid(id)
	}
	for _, one := range commits {
		words := strings.SplitN(one, " ", 3)
		if words[1] != "-" {
			words[1] = oid(words[1])
		}
		list = append(list, oid(words[0])+" "+words[1]+" "+words[2])
	}
	return named, list
}

// Giteon remembers what the forge has said about commits, because that doesn't change. Everything else it asks again.
func TestWhatGiteonRemembers(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	refs, commits := map[string]string{"main": "m2"}, []string{"m1 - Begin", "m2 m1 Go on"}
	for i := range 10 {
		refs[fmt.Sprintf("b%d", i)] = fmt.Sprintf("c%d", i)
		commits = append(commits, fmt.Sprintf("c%d m1 Number %d", i, i))
	}
	refs, commits = withIDs(refs, commits)
	s.history(1, refs, commits...)
	var mu sync.Mutex
	asked := map[string]int{}
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			mu.Lock()
			defer mu.Unlock()
			asked[call[strings.LastIndex(call, "/")+1:]]++
			return false
		}
	})
	look := func(c *http.Client, path string) (body string, commits, merges int) {
		t.Helper()
		mu.Lock()
		clear(asked)
		mu.Unlock()
		body = s.want(t, c, path, 200)
		mu.Lock()
		defer mu.Unlock()
		for name, n := range asked {
			if name == "commits" {
				commits = n
			} else if strings.HasPrefix(name, "b") && name != "branches" {
				merges += n
			}
		}
		return body, commits, merges
	}
	first, n, merges := look(a, "/repositories/1")
	if len(rows(first)) != 10 || n != 1+2*10 || merges != 10 {
		t.Fatalf("control: the first page asks %d times for commits and %d times for merges: %q", n, merges, rows(first))
	}
	again, n, merges := look(a, "/repositories/1")
	if again != first || n != 0 || merges != 0 {
		t.Errorf("the same page again asks %d times for commits and %d times for merges, and is the same: %t", n, merges, again == first)
	}

	// The memory is for all people, so it must not say anything to those who may not see the repository.
	if body := s.want(t, b, "/repositories/1", 404); strings.Contains(body, "Number") {
		t.Errorf("Bob may not see it: %s", body)
	}
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	if body, n, _ := look(b, "/repositories/1"); len(rows(body)) != 10 || n != 0 {
		t.Errorf("control: Bob may see it now, and Giteon asks %d times for commits: %q", n, rows(body))
	}
	s.forge.set(func() { s.forge.members[1] = []int64{alice} })
	s.want(t, b, "/repositories/1", 404)

	// Something new is there at once.
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits[oid("d1")] = commit{parents: []string{oid("c3")}, message: "One more", author: "carol", at: time.Now()}
		c.refs["refs/heads/b3"] = oid("d1")
	})
	body, n, _ := look(a, "/repositories/1")
	if got := rows(body); !strings.HasPrefix(got[0], "A One more b3 , last commit by “carol” 2 commits 1 commit behind main") || n != 2 {
		t.Errorf("after a push, Giteon asks %d times for commits: %q", n, got)
	}

	// The forge says a moment after a merge that it was one. Until then, Giteon must not get used to the first answer.
	merge := func(number int64, branch, id string) {
		s.forge.set(func() {
			c := s.forge.content[1]
			c.pulls = append(c.pulls, pull{number: number, state: "closed", merged: true, from: branch, source: 1})
			c.refs[fmt.Sprintf("refs/pull/%d/head", number)] = id
		})
	}
	merge(1, "b3", oid("d1"))
	if body, _, _ := look(a, "/repositories/1"); !strings.Contains(body, "One more") {
		t.Error("control: Giteon asks again after a while only")
	}
	defer func(d time.Duration) { web.MergeAgain = d }(web.MergeAgain)
	web.MergeAgain = 0
	merge(2, "b4", oid("c4")) // of this, Giteon hears because of the new commit on the main line
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits[oid("m3")] = commit{parents: []string{oid("m2")}, message: "Both", at: time.Now()}
		c.refs["refs/heads/main"] = oid("m3")
	})
	body, _, merges = look(a, "/repositories/1")
	if got := rows(body); len(got) != 8 || strings.Contains(strings.Join(got, "\n"), "One more") || merges != 10 {
		t.Errorf("after two merges, Giteon asks %d times for merges: %q", merges, got)
	}
	if _, _, merges = look(a, "/repositories/1"); merges != 8 { // what is merged stays so
		t.Errorf("and then %d times", merges)
	}
	s.forge.set(func() { // but not what somebody adds to it
		c := s.forge.content[1]
		c.commits[oid("e1")] = commit{parents: []string{oid("c4")}, message: "Not merged", author: "carol", at: time.Now()}
		c.refs["refs/heads/b4"] = oid("e1")
		copied := *c // and in a copy of the repository, nobody has merged anything
		copied.pulls = nil
		s.forge.content[3], s.forge.members[3] = &copied, []int64{alice}
	})
	if got := rows(s.want(t, a, "/repositories/1", 200)); len(got) != 9 || !strings.HasPrefix(got[0], "A Not merged") {
		t.Errorf("somebody goes on after the merge: %q", got)
	}
	if got := rows(s.want(t, a, "/repositories/3", 200)); len(got) != 10 {
		t.Errorf("in a copy: %q", got)
	}
}

// Four branches fill all places in which Giteon asks. If the forge is slow with them, the others are still there.
func TestSlowBranchesDontHideOthers(t *testing.T) {
	s := newServer(t)
	a := s.signIn(t, alice)
	refs, commits := map[string]string{"main": "m1"}, []string{"m1 - Begin"}
	for i := range 9 {
		refs[fmt.Sprintf("b%d", i)] = fmt.Sprintf("c%d", i)
		commits = append(commits, fmt.Sprintf("c%d m1 Number %d", i, i))
	}
	s.history(1, refs, commits...)
	const note = "Some of this may be merged already"
	if body := s.want(t, a, "/repositories/1", 200); len(rows(body)) != 9 || strings.Contains(body, note) {
		t.Errorf("control: %s", body)
	}
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = 3 * time.Second
	slow := make(chan struct{})
	defer close(slow)
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if n, found := strings.CutPrefix(call, "GET /api/v1/repos/owner/repo-1/pulls/main/b"); found && n >= "5" {
				<-slow
			}
			return false
		}
	})
	body := s.want(t, a, "/repositories/1", 200)
	if got := rows(body); len(got) != 9 || !strings.HasPrefix(got[8], "I Number 0 ") || !strings.Contains(body, note) || strings.Contains(body, "missing here") {
		t.Errorf("with four slow ones: %q", got)
	}
}

// For what a pull request asks for, the forge has to compare two branches. It does so only after a change.
func TestPullRequestsAreComparedOnce(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	refs, commits := withIDs(map[string]string{"main": "m1", "topic": "t1"}, []string{"m1 - Begin", "t1 m1 First", "f1 m1 In a copy"})
	s.history(1, refs, commits...)
	old := time.Now().Add(-time.Hour)
	s.forge.set(func() {
		s.forge.content[1].pulls = []pull{
			{number: 1, state: "open", updated: old, title: "Right here", from: "topic", source: 1, head: oid("t1"), base: oid("m1"), added: 5},
			{number: 2, state: "open", updated: old.Add(-time.Hour), title: "Elsewhere", from: "x", source: 77, head: oid("f1"), base: oid("m1"), added: 6}}
	})
	var asked atomic.Int64
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/pulls") {
				t.Error("Giteon has asked for the list for which the forge compares everything")
			} else if strings.HasSuffix(call, "/pulls/1") || strings.HasSuffix(call, "/pulls/2") {
				asked.Add(1)
			}
			return false
		}
	})
	look := func(times int64, want ...string) {
		t.Helper()
		asked.Store(0)
		got := rows(s.want(t, a, "/repositories/1", 200))
		if n := asked.Load(); n != times {
			t.Errorf("Giteon asks %d times what a pull request asks for, want %d", n, times)
		}
		if len(got) != len(want) {
			t.Fatalf("%q, want %q", got, want)
		}
		for i := range want {
			if !strings.HasPrefix(got[i], want[i]) {
				t.Errorf("row %d is %q, want %q", i, got[i], want[i])
			}
		}
	}
	const copied = "B Elsewhere x in a copy, by carol 1 commit +6 −0 Up to date with main"
	look(2, "A Right here topic , by carol 1 commit +5 −0", copied)
	look(0, "A Right here topic , by carol 1 commit +5 −0", copied)

	// Somebody pushes, and the forge writes down a moment later that the pull request has changed.
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits[oid("t2")] = commit{parents: []string{oid("t1")}, message: "Second", at: time.Now()}
		c.refs["refs/heads/topic"] = oid("t2")
	})
	look(0, "A Right here topic , by carol 2 commits", copied)
	change := func(updated time.Time) {
		s.forge.set(func() {
			c := s.forge.content[1]
			c.pulls[0].updated, c.pulls[0].head, c.pulls[0].added = updated, oid("t2"), c.pulls[0].added+4
		})
	}
	change(old.Add(time.Minute))
	look(1, "A Right here topic , by carol 2 commits +9 −0", copied)
	look(0, "A Right here topic , by carol 2 commits +9 −0", copied)

	// The forge counts in seconds. So something can change twice, and look as if it had changed once.
	now := time.Now().Truncate(time.Second)
	change(now)
	look(1, "A Right here topic , by carol 2 commits +13 −0", copied)
	change(now)
	look(0, "A Right here topic , by carol 2 commits +13 −0", copied)
	defer func(d time.Duration) { web.AskedAgain = d }(web.AskedAgain)
	web.AskedAgain = 0
	s.forge.set(func() { s.forge.content[1].pulls[0].updated = now.Add(time.Second) })
	look(1, "A Right here topic , by carol 2 commits +17 −0", copied)
	change(now.Add(time.Second))
	look(1, "A Right here topic , by carol 2 commits +21 −0", copied)

	// What Giteon remembers is for those who may see the pull requests.
	s.forge.set(func() {
		s.forge.members[1] = []int64{alice, bob}
		s.forge.content[1].blind = bob
	})
	if body := s.want(t, b, "/repositories/1", 200); strings.Contains(body, "Right here") || strings.Contains(body, "Elsewhere") || !strings.Contains(body, "Second") {
		t.Errorf("Bob may not see the pull requests: %s", body)
	}
	s.forge.set(func() { s.forge.content[1].blind = 0 })
	if body := s.want(t, b, "/repositories/1", 200); !strings.Contains(body, "Right here") || !strings.Contains(body, "Elsewhere") {
		t.Errorf("control: Bob may see them: %s", body)
	}

	// Another repository can have one with the same number that changed in the same moment.
	s.history(2, refs, commits...)
	s.forge.set(func() {
		s.forge.content[2].pulls = []pull{{number: 2, state: "open", updated: s.forge.content[1].pulls[1].updated, title: "Next door", from: "topic", source: 2, head: oid("t1"), base: oid("m1"), added: 3}}
	})
	if got := rows(s.want(t, a, "/repositories/2", 200)); len(got) != 1 || !strings.HasPrefix(got[0], "A Next door topic , by carol 1 commit +3 −0") {
		t.Errorf("the same number in another repository: %q", got)
	}
}

// Whether a branch was merged is remembered for those who may see pull requests. If the forge doesn't say in time whether
// somebody may, Giteon neither shows them what it knows nor believes what the forge says to them.
func TestMergesAreForThoseWhoSeePullRequests(t *testing.T) {
	for _, first := range []string{"Alice", "Bob"} {
		t.Run(first+" comes first", func(t *testing.T) {
			s := newServer(t)
			a, b := s.signIn(t, alice), s.signIn(t, bob)
			refs, commits := withIDs(map[string]string{"main": "m2", "squashed": "s1"}, []string{"m1 - Begin", "s1 m1 One", "m2 m1 One (#1)"})
			s.history(1, refs, commits...)
			s.forge.set(func() {
				s.forge.members[1] = []int64{alice, bob}
				c := s.forge.content[1]
				c.blind, c.pulls = bob, []pull{{number: 1, state: "closed", merged: true, from: "squashed", source: 1, base: oid("m1")}}
				c.refs["refs/pull/1/head"] = oid("s1")
			})
			seen := func() {
				t.Helper()
				if body := s.want(t, a, "/repositories/1", 200); !strings.Contains(body, "Everything is merged") {
					t.Errorf("Alice sees %q", rows(body))
				}
			}
			if first == "Alice" {
				seen()
			}
			s.forge.set(func() { s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/repo-1/issues") } })
			if body := s.want(t, b, "/repositories/1", 200); len(rows(body)) != 1 || !strings.Contains(body, "read the pull requests, so there may be more") {
				t.Errorf("Bob learns that the branch was merged: %s", body)
			}
			s.forge.set(func() { s.forge.refuse = nil })
			seen()
		})
	}
}
