package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Comment is what somebody has written below an issue or a pull request.
type Comment struct {
	ID        int64     `json:"id"`
	User      User      `json:"user"`
	Before    string    `json:"original_author"` // who wrote it on another server, if somebody has imported it and the forge says so
	Text      string    `json:"body"`
	Cut       bool      `json:"-"` // there is more of the text
	HTMLURL   string    `json:"html_url"`
	At        time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Review is what somebody says about all of a pull request.
type Review struct {
	ID        int64     `json:"id"`
	User      User      `json:"user"`
	State     string    `json:"state"`
	Text      string    `json:"body"`
	Cut       bool      `json:"-"` // as in a comment, if it is from Reviews
	HTMLURL   string    `json:"html_url"`
	Commit    string    `json:"commit_id"`
	Stale     bool      `json:"stale"`
	Official  bool      `json:"official"`
	Dismissed bool      `json:"dismissed"`
	Lines     int       `json:"comments_count"` // so many comments on single lines belong to it
	At        time.Time `json:"submitted_at"`
}

// whole returns a text from an answer that is marked, and whether there is more of it.
func whole(text string) (string, bool) {
	rest := strings.TrimRight(text, string(missing))
	n := len(text) - len(rest)
	return strings.ReplaceAll(text[:len(text)-n%2], string([]rune{missing, missing}), string(missing)), n%2 == 1
}

// Comments returns all of them, the oldest first. The forge has no pages for that. If people have written too much, it returns ErrTooLarge.
func (c *Client) Comments(ctx context.Context, access string, r Repository, number int64) (list []Comment, err error) {
	_, err = c.get(ctx, access, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10)+"/comments", nil, marked{&list})
	for i := range list {
		list[i].Text, list[i].Cut = whole(list[i].Text)
	}
	return list, err
}

const pagesOfReviews = 4 // with 50 each

// Reviews returns the first ones of a pull request, and whether there are more.
func (c *Client) Reviews(ctx context.Context, access string, r Repository, number int64) (list []Review, more bool, err error) {
	path := "repos/" + r.FullName + "/pulls/" + strconv.FormatInt(number, 10) + "/reviews"
	for page := 1; page <= pagesOfReviews; page++ {
		var some []Review // all of their texts together are short enough, because each of them is
		header, err := c.do(ctx, access, http.MethodGet, path, url.Values{"page": {strconv.Itoa(page)}, "limit": {"50"}}, nil, marked{&some}, size{maxPage, maxAnswer})
		if err != nil {
			return nil, false, err
		}
		total, err := strconv.Atoi(header.Get("X-Total-Count"))
		if err != nil {
			return nil, false, fmt.Errorf("%w: a list without its total", ErrUnavailable)
		}
		for _, one := range some {
			one.Text, one.Cut = whole(one.Text)
			list = append(list, one)
		}
		if more = total > page*50; !more {
			break
		}
	}
	return list, more, nil
}

// List returns a page of the issues or of the pull requests in a repository, the newest first. Skipped are those about which the forge
// says too much. If the person may see none of them, there are none.
func (c *Client) List(ctx context.Context, access string, r Repository, kind, state string, page, limit int) (list []Issue, skipped, total int, err error) {
	list, skipped, total, err = readPage[Issue](ctx, c, access, "repos/"+r.FullName+"/issues", url.Values{"type": {kind}, "state": {state}, "sort": {"latest"}}, page, limit, maxAnswer)
	return slices.DeleteFunc(list, func(i Issue) bool { return i.Number <= 0 || (i.PullRequest != nil) != (kind == "pulls") }), skipped, total, err
}

// Say adds a comment to an issue or a pull request.
func (c *Client) Say(ctx context.Context, access string, r Repository, number int64, text string) error {
	return c.send(ctx, access, http.MethodPost, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10)+"/comments", map[string]string{"body": text})
}

// Said says whether the last that has happened there since then is that this person has said exactly this.
func (c *Client) Said(ctx context.Context, access string, r Repository, number, person int64, text string, since time.Time) (bool, error) {
	var list []Comment // also those that somebody has changed since
	path, query := "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10), url.Values{"since": {since.UTC().Format(time.RFC3339)}}
	_, err := c.get(ctx, access, path+"/comments", query, marked{&list})
	if err != nil || len(list) == 0 {
		return false, err
	}
	last := list[len(list)-1]
	if said, cut := whole(last.Text); cut || said != text || last.User.ID != person || last.Before != "" || !last.At.After(since) {
		return false, nil
	}
	// A review isn't in this list, nor that somebody has closed it. Whoever writes the same after that answers it.
	var all []struct {
		ID int64 `json:"id"`
	}
	_, err = c.get(ctx, access, path+"/timeline", query, &all)
	return err == nil && len(all) > 0 && all[len(all)-1].ID == last.ID, err
}

// Open opens an issue or a pull request again, or closes it. The forge lets those do it who may write, and who has opened it.
func (c *Client) Open(ctx context.Context, access string, r Repository, number int64, open bool) error {
	state := "closed"
	if open {
		state = "open"
	}
	return c.send(ctx, access, http.MethodPatch, "repos/"+r.FullName+"/issues/"+strconv.FormatInt(number, 10), map[string]string{"state": state})
}

// Opened returns the number of the newest issue, if it is exactly this one by this person, not older than that, and nobody has answered or
// closed it. Otherwise, it returns 0.
func (c *Client) Opened(ctx context.Context, access string, r Repository, person int64, title, text string, since time.Time) (int64, error) {
	list, _, _, err := c.List(ctx, access, r, "issues", "all", 1, 1)
	if err != nil || len(list) == 0 {
		return 0, err
	} else if i := list[0]; i.User.ID == person && i.Title == title && i.Text == text && i.Before == "" && i.CreatedAt.After(since) && i.State == "open" && i.Comments == 0 {
		return i.Number, nil
	}
	return 0, nil
}

// NewIssue returns the number of an issue that it opens.
func (c *Client) NewIssue(ctx context.Context, access string, r Repository, title, text string) (int64, error) {
	var made Issue
	_, err := c.do(ctx, access, http.MethodPost, "repos/"+r.FullName+"/issues", nil, map[string]string{"title": title, "body": text}, &made, size{maxSent, maxAnswer})
	if err == nil && made.Number <= 0 {
		err = fmt.Errorf("%w: an issue without a number", ErrUnavailable)
	}
	return made.Number, err
}
