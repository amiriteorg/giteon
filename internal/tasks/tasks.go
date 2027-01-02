// Package tasks lets people give issues to agents, and agents propose what they made of them. The issue and the pull
// requests are in the forge, which decides who may see and merge them. Giteon remembers who works on what, at which commit
// that begins, and which commit each agent has proposed.
package tasks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/compare"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/record"
	"github.com/amiriteorg/giteon/internal/seal"
)

var (
	// ErrNoTask means that there is no such task, or that it isn't for this agent.
	ErrNoTask = errors.New("no such task")
	// ErrEnded means that somebody has ended the task, that its time is over, or that the issue is closed.
	ErrEnded = errors.New("the task has ended")
	// ErrChanged means that the issue has another text than the person had read.
	ErrChanged = errors.New("the issue has changed since somebody gave it to agents")
	// ErrTooLong means that Giteon may not have the whole text.
	ErrTooLong = errors.New("the issue is too long")
	// ErrAgents means that the person chose no agents, too many, or some that may not work there.
	ErrAgents = errors.New("no agents, too many, or some that may not work there")
	// ErrNoPulls means that a repository can't have pull requests, because it is empty or an administrator doesn't want them.
	ErrNoPulls = errors.New("the repository has no pull requests")

	// ErrTitle means that a title has several lines, is too long, or has something in it that the forge acts on.
	ErrTitle = errors.New("the title is not usable")
	// ErrSummary means that what an agent says about its work is too long.
	ErrSummary = errors.New("the summary is too long")
	// ErrBranch means that the branch isn't one of the agent's.
	ErrBranch = errors.New("the branch is not one of the agent's")
	// ErrMoved means that the branch has another last commit than the one that was named.
	ErrMoved = errors.New("the branch is at another commit")
	// ErrBase means that the work doesn't contain the commit at which the task begins.
	ErrBase = errors.New("the work does not begin at the task's commit")
	// ErrNothingNew means that everything up to the commit is merged already.
	ErrNothingNew = errors.New("the commit has nothing new")
	// ErrOtherTask means that the agent has another task on this branch.
	ErrOtherTask = errors.New("the branch belongs to another task")
	// ErrDecided means that somebody has merged or closed the agent's proposal.
	ErrDecided = errors.New("somebody has decided about the proposal")

	// ErrBusy means that another call proposes something for the same agent and task, or that nobody knows how one ended.
	ErrBusy = errors.New("another call is proposing for this task")

	// ErrStale means that the person hasn't seen what they would merge.
	ErrStale = errors.New("something has changed since the person looked")
	// ErrNoAnswer means that nobody knows whether the forge has merged it.
	ErrNoAnswer = errors.New("the forge didn't say whether it has merged something")
	// ErrApprovals means that not enough people have approved exactly this commit.
	ErrApprovals = errors.New("too few approvals of this commit")
)

// OtherBranch means that the agent has already begun to propose something from another branch, which is this one.
type OtherBranch struct{ Name string }

func (o *OtherBranch) Error() string { return "the agent's proposal comes from the branch " + o.Name }

// Why a person can't merge a proposal here, although it is there.
var (
	// ErrLate means that the forge hasn't dealt with the last push yet, and still shows what was there before.
	ErrLate = errors.New("the forge isn't done with the last push")
	// ErrNewer means that the agent has pushed something that it hasn't proposed.
	ErrNewer = errors.New("the branch has a commit that isn't proposed")
	// ErrLong means that the lines, the commits or the text aren't all there.
	ErrLong = errors.New("the change is too long")
	// ErrUnseen means that Git doesn't show what changes in some file.
	ErrUnseen = errors.New("the change has more than lines")
	// ErrTangled means that merging it can do something else than what its lines say.
	ErrTangled = errors.New("the history of the change is not simple")
	// ErrReworded means that the text of an agent's proposal isn't as Giteon writes it. Most likely, somebody has changed it.
	ErrReworded = errors.New("the text of the proposal isn't the one that Giteon has written")
	// ErrSaid means that people say something about it that the page doesn't show.
	ErrSaid = errors.New("people say something that isn't here")
	// ErrUnclear means that an agent may have proposed it, and that the forge hasn't said so.
	ErrUnclear = errors.New("nobody knows whether an agent proposes this")
)

const (
	// MostAgents can work on one task.
	MostAgents = 5
	// Life is how long a task stays open.
	Life = 30 * 24 * time.Hour

	// The forge's answers have at most 32 KiB of a text, as it is written in JSON. So this is certainly complete.
	mostText    = 28 << 10
	mostTitle   = 120
	mostSummary = 8000
	mostTasks   = 100 // in a list
	atOnce      = 8   // requests to the forge for one list
	longestList = 20 * time.Second

	// So long can a call take that proposes something, once it has begun. The next one can begin after longestHold, even if
	// Giteon ended meanwhile.
	longestCall, longestHold = 40 * time.Second, time.Minute
)

// Service knows the tasks.
type Service struct {
	db     *pgxpool.Pool
	forge  *forge.Client
	agents *agents.Service
	url    *url.URL
	key    []byte
	log    *slog.Logger
}

// New returns a service. People reach Giteon at self. With another key, somebody has to give all tasks again.
func New(db *pgxpool.Pool, client *forge.Client, working *agents.Service, self *url.URL, key []byte, log *slog.Logger) (*Service, error) {
	derived, err := seal.Key(key, "giteon tasks")
	return &Service{db, client, working, self, derived, log}, err
}

// Task is an issue that somebody gave to agents.
type Task struct {
	ID         int64
	Repository int64 // Forgejo's number
	Issue      int64 // its number there
	Target     string
	Base       string // the commit at which the work begins
	By         int64  // Forgejo's number of the person
	GivenAt    time.Time
	Until      time.Time
	Members    []Member
	Unclear    []Call

	hash []byte
}

// Open says that agents may still propose something, as far as Giteon knows. The issue can be closed.
func (t Task) Open() bool { return time.Now().Before(t.Until) }

// Same says whether this is the text that the person had read who gave the task.
func (s *Service) Same(t Task, i forge.Issue) bool { return hmac.Equal(t.hash, s.hash(i)) }

// Member is an agent that works on a task.
type Member struct {
	Agent    agents.Agent
	ReadAt   *time.Time // when it first got the text
	Proposal *Proposal
}

// Proposal is one commit that an agent wants to have merged.
type Proposal struct {
	Branch, Commit string
	Pull           int64
	At             time.Time
}

// Call is an agent's attempt to propose a branch. There may be a pull request that Giteon doesn't know: the call is at work, or
// nobody knows how it ended, because the forge didn't answer or Giteon ended. Somebody may have taken the agent off the task since then.
type Call struct {
	Agent  agents.Agent
	Branch string
	AtWork bool // or another call for the same agent is
	until  time.Time
	newest int64
}

// hash is what the database keeps of an issue's text. Nobody can find out from it what the text may be.
func (s *Service) hash(i forge.Issue) []byte {
	mac := hmac.New(sha256.New, s.key)
	_ = json.NewEncoder(mac).Encode([]string{i.Title, i.Text})
	return mac.Sum(nil)
}

// named is a value that only Giteon can make, and only from just this.
func (s *Service) named(what any) string {
	mac := hmac.New(sha256.New, s.key)
	_ = json.NewEncoder(mac).Encode(what)
	return hex.EncodeToString(mac.Sum(nil))
}

// Seen names the text of an issue, so that a person can give away only what they have read.
func (s *Service) Seen(i forge.Issue) string { return hex.EncodeToString(s.hash(i)) }

// fits says whether the forge's answers have all of a text.
func fits(text string) bool {
	written, err := json.Marshal(text)
	return err == nil && len(written) <= mostText
}

// Usable says whether a repository can have tasks at all.
func Usable(r forge.Repository) bool {
	return r.Issues && r.PullRequests && !r.Empty && !r.Archived && r.Permissions.Pull
}

// Give lets agents work on an issue. The person has to have write access, and to have read the text that seen names. If
// they had given it before, that is changed. What was decided about then doesn't count any more.
func (s *Service) Give(ctx context.Context, access string, person int64, r forge.Repository, issue int64, seen string, chosen []int64) error {
	if !r.Permissions.Push {
		return forge.ErrForbidden
	} else if !Usable(r) {
		return ErrNoPulls
	}
	i, err := s.forge.Issue(ctx, access, r, issue)
	switch {
	case err != nil:
		return err
	case i.State != "open":
		return ErrEnded
	case !fits(i.Text):
		return ErrTooLong
	case s.Seen(i) != seen:
		return ErrChanged
	}
	here, err := s.agents.In(ctx, r.ID)
	if err != nil {
		return err
	}
	slices.Sort(chosen)
	chosen = slices.Compact(chosen)
	if len(chosen) == 0 || slices.ContainsFunc(chosen, func(id int64) bool {
		return !slices.ContainsFunc(here, func(a agents.Access) bool { return a.Agent.ID == id })
	}) {
		return ErrAgents
	}
	decided := []int64{} // the numbers of pull requests
	before, err := s.Of(ctx, r.ID, issue)
	if err == nil && len(before.Unclear) > 0 {
		for _, c := range before.Unclear {
			if c.AtWork {
				continue // it asks the forge itself
			} else if pull, sure, err := s.find(ctx, access, r, before, c); err != nil {
				continue // the forge can't say, or not to this person
			} else if err := s.settle(ctx, before, c, pull, sure); err != nil {
				return err
			}
		}
		before, err = s.Of(ctx, r.ID, issue)
	}
	if err != nil && !errors.Is(err, ErrNoTask) {
		return err
	}
	for _, m := range before.Members {
		if m.Proposal == nil {
			continue
		} else if over, err := s.forge.IsDecided(ctx, access, r, m.Proposal.Pull); errors.Is(err, forge.ErrNotFound) {
			continue // this person may not see pull requests. So it stays until somebody gives the issue who may
		} else if err != nil {
			return err
		} else if over {
			decided = append(decided, m.Proposal.Pull)
		}
	}
	tip, err := s.forge.Tip(ctx, access, r, r.DefaultBranch)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Others that work on it already need the same beginning, so that people can compare what they make.
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO tasks AS t (repository_id, issue, text_hash, target, base, given_by, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, now() + $7) ON CONFLICT (repository_id, issue) DO UPDATE SET
			text_hash = excluded.text_hash, given_by = excluded.given_by, given_at = now(), expires_at = excluded.expires_at
			RETURNING id`, r.ID, issue, s.hash(i), r.DefaultBranch, tip.Commit.ID, person, Life).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE task_agents SET branch = CASE WHEN commit IS NULL THEN branch END, commit = NULL, pull = NULL, proposed_at = NULL, read_at = NULL
			WHERE task_id = $1 AND (pull = ANY($2) OR commit IS NULL)`, id, decided); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET target = $2, base = $3 WHERE id = $1
			AND NOT EXISTS (SELECT FROM task_agents WHERE task_id = $1 AND (commit IS NOT NULL OR offered IS NOT NULL))`, id, r.DefaultBranch, tip.Commit.ID); err != nil {
			return err
		}
		// A call that hasn't asked the forge yet won't do it any more. If one has, that can't be stopped. What it proposes counts as if
		// it had been quicker.
		if _, err := tx.Exec(ctx, "DELETE FROM task_agents WHERE task_id = $1 AND agent_id <> ALL($2) AND commit IS NULL AND offered IS NULL", id, chosen); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE task_agents SET off = true WHERE task_id = $1 AND agent_id <> ALL($2) AND commit IS NULL", id, chosen); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO task_agents (task_id, repository_id, agent_id) SELECT $1, $2, unnest($3::bigint[])
			ON CONFLICT (task_id, agent_id) DO UPDATE SET off = false`, id, r.ID, chosen); err != nil {
			return err
		}
		var all int // with those that stay because they have proposed something
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM task_agents WHERE task_id = $1 AND NOT off", id).Scan(&all); err != nil {
			return err
		} else if all > MostAgents {
			return ErrAgents
		}
		what := record.Entry{What: record.Given, Person: person, Issue: issue}
		for _, a := range here {
			if slices.Contains(chosen, a.Agent.ID) {
				what.Agents = append(what.Agents, a.Agent.Name)
			}
		}
		if err := tx.QueryRow(ctx, "SELECT target, base, expires_at FROM tasks WHERE id = $1", id).Scan(&what.Into, &what.Commit, &what.Until); err != nil {
			return err
		}
		return record.Add(ctx, tx, r.ID, what)
	})
}

// find asks the forge whether there is a pull request from a call, whether it is still open or not.
func (s *Service) find(ctx context.Context, access string, r forge.Repository, t Task, c Call) (pull int64, sure bool, err error) {
	its, err := s.sign(ctx, c.Agent, c.Branch, t, c.newest)
	if err != nil {
		return 0, false, err
	}
	return s.forge.FindPull(ctx, access, r, c.newest, its)
}

// sign is how Giteon recognizes an agent's pull request if nobody has told it the number. Everybody who may write to the repository can
// change its text, and that of others. But an agent has one branch for a task, and no other agent or task has the same. So it is none of
// those that Giteon knows as proposals already.
func (s *Service) sign(ctx context.Context, a agents.Agent, branch string, t Task, newest int64) (forge.Sign, error) {
	its := forge.Sign{Author: a.Owner, Branch: branch, Begins: firstSentence(a, branch, t.Issue)}
	err := s.db.QueryRow(ctx, "SELECT array_agg(pull) FROM task_agents WHERE repository_id = $1 AND pull > $2", t.Repository, newest).Scan(&its.Others)
	return its, err
}

// settle writes down what the forge has said about a call, unless another has begun since then.
func (s *Service) settle(ctx context.Context, t Task, c Call, pull int64, sure bool) error {
	if pull == 0 && !sure {
		return nil
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		what := record.Entry{What: record.Proposed, Agent: c.Agent.Name, Issue: t.Issue, Pull: pull, Branch: c.Branch}
		set, values := "commit = offered, pull = $4, proposed_at = now(), off = false, ", []any{t.ID, c.Agent.ID, c.until, pull}
		if pull == 0 {
			what.What, set, values = record.Unproposed, "", values[:3]
		}
		err := tx.QueryRow(ctx, "UPDATE task_agents SET "+set+`offered = NULL, newest = NULL, began = '{}'
			WHERE task_id = $1 AND agent_id = $2 AND busy_until = $3 AND offered IS NOT NULL RETURNING old.offered, old.began`, values...).Scan(&what.Commit, &what.Ends)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		return record.Add(ctx, tx, t.Repository, what)
	})
}

// mostPast is how much of a task's past its page shows.
const mostPast = 50

// Past returns what people and agents have done about a task, the oldest first, and with it the pushes that belong to it. More says that
// there is something older.
func (s *Service) Past(ctx context.Context, t Task) (list []record.Entry, more bool, err error) {
	return record.Of(ctx, s.db, t.Repository, t.Issue, mostPast)
}

// change does something in the forge, with an entry before and another after it. If the forge doesn't answer, there is none after it. What
// an agent does counts for its day, unless agent is 0.
func (s *Service) change(ctx context.Context, repository, agent int64, before, done, refused string, e record.Entry, do func() error) error {
	var began int64
	e.What = before
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		if agent > 0 {
			if _, err := agents.Count(ctx, tx, agent, repository, 1); err != nil {
				return err
			}
		}
		began, err = record.Begin(ctx, tx, repository, e)
		return err
	}); err != nil {
		return err
	}
	err := do()
	if errors.Is(err, forge.ErrUnavailable) {
		return err
	}
	e.What, e.Ends = done, []int64{began}
	if err != nil {
		e.What = refused
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// If this fails, it is as if nobody knew. The forge has decided, and that is what whoever asks has to hear.
	if lost := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return record.Add(ctx, tx, repository, e) }); lost != nil {
		s.log.ErrorContext(ctx, "the record doesn't say how something ended", "repository", repository, "entry", began, "error", lost)
	}
	return err
}

// End lets agents propose nothing more. What they have proposed stays open.
func (s *Service) End(ctx context.Context, person int64, r forge.Repository, issue int64) error {
	if !r.Permissions.Push {
		return forge.ErrForbidden
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE tasks SET expires_at = now() WHERE repository_id = $1 AND issue = $2 AND expires_at > now()", r.ID, issue)
		if err != nil {
			return err
		} else if tag.RowsAffected() == 0 {
			return ErrNoTask
		}
		return record.Add(ctx, tx, r.ID, record.Entry{What: record.Ended, Person: person, Issue: issue})
	})
}

func (s *Service) list(ctx context.Context, where string, values ...any) ([]Task, error) {
	rows, err := s.db.Query(ctx, "SELECT id, repository_id, issue, target, base, given_by, given_at, expires_at, text_hash FROM tasks t WHERE "+where+
		" ORDER BY given_at DESC, id DESC LIMIT "+strconv.Itoa(mostTasks), values...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (t Task, err error) {
		return t, row.Scan(&t.ID, &t.Repository, &t.Issue, &t.Target, &t.Base, &t.By, &t.GivenAt, &t.Until, &t.hash)
	})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	ids := make([]int64, len(list))
	for i, t := range list {
		ids[i] = t.ID
	}
	rows, err = s.db.Query(ctx, `SELECT m.task_id, m.read_at, m.branch, m.commit, m.pull, m.proposed_at, m.off, m.newest, m.busy_until,
		coalesce(m.busy_until > now(), false), a.id, a.name, a.owner_id, a.created_at, a.used_at
		FROM task_agents m JOIN agents a ON a.id = m.agent_id WHERE m.task_id = ANY($1) ORDER BY m.proposed_at, a.name`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			task           int64
			m              Member
			branch, commit *string
			pull, newest   *int64
			at, until      *time.Time
			off, busy      bool
		)
		if err := rows.Scan(&task, &m.ReadAt, &branch, &commit, &pull, &at, &off, &newest, &until, &busy, &m.Agent.ID, &m.Agent.Name, &m.Agent.Owner, &m.Agent.CreatedAt, &m.Agent.UsedAt); err != nil {
			return nil, err
		}
		if commit != nil {
			m.Proposal = &Proposal{*branch, *commit, *pull, *at}
		}
		t := &list[slices.Index(ids, task)]
		if newest != nil {
			t.Unclear = append(t.Unclear, Call{m.Agent, *branch, busy, *until, *newest})
		}
		if !off {
			t.Members = append(t.Members, m)
		}
	}
	return list, rows.Err()
}

// Of returns the task that an issue is or was.
func (s *Service) Of(ctx context.Context, repository, issue int64) (Task, error) {
	return one(s.list(ctx, "repository_id = $1 AND issue = $2", repository, issue))
}

// ProposalOf returns the issue for which an agent has proposed a pull request, and that agent. If nobody has, there is no proposal in it.
func (s *Service) ProposalOf(ctx context.Context, repository, pull int64) (issue int64, by Member, err error) {
	list, err := s.list(ctx, "repository_id = $1 AND EXISTS (SELECT FROM task_agents WHERE task_id = t.id AND pull = $2)", repository, pull)
	for _, t := range list {
		for _, m := range t.Members {
			if m.Proposal != nil && m.Proposal.Pull == pull {
				return t.Issue, m, nil
			}
		}
	}
	return 0, Member{}, err
}

func one(list []Task, err error) (Task, error) {
	if err != nil {
		return Task{}, err
	} else if len(list) == 0 {
		return Task{}, ErrNoTask
	}
	return list[0], nil
}

// In returns the open tasks of a repository, the last first.
func (s *Service) In(ctx context.Context, repository int64) ([]Task, error) {
	return s.list(ctx, "repository_id = $1 AND expires_at > now()", repository)
}

// About returns what agents do or did for some issues, and for which issues they have proposed some pull requests.
func (s *Service) About(ctx context.Context, repository int64, numbers []int64) ([]Task, error) {
	return s.list(ctx, "repository_id = $1 AND (issue = ANY($2) OR EXISTS (SELECT FROM task_agents WHERE task_id = t.id AND pull = ANY($2)))", repository, numbers)
}

// For returns the agent that has a key, and its tasks in the repositories where it may work at this moment. Skipped are repositories
// with tasks about which the forge says too much, and those after the first hundred, about which Giteon doesn't ask.
func (s *Service) For(ctx context.Context, key string) (a agents.Agent, list []Task, skipped int, err error) {
	a, places, err := s.agents.Who(ctx, key)
	if err != nil {
		return a, nil, 0, err
	}
	var here []int64
	for _, x := range places {
		here = append(here, x.Repository)
	}
	const its = "expires_at > now() AND repository_id = ANY($1) AND EXISTS (SELECT FROM task_agents WHERE task_id = t.id AND agent_id = $2 AND NOT off) " +
		"AND EXISTS (SELECT FROM agent_access WHERE agent_id = $2 AND repository_id = t.repository_id AND expires_at > now())" // it can end while the forge is asked
	rows, err := s.db.Query(ctx, "SELECT repository_id FROM tasks t WHERE "+its+" GROUP BY repository_id ORDER BY max(given_at) DESC", here, a.ID)
	if err != nil {
		return a, nil, 0, err
	} else if here, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		return a, nil, 0, err
	}
	others := max(0, len(here)-mostTasks)
	if here, skipped, err = s.usable(ctx, a, here[:len(here)-others]); err != nil {
		return a, nil, 0, err
	}
	list, err = s.list(ctx, its, here, a.ID)
	return a, list, skipped + others, err
}

// usable asks the forge in which of these repositories an agent's owner may write. Skipped are those about which it says too much.
func (s *Service) usable(ctx context.Context, a agents.Agent, repositories []int64) (list []int64, skipped int, err error) {
	ctx, stop := context.WithTimeout(ctx, longestList)
	defer stop()
	var (
		all   sync.WaitGroup
		mu    sync.Mutex
		turns = make(chan struct{}, atOnce)
	)
	for _, id := range repositories {
		turns <- struct{}{}
		all.Go(func() {
			defer func() { <-turns }()
			_, wrong := s.agents.Open(ctx, a, id)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil || errors.Is(wrong, agents.ErrOwner):
			case errors.Is(wrong, forge.ErrTooLarge):
				skipped++
			case wrong == nil:
				list = append(list, id)
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				err = fmt.Errorf("%w: it takes too long for all repositories of an agent", forge.ErrUnavailable)
			default:
				err = wrong
				stop() // nobody needs the other answers
			}
		})
	}
	all.Wait()
	return list, skipped, err
}

// open returns a task for the agent that has a key or a lease, and the issue as the agent's owner sees it now.
func (s *Service) open(ctx context.Context, token string, id int64) (l agents.Lease, t Task, i forge.Issue, err error) {
	t, err = one(s.list(ctx, "id = $1", id))
	if err != nil && !errors.Is(err, ErrNoTask) {
		return l, t, i, err
	}
	// Without a task, this still says whether the key or the lease is any good.
	if l, err = s.agents.Enter(ctx, token, t.Repository); errors.Is(err, agents.ErrNotAllowed) {
		err = ErrNoTask
	}
	if err != nil {
		return l, t, i, err
	}
	if !slices.ContainsFunc(t.Members, func(m Member) bool { return m.Agent.ID == l.Agent.ID }) {
		return l, t, i, ErrNoTask
	} else if !t.Open() {
		return l, t, i, ErrEnded
	}
	err = s.agents.As(ctx, l.Agent, func(ctx context.Context, access string) (err error) {
		i, err = s.forge.Issue(ctx, access, l.Repository, t.Issue)
		return err
	})
	switch {
	case errors.Is(err, forge.ErrNotFound): // deleted, or the owner may not see issues any more
		err = ErrNoTask
	case err == nil && i.State != "open":
		err = ErrEnded
	case err == nil && !s.Same(t, i):
		err = ErrChanged
	}
	return l, t, i, err
}

// Read returns a task to an agent, with the text of its issue.
func (s *Service) Read(ctx context.Context, token string, id int64) (Task, forge.Issue, error) {
	l, t, i, err := s.open(ctx, token, id)
	if err == nil { // also if it has read it before, because somebody can have given it again meanwhile
		err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, "UPDATE task_agents SET read_at = now() WHERE task_id = $1 AND agent_id = $2 AND read_at IS NULL", id, l.Agent.ID)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			return record.Add(ctx, tx, t.Repository, record.Entry{What: record.Read, Agent: l.Agent.Name, Issue: t.Issue})
		})
	}
	t.Members = slices.DeleteFunc(t.Members, func(m Member) bool { return m.Agent.ID != l.Agent.ID }) // the others are none of its business
	return t, i, err
}

// Offer is what an agent wants to have merged.
type Offer struct{ Branch, Commit, Title, Summary string }

// The forge puts the name of the branch into the message of the merge, and acts on what is in there. So it must not have
// anything that names an issue or a person.
var branchName = regexp.MustCompile(`^[0-9A-Za-z._/-]{1,250}$`)

// The forge looks into a title for issues, people and addresses. It would comment on an issue as the agent's owner, or
// close it when somebody merges the pull request. In a text, it leaves out what is in a block of code.
var acts = regexp.MustCompile(`[#!][0-9]|@[0-9A-Za-z_.-]|://`)

func (o Offer) check(a agents.Agent) error {
	title := []rune(o.Title)
	switch {
	case len(title) == 0 || len(title) > mostTitle || strings.TrimSpace(o.Title) != o.Title || acts.MatchString(o.Title) ||
		!utf8.ValidString(o.Title) || slices.ContainsFunc(title, func(r rune) bool { return !unicode.IsPrint(r) }):
		return ErrTitle
	case utf8.RuneCountInString(o.Summary) > mostSummary || strings.ContainsRune(o.Summary, 0): // the forge can't store that one
		return ErrSummary
	case !strings.HasPrefix(o.Branch, a.Branches()) || !branchName.MatchString(o.Branch):
		return ErrBranch
	}
	return nil
}

// turn is the time in which one call proposes something.
type turn struct {
	task, agent int64
	until       time.Time
	unclear     bool // there may be a pull request that Giteon doesn't know, from this call or from one before
	goesOn      bool // the forge may still be at work

	repository int64
	what       record.Entry // what the record says about this call, if it proposes something new
	began      int64        // the entry that says so
	open       bool         // it is there, and not yet how that ended
	shared     bool         // others can find it with the agent's call, and say how that ended
	unknown    bool         // nobody knows how it ended, so there is nothing to say about that
}

// hold lets only one call at a time propose something for an agent and a task. The forge would open a pull request for each
// otherwise. This doesn't keep a connection to the database, because then many agents could take all of them.
func (s *Service) hold(ctx context.Context, task, agent int64) (*turn, error) {
	t := turn{task: task, agent: agent}
	err := s.db.QueryRow(ctx, `UPDATE task_agents SET busy_until = now() + $3 WHERE task_id = $1 AND agent_id = $2
		AND (busy_until IS NULL OR busy_until <= now()) RETURNING busy_until, offered IS NOT NULL`,
		task, agent, longestHold).Scan(&t.until, &t.unclear)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrBusy
	}
	return &t, err
}

// release lets the next call begin. If this fails, that one has to wait until the time is over.
func (s *Service) release(ctx context.Context, t *turn) {
	if t.goesOn {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		failed := t.open && !t.unknown
		tag, err := tx.Exec(ctx, `UPDATE task_agents SET busy_until = CASE WHEN $4 THEN now() END, offered = CASE WHEN $4 THEN offered END, newest = CASE WHEN $4 THEN newest END,
			began = CASE WHEN $4 AND $5 THEN array_remove(began, $6) WHEN $4 THEN began ELSE '{}' END
			WHERE task_id = $1 AND agent_id = $2 AND busy_until = $3`, t.task, t.agent, t.until, t.unclear, failed, t.began)
		if err != nil || tag.RowsAffected() == 0 && t.shared || !failed { // otherwise nobody else says it, also if the agent was taken off
			return err
		}
		what := t.what
		what.What, what.Ends = record.Unproposed, []int64{t.began}
		return record.Add(ctx, tx, t.repository, what)
	})
	// If somebody has taken the agent off meanwhile, it can use the branch for another task now.
	_, _ = s.db.Exec(ctx, "DELETE FROM task_agents WHERE task_id = $1 AND agent_id = $2 AND off AND offered IS NULL", t.task, t.agent)
}

// claim makes a branch the one that an agent proposes for a task, before the forge hears of it. It can't have another for the same
// one, or this one for two. The work has been compared with a commit at which the task began, and that has to be true still. Newest is
// from before this call asks the forge for a pull request.
func (s *Service) claim(ctx context.Context, t *turn, branch, commit, base string, newest int64) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Whoever gives or ends the task in this moment waits for this, or this waits for them and sees what they did.
		var begins, has string
		var open bool
		if err := tx.QueryRow(ctx, "SELECT base, expires_at > clock_timestamp() FROM tasks WHERE id = $1 FOR SHARE", t.task).Scan(&begins, &open); err != nil {
			return err
		} else if !open {
			return ErrEnded
		}
		err := tx.QueryRow(ctx, `UPDATE task_agents SET branch = coalesce(branch, $4),
			offered = CASE WHEN commit IS NULL THEN $5 END, newest = CASE WHEN commit IS NULL THEN least(newest, $6) END
			WHERE task_id = $1 AND agent_id = $2 AND busy_until = $3 AND NOT off RETURNING branch`, t.task, t.agent, t.until, branch, commit, newest).Scan(&has)
		if err == nil && has != branch {
			err = &OtherBranch{has}
		} else if err == nil && begins != base {
			err = ErrBase
		}
		if err != nil || t.what.What == "" {
			return err
		}
		if _, err := agents.Count(ctx, tx, t.agent, t.repository, 1); err != nil {
			return err
		}
		if t.began, err = record.Begin(ctx, tx, t.repository, t.what); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "UPDATE task_agents SET began = began || $3::bigint WHERE task_id = $1 AND agent_id = $2 AND commit IS NULL", t.task, t.agent, t.began)
		t.shared = tag.RowsAffected() > 0
		return err
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" { // unique
		err = ErrOtherTask
	} else if errors.Is(err, pgx.ErrNoRows) { // somebody has given the task to others in this moment
		err = ErrNoTask
	}
	t.open = err == nil && t.what.What != ""
	return err
}

// Propose opens a pull request for an agent's work, as the agent's owner, or changes the one that is there. New says that
// there was none. Doing it again changes nothing.
func (s *Service) Propose(ctx context.Context, token string, id int64, o Offer) (p Proposal, isNew bool, err error) {
	l, t, i, err := s.open(ctx, token, id)
	if err != nil {
		return p, false, err
	} else if err := o.check(l.Agent); err != nil {
		return p, false, err
	} else if !Usable(l.Repository) {
		return p, false, ErrNoPulls
	} else if !fits(s.text(l, t, i, o)) {
		return p, false, ErrSummary
	}
	turn, err := s.hold(ctx, id, l.Agent.ID)
	if err != nil {
		return p, false, err
	}
	// It goes on if the agent hangs up. Otherwise nobody would know what the forge has done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), longestCall)
	defer cancel()
	defer s.release(ctx, turn)
	var before *Proposal
	read := func() error { // another call may have proposed something meanwhile
		if t, err = one(s.list(ctx, "id = $1", id)); err != nil {
			return err
		}
		at := slices.IndexFunc(t.Members, func(m Member) bool { return m.Agent.ID == l.Agent.ID })
		if at < 0 {
			return ErrNoTask
		}
		before = t.Members[at].Proposal
		return nil
	}
	if err := read(); err != nil {
		return p, false, err
	}
	err = s.agents.As(ctx, l.Agent, func(ctx context.Context, access string) error {
		if at := slices.IndexFunc(t.Unclear, func(c Call) bool { return c.Agent.ID == l.Agent.ID }); at >= 0 {
			pull, sure, err := s.find(ctx, access, l.Repository, t, t.Unclear[at])
			if err != nil {
				return err
			} else if err := s.settle(ctx, t, t.Unclear[at], pull, sure); err != nil {
				return err
			} else if err := read(); err != nil {
				return err
			}
			turn.unclear = pull == 0 && !sure
		}
		if tip, err := s.forge.Tip(ctx, access, l.Repository, o.Branch); errors.Is(err, forge.ErrNotFound) || err == nil && tip.Commit.ID != o.Commit {
			return ErrMoved
		} else if err != nil {
			return err
		}
		if n, err := s.forge.Missing(ctx, access, l.Repository, t.Base, o.Commit); errors.Is(err, forge.ErrNotFound) || n > 0 {
			return ErrBase
		} else if err != nil {
			return err
		}
		if n, err := s.forge.Missing(ctx, access, l.Repository, o.Commit, "refs/heads/"+t.Target); err != nil {
			return err
		} else if n == 0 && before == nil {
			return ErrNothingNew
		}
		var newest int64
		if before == nil {
			var err error
			if newest, err = s.forge.NewestPull(ctx, access, l.Repository); err != nil {
				return err
			}
		}
		turn.repository = l.Repository.ID
		counts := l.Agent.ID
		if before == nil || before.Commit != o.Commit {
			counts = 0 // claim counts the commit, and its title and text belong to that
			turn.what = record.Entry{What: record.Proposing, Agent: l.Agent.Name, Issue: t.Issue, Branch: o.Branch, Commit: o.Commit}
		}
		// From now on, this is the agent's branch for the task.
		if err := s.claim(ctx, turn, o.Branch, o.Commit, t.Base, newest); err != nil {
			return err
		}
		text := s.text(l, t, i, o)
		p = Proposal{Branch: o.Branch, Commit: o.Commit}
		if before != nil {
			p.Pull = before.Pull
		} else {
			was := turn.unclear
			turn.unclear, turn.unknown = true, true // until the database has its number
			var err error
			if p.Pull, err = s.forge.OpenNewPull(ctx, access, l.Repository, forge.NewPull{Head: o.Branch, Base: t.Target, Title: o.Title, Text: text}); err == nil {
				isNew = true
				return s.know(ctx, turn, &p)
			}
			turn.goesOn = errors.Is(err, forge.ErrUnavailable)
			turn.unclear, turn.unknown = was, turn.goesOn
			if !errors.Is(err, forge.ErrConflict) {
				return err
			}
			if its, err := s.sign(ctx, l.Agent, o.Branch, t, 0); err != nil {
				return err
			} else if p.Pull, err = s.forge.Between(ctx, access, l.Repository, t.Target, its); err != nil {
				turn.unknown = errors.Is(err, forge.ErrUnavailable)
				return err
			}
		}
		// It is there already: from the agent's last proposal, from a person, or from a call that didn't end.
		now, err := s.forge.PullIssue(ctx, access, l.Repository, p.Pull)
		if err != nil {
			turn.unknown = errors.Is(err, forge.ErrUnavailable) // it can be open, and then it has this commit
			return err
		} else if now.State != "open" {
			return ErrDecided
		} else if err := s.know(ctx, turn, &p); err != nil {
			return err
		} else if now.Title == o.Title && now.Text == text { // changing it would begin the wait before a merge again
			return nil
		}
		return s.change(ctx, l.Repository.ID, counts, record.Describing, record.Described, record.Undescribed,
			record.Entry{Agent: l.Agent.Name, Issue: t.Issue, Pull: p.Pull, Branch: o.Branch, Commit: o.Commit}, func() error {
				return s.forge.RewritePull(ctx, access, l.Repository, p.Pull, o.Title, text)
			})
	})
	if err != nil {
		return Proposal{}, false, err
	}
	return p, isNew, nil
}

// know writes down what an agent proposes, and when.
func (s *Service) know(ctx context.Context, t *turn, p *Proposal) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		what := t.what
		if err := tx.QueryRow(ctx, `UPDATE task_agents SET commit = $4, pull = $5, offered = NULL, newest = NULL, began = '{}', off = false,
			proposed_at = CASE WHEN commit = $4 THEN proposed_at ELSE now() END
			WHERE task_id = $1 AND agent_id = $2 AND branch = $3 RETURNING proposed_at, old.began`, t.task, t.agent, p.Branch, p.Commit, p.Pull).Scan(&p.At, &what.Ends); err != nil || !t.open {
			return err
		}
		if what.What, what.Pull = record.Proposed, p.Pull; len(what.Ends) == 0 { // it had a pull request already, so only this call has begun
			what.Ends = []int64{t.began}
		}
		return record.Add(ctx, tx, t.repository, what)
	})
	if errors.Is(err, pgx.ErrNoRows) { // somebody has decided about the last one and given the task again in this moment
		err = ErrNoTask
	} else if err == nil {
		t.unclear, t.open = false, false
	}
	return err
}

// firstSentence is that of a pull request's text.
func firstSentence(a agents.Agent, branch string, issue int64) string {
	return fmt.Sprintf("The agent `%s` proposes `%s` for #%d.", a.Name, branch, issue)
}

// text is that of the pull request. Everything that the agent has written is in a block of code, where the forge doesn't
// act on it.
func (s *Service) text(l agents.Lease, t Task, i forge.Issue, o Offer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s It began at %s.\n\n", firstSentence(l.Agent, o.Branch, i.Number), t.Base)
	fmt.Fprintf(&b, "[See it in Giteon, next to the proposals of other agents](%s)\n\n", s.url.JoinPath("repositories", strconv.FormatInt(t.Repository, 10), "tasks", strconv.FormatInt(i.Number, 10)))
	if summary := strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(o.Summary, "\r", ""), "")); summary != "" {
		longest, run := 2, 0
		for _, c := range summary {
			if run++; c != '`' {
				run = 0
			}
			longest = max(longest, run)
		}
		fence := strings.Repeat("`", longest+1)
		fmt.Fprintf(&b, "What the agent says about it. Nobody has checked that:\n\n%stext\n%s\n%s\n\n", fence, summary, fence)
	}
	b.WriteString(closing(i.Number) + "\n")
	return b.String()
}

func closing(issue int64) string { return "Closes #" + strconv.FormatInt(issue, 10) }

// parts finds in the text of a proposal what Giteon doesn't keep: where the work began, and what the agent says.
var parts = regexp.MustCompile("(?s)^[^\n]* It began at ([0-9a-f]+)\\.\n(?:.*?\n```+text\n(.*)\n```+\n)?")

// wrote says whether the text of a proposal is one that Giteon writes, so that the forge does nothing with it but close the issue. Giteon doesn't
// keep what the agent has said and where it began, so somebody can have changed these two.
func (s *Service) wrote(text string, repository, issue int64, m Member) bool {
	found := parts.FindStringSubmatch(text)
	return found != nil && text == s.text(agents.Lease{Agent: m.Agent}, Task{Repository: repository, Base: found[1]}, forge.Issue{Number: issue}, Offer{Branch: m.Proposal.Branch, Summary: found[2]})
}

// room is how much of a change people can see here. Whoever wants to merge a longer one has to look at it in the forge.
type room struct{ bytes, lines int }

var (
	besideOthers = room{128 << 10, 3000}
	byItself     = room{512 << 10, 6000}
)

// Look is a pull request as a person sees it.
type Look struct {
	forge.Pull
	Commits []forge.Commit // the newest first, if it is open. If there are more, these are only some of them
	All     int            // so many are in it
	Files   []compare.File
	Cut     bool   // there is more than these files
	Part    bool   // and more of the only one that is here
	Not     error  // why nobody can merge it here
	Seen    string // if they can: names all that merging depends on, and what the page shows

	CalledBy  string // the agent that may have proposed it, if this is unclear
	CalledFor int64  // the issue for which it does
}

// Look reads what a person has to know who decides about the proposal of an agent for an issue, and sees it beside others. They don't see its
// text there, so it has to be one that Giteon writes, and nobody can have said anything about it.
func (s *Service) Look(ctx context.Context, access string, r forge.Repository, issue int64, m Member) (Look, error) {
	l, err := s.look(ctx, access, r, m.Proposal.Pull, m.Proposal, besideOthers)
	if l.Seen == "" {
		return l, err
	} else if !s.wrote(l.Text, r.ID, issue, m) {
		l.Not, l.Seen = ErrReworded, ""
	} else if said, err := s.Said(ctx, access, r, m.Proposal.Pull); err != nil && !errors.Is(err, forge.ErrTooLarge) {
		return l, err
	} else if words, all := said.words(); len(words) > 0 || !all || err != nil { // an approval without words is fine
		l.Not, l.Seen = ErrSaid, ""
	}
	return l, nil
}

// Said is what people say about a pull request. When somebody merges it, the forge acts on that too.
type Said struct {
	Comments []forge.Comment
	Reviews  []forge.Review
	More     bool // there are more reviews
}

// Said reads it. What the forge has said is there, even if it doesn't say all.
func (s *Service) Said(ctx context.Context, access string, r forge.Repository, pull int64) (d Said, err error) {
	var (
		errs [2]error
		wait sync.WaitGroup
	)
	wait.Go(func() { d.Comments, errs[0] = s.forge.Comments(ctx, access, r, pull) })
	wait.Go(func() { d.Reviews, d.More, errs[1] = s.forge.Reviews(ctx, access, r, pull) })
	wait.Wait()
	return d, errors.Join(errs[:]...)
}

// words are those that the forge can act on. Of comments on single lines, it is only how many there are. All says whether nothing is missing.
func (d Said) words() (list []any, all bool) {
	all = !d.More
	for _, c := range d.Comments {
		if all = all && !c.Cut; c.Text != "" {
			list = append(list, []any{c.ID, c.Text})
		}
	}
	for _, r := range d.Reviews {
		if all = all && !r.Cut; r.Text != "" || r.Lines > 0 {
			list = append(list, []any{r.ID, r.Text, r.Lines})
		}
	}
	return list, all
}

// With is what a person sees who also reads what people say, if the page shows it.
func (s *Service) With(l Look, d Said, shown bool) Look {
	if l.Seen == "" {
		return l
	} else if words, all := d.words(); shown && all {
		l.Seen = s.named([]any{l.Seen, words})
	} else {
		l.Not, l.Seen = ErrSaid, ""
	}
	return l
}

// LookAt reads the same about any pull request, for a page of its own. By is the agent's proposal, if it is one. What the forge has said
// before it fails is in the answer too.
func (s *Service) LookAt(ctx context.Context, access string, r forge.Repository, pull int64, by *Proposal) (Look, error) {
	l, err := s.look(ctx, access, r, pull, by, byItself)
	if err != nil || by != nil || l.Seen == "" || l.Head.Repository != r.ID {
		return l, err
	}
	// The branch can be from a call that still waits for the forge, or that has never heard from it. Or Giteon knows by now that it is a proposal.
	err = s.db.QueryRow(ctx, `SELECT a.name, t.issue FROM task_agents m JOIN tasks t ON t.id = m.task_id JOIN agents a ON a.id = m.agent_id
		WHERE m.repository_id = $1 AND m.branch = $2 AND (m.offered IS NOT NULL OR m.pull = $3)`, r.ID, l.Head.Ref, pull).Scan(&l.CalledBy, &l.CalledFor)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, nil
	}
	l.Not, l.Seen = ErrUnclear, ""
	return l, err
}

func (s *Service) look(ctx context.Context, access string, r forge.Repository, pull int64, by *Proposal, most room) (l Look, err error) {
	var (
		diff string
		cut  bool
	)
	if l.Pull, diff, cut, err = s.lines(ctx, access, r, pull, most.bytes); errors.Is(err, ErrLate) {
		l.Not = ErrLate
		return l, nil
	} else if err != nil || l.State != "open" {
		return l, err
	}
	if l.Commits, l.All, err = s.forge.Commits(ctx, access, r, l.Head.ID, l.Base.ID, mostCommits); err != nil {
		return l, err
	}
	begins, straight, err := s.begins(ctx, access, r, l)
	if err != nil {
		return l, err
	} else if begins != "" && begins != l.Begins {
		l.Not = ErrLate
		return l, nil
	}
	n, end, goesOn := 0, 0, cut // the last file does
	for line := range strings.Lines(diff) {
		if n++; n > most.lines {
			diff, cut, goesOn = diff[:end], true, !strings.HasPrefix(line, "diff --git ")
			break
		}
		end += len(line)
	}
	files, understood := compare.Read(diff)
	if !cut && !(understood && complete(diff, files, l.Work)) {
		return l, fmt.Errorf("%w: not all of a change", forge.ErrUnavailable)
	}
	if l.Files, l.Cut = files, cut; !cut { // the numbers of what is on the page, and not those that the forge finds in another way
		l.Additions, l.Deletions = 0, 0
		for _, f := range files {
			l.Additions, l.Deletions = l.Additions+f.Added, l.Deletions+f.Removed
		}
	}
	if n := len(l.Files); goesOn && n > 1 {
		l.Files = l.Files[:n-1] // part of it is missing, so nobody can say anything about it
	} else {
		l.Part = goesOn
	}
	switch {
	case by != nil && by.Commit != l.Head.ID:
		l.Not = ErrNewer
	case cut:
		l.Not = ErrLong
	case slices.ContainsFunc(l.Files, func(f compare.File) bool { return f.Unseen && f.Kind != compare.Gone }):
		l.Not = ErrUnseen
	case !exact(r.MergeStyle, begins, straight, l.Base.ID):
		l.Not = ErrTangled
	case l.All > len(l.Commits) || l.NotAll:
		l.Not = ErrLong
	default:
		// The title gets into the message of the merge, and the forge acts on the text then.
		l.Seen = s.named([]string{l.Head.ID, l.Base.Ref, l.Base.ID, r.MergeStyle, l.Title, l.Text, diff})
	}
	return l, nil
}

// lines returns what a pull request changes, and what the forge says about it. The forge makes the lines from its own copies
// of the last commit and of the one where the work begins. After a push it updates both later, one after the other. So it has
// to name the same two before it sends the lines and afterwards, and the first has to be what is on the branch.
func (s *Service) lines(ctx context.Context, access string, r forge.Repository, number int64, most int) (p forge.Pull, diff string, cut bool, err error) {
	before, err := s.forge.Pull(ctx, access, r, number)
	if err != nil || before.State != "open" {
		return before, "", false, err
	}
	ready := func() error {
		last, err := s.forge.LastOf(ctx, access, r, number)
		if err == nil && last != before.Head.ID {
			err = ErrLate
		}
		return err
	}
	if err := ready(); err != nil {
		return before, "", false, err
	}
	if diff, cut, err = s.forge.Diff(ctx, access, r, number, most); err != nil {
		return before, "", false, err
	}
	if err := ready(); err != nil {
		return before, "", false, err
	}
	p, err = s.forge.Pull(ctx, access, r, number)
	if err == nil && (p.Head.ID != before.Head.ID || p.Begins != before.Begins) {
		err = ErrLate
	}
	return p, diff, cut, err
}

// mistake is how the forge writes that something went wrong.
var mistake = regexp.MustCompile(`\{"message":.*"url":"[^"]*/api/swagger"\}\n?$`)

// complete says whether these are all files and lines that the forge has counted. Git can find other lines when it counts
// than when it writes them, because there are several ways to compare. But how many a file has in the end is always the same.
func complete(diff string, files []compare.File, w forge.Work) bool {
	lines, all := map[string]int{}, 0
	for _, f := range files {
		lines[f.Name] += f.Added - f.Removed // a file is there twice if it becomes something else, as a link
	}
	for _, f := range files {
		if f.Unseen { // then Git counts no lines for it, also not that of the link
			lines[f.Name] = 0
		}
	}
	for _, n := range lines {
		all += n
	}
	return len(lines) == w.Files && all == w.Additions-w.Deletions && !mistake.MatchString(diff)
}

const mostCommits = 50

// begins finds the commit where the work and the branch that it is for part, from what is in Git and never changes. Straight says that
// everything after it is a row of commits without a merge. If the commits could part at several places, or there are too many to
// know, it returns nothing.
func (s *Service) begins(ctx context.Context, access string, r forge.Repository, l Look) (id string, straight bool, err error) {
	if len(l.Commits) == l.All {
		if id, straight = follow(l.Commits, l.Head.ID); straight {
			return id, true, nil
		}
	}
	// With merges, it is still certain if the target is part of the work.
	if n, err := s.forge.Missing(ctx, access, r, l.Base.ID, l.Head.ID); err != nil || n > 0 {
		return "", false, err
	}
	return l.Base.ID, false, nil
}

// follow goes back from a commit through all of the list, and returns the one before that.
func follow(list []forge.Commit, id string) (before string, straight bool) {
	parents := map[string][]string{}
	for _, c := range list {
		for _, p := range c.Parents {
			parents[c.ID] = append(parents[c.ID], p.ID)
		}
	}
	for range list {
		if len(parents[id]) != 1 {
			return "", false
		}
		id = parents[id][0]
	}
	return id, true
}

// exact says whether merging does what the lines say. If there is no merge in the work, Git finds one beginning and adds
// the lines to the target. With merges it can find several, and take back something of the target that the lines don't
// show. If the target is part of the work, the result is the work itself.
//
// Rebasing leaves merges out, and commits that the target already has, but not a later one that takes them back. So
// nothing may be new in the target then.
func exact(style, begins string, straight bool, target string) bool {
	if style == "rebase" || style == "rebase-merge" {
		return straight && begins == target
	}
	return begins != ""
}

// Settled is for how long nothing may have changed in a pull request before somebody merges it here. The forge doesn't say
// of which commit it has sent the lines, and Giteon asks for that before and afterwards. An agent would have to change its
// branch and change it back in between, once for the page and once for the merge, and has to wait before the second time.
// It is a variable for tests.
var Settled = 5 * time.Second

// Merge merges an agent's proposal, as the person who decides that. It has to be exactly what they have seen, and so does
// the branch that it goes into. All rules of the forge apply.
func (s *Service) Merge(ctx context.Context, access string, person int64, r forge.Repository, issue, agent int64, seen string) error {
	if !r.Permissions.Push {
		return forge.ErrForbidden
	}
	t, err := s.Of(ctx, r.ID, issue)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(t.Members, func(m Member) bool { return m.Agent.ID == agent && m.Proposal != nil })
	if at < 0 {
		return ErrNoTask
	}
	p := t.Members[at].Proposal
	l, err := s.Look(ctx, access, r, issue, t.Members[at])
	if errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrForbidden) { // not everybody hears that there is one
		return ErrNoTask
	} else if err != nil {
		return err
	}
	return s.merge(ctx, access, r, l, seen, record.Entry{Person: person, Agent: t.Members[at].Agent.Name, Issue: issue, Pull: p.Pull,
		Branch: p.Branch, Into: l.Base.Ref, Commit: p.Commit})
}

// MergePull merges any pull request in the same way. Of an agent's proposal, the record also says whose it is.
func (s *Service) MergePull(ctx context.Context, access string, person int64, r forge.Repository, pull int64, seen string) error {
	if !r.Permissions.Push {
		return forge.ErrForbidden
	}
	issue, by, err := s.ProposalOf(ctx, r.ID, pull)
	if err != nil {
		return err
	}
	l, err := s.LookAt(ctx, access, r, pull, by.Proposal)
	if err != nil {
		return err
	}
	said, err := s.Said(ctx, access, r, pull)
	if err != nil && !errors.Is(err, forge.ErrTooLarge) {
		return err
	}
	l = s.With(l, said, err == nil) // the page has shown all, or there was no form
	e := record.Entry{Person: person, Pull: pull, Into: l.Base.Ref, Commit: l.Head.ID}
	if by.Proposal != nil {
		e.Agent, e.Issue, e.Branch = by.Agent.Name, issue, by.Proposal.Branch
	}
	return s.merge(ctx, access, r, l, seen, e)
}

// merge does it if nothing has changed since the person has looked. The entry says what the record gets to know.
func (s *Service) merge(ctx context.Context, access string, r forge.Repository, l Look, seen string, e record.Entry) error {
	switch {
	case l.State != "open":
		return ErrDecided
	case l.Seen == "" || l.Seen != seen || time.Since(l.UpdatedAt) < Settled:
		return ErrStale
	}
	tip, err := s.forge.Tip(ctx, access, r, l.Base.Ref)
	if err != nil {
		return err
	}
	if tip.Approvals > 0 { // see ADR 0001: the approvals have to name this commit
		if n, err := s.forge.Approvals(ctx, access, r, e.Pull, e.Commit); err != nil {
			return err
		} else if n < tip.Approvals {
			return ErrApprovals
		}
	}
	err = s.change(ctx, r.ID, 0, record.Merging, record.Merged, record.Unmerged, e, func() error { return s.forge.MergePull(ctx, access, r, e.Pull, e.Commit) })
	if errors.Is(err, forge.ErrUnavailable) {
		err = fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	return err
}
