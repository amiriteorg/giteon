package forge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
}

// One page needs several of these lists, so they get less than others. It is enough for 6 KB about each of 40 commits.
const maxHistory = 256 << 10

// Subject is the first line of the message, or for the merge of a pull request what that is called.
func (c Commit) Subject() string {
	subject, rest, _ := strings.Cut(strings.TrimSpace(c.Content.Message), "\n")
	subject = strings.TrimSpace(subject)
	pull, merged := strings.CutPrefix(subject, "Merge pull request ")
	if !merged {
		return cut(subject)
	}
	if end := strings.LastIndex(pull, "' (#"); end > 1 && pull[0] == '\'' { // the forge: 'Title' (#1) from here into there
		return cut(pull[1:end])
	}
	title, _, _ := strings.Cut(strings.TrimSpace(rest), "\n") // GitHub: the title comes below
	return cut(cmp.Or(strings.TrimSpace(title), subject))
}

// cut shortens what is shown in one line. Its author decides how long it is.
func cut(text string) string {
	const most = 200
	if letters := []rune(text); len(letters) > most {
		return strings.TrimSpace(string(letters[:most])) + "…"
	}
	return text
}

// Commits returns the last ones up to from, without those that not has too, if it is set. The newest come first. Total
// says how many there are, also with ErrTooLarge. It doesn't ask how many lines they change, because the forge has to
// compare every commit for that, and somebody can make one that takes seconds.
func (c *Client) Commits(ctx context.Context, access string, r Repository, from, not string, most int) (list []Commit, total int, err error) {
	query := url.Values{"sha": {from}, "stat": {"false"}, "files": {"false"}, "verification": {"false"}, "page": {"1"}, "limit": {strconv.Itoa(most)}}
	if not != "" {
		query.Set("not", not)
	}
	header, err := c.do(ctx, access, http.MethodGet, "repos/"+r.FullName+"/commits", query, nil, &list, size{maxPage, maxHistory})
	if err != nil && !errors.Is(err, ErrTooLarge) {
		return nil, 0, err
	}
	total, wrong := strconv.Atoi(header.Get("X-Total-Count"))
	if wrong != nil {
		return nil, 0, fmt.Errorf("%w: a list without its total", ErrUnavailable)
	} else if err != nil {
		return nil, total, err
	}
	for i := range list {
		one := &list[i]
		if one.ID == "" {
			return nil, 0, fmt.Errorf("%w: a commit without a name", ErrUnavailable)
		}
		one.Content.Message, one.Content.Author.Name = one.Subject(), cut(one.Content.Author.Name)
	}
	return list, total, nil
}

// Branch is a branch and its last commit.
type Branch struct {
	Name   string `json:"name"`
	Commit struct {
		ID   string    `json:"id"`
		Date time.Time `json:"timestamp"`
	} `json:"commit"`
}

// Branches returns those that changed last, in this order, and how many there are.
func (c *Client) Branches(ctx context.Context, access string, r Repository, most int) (list []Branch, total int, err error) {
	list, _, total, err = readPage[Branch](ctx, c, access, "repos/"+r.FullName+"/branches", url.Values{}, 1, most, maxAnswer)
	return slices.DeleteFunc(list, func(b Branch) bool { return b.Name == "" || b.Commit.ID == "" }), total, err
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
	} `json:"head"` // a branch that is gone has no ID, here and in Base
	Base struct {
		Ref string `json:"ref"`
		ID  string `json:"sha"`
	} `json:"base"`
	UpdatedAt time.Time `json:"updated_at"`
	Additions int       `json:"additions"`
	Deletions int       `json:"deletions"`
}

// OpenPulls returns the ones that changed last. It returns ErrNotFound to whoever may not see
// them, even if they may see the code.
func (c *Client) OpenPulls(ctx context.Context, access string, r Repository, most int) (list []OpenPull, err error) {
	if !r.PullRequests {
		return nil, nil
	}
	list, _, _, err = readPage[OpenPull](ctx, c, access, "repos/"+r.FullName+"/pulls", url.Values{"state": {"open"}, "sort": {"recentupdate"}}, 1, most, maxAnswer)
	for _, one := range list {
		if one.Number <= 0 {
			return nil, fmt.Errorf("%w: a pull request without a number", ErrUnavailable)
		}
	}
	return list, err
}

// Merged says whether everything on a branch, up to its last commit id, was merged by a pull request into base. After a
// squash or a rebase, the commits of the branch don't show that. If there were several pull requests between these two
// branches, the forge tells about one of them.
func (c *Client) Merged(ctx context.Context, access string, r Repository, base, branch, id string) (bool, error) {
	var pull struct {
		Number int64 `json:"number"`
		Merged bool  `json:"merged"`
	}
	_, err := c.get(ctx, access, "repos/"+r.FullName+"/pulls/"+url.PathEscape(base)+"/"+url.PathEscape(branch), nil, &pull)
	if errors.Is(err, ErrNotFound) || err == nil && !pull.Merged {
		return false, nil
	} else if err != nil {
		return false, err
	}
	// Its answer has the branch as it is now. This ref stays where it was when somebody merged it.
	name := fmt.Sprintf("refs/pull/%d/head", pull.Number)
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			ID string `json:"sha"`
		} `json:"object"`
	}
	if _, err := c.get(ctx, access, "repos/"+r.FullName+"/git/"+name, nil, &refs); err != nil && !errors.Is(err, ErrNotFound) {
		return false, err
	}
	for _, ref := range refs {
		if ref.Ref == name {
			return ref.Object.ID == id, nil
		}
	}
	return false, nil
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
