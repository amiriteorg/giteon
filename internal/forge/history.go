package forge

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Commit is a commit as the forge describes it. All texts in it, and both times, are what its author wrote.
type Commit struct {
	ID      string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Parents []struct {
		ID string `json:"sha"`
	} `json:"parents"`
	Content struct {
		Message string `json:"message"`
		Author  struct {
			Name string    `json:"name"`
			Date time.Time `json:"date"`
		} `json:"author"`
		Committer struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
	Stats struct {
		Additions int `json:"additions"`
		Deletions int `json:"deletions"`
	} `json:"stats"`
}

// Subject is the first line of the message, or for the merge of a pull request what that is called.
func (c Commit) Subject() string {
	subject, rest, _ := strings.Cut(strings.TrimSpace(c.Content.Message), "\n")
	subject = strings.TrimSpace(subject)
	pull, merged := strings.CutPrefix(subject, "Merge pull request ")
	if !merged {
		return subject
	}
	if end := strings.LastIndex(pull, "' (#"); end > 1 && pull[0] == '\'' { // the forge: 'Title' (#1) from here into there
		return pull[1:end]
	}
	title, _, _ := strings.Cut(strings.TrimSpace(rest), "\n") // GitHub: the title comes below
	return cmp.Or(strings.TrimSpace(title), subject)
}

// Commits returns the last ones up to the commit from, without those that the commit not has too, if it is set. The
// newest come first. Total says how many there are, and skipped how many the forge says too much about.
func (c *Client) Commits(ctx context.Context, access string, r Repository, from, not string, most int) (list []Commit, skipped, total int, err error) {
	query := url.Values{"sha": {from}, "stat": {"true"}, "files": {"false"}, "verification": {"false"}}
	if not != "" {
		query.Set("not", not)
	}
	list, skipped, total, err = readPage[Commit](ctx, c, access, "repos/"+r.FullName+"/commits", query, 1, most, maxAnswer)
	for _, one := range list {
		if one.ID == "" {
			return nil, 0, 0, fmt.Errorf("%w: a commit without a name", ErrUnavailable)
		}
	}
	return list, skipped, total, err
}

// Branch is a branch and its last commit.
type Branch struct {
	Name   string `json:"name"`
	Commit struct {
		ID   string    `json:"id"`
		Date time.Time `json:"timestamp"`
	} `json:"commit"`
}

// Branches returns the first ones of a repository, and how many there are.
func (c *Client) Branches(ctx context.Context, access string, r Repository, most int) (list []Branch, total int, err error) {
	list, _, total, err = readPage[Branch](ctx, c, access, "repos/"+r.FullName+"/branches", url.Values{}, 1, most, maxAnswer)
	for _, one := range list {
		if one.Name == "" || one.Commit.ID == "" {
			return nil, 0, fmt.Errorf("%w: a branch without a name or a commit", ErrUnavailable)
		}
	}
	return list, total, err
}

// OpenPull is a pull request that waits for a decision.
type OpenPull struct {
	Number  int64  `json:"number"`
	Title   string `json:"title"`
	Draft   bool   `json:"draft"`
	HTMLURL string `json:"html_url"`
	User    User   `json:"user"`
	Head    struct {
		Ref        string `json:"ref"`
		ID         string `json:"sha"`
		Repository int64  `json:"repo_id"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		ID  string `json:"sha"`
	} `json:"base"`
	UpdatedAt time.Time `json:"updated_at"`
}

// OpenPulls returns the ones that changed last, and how many there are.
func (c *Client) OpenPulls(ctx context.Context, access string, r Repository, most int) (list []OpenPull, total int, err error) {
	if !r.PullRequests {
		return nil, 0, nil
	}
	list, _, total, err = readPage[OpenPull](ctx, c, access, "repos/"+r.FullName+"/pulls", url.Values{"state": {"open"}, "sort": {"recentupdate"}}, 1, most, maxAnswer)
	for _, one := range list {
		if one.Number <= 0 || one.Head.ID == "" || one.Base.ID == "" {
			return nil, 0, fmt.Errorf("%w: a pull request without a number or a commit", ErrUnavailable)
		}
	}
	return list, total, err
}

// Waiting is an open pull request in any repository.
type Waiting struct {
	Number      int64     `json:"number"`
	Title       string    `json:"title"`
	HTMLURL     string    `json:"html_url"`
	User        User      `json:"user"`
	UpdatedAt   time.Time `json:"updated_at"`
	PullRequest struct {
		Draft bool `json:"draft"`
	} `json:"pull_request"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// Waiting returns the open pull requests that changed last, in all repositories that the person may see.
func (c *Client) Waiting(ctx context.Context, access string, most int) (list []Waiting, err error) {
	list, _, _, err = readPage[Waiting](ctx, c, access, "repos/issues/search", url.Values{"type": {"pulls"}, "state": {"open"}, "sort": {"recentupdate"}}, 1, most, maxAnswer)
	for _, one := range list {
		if one.Number <= 0 || one.Repository.ID <= 0 {
			return nil, fmt.Errorf("%w: a pull request without a number or a repository", ErrUnavailable)
		}
	}
	return list, err
}
