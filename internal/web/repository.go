package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tracks"
)

// One page takes many questions to the forge, and others decide how long the answers take. So there are limits.
const (
	mostBranches  = 50 // that Giteon hears of, those that changed last
	mostWork      = 10 // that it shows
	commitsOfMain = 40
	commitsOfWork = 20
	latest        = 8 // commits of the main line in the list

	atOnce                = 4 // questions for one page
	pagesAtOnce, pagesOne = 16, 3
)

// LongestLook is for everything about one page after the first answers. What comes later is missing. What others can make
// slow for the forge gets only a part of it, so that something is left for the rest. A page waits in line for as long at
// most. It is a variable for tests.
var LongestLook = 6 * time.Second

// LongestAnswer is for all of a request, also if it sends a form first. After 30 seconds, the connection ends without a page.
var LongestAnswer = 25 * time.Second

type repositoryPage struct {
	forge.Repository
	Agents      []agents.Access // that may work here
	Work        []*work         // open, the last changed first
	More        bool            // there may be more of that
	Missing     int             // so many couldn't be read
	Blind       bool            // the person may not see the pull requests
	NoBranches  bool            // the list of them couldn't be read
	NoPulls     bool            // the same for pull requests
	Unsure      bool            // some of the work may be merged
	TitlesOnly  bool            // of the pull requests, because the forge took too long
	Wide, Small tracks.Picture
	Latest      []forge.Commit // of the main line, if it could be read
	Commits     int            // in all
	ToDo        []issue        // open, those that agents work on first
	MoreIssues  bool
	NoIssues    bool // they couldn't be read
}

// work is a branch or a pull request that isn't merged.
type work struct {
	Key     string // names it in the picture, if it is there
	Branch  string
	Copy    bool   // the branch is in somebody's copy of the repository
	Agent   string // that may work here now, and whose branch this is by its name
	Title   string
	Author  string // of the last commit. Anybody can write any name there
	Pull    *forge.OpenPull
	Compare string // where a person can open a pull request
	Into    string
	Gone    bool // somebody has deleted that branch
	Commits int
	Behind  int  // so many commits of Into are missing in it
	Counted bool // both could be read

	head, base string
	list       []forge.Commit
	missing    bool
	unsure     bool // it may be merged
}

// looks counts the pages about repositories that are in the making, for all people and for each. A free place goes to whoever
// has the fewest of them, and then to whoever came first. Otherwise, some would wait for so long that they get no page, only
// because others were luckier or have opened many.
type looks struct {
	most, mostOne int

	mu      sync.Mutex
	all     int
	of      map[int64]int
	waiting []*look
}

type look struct {
	person int64
	begins chan struct{} // closed when it does
}

func newLooks(most, mostOne int) *looks {
	return &looks{most: most, mostOne: mostOne, of: map[int64]int{}}
}

// begin waits for a place, until ctx ends.
func (l *looks) begin(ctx context.Context, person int64) (end func(), ok bool) {
	one := &look{person, make(chan struct{})}
	l.mu.Lock()
	l.waiting = append(l.waiting, one)
	l.next()
	l.mu.Unlock()
	select {
	case <-one.begins:
		return func() { l.end(person) }, true
	case <-ctx.Done():
	}
	l.mu.Lock()
	i := slices.Index(l.waiting, one)
	if i >= 0 {
		l.waiting = slices.Delete(l.waiting, i, i+1)
	}
	l.mu.Unlock()
	if i < 0 { // it came at the same moment
		l.end(person)
	}
	return nil, false
}

func (l *looks) end(person int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.all, l.of[person] = l.all-1, l.of[person]-1; l.of[person] == 0 {
		delete(l.of, person)
	}
	l.next()
}

// next lets all begin that can.
func (l *looks) next() {
	for l.all < l.most && len(l.waiting) > 0 {
		first := 0
		for i, one := range l.waiting {
			if l.of[one.person] < l.of[l.waiting[first].person] {
				first = i
			}
		}
		one := l.waiting[first]
		if l.of[one.person] >= l.mostOne {
			return
		}
		l.waiting = slices.Delete(l.waiting, first, first+1)
		l.all, l.of[one.person] = l.all+1, l.of[one.person]+1
		close(one.begins)
	}
}

var errBusy = errors.New("too many pages about repositories at once")

// Who reads nothing of a long page can have others up to these limits. The last one is for everybody. With it, Giteon needs
// up to 500 MB when many open long pages at the same moment, so it has to have 512 MB, and GOMEMLIMIT below that.
const mostUnread, mostUnreadOfOne, mostUnreadEver = 64 << 20, 16 << 20, 96 << 20

// unread counts the bytes that Giteon keeps because people read them slowly. They have no place in the line any more, so nobody waits for them.
type unread struct {
	mu  sync.Mutex
	all int
	of  map[int64]int
}

func newUnread() *unread { return &unread{of: map[int64]int{}} }

// add says why there is no room for more of it. A third of the room is only for who has nothing there, so somebody with many pages can't shut
// others out. Many people can, as long as they read nothing.
func (u *unread) add(person int64, size int) (read func(), full string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if before := u.of[person]; before > 0 && (before+size > mostUnreadOfOne || u.all+size > mostUnread) {
		return nil, "Others that you have opened are still on their way to you."
	} else if u.all+size > mostUnreadEver {
		return nil, "Long ones are still on their way to many others."
	}
	u.all, u.of[person] = u.all+size, u.of[person]+size
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.all, u.of[person] = u.all-size, u.of[person]-size; u.of[person] == 0 {
			delete(u.of, person)
		}
	}, ""
}

// wait does something about a repository, for which somebody may have to wait in this line.
func (s *site) wait(r *http.Request, line *looks, longest time.Duration, do func(ctx context.Context, access string, user forge.User) error) error {
	return s.auth.Do(r, func(ctx context.Context, access string) error {
		user, err := s.forge.User(ctx, access)
		if err != nil {
			return err
		}
		wait, cancel := context.WithTimeout(ctx, longest) // people open several pages at once
		defer cancel()
		end, ok := line.begin(wait, user.ID)
		if !ok {
			return errBusy
		}
		defer end()
		return do(ctx, access, user)
	})
}

// look shows a page about a repository. After signing in, people get to what they wanted.
func (s *site) look(w http.ResponseWriter, r *http.Request, wanted string, do func(ctx context.Context, access string, user forge.User, c *content) error) {
	ctx, cancel := context.WithTimeout(r.Context(), LongestAnswer)
	defer cancel()
	r = r.WithContext(ctx)
	c := content{Forge: s.publicURL, status: http.StatusOK}
	var made []byte
	var person int64
	err := s.wait(r, s.looks, LongestLook, func(ctx context.Context, access string, user forge.User) (err error) {
		c.Person, person = user.Login, user.ID
		if err = do(ctx, access, user, &c); err != nil || c.to != "" {
			return err
		}
		made, err = s.make(c)
		return err
	})
	switch {
	case err == nil && c.to != "":
		http.Redirect(w, r, c.to, http.StatusSeeOther)
	case err == nil:
		read, full := s.unread.add(person, len(made))
		if full != "" {
			if c.ended != "" { // no other page says it
				full = c.ended + " " + full
			}
			s.tooMany(w, r, wanted, full)
			return
		}
		defer read()
		s.send(w, c.status, made)
	case c.ended != "": // only this page can say what has become of the form
		s.log.WarnContext(ctx, "the page after a form failed", "error", err)
		s.show(w, r, c.status, content{Title: "The page isn't there", Text: c.ended, Link: repositories + wanted, Action: "See the page"})
	case errors.Is(err, forge.ErrSignedOut):
		s.signInFor(w, r, wanted)
	case errors.Is(err, forge.ErrNotFound):
		s.notFound(w, r)
	case errors.Is(err, errBusy):
		s.tooMany(w, r, wanted, "Giteon is still putting others together.")
	default:
		s.fail(w, r, err)
	}
}

// tooMany leads to the same page again. Nobody counts this one, so it has to be short.
func (s *site) tooMany(w http.ResponseWriter, r *http.Request, wanted, why string) {
	w.Header().Set("Retry-After", "5")
	c := content{Title: "Too many pages at once", Text: why + " Wait a moment.", Link: repositories + wanted, Action: "Try again"}
	if len(c.Link) > longestAgain {
		c.Link, c.Action = "/", "Go to your repositories"
	}
	s.show(w, r, http.StatusTooManyRequests, c)
}

const longestAgain = 2000 // bytes of an address

func (s *site) repository(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.notFound(w, r)
		return
	}
	s.look(w, r, strconv.FormatInt(id, 10), func(ctx context.Context, access string, _ forge.User, c *content) error {
		p := &repositoryPage{}
		if p.Repository, err = s.forge.Repository(ctx, access, id); err != nil {
			return err
		}
		c.Title, c.Repository = p.FullName, p
		if !p.Permissions.Pull { // they may see only the issues, for example
			return nil
		}
		if !p.Archived { // nobody can write there
			if p.Agents, _, err = s.workers(ctx, access, p.Repository); err != nil {
				return err
			}
		}
		if p.Empty {
			return nil
		}
		return s.readWork(ctx, access, p)
	})
}

// workers returns the agents that may work in a repository, and the names of the people who may write there. An agent can
// do what its owner may, and that can change.
func (s *site) workers(ctx context.Context, access string, r forge.Repository) (list []agents.Access, writers map[int64]string, err error) {
	if list, err = s.agents.In(ctx, r.ID); err != nil || len(list) == 0 {
		return nil, nil, err
	}
	if writers, err = s.forge.Writers(ctx, access, r); err != nil {
		return nil, nil, err
	}
	return slices.DeleteFunc(list, func(a agents.Access) bool { return writers[a.Agent.Owner] == "" }), writers, nil
}

// each calls do for 0 to n-1, a few at once.
func each(n int, do func(i int)) {
	var wait sync.WaitGroup
	places := make(chan struct{}, atOnce)
	for i := range n {
		places <- struct{}{}
		wait.Go(func() {
			defer func() { <-places }()
			do(i)
		})
	}
	wait.Wait()
}

// readWork finds out what is open in a repository, and what was merged last. Whoever may open a pull request decides
// what the forge has to read for that. So one thing that can't be read is only missing, and doesn't end the page.
func (s *site) readWork(ctx context.Context, access string, p *repositoryPage) error {
	ctx, cancel := context.WithTimeout(ctx, LongestLook)
	defer cancel()
	var (
		branches []forge.Branch
		pulls    []forge.OpenPull
		main     []forge.Commit
		all      int // branches
		asked    int // pull requests
		errs     [3]error
	)
	each(3, func(i int) {
		switch i {
		case 1:
			pulls, p.Missing, asked, errs[2] = s.pulls(ctx, access, p)
			return
		case 2:
			if err := s.readIssues(ctx, access, p); err != nil { // the rest of the page doesn't need them
				s.log.WarnContext(ctx, "issues are missing on a page", "error", err)
			}
			return
		}
		quick, cancel := context.WithTimeout(ctx, LongestLook/3)
		defer cancel()
		branches, all, errs[1] = s.forge.Branches(quick, access, p.Repository, mostBranches)
		tip := "refs/heads/" + p.DefaultBranch
		if i := slices.IndexFunc(branches, func(b forge.Branch) bool { return b.Name == p.DefaultBranch }); i >= 0 {
			tip = branches[i].Commit.ID // then Giteon may know the rest already
		}
		main, p.Commits, errs[0] = s.commits(ctx, access, p.Repository, tip, "", commitsOfMain)
	})
	if errors.Is(errs[2], forge.ErrNotFound) {
		p.Blind, p.PullRequests, errs[2] = true, false, nil
	}
	for _, err := range errs {
		if errors.Is(err, forge.ErrSignedOut) || errs[0] != nil && errs[1] != nil && errs[2] != nil {
			return err
		}
	}
	p.More, p.NoBranches, p.NoPulls = all > len(branches) || asked > len(pulls)+p.Missing, errs[1] != nil, errs[2] != nil

	base := "refs/heads/" + p.DefaultBranch
	if len(main) > 0 {
		base = main[0].ID
	}
	// Only the forge knows which branches are merged. So Giteon asks about the first ones, and about others only as long as
	// that isn't enough to show.
	for list := gather(p, branches, pulls, base); len(list) > 0; {
		if len(p.Work) >= mostWork {
			p.More = true
			break
		}
		some := list[:min(len(list), max(atOnce, mostWork-len(p.Work)))]
		list = list[len(some):]
		each(len(some), func(i int) { s.read(ctx, access, p, some[i]) })
		p.Work = append(p.Work, p.drop(some)...)
	}
	if len(p.Work) > mostWork {
		p.More, p.Work = true, p.Work[:mostWork]
	}
	p.Unsure = slices.ContainsFunc(p.Work, func(one *work) bool { return one.unsure })
	p.describe(main)
	return nil
}

// pulls reads the open pull requests: first their titles, and then what each asks for. If one of them keeps the forge busy,
// its title has to do.
func (s *site) pulls(ctx context.Context, access string, p *repositoryPage) (list []forge.OpenPull, skipped, total int, err error) {
	ctx, cancel := context.WithTimeout(ctx, LongestLook/3)
	defer cancel()
	list, skipped, total, err = s.forge.OpenPulls(ctx, access, p.Repository, mostWork)
	unread := make([]bool, len(list))
	each(len(list), func(i int) {
		work, err := s.asked(ctx, access, p.Repository, list[i])
		if list[i].Work = work; err != nil {
			unread[i] = true
		}
	})
	p.TitlesOnly = slices.Contains(unread, true)
	return list, skipped, total, err
}

// drop leaves out the branches without anything new, and counts those that couldn't be read.
func (p *repositoryPage) drop(list []*work) []*work {
	return slices.DeleteFunc(list, func(one *work) bool {
		if one.missing {
			p.Missing++
		}
		return one.missing || one.Pull == nil && one.Commits == 0
	})
}

// gather puts branches and pull requests together, in the order in which the page shows them. A pull request can come from
// a branch here or in a copy.
func gather(p *repositoryPage, branches []forge.Branch, pulls []forge.OpenPull, main string) (list []*work) {
	from, tips := map[string]*work{}, map[string]string{p.DefaultBranch: main}
	for _, b := range branches {
		tips[b.Name] = b.Commit.ID
		if b.Name == p.DefaultBranch {
			continue
		}
		one := &work{Branch: b.Name, Into: p.DefaultBranch, head: b.Commit.ID, base: main}
		one.Compare = p.HTMLURL + "/compare/" + escaped(p.DefaultBranch) + "..." + escaped(b.Name)
		from[b.Name] = one
		list = append(list, one)
	}
	for _, pull := range pulls {
		head, base := pull.Work.Head, pull.Work.Base
		one := from[head.Ref]
		if head.Repository != p.ID || one == nil || one.Pull != nil {
			one = &work{Branch: head.Ref, Copy: head.Ref != "" && head.Repository != p.ID, head: head.ID}
			list = append(list, one)
		}
		// What the list of branches says is newer than what Giteon remembers of the pull request.
		one.Pull, one.Into, one.base, one.Gone = &pull, base.Ref, cmp.Or(tips[base.Ref], base.ID, main), base.ID == ""
	}
	// The forge knows when a pull request changed. The date of a commit is what somebody wrote there, so it can't be what
	// hides them. The branches stay as the forge sorts them, the last commit first.
	slices.SortStableFunc(list, func(a, b *work) int {
		switch {
		case a.Pull != nil && b.Pull != nil:
			return b.Pull.UpdatedAt.Compare(a.Pull.UpdatedAt)
		case a.Pull != nil:
			return -1
		case b.Pull != nil:
			return 1
		}
		return 0
	})
	return list
}

// read finds out what a branch or a pull request has that isn't merged.
func (s *site) read(ctx context.Context, access string, p *repositoryPage, one *work) {
	if one.head == "" { // the branch of a pull request that is gone
		return
	}
	list, n, err := s.commits(ctx, access, p.Repository, one.head, one.base, commitsOfWork)
	if err != nil && !errors.Is(err, forge.ErrTooLarge) {
		// If the main line is there, somebody has just deleted this branch.
		one.missing = one.Pull == nil && (!errors.Is(err, forge.ErrNotFound) || p.Commits == 0)
		return
	}
	one.list, one.Commits = list, n
	if one.Pull == nil && n > 0 && p.PullRequests { // the commits don't show a squash or a rebase
		quick, cancel := context.WithTimeout(ctx, LongestLook/6)
		merged, err := s.merged(quick, access, p, one)
		cancel()
		if one.unsure = err != nil; merged {
			one.Commits = 0
		}
	}
	if one.Pull == nil && one.Commits == 0 {
		return
	}
	if one.Gone {
		one.Counted = true
		return
	}
	_, one.Behind, err = s.commits(ctx, access, p.Repository, one.base, one.head, 1)
	one.Counted = err == nil || errors.Is(err, forge.ErrTooLarge)
}

func escaped(branch string) string {
	parts := strings.Split(branch, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// describe fills in what the commits tell, and draws everything.
func (p *repositoryPage) describe(main []forge.Commit) {
	var dots []tracks.Commit // parents before their children, as the drawing needs them
	byID := map[string]forge.Commit{}
	add := func(list []forge.Commit) {
		for _, c := range slices.Backward(list) {
			if _, found := byID[c.ID]; found {
				continue
			}
			byID[c.ID] = c
			d := tracks.Commit{ID: c.ID, At: c.Content.Committer.Date, Lines: 60} // unknown, so all dots have one size
			for _, parent := range c.Parents {
				d.Parents = append(d.Parents, parent.ID)
			}
			dots = append(dots, d)
		}
	}
	add(main)
	head := ""
	if len(main) > 0 {
		head = main[0].ID
	}
	for id := head; len(p.Latest) < latest; {
		c, found := byID[id]
		if !found {
			break
		}
		p.Latest = append(p.Latest, c)
		if len(c.Parents) == 0 {
			break
		}
		id = c.Parents[0].ID
	}
	var open []tracks.Line
	for _, one := range p.Work {
		if parts := strings.SplitN(one.Branch, "/", 3); !one.Copy && len(parts) == 3 && parts[0] == "agents" {
			if slices.ContainsFunc(p.Agents, func(a agents.Access) bool { return a.Agent.Name == parts[1] }) {
				one.Agent = parts[1]
			}
		}
		if len(one.list) > 0 {
			one.Title, one.Author = one.list[0].Subject(), one.list[0].Content.Author.Name
			if head != "" {
				one.Key = string(rune('A' + len(open)))
				line := tracks.Line{Key: one.Key, Active: one.Agent != ""}
				for _, c := range slices.Backward(one.list) {
					line.Commits = append(line.Commits, c.ID)
				}
				if oldest := one.list[len(one.list)-1]; len(oldest.Parents) > 0 {
					line.From = oldest.Parents[0].ID
				}
				add(one.list)
				open = append(open, line)
			}
		}
		if one.Pull != nil {
			one.Title = one.Pull.Title
		}
		one.Title = cmp.Or(one.Title, one.Branch)
	}
	if head != "" {
		lines := append(tracks.Merged(head, dots), open...)
		p.Wide = tracks.Draw(head, dots, lines, tracks.Size{Width: 1300, Height: 300, Scale: 1})
		p.Small = tracks.Draw(head, dots, lines, tracks.Size{Width: 350, Height: 240, Scale: .62})
	}
}

// Here names the part of the repository that the page shows, and this is its first one.
func (*repositoryPage) Here() string { return "" }

// Nothing says that Giteon has seen everything, and nothing is open.
func (p *repositoryPage) Nothing() bool {
	return len(p.Work) == 0 && !p.More && !p.Blind && !p.NoBranches && !p.NoPulls && p.Missing == 0 && len(p.Latest) > 0
}

// Titles says that only the titles of some pull requests are here.
func (p *repositoryPage) Titles() bool {
	return p.TitlesOnly && slices.ContainsFunc(p.Work, func(w *work) bool { return w.Pull != nil })
}

// Lettered says that some of the work is in the picture.
func (p *repositoryPage) Lettered() bool {
	return slices.ContainsFunc(p.Work, func(w *work) bool { return w.Key != "" })
}

// History is where the forge shows the commits of the main line.
func (p *repositoryPage) History() string {
	return p.HTMLURL + "/commits/branch/" + escaped(p.DefaultBranch)
}

// First is what fills an empty repository.
func (p *repositoryPage) First() string {
	return "git remote add origin " + quoted(p.CloneURL) + "\ngit push -u origin " + quoted("HEAD:"+p.DefaultBranch)
}

// Clone is the command that gets a copy.
func (p *repositoryPage) Clone() string { return "git clone " + quoted(p.CloneURL) }

var plain = regexp.MustCompile(`^[A-Za-z0-9._/:@-]+$`)

// quoted makes one word of a text for a shell. The names of branches can contain commands, and people copy them from here.
func quoted(text string) string {
	if plain.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}
