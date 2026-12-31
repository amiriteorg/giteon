package web

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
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
