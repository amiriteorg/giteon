// Package changes notices what happens in repositories. Forgejo sends a message when something changes, but it sends
// each only once. So a message is no more than a hint to look: giteond asks Forgejo for the current state, compares
// it with what it saw last, and writes down the difference. It also looks without a hint from time to time. Messages
// that come twice, in the wrong order or not at all then make no difference, except for how long it takes.
package changes

import (
	"cmp"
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
	"regexp"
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
	// ErrBusy means that somebody else is changing at the moment whether, or how, the repository is followed.
	ErrBusy = errors.New("somebody else is changing this")
	// ErrCursor means that a cursor has the wrong form.
	ErrCursor = errors.New("not a cursor")
	// ErrLostCursor means that the cursor is from another list, so nobody can tell what came after it. The database was
	// restored from a backup, or the repository was not followed for a while.
	ErrLostCursor = errors.New("the cursor is from another list")
	// ErrSignature means that a message does not come from Forgejo.
	ErrSignature = errors.New("the signature is wrong")
	errSealed    = errors.New("the secret can't be decrypted")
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
	// So many failures in a row are more than a restart of the forge.
	stuckAfter = 5
	// Pull requests can get a time that is a bit older than what was seen already: one begins earlier, and is written
	// later. Anything else that is older, somebody has set by hand. All are read once a day, for those,
	// and once an hour if one is missing.
	overlap, readAll, readMissing = 5 * time.Minute, 24 * time.Hour, time.Hour
	// How long changes are kept, and a repository that is no longer shared with Giteon.
	keepChanges, keepLost = 90 * 24 * time.Hour, 30 * 24 * time.Hour
	lookers               = 4
)

// later is the time of the next try, in SQL. The column counts the failures before this one.
func later(column string) string {
	return "now() + least(interval '1 hour', interval '10 seconds' * 2 ^ least(" + column + ", 20)) * (0.9 + random() * 0.2)"
}

// PullPatience is how long a look may take for the pull requests. It has to leave some time for the refs. It is a variable
// for tests.
var PullPatience = 40 * time.Second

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
	busy    sync.Map // repositories whose following is being changed; there is only one giteond
}

// New returns a service. The key protects the secrets for the signatures in the database.
func New(db *pgxpool.Pool, client *forge.Client, reader Reader, address string, key []byte, log *slog.Logger) (*Service, error) {
	box, err := seal.New(key, "giteon hooks")
	if err != nil {
		return nil, err
	}
	return &Service{db: db, forge: client, reader: reader, address: address, box: box, log: log, wake: make(chan struct{}, lookers)}, nil
}

// alone lets only one caller at a time change how a repository is followed. It also goes on if that caller goes away,
// because half of a change could leave Giteon without messages.
func (s *Service) alone(ctx context.Context, repository int64, change func(context.Context) error) error {
	if _, busy := s.busy.LoadOrStore(repository, true); busy {
		return ErrBusy
	}
	defer s.busy.Delete(repository)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return change(ctx)
}

// Follow begins to follow a repository, with the token of somebody who administrates it.
func (s *Service) Follow(ctx context.Context, access string, r forge.Repository) error {
	return s.alone(ctx, r.ID, func(ctx context.Context) error {
		// The same secret again, so that the messages stay valid whatever happens in between.
		secret, err := s.secret(ctx, r.ID)
		if errors.Is(err, ErrNotFollowed) || errors.Is(err, errSealed) {
			secret = []byte(rand.Text() + rand.Text())
		} else if err != nil {
			return err
		}
		if err := s.forge.Follow(ctx, access, r, s.reader.Name, s.hook(r.ID), string(secret)); err != nil {
			return err
		}
		_, err = s.db.Exec(ctx, `INSERT INTO followed (repository_id, secret) VALUES ($1, $2)
			ON CONFLICT (repository_id) DO UPDATE SET secret = excluded.secret, failures = 0, problem = NULL, pulls_failures = 0, pulls_wait = NULL`,
			r.ID, s.box.Seal(nil, nil, secret, number(r.ID)))
		if err != nil {
			return err
		}
		return s.hint(ctx, r.ID)
	})
}

// Unfollow stops, and forgets what was seen.
func (s *Service) Unfollow(ctx context.Context, access string, r forge.Repository) error {
	return s.alone(ctx, r.ID, func(ctx context.Context) error {
		if err := s.forge.Unfollow(ctx, access, r, s.reader.Name, s.hook(r.ID)); err != nil {
			return err
		}
		_, err := s.db.Exec(ctx, "DELETE FROM followed WHERE repository_id = $1", r.ID)
		return err
	})
}

// secret returns the one with which Forgejo signs its messages. errSealed means that Giteon's key was changed.
func (s *Service) secret(ctx context.Context, repository int64) ([]byte, error) {
	var sealed []byte
	err := s.db.QueryRow(ctx, "SELECT secret FROM followed WHERE repository_id = $1", repository).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFollowed
	} else if err != nil {
		return nil, err
	}
	secret, err := s.box.Open(nil, nil, sealed, number(repository))
	if err != nil {
		return nil, errSealed
	}
	return secret, nil
}

func (s *Service) hook(repository int64) string {
	return s.address + "/" + strconv.FormatInt(repository, 10)
}

// Receive takes a message from Forgejo. The content doesn't matter, only that it comes from there.
func (s *Service) Receive(ctx context.Context, repository int64, body []byte, signature string) error {
	secret, err := s.secret(ctx, repository)
	if errors.Is(err, ErrNotFollowed) || errors.Is(err, errSealed) {
		return ErrSignature // why is nobody else's business
	} else if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if given, err := hex.DecodeString(signature); err != nil || !hmac.Equal(given, mac.Sum(nil)) {
		return ErrSignature
	}
	return s.hint(ctx, repository)
}

// hint has somebody look soon. If the last look has ended giteond, a message must not bring the next one forward.
func (s *Service) hint(ctx context.Context, repository int64) error {
	_, err := s.db.Exec(ctx, `UPDATE followed SET hints = hints + 1, due_at = CASE WHEN problem = 'interrupted' THEN due_at ELSE now() END
		WHERE repository_id = $1`, repository)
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
		missing  bool
	)
	err := s.db.QueryRow(ctx, "SELECT failures, problem, checked_at, pulls_missing FROM followed WHERE repository_id = $1", repository).
		Scan(&failures, &problem, &st.CheckedAt, &missing)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, ErrNotFollowed
	} else if err != nil {
		return st, err
	}
	if problem != nil {
		st.Problem = *problem
	}
	if _, err := s.secret(ctx, repository); errors.Is(err, errSealed) && failures == 0 {
		st.State, st.Problem = "late", "no_messages"
		return st, nil
	} else if err != nil && !errors.Is(err, errSealed) {
		return st, err
	}
	switch {
	case failures >= stuckAfter:
		st.State = "stuck"
	case failures > 0:
		st.State = "late"
	case missing:
		st.State, st.Problem = "late", "pull_requests"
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

// List returns changes in the order in which they were seen, and a cursor for what comes after them. It begins after a
// cursor, at the oldest one with 0, or with the newest ones if after is empty.
func (s *Service) List(ctx context.Context, repository int64, after string, limit int) (list []Change, cursor string, err error) {
	given, last := "", int64(0)
	if after != "" && after != "0" {
		parts := cursorForm.FindStringSubmatch(after)
		if parts == nil {
			return nil, "", ErrCursor
		}
		given = parts[1]
		if last, err = strconv.ParseInt(parts[2], 10, 64); err != nil {
			return nil, "", ErrCursor
		}
	}
	// One moment for all of it, or the repository could be followed anew in between.
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// The ids begin again after a restore, and there is a gap after a time without following. So a cursor also names
		// the list. A restored database is in another cluster, or has another oid there.
		var name string
		err := tx.QueryRow(ctx, `SELECT concat_ws(' ', c.system_identifier, d.oid, extract(epoch FROM f.followed_at))
			FROM pg_control_system() c, pg_database d, followed f WHERE d.datname = current_database() AND f.repository_id = $1`, repository).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFollowed
		} else if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(name))
		name = hex.EncodeToString(sum[:8])
		if given != "" && given != name {
			return ErrLostCursor
		}
		const columns = "SELECT id, kind, name, before, after, seen_at FROM changes WHERE repository_id = $1 "
		query, args := columns+"AND id > $3 ORDER BY id LIMIT $2", []any{repository, limit, last}
		if after == "" {
			query, args = "SELECT * FROM ("+columns+"ORDER BY id DESC LIMIT $2) newest ORDER BY id", args[:2]
		}
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		if list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Change]); err != nil {
			return err
		}
		if len(list) > 0 {
			last = list[len(list)-1].ID
		}
		cursor = name + "-" + strconv.FormatInt(last, 10)
		return nil
	})
	return list, cursor, err
}

var cursorForm = regexp.MustCompile(`^([0-9a-f]{16})-(0|[1-9][0-9]{0,18})$`)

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
	// Whoever had this lease has not given it back, so giteond died during a look. Maybe it was because of the look, and
	// the next one must wait like after any other failure.
	if _, err = s.db.Exec(ctx, "UPDATE followed SET leased_until = NULL, failures = failures + 1, problem = 'interrupted', due_at = "+later("failures")+
		" WHERE leased_until < now()"); err != nil {
		return false, err
	}
	err = s.db.QueryRow(ctx, `UPDATE followed SET leased_until = now() + $1 WHERE repository_id = (
		SELECT repository_id FROM followed WHERE due_at <= now() AND leased_until IS NULL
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
	pulls pulls
}

// pulls is what a look has found out about pull requests. If it couldn't read all that it wanted, the rest still counts.
type pulls struct {
	read    map[int64]forge.PullRequest // those that may have changed
	gone    []int64                     // deleted
	all     bool                        // every one was looked at
	skipped int                         // then: how many the forge says too much about, so that Giteon can't read them
	unknown int                         // and how many of those Giteon doesn't know at all
	err     error                       // the forge's answer couldn't be used
	allErr  bool                        // that was while reading all of them
	waits   bool                        // it should read all of them, but that has failed before, and it is too early to try again
}

func (s *Service) look(ctx context.Context, repository int64) (now state, err error) {
	r, err := s.forge.Repository(ctx, s.reader.Token, repository)
	if err != nil {
		return now, err
	}
	// The pull requests first. A merge moves the branch too, so whoever reads that a pull request was merged also finds
	// the new commit among the changes, or before them.
	if r.Empty || !r.PullRequests { // then Forgejo says that there is nothing, not even a list
		now.pulls.all = true
	} else if now.pulls, err = s.lookAtPulls(ctx, r); err != nil {
		return now, err
	}
	// Whatever is wrong with the pull requests must not hide the branches.
	now.refs, err = s.forge.Refs(ctx, s.reader.Token, r)
	return now, err
}

// lookAtPulls returns an error only if the database has one.
func (s *Service) lookAtPulls(ctx context.Context, r forge.Repository) (now pulls, err error) {
	var newest, readAt *time.Time
	var tooEarly bool
	var skipped, unknown int
	err = s.db.QueryRow(ctx, `SELECT (SELECT max(updated_at) FROM pull_requests WHERE repository_id = $1), pulls_read_at,
		coalesce(pulls_wait > now(), false), pulls_skipped, pulls_unknown FROM followed WHERE repository_id = $1`, r.ID).
		Scan(&newest, &readAt, &tooEarly, &skipped, &unknown)
	if err != nil {
		return now, err
	}
	old, err := knownPulls(ctx, s.db, r.ID)
	if err != nil {
		return now, err
	}
	ctx, cancel := context.WithTimeout(ctx, PullPatience)
	defer cancel()
	now.read = map[int64]forge.PullRequest{}
	if readAt != nil {
		since := time.Time{}
		if newest != nil {
			since = newest.Add(-overlap)
		}
		list, more, total, err := s.forge.PullRequests(ctx, s.reader.Token, r, since)
		if err != nil {
			now.err = err
			return now, nil
		}
		for _, p := range list {
			now.read[p.Number] = p
		}
		again := readAll
		if skipped > 0 {
			again = readMissing
		}
		// Otherwise some were deleted, or are missing here, or there is one more that is too long.
		if now.known(old)+unknown == total && more <= skipped && time.Since(*readAt) < again {
			return now, nil
		}
	}
	if tooEarly {
		now.waits = true
		return now, nil
	}
	if now.err = s.readAllPulls(ctx, r, old, &now); now.err != nil {
		now.allErr = true
	}
	return now, nil
}

// known counts the pull requests that Giteon knows after this look.
func (p *pulls) known(old map[int64]string) int {
	n := len(old) - len(p.gone)
	for number := range p.read {
		if old[number] == "" {
			n++
		}
	}
	return n
}

func (s *Service) readAllPulls(ctx context.Context, r forge.Repository, old map[int64]string, now *pulls) error {
	list, skipped, total, err := s.forge.PullRequests(ctx, s.reader.Token, r, time.Time{})
	if err != nil {
		return err
	}
	missing := map[int64]bool{}
	for number := range old {
		missing[number] = true
	}
	for number := range now.read {
		missing[number] = true
	}
	for _, p := range list {
		delete(missing, p.Number)
		now.read[p.Number] = p // the last answer counts
	}
	// These were deleted, or have changed while we read.
	for number := range missing {
		p, err := s.forge.PullRequest(ctx, s.reader.Token, r, number)
		if errors.Is(err, forge.ErrNotFound) {
			delete(now.read, number)
			if old[number] != "" {
				now.gone = append(now.gone, number)
			}
		} else if errors.Is(err, forge.ErrTooLarge) {
			continue // one of those that were skipped
		} else if err != nil {
			now.gone = nil
			return err
		} else {
			now.read[number] = p
		}
	}
	// If something was opened or deleted while we read, the numbers don't fit, and the next look finds it.
	now.all, now.skipped, now.unknown = true, skipped, min(skipped, max(0, total-now.known(old)))
	return nil
}

// store writes the new state and the changes, all or nothing.
func (s *Service) store(ctx context.Context, repository, hints int64, until time.Time, now state) error {
	var failures int
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var first bool
		p := now.pulls
		// If a message has arrived in the meantime, it may be about something that this look has missed.
		err := tx.QueryRow(ctx, `UPDATE followed SET leased_until = NULL, failures = 0, problem = NULL, checked_at = now(),
			due_at = CASE WHEN hints <> $3 THEN now() ELSE least(now() + $4::interval * (0.9 + random() * 0.2),
				CASE WHEN $5 THEN `+later("pulls_failures")+` WHEN $6 THEN pulls_wait END) END,
			pulls_failures = CASE WHEN $5 THEN pulls_failures + 1 WHEN $6 THEN pulls_failures ELSE 0 END,
			pulls_wait = CASE WHEN $7 THEN `+later("pulls_failures")+` WHEN $5 OR $6 THEN pulls_wait END,
			pulls_read_at = CASE WHEN $8 THEN now() ELSE pulls_read_at END,
			pulls_skipped = CASE WHEN $8 THEN $9 ELSE pulls_skipped END,
			pulls_unknown = CASE WHEN $8 THEN $10 ELSE pulls_unknown END,
			pulls_missing = $5 OR $6 OR CASE WHEN $8 THEN $9 ELSE pulls_skipped END > 0
			FROM (SELECT checked_at IS NULL AS first FROM followed WHERE repository_id = $1 FOR UPDATE) AS before
			WHERE repository_id = $1 AND leased_until = $2 RETURNING before.first, pulls_failures`,
			repository, until, hints, interval, p.err != nil, p.waits, p.allErr, p.all, p.skipped, p.unknown).Scan(&first, &failures)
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

		old, err := knownPulls(ctx, tx, repository)
		if err != nil {
			return err
		}
		byTime := func(a, b forge.PullRequest) int {
			return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.Number, b.Number))
		}
		for _, p := range slices.SortedFunc(maps.Values(now.pulls.read), byTime) {
			state, name := p.State, strconv.FormatInt(p.Number, 10)
			if p.Merged {
				state = "merged"
			}
			if before, seen := old[p.Number]; !seen {
				change("pull_request", name, nil, &state)
			} else if before != state {
				change("pull_request", name, &before, &state)
			}
			batch.Queue(`INSERT INTO pull_requests (repository_id, number, state, updated_at) VALUES ($1, $2, $3, $4)
				ON CONFLICT (repository_id, number) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`, repository, p.Number, state, p.UpdatedAt)
		}
		slices.Sort(now.pulls.gone)
		for _, number := range now.pulls.gone {
			before := old[number]
			change("pull_request", strconv.FormatInt(number, 10), &before, nil)
			batch.Queue("DELETE FROM pull_requests WHERE repository_id = $1 AND number = $2", repository, number)
		}

		refs, err := known[string](ctx, tx, "SELECT name, object_id FROM refs WHERE repository_id = $1", repository)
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
	if err == nil && now.pulls.err != nil && worthALine(failures) {
		s.log.Warn("could not read the pull requests of a repository", "repository", repository, "failures", failures, "error", now.pulls.err)
	}
	return err
}

func worthALine(failures int) bool { return failures == 1 || failures == stuckAfter }

// failed gives the repository back, and has somebody try again later.
func (s *Service) failed(ctx context.Context, repository, hints int64, until time.Time, cause error) error {
	problem := "unavailable"
	switch {
	case errors.Is(cause, forge.ErrNotFound), errors.Is(cause, forge.ErrForbidden):
		problem = "not_shared"
	case errors.Is(cause, forge.ErrTooLarge):
		problem = "too_large"
	}
	var failures int
	err := s.db.QueryRow(ctx, `UPDATE followed SET leased_until = NULL, failures = failures + 1, problem = $4,
		due_at = CASE WHEN hints = $3 THEN `+later("failures")+` ELSE now() END
		WHERE repository_id = $1 AND leased_until = $2 RETURNING failures`,
		repository, until, hints, problem).Scan(&failures)
	if errors.Is(err, pgx.ErrNoRows) { // overtaken, or not followed any more
		return nil
	} else if err != nil {
		return err
	}
	if worthALine(failures) {
		s.log.Warn("could not look at a repository", "repository", repository, "failures", failures, "error", cause)
	}
	return nil
}

// Sweep deletes old changes, and repositories that nobody has shared for a long time. If the time for the next look has
// passed, it isn't certain that they still aren't: giteond, or the forge, was away.
func (s *Service) Sweep(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM changes WHERE seen_at < now() - $1::interval", keepChanges); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM followed WHERE problem = 'not_shared' AND due_at > now() AND leased_until IS NULL
		AND coalesce(checked_at, followed_at) < now() - $1::interval`, keepLost)
	return err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func known[K comparable](ctx context.Context, db querier, query string, repository int64) (map[K]string, error) {
	rows, err := db.Query(ctx, query, repository)
	if err != nil {
		return nil, err
	}
	found := map[K]string{}
	var key K
	var value string
	_, err = pgx.ForEachRow(rows, []any{&key, &value}, func() error { found[key] = value; return nil })
	return found, err
}

// knownPulls returns the states of the pull requests by their numbers.
func knownPulls(ctx context.Context, db querier, repository int64) (map[int64]string, error) {
	return known[int64](ctx, db, "SELECT number, state FROM pull_requests WHERE repository_id = $1", repository)
}

func number(repository int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(repository)) }
