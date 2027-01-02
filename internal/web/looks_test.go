package web

import (
	"context"
	"html"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/amiriteorg/giteon/internal/forge"
)

// A place can come at the same moment as the end of the waiting.
func TestNoLookIsLost(t *testing.T) {
	l := newLooks(pagesAtOnce, pagesOne)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	for range 200 {
		if end, ok := l.begin(over, 1); ok {
			end()
		}
		if l.all != 0 || len(l.of) != 0 || len(l.waiting) != 0 {
			t.Fatalf("something is left: %d %v %d", l.all, l.of, len(l.waiting))
		}
	}
}

func TestLooksGoInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLooks(pagesAtOnce, pagesOne)
		var ends []func()
		for person := range int64(pagesAtOnce) {
			end, ok := l.begin(t.Context(), 100+person)
			if !ok {
				t.Fatal("there is room, and one waits")
			}
			ends = append(ends, end)
		}
		var mu sync.Mutex
		var began []int64
		later := func(person int64) {
			go func() {
				if end, ok := l.begin(t.Context(), person); ok {
					mu.Lock()
					began = append(began, person)
					mu.Unlock()
					time.Sleep(time.Second)
					end()
				}
			}()
			synctest.Wait()
		}
		// Somebody opens more pages than one person may have at once, and others come afterwards.
		want := []int64{1, 2, 3, 4, 5, 1, 1, 1}
		for _, person := range []int64{1, 1, 1, 1, 2, 3, 4, 5} {
			later(person)
		}
		mu.Lock()
		if len(began) != 0 {
			t.Fatalf("they don't wait: %v", began)
		}
		mu.Unlock()
		// One gives up, and takes no place.
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if _, ok := l.begin(ctx, 6); ok {
			t.Error("one began, although there was no room")
		}
		for _, end := range ends[:7] {
			end()
			synctest.Wait()
		}
		time.Sleep(time.Minute)
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(began, want) {
			t.Errorf("they began in the order %v, want %v", began, want)
		}
		for _, end := range ends[7:] {
			end()
		}
		if l.all != 0 || len(l.of) != 0 || len(l.waiting) != 0 {
			t.Errorf("something is left: %d %v %d", l.all, l.of, len(l.waiting))
		}
	})
}

// Who reads slowly fills the memory only so far, and shuts nobody else out.
func TestUnread(t *testing.T) {
	u := newUnread()
	var all []func()
	put := func(person int64, size int, want string) {
		t.Helper()
		if read, full := u.add(person, size); full != want {
			t.Errorf("%d MB more for %d: %q", size>>20, person, full)
		} else if full == "" {
			all = append(all, read)
		}
	}
	const mb, own, others = 1 << 20, "Others that you have opened are still on their way to you.", "Long ones are still on their way to many others."
	put(1, 20*mb, "") // otherwise, nobody could ever get it
	put(1, 1, own)
	put(2, 10*mb, "")
	put(2, 6*mb, "")
	put(2, 1, own)
	put(3, 15*mb, "")
	put(4, 12*mb, "")
	put(4, 2*mb, own) // together it is too much
	put(4, mb, "")
	put(5, 20*mb, "") // who has nothing still gets one
	put(5, 1, own)
	put(6, 13*mb, others) // but not without an end
	put(6, 12*mb, "")
	put(7, 1, others)
	for _, read := range all {
		read()
	}
	if u.all != 0 || len(u.of) != 0 {
		t.Errorf("something is left: %d %v", u.all, u.of)
	}
}

// Giteon keeps a page until somebody has read it, and counts what it has kept.
func TestPagesHaveNoRoomLeft(t *testing.T) {
	s := &site{}
	for _, size := range []int{0, 10_000, 1_100_000, 3_000_000} {
		made, err := s.make(content{Title: "x", Text: strings.Repeat("a", size)})
		if err != nil || len(made) < size || cap(made)-len(made) > len(made)/8+1000 {
			t.Errorf("a page of %d bytes keeps %d, %v", len(made), cap(made), err)
		}
	}
}

// Nobody counts the page that refuses others. So it can't be long because the address is.
func TestRefusedPagesAreShort(t *testing.T) {
	s := &site{}
	for wanted, link := range map[string]string{"1/files?at=a&x=%2B": "/repositories/1/files?at=a&amp;x=%2B", "1/files?x=" + strings.Repeat("+", 60_000): "/"} {
		w := httptest.NewRecorder()
		s.tooMany(w, httptest.NewRequest("GET", "/", nil), wanted, "No.")
		if body := w.Body.String(); w.Code != 429 || len(body) > 10_000 || !strings.Contains(body, `<a class="button" href="`+link+`">`) {
			t.Errorf("for %.30q = %d with %d bytes: %.2000s", wanted, w.Code, len(body), body)
		}
	}
	for text, kept := range map[string]bool{"&": true, strings.Repeat("&", 13_000): true, strings.Repeat("&", 14_000): false, strings.Repeat("&", 1_000_000): false} {
		w, r := httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil)
		r.PostForm = url.Values{"title": {"A title"}, "text": {text}}
		s.tooMany(w, r, "1", "No.")
		if body := w.Body.String(); len(body) > 75_000 || !strings.Contains(body, `<div class="text">A title</div>`) ||
			strings.Contains(body, `<div class="text">&amp;`) != kept || strings.Contains(body, "Copy what you still need.") != kept || strings.Contains(body, "Some of it is too long for this page.") == kept {
			t.Errorf("with a text of %d bytes, it has %d bytes: %.3000s", len(text), len(body), body)
		}
	}
}

// Somebody can write anything into the title of a pull request that waits for others.
func TestUnseenOnTheFirstPage(t *testing.T) {
	var b strings.Builder
	if err := page.Execute(&b, content{Person: "maria", Waiting: []forge.Waiting{{Number: 1, Title: "Corriger\u00a0: le \u202eport"}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.UnescapeString(b.String()), ">Corriger\u00a0: le ‹U+202E›port<") {
		t.Errorf("the title: %s", b.String())
	}
}
