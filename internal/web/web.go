// Package web serves the pages. They work without their script.
package web

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/api"
	"github.com/amiriteorg/giteon/internal/auth"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

var (
	//go:embed templates
	templates embed.FS

	page = template.Must(template.New("page.html").Funcs(template.FuncMap{
		"line":      inLine,
		"elsewhere": elsewhere,
		"short":     short,
		"title":     title,
		"subject":   func(c forge.Commit) string { return title(cmp.Or(c.Subject(), noMessage)) },
		"file": func(name string) (string, error) {
			if address := addresses[name]; address != "" {
				return address, nil
			}
			return "", errors.New("there is no file " + name)
		},
	}).ParseFS(templates, "templates/*.html"))
)

//go:generate go run ./drawing

// ContentSecurityPolicy allows Giteon's own files and forms, and nothing else: no scripts or styles within a page.
const ContentSecurityPolicy = "default-src 'none'; style-src 'self'; script-src 'self'; font-src 'self'; img-src 'self'; " +
	"form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

type content struct {
	Title string
	Forge string

	// Signed in.
	Person       string
	Repositories []forge.Repository
	Working      map[int64][]string // names of the person's agents in a repository
	Waiting      []forge.Waiting    // pull requests in them that the person may decide about
	MoreWaiting  bool               // there may be others
	NoWaiting    bool               // they couldn't be read
	Skipped      int                // repositories about which the forge's answer is too long
	More         bool
	Agents       *agentsPage     // instead of the repositories
	Repository   *repositoryPage // the same
	Task         *taskPage       // the same
	Code         *codePage       // the same
	Pull         *pullPage       // the same
	Issues       *issuePage      // the same

	Front string // for everybody who isn't signed in: the address of this Giteon, without a slash

	// Something is wrong, or has ended.
	Text, Link, Action, RequestID string
	Written                       []string // in the form that somebody has sent
	Longer                        bool     // there is more of that

	status int
	to     string // leads there instead
	ended  string // why a form hasn't done what it was for
}

type site struct {
	auth      *auth.Service
	forge     *forge.Client
	agents    *agents.Service
	tasks     *tasks.Service
	url       *url.URL
	publicURL string
	log       *slog.Logger
	looks     *looks
	sending   *looks // texts of people
	pictures  *looks
	unread    *unread
	known     *known
}

// Register adds the pages to mux. Browsers reach Giteon at self, and the forge at forgeURL.
func Register(mux *http.ServeMux, service *auth.Service, client *forge.Client, working *agents.Service, given *tasks.Service, self, forgeURL *url.URL, log *slog.Logger) {
	s := &site{auth: service, forge: client, agents: working, tasks: given, url: self, publicURL: forgeURL.JoinPath("/").String(), log: log, looks: newLooks(pagesAtOnce, pagesOne), sending: newLooks(pagesAtOnce, 1), pictures: newLooks(picturesAtOnce, picturesOne), unread: newUnread(), known: newKnown()}
	mux.HandleFunc("GET /{$}", s.home)
	s.registerAgents(mux)
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.auth.Begin(w), http.StatusSeeOther)
	})
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /auth/logout", s.signOut)
	mux.HandleFunc("GET /auth/signed-out", s.signedOut)
	mux.HandleFunc("GET /static/", serveFile)
	mux.HandleFunc("GET /repositories/{id}", s.repository)
	s.registerCode(mux)
	s.registerTasks(mux)
	s.registerPulls(mux)
	s.registerIssues(mux)
	mux.HandleFunc("/", s.notFound)
}

func (s *site) home(w http.ResponseWriter, r *http.Request) {
	c := content{Title: "Repositories", Forge: s.publicURL}
	err := s.auth.Do(r, func(ctx context.Context, access string) error {
		user, err := s.forge.User(ctx, access)
		if err != nil {
			return err
		}
		c.Person = user.Login
		if c.Repositories, c.Skipped, c.More, err = s.forge.Repositories(ctx, access, forge.ByLastUpdate, 1, 50); err != nil {
			return err
		}
		writes := map[int64]bool{} // an agent may not do more than its owner
		for _, r := range c.Repositories {
			writes[r.ID] = r.Permissions.Push && !r.Archived
		}
		if c.Waiting, c.MoreWaiting, err = s.waiting(ctx, access, writes, c.More || c.Skipped > 0); errors.Is(err, forge.ErrUnavailable) {
			c.NoWaiting = true // the rest of the page doesn't need it
		} else if err != nil {
			return err
		}
		places, err := s.agents.AccessOf(ctx, user.ID)
		c.Working = map[int64][]string{}
		for _, p := range places {
			if writes[p.Repository] {
				c.Working[p.Repository] = append(c.Working[p.Repository], p.Agent.Name)
			}
		}
		return err
	})
	if errors.Is(err, forge.ErrSignedOut) {
		s.show(w, r, http.StatusOK, content{Front: strings.TrimSuffix(s.url.String(), "/")})
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	s.show(w, r, http.StatusOK, c)
}

// waiting returns the pull requests that this person may decide about, the last changed first. The forge also tells about
// public repositories of others, so only those count in which the person may write. If they have others than those in
// writes, Giteon doesn't know that about some. More says that there may be other pull requests.
func (s *site) waiting(ctx context.Context, access string, writes map[int64]bool, others bool) (list []forge.Waiting, more bool, err error) {
	if !others && !slices.Contains(slices.Collect(maps.Values(writes)), true) {
		return nil, false, nil
	}
	const looked, shown = 50, 5
	ctx, cancel := context.WithTimeout(ctx, LongestLook/3)
	defer cancel()
	if list, more, err = s.forge.Waiting(ctx, access, looked); err != nil {
		return nil, false, err
	}
	list = slices.DeleteFunc(list, func(w forge.Waiting) bool {
		_, known := writes[w.Repository.ID]
		more = more || others && !known
		return !writes[w.Repository.ID] || w.PullRequest.Draft
	})
	return list[:min(len(list), shown)], more || len(list) > shown, nil
}

// notFound doesn't say whether something is there that the person may not see.
func (s *site) notFound(w http.ResponseWriter, r *http.Request) {
	s.show(w, r, http.StatusNotFound, content{Title: "There is nothing here",
		Text: "The address may be wrong, or the page has moved. It may also be something that you can't see.", Link: "/", Action: "Go to your repositories"})
}

func (s *site) callback(w http.ResponseWriter, r *http.Request) {
	to := "/"
	if c, err := r.Cookie(wantedCookie); err == nil {
		to = wantedAddress(c.Value)
	}
	if err := s.auth.Finish(w, r); err != nil {
		s.fail(w, r, err) // the cookie stays, for the next try
		return
	}
	if to != "/" {
		setWanted(w, "", -1)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// wantedCookie remembers what somebody wanted to see of a repository before signing in: the address after this beginning.
const (
	wantedCookie = "__Host-giteon-wanted"
	repositories = "/repositories/"
)

var wantedPage = regexp.MustCompile(`^[1-9][0-9]*(/(tasks|pulls)/[1-9][0-9]*|/issues/new|/(issues|pulls)(\?[!"$-\[\]-~]*)?|/(files|commits)([/?][!"$-\[\]-~]*)?)?$`) // without # and \

// wantedAddress is that of a page about a repository, or the first page for anything else. So nobody can use this to send people elsewhere.
func wantedAddress(value string) string {
	rest, err := url.QueryUnescape(value)
	if err != nil || !wantedPage.MatchString(rest) {
		return "/"
	}
	if u, err := url.Parse(repositories + rest); err != nil || path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return "/"
	}
	return repositories + rest
}

func setWanted(w http.ResponseWriter, value string, seconds int) {
	if value = url.QueryEscape(value); len(value) > 2000 {
		value = value[:strings.Index(value+"%2F", "%2F")] // only the number
	}
	http.SetCookie(w, &http.Cookie{Name: wantedCookie, Value: value, Path: "/", MaxAge: seconds, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// signInFor lets somebody sign in and leads them to what they wanted then. The forge's page about a repository has a link here, and so has the
// text of a proposal.
func (s *site) signInFor(w http.ResponseWriter, r *http.Request, wanted string) {
	setWanted(w, wanted, 600)
	// If the forge refuses even new tokens, leading there by itself would go in a circle. And nobody would see again what they have written.
	if written, longer := unsaid(r); s.auth.HasSession(r) || len(written) > 0 || longer {
		s.show(w, r, http.StatusUnauthorized, content{Title: "Your sign-in has ended",
			Text: "Sign in again, and you get to the page.", Link: "/auth/login", Action: "Sign in"})
		return
	}
	http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
}

func (s *site) signOut(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.End(w, r); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/auth/signed-out", http.StatusSeeOther)
}

func (s *site) signedOut(w http.ResponseWriter, r *http.Request) {
	s.show(w, r, http.StatusOK, content{Title: "You are signed out of Giteon",
		Text: "This browser may still be signed in to the forge. If other people use it, sign out there too.",
		Link: s.forgeSignIn(), Action: "Go to the forge"})
}

// forgeSignIn is the forge's first page for whoever is signed in there. Its plain address leads everybody else to Giteon.
func (s *site) forgeSignIn() string { return s.publicURL + "user/login" }

func (s *site) fail(w http.ResponseWriter, r *http.Request, err error) {
	id := w.Header().Get(api.RequestID)
	status, c := http.StatusInternalServerError, content{Title: "Something went wrong here",
		Text: "Try again in a moment. If it stays like this, tell the administrator the number below.", Link: "/", Action: "Try again", RequestID: id}
	switch {
	case errors.Is(err, auth.ErrDeclined):
		status, c = http.StatusForbidden, content{Title: "You are not signed in",
			Text: "Giteon can only show your repositories if you let it act for you.", Link: "/auth/login", Action: "Sign in"}
	case errors.Is(err, auth.ErrStale):
		status, c = http.StatusBadRequest, content{Title: "That sign-in didn't finish",
			Text: "It may have taken too long, or was started in another window.", Link: "/auth/login", Action: "Sign in again"}
	case errors.Is(err, forge.ErrConsent):
		status, c = http.StatusForbidden, content{Title: "Giteon needs more access",
			Text: "You once let Giteon do less for you than it needs. In the forge's settings, under Applications, revoke Giteon's access. Then sign in here again.",
			Link: s.publicURL + "user/settings/applications", Action: "Go to the forge's settings"}
	case errors.Is(err, forge.ErrForbidden):
		status, c = http.StatusForbidden, content{Title: "Your account is not ready",
			Text: "The forge doesn't let you in yet. It may want a new password or a second factor from you.", Link: s.forgeSignIn(), Action: "Go to the forge"}
	case errors.Is(err, forge.ErrUnavailable):
		status = http.StatusServiceUnavailable
		c.Title = "The forge doesn't answer"
	}
	if status >= 500 || errors.Is(err, auth.ErrStale) {
		s.log.ErrorContext(r.Context(), "request failed", "id", id, "error", err)
	}
	s.show(w, r, status, c)
}

// show is for pages that nobody has to wait for, and above all for those that say what is wrong.
func (s *site) show(w http.ResponseWriter, r *http.Request, status int, c content) {
	c.Written, c.Longer = unsaid(r)
	made, err := s.make(c)
	if err != nil {
		s.log.Error("page failed", "error", err)
		http.Error(w, "Something went wrong here.", http.StatusInternalServerError)
		return
	}
	s.send(w, status, made)
}

func (s *site) make(c content) ([]byte, error) {
	var b bytes.Buffer
	err := page.Execute(&b, c)
	return bytes.Clone(b.Bytes()), err // people can take long to read it, and the buffer can have room for as much again
}

func (s *site) send(w http.ResponseWriter, status int, made []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(made)
}
