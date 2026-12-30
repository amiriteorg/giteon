//go:build lab

package lab

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// browser is somebody's browser. It is signed in to the forge, and remembers everything that Giteon sent.
type browser struct {
	*http.Client
	seen strings.Builder
}

func (b *browser) visit(t *testing.T, method, address string, form url.Values) (int, string, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, address, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := b.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(address, env.url(env.giteonHost)+"/") {
		_ = res.Header.Write(&b.seen)
		b.seen.Write(body)
	}
	return res.StatusCode, res.Header.Get("Location"), string(body)
}

func (b *browser) giteon(t *testing.T, path string, want int) string {
	t.Helper()
	status, _, body := b.visit(t, "GET", env.url(env.giteonHost)+path, nil)
	if status != want {
		t.Errorf("GET %s = %d, want %d: %s", path, status, want, body)
	}
	return body
}

var consentField = regexp.MustCompile(`name="(client_id|state|scope|nonce|redirect_uri)" value="([^"]*)"`)

// signInToGiteon goes through the forge's own pages. It returns the last answer and whether the forge asked for
// consent.
func (b *browser) signInToGiteon(t *testing.T, consent bool) (status int, body string, asked bool) {
	t.Helper()
	_, to, _ := b.visit(t, "GET", env.url(env.giteonHost)+"/auth/login", nil)
	if !strings.HasPrefix(to, env.url(env.gitHost)+"/login/oauth/authorize?") {
		t.Fatalf("signing in leads to %q", to)
	}
	status, back, page := b.visit(t, "GET", to, nil)
	if status == http.StatusOK {
		asked = true
		form := url.Values{"granted": {fmt.Sprint(consent)}}
		for _, field := range consentField.FindAllStringSubmatch(page, -1) {
			form.Set(field[1], html.UnescapeString(field[2]))
		}
		_, back, page = b.visit(t, "POST", env.url(env.gitHost)+"/login/oauth/grant", form)
	}
	if !strings.HasPrefix(back, env.url(env.giteonHost)+"/auth/callback?") {
		t.Fatalf("the forge leads back to %q: %s", back, page)
	}
	status, _, body = b.visit(t, "GET", back, nil)
	return status, body, asked
}

func (l *lab) giteonBrowser(t *testing.T, u *user) *browser {
	t.Helper()
	b := &browser{Client: l.webClient(t, u)}
	if status, body, _ := b.signInToGiteon(t, true); status != http.StatusSeeOther {
		t.Fatalf("%s signs in to Giteon = %d: %s", u.name, status, body)
	}
	return b
}

// GIT-020: people sign in with their forge account and see exactly what the forge lets them see, now.
func TestSignInToGiteon(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	repo, _ := env.newRepo(t, alice, "corpus")
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	path := fmt.Sprintf("/api/v1/repos/%d", made.ID)

	a, b := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob)
	if me := a.giteon(t, "/api/v1/me", http.StatusOK); !strings.Contains(me, `"name":"`+alice.name+`"`) {
		t.Errorf("Alice is %s", me)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(a.giteon(t, path, http.StatusOK)), &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"name": repo, "private": true, "default_branch": "main", "object_format": "sha1",
		"permission": "admin", "clone_url": env.httpsRemote(repo), "ssh_url": env.sshRemote(repo)} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}

	t.Run("access follows the forge", func(t *testing.T) {
		check := func(status int) {
			t.Helper()
			b.giteon(t, path, status)
			for _, list := range []string{"/", "/api/v1/repos"} {
				if sees := strings.Contains(b.giteon(t, list, http.StatusOK), repo); sees != (status == http.StatusOK) {
					t.Errorf("Bob sees the repository in %s: %v", list, sees)
				}
			}
			a.giteon(t, path, http.StatusOK)
		}
		check(http.StatusNotFound)
		env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+bob.name, map[string]any{"permission": "read"}, http.StatusNoContent, nil)
		check(http.StatusOK)
		env.api(t, alice, "DELETE", "/repos/"+repo+"/collaborators/"+bob.name, nil, http.StatusNoContent, nil)
		check(http.StatusNotFound)
		(&browser{Client: env.client()}).giteon(t, path, http.StatusUnauthorized)
	})

	t.Run("a second browser, and new tokens for both", func(t *testing.T) {
		second := &browser{Client: env.webClient(t, alice)}
		if status, body, asked := second.signInToGiteon(t, true); status != http.StatusSeeOther || asked {
			t.Fatalf("= %d, asked for consent again: %v: %s", status, asked, body)
		}
		for _, each := range []*browser{a, second, a} {
			// The real ones last an hour.
			out, err := env.docker(t, "exec", "-u", "postgres", env.container("postgres"), "psql", "-d", "giteon", "-qAtc",
				"UPDATE grants SET access_expires_at = now() RETURNING 1")
			if must(t, out, err) == "" {
				t.Fatal("control: there are no tokens to replace")
			}
			each.giteon(t, path, http.StatusOK)
		}
	})

	t.Run("withdrawing consent ends every session", func(t *testing.T) {
		forge := env.webClient(t, alice)
		withdraw := func() {
			t.Helper()
			page := &browser{Client: forge}
			_, _, body := page.visit(t, "GET", env.url(env.gitHost)+"/user/settings/applications", nil)
			revoke := regexp.MustCompile(`/user/settings/applications/oauth2/\d+/revoke/(\d+)`).FindStringSubmatch(body)
			if revoke == nil {
				t.Fatal("the forge doesn't list Giteon among Alice's applications")
			}
			if status, _, body := page.visit(t, "POST", env.url(env.gitHost)+revoke[0], url.Values{"id": {revoke[1]}}); status != http.StatusOK {
				t.Fatalf("withdraw = %d: %s", status, body)
			}
		}
		withdraw()
		a.giteon(t, path, http.StatusUnauthorized)

		lost := env.giteonBrowser(t, alice)
		withdraw()
		again := env.giteonBrowser(t, alice)
		again.giteon(t, path, http.StatusOK)
		lost.giteon(t, path, http.StatusUnauthorized)
	})

	t.Run("without consent", func(t *testing.T) {
		carol := env.newUser(t, "carol")
		c := &browser{Client: env.webClient(t, carol)}
		if status, body, asked := c.signInToGiteon(t, false); status != http.StatusForbidden || !asked || !strings.Contains(body, "let it act for you") {
			t.Errorf("= %d, asked %v: %s", status, asked, body)
		}
		c.giteon(t, "/api/v1/me", http.StatusUnauthorized)
	})

	t.Run("a deleted account", func(t *testing.T) {
		b.giteon(t, "/api/v1/me", http.StatusOK)
		env.forgejo(t, "admin", "user", "delete", "--purge", "--username", bob.name)
		b.giteon(t, "/api/v1/me", http.StatusUnauthorized)
	})

	t.Run("no secret reaches a browser", func(t *testing.T) {
		if !strings.Contains(a.seen.String(), repo) {
			t.Fatal("control: nothing was recorded")
		}
		files, err := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "secrets", "*"))
		if err != nil || len(files) < 11 {
			t.Fatalf("found %d secret files (%v)", len(files), err)
		}
		for _, f := range files {
			content, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			_, secret, both := strings.Cut(strings.TrimSpace(string(content)), ":") // the client's id is public
			if !both {
				secret = strings.TrimSpace(string(content))
			}
			if len(secret) < 32 || strings.Contains(a.seen.String()+b.seen.String(), secret) {
				t.Errorf("%s was sent to a browser, or is too short to look for", filepath.Base(f))
			}
		}
		if token := regexp.MustCompile(`eyJ[\w-]+\.[\w-]+\.[\w-]+`).FindString(a.seen.String() + b.seen.String()); token != "" {
			t.Error("a browser got something that looks like one of the forge's tokens")
		}
	})
}

// GIT-020: Giteon's own account in the forge can do nothing but keep its registration.
func TestGiteonsAccountIsOrdinary(t *testing.T) {
	token, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(env.caFile)), "secrets/giteon_forge_token"))
	if err != nil {
		t.Fatal(err)
	}
	giteon := &user{name: "giteon", token: string(token)}
	alice := env.newUser(t, "alice")
	repo, _ := env.newRepo(t, alice, "corpus")
	var me struct {
		Login   string
		IsAdmin bool `json:"is_admin"`
	}
	env.api(t, giteon, "GET", "/user", nil, http.StatusOK, &me)
	if me.Login != "giteon" || me.IsAdmin {
		t.Errorf("the account is %+v", me)
	}
	for _, path := range []string{"/repos/" + repo, "/user/repos", "/admin/users"} {
		if status, body := env.do(t, giteon, "GET", "/api/v1"+path, nil); status != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403: %s", path, status, body)
		}
	}
}
