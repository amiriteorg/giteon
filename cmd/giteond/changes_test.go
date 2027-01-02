package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/changes"
	"github.com/amiriteorg/giteon/internal/forge"
)

const (
	reader      = 99 // Giteon's own account
	readerToken = "reader-token-8c1e"
)

// content is what the fake forge has in a repository.
type content struct {
	refs  map[string]string
	pulls []pull
	hooks []map[string]any
	calls int // how often somebody asked for the refs
	// Somebody has switched pull requests off, or the repository is a mirror.
	noPulls bool
	// This page of the pull requests can't be read, and how often somebody has tried.
	failPage string
	failed   int
	commits  map[string]commit
	blind    int64 // this person may not see the pull requests
	tracker  bool  // the issues are on another website
	issues   []issue
	diffs    map[string]string // what a pull request with this last commit changes
	needs    int               // so many have to approve what goes into a branch
	unmerged string            // why the forge refuses to merge
	lost     bool              // it merges or opens something, and nobody gets the answer
	style    string            // how it merges, if not with a merge commit
	trees    map[string][]treeEntry
	blobs    map[string]string
}

// elsewhere is what the forge says about another website with the issues.
func (c *content) elsewhere() map[string]string {
	if c == nil || !c.tracker {
		return nil
	}
	return map[string]string{"external_tracker_url": "https://tracker.example"}
}

type issue struct {
	number             int64
	title, text, state string
	by                 int64  // who has opened it: Carol, if not set
	before             string // who has opened it on another server
	opened             time.Time
	locked             bool // somebody has closed it to others
	comments           []map[string]any
	events             []map[string]any // what else has happened, such as that somebody closed it
	needs              int64            // another one that has to be closed first
}

// ours returns the hooks that send messages to Giteon.
func (c *content) ours() (hooks []map[string]any) {
	for _, h := range c.hooks {
		if strings.Contains(h["url"].(string), "/internal/") {
			hooks = append(hooks, h)
		}
	}
	return hooks
}

// empty is what Forgejo calls a repository without a branch. It can still have tags.
func (c *content) empty() bool {
	return c == nil || !slices.ContainsFunc(slices.Collect(maps.Keys(c.refs)), func(name string) bool { return strings.HasPrefix(name, "refs/heads/") })
}

type pull struct {
	number  int64
	state   string
	merged  bool
	updated time.Time
	text    string
	long    bool // the answer about it is too long, however short each text in it is
	draft   bool

	added, removed, files int
	broken                func(diff string) string // the forge sends this instead

	title, from, head, base string // the last two are commits
	into                    string // main, if not set
	source                  int64  // the repository of the branch from
	by                      int64  // who has opened it: Carol, if not set

	live               bool // it follows its branches
	conflicts          bool
	mergeBase, decided string // the latter is who merged it
	reviews, comments  []map[string]any
	opened, closed     time.Time

	// The forge isn't done with the last push: its copy of the branch, and where it believes that the work begins.
	lateHead, lateBase string
	odd                map[string]any // what the forge says about the issue that it is too, instead of the truth
}

// follow brings a pull request up to date with its branches.
func (c *content) follow(p *pull) {
	if !p.live || p.state != "open" {
		return
	}
	p.head, p.base = c.refs["refs/heads/"+p.from], c.refs["refs/heads/"+cmp.Or(p.into, "main")]
	p.files, p.added, p.removed = numbers(c.diffs[p.head])
	theirs := c.from(p.base)
	for id := range c.from(p.head) {
		if theirs[id] && (p.mergeBase == "" || !theirs[p.mergeBase] || c.commits[id].at.After(c.commits[p.mergeBase].at)) {
			p.mergeBase = id
		}
	}
}

// numbers is how the forge counts what a change does. If a file becomes something else, as a link, Git says that as two.
func numbers(diff string) (files, added, removed int) {
	names := map[string]bool{}
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			names[line] = true
		case strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "--- "):
		case line[0] == '+':
			added++
		case line[0] == '-':
			removed++
		}
	}
	return len(names), added, removed
}

func (p pull) answer() map[string]any {
	var closed, by any
	if !p.closed.IsZero() {
		closed = p.closed
	}
	if p.merged {
		by = map[string]any{"id": 9, "login": p.decided}
	}
	return map[string]any{"closed_at": closed, "merged_by": by, "created_at": p.opened, "number": p.number, "state": p.state, "merged": p.merged, "updated_at": p.updated, "body": p.text, "labels": tooMuch(p.long),
		"title": p.title, "html_url": fmt.Sprintf("https://forge.example/pulls/%d", p.number), "user": map[string]any{"id": cmp.Or(p.by, 9), "login": "carol"},
		"head": map[string]any{"ref": p.from, "sha": p.head, "repo_id": p.source}, "base": map[string]any{"ref": cmp.Or(p.into, "main"), "sha": p.base},
		"draft": p.draft, "changed_files": p.files, "additions": p.added, "deletions": p.removed, "mergeable": !p.conflicts && !p.draft, "merge_base": cmp.Or(p.lateBase, p.mergeBase)}
}

func (f *fakeForge) registerContent(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/repos/issues/search", f.as(f.search))
	blind := func(r *http.Request, c *content) bool {
		return c.blind != 0 && f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] == c.blind
	}
	in := func(pattern string, write bool, next func(w http.ResponseWriter, r *http.Request, id int64, c *content)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" /api/v1/repos/owner/{name}/"+path, f.as(func(w http.ResponseWriter, r *http.Request, user int64) {
			id, _ := strconv.ParseInt(strings.TrimPrefix(r.PathValue("name"), "repo-"), 10, 64)
			switch {
			case !slices.Contains(f.members[id], user):
				answer(w, 404, map[string]any{"message": "secret detail"})
			case write && f.members[id][0] != user:
				answer(w, 403, map[string]any{"message": "secret detail"})
			default:
				if f.content[id] == nil {
					f.content[id] = &content{refs: map[string]string{}}
				}
				next(w, r, id, f.content[id])
			}
		}))
	}
	in("GET git/refs", false, func(w http.ResponseWriter, _ *http.Request, _ int64, c *content) {
		c.calls++
		if len(c.refs) == 0 {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
		list := []any{}
		for name, id := range c.refs {
			list = append(list, map[string]any{"ref": name, "object": map[string]string{"type": "commit", "sha": id}})
		}
		answer(w, 200, list)
	})
	// There is also a list of pulls, for which Forgejo compares the branches of each. So Giteon must not ask for it.
	in("GET issues", false, func(w http.ResponseWriter, r *http.Request, id int64, c *content) {
		if pulls := r.FormValue("type") == "pulls"; pulls && (c.noPulls || c.empty() || blind(r, c)) || !pulls && (c.tracker || f.repository(id, 0)["has_issues"] != true) {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
		if c.failPage != "" && r.FormValue("page") == c.failPage {
			c.failed++
			w.Header().Set("X-Total-Count", strconv.Itoa(len(c.pulls)))
			answer(w, 502, nil)
			return
		}
		state, sort := r.FormValue("state"), r.FormValue("sort")
		if !slices.Contains([]string{"open", "closed", "all"}, state) || !slices.Contains([]string{"recentupdate", "latest"}, sort) || r.FormValue("type") != "issues" && r.FormValue("type") != "pulls" {
			answer(w, 422, nil)
			return
		}
		if r.FormValue("type") == "issues" {
			some := slices.DeleteFunc(slices.Clone(c.issues), func(i issue) bool { return state != "all" && i.state != state })
			if sort == "latest" {
				slices.SortFunc(some, func(a, b issue) int { return cmp.Compare(b.number, a.number) })
			}
			page(w, r, some, issue.answer)
			return
		}
		f.listed(w, r, map[int64]*content{id: c})
	})
	in("GET branches", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) { c.branches(w, r) })
	in("GET commits", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) { c.history(w, r) })
	in("GET pulls/{base}/{head}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		if blind(r, c) {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
		c.between(w, r)
	})
	in("GET git/refs/pull/{number}/head", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		name := "refs/pull/" + r.PathValue("number") + "/head"
		id := c.refs[name]
		for _, p := range c.pulls {
			if p.live && strconv.FormatInt(p.number, 10) == r.PathValue("number") {
				id = cmp.Or(p.lateHead, p.head)
			}
		}
		answer(w, 200, []any{map[string]any{"ref": name, "object": map[string]string{"sha": id}}})
	})
	in("GET pulls/{number}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		number, diff := strings.CutSuffix(r.PathValue("number"), ".diff")
		for i := range c.pulls {
			if p := &c.pulls[i]; !blind(r, c) && strconv.FormatInt(p.number, 10) == number {
				if c.follow(p); diff {
					text := c.diffs[cmp.Or(p.lateHead, p.head)]
					if p.broken != nil {
						text = p.broken(text)
					}
					_, _ = w.Write([]byte(text))
					return
				}
				answer(w, 200, p.answer())
				return
			}
		}
		answer(w, 404, map[string]any{"message": "secret detail"})
	})
	f.registerProposals(in, blind)
	f.registerCode(in)
	in("PUT collaborators/{who}", true, func(w http.ResponseWriter, r *http.Request, id int64, _ *content) {
		var body struct{ Permission string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Permission != "read" || r.PathValue("who") != "giteon" {
			answer(w, 422, nil)
			return
		}
		if !slices.Contains(f.members[id], reader) {
			f.members[id] = append(f.members[id], reader)
		}
		w.WriteHeader(204)
	})
	in("DELETE collaborators/{who}", true, func(w http.ResponseWriter, _ *http.Request, id int64, _ *content) {
		f.members[id] = slices.DeleteFunc(f.members[id], func(user int64) bool { return user == reader })
		w.WriteHeader(204)
	})
	in("GET assignees", false, func(w http.ResponseWriter, _ *http.Request, id int64, _ *content) {
		list := []any{}
		for _, user := range f.members[id] {
			if f.writes(id, user) {
				list = append(list, map[string]any{"id": user, "login": f.users[user]})
			}
		}
		answer(w, 200, list)
	})
	in("GET hooks", true, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		page, _ := strconv.Atoi(r.FormValue("page"))
		limit, _ := strconv.Atoi(r.FormValue("limit"))
		page, limit = max(page, 1), min(limit, 50)
		list := []any{} // Forgejo doesn't tell the secret
		for _, h := range c.hooks[min(len(c.hooks), (page-1)*limit):min(len(c.hooks), page*limit)] {
			list = append(list, map[string]any{"id": h["id"], "config": map[string]any{"url": h["url"], "content_type": "json"}})
		}
		answer(w, 200, list)
	})
	in("POST hooks", true, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		var body struct{ Config map[string]string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Config["secret"] == "" {
			answer(w, 422, nil)
			return
		}
		f.consents++ // any new number
		c.hooks = append(c.hooks, map[string]any{"id": f.consents, "url": body.Config["url"], "secret": body.Config["secret"]})
		answer(w, 201, map[string]any{})
	})
	in("DELETE hooks/{hook}", true, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		c.hooks = slices.DeleteFunc(c.hooks, func(h map[string]any) bool { return fmt.Sprint(h["id"]) == r.PathValue("hook") })
		w.WriteHeader(204)
	})
}

// push moves a ref without telling anybody. An empty id deletes it.
func (f *fakeForge) push(repository int64, name, id string) {
	f.set(func() {
		if f.content[repository] == nil {
			f.content[repository] = &content{refs: map[string]string{}}
		}
		if f.content[repository].refs[name] = id; id == "" {
			delete(f.content[repository].refs, name)
		}
	})
}

// message is what the forge sends about a repository.
func (f *fakeForge) message(t *testing.T, repository int64, body string) (address, signature string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	hooks := f.content[repository].ours()
	if len(hooks) != 1 {
		t.Fatalf("the repository has %d hooks", len(hooks))
	}
	h := hooks[0]
	mac := hmac.New(sha256.New, []byte(h["secret"].(string)))
	mac.Write([]byte(body))
	return h["url"].(string), hex.EncodeToString(mac.Sum(nil))
}

func (s *server) send(t *testing.T, address, signature, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", address, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forgejo-Signature", signature)
	res, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func (s *server) tell(t *testing.T, repository int64, body string) {
	t.Helper()
	address, signature := s.forge.message(t, repository, body)
	if status := s.send(t, address, signature, body); status != http.StatusNoContent {
		t.Fatalf("the message = %d", status)
	}
}

// due lets the time for the next look come.
func (s *server) due(t *testing.T) {
	t.Helper()
	s.exec(t, "UPDATE followed SET due_at = now(), hints = hints + 1")
}

func (s *server) follow(t *testing.T, c *http.Client, repository int64) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/repos/%d/following", repository)
	if res, body := s.request(t, c, "PUT", path); res.StatusCode != 200 {
		t.Fatalf("follow = %d %s", res.StatusCode, body)
	}
	s.waitForState(t, c, repository, "following")
	s.quiet(t) // a second look can follow at once, and would see only a part of what the test changes now
}

func (s *server) waitForState(t *testing.T, c *http.Client, repository int64, state string) string {
	t.Helper()
	var body string
	waitFor(t, "the state "+state, func() bool {
		_, body = s.request(t, c, "GET", fmt.Sprintf("/api/v1/repos/%d/following", repository))
		return strings.Contains(body, `"state":"`+state+`"`)
	})
	return body
}

// changes returns everything after a cursor, one line for each.
func (s *server) list(t *testing.T, c *http.Client, repository int64, cursor string) (lines []string, last string) {
	t.Helper()
	for {
		var page struct {
			Changes []struct {
				ID, Kind, Name string
				Before, After  *string
			}
			Cursor string
		}
		if err := json.Unmarshal([]byte(s.want(t, c, fmt.Sprintf("/api/v1/repos/%d/changes?limit=2&after=%s", repository, cursor), 200)), &page); err != nil {
			t.Fatal(err)
		}
		show := func(v *string) string {
			if v == nil {
				return "-"
			}
			return *v
		}
		for _, c := range page.Changes {
			lines = append(lines, c.Name+" "+show(c.Before)+" "+show(c.After))
		}
		if cursor = page.Cursor; len(page.Changes) < 2 {
			return lines, cursor
		}
	}
}

func (s *server) waitForChanges(t *testing.T, c *http.Client, repository int64, want ...string) {
	t.Helper()
	var got []string
	defer func() {
		if t.Failed() {
			t.Logf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}()
	waitFor(t, "the changes", func() bool { got, _ = s.list(t, c, repository, "0"); return len(got) >= len(want) })
	s.quiet(t) // the next look must not find anything else
	if got, _ = s.list(t, c, repository, "0"); !slices.Equal(got, want) {
		t.Error("other changes than expected")
	}
}

// quiet waits until all looks have ended.
func (s *server) quiet(t *testing.T) {
	t.Helper()
	waitFor(t, "the end of all looks", func() bool { return s.count(t, "followed WHERE leased_until IS NOT NULL OR due_at <= now()") == 0 })
}

func (s *server) looks() int { return s.forge.get(func() int { return s.forge.content[1].calls }) }

// Forgejo sends each message once, in any order, and a network can repeat one. Giteon has to end up with the forge's
// state every time.
func TestMessages(t *testing.T) {
	for name, tell := range map[string]func(t *testing.T, s *server){
		"delivered": func(t *testing.T, s *server) { s.tell(t, 1, "second") },
		"twice": func(t *testing.T, s *server) {
			s.tell(t, 1, "second")
			s.quiet(t)
			s.tell(t, 1, "second")
		},
		"in the wrong order": func(t *testing.T, s *server) {
			s.tell(t, 1, "second")
			s.quiet(t)
			s.tell(t, 1, "first")
		},
		"lost": func(t *testing.T, s *server) {
			time.Sleep(3 * time.Second) // longer than the pause between two searches for work
			if n := s.count(t, "changes"); n != 0 {
				t.Errorf("control: %d changes without a message, before the time has come", n)
			}
			s.due(t) // ten minutes later
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			s.forge.push(1, "refs/heads/main", "a1")
			s.forge.push(1, "refs/heads/old", "a1")
			s.forge.push(1, "refs/tags/v1", "a1")
			c := s.signIn(t, alice)
			s.follow(t, c, 1)
			s.forge.push(1, "refs/heads/main", "b2")
			s.forge.push(1, "refs/heads/main", "c3")
			s.forge.push(1, "refs/heads/topic", "b2")
			s.forge.push(1, "refs/heads/old", "")
			tell(t, s)
			s.waitForChanges(t, c, 1, "refs/heads/main a1 c3", "refs/heads/topic - b2", "refs/heads/old a1 -")
		})
	}
}

func TestPullRequests(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.forge.set(func() {
		for n := range int64(120) { // three pages
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: n + 1, state: "open", updated: at.Add(time.Duration(n) * time.Minute)})
		}
	})
	s.follow(t, c, 1)
	if n := s.count(t, "pull_requests"); n != 120 {
		t.Fatalf("%d pull requests after the first look", n)
	}
	s.forge.set(func() {
		p := s.forge.content[1].pulls
		p[2].state, p[2].merged, p[2].updated = "closed", true, at.Add(300*time.Minute)
		p[119].state = "closed" // in the same second as its last change
		s.forge.content[1].refs["refs/heads/main"] = "b2"
		s.forge.content[1].pulls = append(p, pull{number: 121, state: "open", updated: at.Add(301 * time.Minute)})
	})
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "120 open closed", "3 open merged", "121 - open", "refs/heads/main a1 b2")
}

func TestPullRequestsSwitchedOff(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() { s.forge.content[1].noPulls = true })
	s.follow(t, c, 1)
	s.forge.push(1, "refs/heads/main", "b2")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
}

// While the forge is away, giteond keeps trying and says so. Afterwards nothing is missing.
func TestForgeOutage(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	down := func(status int) {
		s.forge.set(func() { s.forge.status = status })
		s.due(t)
	}
	down(502)
	waitFor(t, "a failed look", func() bool { return s.count(t, "followed WHERE failures = 1 AND problem = 'unavailable'") == 1 })
	if n := s.count(t, "followed WHERE due_at BETWEEN now() + interval '5 s' AND now() + interval '12 s'"); n != 1 {
		t.Error("the next try is not in about ten seconds")
	}
	for failures := range 5 {
		s.due(t)
		waitFor(t, "another failed look", func() bool { return s.count(t, fmt.Sprintf("followed WHERE failures > %d", failures+1)) == 1 })
	}
	s.forge.push(1, "refs/heads/main", "b2")
	s.forge.set(func() { s.forge.status = 0 })
	if body := s.waitForState(t, c, 1, "stuck"); !strings.Contains(body, `"problem":"unavailable"`) {
		t.Errorf("no reason: %s", body)
	}
	s.due(t)
	s.waitForState(t, c, 1, "following")
	s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")

	// Somebody takes Giteon's access away.
	s.forge.set(func() { s.forge.members[1] = []int64{alice} })
	s.due(t)
	if body := s.waitForState(t, c, 1, "late"); !strings.Contains(body, `"problem":"not_shared"`) {
		t.Errorf("no reason: %s", body)
	}
	sweep := func(left int, what string) {
		t.Helper()
		if err := s.changes.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := s.count(t, "followed"); n != left {
			t.Errorf("%s: %d repositories are left, want %d", what, n, left)
		}
	}
	s.exec(t, "UPDATE followed SET checked_at = now() - interval '29 days'")
	sweep(1, "not shared for 29 days")
	s.stop() // or it would look again
	s.exec(t, "UPDATE followed SET checked_at = now() - interval '31 days', due_at = now() - interval '1 minute'")
	sweep(1, "giteond was away for a month")
	s.exec(t, "UPDATE followed SET due_at = now() + interval '1 hour', problem = 'too_large'")
	sweep(1, "too large for a month")
	s.exec(t, "UPDATE followed SET problem = 'unavailable'")
	sweep(1, "the forge was away for a month")
	s.exec(t, "UPDATE followed SET problem = 'not_shared'")
	sweep(0, "not shared for a month")
	if n := s.count(t, "refs") + s.count(t, "changes"); n != 0 {
		t.Errorf("%d rows are left", n)
	}
}

// readLess makes answers too long that are only a little longer than what people can read.
func readLess(t *testing.T) {
	before := forge.MaxList
	forge.MaxList = 2 << 20
	t.Cleanup(func() { forge.MaxList = before })
}

// Whoever may open a pull request can make one that is too long to read. Giteon has to notice everything else.
func TestPullRequestThatIsTooLong(t *testing.T) {
	t.Parallel()
	readLess(t)
	s := newServer(t)
	c := s.signIn(t, alice)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for repository := range int64(2) {
		s.forge.push(repository+1, "refs/heads/main", "a1")
		s.forge.set(func() {
			for n := range int64(3) {
				s.forge.content[repository+1].pulls = append(s.forge.content[repository+1].pulls, pull{number: n + 1, state: "open", updated: at.Add(time.Duration(n) * time.Hour)})
			}
		})
	}
	s.follow(t, c, 1)
	s.forge.set(func() {
		s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: 4, state: "open", updated: at.Add(time.Hour), long: true})
		s.forge.content[1].pulls[0].state, s.forge.content[1].pulls[0].updated = "closed", at.Add(3*time.Hour)
		s.forge.content[2].pulls[1].long = true // here it is there from the start
	})
	s.forge.push(1, "refs/heads/release", "b2")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "1 open closed", "refs/heads/release - b2")
	if res, body := s.request(t, c, "PUT", "/api/v1/repos/2/following"); res.StatusCode != 200 {
		t.Fatalf("follow = %d %s", res.StatusCode, body)
	}
	for repository := range int64(2) {
		if body := s.waitForState(t, c, repository+1, "late"); !strings.Contains(body, `"problem":"pull_requests"`) {
			t.Errorf("no reason: %s", body)
		}
	}
	s.quiet(t)
	// It isn't a failure, so there is no reason to try again soon, or to read all of them each time.
	if n := s.count(t, "followed WHERE pulls_failures = 0 AND failures = 0 AND pulls_wait IS NULL AND pulls_skipped = 1 AND pulls_unknown = 1 AND due_at > now() + interval '8 minutes'"); n != 2 {
		t.Errorf("%d of 2 repositories wait for the usual time", n)
	}
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '50 minutes'")
	s.tell(t, 1, "")
	s.tell(t, 2, "")
	s.quiet(t)
	s.waitForState(t, c, 2, "late") // although it isn't among the newest
	if n := s.count(t, "followed WHERE pulls_read_at < now() - interval '49 minutes'"); n != 2 {
		t.Error("Giteon has read all pull requests, although it knew what was missing")
	}

	s.forge.set(func() { // an administrator shortens one and deletes the other
		s.forge.content[1].pulls[3].long = false
		s.forge.content[2].pulls = slices.Delete(s.forge.content[2].pulls, 1, 2)
	})
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '61 minutes' WHERE repository_id = 1") // for want of a newer time
	s.due(t)
	s.waitForState(t, c, 1, "following")
	s.waitForState(t, c, 2, "following")
	s.waitForChanges(t, c, 1, "1 open closed", "refs/heads/release - b2", "4 - open")
	s.waitForChanges(t, c, 2)

	// One that Giteon knows becomes too long, and changes.
	s.forge.set(func() {
		p := &s.forge.content[1].pulls[1]
		p.state, p.updated, p.long = "closed", at.Add(4*time.Hour), true
	})
	s.tell(t, 1, "")
	s.waitForState(t, c, 1, "late")
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '25 hours'") // it isn't deleted
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "1 open closed", "refs/heads/release - b2", "4 - open")
	s.forge.set(func() { s.forge.content[1].pulls[1].long = false })
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "1 open closed", "refs/heads/release - b2", "4 - open", "2 open closed")
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '61 minutes'")
	s.tell(t, 1, "")
	s.waitForState(t, c, 1, "following")
}

// People can write as much as they like into some texts that others then get to read. That must not stop anything.
func TestLongTexts(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() { s.forge.texts = map[int64]string{1: strings.Repeat("\\\"", 700_000)} })
	s.follow(t, c, 1)
	s.forge.set(func() {
		s.forge.content[1].pulls = []pull{{number: 1, state: "open", updated: time.Now(), text: strings.Repeat("<", 1_500_000)}}
	})
	s.forge.push(1, "refs/heads/release", "b2")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "1 - open", "refs/heads/release - b2")
	s.waitForState(t, c, 1, "following")
	if body := s.want(t, c, "/api/v1/repos", 200); !strings.Contains(body, "owner/repo-1") || strings.Contains(body, "skipped") {
		t.Errorf("the list: %s", body)
	}
}

// Sixty pull requests need two pages. A look usually reads only the first.
func (s *server) sixty(t *testing.T, c *http.Client, at time.Time) {
	t.Helper()
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() {
		for n := range int64(60) {
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: n + 1, state: "open", updated: at.Add(time.Duration(n) * time.Hour)})
		}
	})
	s.follow(t, c, 1)
}

// Giteon must not forget that it couldn't read a change, when newer ones push it off the first page.
func TestLongPullRequestIsNotForgotten(t *testing.T) {
	readLess(t)
	s := newServer(t)
	c := s.signIn(t, alice)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.sixty(t, c, at)
	s.forge.set(func() {
		p := &s.forge.content[1].pulls[0]
		p.state, p.updated, p.long = "closed", at.Add(100*time.Hour), true
	})
	s.tell(t, 1, "")
	s.waitForState(t, c, 1, "late")
	s.forge.set(func() {
		for n := range 59 {
			s.forge.content[1].pulls[n+1].updated = at.Add(time.Duration(200+n) * time.Hour)
		}
	})
	for range 2 {
		s.tell(t, 1, "")
		s.quiet(t)
		s.waitForState(t, c, 1, "late")
	}
	if n := s.count(t, "followed WHERE pulls_skipped = 1 AND pulls_unknown = 0"); n != 1 {
		t.Error("Giteon doesn't say that it couldn't read one that it knows")
	}
	s.forge.set(func() { s.forge.content[1].pulls[0].long = false })
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '61 minutes'")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "1 open closed")
	s.waitForState(t, c, 1, "following")
}

// What was deleted while Giteon read all pull requests is missing in their number at the next look.
func TestPullRequestDeletedDuringALook(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.sixty(t, c, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	var pages atomic.Int32
	s.forge.set(func() {
		s.forge.slow = func(path string) {
			if strings.HasSuffix(path, "/issues") && pages.Add(1) == 3 { // the second page of all
				s.forge.set(func() { s.forge.content[1].pulls = slices.Delete(s.forge.content[1].pulls, 59, 60) })
			}
		}
	})
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '25 hours'")
	s.tell(t, 1, "")
	s.quiet(t)
	if pages.Load() < 3 {
		t.Fatal("control: Giteon has not read the second page")
	}
	s.waitForChanges(t, c, 1)
	s.waitForState(t, c, 1, "following")
	s.due(t)
	s.waitForChanges(t, c, 1, "60 open -")
}

// There are two pages, and one that is too long on each.
func TestLongPullRequestAmongMany(t *testing.T) {
	readLess(t)
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() {
		for n := range int64(60) {
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: n + 1, state: "open", updated: time.Now().Add(time.Duration(n) * time.Hour)})
		}
		s.forge.content[1].pulls[40].long = true
		s.forge.content[1].pulls[5].long = true
	})
	if res, body := s.request(t, c, "PUT", "/api/v1/repos/1/following"); res.StatusCode != 200 {
		t.Fatalf("follow = %d %s", res.StatusCode, body)
	}
	s.waitForState(t, c, 1, "late")
	if n := s.count(t, "pull_requests"); n != 58 || s.count(t, "followed WHERE pulls_skipped = 2") != 1 {
		t.Errorf("Giteon knows %d of the 58 others, and doesn't say that two are missing", n)
	}
}

// If the first look can't read the pull requests, nobody has seen them yet, so they are news later.
func TestFirstLookWithoutPullRequests(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() {
		s.forge.content[1].pulls = []pull{{number: 1, state: "open", updated: time.Now()}}
		s.forge.content[1].failPage = "1"
	})
	if res, body := s.request(t, c, "PUT", "/api/v1/repos/1/following"); res.StatusCode != 200 {
		t.Fatalf("follow = %d %s", res.StatusCode, body)
	}
	s.waitForState(t, c, 1, "late")
	s.forge.set(func() { s.forge.content[1].failPage = "" })
	s.exec(t, "UPDATE followed SET pulls_wait = now() + interval '1 hour'")
	s.follow(t, c, 1) // again, which also ends the pause
	s.waitForChanges(t, c, 1, "1 - open")
}

// Somebody else's pull requests must not make Giteon wait for longer after another failure.
func TestFailuresAreCountedApart(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	s.forge.set(func() { s.forge.content[1].failPage = "1" })
	for n := range 8 {
		s.exec(t, "UPDATE followed SET pulls_wait = NULL")
		s.tell(t, 1, "")
		waitFor(t, "another failure", func() bool {
			return s.count(t, fmt.Sprintf("followed WHERE pulls_failures > %d AND leased_until IS NULL", n)) == 1
		})
	}
	s.waitForState(t, c, 1, "late") // and not stuck
	s.forge.set(func() { s.forge.status = 502 })
	s.due(t)
	waitFor(t, "a failed look", func() bool { return s.count(t, "followed WHERE failures = 1") == 1 })
	if n := s.count(t, "followed WHERE due_at BETWEEN now() + interval '5 s' AND now() + interval '12 s'"); n != 1 {
		t.Error("the next try is not in about ten seconds")
	}
}

// Slow pull requests must leave some time for the refs.
func TestSlowPullRequests(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	s.stop()
	usual := changes.PullPatience
	changes.PullPatience = 300 * time.Millisecond
	defer func() { s.stop(); changes.PullPatience = usual }()
	s.restart(t)
	release := make(chan struct{})
	defer close(release)
	s.forge.set(func() {
		s.forge.slow = func(path string) {
			if strings.HasSuffix(path, "/issues") {
				select {
				case <-release:
				case <-time.After(5 * time.Second):
				}
			}
		}
	})
	s.forge.push(1, "refs/heads/main", "b2")
	start := time.Now()
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the refs came after %s", took)
	}
}

// Reading all pull requests once a day is an extra. If it fails, the rest goes on, and it isn't tried at each message.
func TestReadingAllPullRequestsFails(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.sixty(t, c, at)
	s.forge.set(func() {
		s.forge.content[1].failPage = "2"
		s.forge.content[1].pulls[0].state = "closed" // with the old time, so only reading all of them finds it
		s.forge.content[1].pulls[59].state, s.forge.content[1].pulls[59].updated = "closed", at.Add(70*time.Hour)
	})
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '25 hours'")
	s.tell(t, 1, "")
	want := []string{"60 open closed"}
	s.waitForChanges(t, c, 1, want...)
	if body := s.waitForState(t, c, 1, "late"); !strings.Contains(body, `"problem":"pull_requests"`) {
		t.Errorf("no reason: %s", body)
	}
	if n := s.count(t, "followed WHERE pulls_wait BETWEEN now() + interval '5 s' AND now() + interval '12 s' AND due_at < now() + interval '12 s'"); n != 1 {
		t.Error("the next try is not in about ten seconds")
	}
	if n := s.count(t, "followed WHERE pulls_failures = 1 AND failures = 0"); n != 1 {
		t.Error("the failure was not counted, or not as one with pull requests only")
	}
	s.exec(t, "UPDATE followed SET pulls_wait = now() + interval '1 minute'")
	s.tell(t, 1, "") // a message must not have it wait for longer
	s.quiet(t)
	if n := s.count(t, "followed WHERE due_at = pulls_wait"); n != 1 {
		t.Error("the next look is not when reading all is due")
	}
	s.exec(t, "UPDATE followed SET pulls_wait = now() + interval '1 hour'")
	tries := func() int { return s.forge.get(func() int { return s.forge.content[1].failed }) }
	before := tries()
	for n := range 3 {
		s.forge.push(1, "refs/heads/main", fmt.Sprint("b", n))
		s.tell(t, 1, "")
		want = append(want, "refs/heads/main "+[]string{"a1", "b0", "b1"}[n]+" "+fmt.Sprint("b", n))
		s.waitForChanges(t, c, 1, want...)
	}
	if n := s.count(t, "followed WHERE pulls_failures = 1"); n != 1 {
		t.Error("waiting counts as another failure")
	}
	if n := tries() - before; before == 0 || n != 0 {
		t.Errorf("Giteon has tried to read all %d times before the time came, and %d times then", n, before)
	}
	s.waitForState(t, c, 1, "late")
	s.exec(t, "UPDATE followed SET pulls_wait = now(), pulls_failures = 8")
	s.tell(t, 1, "")
	waitFor(t, "a longer pause", func() bool { return s.count(t, "followed WHERE pulls_wait > now() + interval '20 minutes'") == 1 })
	s.forge.set(func() { s.forge.content[1].failPage = "" })
	s.exec(t, "UPDATE followed SET pulls_wait = now()")
	s.due(t)
	s.waitForState(t, c, 1, "following")
	s.waitForChanges(t, c, 1, append(want, "1 open closed")...)
}

// After a deletion, Giteon reads some pull requests twice. The second answer is the newer one, even in the same second.
func TestPullRequestChangesBetweenTwoReads(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.forge.set(func() {
		for n := range int64(40) {
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: n + 1, state: "open", updated: at.Add(time.Duration(n) * 5 * time.Second)})
		}
	})
	s.follow(t, c, 1)
	var reads atomic.Int32
	s.forge.set(func() {
		s.forge.content[1].pulls = append(s.forge.content[1].pulls[1:], pull{number: 41, state: "open", updated: at.Add(time.Hour)})
		s.forge.slow = func(path string) {
			if strings.HasSuffix(path, "/issues") && reads.Add(1) == 2 {
				s.forge.set(func() {
					s.forge.content[1].pulls = s.forge.content[1].pulls[:39] // the new one is deleted
					for n := range s.forge.content[1].pulls {
						s.forge.content[1].pulls[n].state = "closed"
					}
				})
			}
		}
	})
	s.tell(t, 1, "")
	var want []string
	for n := range 39 {
		want = append(want, fmt.Sprintf("%d open closed", n+2))
	}
	s.waitForChanges(t, c, 1, append(want, "1 open -")...)
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, append(want, "1 open -")...)
}

// A message that arrives during a look may be about something that the look has missed. And a look that takes too long
// must not write old news over newer ones.
func TestSlowLook(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.push(1, "refs/heads/other", "a1")
	s.follow(t, c, 1)

	hold := func() (looking <-chan struct{}, release func()) {
		began, end := make(chan struct{}), make(chan struct{})
		var held atomic.Bool
		var released sync.Once
		s.forge.set(func() {
			s.forge.slow = func(path string) {
				if strings.HasSuffix(path, "/git/refs") && held.CompareAndSwap(false, true) {
					close(began)
					<-end
				}
			}
		})
		return began, func() { released.Do(func() { close(end) }) }
	}
	t.Run("a message during a look", func(t *testing.T) {
		looking, release := hold()
		defer release()
		s.tell(t, 1, "")
		<-looking
		s.tell(t, 1, "")
		before := s.looks() // without the one that is held
		release()
		s.quiet(t)
		if n := s.looks() - before; n != 2 {
			t.Errorf("%d looks, want the held one and another", n)
		}
	})
	t.Run("overtaken", func(t *testing.T) {
		waitFor(t, "quiet", func() bool { return s.count(t, "followed WHERE leased_until IS NULL AND due_at > now()") == 1 })
		looking, release := hold()
		defer release()
		s.tell(t, 1, "")
		<-looking
		s.exec(t, "UPDATE followed SET leased_until = now() - interval '1 second', due_at = now()") // two minutes later
		waitFor(t, "the end of the lease", func() bool { return s.count(t, "followed WHERE leased_until IS NULL") == 1 })
		s.forge.push(1, "refs/heads/main", "b2")
		s.due(t) // the pause after it is over
		s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
		s.forge.push(1, "refs/heads/main", "OLD") // what the slow one will get
		release()
		time.Sleep(300 * time.Millisecond)
		s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
	})
	t.Run("giteond ends during a look", func(t *testing.T) {
		s.forge.push(1, "refs/heads/main", "d4")
		looking, release := hold()
		defer release()
		s.tell(t, 1, "")
		<-looking
		s.restart(t)
		s.waitForChanges(t, c, 1, "refs/heads/main a1 b2", "refs/heads/main b2 d4")
	})
}

func TestWhoMayFollow(t *testing.T) {
	s := newServer(t)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.push(2, "refs/heads/main", "a1")
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	do := func(c *http.Client, method, path string, status int, contains string) {
		t.Helper()
		if res, body := s.request(t, c, method, "/api/v1/repos/1"+path); res.StatusCode != status || !strings.Contains(body, contains) {
			t.Errorf("%s %s = %d %s, want %d with %q", method, path, res.StatusCode, body, status, contains)
		}
	}
	do(b, "PUT", "/following", 404, "not_found")
	do(b, "GET", "/changes", 404, "not_found")
	do(s.browser(t), "GET", "/changes", 401, "unauthenticated")
	do(a, "GET", "/changes", 409, "not_followed")
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	do(b, "PUT", "/following", 403, "forbidden")
	do(b, "GET", "/following", 409, "not_followed")
	if len(s.forge.content[1].hooks) != 0 || slices.Contains(s.forge.members[1], reader) || s.count(t, "followed") != 0 {
		t.Error("somebody without the right to it has changed something")
	}
	s.follow(t, a, 1)
	do(b, "GET", "/following", 200, "following")
	do(b, "GET", "/changes", 200, `"changes":[]`)
	do(b, "DELETE", "/following", 403, "forbidden")
	s.follow(t, a, 1) // again, for example after a repair
	s.follow(t, a, 2)
	s.forge.set(func() {
		s.forge.members[1] = slices.DeleteFunc(s.forge.members[1], func(u int64) bool { return u == bob })
	})
	do(b, "GET", "/changes", 404, "not_found")

	// Messages from somebody else.
	address, signature := s.forge.message(t, 1, "body")
	_, others := s.forge.message(t, 2, "body")
	before := s.count(t, "followed WHERE repository_id = 1 AND due_at <= now() + interval '1 minute'")
	for name, m := range map[string][3]string{
		"no signature":            {address, "", "body"},
		"another body":            {address, signature, "other"},
		"another repository's":    {address, others, "body"},
		"not followed":            {strings.TrimSuffix(address, "1") + "3", signature, "body"},
		"sent to another address": {strings.TrimSuffix(address, "1") + "2", signature, "body"},
	} {
		if status := s.send(t, m[0], m[1], m[2]); status != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, status)
		}
	}
	if after := s.count(t, "followed WHERE repository_id = 1 AND due_at <= now() + interval '1 minute'"); before != 0 || after != 0 {
		t.Errorf("a refused message has made Giteon look: %d, %d", before, after)
	}
	if status := s.send(t, address, signature, "body"); status != http.StatusNoContent {
		t.Errorf("control: the real one = %d", status)
	}

	do(a, "DELETE", "/following", 204, "")
	do(a, "GET", "/following", 409, "not_followed")
	if len(s.forge.content[1].hooks) != 0 || slices.Contains(s.forge.members[1], reader) || s.count(t, "refs WHERE repository_id = 1") != 0 {
		t.Error("something is left after unfollowing")
	}
	if got := slices.Collect(maps.Keys(s.forge.content[2].refs)); len(got) != 1 || s.count(t, "followed") != 1 {
		t.Error("the other repository is gone too")
	}
}

// What Forgejo says about a repository without a branch is special: there are no pull requests, not even an empty list.
func TestEmptyRepository(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.follow(t, c, 1)
	s.forge.push(1, "refs/tags/v1", "a1")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/tags/v1 - a1")
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() { s.forge.content[1].pulls = []pull{{number: 1, state: "open", updated: time.Now()}} })
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/tags/v1 - a1", "1 - open", "refs/heads/main - a1")
}

// Pull requests can change without a newer time, and be deleted.
func TestPullRequestsInThePast(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	set := func(change func(c *content)) {
		s.forge.set(func() { change(s.forge.content[1]) })
		s.tell(t, 1, "")
	}
	s.forge.set(func() {
		for n := range int64(60) {
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{number: n + 1, state: "open", updated: at.Add(time.Duration(n) * time.Hour)})
		}
	})
	s.follow(t, c, 1)

	set(func(c *content) { // it was the first to begin, and the last to be written
		c.pulls[58].state, c.pulls[58].updated = "closed", at.Add(59*time.Hour-time.Second)
	})
	want := []string{"59 open closed"}
	s.waitForChanges(t, c, 1, want...)

	set(func(c *content) { c.pulls = slices.Delete(c.pulls, 9, 10) })
	want = append(want, "10 open -")
	s.waitForChanges(t, c, 1, want...)

	set(func(c *content) { c.pulls[0].state = "closed" }) // through the API, with the old time
	s.quiet(t)
	s.waitForChanges(t, c, 1, want...)
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '25 hours'")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, append(want, "1 open closed")...)
}

// One that moves to the first page while Giteon reads the others was not deleted.
func TestPullRequestMovesDuringALook(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.sixty(t, c, at)
	var pages atomic.Int32
	s.forge.set(func() {
		s.forge.slow = func(path string) {
			if strings.HasSuffix(path, "/issues") && pages.Add(1) == 2 {
				s.forge.set(func() {
					s.forge.content[1].pulls[0].state, s.forge.content[1].pulls[0].updated = "closed", at.Add(100*time.Hour)
				})
			}
		}
	})
	s.exec(t, "UPDATE followed SET pulls_read_at = now() - interval '25 hours'")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "1 open closed")
	if pages.Load() < 2 {
		t.Error("control: Giteon has not read the second page")
	}
}

// A user can make a repository with more refs than Giteon can hold. That is this repository's problem only.
func TestTooManyRefs(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.push(2, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	s.follow(t, c, 2)
	s.forge.set(func() {
		for n := range 100_000 {
			s.forge.content[1].refs[fmt.Sprintf("refs/heads/some-longer-name-%d", n)] = strings.Repeat("a", 40)
		}
	})
	s.tell(t, 1, "")
	if body := s.waitForState(t, c, 1, "late"); !strings.Contains(body, `"problem":"too_large"`) {
		t.Errorf("no reason: %s", body)
	}
	s.forge.push(2, "refs/heads/main", "b2")
	s.tell(t, 2, "")
	s.waitForState(t, c, 2, "following")
	waitFor(t, "the other repository's change", func() bool { lines, _ := s.list(t, c, 2, "0"); return len(lines) == 1 })
}

// A look that ends giteond must not go on ending it.
func TestLookThatNeverEnds(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	before := s.looks()
	for range 5 {
		s.exec(t, "UPDATE followed SET leased_until = now() - interval '1 second', due_at = now() - interval '2 minutes'")
		waitFor(t, "the end of the lease", func() bool { return s.count(t, "followed WHERE leased_until IS NULL") == 1 })
	}
	if body := s.waitForState(t, c, 1, "stuck"); !strings.Contains(body, `"problem":"interrupted"`) {
		t.Errorf("no reason: %s", body)
	}
	s.tell(t, 1, "")
	time.Sleep(3 * time.Second) // longer than the pause between two searches for work
	if n := s.looks() - before; n != 0 {
		t.Errorf("Giteon has looked %d times without a pause", n)
	}
	s.follow(t, c, 1) // an administrator can end the pause
}

// Doing it again must not end the messages, whatever happens in between.
func TestFollowAgain(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.set(func() {
		for n := range 60 { // somebody else's
			s.forge.content[1].hooks = append(s.forge.content[1].hooks, map[string]any{"id": int64(1000 + n), "url": "https://example.invalid/", "secret": "x"})
		}
	})
	s.follow(t, c, 1)
	hooks := func() int { return s.forge.get(func() int { return len(s.forge.content[1].ours()) }) }
	newest := func() int {
		return s.forge.get(func() (id int) {
			for _, h := range s.forge.content[1].ours() {
				id = h["id"].(int)
			}
			return id
		})
	}
	path := "/api/v1/repos/1/following"

	// Two at once: one is refused, and the other works.
	began, end := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	const makeHook = "POST /api/v1/repos/owner/repo-1/hooks"
	hold := func() {
		began, end = make(chan struct{}), make(chan struct{})
		held.Store(false)
		s.forge.set(func() {
			s.forge.refuse = func(call string) bool {
				if call == makeHook && held.CompareAndSwap(false, true) {
					close(began)
					<-end
				}
				return false
			}
		})
	}
	hold()
	first := make(chan int, 1)
	go func() { res, _ := s.request(t, c, "PUT", path); first <- res.StatusCode }()
	<-began
	for _, method := range []string{"PUT", "DELETE"} {
		if res, body := s.request(t, c, method, path); res.StatusCode != 409 || !strings.Contains(body, `"busy"`) {
			t.Errorf("%s at the same time = %d %s", method, res.StatusCode, body)
		}
	}
	close(end)
	if status := <-first; status != 200 || hooks() != 1 {
		t.Errorf("the first = %d, and there are %d hooks", status, hooks())
	}
	s.tell(t, 1, "")

	// The browser goes away.
	old := newest()
	hold()
	ctx, leave := context.WithCancel(t.Context())
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		req, _ := http.NewRequestWithContext(ctx, "PUT", s.URL+path, nil)
		if res, err := c.Do(req); err == nil {
			_ = res.Body.Close()
			t.Error("control: the request did not end early")
		}
	}()
	<-began
	leave()
	<-gone
	close(end)
	waitFor(t, "the new hook alone", func() bool { // both at the same moment, because for a while there are two
		return s.forge.get(func() int {
			ours := s.forge.content[1].ours()
			if len(ours) == 1 {
				return ours[0]["id"].(int)
			}
			return old
		}) != old
	})
	s.tell(t, 1, "")
	waitFor(t, "the end of the change", func() bool { // then the next one can begin
		res, _ := s.request(t, c, "PUT", path)
		return res.StatusCode == 200
	})

	// The forge refuses the new hook. The old one stays.
	s.forge.set(func() { s.forge.refuse = func(call string) bool { return call == makeHook } })
	if res, _ := s.request(t, c, "PUT", path); res.StatusCode != 503 || hooks() != 1 {
		t.Errorf("without a new hook = %d, and there are %d", res.StatusCode, hooks())
	}
	s.forge.set(func() { s.forge.refuse = nil })
	s.tell(t, 1, "")

	if res, body := s.request(t, c, "DELETE", path); res.StatusCode != 204 || hooks() != 0 {
		t.Errorf("unfollow = %d %s, and there are %d hooks", res.StatusCode, body, hooks())
	}
}

// After sign-out-everybody, the key is another one. Giteon can still read a public repository, but no messages.
func TestMessagesWithAnotherKey(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	s.exec(t, "UPDATE followed SET secret = '\\x00'")
	address, signature := s.forge.message(t, 1, "")
	if status := s.send(t, address, signature, ""); status != http.StatusUnauthorized {
		t.Errorf("control: the message = %d", status)
	}
	if body := s.waitForState(t, c, 1, "late"); !strings.Contains(body, `"problem":"no_messages"`) {
		t.Errorf("no reason: %s", body)
	}
	s.follow(t, c, 1)
	s.tell(t, 1, "")
}

// A cursor from before a restore, or from before somebody unfollowed, can't tell what is missing.
func TestLostCursor(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, c, 1)
	_, none := s.list(t, c, 1, "")
	s.forge.push(1, "refs/heads/main", "b2")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
	if lines, _ := s.list(t, c, 1, none); len(lines) != 1 {
		t.Errorf("after the first cursor: %q", lines)
	}
	_, last := s.list(t, c, 1, "")
	refused := func(cursor string, status int, code string) {
		t.Helper()
		if res, body := s.request(t, c, "GET", "/api/v1/repos/1/changes?after="+cursor); res.StatusCode != status || !strings.Contains(body, code) {
			t.Errorf("after %q = %d %s, want %d %s", cursor, res.StatusCode, body, status, code)
		}
	}
	body := s.want(t, c, "/api/v1/repos/1/changes?after="+last, 200)
	if apitest.Load(t).Check(t, apitest.Changes, body); strings.TrimSpace(body) != `{"changes":[],"cursor":"`+last+`"}` {
		t.Errorf("control: after the last cursor: %s", body)
	}
	for _, wrong := range []string{"4", "-1", "x-4", last + "x", last[:16] + "--1", last[:17]} {
		refused(wrong, 400, "invalid_request")
	}
	refused("0123456789abcdef-4", 410, "cursor_lost")
	if res, body := s.request(t, c, "DELETE", "/api/v1/repos/1/following"); res.StatusCode != 204 {
		t.Fatalf("unfollow = %d %s", res.StatusCode, body)
	}
	s.follow(t, c, 1)
	refused(last, 410, "cursor_lost")
}

// Forgejo's JSON turns different bytes that aren't UTF-8 into the same character.
func TestNamesThatAreNotText(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.push(1, "refs/heads/main", "a1")
	s.forge.push(1, "refs/heads/caf\xe8", "a1")
	s.forge.push(1, "refs/heads/caf\xe9", "b2")
	s.follow(t, c, 1)
	s.forge.push(1, "refs/heads/main", "b2")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
	s.tell(t, 1, "")
	s.waitForChanges(t, c, 1, "refs/heads/main a1 b2")
}
