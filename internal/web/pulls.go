package web

import (
	"cmp"
	"context"
	"errors"
	"html"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

const (
	mostSaid  = 100     // comments and reviews, the last ones
	mostWords = 4 << 20 // bytes of HTML in all of them
)

// space is what is left on a page for what people have written.
type space struct {
	read int // bytes that Giteon reads as Markdown. What comes then is there as somebody has written it
	made int // and bytes of HTML that it writes. What doesn't fit is only in the forge
}

// pullPage is about a pull request: what it changes, what people say about it, and the form that merges it. Where its texts and files lead,
// it is the page of its last commit.
type pullPage struct {
	codePage
	Look    tasks.Look
	Issue   forge.Issue // the same for the forge, which knows this even if it can't read what changes
	Title   string
	Unseen  bool // the title has characters that nobody would see
	Text    words
	Unread  bool
	Problem string // what was wrong with the form

	By  string // the agent that proposes it, if one does
	For int64  // the issue for which it does

	Said    []said
	Earlier int  // that aren't here
	Silent  bool // some of it couldn't be read
}

// words are what somebody has written to others.
type words struct {
	Prose   *prose
	Written string        // where the text is as somebody has written it
	Plain   template.HTML // the same here, if there is no page of it
	Unseen  bool
	Cut     bool
	Long    bool // there is no room for it
}

// said is a comment or a review.
type said struct {
	By, Does string
	At       time.Time
	Later    bool // somebody has changed it since
	Before   bool // it is about an earlier commit
	Lines    int  // comments on single lines
	Address  string
	Text     words
}

func (s *site) registerPulls(mux *http.ServeMux) {
	const page = "/repositories/{id}/pulls/{number}"
	mux.HandleFunc("GET "+page, func(w http.ResponseWriter, r *http.Request) { s.pull(w, r, false) })
	mux.HandleFunc("POST "+page+"/merge", func(w http.ResponseWriter, r *http.Request) { s.pull(w, r, true) })
}

func (s *site) pull(w http.ResponseWriter, r *http.Request, merge bool) {
	p := &pullPage{codePage: codePage{Here: "pull", AsText: r.FormValue("as") == "text"}}
	page := subject{part: "pulls", repository: &p.Repository, problem: &p.Problem,
		read: func(ctx context.Context, access string, number int64) error {
			return s.readPull(ctx, access, p, number)
		},
		show: func(c *content) { c.Title, c.Pull = p.Title+" · "+p.FullName, p }}
	if merge {
		page.do = func(ctx context.Context, access string, person, number int64) error {
			return s.noted(ctx, s.tasks.MergePull(ctx, access, person, p.Repository, number, r.PostFormValue("seen")))
		}
	}
	s.about(w, r, page)
}

// noted keeps in the log what the person can't do anything about.
func (s *site) noted(ctx context.Context, err error) error {
	if errors.Is(err, tasks.ErrNoAnswer) {
		s.log.ErrorContext(ctx, "merging failed", "error", err)
	}
	return err
}

func (s *site) readPull(ctx context.Context, access string, p *pullPage, number int64) (err error) {
	if p.Title = "#" + strconv.FormatInt(number, 10); !p.Permissions.Pull {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, LongestLook)
	defer cancel()
	if p.Issue, err = s.forge.PullIssue(ctx, access, p.Repository, number); err != nil {
		if p.Issue.Number == number && p.Issue.PullRequest == nil {
			return forge.ErrNotFound // it is only an issue
		}
		return err
	}
	p.Title, p.Unseen = inProse(p.Issue.Title)
	issue, by, err := s.tasks.ProposalOf(ctx, p.ID, number)
	if err != nil {
		return err
	}
	p.For, p.By = issue, by.Agent.Name
	var (
		comments []forge.Comment
		reviews  []forge.Review
		more     bool
		errs     [3]error
	)
	each(3, func(i int) {
		switch i {
		case 0:
			errs[0] = s.readWorkOf(ctx, access, p, number, by.Proposal)
		case 1:
			comments, errs[1] = s.forge.Comments(ctx, access, p.Repository, number)
		case 2:
			reviews, more, errs[2] = s.forge.Reviews(ctx, access, p.Repository, number)
		}
	})
	if slices.ContainsFunc(errs[:], func(err error) bool { return errors.Is(err, forge.ErrSignedOut) }) {
		return forge.ErrSignedOut
	}
	p.Unread, p.Silent = errs[0] != nil, more || errs[1] != nil || errs[2] != nil
	if p.Look.State != "" { // the forge has said this last, and the form is about it
		p.Title, p.Unseen = inProse(p.Look.Title)
		p.Issue.Text, p.Issue.Cut = p.Look.Text, p.Look.NotAll
	}
	p.listen(comments, reviews)
	shown := !p.Silent && p.Earlier == 0 && !slices.ContainsFunc(p.Said, func(one said) bool { return one.Text.Long })
	p.Look = s.tasks.With(p.Look, tasks.Said{Comments: comments, Reviews: reviews}, shown)
	return nil
}

// readWorkOf finds out what it changes. What is decided already doesn't change any more, so there is nothing to check then.
func (s *site) readWorkOf(ctx context.Context, access string, p *pullPage, number int64, by *tasks.Proposal) (err error) {
	p.Look, err = s.tasks.LookAt(ctx, access, p.Repository, number, by)
	if p.Open() { // later, the branch can be anywhere
		p.Commit.ID, p.At = p.Look.Head.ID, p.Look.Head.ID
	}
	if err != nil {
		return err
	}
	if p.History, p.Change = (&codeHistory{List: p.Look.Commits, All: p.Look.All}), (&codeChange{}); errors.Is(p.Look.Not, tasks.ErrUnclear) {
		p.By, p.For = p.Look.CalledBy, p.Look.CalledFor
	}
	const it = "This pull request"
	file := func(name string) string { return p.fileAt(name, p.Commit.ID) }
	if p.Open() {
		p.Change.show(p.Look.Files, p.Look.Cut, p.Look.Part, it, file)
		if p.Change.Odd && p.Look.Seen != "" { // somebody has to see all that they merge
			p.Look.Not, p.Look.Seen = tasks.ErrLong, ""
		}
		return nil
	}
	if p.Commit.ID, err = s.forge.LastOf(ctx, access, p.Repository, number); err != nil {
		return err
	}
	p.At = p.Commit.ID
	var errs [2]error
	each(2, func(i int) {
		if i == 0 {
			p.History.List, p.History.All, errs[0] = s.forge.Commits(ctx, access, p.Repository, p.Commit.ID, p.Look.Begins, forge.PageOfHistory)
			return
		}
		var (
			diff string
			cut  bool
		)
		if diff, cut, errs[1] = s.forge.Diff(ctx, access, p.Repository, number, longestDiff); errs[1] == nil {
			p.Change.read(diff, cut, it, file)
		}
	})
	return errors.Join(errs[:]...)
}

// listen puts together what people have said, in the order in which they did.
func (p *pullPage) listen(comments []forge.Comment, reviews []forge.Review) {
	type one struct {
		said
		text string
		cut  bool
	}
	var all []one
	for _, c := range comments {
		its := one{said{By: c.User.Login, Does: "wrote", At: c.At, Later: c.UpdatedAt.Sub(c.At) > time.Second, Address: c.HTMLURL}, c.Text, c.Cut}
		if c.Before != "" {
			its.By = elsewhere(c.Before)
		}
		all = append(all, its)
	}
	for _, r := range reviews {
		does := map[string]string{"APPROVED": "approves it", "REQUEST_CHANGES": "asks for changes", "COMMENT": "wrote"}[r.State]
		if does == "" || r.State == "COMMENT" && r.Text == "" && r.Lines == 0 { // somebody was asked for one, or hasn't sent it
			continue
		}
		if r.Dismissed {
			does += ", which doesn't count any more"
		} else if !r.Official && r.State != "COMMENT" { // from somebody who may only read, or there is a later one
			does += ", which the forge doesn't count"
		}
		all = append(all, one{said{By: r.User.Login, Does: does, At: r.At, Before: r.Commit != "" && p.Commit.ID != "" && r.Commit != p.Commit.ID, Lines: r.Lines, Address: r.HTMLURL}, r.Text, r.Cut})
	}
	slices.SortStableFunc(all, func(a, b one) int { return a.At.Compare(b.At) })
	p.Earlier = max(0, len(all)-mostSaid)
	all = all[p.Earlier:]
	left := space{read: longestProse, made: mostWords}
	p.Text = p.words(p.Issue.Text, p.Issue.Cut, "", &left)
	p.Said = make([]said, len(all))
	for i, one := range slices.Backward(all) { // if there is too much, the last ones are more important
		one.Text = p.words(one.text, one.cut, "s"+strconv.Itoa(i+1)+"-", &left)
		p.Said[i] = one.said
	}
}

// words makes a page of a text, as long as there is something left for that. Own keeps its anchors apart from those of others.
func (p *pullPage) words(text string, cut bool, own string, left *space) words {
	if text == "" {
		return words{}
	}
	if !p.AsText && len(text) <= left.read {
		left.read -= len(text)
		made, err := readProse(text, whereTo{link: func(to string) string { return p.leads("", to) }, picture: func(to string) string {
			if p.Commit.ID == "" {
				return ""
			}
			return p.shows("", to)
		}, own: own})
		if err == nil && len(made.HTML) <= left.made {
			left.made -= len(made.HTML)
			return words{Prose: &made, Written: p.Itself() + "?as=text", Unseen: made.Unseen, Cut: cut}
		}
	}
	shown, unseen := inProse(text)
	plain := html.EscapeString(shown)
	if len(plain) > left.made {
		return words{Long: true}
	}
	left.made -= len(plain)
	return words{Plain: template.HTML(plain), Unseen: unseen, Cut: cut}
}

// Number is what the forge calls it, for people.
func (p *pullPage) Number() string { return "#" + strconv.FormatInt(p.Issue.Number, 10) }

// Itself leads to this page.
func (p *pullPage) Itself() string {
	return p.address("pulls/"+strconv.FormatInt(p.Issue.Number, 10), "", nil)
}

func (p *pullPage) Open() bool { return cmp.Or(p.Look.State, p.Issue.State) == "open" }

// Merged is also true if Giteon couldn't read more than that.
func (p *pullPage) Merged() bool { return p.Look.Merged || p.Issue.PullRequest.Merged }

// Late says that the forge isn't done with the last push.
func (p *pullPage) Late() bool { return errors.Is(p.Look.Not, tasks.ErrLate) }

// Unclear says that nobody knows whether an agent has proposed it.
func (p *pullPage) Unclear() bool { return errors.Is(p.Look.Not, tasks.ErrUnclear) }

// Copy says that it comes from somebody's copy of the repository.
func (p *pullPage) Copy() bool { return p.Look.Head.Ref != "" && p.Look.Head.Repository != p.ID }

// Moved says that the branch that it is for has changed since the work began.
func (p *pullPage) Moved() bool { return p.Look.Base.ID != p.Look.Begins }

// Mergeable says that this person may try it, here.
func (p *pullPage) Mergeable() bool { return p.Decides() && p.Look.Seen != "" && p.Look.Fits } // which a draft never does

// Decides says that it waits for somebody like this person.
func (p *pullPage) Decides() bool { return p.Open() && !p.Unread && p.Permissions.Push && !p.Archived }

// Way says what the forge makes of its commits.
func (p *pullPage) Way() string {
	into := inLine(p.Look.Base.Ref)
	switch p.MergeStyle {
	case "squash":
		return "The forge makes one commit of all that is in it."
	case "rebase":
		return "The forge puts its commits after the last one on " + into + "."
	case "rebase-merge":
		return "The forge puts its commits after the last one on " + into + ", and adds one that says so."
	case "fast-forward-only":
		return "The commits stay as they are."
	}
	return "The forge adds a commit that says so."
}

// OnLines is how many comments there are on single lines. They are only in the forge.
func (p *pullPage) OnLines() (n int) {
	for _, one := range p.Said {
		n += one.Lines
	}
	return n
}

// Why says what keeps everybody from merging it here.
func (p *pullPage) Why() string {
	into := inLine(p.Look.Base.Ref)
	switch {
	case p.Late():
		return "The forge is still reading what somebody has pushed. Load the page again in a moment."
	case p.Look.Draft:
		return "It is still a draft."
	case !p.Look.Fits:
		return "It doesn't fit onto " + into + ", or the forge is still checking that."
	}
	switch p.Look.Not {
	case tasks.ErrNewer:
		return p.By + " has pushed something newer, and hasn't proposed it yet."
	case tasks.ErrLong:
		return "It is too long to show all of it here. Look at it and merge it in the forge."
	case tasks.ErrSaid:
		return "Giteon can't show all that people say about it, and the forge can act on that too. Read it and merge it there."
	case tasks.ErrUnseen:
		return "Git doesn't show all that changes in its files. Look at it and merge it in the forge."
	case tasks.ErrTangled:
		return "Merging it could do more than its lines say, because there are merges or many commits in it, or because of how this repository merges. " +
			"Its author can put the work onto the last commit on " + into + " as one commit. Or somebody merges it in the forge."
	}
	if p.Unclear() {
		return p.By + " is proposing this, or has tried to and the forge didn't answer. Load the page again in a minute. If it still says so then, " +
			"give the issue to agents again, and Giteon asks the forge. Or merge it in the forge."
	}
	return ""
}
