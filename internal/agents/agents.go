// Package agents knows the programs that work in repositories for people, and what each may do. An agent never gets
// anything that Forgejo accepts. It has a key, which is good only for its tasks and for asking for a lease. The lease opens
// one repository for an hour, and only through Giteon, which checks it at every request.
package agents

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/record"
	"github.com/amiriteorg/giteon/internal/seal"
)

var (
	// ErrName means that an agent can't have this name.
	ErrName = errors.New("an agent can't have this name")
	// ErrTaken means that another agent has the name, or had it.
	ErrTaken = errors.New("the name is taken")
	// ErrTooMany means that somebody has as many agents, or an agent as many leases, as Giteon allows.
	ErrTooMany = errors.New("too many")
	// ErrNames means that somebody has used up as many names as Giteon allows. Removing an agent doesn't help.
	ErrNames = errors.New("too many names")
	// ErrUntil means that an access would end in the past, or too late.
	ErrUntil = errors.New("the end is in the past or too late")
	// ErrNoAgent means that there is no such agent, or that it is somebody else's.
	ErrNoAgent = errors.New("no such agent")
	// ErrToken means that a key or a lease is not valid: made up, ended, replaced, or the one instead of the other.
	ErrToken = errors.New("the key or lease is not valid")
	// ErrNotAllowed means that the agent may not work in this repository.
	ErrNotAllowed = errors.New("the agent may not work in this repository")
	// ErrOwner means that the person behind the agent may not write to the repository.
	ErrOwner = errors.New("the agent's owner may not write to this repository")
	// ErrOwnerAway means that Giteon can't ask Forgejo as that person.
	ErrOwnerAway = errors.New("the agent's owner is not signed in to Giteon")
)

const (
	// Longest is the longest time for which an administrator can let an agent in.
	Longest = 90 * 24 * time.Hour

	leaseLife   = time.Hour
	mostAgents  = 50   // of one person
	mostNames   = 200  // the same, with those that were removed
	mostLeases  = 1000 // of one agent at a time. Git gets one each time that it needs a password
	keyPrefix   = "giteon_agent_"
	leasePrefix = "giteon_lease_"
)

// Names become parts of branch names.
var goodName = regexp.MustCompile(`^[a-z0-9](-?[a-z0-9]){1,38}$`)

// Owners lets Giteon ask Forgejo as a person who isn't there at the moment.
type Owners interface {
	As(ctx context.Context, person int64, ask func(ctx context.Context, access string) error) error
}

// Service manages agents.
type Service struct {
	db     *pgxpool.Pool
	forge  *forge.Client
	owners Owners
	key    []byte
}

// New returns a service. With another key, all agents need new keys.
func New(db *pgxpool.Pool, client *forge.Client, owners Owners, key []byte) (*Service, error) {
	derived, err := seal.Key(key, "giteon agents")
	return &Service{db, client, owners, derived}, err
}

// Agent is a program that works for a person.
type Agent struct {
	ID        int64
	Name      string
	Owner     int64 // Forgejo's number of the person
	CreatedAt time.Time
	UsedAt    *time.Time
}

// Branches is what the names of all branches begin with that the agent may change.
func (a Agent) Branches() string { return "agents/" + a.Name + "/" }

// Access says that an agent may work in a repository.
type Access struct {
	Agent      Agent
	Repository int64
	Until      time.Time
}

// hash is what the database keeps of a key or a lease. Whoever can only write to the database can't make one.
func (s *Service) hash(token string) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(token))
	return mac.Sum(nil)
}

func secret(prefix string) string { return prefix + strings.ToLower(rand.Text()+rand.Text()) }

// Create makes an agent for a person, and its key. Nobody can get the key again later.
func (s *Service) Create(ctx context.Context, owner int64, name string) (a Agent, key string, err error) {
	if !goodName.MatchString(name) {
		return a, "", ErrName
	}
	key = secret(keyPrefix)
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// One at a time for each person, so that the number holds.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('agents of ' || $1::bigint, 0))", owner); err != nil {
			return err
		}
		var names, count int
		if err := tx.QueryRow(ctx, "SELECT count(*), count(key_hash) FROM agents WHERE owner_id = $1", owner).Scan(&names, &count); err != nil {
			return err
		} else if names >= mostNames {
			return ErrNames
		} else if count >= mostAgents {
			return ErrTooMany
		}
		return tx.QueryRow(ctx, "INSERT INTO agents (name, owner_id, key_hash) VALUES ($1, $2, $3) RETURNING "+columns, name, owner, s.hash(key)).Scan(a.fields()...)
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" { // unique
		err = ErrTaken
	}
	return a, key, err
}

const columns = "id, name, owner_id, created_at, used_at"

func (a *Agent) fields() []any { return []any{&a.ID, &a.Name, &a.Owner, &a.CreatedAt, &a.UsedAt} }

// Of returns a person's agents.
func (s *Service) Of(ctx context.Context, owner int64) ([]Agent, error) {
	rows, err := s.db.Query(ctx, "SELECT "+columns+" FROM agents WHERE owner_id = $1 AND key_hash IS NOT NULL ORDER BY name", owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (a Agent, err error) { return a, row.Scan(a.fields()...) })
}

// Named returns the agent with this name, whoever it belongs to.
func (s *Service) Named(ctx context.Context, name string) (a Agent, err error) {
	err = s.db.QueryRow(ctx, "SELECT "+columns+" FROM agents WHERE name = $1 AND key_hash IS NOT NULL", name).Scan(a.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNoAgent
	}
	return a, err
}

// NewKey replaces an agent's key. The old one and all leases end at once.
func (s *Service) NewKey(ctx context.Context, owner, agent int64) (key string, err error) {
	key = secret(keyPrefix)
	return key, s.end(ctx, owner, agent, s.hash(key), record.NewKey, `WITH ended AS (DELETE FROM leases WHERE agent_id = $1)
		SELECT repository_id FROM agent_access WHERE agent_id = $1 AND expires_at > now() ORDER BY repository_id`)
}

// Remove ends everything that the agent may do. Its branches stay, and so does its name.
func (s *Service) Remove(ctx context.Context, owner, agent int64) error {
	// The leases go with the access. If somebody ends one of these in the same moment, only one of both has done it.
	return s.end(ctx, owner, agent, nil, record.Disallowed, `WITH ended AS (DELETE FROM agent_access WHERE agent_id = $1 RETURNING repository_id, expires_at)
		SELECT repository_id FROM ended WHERE expires_at > now() ORDER BY repository_id`)
}

// end takes an agent's key away, or replaces it. And ends more, and returns in which repositories the agent could work.
func (s *Service) end(ctx context.Context, owner, agent int64, hash []byte, what, and string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, "UPDATE agents SET key_hash = $3 WHERE id = $1 AND owner_id = $2 AND key_hash IS NOT NULL RETURNING name", agent, owner, hash).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAgent
		} else if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, and, agent)
		if err != nil {
			return err
		}
		places, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, repository := range places { // always in this order, so that two of these don't wait for each other
			if err := record.Add(ctx, tx, repository, record.Entry{What: what, Person: owner, Agent: name}); err != nil {
				return err
			}
		}
		return nil
	})
}

// Push writes down that an agent is about to push. It returns a number for Pushed.
func (s *Service) Push(ctx context.Context, l Lease, refs []record.Ref) (began int64, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		began, err = record.Begin(ctx, tx, l.Repository.ID, record.Entry{What: record.Pushing, Agent: l.Agent.Name, Refs: refs})
		return err
	})
	return began, err
}

// Pushed writes down what the forge has done with a push.
func (s *Service) Pushed(ctx context.Context, l Lease, began int64, refs []record.Ref) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return record.Add(ctx, tx, l.Repository.ID, record.Entry{What: record.Pushed, Agent: l.Agent.Name, Refs: refs, Ends: []int64{began}})
	})
}

// Tip returns the last commit of a branch, or forge.ErrNotFound.
func (s *Service) Tip(ctx context.Context, l Lease, branch string) (commit string, err error) {
	err = s.As(ctx, l.Agent, func(ctx context.Context, access string) error {
		tip, err := s.forge.Tip(ctx, access, l.Repository, branch)
		commit = tip.Commit.ID
		return err
	})
	return commit, err
}

// Allow lets an agent work in a repository until a time. The person has to administrate the repository.
func (s *Service) Allow(ctx context.Context, by int64, r forge.Repository, agent int64, until time.Time) (Access, error) {
	if now := time.Now(); !until.After(now) || until.After(now.Add(Longest)) {
		return Access{}, ErrUntil
	}
	var a Agent
	err := s.db.QueryRow(ctx, "SELECT "+columns+" FROM agents WHERE id = $1 AND key_hash IS NOT NULL", agent).Scan(a.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Access{}, ErrNoAgent
	} else if err != nil {
		return Access{}, err
	}
	if _, err := s.Open(ctx, a, r.ID); err != nil {
		return Access{}, err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The agent can have been removed in the meantime.
		tag, err := tx.Exec(ctx, `INSERT INTO agent_access (agent_id, repository_id, allowed_by, expires_at)
			SELECT id, $2, $3, $4 FROM agents WHERE id = $1 AND key_hash IS NOT NULL FOR SHARE
			ON CONFLICT (agent_id, repository_id) DO UPDATE SET allowed_by = excluded.allowed_by, allowed_at = now(), expires_at = excluded.expires_at`,
			agent, r.ID, by, until)
		if err != nil {
			return err
		} else if tag.RowsAffected() == 0 {
			return ErrNoAgent
		}
		return record.Add(ctx, tx, r.ID, record.Entry{What: record.Allowed, Person: by, Agent: a.Name, Until: until})
	})
	return Access{a, r.ID, until}, err
}

// Disallow ends an access and its leases. The person has to administrate the repository or own the agent.
func (s *Service) Disallow(ctx context.Context, person int64, r forge.Repository, agent int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		var open bool
		err := tx.QueryRow(ctx, `DELETE FROM agent_access x USING agents a WHERE x.agent_id = $1 AND x.repository_id = $2 AND a.id = x.agent_id
			AND ($3 OR a.owner_id = $4) RETURNING a.name, x.expires_at > now()`, agent, r.ID, r.Permissions.Admin, person).Scan(&name, &open)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAgent
		} else if err != nil || !open { // it was over already
			return err
		}
		return record.Add(ctx, tx, r.ID, record.Entry{What: record.Disallowed, Person: person, Agent: name})
	})
}

const accesses = `SELECT a.id, a.name, a.owner_id, a.created_at, a.used_at, x.repository_id, x.expires_at
	FROM agent_access x JOIN agents a ON a.id = x.agent_id WHERE x.expires_at > now() AND `

func (s *Service) accesses(ctx context.Context, where string, values ...any) ([]Access, error) {
	rows, err := s.db.Query(ctx, accesses+where+" ORDER BY a.name, x.repository_id", values...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (x Access, err error) {
		return x, row.Scan(append(x.Agent.fields(), &x.Repository, &x.Until)...)
	})
}

// In returns the agents that may work in a repository.
func (s *Service) In(ctx context.Context, repository int64) ([]Access, error) {
	return s.accesses(ctx, "x.repository_id = $1", repository)
}

// AccessOf returns where a person's agents may work.
func (s *Service) AccessOf(ctx context.Context, owner int64) ([]Access, error) {
	return s.accesses(ctx, "a.owner_id = $1", owner)
}

// OfOthers returns the agents of other people that work in these repositories, or that this person has let in anywhere.
func (s *Service) OfOthers(ctx context.Context, person int64, repositories []int64) ([]Access, error) {
	return s.accesses(ctx, "a.owner_id <> $1 AND (x.allowed_by = $1 OR x.repository_id = ANY($2))", person, repositories)
}

// Who returns the agent that has a key, and where it may work.
func (s *Service) Who(ctx context.Context, key string) (a Agent, list []Access, err error) {
	err = s.db.QueryRow(ctx, "SELECT "+columns+" FROM agents WHERE key_hash = $1", s.hash(key)).Scan(a.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil, ErrToken
	} else if err != nil {
		return a, nil, err
	}
	list, err = s.accesses(ctx, "a.id = $1", a.ID)
	return a, list, err
}

// Lease is what opens a repository for an agent.
type Lease struct {
	Token      string
	Agent      Agent
	Repository forge.Repository
	Until      time.Time
}

// Enter returns what an agent's key or lease opens at this moment. Git never gets in with a key, because Git's settings and
// addresses are where secrets get lost.
func (s *Service) Enter(ctx context.Context, token string, repository int64) (Lease, error) {
	if strings.HasPrefix(token, leasePrefix) {
		return s.Check(ctx, token, repository)
	}
	l, err := s.enter(ctx, token, repository)
	if err == nil { // people see when an agent last worked. Nothing else depends on it, and a minute more or less doesn't matter
		_, _ = s.db.Exec(ctx, "UPDATE agents SET used_at = now() WHERE id = $1 AND (used_at IS NULL OR used_at < now() - interval '1 minute')", l.Agent.ID)
	}
	return l, err
}

// enter returns what a lease would open for the agent that has the key.
func (s *Service) enter(ctx context.Context, key string, repository int64) (l Lease, err error) {
	a, list, err := s.Who(ctx, key)
	if err != nil {
		return l, err
	}
	at := slices.IndexFunc(list, func(x Access) bool { return x.Repository == repository })
	if at < 0 {
		return l, ErrNotAllowed
	}
	l = Lease{Agent: a, Until: list[at].Until}
	l.Repository, err = s.Open(ctx, a, repository)
	return l, err
}

// Lease makes one for the agent that has the key.
func (s *Service) Lease(ctx context.Context, key string, repository int64) (l Lease, err error) {
	if l, err = s.enter(ctx, key, repository); err != nil {
		return l, err
	}
	a := l.Agent
	l.Token = secret(leasePrefix)
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The key may have been replaced since then, and the access ended. The lock makes the one who does that wait, or
		// shows here what they did.
		var until time.Time
		err := tx.QueryRow(ctx, `UPDATE agents SET used_at = now() FROM agent_access x WHERE id = $1 AND key_hash = $2
			AND x.agent_id = id AND x.repository_id = $3 AND x.expires_at > now() RETURNING x.expires_at`, a.ID, s.hash(key), repository).Scan(&until)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrToken
		} else if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM leases WHERE agent_id = $1 AND expires_at > now()", a.ID).Scan(&count); err != nil {
			return err
		} else if count >= mostLeases {
			return ErrTooMany
		}
		return tx.QueryRow(ctx, `INSERT INTO leases (id, agent_id, repository_id, expires_at) VALUES ($1, $2, $3, least(now() + $4, $5))
			RETURNING expires_at`, s.hash(l.Token), a.ID, repository, leaseLife, until).Scan(&l.Until)
	})
	return l, err
}

// Check returns the agent and the repository that a lease opens at this moment. It asks Forgejo each time, so an agent
// loses its access together with its owner.
func (s *Service) Check(ctx context.Context, token string, repository int64) (l Lease, err error) {
	var of int64
	err = s.db.QueryRow(ctx, `SELECT a.id, a.name, a.owner_id, a.created_at, a.used_at, l.repository_id, l.expires_at
		FROM leases l JOIN agents a ON a.id = l.agent_id JOIN agent_access x ON (x.agent_id, x.repository_id) = (l.agent_id, l.repository_id)
		WHERE l.id = $1 AND l.expires_at > now() AND x.expires_at > now() AND a.key_hash IS NOT NULL`,
		s.hash(token)).Scan(append(l.Agent.fields(), &of, &l.Until)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, ErrToken
	} else if err != nil {
		return Lease{}, err
	}
	if of != repository {
		return Lease{}, ErrNotAllowed
	}
	l.Token = token
	l.Repository, err = s.Open(ctx, l.Agent, repository)
	return l, err
}

// Open asks Forgejo for a repository as the agent's owner, and whether they may write there. Only that shows
// everything: the lists that others can read still name somebody whose account was locked. Whether the agent itself may work
// there, the caller has to know already.
func (s *Service) Open(ctx context.Context, a Agent, repository int64) (r forge.Repository, err error) {
	err = s.As(ctx, a, func(ctx context.Context, access string) (err error) {
		r, err = s.forge.Repository(ctx, access, repository)
		if errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrForbidden) || err == nil && !r.Permissions.Push {
			return ErrOwner
		}
		return err
	})
	return r, err
}

// As asks Forgejo as the agent's owner.
func (s *Service) As(ctx context.Context, a Agent, ask func(ctx context.Context, access string) error) error {
	err := s.owners.As(ctx, a.Owner, ask)
	if errors.Is(err, forge.ErrSignedOut) {
		return ErrOwnerAway
	}
	return err
}

// Record writes a copy of what has happened in a repository, after the entry with a number.
func (s *Service) Record(ctx context.Context, w io.Writer, repository, after int64) error {
	return record.Copy(ctx, w, s.db, repository, after)
}

// Forward passes a Git request on to Forgejo, as the agent's owner. So whatever Forgejo itself does with a push, such as
// commenting on issues that a commit names, it does only where the owner may.
func (s *Service) Forward(ctx context.Context, l Lease, q forge.GitRequest) (answer *forge.GitAnswer, err error) {
	err = s.As(ctx, l.Agent, func(ctx context.Context, access string) (err error) {
		answer, err = s.forge.Git(ctx, access, l.Repository, q)
		return err
	})
	return answer, err
}

// Sweep deletes what has ended.
func (s *Service) Sweep(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "DELETE FROM leases WHERE expires_at < now()")
	if err == nil {
		_, err = s.db.Exec(ctx, "DELETE FROM agent_access WHERE expires_at < now()")
	}
	return err
}
