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
	mostBranches, mostPulls = 50, 20 // that Giteon hears of, those that changed last
	mostWork                = 10     // that it shows
	commitsOfMain           = 40
	commitsOfWork           = 20
	latest                  = 8 // commits of the main line in the list

	atOnce                = 4 // questions for one page
	pagesAtOnce, pagesOne = 16, 3
)

// LongestLook is for everything about one page after the first answers. What comes later is missing. What others can make
// slow for the forge gets only a part of it, so that something is left for the rest. It is a variable for tests.
var LongestLook = 6 * time.Second

type repositoryPage struct {
	forge.Repository
	Agents      []agents.Access // that may work here
	Work        []*work         // open, the last changed first
	More        bool            // there may be more of that
	Missing     int             // so many couldn't be read
	Blind       bool            // the person may not see the pull requests
	NoBranches  bool            // the list of them couldn't be read
	NoPulls     bool            // the same for pull requests
	TitlesOnly  bool            // of the pull requests, because the forge took too long
	Wide, Small tracks.Picture
	Latest      []forge.Commit // of the main line, if it could be read
	Commits     int            // in all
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
	At      time.Time

	head, base string
	list       []forge.Commit
	missing    bool
}

// looks counts the pages about repositories that are in the making, for all people and for each.
type looks struct {
	mu    sync.Mutex
	all   int
	of    map[int64]int
	ended chan struct{} // closed when one of them ends
}

func newLooks() *looks { return &looks{of: map[int64]int{}, ended: make(chan struct{})} }

// begin waits for a place, until ctx ends.
func (l *looks) begin(ctx context.Context, person int64) (end func(), ok bool) {
	for {
		l.mu.Lock()
		if l.all < pagesAtOnce && l.of[person] < pagesOne {
			l.all, l.of[person] = l.all+1, l.of[person]+1
			l.mu.Unlock()
			return func() { l.end(person) }, true
		}
		ended := l.ended
		l.mu.Unlock()
		select {
		case <-ended:
		case <-ctx.Done():
			return nil, false
		}
	}
}

func (l *looks) end(person int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.all, l.of[person] = l.all-1, l.of[person]-1; l.of[person] == 0 {
		delete(l.of, person)
	}
	close(l.ended)
	l.ended = make(chan struct{})
}

var errBusy = errors.New("too many pages about repositories at once")

func (s *site) repository(w http.ResponseWriter, r *http.Request) {
	c := content{Forge: s.publicURL}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.notFound(w)
		return
	}
	err = s.auth.Do(r, func(ctx context.Context, access string) error {
		user, err := s.forge.User(ctx, access)
		if err != nil {
			return err
		}
		c.Person = user.Login
		wait, cancel := context.WithTimeout(ctx, LongestLook/3) // people open several pages at once
		defer cancel()
		end, ok := s.looks.begin(wait, user.ID)
		if !ok {
			return errBusy
		}
		defer end()
		p := &repositoryPage{}
		if p.Repository, err = s.forge.Repository(ctx, access, id); err != nil {
			return err
		}
		c.Title, c.Repository = p.FullName, p
		if !p.Permissions.Pull { // they may see only the issues, for example
			return nil
		}
		if !p.Archived { // nobody can write there
			if p.Agents, err = s.agents.In(ctx, id); err != nil {
				return err
			}
		}
		if len(p.Agents) > 0 { // an agent can do what its owner may, and that can change
			writers, err := s.forge.Writers(ctx, access, p.Repository)
			if err != nil {
				return err
			}
			p.Agents = slices.DeleteFunc(p.Agents, func(a agents.Access) bool { return writers[a.Agent.Owner] == "" })
		}
		if p.Empty {
			return nil
		}
		return s.readWork(ctx, access, p)
	})
	switch {
	case errors.Is(err, forge.ErrSignedOut):
		s.signInFor(w, r, id)
	case errors.Is(err, forge.ErrNotFound):
		s.notFound(w)
	case errors.Is(err, errBusy):
		w.Header().Set("Retry-After", "5")
		s.show(w, http.StatusTooManyRequests, content{Title: "Too many pages at once",
			Text: "Giteon is still putting others together. Wait a moment.", Link: r.URL.Path, Action: "Try again"})
	case err != nil:
		s.fail(w, r, err)
	default:
		s.show(w, http.StatusOK, c)
	}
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
		errs     [3]error
	)
	each(3, func(i int) {
		switch i {
		case 0:
			main, p.Commits, errs[i] = s.forge.Commits(ctx, access, p.Repository, "refs/heads/"+p.DefaultBranch, "", commitsOfMain)
		case 1:
			branches, all, errs[i] = s.forge.Branches(ctx, access, p.Repository, mostBranches)
		case 2:
			pulls, p.Missing, errs[i] = s.pulls(ctx, access, p)
		}
	})
	if errors.Is(errs[2], forge.ErrNotFound) {
		p.Blind, p.PullRequests, errs[2] = true, false, nil
	}
	for _, err := range errs {
		if errors.Is(err, forge.ErrSignedOut) || errs[0] != nil && errs[1] != nil && errs[2] != nil {
			return err
		}
	}
	p.More, p.NoBranches, p.NoPulls = all > len(branches), errs[1] != nil, errs[2] != nil

	base := "refs/heads/" + p.DefaultBranch
	if len(main) > 0 {
		base = main[0].ID
	}
	list := gather(p, branches, pulls, base)
	each(len(list), func(i int) {
		if one := list[i]; one.Pull == nil {
			s.count(ctx, access, p, one)
		}
	})
	list = p.drop(list)
	slices.SortStableFunc(list, func(a, b *work) int {
		// The forge knows when a pull request changed. The date of a commit is what somebody wrote there, so it can't
		// be what hides them.
		if a.Pull != nil && b.Pull == nil {
			return -1
		} else if a.Pull == nil && b.Pull != nil {
			return 1
		}
		return b.At.Compare(a.At)
	})
	for tries := 0; tries < 2 && len(list) > 0 && len(p.Work) < mostWork; tries++ {
		some := list[:min(len(list), mostWork)]
		list = list[len(some):]
		quick, cancel := context.WithTimeout(ctx, LongestLook/6)
		each(len(some), func(i int) { s.squashed(quick, access, p, some[i]) })
		cancel()
		p.Work = append(p.Work, p.drop(some)...)
	}
	if p.More = p.More || len(list) > 0 || len(p.Work) > mostWork; len(p.Work) > mostWork {
		p.Work = p.Work[:mostWork]
	}
	each(len(p.Work), func(i int) { s.readCommits(ctx, access, p, p.Work[i]) })
	p.describe(main)
	return nil
}

// pulls reads the open pull requests. If one of them keeps the forge busy, the titles have to do.
func (s *site) pulls(ctx context.Context, access string, p *repositoryPage) (list []forge.OpenPull, skipped int, err error) {
	quick, cancel := context.WithTimeout(ctx, LongestLook/3)
	defer cancel()
	list, skipped, err = s.forge.OpenPulls(quick, access, p.Repository, mostPulls)
	if !errors.Is(err, forge.ErrUnavailable) {
		return list, skipped, err
	}
	p.TitlesOnly = true
	return s.forge.OpenPullTitles(ctx, access, p.Repository, mostPulls)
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

// gather puts branches and pull requests together. A pull request can come from a branch here or in a copy.
func gather(p *repositoryPage, branches []forge.Branch, pulls []forge.OpenPull, main string) (list []*work) {
	from := map[string]*work{}
	for _, b := range branches {
		if b.Name == p.DefaultBranch {
			continue
		}
		one := &work{Branch: b.Name, Into: p.DefaultBranch, At: b.Commit.Date, head: b.Commit.ID, base: main}
		one.Compare = p.HTMLURL + "/compare/" + escaped(p.DefaultBranch) + "..." + escaped(b.Name)
		from[b.Name] = one
		list = append(list, one)
	}
	for _, pull := range pulls {
		one := from[pull.Head.Ref]
		if pull.Head.Repository != p.ID || one == nil || one.Pull != nil {
			one = &work{Branch: pull.Head.Ref, Copy: pull.Head.Ref != "" && pull.Head.Repository != p.ID}
			list = append(list, one)
		}
		one.Pull, one.At, one.Into, one.head, one.base = &pull, pull.UpdatedAt, pull.Base.Ref, pull.Head.ID, cmp.Or(pull.Base.ID, main)
		one.Gone = pull.Base.ID == ""
	}
	return list
}

// count finds out how many commits a branch has that aren't merged.
func (s *site) count(ctx context.Context, access string, p *repositoryPage, one *work) {
	last, n, err := s.forge.Commits(ctx, access, p.Repository, one.head, one.base, 1)
	if err != nil && !errors.Is(err, forge.ErrTooLarge) {
		// If the main line is there, somebody has just deleted this branch.
		one.missing = !errors.Is(err, forge.ErrNotFound) || p.Commits == 0
		return
	}
	if one.Commits = n; len(last) > 0 {
		one.At = last[0].Content.Committer.Date // the forge says when the author began, which can be long ago
	}
}

// squashed finds out whether a pull request has merged a branch as one commit, or as copies of its commits.
func (s *site) squashed(ctx context.Context, access string, p *repositoryPage, one *work) {
	if one.Pull != nil || p.Blind {
		return
	}
	if merged, err := s.forge.Merged(ctx, access, p.Repository, p.DefaultBranch, one.Branch, one.head); err != nil {
		one.missing = true
	} else if merged {
		one.Commits = 0
	}
}

func (s *site) readCommits(ctx context.Context, access string, p *repositoryPage, one *work) {
	if one.head == "" { // the branch of a pull request that is gone
		return
	}
	list, n, err := s.forge.Commits(ctx, access, p.Repository, one.head, one.base, commitsOfWork)
	if err != nil && !errors.Is(err, forge.ErrTooLarge) {
		return
	}
	if one.list, one.Commits = list, n; one.Gone {
		one.Counted = true
		return
	}
	_, one.Behind, err = s.forge.Commits(ctx, access, p.Repository, one.base, one.head, 1)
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

// Nothing says that Giteon has seen everything, and nothing is open.
func (p *repositoryPage) Nothing() bool {
	return len(p.Work) == 0 && !p.More && !p.Blind && !p.NoBranches && !p.NoPulls && p.Missing == 0 && len(p.Latest) > 0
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
