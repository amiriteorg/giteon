package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Ref is a branch, a tag, or the head of a pull request (refs/pull/12/head).
type Ref struct {
	Name   string `json:"ref"`
	Object struct {
		ID string `json:"sha"`
	} `json:"object"`
}

// PullRequest is the part of a pull request that Giteon keeps track of.
type PullRequest struct {
	Number    int64     `json:"number"`
	State     string    `json:"state"` // open or closed
	Merged    bool      `json:"merged"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Refs returns all refs of a repository, as they were at one moment. It leaves out names that aren't UTF-8. Forgejo
// replaces what isn't, so two of them can look the same.
func (c *Client) Refs(ctx context.Context, access string, r Repository) ([]Ref, error) {
	var refs []Ref
	_, err := c.getList(ctx, access, "repos/"+r.FullName+"/git/refs", nil, &refs)
	if r.Empty && errors.Is(err, ErrNotFound) { // it means that there is no branch, but there can be tags
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("%w: a list without refs", ErrUnavailable)
	}
	for _, ref := range refs {
		if ref.Name == "" || ref.Object.ID == "" {
			return nil, fmt.Errorf("%w: a ref without a name or an object", ErrUnavailable)
		}
	}
	return slices.DeleteFunc(refs, func(ref Ref) bool { return strings.ContainsRune(ref.Name, utf8.RuneError) }), nil
}

func (p PullRequest) check() error {
	if p.Number <= 0 || p.State != "open" && p.State != "closed" {
		return fmt.Errorf("%w: a pull request without a number or a state", ErrUnavailable)
	}
	return nil
}

// PullRequest returns one, or ErrNotFound.
func (c *Client) PullRequest(ctx context.Context, access string, r Repository, number int64) (p PullRequest, err error) {
	if _, err = c.getList(ctx, access, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10), nil, &p); err == nil {
		err = p.check()
	}
	return p, err
}

// PullRequests returns those that changed at this time or later, and how many there are in all. The last changed ones
// come first, so one that changes while we read moves to a page that we have read already, and is missing.
func (c *Client) PullRequests(ctx context.Context, access string, r Repository, since time.Time) (all []PullRequest, total int, err error) {
	const limit = 50
	for page := 1; ; page++ {
		var list []PullRequest
		header, err := c.getList(ctx, access, "repos/"+r.FullName+"/pulls", url.Values{"state": {"all"}, "sort": {"recentupdate"},
			"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}, &list)
		if err != nil {
			return nil, 0, err
		}
		if total, err = strconv.Atoi(header.Get("X-Total-Count")); err != nil {
			return nil, 0, fmt.Errorf("%w: the number of pull requests is missing", ErrUnavailable)
		}
		for _, p := range list {
			if err := p.check(); err != nil {
				return nil, 0, err
			}
			if p.UpdatedAt.Before(since) {
				return all, total, nil
			}
			all = append(all, p)
		}
		if len(list) < limit {
			return all, total, nil
		}
	}
}

type hook struct {
	ID     int64             `json:"id"`
	Config map[string]string `json:"config"`
}

// Follow lets the account reader see the repository, and makes Forgejo send signed messages about it to address. The
// access token has to be a repository administrator's. Doing it again replaces what the first time made. Two at the same
// time could remove each other's.
func (c *Client) Follow(ctx context.Context, access string, r Repository, reader, address, secret string) error {
	if err := c.send(ctx, access, http.MethodPut, "repos/"+r.FullName+"/collaborators/"+reader, map[string]string{"permission": "read"}); err != nil {
		return err
	}
	old, err := c.hooks(ctx, access, r, address)
	if err != nil {
		return err
	}
	// The new one first, so that there is always one.
	err = c.send(ctx, access, http.MethodPost, "repos/"+r.FullName+"/hooks", map[string]any{
		"type": "forgejo", "active": true, "events": []string{"create", "delete", "push", "pull_request", "pull_request_sync"},
		"config": map[string]string{"url": address, "content_type": "json", "secret": secret}})
	if err != nil {
		return err
	}
	return c.deleteHooks(ctx, access, r, old)
}

// Unfollow undoes Follow.
func (c *Client) Unfollow(ctx context.Context, access string, r Repository, reader, address string) error {
	hooks, err := c.hooks(ctx, access, r, address)
	if err != nil {
		return err
	}
	if err := c.deleteHooks(ctx, access, r, hooks); err != nil {
		return err
	}
	err = c.send(ctx, access, http.MethodDelete, "repos/"+r.FullName+"/collaborators/"+reader, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// hooks returns the ids of those that send to this address.
func (c *Client) hooks(ctx context.Context, access string, r Repository, address string) (ids []int64, err error) {
	const limit = 50
	for page := 1; ; page++ {
		var list []hook
		if _, err := c.get(ctx, access, "repos/"+r.FullName+"/hooks", url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}, &list); err != nil {
			return nil, err
		}
		for _, h := range list {
			if h.Config["url"] == address {
				ids = append(ids, h.ID)
			}
		}
		if len(list) < limit {
			return ids, nil
		}
	}
}

func (c *Client) deleteHooks(ctx context.Context, access string, r Repository, ids []int64) error {
	for _, id := range ids {
		err := c.send(ctx, access, http.MethodDelete, "repos/"+r.FullName+"/hooks/"+strconv.FormatInt(id, 10), nil)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}
