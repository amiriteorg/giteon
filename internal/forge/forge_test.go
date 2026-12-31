package forge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// answers pretends to be a forge, and counts who is reading a large answer at the same time.
type answers struct {
	size          int
	one           bool // text has all of it
	reading, most atomic.Int32
}

func (a *answers) RoundTrip(r *http.Request) (*http.Response, error) {
	text := `[{"id": 1, "topics": ["` + strings.Repeat(strings.Repeat("a", 1000)+`","`, a.size/1000) + `"]}]`
	if a.one {
		text = `[{"id": 1, "full_name": "` + strings.Repeat("a", a.size) + `"}]`
	}
	if strings.Contains(r.URL.Path, "repositories/") {
		text = strings.Trim(text, "[]")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"X-Total-Count": {"1"}}, Body: &answer{Reader: strings.NewReader(text), all: a}}, nil
}

type answer struct {
	io.Reader
	all   *answers
	done  int
	large bool
}

func (a *answer) Read(b []byte) (int, error) {
	n, err := a.Reader.Read(b)
	if a.done += n; !a.large && a.done > smallAnswer {
		a.large = true
		now := a.all.reading.Add(1)
		for most := a.all.most.Load(); now > most && !a.all.most.CompareAndSwap(most, now); most = a.all.most.Load() {
		}
		time.Sleep(10 * time.Millisecond)
	}
	return n, err
}

func (a *answer) Close() error {
	if a.large {
		a.all.reading.Add(-1)
	}
	return nil
}

// Many people can ask for long answers at the same time. giteond must not hold them all.
func TestLargeAnswers(t *testing.T) {
	one := false
	try := func(size, people int, get func(c *Client) error) (failed []error, most int) {
		all := &answers{size: size, one: one}
		c := New(&url.URL{}, &url.URL{}, "", "", "")
		c.http.Transport = all
		errs := make(chan error, people)
		var wg sync.WaitGroup
		for range people {
			wg.Go(func() {
				if err := get(c); err != nil {
					errs <- err
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			failed = append(failed, err)
		}
		return failed, int(all.most.Load())
	}
	list := func(c *Client) error {
		_, skipped, _, err := c.Repositories(context.Background(), "", ByID, 1, 50)
		if skipped > 0 {
			return ErrTooLarge
		}
		return err
	}
	if failed, most := try(1<<20, 40, list); len(failed) != 0 || most != largeAtOnce {
		t.Errorf("40 people with 1 MiB each: %d at once, and %v", most, failed)
	}
	if failed, most := try(50<<10, 40, list); len(failed) != 0 || most != 0 {
		t.Errorf("control: 50 KiB each: %d at once, and %v", most, failed)
	}
	if failed, _ := try(maxAnswer, 1, list); len(failed) != 1 || !errors.Is(failed[0], ErrTooLarge) {
		t.Errorf("more than 2 MiB: %v", failed)
	}
	hooks := func(c *Client) error {
		_, err := c.hooks(context.Background(), "", Repository{}, "")
		return err
	}
	if failed, _ := try(maxAnswer, 1, hooks); len(failed) != 1 || !errors.Is(failed[0], ErrTooLarge) {
		t.Errorf("webhooks with more than 2 MiB: %v", failed)
	}
	refs := func(c *Client) error {
		var list []any
		_, err := c.getLong(context.Background(), "", "", nil, &list)
		return err
	}
	if failed, _ := try(maxAnswer, 1, refs); len(failed) != 0 {
		t.Errorf("control: a look may read more: %v", failed)
	}
	one = true
	if failed, _ := try(20*maxAnswer, 1, list); len(failed) != 0 {
		t.Errorf("one long text: %v", failed)
	}
	if failed, _ := try(maxPage, 1, list); len(failed) != 1 || !errors.Is(failed[0], ErrTooLarge) {
		t.Errorf("one text with more than Giteon takes for a page: %v", failed)
	}
	repository := func(c *Client) error {
		_, err := c.Repository(context.Background(), "", 1)
		return err
	}
	if failed, _ := try(maxPage, 1, repository); len(failed) != 0 { // it can't be read in smaller parts
		t.Errorf("the same text in a single repository: %v", failed)
	}
}
