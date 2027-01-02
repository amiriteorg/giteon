package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Entry is a file, a folder or something else in a folder.
type Entry struct {
	Name string `json:"path"`
	Mode string `json:"mode"`
	ID   string `json:"sha"`
	Size int64  `json:"size"` // 0 for a folder
}

// PageOfFolder is how many entries the forge tells at once.
const PageOfFolder = 1000

// Folder returns what is in a folder, as Git sorts it, and how much that is. id names the folder itself, or a commit for the outermost one.
// The forge can also say which commit changed each entry last. But it runs Git for every single one then, which takes seconds for a large folder.
func (c *Client) Folder(ctx context.Context, access string, r Repository, id string, page int) (list []Entry, total int, err error) {
	var tree struct {
		Entries []Entry `json:"tree"`
		Total   int     `json:"total_count"`
	}
	query := url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(PageOfFolder)}}
	if _, err = c.get(ctx, access, "repos/"+r.FullName+"/git/trees/"+url.PathEscape(id), query, &tree); err != nil {
		return nil, 0, err
	}
	if slices.ContainsFunc(tree.Entries, func(e Entry) bool { return e.ID == "" }) {
		return nil, 0, fmt.Errorf("%w: something in a folder without an id", ErrUnavailable)
	}
	return tree.Entries, tree.Total, nil
}

// File returns what is in a file, which the forge has told in a folder. The caller has to look at its size first.
func (c *Client) File(ctx context.Context, access string, r Repository, one Entry) ([]byte, error) {
	var file struct {
		Content []byte `json:"content"` // as base64
	}
	most := one.Size + one.Size/3 + 4<<10
	text, _, err := c.text(ctx, access, "repos/"+r.FullName+"/git/blobs/"+url.PathEscape(one.ID), nil, int(most))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(text), &file); err != nil || int64(len(file.Content)) != one.Size {
		return nil, fmt.Errorf("%w: not all of a file", ErrUnavailable)
	}
	return file.Content, nil
}

// Itself returns a file as somebody else's program would get it, also if Git LFS keeps what is in it. The caller has to know that path is one
// in this commit, without "." and "..".
func (c *Client) Itself(ctx context.Context, access string, r Repository, commit, path string, most int64) ([]byte, error) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	var b bytes.Buffer
	if _, err := c.do(ctx, access, http.MethodGet, "repos/"+r.FullName+"/media/"+strings.Join(parts, "/"), url.Values{"ref": {commit}}, nil, &b, size{most + 1, most + 1}); err != nil {
		return nil, err
	} else if int64(b.Len()) > most {
		return nil, ErrTooLarge
	}
	return b.Bytes(), nil
}

// text returns an answer that isn't JSON.
func (c *Client) text(ctx context.Context, access, path string, query url.Values, most int) (text string, cut bool, err error) {
	var b strings.Builder
	_, err = c.do(ctx, access, http.MethodGet, path, query, nil, &b, size{int64(most) + 1, int64(most) + 1})
	if text = b.String(); len(text) > most {
		text, cut = text[:most], true
	}
	return text, cut, err
}

// Commit returns one with its whole message. id can also be the beginning of its name.
func (c *Client) Commit(ctx context.Context, access string, r Repository, id string) (one Commit, err error) {
	query := url.Values{"stat": {"false"}, "verification": {"false"}, "files": {"false"}}
	text, _, err := c.text(ctx, access, "repos/"+r.FullName+"/git/commits/"+url.PathEscape(id), query, maxAnswer) // get would shorten what the author has written
	if err != nil {
		return one, err
	} else if err := json.Unmarshal([]byte(text), &one); err != nil {
		return one, fmt.Errorf("%w: %w", ErrUnavailable, err)
	} else if one.ID == "" {
		return one, fmt.Errorf("%w: a commit without a name", ErrUnavailable)
	} else if !strings.HasPrefix(one.ID, id) { // there is a branch with this name
		return one, ErrNotFound
	}
	one.Content.Author.Name = cut(one.Content.Author.Name)
	return one, nil
}

// PointsTo returns what a branch or a tag names, as "refs/heads/main". It is the same as in the list of its commits. But this works as well if
// the forge can't tell what somebody has written into the last one. For a tag, it can be the tag itself.
func (c *Client) PointsTo(ctx context.Context, access string, r Repository, ref string) (string, error) {
	var refs []Ref
	parts := strings.Split(ref, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	if _, err := c.get(ctx, access, "repos/"+r.FullName+"/git/"+strings.Join(parts, "/"), nil, &refs); err != nil {
		return "", err
	}
	for _, one := range refs { // all that begin like this
		if one.Name == ref && one.Object.ID != "" {
			return one.Object.ID, nil
		}
	}
	return "", ErrNotFound
}

// DiffOf returns what a commit changes, as Git writes it, compared with its first parent. If that is longer than most, the end is missing.
func (c *Client) DiffOf(ctx context.Context, access string, r Repository, id string, most int) (text string, cut bool, err error) {
	text, cut, err = c.text(ctx, access, "repos/"+r.FullName+"/git/commits/"+url.PathEscape(id)+".diff", nil, most)
	// Git writes the message above the changes of a first commit, and each line of it begins with a space.
	if at := strings.Index("\n"+text, "\ndiff --git "); at >= 0 {
		return text[at:], cut, err
	}
	return "", cut, err
}

// PageOfHistory is how many commits the forge tells at once. If they are those of one path, it doesn't let anybody choose that.
const PageOfHistory = 50

// History returns one page of the commits up to from, the newest first, and how many there are, if the forge says that much before it fails.
// With a path, it has only those that change something there.
func (c *Client) History(ctx context.Context, access string, r Repository, from, path string, page int) (list []Commit, total int, err error) {
	query := url.Values{"sha": {from}, "stat": {"false"}, "files": {"false"}, "verification": {"false"}, "page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(PageOfHistory)}}
	if path != "" {
		query.Set("path", ":(literal)"+path) // otherwise, Git takes some names for a pattern, such as app/[slug]
	}
	header, err := c.do(ctx, access, http.MethodGet, "repos/"+r.FullName+"/commits", query, nil, &list, size{maxPage, maxAnswer})
	total, wrong := strconv.Atoi(header.Get("X-Total-Count"))
	if err != nil {
		return nil, total, err
	} else if wrong != nil || slices.ContainsFunc(list, func(one Commit) bool { return one.ID == "" }) {
		return nil, total, fmt.Errorf("%w: a list without its total, or a commit without a name", ErrUnavailable)
	}
	for i := range list {
		list[i].shorten()
	}
	return list, total, nil
}

// Tags returns the names of the newest ones, and how many there are.
func (c *Client) Tags(ctx context.Context, access string, r Repository, most int) (names []string, total int, err error) {
	list, _, total, err := readPage[struct {
		Name string `json:"name"`
	}](ctx, c, access, "repos/"+r.FullName+"/tags", url.Values{}, 1, most, maxAnswer)
	for _, tag := range list {
		if tag.Name != "" {
			names = append(names, tag.Name)
		}
	}
	return names, total, err
}
