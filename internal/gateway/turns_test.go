package gateway

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func TestTurnsAreFair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		turns := newTurns(1, time.Hour)
		if err := turns.take(t.Context(), 9); err != nil {
			t.Fatal(err)
		}
		var (
			order []int64
			mu    sync.Mutex
			all   sync.WaitGroup
		)
		for _, person := range []int64{1, 1, 1, 1, 2, 3, 3} { // the first one has the most
			all.Go(func() {
				if err := turns.take(t.Context(), person); err != nil {
					t.Error(err)
				}
				mu.Lock()
				order = append(order, person)
				mu.Unlock()
				time.Sleep(time.Second)
				turns.give()
			})
			synctest.Wait()
		}
		if len(order) != 0 {
			t.Errorf("%v go on although the only turn is taken", order)
		}
		turns.give()
		all.Wait()
		if want := []int64{1, 2, 3, 1, 3, 1, 1}; !slices.Equal(order, want) {
			t.Errorf("the order is %v, want %v", order, want)
		}
		if turns.free != 1 || len(turns.people) != 0 || len(turns.waiting) != 0 {
			t.Errorf("in the end, %d are free, and %v wait", turns.free, turns.waiting)
		}
	})
}

// Whoever goes away while waiting must not take a turn along.
func TestNoTurnIsLost(t *testing.T) {
	const places = 3
	turns := newTurns(places, time.Hour)
	var now, most atomic.Int64
	var all sync.WaitGroup
	for i := range 40 {
		all.Go(func() {
			for range 200 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(rand.IntN(200))*time.Microsecond)
				if err := turns.take(ctx, int64(i%7)); err == nil {
					n := now.Add(1)
					for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
					}
					time.Sleep(time.Duration(rand.IntN(20)) * time.Microsecond)
					now.Add(-1)
					turns.give()
				} else if !errors.Is(err, context.DeadlineExceeded) {
					t.Error(err)
				}
				cancel()
			}
		})
	}
	all.Wait()
	if n := most.Load(); n > places {
		t.Errorf("%d had a turn at the same time", n)
	}
	if turns.free != places || len(turns.people) != 0 || len(turns.waiting) != 0 {
		t.Errorf("in the end, %d are free, and %v wait", turns.free, turns.waiting)
	}
}

func TestOnlyTheEndOfAPushWaits(t *testing.T) {
	for name, reader := range map[string]func(io.Reader) io.Reader{
		"all at once": func(r io.Reader) io.Reader { return r }, "byte by byte": iotest.OneByteReader, "the end together with the rest": iotest.DataErrReader,
	} {
		for _, size := range []int{0, 1, 2, 4095, 4096, 4097, 100_000} {
			synctest.Test(t, func(t *testing.T) {
				turns, sent := newTurns(1, time.Hour), strings.Repeat("0123456789", size/10+1)[:size]
				_ = turns.take(t.Context(), 1)
				h := turns.hold(t.Context(), 2, reader(strings.NewReader(sent)))
				var got strings.Builder
				var all sync.WaitGroup
				all.Go(func() {
					if _, err := io.Copy(&got, h); err != nil {
						t.Error(err)
					}
				})
				synctest.Wait()
				if n := got.Len(); n != max(size-1, 0) {
					t.Errorf("%s: %d of %d bytes go on before it is their turn", name, n, size)
				}
				turns.give()
				all.Wait()
				if got.String() != sent {
					t.Errorf("%s: %d of %d bytes have come", name, got.Len(), size)
				}
				if turns.free != 0 {
					t.Error("the turn ends with the content, and not with the answer")
				}
				h.end()
				h.end()
				if turns.free != 1 {
					t.Errorf("%d are free after the answer", turns.free)
				}
			})
		}
	}
}

func TestPushesThatNeverHadATurn(t *testing.T) {
	broken := errors.New("broken")
	turns := newTurns(1, time.Hour)
	breaks := func() io.Reader {
		once := iotest.ErrReader(broken)
		return io.MultiReader(strings.NewReader("begin"), readerFunc(func(b []byte) (n int, err error) {
			n, err = once.Read(b)
			once = strings.NewReader("")
			return n, err
		}), strings.NewReader(" and goes on"))
	}
	h := turns.hold(t.Context(), 1, breaks())
	for range 2 {
		// The forge gets an end, so that it says what it has done. But without the last byte, which could be all that is missing.
		if got, err := io.ReadAll(h); strings.TrimPrefix(string(got), "begi") != "" || err != nil || !h.cut.Load() || turns.free != 1 {
			t.Errorf("a line that breaks: %q, %v, and %d are free", got, err, turns.free)
		}
	}
	h.end()
	ctx, over := context.WithCancel(t.Context())
	over()
	h = turns.hold(ctx, 1, breaks())
	if got, err := io.ReadAll(h); string(got) != "begi" || err != nil || !h.cut.Load() || h.passed.Load() != 4 {
		t.Errorf("the access has ended: %q, %v", got, err)
	}
	h.end()
	// All has come and it is its turn, but the access has ended in the same moment.
	h = turns.hold(ctx, 1, strings.NewReader("all"))
	if got, err := io.ReadAll(h); string(got) != "al" || err != nil || !h.cut.Load() || turns.free != 1 {
		t.Errorf("the access has ended before its turn: %q, %v, and %d are free", got, err, turns.free)
	}
	h.end()

	synctest.Test(t, func(t *testing.T) {
		turns := newTurns(1, time.Hour)
		_ = turns.take(t.Context(), 1)
		h, done := turns.hold(t.Context(), 2, strings.NewReader("all")), make(chan error)
		go func() { _, err := io.ReadAll(h); done <- err }()
		synctest.Wait()
		h.end() // the forge has refused it, for example
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("= %v", err)
		}
		turns.give()
		if turns.free != 1 || len(turns.waiting) != 0 {
			t.Errorf("%d are free, and %v wait", turns.free, turns.waiting)
		}
		_ = turns.take(t.Context(), 1)
		h = turns.hold(t.Context(), 2, strings.NewReader("all"))
		go func() {
			got, err := io.ReadAll(h)
			if string(got) != "al" {
				t.Errorf("the forge has got %q", got)
			}
			done <- err
		}()
		synctest.Wait()
		h.leave()
		if err := <-done; err != nil || !h.cut.Load() {
			t.Errorf("without the client: %v", err)
		}
		h.end()
		turns.give()
		// net/http can go on reading after the end.
		late := turns.hold(t.Context(), 3, strings.NewReader("all"))
		late.end()
		if _, err := io.ReadAll(late); err == nil || turns.free != 1 {
			t.Errorf("after the end: %v, and %d are free", err, turns.free)
		}
	})
}

// A large push can take the forge minutes. The others don't wait for all of it.
func TestLongTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		turns := newTurns(1, 10*time.Second)
		large, small := turns.hold(t.Context(), 1, strings.NewReader("large")), turns.hold(t.Context(), 2, strings.NewReader("small"))
		if _, err := io.ReadAll(large); err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if _, err := io.ReadAll(small); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(begin); waited != 10*time.Second {
			t.Errorf("the small one waited for %v", waited)
		}
		small.end()
		if turns.free != 1 {
			t.Errorf("%d are free after the small one", turns.free)
		}
		large.end()
		time.Sleep(time.Minute)
		if turns.free != 1 {
			t.Errorf("%d are free in the end, although there is only one", turns.free)
		}
	})
}
