package main

import (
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
}

type pull struct {
	number  int64
	state   string
	merged  bool
	updated time.Time
}

func (f *fakeForge) registerContent(mux *http.ServeMux) {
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
	in("GET pulls", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		if c.noPulls {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
		if r.FormValue("state") != "all" || r.FormValue("sort") != "recentupdate" {
			answer(w, 422, nil)
			return
		}
		sorted := slices.SortedStableFunc(slices.Values(c.pulls), func(a, b pull) int { return b.updated.Compare(a.updated) })
		page, _ := strconv.Atoi(r.FormValue("page"))
		limit, _ := strconv.Atoi(r.FormValue("limit"))
		list := []any{}
		for _, p := range sorted[min(len(sorted), (page-1)*limit):min(len(sorted), page*limit)] {
			list = append(list, map[string]any{"number": p.number, "state": p.state, "merged": p.merged, "updated_at": p.updated})
		}
		answer(w, 200, list)
	})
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
	in("GET hooks", true, func(w http.ResponseWriter, _ *http.Request, _ int64, c *content) {
		list := []any{} // Forgejo doesn't tell the secret
		for _, h := range c.hooks {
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
	if n := len(f.content[repository].hooks); n != 1 {
		t.Fatalf("the repository has %d hooks", n)
	}
	h := f.content[repository].hooks[0]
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
	if !slices.Equal(got, want) {
		t.Error("other changes than expected")
	}
}

// Forgejo sends each message once, in any order, and a network can repeat one. Giteon has to end up with the forge's
// state every time.
func TestMessages(t *testing.T) {
	for name, tell := range map[string]func(t *testing.T, s *server){
		"delivered": func(t *testing.T, s *server) { s.tell(t, 1, "second") },
		"twice":     func(t *testing.T, s *server) { s.tell(t, 1, "second"); s.tell(t, 1, "second") },
		"in the wrong order": func(t *testing.T, s *server) {
			s.tell(t, 1, "second")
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
			s.forge.content[1].pulls = append(s.forge.content[1].pulls, pull{n + 1, "open", false, at.Add(time.Duration(n) * time.Minute)})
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
		s.forge.content[1].pulls = append(p, pull{121, "open", false, at.Add(301 * time.Minute)})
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
	s.exec(t, "UPDATE followed SET checked_at = now() - interval '31 days'")
	if err := s.changes.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, "followed") + s.count(t, "refs") + s.count(t, "changes"); n != 0 {
		t.Errorf("%d rows are left of a repository that Giteon hasn't seen for a month", n)
	}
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
		hints := s.count(t, "followed WHERE due_at <= now()")
		release()
		if hints != 1 {
			t.Error("the message was lost")
		}
		before := s.forge.get(func() int { return s.forge.content[1].calls })
		waitFor(t, "a second look", func() bool { return s.forge.get(func() int { return s.forge.content[1].calls }) > before })
	})
	t.Run("overtaken", func(t *testing.T) {
		waitFor(t, "quiet", func() bool { return s.count(t, "followed WHERE leased_until IS NULL AND due_at > now()") == 1 })
		looking, release := hold()
		defer release()
		s.tell(t, 1, "")
		<-looking
		s.exec(t, "UPDATE followed SET leased_until = now() - interval '1 second', due_at = now()") // two minutes later
		s.forge.push(1, "refs/heads/main", "b2")
		s.tell(t, 1, "")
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
