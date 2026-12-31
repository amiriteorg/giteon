package web

import (
	"container/list"
	"context"
	"regexp"
	"sync"
	"time"

	"github.com/amiriteorg/giteon/internal/forge"
)

// MergeAgain is how long Giteon believes that a branch isn't merged, while neither it nor the main line changes. The forge
// writes that down a moment after it has changed the main line. It is a variable for tests.
var MergeAgain = 30 * time.Second

// known remembers what the forge said about commits, for all people. Their ids are made from what is in them, so an answer
// about two ids stays right. But it says nothing about who may see it. So Giteon looks here only for ids that the forge has
// told this person a moment ago.
type known struct {
	commits *memory[between, commits]
	merges  *memory[merge, merged]
}

type (
	between struct {
		repository int64
		name       string // because links have it
		from, not  string
		most       int
	}
	commits struct {
		list  []forge.Commit
		total int
	}
	merge struct {
		repository         int64
		base, branch       string
		baseID, branchHead string
	}
	merged struct {
		yes   bool
		until time.Time // for a no
	}
)

func newKnown() *known {
	return &known{newMemory[between, commits](32 << 20), newMemory[merge, merged](4 << 20)}
}

var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (s *site) commits(ctx context.Context, access string, r forge.Repository, from, not string, most int) ([]forge.Commit, int, error) {
	key := between{r.ID, r.FullName, from, not, most}
	fixed := objectID.MatchString(from) && objectID.MatchString(not)
	if fixed {
		if c, found := s.known.commits.get(key); found {
			return c.list, c.total, nil
		}
	}
	list, total, err := s.forge.Commits(ctx, access, r, from, not, most)
	if fixed && err == nil {
		size := 200
		for _, c := range list {
			size += 200 + len(c.ID) + len(c.HTMLURL) + len(c.Content.Message) + len(c.Content.Author.Name) + 100*len(c.Parents)
		}
		s.known.commits.put(key, commits{list, total}, size)
	}
	return list, total, err
}

// merged says whether a pull request has merged a branch as it is, as one commit or as copies of its commits.
func (s *site) merged(ctx context.Context, access string, p *repositoryPage, one *work) (bool, error) {
	key := merge{p.ID, p.DefaultBranch, one.Branch, one.base, one.head}
	// Without the list of pull requests, nobody knows whether this person may see them, or how to understand the answer.
	fixed := !p.NoPulls && objectID.MatchString(one.base)
	if m, found := s.known.merges.get(key); fixed && found && (m.yes || time.Now().Before(m.until)) {
		return m.yes, nil
	}
	yes, err := s.forge.Merged(ctx, access, p.Repository, p.DefaultBranch, one.Branch, one.head)
	if err == nil && fixed {
		s.known.merges.put(key, merged{yes, time.Now().Add(MergeAgain)}, 300+len(one.Branch)+len(p.DefaultBranch))
	}
	return yes, err
}

// memory keeps what was used last, up to a size in bytes.
type memory[K comparable, V any] struct {
	mu         sync.Mutex
	size, most int
	order      *list.List // the last used first
	all        map[K]*list.Element
}

type entry[K comparable, V any] struct {
	key   K
	value V
	size  int
}

func newMemory[K comparable, V any](most int) *memory[K, V] {
	return &memory[K, V]{most: most, order: list.New(), all: map[K]*list.Element{}}
}

func (m *memory[K, V]) get(key K) (value V, found bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, found := m.all[key]
	if !found {
		return value, false
	}
	m.order.MoveToFront(e)
	return e.Value.(*entry[K, V]).value, true
}

func (m *memory[K, V]) put(key K, value V, size int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, found := m.all[key]; found {
		m.drop(e)
	}
	m.all[key] = m.order.PushFront(&entry[K, V]{key, value, size})
	for m.size += size; m.size > m.most; {
		m.drop(m.order.Back())
	}
}

func (m *memory[K, V]) drop(e *list.Element) {
	one := m.order.Remove(e).(*entry[K, V])
	delete(m.all, one.key)
	m.size -= one.size
}
