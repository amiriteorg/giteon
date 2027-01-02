package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Comment is what somebody has written below an issue or a pull request.
type Comment struct {
	ID        int64     `json:"id"`
	User      User      `json:"user"`
	Before    string    `json:"original_author"` // who wrote it on another server, if somebody has imported it. User is whoever did that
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
