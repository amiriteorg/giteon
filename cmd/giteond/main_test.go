package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	"github.com/amiriteorg/giteon/db"
	"github.com/amiriteorg/giteon/internal/config"
	"github.com/amiriteorg/giteon/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Run(m) }

const alice, bob = 7, 8

// server is a giteond with its own database, in front of a fake forge with two people. Alice owns the
// repositories 1 to 5, Bob owns 6.
type server struct {
	*httptest.Server
	forge *fakeForge
	pool  *pgxpool.Pool
	log   *lockedBuffer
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

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{forge: newForge(t), pool: pgtest.New(t), log: &lockedBuffer{}}
	s.forge.users[alice], s.forge.users[bob] = "alice", "bob"
	for id := range int64(5) {
		s.forge.members[id+1] = []int64{alice}
	}
	s.forge.members[6] = []int64{bob}
	var handler http.Handler
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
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
	var err error
	handler, err = routes(config.Config{
		URL: parse(s.URL), ForgejoURL: parse(s.forge.URL), ForgejoPublicURL: parse(s.forge.URL),
		OAuthClientID: clientID, OAuthClientSecret: clientSecret, TokenKey: bytes.Repeat([]byte{7}, 32),
	}, s.pool, slog.New(slog.NewJSONHandler(s.log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s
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

// signIn returns a browser in which the person is signed in.
func (s *server) signIn(t *testing.T, user int64) *http.Client {
	t.Helper()
	c := s.browser(t)
	res, _ := s.request(t, c, "GET", "/auth/login")
	res, body := s.request(t, c, "GET", s.forge.authorize(t, user, res.Header.Get("Location")))
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" {
		t.Fatalf("sign-in = %d: %s", res.StatusCode, body)
	}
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

// expire makes a person's access token old enough to be replaced.
func (s *server) expire(t *testing.T) { s.exec(t, "UPDATE grants SET access_expires_at = now()") }

// Every operation in api/openapi.yaml exists, and its answers have the form that is written there.
func TestAPIContract(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	asJSON, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	resource, err := jsonschema.UnmarshalJSON(bytes.NewReader(asJSON))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource("openapi.json", resource); err != nil {
		t.Fatal(err)
	}
	const listSchema = "/paths/~1api~1v1~1repos/get/responses/200/content/application~1json/schema"
	s := newServer(t)
	people := map[string]*http.Client{"alice": s.signIn(t, alice), "nobody": s.browser(t)}
	covered := map[string]bool{}
	for name, tc := range map[string]struct {
		who, operation, path string
		status               int
		schema, contains     string
		forge                int
	}{
		"me":              {"alice", "/api/v1/me", "/api/v1/me", 200, "/components/schemas/Person", `"name":"alice"`, 0},
		"list":            {"alice", "/api/v1/repos", "/api/v1/repos", 200, listSchema, `"id":"5"`, 0},
		"first page":      {"alice", "/api/v1/repos", "/api/v1/repos?limit=2", 200, listSchema, `"next_cursor":"2"`, 0},
		"repository":      {"alice", "/api/v1/repos/{id}", "/api/v1/repos/1", 200, "/components/schemas/Repository", `"permission":"admin"`, 0},
		"not hers":        {"alice", "", "/api/v1/repos/6", 404, "/components/schemas/Error", "not_found", 0},
		"missing":         {"alice", "", "/api/v1/repos/99", 404, "/components/schemas/Error", "not_found", 0},
		"odd id":          {"alice", "", "/api/v1/repos/..%2fuser", 404, "/components/schemas/Error", "not_found", 0},
		"too many":        {"alice", "", "/api/v1/repos?limit=51", 400, "/components/schemas/Error", "invalid_request", 0},
		"odd cursor":      {"alice", "", "/api/v1/repos?cursor=-1", 400, "/components/schemas/Error", "invalid_request", 0},
		"not signed in":   {"nobody", "", "/api/v1/repos/1", 401, "/components/schemas/Error", "unauthenticated", 0},
		"no operation":    {"alice", "", "/api/v1/nothing", 404, "/components/schemas/Error", "not_found", 0},
		"account blocked": {"alice", "", "/api/v1/me", 403, "/components/schemas/Error", "forbidden", 403},
		"forge broken":    {"alice", "", "/api/v1/me", 503, "/components/schemas/Error", "unavailable", 500},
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
			schema, err := compiler.Compile("openapi.json#" + tc.schema)
			if err != nil {
				t.Fatal(err)
			}
			value, err := jsonschema.UnmarshalJSON(strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Error(err)
			}
		})
		covered[tc.operation] = true
	}
	for _, path := range slices.Sorted(maps.Keys(doc["paths"].(map[string]any))) {
		if !covered[path] {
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

func TestSignInRefuses(t *testing.T) {
	s := newServer(t)
	start := func() (*http.Client, string) {
		c := s.browser(t)
		res, _ := s.request(t, c, "GET", "/auth/login")
		return c, s.forge.authorize(t, alice, res.Header.Get("Location"))
	}
	replace := func(address, key, value string) string {
		u, _ := url.Parse(address)
		q := u.Query()
		q.Set(key, value)
		u.RawQuery = q.Encode()
		return u.String()
	}
	for name, tc := range map[string]struct {
		visit  func() (*http.Client, string)
		status int
		text   string
	}{
		"control: allowed": {start, 303, ""},
		// Somebody who sends another person their own sign-in link would sign them in to the wrong account.
		"another browser": {func() (*http.Client, string) { _, back := start(); return s.browser(t), back }, 400, "didn&#39;t finish"},
		"another state":   {func() (*http.Client, string) { c, back := start(); return c, replace(back, "state", "x") }, 400, "didn&#39;t finish"},
		"another code":    {func() (*http.Client, string) { c, back := start(); return c, replace(back, "code", "x") }, 400, "didn&#39;t finish"},
		"another's verifier": {func() (*http.Client, string) {
			c, back := start()
			_, other := start()
			u, _ := url.Parse(other)
			return c, replace(back, "code", u.Query().Get("code"))
		}, 400, "didn&#39;t finish"},
		"used already": {func() (*http.Client, string) {
			c, back := start()
			s.request(t, c, "GET", back)
			return s.browser(t), back
		}, 400, "didn&#39;t finish"},
		"declined": {func() (*http.Client, string) { c, back := start(); return c, replace(back, "error", "access_denied") }, 403, "let it act for you"},
	} {
		t.Run(name, func(t *testing.T) {
			c, back := tc.visit()
			res, body := s.request(t, c, "GET", back)
			if res.StatusCode != tc.status || !strings.Contains(body, tc.text) {
				t.Errorf("= %d %s", res.StatusCode, body)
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
	if err := s.pool.QueryRow(t.Context(), "SELECT (SELECT string_agg(encode(tokens, 'escape'), ' ') FROM grants) || (SELECT string_agg(encode(token_sha256, 'escape'), ' ') FROM sessions)").Scan(&stored); err != nil || len(stored) < 100 {
		t.Fatalf("%q, %v", stored, err)
	}
	u, _ := url.Parse(back)
	secrets := []string{clientSecret, "refresh-7-1", u.Query().Get("code"), session}
	s.forge.set(func() { secrets = slices.AppendSeq(secrets, maps.Keys(s.forge.access)) })
	if len(secrets) != 5 {
		t.Fatalf("%d secrets", len(secrets))
	}
	for _, secret := range secrets {
		if secret != session && strings.Contains(seen.String(), secret) {
			t.Errorf("the browser got %q", secret)
		}
		if strings.Contains(stored, secret) {
			t.Errorf("the database holds %q", secret)
		}
		if strings.Contains(s.log.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	if log := s.log.String(); strings.Contains(log, "alice") || strings.Contains(log, "/repos/1") || !strings.Contains(log, `"route":"GET /api/v1/repos/{id}"`) {
		t.Errorf("the log should name routes only:\n%s", log)
	}
	if strings.Contains(seen.String(), "<b>description") || !strings.Contains(seen.String(), "&lt;b&gt;description") {
		t.Error("the page doesn't escape a repository's description")
	}
	if strings.Contains(seen.String(), "private@example.invalid") {
		t.Error("the email address was passed on")
	}
}

func TestRefresh(t *testing.T) {
	// all sends many requests at the same time and counts the statuses.
	all := func(s *server, c *http.Client) map[int]int {
		var (
			mu  sync.Mutex
			wg  sync.WaitGroup
			got = map[int]int{}
		)
		for range 20 {
			wg.Go(func() {
				res, _ := s.request(t, c, "GET", "/api/v1/repos/1")
				mu.Lock()
				got[res.StatusCode]++
				mu.Unlock()
			})
		}
		wg.Wait()
		return got
	}

	t.Run("once for requests at the same time", func(t *testing.T) {
		s := newServer(t)
		c := s.signIn(t, alice)
		s.expire(t)
		if got := all(s, c); got[200] != 20 || s.forge.refreshes != 1 {
			t.Errorf("answers %v after %d refreshes", got, s.forge.refreshes)
		}
	})
	t.Run("a second browser doesn't break the first", func(t *testing.T) {
		s := newServer(t)
		first, second := s.signIn(t, alice), s.signIn(t, alice)
		for _, c := range []*http.Client{first, second, first} {
			s.expire(t)
			s.want(t, c, "/api/v1/repos/1", 200)
		}
	})
	t.Run("the browser goes away", func(t *testing.T) {
		s := newServer(t)
		c := s.signIn(t, alice)
		s.expire(t)
		s.forge.set(func() { s.forge.delay = 300 * time.Millisecond })
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", s.URL+"/api/v1/repos/1", nil)
		if _, err := c.Do(req); err == nil {
			t.Fatal("control: the request was not cut off")
		}
		s.want(t, c, "/api/v1/repos/1", 200)
		if s.forge.refreshes != 1 {
			t.Errorf("%d refreshes, so the first one's tokens were lost", s.forge.refreshes)
		}
	})
	t.Run("the forge is down for a while", func(t *testing.T) {
		s := newServer(t)
		c := s.signIn(t, alice)
		s.expire(t)
		s.forge.set(func() { s.forge.status = 502 })
		s.want(t, c, "/api/v1/repos/1", 503)
		s.want(t, c, "/", 503)
		s.forge.set(func() { s.forge.status = 0 })
		s.want(t, c, "/api/v1/repos/1", 200)
	})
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

func TestSessionEnds(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	s.want(t, c, "/api/v1/me", 200)
	s.exec(t, "UPDATE sessions SET expires_at = now()")
	s.want(t, c, "/api/v1/me", 401)
	s.exec(t, "UPDATE grants SET expires_at = now()")
	s.signIn(t, bob) // clears what has run out
	if grants, sessions := s.count(t, "grants"), s.count(t, "sessions"); grants != 1 || sessions != 1 {
		t.Errorf("%d grants and %d sessions, want Bob's only", grants, sessions)
	}
}

// Whoever can write to the database still can't act as somebody else.
func TestTokensBelongToOnePerson(t *testing.T) {
	s := newServer(t)
	s.signIn(t, alice)
	b := s.signIn(t, bob)
	s.want(t, b, "/api/v1/me", 200)
	s.exec(t, "UPDATE grants SET tokens = (SELECT tokens FROM grants WHERE forge_user_id = 7) WHERE forge_user_id = 8")
	s.want(t, b, "/api/v1/me", 401)
}
