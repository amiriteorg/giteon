// Package web serves the pages. They need no script.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/amiriteorg/giteon/assets"
	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/api"
	"github.com/amiriteorg/giteon/internal/auth"
	"github.com/amiriteorg/giteon/internal/forge"
)

var (
	//go:embed page.html
	pageSource string
	//go:embed style.css
	style string

	page = template.Must(template.New("page").Parse(pageSource))
)

// ContentSecurityPolicy allows the one style sheet, the icon and Giteon's own forms, and nothing else.
var ContentSecurityPolicy = func() string {
	hash := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) +
		"'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
}()

type content struct {
	Title string
	Style template.HTML
	Forge string

	// Signed in.
	Person       string
	Repositories []forge.Repository
	Skipped      int // repositories about which the forge's answer is too long
	More         bool
	Agents       *agentsPage // instead of the repositories

	// Not signed in, or something is wrong.
	Text, Link, Action, RequestID string
}

type site struct {
	auth      *auth.Service
	forge     *forge.Client
	agents    *agents.Service
	url       *url.URL
	publicURL string
	log       *slog.Logger
}

// Register adds the pages to mux. Browsers reach Giteon at self, and the forge at forgeURL.
func Register(mux *http.ServeMux, service *auth.Service, client *forge.Client, working *agents.Service, self, forgeURL *url.URL, log *slog.Logger) {
	s := &site{service, client, working, self, forgeURL.JoinPath("/").String(), log}
	mux.HandleFunc("GET /{$}", s.home)
	s.registerAgents(mux)
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.auth.Begin(w), http.StatusSeeOther)
	})
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /auth/logout", s.signOut)
	mux.HandleFunc("GET /auth/signed-out", s.signedOut)
	mux.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(assets.Icon)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		s.show(w, http.StatusNotFound, content{Title: "There is nothing here",
			Text: "The address may be wrong, or the page has moved.", Link: "/", Action: "Go to your repositories"})
	})
}

func (s *site) home(w http.ResponseWriter, r *http.Request) {
	c := content{Title: "Repositories", Forge: s.publicURL}
	err := s.auth.Do(r, func(ctx context.Context, access string) error {
		user, err := s.forge.User(ctx, access)
		if err != nil {
			return err
		}
		c.Person = user.Login
		c.Repositories, c.Skipped, c.More, err = s.forge.Repositories(ctx, access, forge.ByLastUpdate, 1, 50)
		return err
	})
	if errors.Is(err, forge.ErrSignedOut) {
		s.show(w, http.StatusOK, content{Title: "Git hosting for people and coding agents",
			Text: "Sign in to see your repositories. For now, you need an account that an administrator made for you.",
			Link: "/auth/login", Action: "Sign in"})
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	s.show(w, http.StatusOK, c)
}

func (s *site) callback(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.Finish(w, r); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *site) signOut(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.End(w, r); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/auth/signed-out", http.StatusSeeOther)
}

func (s *site) signedOut(w http.ResponseWriter, _ *http.Request) {
	s.show(w, http.StatusOK, content{Title: "You are signed out of Giteon",
		Text: "This browser may still be signed in to the forge. If other people use it, sign out there too.",
		Link: s.publicURL, Action: "Go to the forge"})
}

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
			Text: "The forge doesn't let you in yet. It may want a new password or a second factor from you.", Link: s.publicURL, Action: "Go to the forge"}
	case errors.Is(err, forge.ErrUnavailable):
		status = http.StatusServiceUnavailable
		c.Title = "The forge doesn't answer"
	}
	if status >= 500 || errors.Is(err, auth.ErrStale) {
		s.log.ErrorContext(r.Context(), "request failed", "id", id, "error", err)
	}
	s.show(w, status, c)
}

func (s *site) show(w http.ResponseWriter, status int, c content) {
	c.Style = template.HTML("<style>" + style + "</style>")
	var b bytes.Buffer
	if err := page.Execute(&b, c); err != nil {
		s.log.Error("page failed", "error", err)
		http.Error(w, "Something went wrong here.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}
