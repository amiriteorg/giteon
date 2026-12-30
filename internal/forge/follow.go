package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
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

// Refs returns all refs of a repository, as they were at one moment.
func (c *Client) Refs(ctx context.Context, access string, r Repository) ([]Ref, error) {
	if r.Empty { // Forgejo would say that they can't be found
		return nil, nil
	}
	var refs []Ref
	_, err := c.get(ctx, access, "repos/"+r.FullName+"/git/refs", nil, &refs)
	if err == nil && len(refs) == 0 {
		err = fmt.Errorf("%w: no refs in a repository that isn't empty", ErrUnavailable)
	}
	for _, ref := range refs {
		if ref.Name == "" || ref.Object.ID == "" {
			err = fmt.Errorf("%w: a ref without a name or an object", ErrUnavailable)
		}
	}
	return refs, err
}

// PullRequests returns those that changed at this time or later.
func (c *Client) PullRequests(ctx context.Context, access string, r Repository, since time.Time) ([]PullRequest, error) {
	if !r.PullRequests { // Forgejo would say that they can't be found
		return nil, nil
	}
	var all []PullRequest
	const limit = 50
	for page := 1; ; page++ {
		var list []PullRequest
		// The last changed ones come first. One that changes while we read moves to a page that we have read already.
		// Its message, or the next look, brings it.
		_, err := c.get(ctx, access, "repos/"+r.FullName+"/pulls", url.Values{"state": {"all"}, "sort": {"recentupdate"},
			"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}, &list)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			if p.Number <= 0 || p.State != "open" && p.State != "closed" {
				return nil, fmt.Errorf("%w: a pull request without a number or a state", ErrUnavailable)
			}
			if p.UpdatedAt.Before(since) {
				return all, nil
			}
			all = append(all, p)
		}
		if len(list) < limit {
			return all, nil
		}
	}
}

type hook struct {
	ID     int64             `json:"id"`
	Config map[string]string `json:"config"`
}

// Follow lets the account reader see the repository, and makes Forgejo send signed messages about it to address. The
// access token has to be a repository administrator's. Doing it again replaces what the first time made.
func (c *Client) Follow(ctx context.Context, access string, r Repository, reader, address, secret string) error {
	if err := c.send(ctx, access, http.MethodPut, "repos/"+r.FullName+"/collaborators/"+reader, map[string]string{"permission": "read"}); err != nil {
		return err
	}
	if err := c.deleteHooks(ctx, access, r, address); err != nil {
		return err
	}
	return c.send(ctx, access, http.MethodPost, "repos/"+r.FullName+"/hooks", map[string]any{
		"type": "forgejo", "active": true, "events": []string{"create", "delete", "push", "pull_request", "pull_request_sync"},
		"config": map[string]string{"url": address, "content_type": "json", "secret": secret}})
}

// Unfollow undoes Follow.
func (c *Client) Unfollow(ctx context.Context, access string, r Repository, reader, address string) error {
	if err := c.deleteHooks(ctx, access, r, address); err != nil {
		return err
	}
	err := c.send(ctx, access, http.MethodDelete, "repos/"+r.FullName+"/collaborators/"+reader, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (c *Client) deleteHooks(ctx context.Context, access string, r Repository, address string) error {
	var hooks []hook
	if _, err := c.get(ctx, access, "repos/"+r.FullName+"/hooks", url.Values{"limit": {"50"}}, &hooks); err != nil {
		return err
	}
	for _, h := range hooks {
		if h.Config["url"] != address {
			continue
		}
		err := c.send(ctx, access, http.MethodDelete, "repos/"+r.FullName+"/hooks/"+strconv.FormatInt(h.ID, 10), nil)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}
