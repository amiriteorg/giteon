package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/amiriteorg/giteon/internal/compare"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

// taskPage is about an issue: what agents get to read, which of them work on it, and what they propose.
type taskPage struct {
	codePage
	Issue  forge.Issue
	Title  string
	Text   words
	Unseen bool   // the title has characters that nobody would see in the forge
	Seen   string // names this title and text
	talk

	Task    *tasks.Task // nil if nobody has given it to agents
	Changed bool        // it has another text now
	By      string      // who has given it, if the forge says their name

	Usable  bool          // the repository can have proposals
	Raw     template.HTML // the text as agents get it, for who can give it to them and sees a page of it
	Choices []choice      // agents that may work there

	Proposals []*proposal
	Untold    bool // nobody knows whether this person may see those
	Beside    []group
	Problem   string // what was wrong with the form

	Past  []event // what has happened, the oldest first
	Older bool    // and before that, but it isn't here
}

type choice struct {
	ID          int64
	Name, Owner string
	On          bool // it works on this
	Stays       bool // it does whatever somebody chooses, because it has proposed something
}

// proposal is what one agent has made.
type proposal struct {
	tasks.Member
	tasks.Look
	Key       string // names it on the page
	Unread    bool   // the forge didn't say enough about it
	Late      bool   // the forge isn't done with the last push
	Newer     bool   // the agent has pushed something that it hasn't proposed
	Moved     bool   // the branch that it is for has changed since the work began
	Mergeable bool   // this person may try it, here
}

// group is some proposals that begin at the same commit, so that people can compare them.
type group struct {
	Of     []*proposal
	Others bool // there are other groups
	Files  []changed
}

// changed is a file that proposals change. Each of them has a side.
type changed struct {
	Name       string
	Same, Meet bool // all do the same to it, or Git couldn't put them together
	Open       bool
	Sides      []side
}

type side struct {
	Of             []*proposal // more than one if they do the same
	Kind           compare.Kind
	Name           string // if that is another one now
	What           string // what it is, if it is new or gone
	Mode           string // what else becomes of it
	Unseen         bool
	Cut            bool // somewhere in it, what Giteon reads ends. So nobody knows what else there is
	Added, Removed int
	Parts          []piece
}

type piece struct {
	Line    int
	Heading string
	Runs    []run
}

// run is some lines that all stay, come or go.
type run struct{ Kind, Text string }

func (s *site) registerTasks(mux *http.ServeMux) {
	const page = "/repositories/{id}/tasks/{number}"
	mux.HandleFunc("GET "+page, func(w http.ResponseWriter, r *http.Request) {
		of, _ := s.task(r)
		s.about(w, r, of)
	})
	on := func(name string, do func(ctx context.Context, access string, p *taskPage, person, issue int64, r *http.Request) error) {
		mux.HandleFunc("POST "+page+"/"+name, func(w http.ResponseWriter, r *http.Request) {
			of, p := s.task(r)
			of.do = func(ctx context.Context, access string, person, issue int64) error {
				return do(ctx, access, p, person, issue, r)
			}
			s.about(w, r, of)
		})
	}
	on("give", func(ctx context.Context, access string, p *taskPage, person, issue int64, r *http.Request) error {
		var chosen []int64
		for _, value := range r.PostForm["agent"] {
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return tasks.ErrAgents
			}
			chosen = append(chosen, id)
		}
		return s.tasks.Give(ctx, access, person, p.Repository, issue, r.PostFormValue("seen"), chosen)
	})
	on("end", func(ctx context.Context, _ string, p *taskPage, person, issue int64, _ *http.Request) error {
		return s.tasks.End(ctx, person, p.Repository, issue)
	})
	on("merge", func(ctx context.Context, access string, p *taskPage, person, issue int64, r *http.Request) error {
		agent, err := strconv.ParseInt(r.PostFormValue("agent"), 10, 64)
		if err != nil {
			return tasks.ErrNoTask
		}
		return s.noted(ctx, s.tasks.Merge(ctx, access, person, p.Repository, issue, agent, r.PostFormValue("seen")))
	})
	s.registerTalk(mux, page, true, func(r *http.Request) (*subject, *codePage, *talk) {
		of, p := s.task(r)
		return of, &p.codePage, &p.talk
	})
}

func (s *site) task(r *http.Request) (*subject, *taskPage) {
	p := &taskPage{codePage: codePage{Here: "issue", AsText: r.URL.Query().Get("as") == "text"}}
	return &subject{part: "tasks", repository: &p.Repository, problem: &p.Problem,
		there: func(ctx context.Context, access string, issue int64) error {
			_, err := s.forge.Issue(ctx, access, p.Repository, issue)
			return err
		},
		read: func(ctx context.Context, access string, person, issue int64) error {
			return s.readTask(ctx, access, p, person, issue)
		},
		show: func(c *content) { c.Title, c.Task = p.Title, p }}, p
}

// subject is the issue or the pull request that a page is about.
type subject struct {
	part       string // of the address
	whole      bool   // there is no number after that, because it is about all of them
	repository *forge.Repository
	problem    *string
	there      func(ctx context.Context, access string, number int64) error         // whether this person can see it at all. Nil if there is no number
	do         func(ctx context.Context, access string, person, number int64) error // what a form asks for, or nil
	then       string                                                               // what comes after the address then
	read       func(ctx context.Context, access string, person, number int64) error
	show       func(c *content)
}

// about does what a form asks for, and shows the page. What a form asks for is not done a second time if somebody loads
// the page again.
func (s *site) about(w http.ResponseWriter, r *http.Request, p *subject) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	number, wrong := strconv.ParseInt(r.PathValue("number"), 10, 64)
	if err != nil || id <= 0 || !p.whole && (wrong != nil || number <= 0) {
		s.notFound(w, r)
		return
	} else if err := r.ParseForm(); err != nil {
		s.show(w, r, http.StatusBadRequest, content{Title: "That was too much", Text: "Giteon couldn't read the form.", Link: "/", Action: "Go to your repositories"})
		return
	}
	here := strconv.FormatInt(id, 10)
	wanted := here + "/" + p.part
	if !p.whole {
		here = wanted + "/" + strconv.FormatInt(number, 10)
		wanted = here
	}
	s.look(w, r, wanted, func(ctx context.Context, access string, user forge.User, c *content) (err error) {
		if *p.repository, err = s.forge.Repository(ctx, access, id); err != nil {
			return err
		}
		if p.do != nil {
			if p.there != nil { // what becomes of the form can say that something exists, and a form could be for something else
				err = p.there(ctx, access, number)
			}
			if errors.Is(err, forge.ErrUnavailable) {
				err = objection("The forge doesn't answer now, so nothing has happened. Try again in a moment.")
			} else if err != nil {
				return err
			} else if err = p.do(ctx, access, user.ID, number); err == nil {
				c.to = repositories + here + p.then
				return nil
			}
			if !errors.Is(err, errNotYet) {
				if *p.problem = refusal(err); *p.problem == "" {
					return err
				}
				c.status, c.ended = http.StatusUnprocessableEntity, *p.problem
			}
		}
		if err := p.read(ctx, access, user.ID, number); err != nil {
			return err
		}
		p.show(c)
		return nil
	})
}

// readTask finds out everything that the page shows.
func (s *site) readTask(ctx context.Context, access string, p *taskPage, person, issue int64) (err error) {
	ctx, cancel := context.WithTimeout(ctx, LongestLook)
	defer cancel()
	if p.Issue, err = s.forge.Issue(ctx, access, p.Repository, issue); err != nil {
		return err
	}
	p.Title = title(p.Issue.Title)
	_, p.Unseen = inProse(p.Issue.Title)
	p.Seen, p.Usable = s.tasks.Seen(p.Issue), tasks.Usable(p.Repository)
	if err := s.hear(ctx, access, p, person); err != nil {
		return err
	}
	if !p.Permissions.Pull {
		return nil
	}
	t, err := s.tasks.Of(ctx, p.ID, issue)
	if err != nil && !errors.Is(err, tasks.ErrNoTask) {
		return err
	}
	given := err == nil
	if given {
		p.Task, p.Changed = &t, !s.tasks.Same(t, p.Issue)
	}
	here, writers, err := s.workers(ctx, access, p.Repository)
	if err != nil {
		return err
	}
	for _, a := range here {
		one := choice{ID: a.Agent.ID, Name: a.Agent.Name, Owner: writers[a.Agent.Owner]}
		for _, m := range t.Members {
			if m.Agent.ID == one.ID {
				one.On, one.Stays = true, m.Proposal != nil
			}
		}
		p.Choices = append(p.Choices, one)
	}
	p.By = writers[t.By]
	if given {
		list, more, err := s.tasks.Past(ctx, t)
		if err != nil {
			return err
		} else if writers == nil && len(list) > 0 { // no agent works here any more, but the names are still good to know
			if writers, err = s.forge.Writers(ctx, access, p.Repository); err != nil {
				return err
			}
		}
		p.Past, p.Older = tell(list, writers), more
	}
	for _, m := range t.Members {
		if m.Proposal != nil {
			p.Proposals = append(p.Proposals, &proposal{Member: m, Key: string(rune('A' + len(p.Proposals)))})
		}
	}
	var (
		may   bool // see pull requests
		wrong error
	)
	each(1+len(p.Proposals), func(i int) {
		if i == 0 { // not after the others, because one that the forge can't read in time takes all of it
			if given {
				may, wrong = s.seesPulls(ctx, access, p.Repository)
			}
			return
		}
		one := p.Proposals[i-1]
		look, err := s.tasks.Look(ctx, access, p.Repository, issue, one.Member)
		if look.State != "" { // the forge has said what it is called
			look.Title = title(look.Title)
		}
		if one.Look = look; err != nil {
			one.Unread = true
			return
		}
		if odd(look.Files) {
			one.Files, one.Cut, one.Not, one.Look.Seen = nil, true, tasks.ErrLong, ""
		}
		one.Late, one.Newer = errors.Is(one.Not, tasks.ErrLate), errors.Is(one.Not, tasks.ErrNewer)
		one.Moved = look.Base.ID != look.Begins
		one.Mergeable = one.Look.Seen != "" && p.Permissions.Push && look.Fits // which a draft never does
	})
	if given && !slices.ContainsFunc(p.Proposals, func(one *proposal) bool { return !one.Unread }) {
		if p.Untold = errors.Is(wrong, forge.ErrUnavailable); wrong != nil && !p.Untold {
			return wrong
		} else if !may {
			hide(&t)
			p.Proposals, p.Past, p.Older = nil, nil, false
		}
	}
	p.compare()
	return nil
}

// seesPulls says whether the person may see pull requests. Only the forge knows that.
func (s *site) seesPulls(ctx context.Context, access string, r forge.Repository) (bool, error) {
	_, _, _, err := s.forge.List(ctx, access, r, "pulls", "open", 1, 1)
	if errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrForbidden) {
		return false, nil
	}
	return err == nil, err
}

// asSeen leaves out of tasks what agents have proposed, if the person may not see that. It asks the forge whether or not they have, because how long
// the page takes would tell.
func (s *site) asSeen(ctx context.Context, access string, r forge.Repository, list []tasks.Task) error {
	if len(list) == 0 {
		return nil
	} else if may, err := s.seesPulls(ctx, access, r); may || err != nil {
		return err
	}
	for i := range list {
		hide(&list[i])
	}
	return nil
}

// hide leaves out of a task what its agents have proposed, or tried to.
func hide(t *tasks.Task) {
	t.Unclear = nil
	for i := range t.Members {
		t.Members[i].Proposal = nil
	}
}

// hear makes pages of the issue and of what people say below it. What an agent reads and nobody would see there makes Giteon show the issue as
// it is written.
func (s *site) hear(ctx context.Context, access string, p *taskPage, person int64) error {
	var comments []forge.Comment
	if p.Issue.Comments > 0 {
		quick, cancel := context.WithTimeout(ctx, LongestLook/3) // there can be many, and the page is there without them
		defer cancel()
		var err error
		if comments, err = s.forge.Comments(quick, access, p.Repository, p.Issue.Number); errors.Is(err, forge.ErrSignedOut) {
			return err
		} else if err != nil {
			p.Silent = true
		}
	}
	left := allOfIt
	raw := asWritten(p.Issue.Text, p.Issue.Cut, &left)
	if p.Text = p.ofIssue(p.Issue.Text, p.Issue.Cut, "", &left); p.Text.Prose != nil {
		p.Raw = raw.Plain
	}
	p.listen(commented(comments), &p.codePage, p.Itself(), &left)
	p.may(p.Issue, person, &p.codePage)
	return nil
}

// Number is what the forge calls it, for people.
func (p *taskPage) Number() string { return "#" + strconv.FormatInt(p.Issue.Number, 10) }

// Itself leads to this page.
func (p *taskPage) Itself() string {
	return p.address("tasks/"+strconv.FormatInt(p.Issue.Number, 10), "", nil)
}

func (p *proposal) Open() bool { return p.State == "open" }

// Short is the beginning of the commit's name.
func (p *proposal) Short() string { return p.Proposal.Commit[:min(10, len(p.Proposal.Commit))] }

// Why says what keeps everybody from merging it here, if that isn't on the page already.
func (p *proposal) Why() string {
	switch p.Not {
	case tasks.ErrLong:
		return "It is too long to show all of it beside others. Look at it on its own page."
	case tasks.ErrReworded:
		return "Its text isn't as Giteon writes it, so somebody may have changed it, and the forge can act on that. Read it on its own page, and merge it there."
	case tasks.ErrSaid:
		return "People say something about it, and the forge can act on that. Read it on its own page, and merge it there."
	case tasks.ErrUnseen:
		return "Git doesn't show all that changes in its files. Look at it and merge it in the forge."
	case tasks.ErrTangled:
		return "Merging it could do more than its lines say, because there are merges or many commits in it, or because of how this repository merges. " +
			"The agent can put its work onto the last commit on " + inLine(p.Base.Ref) + " as one commit and propose that. Or somebody merges it in the forge."
	}
	return ""
}

// odd says that there are so many characters that nobody sees that the page would be many times as long as the change.
func odd(files []compare.File) bool {
	n := 0
	for _, f := range files {
		for _, part := range f.Parts {
			for _, line := range part.Lines {
				for _, r := range line.Text {
					if unseen(r) {
						n++
					}
				}
			}
		}
	}
	return n > 2000+mostLines
}

const mostLines = 3000 // each can end in a carriage return

// compare puts the open proposals side by side that begin at the same commit. The largest group comes first.
func (p *taskPage) compare() {
	for _, one := range p.Proposals {
		if !one.Open() || one.Unread || one.Late {
			continue
		}
		at := slices.IndexFunc(p.Beside, func(g group) bool { return g.Of[0].Begins == one.Begins })
		if at < 0 {
			at, p.Beside = len(p.Beside), append(p.Beside, group{})
		}
		p.Beside[at].Of = append(p.Beside[at].Of, one)
	}
	slices.SortStableFunc(p.Beside, func(a, b group) int { return len(b.Of) - len(a.Of) })
	for i := range p.Beside {
		g := &p.Beside[i]
		g.Others = len(p.Beside) > 1
		g.compare()
	}
}

func (g *group) compare() {
	changes := make([][]compare.File, len(g.Of))
	for i, one := range g.Of {
		changes[i] = one.Files
	}
	rows := compare.Together(changes)
	for _, row := range rows {
		f := changed{Same: row.Same, Meet: row.Meet, Open: row.Meet || len(rows) <= 3 || slices.ContainsFunc(row.Files, special)}
		f.Name = inLine(row.Name)
		for i, one := range row.Files {
			if one != nil && g.Of[i].Part { // nobody knows what the rest is
				f.Same = false
			}
		}
		for i, one := range row.Files {
			if one == nil {
				continue
			} else if f.Same && len(f.Sides) > 0 {
				f.Sides[0].Of = append(f.Sides[0].Of, g.Of[i])
				continue
			}
			of := describe(one)
			of.Of, of.Cut = []*proposal{g.Of[i]}, g.Of[i].Part
			f.Sides = append(f.Sides, of)
		}
		g.Files = append(g.Files, f)
	}
}

// special is for what the lines of a file don't say, and what somebody could miss.
func special(f *compare.File) bool {
	return f != nil && (f.Unseen || f.Mode == compare.Link || f.Mode != "" && f.Mode != cmp.Or(f.Was, compare.Plain))
}

func describe(f *compare.File) side {
	one := side{Kind: f.Kind, What: "file", Unseen: f.Unseen, Added: f.Added, Removed: f.Removed}
	switch cmp.Or(f.Mode, f.Was) {
	case compare.Program:
		one.What = "program"
	case compare.Link:
		one.What = "link to another place"
	case compare.Module:
		one.What = "link to a commit in another repository"
	}
	switch {
	case f.Kind == compare.New || f.Kind == compare.Gone:
	case f.Mode == compare.Link:
		one.Mode = "changes where this link leads"
	case f.Mode == compare.Module:
		one.Mode = "takes another commit of that repository"
	case f.Mode == f.Was:
	case f.Mode == compare.Program:
		one.Mode = "lets it run as a program"
	case f.Mode == compare.Plain:
		one.Mode = "stops it from running as a program"
	default:
		one.Mode = inLine(fmt.Sprintf("changes its mode from %s to %s", f.Was, f.Mode))
	}
	if f.Before != "" && f.Name != f.Before {
		one.Name = inLine(f.Name)
	}
	for _, part := range f.Parts {
		if len(part.Lines) == 0 { // somebody has cut the rest off
			continue
		}
		var at piece
		at.Heading = inLine(part.Heading)
		var text strings.Builder
		kind := ""
		end := func() {
			if text.Len() > 0 {
				at.Runs = append(at.Runs, run{kind, text.String()})
				text.Reset()
			}
		}
		for _, line := range part.Lines {
			now, sign := "stays", " "
			if line.Before == 0 {
				now, sign = "comes", "+"
			} else if line.After == 0 {
				now, sign = "goes", "−"
			}
			if now != kind {
				end()
				kind = now
			}
			at.Line = cmp.Or(at.Line, line.After, line.Before)
			// Git's lines can end in one of these, and then all others do.
			text.WriteString(sign + inCode(strings.TrimSuffix(line.Text, "\r")))
			if strings.HasSuffix(line.Text, "\r") {
				text.WriteString("␍")
			}
			if line.Unended && cmp.Or(f.Mode, f.Was) != compare.Link { // a link never has one
				text.WriteString(" (no newline at the end)")
			}
			text.WriteString("\n")
		}
		end()
		one.Parts = append(one.Parts, at)
	}
	return one
}

const mostIssues, shownIssues = 20, 8

// readIssues finds out what there is to do in a repository. The issues that agents work on come first.
func (s *site) readIssues(ctx context.Context, access string, p *repositoryPage) error {
	if !p.Repository.Issues {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, LongestLook/3)
	defer cancel()
	list, more, err := s.forge.OpenIssues(ctx, access, p.Repository, mostIssues)
	if errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrForbidden) { // the person may not see them
		return nil
	} else if err != nil {
		p.NoIssues = true
		return err
	}
	given, err := s.tasks.In(ctx, p.ID)
	if err == nil {
		err = s.asSeen(ctx, access, p.Repository, given)
	}
	if err != nil {
		p.NoIssues = true
		return err
	}
	for _, i := range list {
		one := issue{Issue: i}
		one.Title = title(i.Title)
		one.tell(given)
		p.ToDo = append(p.ToDo, one)
	}
	slices.SortStableFunc(p.ToDo, func(a, b issue) int { return min(len(b.Agents), 1) - min(len(a.Agents), 1) })
	p.MoreIssues = more || len(p.ToDo) > shownIssues
	p.ToDo = p.ToDo[:min(len(p.ToDo), shownIssues)]
	return nil
}

// Gives says that this person can give issues to agents.
func (p *repositoryPage) Gives() bool { return p.Permissions.Push && tasks.Usable(p.Repository) }

// Going says that agents can work on it now.
func (p *taskPage) Going() bool { return p.Task != nil && p.Task.Open() && p.Issue.State == "open" }

// Away says that an agent has lost its access to the repository.
func (p *taskPage) Away(agent int64) bool {
	return !slices.ContainsFunc(p.Choices, func(c choice) bool { return c.ID == agent })
}

// May says that this person can give it to agents.
func (p *taskPage) May() bool { return p.Permissions.Push && p.Usable && p.Issue.State == "open" }

// Meets counts the files in which proposals don't go together.
func (g group) Meets() (n int) {
	for _, f := range g.Files {
		if f.Meet {
			n++
		}
	}
	return n
}

// refusal says why something wasn't done, and what somebody can do about it. It returns nothing if the whole page has failed.
func refusal(err error) string {
	var known objection
	if errors.Is(err, forge.ErrConsent) {
		return ""
	} else if errors.As(err, &known) {
		return string(known)
	}
	for _, known := range []struct {
		err  error
		text string
	}{
		{tasks.ErrNoTask, "There is no such task or proposal any more."},
		{tasks.ErrEnded, "The issue is closed. Open it again first."},
		{tasks.ErrChanged, "The issue has changed since you loaded the page. Read it again, then give it to agents."},
		{tasks.ErrTooLong, "The text of the issue is too long for agents. Shorten it in the forge."},
		{tasks.ErrAgents, "Choose one to five agents that may work here. Those that have proposed something stay, and count too."},
		{tasks.ErrNoPulls, "This repository can't have pull requests at the moment, so agents couldn't propose anything."},
		{tasks.ErrDecided, "Somebody has already merged or closed this proposal."},
		{tasks.ErrStale, "Something has changed since you loaded the page: the proposal, the branch that it is for, or what people say about it. Look at it again, then merge it."},
		{tasks.ErrApprovals, "Too few people have approved exactly this commit. They can do that in the pull request."},
		{tasks.ErrNoAnswer, "The forge didn't say whether it has merged this. Look at the pull request before you try again."},
		{forge.ErrConflict, "The proposal doesn't fit onto the branch, or one of them has just changed."},
		{forge.ErrForbidden, "Only people who may write to this repository can do that."},
	} {
		if errors.Is(err, known.err) {
			return known.text
		}
	}
	var refused *forge.Refused
	if !errors.As(err, &refused) {
		return ""
	}
	for part, text := range map[string]string{
		"not allowed to merge PR":    "The rules of this branch don't let you merge into it.",
		"Work in progress":           "The proposal is still a draft.",
		"try again later":            "The forge is still checking the proposal, or it doesn't fit onto the branch. Try again in a moment.",
		"enough approvals":           "Too few people have approved it. They can do that in the pull request.",
		"required status checks":     "A check that this branch needs hasn't passed.",
		"requested changes":          "Somebody has asked for changes first, in the pull request.",
		"official review requests":   "Somebody still has to review it, in the pull request.",
		"behind the base branch":     "What is new on the branch has to be in the proposal first.",
		"protected files":            "It changes files that are protected.",
		"not an allowed merge style": "The repository doesn't allow its usual way of merging. An administrator can change that in the forge.",
		"requires signed commits":    "The branch needs signed commits, and the forge couldn't sign this one.",
	} {
		if strings.Contains(refused.Why, part) {
			return text
		}
	}
	return "The forge doesn't merge this now. The pull request may say why."
}
