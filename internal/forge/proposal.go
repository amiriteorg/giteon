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
	Cut         bool      `json:"-"` // there is more of the text, if it is from Issue or PullIssue
	State       string    `json:"state"`
	HTMLURL     string    `json:"html_url"`
	User        User      `json:"user"`
	Before      string    `json:"original_author"` // as in a comment
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	ClosedAt    time.Time `json:"closed_at"`
	Comments    int       `json:"comments"`
	Locked      bool      `json:"is_locked"` // only people who may write can comment on it
	PullRequest *struct {
		Merged bool `json:"merged"`
		Draft  bool `json:"draft"`
	} `json:"pull_request"`
}

// issue returns one or a pull request, with the beginning of a long text.
func (c *Client) issue(ctx context.Context, access string, r Repository, number int64) (i Issue, err error) {
	_, err = c.get(ctx, access, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10), nil, marked{&i})
	i.Title, _ = whole(i.Title)
	i.Text, i.Cut = whole(i.Text)
	return i, err
}

// Issue returns one, or ErrNotFound if there is none that the person may see. A pull request isn't one.
func (c *Client) Issue(ctx context.Context, access string, r Repository, number int64) (Issue, error) {
	i, err := c.issue(ctx, access, r, number)
	if err == nil && i.Number != number {
		err = fmt.Errorf("%w: another issue than asked for", ErrUnavailable)
	} else if err == nil && i.PullRequest != nil {
		err = ErrNotFound
	}
	return i, err
}

// PullIssue returns the issue that a pull request is too. For the pull request itself, the forge would count all lines in it,
// and whoever can push there decides how long that takes.
func (c *Client) PullIssue(ctx context.Context, access string, r Repository, number int64) (Issue, error) {
	i, err := c.issue(ctx, access, r, number)
	if err == nil && (i.Number != number || i.PullRequest == nil || i.State != "open" && i.State != "closed") {
		err = fmt.Errorf("%w: no pull request where there should be one", ErrUnavailable)
	}
	return i, err
}

// IsDecided says whether somebody has merged, closed or deleted a pull request. It returns ErrNotFound to whoever may not see any.
func (c *Client) IsDecided(ctx context.Context, access string, r Repository, number int64) (bool, error) {
	i, err := c.PullIssue(ctx, access, r, number)
	if errors.Is(err, ErrNotFound) {
		_, _, _, err = c.OpenPulls(ctx, access, r, 1)
		return err == nil, err
	}
	return i.State != "open", err
}

const mostPages = 10 // of 50 pull requests

// Sign is how to recognize the pull request of an agent if nobody knows its number.
type Sign struct {
	Author int64
	Branch string
	Begins string  // what its text begins with
	Others []int64 // the numbers of those that are certainly from another branch, whatever their text says
}

// pulls reads a page of the pull requests, the last that somebody has opened first. The forge doesn't count their lines for that.
func (c *Client) pulls(ctx context.Context, access string, r Repository, state string, page, limit int) (list []Issue, skipped, total int, err error) {
	return readPage[Issue](ctx, c, access, "repos/"+r.FullName+"/issues", url.Values{"type": {"pulls"}, "state": {state}, "sort": {"latest"}}, page, limit, maxAnswer)
}

// NewestPull returns a number, and all pull requests that somebody opens from now on have higher ones.
func (c *Client) NewestPull(ctx context.Context, access string, r Repository) (number int64, err error) {
	list, _, _, err := c.pulls(ctx, access, r, "all", 1, 1)
	if len(list) > 0 { // otherwise there is none, or the forge says too much about it
		number = list[0].Number
	}
	return number, err
}

// FindPull returns the number of the pull request that has this sign, among those with a higher number than newest. It can be closed by
// now. If there is none, sure says whether that is certain.
func (c *Client) FindPull(ctx context.Context, access string, r Repository, newest int64, s Sign) (number int64, sure bool, err error) {
	var others []int64
	for page, most := 1, 0; page <= mostPages && !sure; page++ {
		list, skipped, total, err := c.pulls(ctx, access, r, "all", page, 50)
		if err != nil {
			return 0, false, err
		}
		sure = page*50 >= total
		for _, i := range list {
			switch {
			case i.Number <= newest:
				sure = true
			case i.User.ID != s.Author || slices.Contains(s.Others, i.Number):
			case strings.HasPrefix(i.Text, s.Begins):
				return i.Number, true, nil
			case i.State == "open":
				others = append(others, i.Number)
			}
		}
		if skipped > 0 || total < most { // if somebody deletes one, another moves to the page that this has read already
			sure = false
			break
		}
		most = total
	}
	// Somebody may have changed its text. The forge says from which branch one is, but it counts the lines for that.
	quick, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, n := range others {
		p, err := c.Pull(quick, access, r, n)
		if err == nil && p.Head.Ref == s.Branch && p.Head.Repository == r.ID {
			return n, true, nil
		} else if err != nil {
			sure = false
		}
	}
	return 0, sure, nil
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

// OpenNewPull opens one and returns its number, or ErrConflict if there is an open one between these branches.
func (c *Client) OpenNewPull(ctx context.Context, access string, r Repository, p NewPull) (number int64, err error) {
	var made struct {
		Number int64 `json:"number"`
	}
	_, err = c.do(ctx, access, http.MethodPost, "repos/"+r.FullName+"/pulls", nil, p, &made, size{maxSent, maxAnswer})
	if err == nil && made.Number <= 0 {
		err = fmt.Errorf("%w: a pull request without a number", ErrUnavailable)
	}
	return made.Number, err
}

// Between finds the open pull request between two branches, when it is certain that there is one. For one that an agent has opened, the
// forge doesn't have to count any lines.
func (c *Client) Between(ctx context.Context, access string, r Repository, into string, s Sign) (int64, error) {
	for page, total := 1, 1; page <= mostPages && (page-1)*50 < total; page++ {
		var list []Issue
		var err error
		if list, _, total, err = c.pulls(ctx, access, r, "open", page, 50); err != nil {
			return 0, err
		}
		for _, i := range list {
			if i.User.ID == s.Author && strings.HasPrefix(i.Text, s.Begins) && !slices.Contains(s.Others, i.Number) {
				return i.Number, nil
			}
		}
	}
	// The forge has an address for those inside a repository. If there were several, it may name one that somebody has closed long ago.
	var one struct {
		Number int64  `json:"number"`
		State  string `json:"state"`
	}
	_, err := c.get(ctx, access, "repos/"+r.FullName+"/pulls/"+url.PathEscape(into)+"/"+url.PathEscape(s.Branch), nil, &one)
	if err == nil && one.Number > 0 && one.State == "open" {
		return one.Number, nil
	}
	list, _, _, err := c.OpenPulls(ctx, access, r, 50) // the last changed first
	if err != nil {
		return 0, err
	}
	for _, one := range list {
		// The forge counts the lines of each. If that takes long for one of them, it must not keep this from the others.
		quick, cancel := context.WithTimeout(ctx, 3*time.Second)
		work, err := c.OpenPull(quick, access, r, one.Number)
		if cancel(); err == nil && work.Head.Ref == s.Branch && work.Head.Repository == r.ID && work.Base.Ref == into {
			return one.Number, nil
		}
	}
	return 0, fmt.Errorf("%w: no open pull request where there should be one", ErrUnavailable)
}

// RewritePull gives a pull request another title and text. It changes the issue that it is too, see PullIssue.
func (c *Client) RewritePull(ctx context.Context, access string, r Repository, number int64, title, text string) error {
	return c.send(ctx, access, http.MethodPatch, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10), NewPull{Title: title, Text: text})
}

// Approvals counts the people whose approval of exactly this commit still counts.
func (c *Client) Approvals(ctx context.Context, access string, r Repository, number int64, commit string) (int, error) {
	people := map[int64]Review{} // the last word of each
	for page := 1; ; page++ {
		list, _, total, err := readPage[Review](ctx, c, access, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10)+"/reviews", url.Values{}, page, 50, maxAnswer)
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
	text, cut, err = c.text(ctx, access, "repos/"+r.FullName+"/pulls/"+strconv.FormatInt(number, 10)+".diff", nil, most)
	if cut {
		text = text[:strings.LastIndexByte(text, '\n')+1]
	}
	return text, cut, err
}
