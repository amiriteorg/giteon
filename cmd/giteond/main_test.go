package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/db"
	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/config"
	"github.com/amiriteorg/giteon/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Run(m) }

const alice, bob = 7, 8

// server is a giteond with its own database, in front of a fake forge with two people. Alice owns the
// repositories 1 to 5, Bob owns 6.
type server struct {
	*httptest.Server
	forge  *fakeForge
	pool   *pgxpool.Pool
	log    *lockedBuffer
	config config.Config
	*giteond
	stop func() // ends the part that looks at repositories
}

type lockedBuffer struct {
	sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.Write(p)
}

func (b *lockedBuffer) take() string {
	b.Lock()
	defer b.Unlock()
	defer b.Reset()
	return b.Buffer.String()
}

func (b *lockedBuffer) String() string {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.String()
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{forge: newForge(t), pool: pgtest.New(t), log: &lockedBuffer{}}
	s.forge.users[alice], s.forge.users[bob] = "alice", "bob"
	for id := range int64(5) {
		s.forge.members[id+1] = []int64{alice}
	}
	s.forge.members[6] = []int64{bob}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.giteond.ServeHTTP(w, r) }))
	t.Cleanup(s.Close)
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if err := db.Migrate(t.Context(), s.pool); err != nil {
		t.Fatal(err)
	}
	s.config = config.Config{
		URL: parse(s.URL), ForgejoURL: parse(s.forge.URL), ForgejoPublicURL: parse(s.forge.URL),
		OAuthClientID: clientID, OAuthClientSecret: clientSecret, TokenKey: bytes.Repeat([]byte{7}, 32),
		ReaderName: "giteon", ReaderToken: readerToken, WebhookURL: parse(s.URL + "/internal/webhooks/forge"),
	}
	s.stop = func() {}
	s.restart(t)
	t.Cleanup(func() { s.stop() })
	return s
}

// restart starts giteond again, with the settings as they are now.
func (s *server) restart(t *testing.T) {
	t.Helper()
	s.stop()
	var err error
	if s.giteond, err = assemble(s.config, s.pool, slog.New(slog.NewJSONHandler(s.log, nil))); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	followed := s.changes
	go func() { followed.Run(ctx); close(ended) }()
	s.stop = func() { cancel(); <-ended }
}

func (s *server) browser(t *testing.T) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	return &http.Client{Transport: s.Client().Transport, Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (s *server) request(t *testing.T, c *http.Client, method, address string, change ...func(*http.Request)) (*http.Response, string) {
	t.Helper()
	if strings.HasPrefix(address, "/") {
		address = s.URL + address
	}
	req, err := http.NewRequestWithContext(t.Context(), method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range change {
		f(req)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func (s *server) want(t *testing.T, c *http.Client, path string, status int) string {
	t.Helper()
	res, body := s.request(t, c, "GET", path)
	if res.StatusCode != status {
		t.Errorf("GET %s = %d, want %d: %s", path, res.StatusCode, status, body)
	}
	return body
}

// start begins a sign-in and returns the address with which the forge sends the browser back.
func (s *server) start(t *testing.T, c *http.Client, user int64) string {
	t.Helper()
	res, _ := s.request(t, c, "GET", "/auth/login")
	return s.forge.authorize(t, user, res.Header.Get("Location"))
}

// signIn returns a browser in which the person is signed in.
func (s *server) signIn(t *testing.T, user int64) *http.Client {
	t.Helper()
	c := s.browser(t)
	s.signInWith(t, c, user)
	return c
}

func (s *server) signInWith(t *testing.T, c *http.Client, user int64) {
	t.Helper()
	res, body := s.request(t, c, "GET", s.start(t, c, user))
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" {
		t.Fatalf("sign-in = %d: %s", res.StatusCode, body)
	}
}

// cookies copies what one browser holds for giteond into a new one.
func (s *server) cookies(t *testing.T, from *http.Client) *http.Client {
	t.Helper()
	u, _ := url.Parse(s.URL)
	c := s.browser(t)
	c.Jar.SetCookies(u, from.Jar.Cookies(u))
	return c
}

func (s *server) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if tag, err := s.pool.Exec(t.Context(), sql, args...); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("%s: %v, %v", sql, tag, err)
	}
}

func (s *server) count(t *testing.T, table string) (n int) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// expire makes everybody's access token old enough to be replaced, as after an hour.
func (s *server) expire(t *testing.T) { s.exec(t, "UPDATE grants SET access_expires_at = now()") }

// Every operation in api/openapi.yaml exists, and its answers have the form that is written there.
func TestAPIContract(t *testing.T) {
	spec := apitest.Load(t)
	s := newServer(t)
	people := map[string]*http.Client{"alice": s.signIn(t, alice), "bob": s.signIn(t, bob), "nobody": s.browser(t)}
	for _, id := range []int64{3, 4, 5} {
		s.forge.members[id] = []int64{alice, bob}
	}
	s.forge.push(1, "refs/heads/main", "a1")
	s.follow(t, people["alice"], 1)
	s.forge.push(1, "refs/heads/topic", "a1")
	s.tell(t, 1, "")
	s.waitForChanges(t, people["alice"], 1, "refs/heads/topic - a1")
	covered := map[string]bool{}
	for name, tc := range map[string]struct {
		who, operation, path string
		status               int
		form, contains       string
		forge                int
	}{
		"me":              {"alice", "/api/v1/me", "/api/v1/me", 200, apitest.Person, `"name":"alice"`, 0},
		"list":            {"alice", "/api/v1/repos", "/api/v1/repos", 200, apitest.List, `"id":"5"`, 0},
		"first page":      {"alice", "/api/v1/repos", "/api/v1/repos?limit=2", 200, apitest.List, `"next_cursor":"2"`, 0},
		"repository":      {"alice", "/api/v1/repos/{id}", "/api/v1/repos/1", 200, apitest.Repository, `"permission":"admin"`, 0},
		"read":            {"bob", "/api/v1/repos/{id}", "/api/v1/repos/3", 200, apitest.Repository, `"permission":"read"`, 0},
		"write":           {"bob", "/api/v1/repos/{id}", "/api/v1/repos/4", 200, apitest.Repository, `"permission":"write"`, 0},
		"issues only":     {"bob", "/api/v1/repos/{id}", "/api/v1/repos/5", 200, apitest.Repository, `"permission":"none"`, 0},
		"following":       {"alice", "/api/v1/repos/{id}/following", "/api/v1/repos/1/following", 200, apitest.Following, `"state":"following"`, 0},
		"changes":         {"alice", "/api/v1/repos/{id}/changes", "/api/v1/repos/1/changes", 200, apitest.Changes, `"name":"refs/heads/topic","before":null,"after":"a1"`, 0},
		"another list":    {"alice", "", "/api/v1/repos/1/changes?after=0123456789abcdef-77", 410, apitest.Error, "cursor_lost", 0},
		"odd change":      {"alice", "", "/api/v1/repos/1/changes?after=-1", 400, apitest.Error, "invalid_request", 0},
		"not followed":    {"alice", "", "/api/v1/repos/2/changes", 409, apitest.Error, "not_followed", 0},
		"not the code":    {"bob", "", "/api/v1/repos/5/changes", 403, apitest.Error, "forbidden", 0},
		"not hers":        {"alice", "", "/api/v1/repos/6", 404, apitest.Error, "not_found", 0},
		"missing":         {"alice", "", "/api/v1/repos/99", 404, apitest.Error, "not_found", 0},
		"odd id":          {"alice", "", "/api/v1/repos/..%2fuser", 404, apitest.Error, "not_found", 0},
		"too many":        {"alice", "", "/api/v1/repos?limit=51", 400, apitest.Error, "invalid_request", 0},
		"odd cursor":      {"alice", "", "/api/v1/repos?cursor=-1", 400, apitest.Error, "invalid_request", 0},
		"not signed in":   {"nobody", "", "/api/v1/repos/1", 401, apitest.Error, "unauthenticated", 0},
		"no operation":    {"alice", "", "/api/v1/nothing", 404, apitest.Error, "not_found", 0},
		"account blocked": {"alice", "", "/api/v1/me", 403, apitest.Error, "forbidden", 403},
		"forge broken":    {"alice", "", "/api/v1/me", 503, apitest.Error, "unavailable", 500},
	} {
		t.Run(name, func(t *testing.T) {
			s.forge.set(func() { s.forge.status = tc.forge })
			defer s.forge.set(func() { s.forge.status = 0 })
			res, body := s.request(t, people[tc.who], "GET", tc.path)
			if res.StatusCode != tc.status || !strings.Contains(body, tc.contains) || strings.Contains(body, "secret detail") {
				t.Errorf("= %d %s; want %d with %s", res.StatusCode, body, tc.status, tc.contains)
			}
			if tc.status >= 400 && !strings.Contains(body, res.Header.Get("X-Request-Id")) {
				t.Errorf("the answer lacks the request's id: %s", body)
			}
			spec.Check(t, tc.form, body)
		})
		covered[tc.operation] = true
	}
	for _, path := range spec.Paths {
		// For the others, see TestAgentsAPI, TestTask and TestWhoGetsTheRecord.
		if !covered[path] && !strings.HasSuffix(path, "/record") && !strings.Contains(path, "agent") && path != "/api/v1/leases" && !strings.HasPrefix(path, "/api/v1/tasks") {
			t.Errorf("no test for %s", path)
		}
	}
}

func TestPages(t *testing.T) {
	s := newServer(t)
	var ids []string
	c, cursor := s.signIn(t, alice), ""
	for {
		var page struct {
			Repositories []struct{ ID string }
			NextCursor   string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(s.want(t, c, "/api/v1/repos?limit=2"+cursor, 200)), &page); err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Repositories {
			ids = append(ids, r.ID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = "&cursor=" + page.NextCursor
	}
	if got := strings.Join(ids, " "); got != "1 2 3 4 5" {
		t.Errorf("all pages together: %s", got)
	}
}

// Each answer follows the forge's current permission, for the API and the page alike.
func TestAccessFollowsTheForge(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	check := func(may bool) {
		t.Helper()
		status := map[bool]int{true: 200, false: 404}[may]
		s.want(t, b, "/api/v1/repos/1", status)
		for _, path := range []string{"/", "/api/v1/repos"} {
			if got := strings.Contains(s.want(t, b, path, 200), "owner/repo-1"); got != may {
				t.Errorf("Bob sees Alice's repository in %s: %v, want %v", path, got, may)
			}
		}
		s.want(t, a, "/api/v1/repos/1", 200)
	}
	check(false)
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	check(true)
	s.forge.set(func() { s.forge.members[1] = []int64{alice} })
	check(false)
}

// Forgejo keeps the scopes that a person agreed to first, and asks with whatever scopes a link has.
func TestNarrowConsent(t *testing.T) {
	for name, scopes := range map[string][]string{"without a name": {"read:user"}, "without repositories": {"openid", "read:user"}} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			s.forge.narrow[alice] = scopes
			c := s.browser(t)
			res, body := s.request(t, c, "GET", s.start(t, c, alice))
			if res.StatusCode == http.StatusSeeOther {
				res, body = s.request(t, c, "GET", "/")
			}
			if res.StatusCode != http.StatusForbidden || !strings.Contains(body, "revoke Giteon&#39;s access") ||
				!strings.Contains(body, s.forge.URL+"/user/settings/applications") {
				t.Errorf("= %d %s", res.StatusCode, body)
			}
			s.forge.withdraw(alice)
			s.signInWith(t, c, alice)
			s.want(t, c, "/", 200)
			s.want(t, c, "/api/v1/repos/1", 200)
		})
	}
}

func TestSignInRefuses(t *testing.T) {
	s := newServer(t)
	start := func() (*http.Client, string) {
		c := s.browser(t)
		return c, s.start(t, c, alice)
	}
	query := func(address string) url.Values {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		return u.Query()
	}
	replace := func(address, key, value string) string {
		q := query(address)
		q.Set(key, value)
		return s.URL + "/auth/callback?" + q.Encode()
	}
	const again = "didn&#39;t finish"
	for name, tc := range map[string]struct {
		visit     func() (*http.Client, string)
		status    int
		text, log string
	}{
		"control: allowed": {start, 303, "", ""},
		// Somebody who sends another person their own sign-in link would sign them in to the wrong account.
		"another browser": {func() (*http.Client, string) { _, back := start(); return s.browser(t), back }, 400, again, "no sign-in is waiting"},
		"another state":   {func() (*http.Client, string) { c, back := start(); return c, replace(back, "state", "x") }, 400, again, "no sign-in is waiting"},
		"another code":    {func() (*http.Client, string) { c, back := start(); return c, replace(back, "code", "x") }, 400, again, "client is not authorized"},
		"another's code": {func() (*http.Client, string) {
			c, back := start()
			_, other := start()
			return c, replace(back, "code", query(other).Get("code"))
		}, 400, again, "failed PKCE"},
		"used already": {func() (*http.Client, string) {
			first, back := start()
			second := s.cookies(t, first) // with everything that the first sign-in had
			if res, _ := s.request(t, first, "GET", back); res.StatusCode != 303 {
				t.Errorf("control: the first time = %d", res.StatusCode)
			}
			return second, back
		}, 400, again, "client is not authorized"},
		"declined": {func() (*http.Client, string) { c, back := start(); return c, replace(back, "error", "access_denied") }, 403, "let it act for you", ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, back := tc.visit()
			res, body := s.request(t, c, "GET", back)
			if res.StatusCode != tc.status || !strings.Contains(body, tc.text) {
				t.Errorf("= %d %s", res.StatusCode, body)
			}
			if log := s.log.take(); !strings.Contains(log, tc.log) {
				t.Errorf("the log doesn't say %q: %s", tc.log, log)
			}
			_, home := s.request(t, c, "GET", "/")
			if in := strings.Contains(home, "Sign out"); in != (tc.status == 303) {
				t.Errorf("signed in afterwards: %v", in)
			}
		})
	}
}

// What a browser, the database and the log get to see.
func TestTokensStayInside(t *testing.T) {
	s := newServer(t)
	c := s.browser(t)
	var seen strings.Builder
	visit := func(method, address string) *http.Response {
		res, body := s.request(t, c, method, address)
		_ = res.Header.Write(&seen)
		seen.WriteString(body)
		return res
	}
	back := s.forge.authorize(t, alice, visit("GET", "/auth/login").Header.Get("Location"))
	res := visit("GET", back)
	for _, cookie := range res.Cookies() {
		if !strings.HasPrefix(cookie.Name, "__Host-") || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.Domain != "" {
			t.Errorf("cookie %v", cookie)
		}
	}
	session := res.Cookies()[len(res.Cookies())-1].Value
	for _, path := range []string{"/", "/api/v1/me", "/api/v1/repos", "/api/v1/repos/1", "/nothing"} {
		if h := visit("GET", path).Header; h.Get("Cache-Control") != "no-store" || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("headers of %s: %v", path, h)
		}
	}
	var stored string
	if err := s.pool.QueryRow(t.Context(), "SELECT (SELECT string_agg(encode(tokens, 'escape'), ' ') FROM grants) || (SELECT string_agg(encode(id, 'escape'), ' ') FROM sessions)").Scan(&stored); err != nil || len(stored) < 100 {
		t.Fatalf("%q, %v", stored, err)
	}
	u, _ := url.Parse(back)
	log := s.log.take()
	secrets := append([]string{clientSecret, u.Query().Get("code"), session}, s.forge.issued...)
	if len(secrets) != 6 {
		t.Fatalf("%d secrets", len(secrets))
	}
	for _, secret := range secrets {
		if secret != session && strings.Contains(seen.String(), secret) {
			t.Errorf("the browser got %q", secret)
		}
		if strings.Contains(stored, secret) {
			t.Errorf("the database holds %q", secret)
		}
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	if strings.Contains(log, "alice") || strings.Contains(log, "/repos/1") || !strings.Contains(log, `"route":"GET /api/v1/repos/{id}"`) {
		t.Errorf("the log should name routes only:\n%s", log)
	}
	if strings.Contains(seen.String(), "<b>description") || !strings.Contains(seen.String(), "&lt;b&gt;description") {
		t.Error("the page doesn't escape a repository's description")
	}
	if strings.Contains(seen.String(), "private@example.invalid") {
		t.Error("the email address was passed on")
	}
}

// A refresh token works once, and a sign-in in any browser ends it too. Whatever happens, nobody may lose their
// session because of that.
func TestRefresh(t *testing.T) {
	t.Run("once for requests at the same time", func(t *testing.T) {
		s := newServer(t)
		c := s.signIn(t, alice)
		s.expire(t)
		s.forge.delays = []time.Duration{100 * time.Millisecond}
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { s.want(t, c, "/api/v1/repos/1", 200) })
		}
		wg.Wait()
		if s.forge.refreshes != 1 {
			t.Errorf("%d refreshes", s.forge.refreshes)
		}
	})
	t.Run("a second browser", func(t *testing.T) {
		s := newServer(t)
		first, second := s.signIn(t, alice), s.signIn(t, alice)
		for _, c := range []*http.Client{first, second, first} {
			s.expire(t)
			s.want(t, c, "/api/v1/repos/1", 200)
		}
	})
	t.Run("the browser goes away during a refresh", func(t *testing.T) {
		s := newServer(t)
		c := s.signIn(t, alice)
		s.expire(t)
		s.cutOff(t, c, "/api/v1/repos/1")
		s.want(t, c, "/api/v1/repos/1", 200)
		if s.forge.refreshes != 1 {
			t.Errorf("%d refreshes, so the first one's tokens were lost", s.forge.refreshes)
		}
	})
	t.Run("the browser goes away during a sign-in", func(t *testing.T) {
		s := newServer(t)
		laptop, phone := s.signIn(t, alice), s.browser(t)
		s.cutOff(t, phone, s.start(t, phone, alice))
		waitFor(t, "the sign-in to be stored", func() bool { return s.count(t, "sessions") == 2 })
		s.expire(t)
		s.want(t, laptop, "/api/v1/me", 200)
	})
	t.Run("two sign-ins end in the other order", func(t *testing.T) {
		s := newServer(t)
		first, second := s.browser(t), s.browser(t)
		s.forge.delays = []time.Duration{300 * time.Millisecond}
		var wg sync.WaitGroup
		back, other := s.start(t, first, alice), s.start(t, second, alice)
		wg.Go(func() { s.request(t, first, "GET", back) })
		waitFor(t, "the first to get its tokens", func() bool { return s.forge.get(func() int { return len(s.forge.issued) }) == 3 })
		s.request(t, second, "GET", other)
		if n := s.count(t, "sessions"); n != 1 {
			t.Fatalf("control: %d sessions, so the second one didn't end first", n)
		}
		wg.Wait()
		s.expire(t)
		s.want(t, first, "/api/v1/me", 200)
		s.want(t, second, "/api/v1/me", 200)
	})
	t.Run("a sign-in while tokens are replaced", func(t *testing.T) {
		s := newServer(t)
		laptop, phone := s.signIn(t, alice), s.browser(t)
		back := s.start(t, phone, alice)
		s.expire(t)
		s.forge.delays = []time.Duration{300 * time.Millisecond}
		var wg sync.WaitGroup
		wg.Go(func() { s.want(t, laptop, "/api/v1/me", 200) })
		waitFor(t, "the refresh", func() bool { return s.forge.get(func() int { return s.forge.refreshes }) == 1 })
		s.request(t, phone, "GET", back) // has the newer tokens, and stores them first
		wg.Wait()
		s.expire(t)
		s.want(t, phone, "/api/v1/me", 200)
		s.want(t, laptop, "/api/v1/me", 200)
	})
	// Forgejo also refuses valid tokens when it can't read its database, or when somebody switches OAuth off.
	for name, status := range map[string]int{"the forge is down": 502, "the forge refuses everything": 401} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			fresh, old := s.signIn(t, alice), s.signIn(t, bob)
			s.exec(t, "UPDATE grants SET access_expires_at = now() WHERE forge_user_id = $1", bob)
			s.forge.set(func() { s.forge.status = status })
			for _, c := range []*http.Client{fresh, old} {
				if res, body := s.request(t, c, "GET", "/api/v1/me"); res.StatusCode < 400 {
					t.Errorf("control: = %d %s", res.StatusCode, body)
				}
			}
			s.forge.set(func() { s.forge.status = 0 })
			s.want(t, fresh, "/api/v1/me", 200)
			s.want(t, old, "/api/v1/me", 200)
		})
	}
	t.Run("giteond has the wrong secret", func(t *testing.T) {
		s := newServer(t)
		c := s.signIn(t, alice)
		s.expire(t)
		s.config.OAuthClientSecret = "wrong"
		s.restart(t)
		s.want(t, c, "/api/v1/me", 503)
		visitor := s.browser(t)
		if res, _ := s.request(t, visitor, "GET", s.start(t, visitor, bob)); res.StatusCode != 503 {
			t.Errorf("a sign-in = %d, but it isn't the visitor's fault", res.StatusCode)
		}
		s.config.OAuthClientSecret = clientSecret
		s.restart(t)
		s.want(t, c, "/api/v1/me", 200)
	})
}

// cutOff sends a request and leaves while the forge is still answering it.
func (s *server) cutOff(t *testing.T, c *http.Client, address string) {
	t.Helper()
	if strings.HasPrefix(address, "/") {
		address = s.URL + address
	}
	s.forge.delays = []time.Duration{300 * time.Millisecond}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", address, nil)
	if _, err := c.Do(req); err == nil {
		t.Fatal("control: the request was not cut off")
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	// The race detector and a busy machine are slow. But after nine seconds, Giteon may have tried again.
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("gave up waiting for %s", what)
}

// While the forge is slow for one person, the database still answers everybody else.
func TestSlowForge(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	s.exec(t, "UPDATE grants SET access_expires_at = now() WHERE forge_user_id = $1", alice)
	s.forge.delays = []time.Duration{2 * time.Second}
	var wg sync.WaitGroup
	for range 3 * s.pool.Config().MaxConns {
		wg.Go(func() { s.want(t, a, "/api/v1/repos/1", 200) })
	}
	waitFor(t, "the refresh", func() bool { return s.forge.get(func() int { return s.forge.refreshes }) == 1 })
	start := time.Now()
	s.want(t, b, "/api/v1/me", 200)
	s.want(t, b, "/readyz", 200)
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("Bob waited %s", waited)
	}
	wg.Wait()
}

// Withdrawn consent ends every session at once, and a later sign-in must not bring the others back.
func TestWithdrawnConsent(t *testing.T) {
	for name, expired := range map[string]bool{"access token": false, "refresh token": true} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			lost, other, b := s.signIn(t, alice), s.signIn(t, alice), s.signIn(t, bob)
			s.want(t, lost, "/api/v1/repos/1", 200)
			s.forge.withdraw(alice)
			if expired {
				s.expire(t)
			}
			s.want(t, other, "/api/v1/repos/1", 401)
			again := s.signIn(t, alice)
			s.want(t, again, "/api/v1/repos/1", 200)
			s.want(t, lost, "/api/v1/repos/1", 401)
			s.want(t, other, "/api/v1/me", 401)
			s.want(t, b, "/api/v1/repos/6", 200)
		})
	}
}

// New tokens for the old consent arrive only after the person has withdrawn it and signed in again. They are worth
// nothing, although their counter is higher.
func TestLateTokensOfWithdrawnConsent(t *testing.T) {
	s := newServer(t)
	s.signIn(t, alice)
	lost := s.signIn(t, alice)
	s.expire(t)
	s.forge.delays = []time.Duration{300 * time.Millisecond}
	var wg sync.WaitGroup
	wg.Go(func() { s.want(t, lost, "/api/v1/me", 401) })
	waitFor(t, "the refresh", func() bool { return s.forge.get(func() int { return s.forge.refreshes }) == 1 })
	s.forge.withdraw(alice)
	again := s.signIn(t, alice)
	s.want(t, again, "/api/v1/me", 200)
	wg.Wait()
	s.want(t, again, "/api/v1/me", 200)
}

// The same when the lost browser is asleep in the meantime.
func TestSignInAfterWithdrawnConsent(t *testing.T) {
	s := newServer(t)
	lost := s.signIn(t, alice)
	s.want(t, lost, "/api/v1/repos/1", 200)
	s.forge.withdraw(alice)
	again := s.signIn(t, alice)
	s.want(t, again, "/api/v1/repos/1", 200)
	s.want(t, lost, "/api/v1/repos/1", 401)
}

func TestSignOut(t *testing.T) {
	s := newServer(t)
	first, second := s.signIn(t, alice), s.signIn(t, alice)
	u, _ := url.Parse(s.URL)
	stolen := s.browser(t)
	stolen.Jar.SetCookies(u, first.Jar.Cookies(u))
	s.want(t, stolen, "/api/v1/me", 200)

	for name, change := range map[string]func(*http.Request){
		"another site's page": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"the forge's page":    func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"an old browser":      func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
	} {
		if res, _ := s.request(t, first, "POST", "/auth/logout", change); res.StatusCode != http.StatusForbidden {
			t.Errorf("sign-out by %s = %d, want 403", name, res.StatusCode)
		}
	}
	s.want(t, first, "/api/v1/me", 200)

	res, _ := s.request(t, first, "POST", "/auth/logout", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") })
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign-out = %d", res.StatusCode)
	}
	s.want(t, first, "/api/v1/me", 401)
	s.want(t, stolen, "/api/v1/me", 401)
	s.want(t, second, "/api/v1/me", 200)
	s.request(t, second, "POST", "/auth/logout")
	if grants, sessions := s.count(t, "grants"), s.count(t, "sessions"); grants != 0 || sessions != 0 {
		t.Errorf("%d grants and %d sessions are left", grants, sessions)
	}
}

// Signing out of the last browser deletes the tokens, unless another one is just signing in.
func TestSignOutDuringAnotherSignIn(t *testing.T) {
	s := newServer(t)
	last := s.signIn(t, alice)
	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, step := range []string{ // what a sign-in does, up to the moment before its end
		"UPDATE grants SET counter = counter + 1 WHERE forge_user_id = $1",
		"INSERT INTO sessions VALUES ('new', $1, now() + interval '1 day')",
	} {
		if _, err := tx.Exec(t.Context(), step, alice); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { s.request(t, last, "POST", "/auth/logout") })
	waitFor(t, "the sign-out to wait for the sign-in", func() bool {
		return s.count(t, "pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'") > 0
	})
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	s.want(t, last, "/api/v1/me", 401)
	if grants, sessions := s.count(t, "grants"), s.count(t, "sessions"); grants != 1 || sessions != 1 {
		t.Errorf("%d grants and %d sessions, want those of the new sign-in", grants, sessions)
	}
}

// A browser changes hands, or somebody uses two accounts.
func TestAnotherPersonInTheSameBrowser(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	before := s.cookies(t, c)
	s.want(t, before, "/api/v1/me", 200)
	s.signInWith(t, c, bob)
	if me := s.want(t, c, "/api/v1/me", 200); !strings.Contains(me, `"bob"`) {
		t.Errorf("the browser belongs to %s", me)
	}
	s.want(t, before, "/api/v1/me", 401)
	if grants, sessions := s.count(t, "grants"), s.count(t, "sessions"); grants != 1 || sessions != 1 {
		t.Errorf("%d grants and %d sessions, want Bob's only", grants, sessions)
	}
}

func TestSessionEnds(t *testing.T) {
	s := newServer(t)
	c, b := s.signIn(t, alice), s.signIn(t, bob)
	s.want(t, c, "/api/v1/me", 200)
	s.exec(t, "UPDATE sessions SET expires_at = now() WHERE forge_user_id = $1", alice)
	s.want(t, c, "/api/v1/me", 401)
	s.exec(t, "UPDATE grants SET expires_at = now() WHERE forge_user_id = $1", alice)
	if err := s.people.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if grants, sessions := s.count(t, "grants"), s.count(t, "sessions"); grants != 1 || sessions != 1 {
		t.Errorf("%d grants and %d sessions, want Bob's only", grants, sessions)
	}
	s.want(t, b, "/api/v1/me", 200)
}

// A new key signs everybody out, for good. "lab.sh sign-out-everybody" relies on it, so no old session may come back when
// its owner signs in again.
func TestNewKey(t *testing.T) {
	s := newServer(t)
	stolen, asleep := s.signIn(t, alice), s.signIn(t, bob)
	s.restart(t)
	s.want(t, stolen, "/api/v1/me", 200) // control: the same key
	s.config.TokenKey = bytes.Repeat([]byte{9}, 32)
	s.restart(t)
	s.want(t, stolen, "/api/v1/me", 401)
	s.want(t, s.signIn(t, alice), "/api/v1/me", 200)
	s.want(t, s.signIn(t, bob), "/api/v1/me", 200)
	s.want(t, stolen, "/api/v1/me", 401)
	s.want(t, asleep, "/api/v1/me", 401)
}

// Whoever can write to the database, but doesn't have the key, still can't act as somebody else.
func TestDatabaseIsNotEnough(t *testing.T) {
	for name, attack := range map[string]func(*testing.T, *server, *http.Client){
		"Alice's tokens in Bob's row": func(t *testing.T, s *server, _ *http.Client) {
			s.exec(t, "UPDATE grants SET tokens = (SELECT tokens FROM grants WHERE forge_user_id = $1) WHERE forge_user_id = $2", alice, bob)
		},
		"Bob's session for Alice": func(t *testing.T, s *server, _ *http.Client) {
			s.exec(t, "UPDATE sessions SET forge_user_id = $1 WHERE forge_user_id = $2", alice, bob)
		},
		"a new session": func(t *testing.T, s *server, b *http.Client) {
			u, _ := url.Parse(s.URL)
			b.Jar.SetCookies(u, []*http.Cookie{{Name: "__Host-giteon-session", Value: "7.chosen", Path: "/", Secure: true}})
			hash := sha256.Sum256([]byte("7.chosen"))
			s.exec(t, "INSERT INTO sessions VALUES ($1, $2, now() + interval '1 day')", hash[:], alice)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			s.signIn(t, alice)
			b := s.signIn(t, bob)
			s.want(t, b, "/api/v1/repos/1", 404)
			attack(t, s, b)
			s.want(t, b, "/api/v1/repos/1", 401)
		})
	}
}

// The forge's address with a repository's number in it is not for the log.
func TestLogWhenTheForgeIsGone(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.Close()
	s.want(t, c, "/api/v1/repos/1", 503)
	if log := s.log.take(); !strings.Contains(log, "connection refused") || strings.Contains(log, "repositories/1") {
		t.Errorf("the log should have the reason without the path:\n%s", log)
	}
}

// Anybody can share a repository with a person, and decides how much the forge says about it. The others must stay visible.
func TestRepositoryWithALongAnswer(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.forge.set(func() { s.forge.members[6] = []int64{bob, alice}; s.forge.long = 6 })
	if body := s.want(t, c, "/", 200); !strings.Contains(body, "owner/repo-5") || strings.Contains(body, "owner/repo-6") || !strings.Contains(body, "One repository is missing here") {
		t.Errorf("the page: %s", body)
	}
	body := s.want(t, c, "/api/v1/repos", 200)
	apitest.Load(t).Check(t, apitest.List, body)
	if !strings.Contains(body, "owner/repo-5") || !strings.Contains(body, `"skipped":1`) {
		t.Errorf("the list: %s", body)
	}
	body = s.want(t, c, "/api/v1/repos?limit=2&cursor=3", 200)
	if !strings.Contains(body, "owner/repo-5") || !strings.Contains(body, `"skipped":1`) || strings.Contains(body, "next_cursor") {
		t.Errorf("the last page: %s", body)
	}
	s.forge.set(func() { s.forge.long = 0 })
	if body := s.want(t, c, "/api/v1/repos", 200); !strings.Contains(body, "owner/repo-6") || strings.Contains(body, "skipped") {
		t.Errorf("control: with an ordinary answer: %s", body)
	}
}
