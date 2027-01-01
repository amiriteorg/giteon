package web

import (
	"context"
	"html"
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
	l := newLooks()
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
		l := newLooks()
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
	put := func(person int64, size int, want bool) {
		t.Helper()
		if read, ok := u.add(person, size); ok != want {
			t.Errorf("%d MB more for %d: %v", size>>20, person, ok)
		} else if ok {
			all = append(all, read)
		}
	}
	const mb = 1 << 20
	put(1, 20*mb, true) // otherwise, nobody could ever get it
	put(1, 1, false)
	put(2, 10*mb, true)
	put(2, 6*mb, true)
	put(2, 1, false)
	put(3, 15*mb, true)
	put(4, 12*mb, true)
	put(4, 2*mb, false) // together it is too much
	put(4, mb, true)
	put(5, 20*mb, true) // who has nothing always gets one
	put(5, 1, false)
	for _, read := range all {
		read()
	}
	if u.all != 0 || len(u.of) != 0 {
		t.Errorf("something is left: %d %v", u.all, u.of)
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
