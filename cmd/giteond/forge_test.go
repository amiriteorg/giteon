package main

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeForge behaves like Forgejo where that matters for signing in. tests/lab checks the same with the real one,
// but can't make it fail at a chosen moment.
type fakeForge struct {
	*httptest.Server
	mu        sync.Mutex
	users     map[int64]string
	members   map[int64][]int64 // who may see a repository
	content   map[int64]*content
	slow      func(path string)                            // called before each answer to Giteon's own account
	locked    int64                                        // an administrator has locked this account
	git       http.HandlerFunc                             // serves the repositories, if set
	tip       func(repository int64, branch string) string // the last commit of a branch there
	names     map[int64]string                             // of repositories that were renamed
	main      map[int64]string                             // default branches, if not main
	archived  int64                                        // nobody can change this repository
	refuse    func(call string) bool                       // called before each answer to anybody, with "GET /api/v1/user"
	forbid    func(call string) bool                       // the same, for the answer that somebody may not do this
	long      int64                                        // the answer about this repository is too long
	texts     map[int64]string                             // something about a repository that Giteon doesn't need
	consent   map[int64]*consent
	narrow    map[int64][]string // the scopes of a person who agreed to fewer than Giteon asks for
	codes     map[string]code
	access    map[string]int64
	tokenLife time.Duration
	refreshes int
	consents  int
	issued    []string        // every token so far
	status    int             // answers everything with this status, if set
	delays    []time.Duration // how long each of the next token requests waits for its answer, after the work is done
}

// Forgejo counts the refresh tokens of a person and an application together, so only the last one works.
type consent struct{ id, counter int }

type code struct {
	user      int64
	challenge string
}

const clientID, clientSecret = "client-id", "client-secret-5f1d"

func newForge(t *testing.T) *fakeForge {
	f := &fakeForge{
		users: map[int64]string{reader: "giteon"}, members: map[int64][]int64{}, content: map[int64]*content{}, consent: map[int64]*consent{},
		narrow: map[int64][]string{}, names: map[int64]string{}, main: map[int64]string{}, codes: map[string]code{}, access: map[string]int64{readerToken: reader}, tokenLife: time.Hour,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /login/oauth/access_token", f.token)
	mux.HandleFunc("GET /api/v1/user", f.as(func(w http.ResponseWriter, r *http.Request, user int64) {
		answer(w, 200, map[string]any{"id": user, "login": f.users[user], "full_name": "", "email": "private@example.invalid"})
	}))
	mux.HandleFunc("GET /api/v1/user/repos", f.as(func(w http.ResponseWriter, r *http.Request, user int64) {
		var ids []int64
		for id, members := range f.members {
			if slices.Contains(members, user) {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		page, _ := strconv.Atoi(r.FormValue("page"))
		limit, _ := strconv.Atoi(r.FormValue("limit"))
		w.Header().Set("X-Total-Count", strconv.Itoa(len(ids)))
		list := []any{}
		for _, id := range ids[min(len(ids), (page-1)*limit):min(len(ids), page*limit)] {
			list = append(list, f.repository(id, user))
		}
		answer(w, 200, list)
	}))
	mux.HandleFunc("GET /api/v1/repositories/{id}", f.as(func(w http.ResponseWriter, r *http.Request, user int64) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if !slices.Contains(f.members[id], user) {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
		answer(w, 200, f.repository(id, user))
	}))
	f.registerContent(mux)
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+readerToken {
			f.mu.Lock()
			slow := f.slow
			f.mu.Unlock()
			if slow != nil {
				slow(r.URL.Path)
			}
		}
		f.mu.Lock()
		refuse, forbid := f.refuse, f.forbid
		f.mu.Unlock()
		if forbid != nil && forbid(r.Method+" "+r.URL.Path) {
			answer(w, 403, map[string]any{"message": "secret detail"})
			return
		}
		if refuse != nil && refuse(r.Method+" "+r.URL.Path) {
			answer(w, 502, nil)
			return
		}
		if status := f.get(func() int { return f.status }); status != 0 {
			answer(w, status, map[string]any{"message": "secret detail"})
			return
		}
		f.mu.Lock()
		git := f.git
		f.mu.Unlock()
		if git != nil && strings.HasPrefix(r.URL.Path, "/owner/") {
			git(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeForge) get(read func() int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return read()
}

func (f *fakeForge) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeForge) name(id int64) string { return cmp.Or(f.names[id], fmt.Sprintf("repo-%d", id)) }

func (f *fakeForge) repository(id, user int64) map[string]any {
	return map[string]any{
		"topics": tooMuch(id == f.long), "text": f.texts[id],
		"id": id, "full_name": "owner/" + f.name(id), "description": "a <b>description</b>", "private": true,
		"empty":      f.content[id].empty(),
		"has_issues": id == 3 || f.content[id] != nil && len(f.content[id].issues) > 0, "archived": id == f.archived, "external_tracker": f.content[id].elsewhere(),
		"has_pull_requests": f.content[id] == nil || !f.content[id].noPulls, "default_merge_style": f.content[id].mergeStyle(),
		"default_branch": cmp.Or(f.main[id], "main"), "object_format_name": "sha1", "html_url": f.URL + "/owner/repo",
		"clone_url": f.URL + "/owner/repo.git", "ssh_url": "ssh://git@forge.example/owner/repo.git",
		"updated_at": "2026-12-30T12:00:00+01:00",
		// Others may write to 4, and see only the issues of 5.
		"permissions": map[string]bool{"admin": f.members[id][0] == user, "push": f.writes(id, user), "pull": f.members[id][0] == user || id != 5},
	}
}

// readerScopes are what lab.sh lets the token of Giteon's own account do. Forgejo refuses the rest.
var readerScopes = sync.OnceValue(func() string {
	script, err := os.ReadFile("../../infra/scripts/lib.sh")
	found := regexp.MustCompile(`--token-name "reader-.*--scopes (\S+)\)`).FindSubmatch(script)
	if err != nil || found == nil {
		panic(fmt.Sprintf("lib.sh doesn't say what the reader's token may do: %v", err))
	}
	return string(found[1])
})

func (f *fakeForge) as(next func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		user, ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			answer(w, 401, map[string]any{"message": "invalid username, password or token"})
			return
		}
		if user == f.locked {
			answer(w, 403, map[string]any{"message": "secret detail"})
			return
		}
		if user == reader && strings.Contains(r.URL.Path, "/issues") && !strings.Contains(readerScopes(), "read:issue") {
			answer(w, 403, map[string]any{"message": "token does not have at least one of required scope(s): [read:issue]"})
			return
		}
		if f.narrow[user] != nil && strings.Contains(r.URL.Path, "/repo") {
			answer(w, 403, map[string]any{"message": "token does not have at least one of required scope(s): [read:repository]"})
			return
		}
		next(w, r, user)
	}
}

func (f *fakeForge) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	status, body := f.tokens(r)
	var delay time.Duration
	if len(f.delays) > 0 {
		delay, f.delays = f.delays[0], f.delays[1:]
	}
	f.mu.Unlock()
	time.Sleep(delay)
	answer(w, status, body)
}

// The codes and descriptions are those of Forgejo 15.0.15.
func (f *fakeForge) tokens(r *http.Request) (int, map[string]any) {
	refuse := func(code, description string) (int, map[string]any) {
		return 400, map[string]any{"error": code, "error_description": description}
	}
	known := r.PostFormValue("client_id") == clientID && r.PostFormValue("client_secret") == clientSecret
	var user int64
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		if !known {
			return refuse("unauthorized_client", "invalid client secret")
		}
		c, ok := f.codes[r.PostFormValue("code")]
		if !ok {
			return refuse("unauthorized_client", "client is not authorized")
		}
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if c.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			return refuse("unauthorized_client", "failed PKCE code challenge")
		}
		delete(f.codes, r.PostFormValue("code"))
		user = c.user
		if f.consent[user] == nil {
			f.consents++
			f.consent[user] = &consent{id: f.consents}
		}
	case "refresh_token":
		f.refreshes++
		if !known {
			return refuse("invalid_client", "invalid client secret")
		}
		var id, counter int
		if payload := strings.Split(r.PostFormValue("refresh_token"), "."); len(payload) == 3 {
			raw, _ := base64.RawURLEncoding.DecodeString(payload[1])
			_, _ = fmt.Sscanf(string(raw), `{"gnt":%d,"tt":1,"cnt":%d}`, &id, &counter)
		}
		for owner, c := range f.consent {
			if c.id == id {
				user = owner
			}
		}
		if user == 0 {
			return refuse("invalid_grant", "grant does not exist")
		} else if f.consent[user].counter != counter {
			return refuse("unauthorized_client", "token was already used")
		}
	}
	c := f.consent[user]
	c.counter++
	access, refresh, id := jwt(`{"gnt":%d,"tt":0}`, c.id), jwt(`{"gnt":%d,"tt":1,"cnt":%d}`, c.id, c.counter), jwt(`{"sub":"%d"}`, user)
	f.access[access] = user
	f.issued = append(f.issued, access, refresh, id)
	body := map[string]any{"access_token": access, "token_type": "bearer", "expires_in": int(f.tokenLife.Seconds()),
		"refresh_token": refresh, "id_token": id}
	if f.narrow[user] != nil && !slices.Contains(f.narrow[user], "openid") {
		delete(body, "id_token")
	}
	return 200, body
}

func jwt(claims string, values ...any) string {
	return "header." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, claims, values...)) + "." + rand.Text()
}

// withdraw ends a person's consent, as they can do in Forgejo's settings.
func (f *fakeForge) withdraw(user int64) {
	f.set(func() {
		delete(f.consent, user)
		delete(f.narrow, user)
		for token, owner := range f.access {
			if owner == user {
				delete(f.access, token)
			}
		}
	})
}

// authorize plays the person at Forgejo's own pages. It returns the address where the browser is sent back.
func (f *fakeForge) authorize(t *testing.T, user int64, location string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/login/oauth/authorize" || q.Get("client_id") != clientID || q.Get("code_challenge_method") != "S256" ||
		q.Get("scope") != "openid read:user read:organization write:repository write:issue" {
		t.Fatalf("sign-in goes to %s", location)
	}
	c := rand.Text()
	f.set(func() { f.codes[c] = code{user, q.Get("code_challenge")} })
	return q.Get("redirect_uri") + "?" + url.Values{"code": {c}, "state": {q.Get("state")}}.Encode()
}

// tooMuch is more than people can read, and more than Giteon after readLess, although each text in it is short.
func tooMuch(really bool) string {
	if really {
		return "too much"
	}
	return ""
}

var many = []byte(`["` + strings.Repeat(strings.Repeat("a", 10_000)+`","`, 220) + `"]`)

func answer(w http.ResponseWriter, status int, body any) {
	raw, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(bytes.ReplaceAll(raw, []byte(`"too much"`), many)) // much faster than having json write it
}

// writes says who may push: the owner, and in repository 4 everybody.
func (f *fakeForge) writes(id, user int64) bool {
	return len(f.members[id]) > 0 && f.members[id][0] == user || id == 4
}
