package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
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
//
// If the client stops before, or its access ends, the forge gets an end without that byte. Git does nothing then, or has done it already because
// of a byte that means nothing, and in both cases it says so.
type held struct {
	from   *bufio.Reader
	turns  *turns
	person int64
	access context.Context // ends with that of the agent
	ctx    context.Context
	cancel context.CancelFunc
	all    bool         // has come, and it is or was this push's turn
	cut    atomic.Bool  // the client has stopped before that, or had to
	passed atomic.Int64 // bytes

	mu           sync.Mutex
	taken, ended bool
	late         *time.Timer
}

func (t *turns) hold(ctx context.Context, person int64, from io.Reader) *held {
	waits, cancel := context.WithCancel(ctx)
	return &held{from: bufio.NewReader(from), turns: t, person: person, access: ctx, ctx: waits, cancel: cancel}
}

func (h *held) Read(b []byte) (n int, err error) {
	defer func() { h.passed.Add(int64(n)) }()
	if h.cut.Load() {
		return 0, io.EOF
	} else if !h.all {
		some, err := h.from.Peek(2)
		if len(some) == 2 {
			return h.from.Read(b[:min(len(b), h.from.Buffered()-1)])
		}
		if errors.Is(err, io.EOF) {
			err = h.turn()
		}
		if err != nil {
			return 0, h.stop(err)
		}
		h.all = true
	}
	return h.from.Read(b)
}

// stop returns what the forge gets instead of the last byte.
func (h *held) stop(err error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended {
		return err
	}
	h.cut.Store(true)
	return io.EOF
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
	if h.access.Err() != nil { // in the same moment
		h.turns.give()
		return context.Cause(h.access)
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

// leave is for when the client has gone. If the push still waits, it stops. Afterwards, this changes nothing.
func (h *held) leave() { h.cancel() }

// end is for when the answer is there. Nothing can be read afterwards.
func (h *held) end() {
	h.cancel()
	h.mu.Lock()
	h.ended = true
	h.mu.Unlock()
	h.next()
}
