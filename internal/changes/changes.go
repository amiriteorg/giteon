// Package changes notices what happens in repositories. Forgejo sends a message when something changes, but it sends
// each only once. So a message is no more than a hint to look: giteond asks Forgejo for the current state, compares
// it with what it saw last, and writes down the difference. It also looks without a hint from time to time. Messages
// that come twice, in the wrong order or not at all then make no difference, except for how long it takes.
package changes

import (
	"context"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/seal"
)

var (
	// ErrNotFollowed means that nobody has asked Giteon to follow the repository.
	ErrNotFollowed = errors.New("the repository is not followed")
	// ErrSignature means that a message does not come from Forgejo.
	ErrSignature = errors.New("the signature is wrong")
	// errOvertaken means that a look took so long that another one began.
	errOvertaken = errors.New("another look has begun")
)

const (
	// Between two looks without a hint, give or take a tenth, so that many repositories aren't due at the same moment.
	// This is how late a change is noticed if its message was lost.
	interval = 10 * time.Minute
	// A look may take this long. After the lease, another one begins.
	patience = time.Minute
	lease    = 2 * patience
	// After a failed look: 10 s, 20 s, 40 s and so on, but never longer than an hour.
	firstRetry, lastRetry = 10 * time.Second, time.Hour
	// So many failures in a row are more than a restart of the forge.
	stuckAfter = 5
	// How long changes are kept, and a repository that the forge no longer shows.
	keepChanges, keepLost = 90 * 24 * time.Hour, 30 * 24 * time.Hour
	lookers               = 4
)

// Reader is Giteon's own account, with which it looks. Repositories have to be shared with it.
type Reader struct{ Name, Token string }

// Service follows repositories.
type Service struct {
	db      *pgxpool.Pool
	forge   *forge.Client
	reader  Reader
	address string // where Forgejo sends its messages, without the repository's number
	box     cipher.AEAD
	log     *slog.Logger
	wake    chan struct{}
}

// New returns a service. The key protects the secrets for the signatures in the database.
func New(db *pgxpool.Pool, client *forge.Client, reader Reader, address string, key []byte, log *slog.Logger) (*Service, error) {
	box, err := seal.New(key, "giteon hooks")
	if err != nil {
		return nil, err
	}
	return &Service{db, client, reader, address, box, log, make(chan struct{}, lookers)}, nil
}

// Follow begins to follow a repository, with the token of somebody who administrates it.
func (s *Service) Follow(ctx context.Context, access string, r forge.Repository) error {
	secret := rand.Text() + rand.Text()
	// First here, because the first message can arrive before Forgejo has answered.
	_, err := s.db.Exec(ctx, `INSERT INTO followed (repository_id, secret) VALUES ($1, $2)
		ON CONFLICT (repository_id) DO UPDATE SET secret = excluded.secret, due_at = now(), hints = followed.hints + 1, failures = 0, problem = NULL`,
		r.ID, s.box.Seal(nil, nil, []byte(secret), number(r.ID)))
	if err != nil {
		return err
	}
	if err := s.forge.Follow(ctx, access, r, s.reader.Name, s.hook(r.ID), secret); err != nil {
		_, _ = s.db.Exec(ctx, "DELETE FROM followed WHERE repository_id = $1 AND checked_at IS NULL", r.ID)
		return err
	}
	return s.hint(ctx, r.ID)
}

// Unfollow stops, and forgets what was seen.
func (s *Service) Unfollow(ctx context.Context, access string, r forge.Repository) error {
	if err := s.forge.Unfollow(ctx, access, r, s.reader.Name, s.hook(r.ID)); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "DELETE FROM followed WHERE repository_id = $1", r.ID)
	return err
}

func (s *Service) hook(repository int64) string {
	return s.address + "/" + strconv.FormatInt(repository, 10)
}

// Receive takes a message from Forgejo. The content doesn't matter, only that it comes from there.
func (s *Service) Receive(ctx context.Context, repository int64, body []byte, signature string) error {
	var sealed []byte
	err := s.db.QueryRow(ctx, "SELECT secret FROM followed WHERE repository_id = $1", repository).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSignature // whether it is followed is nobody else's business
	} else if err != nil {
		return err
	}
	secret, err := s.box.Open(nil, nil, sealed, number(repository))
	if err != nil {
		return ErrSignature // the key was changed, so somebody has to follow it again
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if given, err := hex.DecodeString(signature); err != nil || !hmac.Equal(given, mac.Sum(nil)) {
		return ErrSignature
	}
	return s.hint(ctx, repository)
}

// hint has somebody look soon.
func (s *Service) hint(ctx context.Context, repository int64) error {
	_, err := s.db.Exec(ctx, "UPDATE followed SET hints = hints + 1, due_at = now() WHERE repository_id = $1", repository)
	select {
	case s.wake <- struct{}{}:
	default: // enough of them are awake
	}
	return err
}

// Status says how well following works.
type Status struct {
	State     string // waiting for the first look, following, late, or stuck
	Problem   string
	CheckedAt *time.Time
}

// Status returns ErrNotFollowed if nobody asked for it.
func (s *Service) Status(ctx context.Context, repository int64) (Status, error) {
	var (
		st       Status
		failures int
		problem  *string
	)
	err := s.db.QueryRow(ctx, "SELECT failures, problem, checked_at FROM followed WHERE repository_id = $1", repository).Scan(&failures, &problem, &st.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, ErrNotFollowed
	} else if err != nil {
		return st, err
	}
	if problem != nil {
		st.Problem = *problem
	}
	switch {
	case failures >= stuckAfter:
		st.State = "stuck"
	case failures > 0:
		st.State = "late"
	case st.CheckedAt == nil:
		st.State = "waiting"
	default:
		st.State = "following"
	}
	return st, nil
}

// Change is one difference between two looks. Several changes of the same thing between them count as one.
type Change struct {
	ID            int64
	Kind          string // ref or pull_request
	Name          string // refs/heads/main, or 12
	Before, After *string
	SeenAt        time.Time
}

// Newest asks List for the last changes, whatever their ids.
const Newest int64 = -1

// List returns changes in the order in which they were seen: the first ones after an id, or the newest.
func (s *Service) List(ctx context.Context, repository, after int64, limit int) ([]Change, error) {
	if _, err := s.Status(ctx, repository); err != nil {
		return nil, err
	}
	const columns = "SELECT id, kind, name, before, after, seen_at FROM changes WHERE repository_id = $1 "
	query, args := columns+"AND id > $3 ORDER BY id LIMIT $2", []any{repository, limit, after}
	if after == Newest {
		query, args = "SELECT * FROM ("+columns+"ORDER BY id DESC LIMIT $2) newest ORDER BY id", args[:2]
	}
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Change])
}

// Run looks at repositories until ctx ends.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range lookers {
		wg.Go(func() {
			for ctx.Err() == nil {
				if found, err := s.next(ctx); err != nil && ctx.Err() == nil {
					s.log.Error("could not look at a repository", "error", err)
				} else if found && err == nil {
					continue
				}
				select {
				case <-ctx.Done():
				case <-s.wake:
				case <-time.After(2 * time.Second):
				}
			}
		})
	}
	wg.Wait()
}

// next looks at one repository that is due, if there is any.
func (s *Service) next(ctx context.Context) (found bool, err error) {
	var (
		repository, hints int64
		until             time.Time
	)
	err = s.db.QueryRow(ctx, `UPDATE followed SET leased_until = now() + $1 WHERE repository_id = (
		SELECT repository_id FROM followed WHERE due_at <= now() AND (leased_until IS NULL OR leased_until < now())
		ORDER BY due_at LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING repository_id, hints, leased_until`, lease).Scan(&repository, &hints, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	looking, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	seen, err := s.look(looking, repository)
	ended := ctx.Err() != nil
	// From here on, giteond's own end must not leave the lease behind.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err == nil {
		err = s.store(ctx, repository, hints, until, seen)
	} else if ended {
		_, err = s.db.Exec(ctx, "UPDATE followed SET leased_until = NULL WHERE repository_id = $1 AND leased_until = $2", repository, until)
		return true, err
	}
	if errors.Is(err, errOvertaken) {
		return true, nil
	} else if err != nil {
		return true, s.failed(ctx, repository, hints, until, err)
	}
	return true, nil
}

type state struct {
	refs  []forge.Ref
	pulls []forge.PullRequest
}

func (s *Service) look(ctx context.Context, repository int64) (now state, err error) {
	r, err := s.forge.Repository(ctx, s.reader.Token, repository)
	if err != nil {
		return now, err
	}
	var since *time.Time
	if err := s.db.QueryRow(ctx, "SELECT max(updated_at) FROM pull_requests WHERE repository_id = $1", repository).Scan(&since); err != nil {
		return now, err
	}
	if since == nil {
		since = new(time.Time)
	}
	// The pull requests first. A merge moves the branch too, so whoever reads that a pull request was merged also finds
	// the new commit among the changes, or before them.
	if now.pulls, err = s.forge.PullRequests(ctx, s.reader.Token, r, *since); err != nil {
		return now, err
	}
	now.refs, err = s.forge.Refs(ctx, s.reader.Token, r)
	return now, err
}

// store writes the new state and the changes, all or nothing.
func (s *Service) store(ctx context.Context, repository, hints int64, until time.Time, now state) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var first bool
		// If a message has arrived in the meantime, it may be about something that this look has missed.
		err := tx.QueryRow(ctx, `UPDATE followed SET leased_until = NULL, failures = 0, problem = NULL,
			due_at = CASE WHEN hints = $3 THEN now() + $4::interval * (0.9 + random() * 0.2) ELSE now() END, checked_at = now()
			FROM (SELECT checked_at IS NULL AS first FROM followed WHERE repository_id = $1 FOR UPDATE) AS before
			WHERE repository_id = $1 AND leased_until = $2 RETURNING before.first`,
			repository, until, hints, interval).Scan(&first)
		if errors.Is(err, pgx.ErrNoRows) {
			return errOvertaken
		} else if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		change := func(kind, name string, before, after *string) {
			if !first { // everything is new at the first look, but nothing has changed
				batch.Queue("INSERT INTO changes (repository_id, kind, name, before, after) VALUES ($1, $2, $3, $4, $5)", repository, kind, name, before, after)
			}
		}

		pulls, err := known(ctx, tx, "SELECT number::text, state FROM pull_requests WHERE repository_id = $1", repository)
		if err != nil {
			return err
		}
		slices.SortFunc(now.pulls, func(a, b forge.PullRequest) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
		for _, p := range now.pulls {
			state, name := p.State, strconv.FormatInt(p.Number, 10)
			if p.Merged {
				state = "merged"
			}
			old, seen := pulls[name]
			if !seen {
				change("pull_request", name, nil, &state)
			} else if old != state {
				change("pull_request", name, &old, &state)
			}
			pulls[name] = state // the same one can be on two pages
			batch.Queue(`INSERT INTO pull_requests (repository_id, number, state, updated_at) VALUES ($1, $2, $3, $4)
				ON CONFLICT (repository_id, number) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`, repository, p.Number, state, p.UpdatedAt)
		}

		refs, err := known(ctx, tx, "SELECT name, object_id FROM refs WHERE repository_id = $1", repository)
		if err != nil {
			return err
		}
		slices.SortFunc(now.refs, func(a, b forge.Ref) int { return strings.Compare(a.Name, b.Name) })
		for _, ref := range now.refs {
			old, seen := refs[ref.Name]
			delete(refs, ref.Name)
			if seen && old == ref.Object.ID {
				continue
			}
			var before *string
			if seen {
				before = &old
			}
			change("ref", ref.Name, before, &ref.Object.ID)
			batch.Queue(`INSERT INTO refs (repository_id, name, object_id) VALUES ($1, $2, $3)
				ON CONFLICT (repository_id, name) DO UPDATE SET object_id = excluded.object_id`, repository, ref.Name, ref.Object.ID)
		}
		for _, name := range slices.Sorted(maps.Keys(refs)) {
			old := refs[name]
			change("ref", name, &old, nil)
			batch.Queue("DELETE FROM refs WHERE repository_id = $1 AND name = $2", repository, name)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

// failed gives the repository back, and has somebody try again later.
func (s *Service) failed(ctx context.Context, repository, hints int64, until time.Time, cause error) error {
	problem := "unavailable"
	if errors.Is(cause, forge.ErrNotFound) || errors.Is(cause, forge.ErrForbidden) {
		problem = "not_shared"
	}
	var failures int
	err := s.db.QueryRow(ctx, `UPDATE followed SET leased_until = NULL, failures = failures + 1, problem = $4,
		due_at = CASE WHEN hints = $3 THEN now() + least($6::interval, $5::interval * 2 ^ least(failures, 20)) * (0.9 + random() * 0.2) ELSE now() END
		WHERE repository_id = $1 AND leased_until = $2 RETURNING failures`,
		repository, until, hints, problem, firstRetry, lastRetry).Scan(&failures)
	if errors.Is(err, pgx.ErrNoRows) { // overtaken, or not followed any more
		return nil
	} else if err != nil {
		return err
	}
	if failures == 1 || failures == stuckAfter {
		s.log.Warn("could not look at a repository", "repository", repository, "failures", failures, "error", cause)
	}
	return nil
}

// Sweep deletes old changes, and repositories that the forge has not shown for a long time.
func (s *Service) Sweep(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM changes WHERE seen_at < now() - $1::interval", keepChanges); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "DELETE FROM followed WHERE failures > 0 AND coalesce(checked_at, followed_at) < now() - $1::interval", keepLost)
	return err
}

func known(ctx context.Context, tx pgx.Tx, query string, repository int64) (map[string]string, error) {
	rows, err := tx.Query(ctx, query, repository)
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	var name, value string
	_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error { found[name] = value; return nil })
	return found, err
}

func number(repository int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(repository)) }
