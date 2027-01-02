package forge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// answers pretends to be a forge, and remembers when each large answer was read.
type answers struct {
	size  int
	one   bool // text has all of it
	reads atomic.Int64
	mu    sync.Mutex
	large []*answer
}

// most is how many large answers were read at the same time. Each counts from its first read to its last one. The end of
// the connection comes later, when somebody else may already be reading.
func (a *answers) most() (most int) {
	for _, one := range a.large {
		now := 0
		for _, other := range a.large {
			if other.first <= one.first && one.first <= other.last {
				now++
			}
		}
		most = max(most, now)
	}
	return most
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
	all         *answers
	done        int
	first, last int64 // of the reads after the small part, among all reads of everybody
}

func (a *answer) Read(b []byte) (int, error) {
	n, err := a.Reader.Read(b)
	if a.done += n; a.done > smallAnswer {
		a.last = a.all.reads.Add(1)
		if a.first == 0 {
			a.first = a.last
			a.all.mu.Lock()
			a.all.large = append(a.all.large, a)
			a.all.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
		}
	}
	return n, err
}

func (a *answer) Close() error { return nil }

// Many people can ask for long answers at the same time. giteond must not hold them all.
func TestLargeAnswers(t *testing.T) {
	one := false
	try := func(size, people int, get func(c *Client) error) (failed []error, most int) {
		synctest.Test(t, func(*testing.T) { // they wait for a time that doesn't depend on how busy this machine is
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
			most = all.most()
		})
		return failed, most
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

// Lists show one line of a message, and say if there is anything else in it. What the forge writes about a merge says nothing else.
func TestMoreThanTheSubject(t *testing.T) {
	for message, more := range map[string]bool{
		"Say more":               false,
		"  \n Say more \r\n":     false,
		"Say more\n\nIn detail.": true,
		"":                       false,
		strings.Repeat("ä", 200): false,
		strings.Repeat("ä", 201): true,
		"Merge pull request 'Let it in' (#8) from here into main":                        false,
		"Merge pull request 'It's (#7)' (#8) from owner/here into main\n":                false,
		"Merge pull request 'Let it in' (#8) from here into main\n\nReviewed":            true,
		"Merge pull request 'Let it in' (#8) from here into main, closes #9":             true,
		"Merge pull request 'Let it in' (#8) closes #9 from here into main":              true,
		"Merge pull request 'Let it in' (#8) from here#9 into main":                      true,
		"Merge pull request 'Let it in' (#8) from here into main#9":                      true,
		"Merge pull request 'Let it in' (#8) from here\ninto main":                       true,
		"Merge pull request '" + strings.Repeat("ä", 201) + "' (#8) from here into main": true,
		"Merge pull request #8 from owner/branch\n\nLet it in":                           true,
		"Merge pull request #8 from owner/branch":                                        false,
	} {
		var c Commit
		c.Content.Message = message
		if c.shorten(); c.More != more {
			t.Errorf("%q says more than %q: %v", message, c.Content.Message, c.More)
		}
	}
}

// A merge says little about what it brought. The title of the pull request does.
func TestSubject(t *testing.T) {
	for message, want := range map[string]string{
		"Say more\n\nIn detail.": "Say more",
		"  \n Say more \r\n":     "Say more",
		"":                       "",
		"Merge pull request 'Let it in' (#8) from here into main":                        "Let it in",
		"Merge pull request 'It's (#7)' (#8) from here into main\n\nReviewed":            "It's (#7)",
		"Merge pull request #8 from owner/branch\n\nLet it in\n\nIn detail.":             "Let it in",
		"Merge pull request #8 from owner/branch":                                        "Merge pull request #8 from owner/branch",
		"Merge pull request '' (#8) from here into main":                                 "Merge pull request '' (#8) from here into main",
		"Merge branch 'main' into topic\n\nIn detail.":                                   "Merge branch 'main' into topic",
		strings.Repeat("ä", 200):                                                         strings.Repeat("ä", 200),
		strings.Repeat("ä", 201) + "\n\nx":                                               strings.Repeat("ä", 200) + "…",
		"Merge pull request '" + strings.Repeat("ä", 201) + "' (#8) from here into main": strings.Repeat("ä", 200) + "…",
	} {
		var c Commit
		c.Content.Message = message
		if got := c.Subject(); got != want {
			t.Errorf("%q is called %q, want %q", message, got, want)
		}
	}
}

// Giteon remembers the first lines of commits, and there must be no whole messages behind them.
func TestCommitsWithoutTheirMessages(t *testing.T) {
	const long, lists = 30_000, 100
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Count", "1")
		_, _ = fmt.Fprintf(w, `[{"sha": "%s", "commit": {"message": "Short\n%s", "author": {"name": "carol"}}}]`, r.FormValue("sha"), strings.Repeat("x", long))
	}))
	defer forge.Close()
	base, _ := url.Parse(forge.URL)
	c := New(base, base, "", "", "")
	used := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before, kept := used(), [][]Commit{}
	for n := range lists {
		list, _, err := c.Commits(t.Context(), "token", Repository{FullName: "a/b"}, fmt.Sprint(n), "", 1)
		if err != nil || len(list) != 1 || list[0].Content.Message != "Short" {
			t.Fatalf("= %+v, %v", list, err)
		}
		kept = append(kept, list)
	}
	if after := used(); after > before+lists*5000 {
		t.Errorf("%d lists of one commit keep %d bytes", len(kept), after-before)
	}
	runtime.KeepAlive(kept)
}

// A picture is in the memory until somebody has all of it. The forge says how long it is, unless something between them changes that.
func TestItself(t *testing.T) {
	const most = 1 << 20
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v1/repos/a/b/media/c/%3Fd" {
			t.Errorf("Giteon asks for %s", r.URL)
		}
		sent, _ := strconv.Atoi(r.FormValue("ref"))
		if r.Header.Get("Authorization") == "Bearer says" {
			w.Header().Set("Content-Length", fmt.Sprint(sent))
			if sent > 2*most { // then nobody has to wait for it
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
		}
		_, _ = w.Write(make([]byte, sent))
	}))
	defer forge.Close()
	base, _ := url.Parse(forge.URL)
	c := New(base, base, "", "", "")
	for _, access := range []string{"says", "doesn't say"} {
		for _, sent := range []int{0, 1, most - 1, most, most + 1, 3 * most} {
			content, err := c.Itself(t.Context(), access, Repository{FullName: "a/b"}, fmt.Sprint(sent), "c/?d", most)
			if sent > most && !errors.Is(err, ErrTooLarge) || sent <= most && (err != nil || len(content) != sent) {
				t.Errorf("%s, %d bytes = %d, %v", access, sent, len(content), err)
			}
			if access == "says" && cap(content) > sent+sent/8+2*bytes.MinRead {
				t.Errorf("%d bytes need %d", sent, cap(content))
			}
		}
	}
}

// What the forge says has to be what Giteon has asked for.
func TestIssuesOfTheForge(t *testing.T) {
	says := `[{"number": 4}, {"number": 5, "pull_request": {}}, {"number": 0}, {"title": "x"}, {"number": 6}]`
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Total-Count", "5")
		_, _ = fmt.Fprint(w, says)
	}))
	defer fake.Close()
	base, _ := url.Parse(fake.URL)
	c, r := New(base, base, "", "", ""), Repository{FullName: "a/b"}
	for kind, want := range map[string]string{"issues": "[4 6]", "pulls": "[5]"} {
		var numbers []int64
		list, _, total, err := c.List(t.Context(), "token", r, kind, "open", 1, 30)
		for _, i := range list {
			numbers = append(numbers, i.Number)
		}
		if fmt.Sprint(numbers) != want || total != 5 || err != nil {
			t.Errorf("%s = %v of %d, %v", kind, numbers, total, err)
		}
	}
	for answer, want := range map[string]int64{`{"number": 7}`: 7, `{}`: 0, `{"number": -1}`: 0} {
		says = answer
		if number, err := c.NewIssue(t.Context(), "token", r, "Title", ""); (err != nil) != (want == 0) || err == nil && number != want {
			t.Errorf("after %s, the new issue is %d, %v", answer, number, err)
		}
	}
}

// Without the total of a list, nobody knows whether something is missing.
func TestReviewsWithoutTheirTotal(t *testing.T) {
	for total, want := range map[string]struct {
		more, fails bool
	}{"1": {false, false}, "51": {false, false}, "201": {true, false}, "": {false, true}, "x": {false, true}} {
		asked := 0
		forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if asked++; r.FormValue("page") != fmt.Sprint(asked) || r.FormValue("limit") != "50" {
				t.Errorf("question %d is %s", asked, r.URL)
			}
			if total != "" {
				w.Header().Set("X-Total-Count", total)
			}
			_, _ = fmt.Fprint(w, `[{"id": 1, "body": "Good"}]`)
		}))
		base, _ := url.Parse(forge.URL)
		list, more, err := New(base, base, "", "", "").Reviews(t.Context(), "token", Repository{FullName: "a/b"}, 3)
		if more != want.more || (err != nil) != want.fails || err == nil && len(list) != asked {
			t.Errorf("with the total %q = %d reviews, %v, %v", total, len(list), more, err)
		}
		forge.Close()
	}
}
