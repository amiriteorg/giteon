// Package api serves Giteon's HTTP API, which api/openapi.yaml describes. Every answer about a repository comes
// from Forgejo, asked as the person who sent the request.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/auth"
	"github.com/amiriteorg/giteon/internal/changes"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

const (
	defaultLimit = 30
	maxLimit     = 50 // Forgejo's own maximum
	maxPage      = 100_000
)

type api struct {
	auth    *auth.Service
	forge   *forge.Client
	changes *changes.Service
	agents  *agents.Service
	tasks   *tasks.Service
	url     *url.URL // where people and agents reach Giteon
	log     *slog.Logger
	copies  copies
}

// Register adds the API's routes to mux.
func Register(mux *http.ServeMux, service *auth.Service, client *forge.Client, followed *changes.Service, working *agents.Service, given *tasks.Service, url *url.URL, log *slog.Logger) {
	a := &api{auth: service, forge: client, changes: followed, agents: working, tasks: given, url: url, log: log}
	a.registerAgents(mux)
	a.registerTasks(mux)
	a.registerTools(mux)
	mux.HandleFunc("GET /api/v1/me", a.me)
	mux.HandleFunc("GET /api/v1/repos", a.repositories)
	mux.HandleFunc("GET /api/v1/repos/{id}", a.with(func(forge.Repository) bool { return true },
		func(_ context.Context, w http.ResponseWriter, _ *http.Request, _ string, found forge.Repository) error {
			write(w, http.StatusOK, describe(found))
			return nil
		}))
	mux.HandleFunc("GET /api/v1/repos/{id}/following", a.with(reads, a.following))
	mux.HandleFunc("PUT /api/v1/repos/{id}/following", a.with(administrates, a.follow))
	mux.HandleFunc("DELETE /api/v1/repos/{id}/following", a.with(administrates, a.unfollow))
	mux.HandleFunc("GET /api/v1/repos/{id}/changes", a.with(reads, a.listChanges))
	mux.HandleFunc("GET /api/v1/repos/{id}/record", a.with(writes, a.record))
	mux.HandleFunc("POST /internal/webhooks/forge/{id}", a.receive)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { a.fail(w, r, forge.ErrNotFound) })
}

type person struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"full_name"`
}

func (a *api) me(w http.ResponseWriter, r *http.Request) {
	var user forge.User
	err := a.auth.Do(r, func(ctx context.Context, access string) (err error) {
		user, err = a.forge.User(ctx, access)
		return err
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	write(w, http.StatusOK, person{ID: strconv.FormatInt(user.ID, 10), Name: user.Login, FullName: user.FullName})
}

type repository struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Private       bool      `json:"private"`
	Archived      bool      `json:"archived"`
	Empty         bool      `json:"empty"`
	DefaultBranch string    `json:"default_branch"`
	ObjectFormat  string    `json:"object_format"`
	Permission    string    `json:"permission"`
	WebURL        string    `json:"web_url"`
	CloneURL      string    `json:"clone_url"`
	SSHURL        string    `json:"ssh_url"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func describe(r forge.Repository) repository {
	permission := "none"
	switch {
	case r.Permissions.Admin:
		permission = "admin"
	case r.Permissions.Push:
		permission = "write"
	case r.Permissions.Pull:
		permission = "read"
	}
	return repository{
		ID: strconv.FormatInt(r.ID, 10), Name: r.FullName, Description: r.Description,
		Private: r.Private, Archived: r.Archived, Empty: r.Empty,
		DefaultBranch: r.DefaultBranch, ObjectFormat: r.ObjectFormat, Permission: permission,
		WebURL: r.HTMLURL, CloneURL: r.CloneURL, SSHURL: r.SSHURL, UpdatedAt: r.UpdatedAt,
	}
}

func (a *api) repositories(w http.ResponseWriter, r *http.Request) {
	page, okPage := number(r, "cursor", 1, maxPage)
	limit, okLimit := number(r, "limit", defaultLimit, maxLimit)
	if !okPage || !okLimit {
		a.fail(w, r, errInvalid)
		return
	}
	var (
		list    []forge.Repository
		skipped int
		more    bool
	)
	err := a.auth.Do(r, func(ctx context.Context, access string) (err error) {
		list, skipped, more, err = a.forge.Repositories(ctx, access, forge.ByID, page, limit)
		return err
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	answer := struct {
		Repositories []repository `json:"repositories"`
		Skipped      int          `json:"skipped,omitempty"`
		NextCursor   string       `json:"next_cursor,omitempty"`
	}{Repositories: make([]repository, len(list)), Skipped: skipped}
	for i, item := range list {
		answer.Repositories[i] = describe(item)
	}
	if more {
		answer.NextCursor = strconv.Itoa(page + 1)
	}
	write(w, http.StatusOK, answer)
}

// number reads a query parameter between 1 and most, or returns otherwise if it is absent.
func number(r *http.Request, name string, otherwise, most int) (int, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return otherwise, true
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= 1 && n <= most
}

var errInvalid = errors.New("invalid request")

// fail answers with the same envelope as the contract with Hostile.
func (a *api) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, code, message := a.problem(w, r, err)
	write(w, status, map[string]any{"error": map[string]string{"code": code, "message": message, "correlation_id": w.Header().Get(RequestID)}})
}

// problem says what to answer to an error. The message is fixed text, so it can't give anything away.
func (a *api) problem(w http.ResponseWriter, r *http.Request, err error) (status int, code, message string) {
	status, code, message = http.StatusInternalServerError, "internal", "Something went wrong here. Try again later."
	switch {
	case errors.Is(err, errInvalid), errors.Is(err, changes.ErrCursor):
		status, code, message = http.StatusBadRequest, "invalid_request", "A parameter has a value that is not allowed."
	case errors.Is(err, changes.ErrSignature):
		status, code, message = http.StatusUnauthorized, "unauthenticated", "The signature is wrong."
	case errors.Is(err, changes.ErrNotFollowed):
		status, code, message = http.StatusConflict, "not_followed", "Giteon does not follow this repository."
	case errors.Is(err, changes.ErrBusy):
		status, code, message = http.StatusConflict, "busy", "Somebody else is changing this at the moment. Try again."
	case errors.Is(err, errCopies):
		status, code, message = http.StatusTooManyRequests, "too_many", "Giteon sends at most two copies to you at the same time, and only some to everybody. Try again when one has ended."
	case errors.Is(err, changes.ErrLostCursor):
		status, code, message = http.StatusGone, "cursor_lost", "Some changes may be missing after this cursor. Get a new one by asking without a cursor, and then read the current state."
	case errors.Is(err, forge.ErrSignedOut):
		status, code, message = http.StatusUnauthorized, "unauthenticated", "Sign in first."
	case errors.Is(err, forge.ErrForbidden):
		status, code, message = http.StatusForbidden, "forbidden", "Your account may not do this."
	case errors.Is(err, forge.ErrNotFound):
		status, code, message = http.StatusNotFound, "not_found", "There is nothing here that you may see."
	case errors.Is(err, forge.ErrUnavailable):
		status, code, message = http.StatusServiceUnavailable, "unavailable", "The forge does not answer. Try again later."
	default:
		if s, c, m := failAgent(err); s != 0 {
			status, code, message = s, c, m
		}
	}
	if after := agents.Again(err); after > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(after))
	}
	if status >= 500 {
		a.log.ErrorContext(r.Context(), "request failed", "id", w.Header().Get(RequestID), "error", err)
	}
	return status, code, message
}

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
