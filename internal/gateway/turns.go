package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"
)

// turns lets only some pushes be worked on at the same time. For each, the forge starts its program three times, and more
// at once than there are processors only take longer, for the agents and for everybody who looks at a page. Whoever has
// many pushes waits longer than somebody with one, because the next turn goes to another person each time.
type turns struct {
	longest time.Duration // of a push that is held
	mu      sync.Mutex
	free    int
	waiting map[int64][]chan struct{}
	people  []int64 // who wait, the next first
}

func newTurns(n int, longest time.Duration) *turns {
	return &turns{longest: longest, free: n, waiting: map[int64][]chan struct{}{}}
}

// try takes a turn if there is a free one. Then nobody waits.
func (t *turns) try() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.free == 0 {
		return false
	}
	t.free--
	return true
}

// take waits for a turn, until ctx ends. Call give afterwards.
func (t *turns) take(ctx context.Context, person int64) error {
	t.mu.Lock()
	if t.free > 0 {
		t.free--
		t.mu.Unlock()
		return nil
	}
	ready := make(chan struct{})
	if len(t.waiting[person]) == 0 {
		t.people = append(t.people, person)
	}
	t.waiting[person] = append(t.waiting[person], ready)
	t.mu.Unlock()
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
	}
	t.mu.Lock()
	i := slices.Index(t.waiting[person], ready)
	if i >= 0 {
		if t.waiting[person] = slices.Delete(t.waiting[person], i, i+1); len(t.waiting[person]) == 0 {
			delete(t.waiting, person)
			t.people = slices.DeleteFunc(t.people, func(p int64) bool { return p == person })
		}
	}
	t.mu.Unlock()
	if i < 0 { // it came at the same moment
		t.give()
	}
	return context.Cause(ctx)
}

func (t *turns) give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.people) == 0 {
		t.free++
		return
	}
	person := t.people[0]
	t.people = t.people[1:]
	list := t.waiting[person]
	if len(list) > 1 {
		t.waiting[person] = list[1:]
		t.people = append(t.people, person)
	} else {
		delete(t.waiting, person)
	}
	close(list[0])
}

// held passes on what a client sends, except for the last byte. That goes on only when it is this push's turn. Until then,
// the forge can't begin with what Git sends, and somebody with a slow line keeps nobody waiting. Nor does a large push that
// takes the forge minutes: after the longest time for a turn, the next one begins as well. A client that isn't Git can add
// a byte that means nothing, and gets past its turn. That gives it no access, and no more transfers than it may have.
type held struct {
	from   *bufio.Reader
	turns  *turns
	person int64
	ctx    context.Context
	cancel context.CancelFunc
	all    bool // has come, and it is or was this push's turn

	mu           sync.Mutex
	taken, ended bool
	late         *time.Timer
}

func (t *turns) hold(ctx context.Context, person int64, from io.Reader) *held {
	ctx, cancel := context.WithCancel(ctx)
	return &held{from: bufio.NewReader(from), turns: t, person: person, ctx: ctx, cancel: cancel}
}

func (h *held) Read(b []byte) (int, error) {
	if !h.all {
		if some, err := h.from.Peek(2); len(some) == 2 {
			return h.from.Read(b[:min(len(b), h.from.Buffered()-1)])
		} else if !errors.Is(err, io.EOF) {
			return 0, err
		}
		if err := h.turn(); err != nil {
			return 0, err
		}
		h.all = true
	}
	return h.from.Read(b)
}

func (h *held) turn() error {
	if err := h.turns.take(h.ctx, h.person); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended { // net/http may still read when the answer is there
		h.turns.give()
		return io.ErrUnexpectedEOF
	}
	h.taken, h.late = true, time.AfterFunc(h.turns.longest, h.next)
	return nil
}

// next lets another push go on, if that hasn't happened yet.
func (h *held) next() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.taken {
		h.taken = false
		h.late.Stop()
		h.turns.give()
	}
}

// end is for when the answer is there. Nothing can be read afterwards.
func (h *held) end() {
	h.cancel()
	h.mu.Lock()
	h.ended = true
	h.mu.Unlock()
	h.next()
}
