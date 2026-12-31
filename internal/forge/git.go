package forge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Writers returns the names of the people who may write to a repository. That is good enough for showing them, and not for
// deciding anything: it names those to whom an issue can be assigned, so also people whose account was locked or whose
// team may write issues only.
func (c *Client) Writers(ctx context.Context, access string, r Repository) (map[int64]string, error) {
	var list []User
	if _, err := c.get(ctx, access, "repos/"+r.FullName+"/assignees", nil, &list); err != nil {
		return nil, err
	}
	names := map[int64]string{}
	for _, u := range list {
		names[u.ID] = u.Login
	}
	return names, nil
}

// Share gives an account a permission for a repository: read or write.
func (c *Client) Share(ctx context.Context, access string, r Repository, account, permission string) error {
	return c.send(ctx, access, http.MethodPut, "repos/"+r.FullName+"/collaborators/"+account, map[string]string{"permission": permission})
}

// Unshare takes it away.
func (c *Client) Unshare(ctx context.Context, access string, r Repository, account string) error {
	err := c.send(ctx, access, http.MethodDelete, "repos/"+r.FullName+"/collaborators/"+account, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// GitRequest is one of the three requests of Git over HTTP.
type GitRequest struct {
	Method, Path string // info/refs, git-upload-pack or git-receive-pack
	Query        url.Values
	Header       http.Header
	Body         io.Reader
}

// GitAnswer is Forgejo's. Close the body.
type GitAnswer struct {
	ContentType string
	Body        io.ReadCloser
}

// Git passes a request on as an account. It takes as long as ctx allows.
func (c *Client) Git(ctx context.Context, account, token string, r Repository, q GitRequest) (*GitAnswer, error) {
	target := c.base.JoinPath(r.FullName+".git", q.Path)
	target.RawQuery = q.Query.Encode()
	req, err := http.NewRequestWithContext(ctx, q.Method, target.String(), q.Body)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"Accept", "Content-Type", "Content-Encoding", "Git-Protocol"} {
		if v := q.Header.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
	req.SetBasicAuth(account, token)
	res, err := c.git.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, cause(err))
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("%w: status %d for %s", ErrUnavailable, res.StatusCode, q.Path)
	}
	return &GitAnswer{res.Header.Get("Content-Type"), res.Body}, nil
}
