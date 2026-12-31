package forge

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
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

// Git passes a request on with somebody's access token. It takes as long as ctx allows.
func (c *Client) Git(ctx context.Context, access string, r Repository, q GitRequest) (*GitAnswer, error) {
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
	req.SetBasicAuth("oauth2", access) // Forgejo knows the person by the token, and ignores the name
	res, err := c.git.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, cause(err))
	}
	kind := res.Header.Get("Content-Type")
	switch {
	case res.StatusCode == http.StatusOK && strings.HasPrefix(kind, "application/x-git-"):
	case res.StatusCode == http.StatusOK, res.StatusCode == http.StatusForbidden, res.StatusCode == http.StatusNotFound:
		// An archived repository, for example. Somebody whose account is locked gets a page that says so, with status 200.
		_ = res.Body.Close()
		return nil, fmt.Errorf("%w: status %d and %q for %s", ErrForbidden, res.StatusCode, kind, q.Path)
	default:
		_ = res.Body.Close()
		return nil, fmt.Errorf("%w: status %d for %s", ErrUnavailable, res.StatusCode, q.Path)
	}
	return &GitAnswer{kind, res.Body}, nil
}
