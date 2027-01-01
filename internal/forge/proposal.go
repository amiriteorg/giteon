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
)

// Issue is an issue with its text, which anybody can have written who may see the repository.
type Issue struct {
	Number      int64     `json:"number"`
	Title       string    `json:"title"`
	Text        string    `json:"body"`
	State       string    `json:"state"`
	HTMLURL     string    `json:"html_url"`
	User        User      `json:"user"`
	UpdatedAt   time.Time `json:"updated_at"`
	PullRequest *struct{} `json:"pull_request"`
}

// Issue returns one, or ErrNotFound if there is none that the person may see. A pull request isn't one.
func (c *Client) Issue(ctx context.Context, access string, r Repository, number int64) (i Issue, err error) {
	_, err = c.get(ctx, access, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10), nil, &i)
	if err == nil && i.Number != number {
		err = fmt.Errorf("%w: another issue than asked for", ErrUnavailable)
	} else if err == nil && i.PullRequest != nil {
		err = ErrNotFound
	}
	return i, err
}

// IsOpen says whether a pull request is still there, and nobody has merged or closed it. This asks for the issue that it is
// too. For the pull request, the forge would count all lines in it, and whoever can push there decides how long that takes.
func (c *Client) IsOpen(ctx context.Context, access string, r Repository, number int64) (bool, error) {
	var i struct {
		State string `json:"state"`
	}
	_, err := c.get(ctx, access, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10), nil, &i)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return i.State == "open", err
}

// OpenIssues returns those that changed last, and whether there are more.
func (c *Client) OpenIssues(ctx context.Context, access string, r Repository, most int) (list []Issue, more bool, err error) {
	list, skipped, total, err := readPage[Issue](ctx, c, access, "repos/"+r.FullName+"/issues",
		url.Values{"type": {"issues"}, "state": {"open"}, "sort": {"recentupdate"}}, 1, most, maxAnswer)
	return slices.DeleteFunc(list, func(i Issue) bool { return i.Number <= 0 || i.PullRequest != nil }), skipped > 0 || total > most, err
}

// Tip is the last commit of a branch, and how many people have to approve what goes into it.
type Tip struct {
	Commit struct {
		ID string `json:"id"`
	} `json:"commit"`
	Approvals int `json:"required_approvals"`
}

// Tip returns ErrNotFound if there is no such branch.
func (c *Client) Tip(ctx context.Context, access string, r Repository, branch string) (t Tip, err error) {
	_, err = c.get(ctx, access, "repos/"+r.FullName+"/branches/"+url.PathEscape(branch), nil, &t)
	if err == nil && t.Commit.ID == "" {
		err = fmt.Errorf("%w: a branch without a commit", ErrUnavailable)
	}
	return t, err
}

// Missing returns how many commits up to one are not in another.
func (c *Client) Missing(ctx context.Context, access string, r Repository, upTo, in string) (int, error) {
	_, n, err := c.Commits(ctx, access, r, upTo, in, 1)
	if errors.Is(err, ErrTooLarge) { // but it has counted them
		err = nil
	}
	return n, err
}

// NewPull is a pull request between two branches of a repository.
type NewPull struct {
	Head  string `json:"head,omitempty"`
	Base  string `json:"base,omitempty"`
	Title string `json:"title"`
	Text  string `json:"body"`
}

// OpenNewPull opens one and returns its number. If there is an open one between these branches, it returns that with ErrConflict.
func (c *Client) OpenNewPull(ctx context.Context, access string, r Repository, p NewPull) (number int64, err error) {
	var made struct {
		Number int64 `json:"number"`
	}
	_, err = c.do(ctx, access, http.MethodPost, "repos/"+r.FullName+"/pulls", nil, p, &made, size{maxSent, maxAnswer})
	if errors.Is(err, ErrConflict) {
		return c.between(ctx, access, r, p)
	}
	if err == nil && made.Number <= 0 {
		err = fmt.Errorf("%w: a pull request without a number", ErrUnavailable)
	}
	return made.Number, err
}

// between finds the open pull request between two branches. The forge has an address for those inside a repository, but there
// it may name one that somebody has closed long ago. Then this looks at those that changed last.
func (c *Client) between(ctx context.Context, access string, r Repository, p NewPull) (int64, error) {
	var named struct {
		Number int64  `json:"number"`
		State  string `json:"state"`
	}
	if _, err := c.get(ctx, access, "repos/"+r.FullName+"/pulls/"+url.PathEscape(p.Base)+"/"+url.PathEscape(p.Head), nil, &named); err == nil &&
		named.Number > 0 && named.State == "open" {
		return named.Number, ErrConflict
	}
	list, _, _, err := c.OpenPulls(ctx, access, r, 50) // the last changed first
	if err != nil {
		return 0, err
	}
	for _, one := range list {
		// The forge counts the lines of each. If that takes long for one of them, it must not keep this from the others.
		quick, cancel := context.WithTimeout(ctx, 3*time.Second)
		work, err := c.OpenPull(quick, access, r, one.Number)
		if cancel(); err == nil && work.Head.Ref == p.Head && work.Head.Repository == r.ID && work.Base.Ref == p.Base {
			return one.Number, ErrConflict
		}
	}
	return 0, fmt.Errorf("%w: no open pull request where there should be one", ErrUnavailable)
}

// RewritePull gives a pull request another title and text.
func (c *Client) RewritePull(ctx context.Context, access string, r Repository, number int64, title, text string) error {
	return c.send(ctx, access, http.MethodPatch, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10), NewPull{Title: title, Text: text})
}

// ClosePull closes a pull request without merging it.
func (c *Client) ClosePull(ctx context.Context, access string, r Repository, number int64) error {
	return c.send(ctx, access, http.MethodPatch, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10), map[string]string{"state": "closed"})
}

// Approvals counts the people whose approval of exactly this commit still counts.
func (c *Client) Approvals(ctx context.Context, access string, r Repository, number int64, commit string) (int, error) {
	type review struct {
		User      User      `json:"user"`
		State     string    `json:"state"`
		Commit    string    `json:"commit_id"`
		Stale     bool      `json:"stale"`
		Official  bool      `json:"official"`
		Dismissed bool      `json:"dismissed"`
		At        time.Time `json:"submitted_at"`
	}
	people := map[int64]review{} // the last word of each
	for page := 1; ; page++ {
		list, _, total, err := readPage[review](ctx, c, access, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10)+"/reviews", url.Values{}, page, 50, maxAnswer)
		if err != nil {
			return 0, err
		}
		for _, one := range list {
			if one.State != "APPROVED" && one.State != "REQUEST_CHANGES" || one.At.Before(people[one.User.ID].At) {
				continue
			}
			people[one.User.ID] = one
		}
		if page*50 >= total {
			break
		}
	}
	n := 0
	for _, one := range people {
		if one.State == "APPROVED" && one.Commit == commit && one.Official && !one.Stale && !one.Dismissed {
			n++
		}
	}
	return n, nil
}

// Refused says why the forge doesn't merge something. The text is the forge's own.
type Refused struct{ Why string }

func (r *Refused) Error() string { return "the forge refuses: " + r.Why }

// MergePull merges exactly this commit, in the way that the repository prefers.
func (c *Client) MergePull(ctx context.Context, access string, r Repository, number int64, commit string) error {
	style := r.MergeStyle
	if !slices.Contains([]string{"rebase", "rebase-merge", "squash", "fast-forward-only"}, style) {
		style = "merge"
	}
	return c.send(ctx, access, http.MethodPost, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10)+"/merge",
		map[string]string{"do": style, "head_commit_id": commit})
}

// Diff returns what a pull request changes, as Git writes it. If that is longer than most, the end is missing.
func (c *Client) Diff(ctx context.Context, access string, r Repository, number int64, most int) (text string, cut bool, err error) {
	var b strings.Builder
	_, err = c.do(ctx, access, http.MethodGet, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10)+".diff", nil, nil, &b, size{int64(most) + 1, int64(most) + 1})
	if text = b.String(); len(text) > most {
		return text[:strings.LastIndexByte(text[:most], '\n')+1], true, err
	}
	return text, false, err
}
