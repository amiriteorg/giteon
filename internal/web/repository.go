package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tracks"
)

// The page asks the forge several times, so there are limits.
const (
	mostBranches, mostPulls = 50, 20 // that Giteon hears of
	mostLooks, mostWork     = 20, 10 // of those, whose commits it reads, and which it shows
	commitsOfMain           = 40
	commitsOfWork           = 20
	atOnce                  = 4 // questions to the forge
	latest                  = 8 // commits of the main line in the list
)

type repositoryPage struct {
	forge.Repository
	Agents      []agents.Access
	Work        []*work // open, the last changed first
	More        bool    // there is more of that
	Wide, Small tracks.Picture
	Latest      []forge.Commit // of the main line
	Commits     int            // in all
}

// work is a branch or a pull request that isn't merged.
type work struct {
	Key           string
	Branch        string
	Copy          bool   // the branch is in somebody's copy of the repository
	Agent         string // that may work here now, and whose branch this is by its name
	Title, Author string
	Pull          *forge.OpenPull
	Compare       string // where a person can open a pull request
	Commits       int
	Added         int
	Removed       int
	Partly        bool // there are more commits than Giteon has read
	Into          string
	Behind        int // so many commits of Into are missing in it
	At            time.Time

	head, base string
	list       []forge.Commit
}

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
		p := &repositoryPage{}
		if p.Repository, err = s.forge.Repository(ctx, access, id); err != nil {
			return err
		}
		c.Title, c.Repository = p.FullName, p
		if !p.Permissions.Pull { // they may see only the issues, for example
			return nil
		}
		if p.Agents, err = s.agents.In(ctx, id); err != nil || p.Empty {
			return err
		}
		return s.readWork(ctx, access, p)
	})
	switch {
	case errors.Is(err, forge.ErrSignedOut):
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case errors.Is(err, forge.ErrNotFound):
		s.notFound(w)
	case err != nil:
		s.fail(w, r, err)
	default:
		s.show(w, http.StatusOK, c)
	}
}

// readWork finds out what is open in a repository, and what was merged last.
func (s *site) readWork(ctx context.Context, access string, p *repositoryPage) error {
	branches, all, err := s.forge.Branches(ctx, access, p.Repository, mostBranches)
	if err != nil {
		return err
	}
	pulls, open, err := s.forge.OpenPulls(ctx, access, p.Repository, mostPulls)
	if errors.Is(err, forge.ErrForbidden) { // they may see only the code
		p.PullRequests = false
	} else if err != nil {
		return err
	}
	main, _, total, err := s.forge.Commits(ctx, access, p.Repository, "refs/heads/"+p.DefaultBranch, "", commitsOfMain)
	if err != nil {
		return err
	} else if len(main) == 0 {
		return nil
	}
	p.Commits = total
	list := gather(p, branches, pulls, main[0].ID)
	p.More = all > len(branches) || open > len(pulls) || len(list) > mostLooks
	list = list[:min(len(list), mostLooks)]

	var wait sync.WaitGroup
	places, errs := make(chan struct{}, atOnce), make([]error, len(list))
	for i, one := range list {
		wait.Go(func() {
			places <- struct{}{}
			defer func() { <-places }()
			var skipped int
			one.list, skipped, one.Commits, errs[i] = s.forge.Commits(ctx, access, p.Repository, one.head, one.base, commitsOfWork)
			one.Partly = skipped > 0 || one.Commits > len(one.list)
			if errs[i] == nil && one.Commits > 0 {
				_, _, one.Behind, errs[i] = s.forge.Commits(ctx, access, p.Repository, one.base, one.head, 1)
			}
		})
	}
	wait.Wait()
	for i, one := range list {
		if errors.Is(errs[i], forge.ErrNotFound) { // somebody has just deleted it
			continue
		} else if errs[i] != nil {
			return errs[i]
		}
		if one.Commits > 0 || one.Pull != nil { // the others are merged
			p.Work = append(p.Work, one)
		}
	}
	if len(p.Work) > mostWork {
		p.Work, p.More = p.Work[:mostWork], true
	}
	p.describe(main)
	return nil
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
			one = &work{Branch: pull.Head.Ref, Copy: pull.Head.Repository != p.ID}
			list = append(list, one)
		}
		one.Pull, one.At, one.Into, one.head, one.base = &pull, pull.UpdatedAt, pull.Base.Ref, pull.Head.ID, pull.Base.ID
	}
	slices.SortStableFunc(list, func(a, b *work) int { return b.At.Compare(a.At) })
	return list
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
	seen := map[string]bool{}
	add := func(list []forge.Commit) {
		for _, c := range slices.Backward(list) {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			d := tracks.Commit{ID: c.ID, At: c.Content.Committer.Date, Lines: c.Stats.Additions + c.Stats.Deletions}
			for _, parent := range c.Parents {
				d.Parents = append(d.Parents, parent.ID)
			}
			dots = append(dots, d)
		}
	}
	add(main)
	head := main[0].ID
	byID := map[string]forge.Commit{}
	for _, c := range main {
		byID[c.ID] = c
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
	for i, one := range p.Work {
		one.Key = strconv.Itoa(i + 1)
		if parts := strings.SplitN(one.Branch, "/", 3); !one.Copy && len(parts) == 3 && parts[0] == "agents" {
			if slices.ContainsFunc(p.Agents, func(a agents.Access) bool { return a.Agent.Name == parts[1] }) {
				one.Agent = parts[1]
			}
		}
		line := tracks.Line{Key: one.Key, Active: one.Agent != ""}
		for _, c := range one.list {
			one.Added, one.Removed = one.Added+c.Stats.Additions, one.Removed+c.Stats.Deletions
			line.Commits = append(line.Commits, c.ID)
		}
		slices.Reverse(line.Commits)
		if len(one.list) > 0 {
			one.Title, one.Author = one.list[0].Subject(), one.list[0].Content.Author.Name
			if oldest := one.list[len(one.list)-1]; !one.Partly && len(oldest.Parents) > 0 {
				line.From = oldest.Parents[0].ID
			}
			add(one.list)
			open = append(open, line)
		}
		if one.Pull != nil {
			one.Title, one.Author = one.Pull.Title, one.Pull.User.Login
		}
		one.Title = cmp.Or(one.Title, one.Branch)
	}
	lines := append(tracks.Merged(head, dots), open...)
	p.Wide = tracks.Draw(head, dots, lines, tracks.Size{Width: 1300, Height: 300, Scale: 1})
	p.Small = tracks.Draw(head, dots, lines, tracks.Size{Width: 350, Height: 240, Scale: .62})
}
