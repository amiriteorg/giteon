package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/amiriteorg/giteon/internal/forge"
)

// slowly lets a reader take its time for each part of a long answer, but not for ever.
type slowly struct {
	http.ResponseWriter
	begun bool
}

func (s *slowly) Write(b []byte) (int, error) {
	s.begun = true
	_ = http.NewResponseController(s.ResponseWriter).SetWriteDeadline(time.Now().Add(30 * time.Second))
	return s.ResponseWriter.Write(b)
}

// How many copies are on their way at once, for one person and for all. Each needs memory for as long as its reader takes.
const copiesOfOne, copiesOfAll = 2, 16

var errCopies = errors.New("too many copies at once")

type copies struct {
	sync.Mutex
	all int
	of  map[int64]int // people
}

func (c *copies) begin(person int64) bool {
	c.Lock()
	defer c.Unlock()
	if c.all == copiesOfAll || c.of[person] == copiesOfOne {
		return false
	}
	if c.of == nil {
		c.of = map[int64]int{}
	}
	c.all++
	c.of[person]++
	return true
}

func (c *copies) end(person int64) {
	c.Lock()
	defer c.Unlock()
	c.all--
	if c.of[person]--; c.of[person] == 0 {
		delete(c.of, person)
	}
}

func (a *api) record(ctx context.Context, w http.ResponseWriter, r *http.Request, access string, repository forge.Repository) error {
	after := int64(0)
	if text := r.URL.Query().Get("after"); text != "" {
		var err error
		if after, err = strconv.ParseInt(text, 10, 64); err != nil || after < 0 {
			return errInvalid
		}
	}
	person, err := a.forge.User(ctx, access)
	if err != nil {
		return err
	} else if !a.copies.begin(person.ID) {
		return errCopies
	}
	defer a.copies.end(person.ID)
	w.Header().Set("Content-Type", "application/jsonl")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="record-%d.jsonl"`, repository.ID))
	out := &slowly{ResponseWriter: w}
	err = a.agents.Record(ctx, out, repository.ID, after)
	if err != nil && out.begun {
		panic(http.ErrAbortHandler) // so that nobody takes a part for the whole
	} else if err != nil {
		w.Header().Del("Content-Disposition")
	}
	return err
}
