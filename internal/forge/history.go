package forge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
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
	More bool `json:"-"` // in a list: its message says more than Subject
}

// One page needs several of these lists, so they get less than others. It is enough for 6 KB about each of 40 commits. If
// it isn't, Commits asks again for a few of them, with more space for each.
const maxHistory, fewCommits = 256 << 10, 8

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
	n := 0
	for i := range text { // it can have millions of letters
		if n++; n > most {
			return strings.TrimSpace(text[:i]) + "…"
		}
	}
	return text
}

// Commits returns the last ones up to from, without those that not has too, if it is set. The newest come first. Total
// says how many there are, also with ErrTooLarge. If people have written much into them, it returns fewer. It doesn't ask
// how many lines they change, because the forge has to compare every commit for that, and somebody can make one that takes
// seconds.
func (c *Client) Commits(ctx context.Context, access string, r Repository, from, not string, most int) (list []Commit, total int, err error) {
	query := url.Values{"sha": {from}, "stat": {"false"}, "files": {"false"}, "verification": {"false"}, "page": {"1"}}
	if not != "" {
		query.Set("not", not)
	}
	read := func(most int, kept int64) (http.Header, error) {
		list = nil
		query.Set("limit", strconv.Itoa(most))
		return c.do(ctx, access, http.MethodGet, "repos/"+r.FullName+"/commits", query, nil, &list, size{maxPage, kept})
	}
	header, err := read(most, maxHistory)
	if errors.Is(err, ErrTooLarge) && most > fewCommits {
		header, err = read(fewCommits, maxAnswer)
	}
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
		if list[i].ID == "" {
			return nil, 0, fmt.Errorf("%w: a commit without a name", ErrUnavailable)
		}
		list[i].shorten()
	}
	return list, total, nil
}

// merge is all of a message that the forge writes when somebody merges a pull request. What is in it besides the title says nothing else.
var merge = regexp.MustCompile(`^Merge pull request '(.+)' \(#[0-9]+\) from [^\s#]+ into [^\s#]+$`)

// shorten keeps of each text what lists show. Giteon may remember this for long, so there must not be the whole message behind it.
func (c *Commit) shorten() {
	text, called := strings.TrimSpace(c.Content.Message), c.Subject()
	byForge := merge.FindStringSubmatch(text)
	c.More = text != called && (byForge == nil || byForge[1] != called)
	c.Content.Message, c.Content.Author.Name = strings.Clone(c.Subject()), strings.Clone(cut(c.Content.Author.Name))
}

// Branch is a branch and its last commit.
type Branch struct {
	Name   string `json:"name"`
	Commit struct {
		ID string `json:"id"`
	} `json:"commit"`
}

// Branches returns those that changed last, in this order, and how many there are.
func (c *Client) Branches(ctx context.Context, access string, r Repository, most int) (list []Branch, total int, err error) {
	list, _, total, err = readPage[Branch](ctx, c, access, "repos/"+r.FullName+"/branches", url.Values{}, 1, most, maxAnswer)
	return slices.DeleteFunc(list, func(b Branch) bool { return b.Name == "" || b.Commit.ID == "" }), total, err
}

// OpenPull is a pull request that waits for a decision.
type OpenPull struct {
	Number    int64     `json:"number"`
	Title     string    `json:"title"`
	Draft     bool      `json:"draft"`
	HTMLURL   string    `json:"html_url"`
	User      User      `json:"user"`
	Before    string    `json:"original_author"` // as in a comment
	UpdatedAt time.Time `json:"updated_at"`
	Work      Work      `json:"-"` // only from OpenPull
}

// Work is what a pull request asks for. If somebody has deleted a branch, its Ref is empty in Head, and its ID in Base.
type Work struct {
	Head struct {
		Ref        string `json:"ref"`
		ID         string `json:"sha"`
		Repository int64  `json:"repo_id"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		ID  string `json:"sha"`
	} `json:"base"`
	Files     int `json:"changed_files"`
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
}

// OpenPulls returns the ones that changed last, how many of them are missing because the forge says too much about them,
// and how many there are. It returns ErrNotFound to whoever may not see them, even if they may see the code. The forge also
// has a list with the branches. But it compares them for each pull request then, and one large change can take it seconds.
func (c *Client) OpenPulls(ctx context.Context, access string, r Repository, most int) (list []OpenPull, skipped, total int, err error) {
	if !r.PullRequests {
		return nil, 0, 0, nil
	}
	some, skipped, total, err := c.waiting(ctx, access, "repos/"+r.FullName+"/issues", most)
	for _, one := range some {
		list = append(list, OpenPull{Number: one.Number, Title: one.Title, Draft: one.PullRequest.Draft, HTMLURL: one.HTMLURL, User: one.User, Before: one.Before, UpdatedAt: one.UpdatedAt})
	}
	return list, skipped, total, err
}

// OpenPull returns what one of them asks for.
func (c *Client) OpenPull(ctx context.Context, access string, r Repository, number int64) (Work, error) {
	p, err := c.Pull(ctx, access, r, number)
	return p.Work, err
}

// Pull is a pull request that can be decided already.
type Pull struct {
	Work
	Title     string    `json:"title"`
	Text      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	State     string    `json:"state"`
	Draft     bool      `json:"draft"`
	Merged    bool      `json:"merged"`
	MergedBy  *User     `json:"merged_by"`
	UpdatedAt time.Time `json:"updated_at"`
	NotAll    bool      `json:"-"`          // the text, or the title, goes on
	ClosedAt  time.Time `json:"closed_at"`  // also if it is merged
	Fits      bool      `json:"mergeable"`  // the forge has tried it, and nothing in the files is against merging it
	Begins    string    `json:"merge_base"` // the last commit that it has in common with the branch that it is for
}

// Pull returns one, open or not.
func (c *Client) Pull(ctx context.Context, access string, r Repository, number int64) (p Pull, err error) {
	_, err = c.get(ctx, access, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10), nil, marked{&p})
	var more [2]bool
	p.Title, more[0] = whole(p.Title)
	p.Text, more[1] = whole(p.Text)
	p.NotAll = more[0] || more[1]
	if err == nil && p.Base.Ref == "" {
		err = fmt.Errorf("%w: a pull request into nothing", ErrUnavailable)
	}
	if strings.HasPrefix(p.Head.Ref, "refs/pull/") { // the forge's own name for it, because the branch is gone
		p.Head.Ref = ""
	}
	return p, err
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
	// Its answer has the branch as it is now.
	last, err := c.LastOf(ctx, access, r, pull.Number)
	return last == id && id != "", err
}

// LastOf returns the last commit of a pull request, or nothing if the forge has none. The forge keeps a copy of the
// branch for that. After a push it is behind for a moment, or longer if there is much to do. After a merge it stays.
func (c *Client) LastOf(ctx context.Context, access string, r Repository, number int64) (id string, err error) {
	name := fmt.Sprintf("refs/pull/%d/head", number)
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			ID string `json:"sha"`
		} `json:"object"`
	}
	if _, err := c.get(ctx, access, "repos/"+r.FullName+"/git/"+name, nil, &refs); err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	for _, ref := range refs {
		if ref.Ref == name {
			return ref.Object.ID, nil
		}
	}
	return "", nil
}

// Waiting is an open pull request in any repository.
type Waiting struct {
	Number      int64     `json:"number"`
	Title       string    `json:"title"`
	HTMLURL     string    `json:"html_url"`
	User        User      `json:"user"`
	Before      string    `json:"original_author"`
	UpdatedAt   time.Time `json:"updated_at"`
	PullRequest struct {
		Draft bool `json:"draft"`
	} `json:"pull_request"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// Waiting returns the open pull requests that changed last, in all repositories that the person may see. More says that
// there are others.
func (c *Client) Waiting(ctx context.Context, access string, most int) (list []Waiting, more bool, err error) {
	list, skipped, total, err := c.waiting(ctx, access, "repos/issues/search", most)
	return list, skipped > 0 || total > most, err
}

func (c *Client) waiting(ctx context.Context, access, path string, most int) (list []Waiting, skipped, total int, err error) {
	list, skipped, total, err = readPage[Waiting](ctx, c, access, path, url.Values{"type": {"pulls"}, "state": {"open"}, "sort": {"recentupdate"}}, 1, most, maxAnswer)
	for _, one := range list {
		if one.Number <= 0 || one.Repository.ID <= 0 {
			return nil, 0, 0, fmt.Errorf("%w: a pull request without a number or a repository", ErrUnavailable)
		}
	}
	return list, skipped, total, err
}
