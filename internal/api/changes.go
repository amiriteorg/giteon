package api

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/amiriteorg/giteon/internal/changes"
	"github.com/amiriteorg/giteon/internal/forge"
)

// with finds the repository in the path, as the person who asks, and hands it on if they may do this.
func (a *api) with(may func(forge.Repository) bool, next func(ctx context.Context, w http.ResponseWriter, r *http.Request, access string, repository forge.Repository) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			a.fail(w, r, forge.ErrNotFound)
			return
		}
		err = a.auth.Do(r, func(ctx context.Context, access string) error {
			repository, err := a.forge.Repository(ctx, access, id)
			if err != nil {
				return err
			}
			if !may(repository) {
				return forge.ErrForbidden
			}
			return next(ctx, w, r, access, repository)
		})
		if err != nil {
			a.fail(w, r, err)
		}
	}
}

func reads(r forge.Repository) bool         { return r.Permissions.Pull }
func administrates(r forge.Repository) bool { return r.Permissions.Admin }

type following struct {
	State     string     `json:"state"`
	Problem   string     `json:"problem,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

func (a *api) following(ctx context.Context, w http.ResponseWriter, _ *http.Request, _ string, repository forge.Repository) error {
	status, err := a.changes.Status(ctx, repository.ID)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, following(status))
	return nil
}

func (a *api) follow(ctx context.Context, w http.ResponseWriter, r *http.Request, access string, repository forge.Repository) error {
	if err := a.changes.Follow(ctx, access, repository); err != nil {
		return err
	}
	return a.following(ctx, w, r, access, repository)
}

func (a *api) unfollow(ctx context.Context, w http.ResponseWriter, _ *http.Request, access string, repository forge.Repository) error {
	if err := a.changes.Unfollow(ctx, access, repository); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type change struct {
	ID     string    `json:"id"`
	Kind   string    `json:"kind"`
	Name   string    `json:"name"`
	Before *string   `json:"before"`
	After  *string   `json:"after"`
	SeenAt time.Time `json:"seen_at"`
}

func (a *api) listChanges(ctx context.Context, w http.ResponseWriter, r *http.Request, _ string, repository forge.Repository) error {
	limit, ok := number(r, "limit", defaultLimit, maxLimit)
	after := changes.Newest
	if raw := r.URL.Query().Get("after"); raw != "" {
		var err error
		after, err = strconv.ParseInt(raw, 10, 64)
		ok = ok && err == nil && after >= 0
	}
	if !ok {
		return errInvalid
	}
	list, err := a.changes.List(ctx, repository.ID, after, limit)
	if err != nil {
		return err
	}
	answer := struct {
		Changes []change `json:"changes"`
		Cursor  string   `json:"cursor"`
	}{Changes: make([]change, len(list)), Cursor: strconv.FormatInt(max(after, 0), 10)}
	for i, c := range list {
		answer.Cursor = strconv.FormatInt(c.ID, 10)
		answer.Changes[i] = change{ID: answer.Cursor, Kind: c.Kind, Name: c.Name, Before: c.Before, After: c.After, SeenAt: c.SeenAt}
	}
	write(w, http.StatusOK, answer)
	return nil
}

// receive takes Forgejo's messages. No person sends them, so the signature is all there is to check.
func (a *api) receive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		a.fail(w, r, forge.ErrNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		a.fail(w, r, errInvalid)
		return
	}
	if err := a.changes.Receive(r.Context(), id, body, r.Header.Get("X-Forgejo-Signature")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
