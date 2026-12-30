package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	consent   map[int64]*consent
	codes     map[string]code
	access    map[string]int64
	tokenLife time.Duration
	refreshes int
	consents  int
	status    int           // answers everything with this status, if set
	delay     time.Duration // before a refresh is answered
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
		users: map[int64]string{}, members: map[int64][]int64{}, consent: map[int64]*consent{},
		codes: map[string]code{}, access: map[string]int64{}, tokenLife: time.Hour,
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
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := f.get(func() int { return f.status }); status != 0 {
			answer(w, status, map[string]any{"message": "secret detail"})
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

func (f *fakeForge) repository(id, user int64) map[string]any {
	return map[string]any{
		"id": id, "full_name": fmt.Sprintf("owner/repo-%d", id), "description": "a <b>description</b>", "private": true,
		"default_branch": "main", "object_format_name": "sha1", "html_url": f.URL + "/owner/repo",
		"clone_url": f.URL + "/owner/repo.git", "ssh_url": "ssh://git@forge.example/owner/repo.git",
		"updated_at":  "2026-12-30T12:00:00+01:00",
		"permissions": map[string]bool{"admin": f.members[id][0] == user, "push": f.members[id][0] == user, "pull": true},
	}
}

func (f *fakeForge) as(next func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		user, ok := f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			answer(w, 401, map[string]any{"message": "invalid username, password or token"})
			return
		}
		next(w, r, user)
	}
}

func (f *fakeForge) token(w http.ResponseWriter, r *http.Request) {
	refuse := func(code string) { answer(w, 400, map[string]any{"error": code, "error_description": "refused"}) }
	if r.PostFormValue("client_id") != clientID || r.PostFormValue("client_secret") != clientSecret {
		refuse("invalid_client")
		return
	}
	var user int64
	if r.PostFormValue("grant_type") == "refresh_token" {
		time.Sleep(time.Duration(f.get(func() int { return int(f.delay) })))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		c, ok := f.codes[r.PostFormValue("code")]
		delete(f.codes, r.PostFormValue("code"))
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if !ok || c.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			refuse("unauthorized_client")
			return
		}
		user = c.user
		if f.consent[user] == nil {
			f.consents++
			f.consent[user] = &consent{id: f.consents}
		}
	case "refresh_token":
		f.refreshes++
		var counter int
		_, _ = fmt.Sscanf(r.PostFormValue("refresh_token"), "refresh-%d-%d", &user, &counter)
		if c := f.consent[user]; c == nil {
			refuse("invalid_grant")
			return
		} else if c.counter != counter {
			refuse("unauthorized_client")
			return
		}
	}
	f.consent[user].counter++
	claims := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"gnt":%d,"tt":0}`, f.consent[user].id))
	token := "header." + claims + "." + rand.Text()
	f.access[token] = user
	answer(w, 200, map[string]any{"access_token": token, "token_type": "bearer", "expires_in": int(f.tokenLife.Seconds()),
		"refresh_token": fmt.Sprintf("refresh-%d-%d", user, f.consent[user].counter)})
}

// withdraw ends a person's consent, as they can do in Forgejo's settings.
func (f *fakeForge) withdraw(user int64) {
	f.set(func() {
		delete(f.consent, user)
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
		q.Get("scope") != "read:user read:organization write:repository write:issue" {
		t.Fatalf("sign-in goes to %s", location)
	}
	c := rand.Text()
	f.set(func() { f.codes[c] = code{user, q.Get("code_challenge")} })
	return q.Get("redirect_uri") + "?" + url.Values{"code": {c}, "state": {q.Get("state")}}.Encode()
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
