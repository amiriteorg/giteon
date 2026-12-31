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
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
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
	// ErrOtherBranch means that the agent has already proposed something from another branch.
	ErrOtherBranch = errors.New("the agent's proposal comes from another branch")
	// ErrDecided means that somebody has merged or closed the agent's proposal.
	ErrDecided = errors.New("somebody has decided about the proposal")

	// ErrStale means that the person hasn't seen what they would merge.
	ErrStale = errors.New("something has changed since the person looked")
	// ErrApprovals means that not enough people have approved exactly this commit.
	ErrApprovals = errors.New("too few approvals of this commit")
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
)

// Service knows the tasks.
type Service struct {
	db     *pgxpool.Pool
	forge  *forge.Client
	agents *agents.Service
	url    *url.URL
	key    []byte
}

// New returns a service. People reach Giteon at self. With another key, somebody has to give all tasks again.
func New(db *pgxpool.Pool, client *forge.Client, working *agents.Service, self *url.URL, key []byte) (*Service, error) {
	derived, err := seal.Key(key, "giteon tasks")
	return &Service{db, client, working, self, derived}, err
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

// hash is what the database keeps of an issue's text. Nobody can find out from it what the text may be.
func (s *Service) hash(i forge.Issue) []byte {
	mac := hmac.New(sha256.New, s.key)
	_ = json.NewEncoder(mac).Encode([]string{i.Title, i.Text})
	return mac.Sum(nil)
}

// Seen names the text of an issue, so that a person can give away only what they have read.
func (s *Service) Seen(i forge.Issue) string { return hex.EncodeToString(s.hash(i)) }

func whole(i forge.Issue) bool {
	written, err := json.Marshal(i.Text)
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
	case !whole(i):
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
	if len(chosen) == 0 || len(chosen) > MostAgents || slices.ContainsFunc(chosen, func(id int64) bool {
		return !slices.ContainsFunc(here, func(a agents.Access) bool { return a.Agent.ID == id })
	}) {
		return ErrAgents
	}
	decided := []int64{}
	if before, err := s.Of(ctx, r.ID, issue); err == nil {
		for _, m := range before.Members {
			if m.Proposal == nil {
				continue
			} else if pull, err := s.forge.Pull(ctx, access, r, m.Proposal.Pull); err != nil && !errors.Is(err, forge.ErrNotFound) {
				return err
			} else if err != nil || pull.State != "open" {
				decided = append(decided, m.Agent.ID)
			}
		}
	} else if !errors.Is(err, ErrNoTask) {
		return err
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
		if _, err := tx.Exec(ctx, `UPDATE task_agents SET branch = NULL, commit = NULL, pull = NULL, proposed_at = NULL, read_at = NULL
			WHERE task_id = $1 AND (agent_id = ANY($2) OR commit IS NULL)`, id, decided); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET target = $2, base = $3 WHERE id = $1
			AND NOT EXISTS (SELECT FROM task_agents WHERE task_id = $1 AND commit IS NOT NULL)`, id, r.DefaultBranch, tip.Commit.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM task_agents WHERE task_id = $1 AND agent_id <> ALL($2) AND commit IS NULL", id, chosen); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO task_agents (task_id, agent_id) SELECT $1, unnest($2::bigint[]) ON CONFLICT DO NOTHING", id, chosen)
		return err
	})
}

// End lets agents propose nothing more. What they have proposed stays open.
func (s *Service) End(ctx context.Context, r forge.Repository, issue int64) error {
	if !r.Permissions.Push {
		return forge.ErrForbidden
	}
	tag, err := s.db.Exec(ctx, "UPDATE tasks SET expires_at = now() WHERE repository_id = $1 AND issue = $2 AND expires_at > now()", r.ID, issue)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNoTask
	}
	return err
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
	rows, err = s.db.Query(ctx, `SELECT m.task_id, m.read_at, m.branch, m.commit, m.pull, m.proposed_at, a.id, a.name, a.owner_id, a.created_at, a.used_at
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
			pull           *int64
			at             *time.Time
		)
		if err := rows.Scan(&task, &m.ReadAt, &branch, &commit, &pull, &at, &m.Agent.ID, &m.Agent.Name, &m.Agent.Owner, &m.Agent.CreatedAt, &m.Agent.UsedAt); err != nil {
			return nil, err
		}
		if commit != nil {
			m.Proposal = &Proposal{*branch, *commit, *pull, *at}
		}
		t := &list[slices.Index(ids, task)]
		t.Members = append(t.Members, m)
	}
	return list, rows.Err()
}

// Of returns the task that an issue is or was.
func (s *Service) Of(ctx context.Context, repository, issue int64) (Task, error) {
	return one(s.list(ctx, "repository_id = $1 AND issue = $2", repository, issue))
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

// For returns the agent that has a key, and its open tasks in the repositories where it may work.
func (s *Service) For(ctx context.Context, key string) (a agents.Agent, list []Task, err error) {
	a, places, err := s.agents.Who(ctx, key)
	if err != nil {
		return a, nil, err
	}
	var here []int64
	for _, x := range places {
		here = append(here, x.Repository)
	}
	list, err = s.list(ctx, "expires_at > now() AND repository_id = ANY($1) AND EXISTS (SELECT FROM task_agents WHERE task_id = t.id AND agent_id = $2)", here, a.ID)
	return a, list, err
}

// open returns a task for the agent that has a lease, and the issue as the agent's owner sees it now.
func (s *Service) open(ctx context.Context, lease string, id int64) (l agents.Lease, t Task, i forge.Issue, err error) {
	t, err = one(s.list(ctx, "id = $1", id))
	if err != nil && !errors.Is(err, ErrNoTask) {
		return l, t, i, err
	}
	// Without a task, this still says whether the lease is any good.
	if l, err = s.agents.Check(ctx, lease, t.Repository); errors.Is(err, agents.ErrNotAllowed) {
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
func (s *Service) Read(ctx context.Context, lease string, id int64) (Task, forge.Issue, error) {
	l, t, i, err := s.open(ctx, lease, id)
	if err == nil {
		_, err = s.db.Exec(ctx, "UPDATE task_agents SET read_at = now() WHERE task_id = $1 AND agent_id = $2 AND read_at IS NULL", id, l.Agent.ID)
	}
	t.Members = slices.DeleteFunc(t.Members, func(m Member) bool { return m.Agent.ID != l.Agent.ID }) // the others are none of its business
	return t, i, err
}

// Offer is what an agent wants to have merged.
type Offer struct{ Branch, Commit, Title, Summary string }

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// The forge looks into a title for issues, people and addresses. It would comment on an issue as the agent's owner, or
// close it when somebody merges the pull request. In a text, it leaves out what is in a block of code.
var acts = regexp.MustCompile(`[#!][0-9]|@[0-9A-Za-z_.-]|://`)

func (o Offer) check(a agents.Agent) error {
	title := []rune(o.Title)
	switch {
	case len(title) == 0 || len(title) > mostTitle || strings.TrimSpace(o.Title) != o.Title || acts.MatchString(o.Title) ||
		!utf8.ValidString(o.Title) || slices.ContainsFunc(title, func(r rune) bool { return !unicode.IsPrint(r) }):
		return ErrTitle
	case len(o.Summary) > mostSummary:
		return ErrSummary
	case !strings.HasPrefix(o.Branch, a.Branches()) || len(o.Branch) > 250:
		return ErrBranch
	case !commitID.MatchString(o.Commit):
		return ErrMoved
	}
	return nil
}

// Propose opens a pull request for an agent's work, as the agent's owner, or changes the one that is there. New says that
// there was none. Doing it again changes nothing.
func (s *Service) Propose(ctx context.Context, lease string, id int64, o Offer) (p Proposal, isNew bool, err error) {
	l, t, i, err := s.open(ctx, lease, id)
	if err != nil {
		return p, false, err
	} else if err := o.check(l.Agent); err != nil {
		return p, false, err
	} else if !Usable(l.Repository) {
		return p, false, ErrNoPulls
	}
	before := t.Members[slices.IndexFunc(t.Members, func(m Member) bool { return m.Agent.ID == l.Agent.ID })].Proposal
	err = s.agents.As(ctx, l.Agent, func(ctx context.Context, access string) error {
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
		// From now on, this is the agent's branch for the task. So two calls at the same time can't open two pull requests.
		tag, err := s.db.Exec(ctx, "UPDATE task_agents SET branch = $3 WHERE task_id = $1 AND agent_id = $2 AND (branch IS NULL OR branch = $3)", id, l.Agent.ID, o.Branch)
		if err != nil {
			return err
		} else if tag.RowsAffected() == 0 {
			return ErrOtherBranch
		}
		text := s.text(l, t, i, o)
		p = Proposal{Branch: o.Branch, Commit: o.Commit}
		if before == nil {
			p.Pull, err = s.forge.OpenNewPull(ctx, access, l.Repository, forge.NewPull{Head: o.Branch, Base: t.Target, Title: o.Title, Text: text})
			if isNew = err == nil; !errors.Is(err, forge.ErrConflict) {
				return err
			}
		} else {
			p.Pull = before.Pull
		}
		// It is there already: from the agent's last proposal, from a person, or because Giteon ended in the middle.
		if now, err := s.forge.Pull(ctx, access, l.Repository, p.Pull); err != nil {
			return err
		} else if now.State != "open" {
			return ErrDecided
		}
		return s.forge.RewritePull(ctx, access, l.Repository, p.Pull, o.Title, text)
	})
	if err != nil {
		return Proposal{}, false, err
	}
	err = s.db.QueryRow(ctx, `UPDATE task_agents SET commit = $4, pull = $5, proposed_at = CASE WHEN commit = $4 THEN proposed_at ELSE now() END
		WHERE task_id = $1 AND agent_id = $2 AND branch = $3 RETURNING proposed_at`, id, l.Agent.ID, o.Branch, o.Commit, p.Pull).Scan(&p.At)
	if errors.Is(err, pgx.ErrNoRows) { // somebody has given the task to others, or again, in this moment
		err = ErrNoTask
	}
	return p, isNew, err
}

// text is that of the pull request. Everything that the agent has written is in a block of code, where the forge doesn't
// act on it.
func (s *Service) text(l agents.Lease, t Task, i forge.Issue, o Offer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The agent `%s` proposes this for #%d. It began at %s.\n\n", l.Agent.Name, i.Number, t.Base)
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
	fmt.Fprintf(&b, "Closes #%d\n", i.Number)
	return b.String()
}

// So much of a change can people see here. Whoever wants to merge a longer one has to look at it in the forge.
const mostDiff, mostLines = 128 << 10, 3000

// Look is a proposal as a person sees it.
type Look struct {
	forge.Pull
	Diff string
	Cut  bool   // the diff is longer
	Seen string // names this commit, the one that it would be merged into, and the diff
}

// Look reads what a person has to know who decides about a proposal.
func (s *Service) Look(ctx context.Context, access string, r forge.Repository, p Proposal) (l Look, err error) {
	if l.Pull, err = s.forge.Pull(ctx, access, r, p.Pull); err != nil || l.State != "open" {
		return l, err
	}
	if l.Diff, l.Cut, err = s.forge.Diff(ctx, access, r, p.Pull, mostDiff); err != nil {
		return l, err
	}
	n, end := 0, 0
	for line := range strings.Lines(l.Diff) {
		if n++; n > mostLines {
			l.Diff, l.Cut = l.Diff[:end], true
			break
		}
		end += len(line)
	}
	mac := hmac.New(sha256.New, s.key)
	_ = json.NewEncoder(mac).Encode([]string{l.Head.ID, l.Base.Ref, l.Base.ID, l.Diff})
	l.Seen = hex.EncodeToString(mac.Sum(nil))
	return l, nil
}

// Settled is for how long nothing may have changed in a pull request before somebody merges it here. The forge doesn't say
// of which commit it has sent the diff. So Giteon reads it again, and an agent that changes its branch back and forth has
// to wait in between. It is a variable for tests.
var Settled = 5 * time.Second

// Merge merges an agent's proposal, as the person who decides that. It has to be exactly what they have seen, and so does
// the branch that it goes into. All rules of the forge apply.
func (s *Service) Merge(ctx context.Context, access string, r forge.Repository, issue, agent int64, seen string) error {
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
	l, err := s.Look(ctx, access, r, *p)
	switch {
	case err != nil:
		return err
	case l.State != "open":
		return ErrDecided
	case l.Cut || l.Seen != seen || l.Head.ID != p.Commit || time.Since(l.UpdatedAt) < Settled:
		return ErrStale
	}
	tip, err := s.forge.Tip(ctx, access, r, l.Base.Ref)
	if err != nil {
		return err
	} else if tip.Commit.ID != l.Base.ID {
		return ErrStale
	}
	if tip.Approvals > 0 { // see ADR 0001: the approvals have to name this commit
		if n, err := s.forge.Approvals(ctx, access, r, p.Pull, p.Commit); err != nil {
			return err
		} else if n < tip.Approvals {
			return ErrApprovals
		}
	}
	return s.forge.MergePull(ctx, access, r, p.Pull, p.Commit)
}
