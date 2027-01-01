package agents

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/amiriteorg/giteon/internal/record"
)

// A program that runs wild stops at these, and not when the disk is full.
const (
	// MostChanges and MostBytes are for what an agent does in one repository on one day, in UTC. Each branch that a push makes, moves
	// or deletes is a change, and so is each commit, title or text that it proposes. Every change adds to the record, so this also limits that.
	MostChanges = 1000
	MostBytes   = 10 << 30
	// MostCalls is how often an agent may use the API and tools in one minute. Most of them cost the forge something.
	MostCalls = 600
)

var (
	// ErrDay means that the agent has done as much today as it may.
	ErrDay = errors.New("the agent has done as much today as it may")
	// ErrPace means that the agent has called too often in this minute.
	ErrPace = errors.New("the agent has called too often in this minute")
)

// Midnight returns when the next day begins.
func Midnight() time.Time { return time.Now().Truncate(24 * time.Hour).Add(24 * time.Hour) }

// Again returns in how many seconds an agent can go on that got this error, and 0 if that isn't a question of time.
func Again(err error) int {
	every := time.Duration(0)
	switch {
	case errors.Is(err, ErrDay):
		every = 24 * time.Hour
	case errors.Is(err, ErrPace):
		every = time.Minute
	default:
		return 0
	}
	now := time.Now()
	return int(now.Truncate(every).Add(every).Sub(now)/time.Second) + 1
}

// Use is what an agent has done in a repository today.
type Use struct {
	Changes int
	Bytes   int64
}

// Over says that it can't do any more today.
func (u Use) Over() bool { return u.Changes >= MostChanges || u.Bytes >= MostBytes }

const today = "(now() AT TIME ZONE 'UTC')::date"

// Push writes down that an agent is about to push. It returns a number for Pushed and how many bytes the push may have, or ErrDay.
func (s *Service) Push(ctx context.Context, l Lease, refs []record.Ref) (began, left int64, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if left, err = Count(ctx, tx, l.Agent.ID, l.Repository.ID, len(refs)); err != nil {
			return err
		}
		began, err = record.Begin(ctx, tx, l.Repository.ID, record.Entry{What: record.Pushing, Agent: l.Agent.Name, Refs: refs})
		return err
	})
	return began, left, err
}

// Count counts changes that an agent is about to make. It returns how many bytes it may still push today, or ErrDay.
func Count(ctx context.Context, tx pgx.Tx, agent, repository int64, changes int) (left int64, err error) {
	err = tx.QueryRow(ctx, `INSERT INTO agent_use AS u (agent_id, repository_id, day, changes, bytes)
		SELECT $1::bigint, $2::bigint, `+today+`, $3::integer, 0 WHERE $3::integer <= $4::integer
		ON CONFLICT (agent_id, repository_id, day) DO UPDATE SET changes = u.changes + excluded.changes
		WHERE u.changes + excluded.changes <= $4 AND u.bytes < $5::bigint RETURNING $5::bigint - bytes`, agent, repository, changes, MostChanges, int64(MostBytes)).Scan(&left)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrDay
	}
	return left, err
}

// Spend counts bytes that have come, and returns ErrDay if the day is used up with them.
func (s *Service) Spend(ctx context.Context, l Lease, bytes int64) error {
	used, err := spend(ctx, s.db, l, bytes)
	if err == nil && used > MostBytes {
		err = ErrDay
	}
	return err
}

// Pushed counts the rest of the bytes, and writes down what the forge has done with these branches, if it has said that.
func (s *Service) Pushed(ctx context.Context, l Lease, bytes, began int64, refs []record.Ref) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := spend(ctx, tx, l, bytes); err != nil || refs == nil {
			return err
		}
		return record.Add(ctx, tx, l.Repository.ID, record.Entry{What: record.Pushed, Agent: l.Agent.Name, Refs: refs, Ends: []int64{began}})
	})
}

func spend(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, l Lease, bytes int64) (used int64, err error) {
	err = db.QueryRow(ctx, `INSERT INTO agent_use AS u (agent_id, repository_id, day, changes, bytes) VALUES ($1, $2, `+today+`, 0, $3)
		ON CONFLICT (agent_id, repository_id, day) DO UPDATE SET bytes = u.bytes + excluded.bytes RETURNING bytes`, l.Agent.ID, l.Repository.ID, bytes).Scan(&used)
	return used, err
}

// Left returns ErrDay if an agent can't make so many changes any more today. It counts nothing.
func (s *Service) Left(ctx context.Context, l Lease, changes int) error {
	var u Use
	err := s.db.QueryRow(ctx, "SELECT changes, bytes FROM agent_use WHERE agent_id = $1 AND repository_id = $2 AND day = "+today, l.Agent.ID, l.Repository.ID).Scan(&u.Changes, &u.Bytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err == nil && (u.Changes+changes > MostChanges || u.Bytes >= MostBytes) {
		err = ErrDay
	}
	return err
}

// calls counts those of each agent in this minute. Only this process knows them, and after a start it begins anew.
type calls struct {
	sync.Mutex
	minute time.Time
	of     map[int64]int
}

// Pace counts a call with a key or a lease, and returns ErrPace if it is one too many. Whether that is valid, others say.
func (s *Service) Pace(ctx context.Context, token string) error {
	var agent int64
	err := s.db.QueryRow(ctx, "SELECT id FROM agents WHERE key_hash = $1 UNION ALL SELECT agent_id FROM leases WHERE id = $1 AND expires_at > now()", s.hash(token)).Scan(&agent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return s.calls.count(agent, time.Now())
}

func (c *calls) count(agent int64, now time.Time) error {
	c.Lock()
	defer c.Unlock()
	if now = now.Truncate(time.Minute); !now.Equal(c.minute) {
		c.minute, c.of = now, map[int64]int{}
	}
	if c.of[agent] >= MostCalls {
		return ErrPace
	}
	c.of[agent]++
	return nil
}
