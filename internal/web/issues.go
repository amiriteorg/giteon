package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

const issuesOnePage = 30

// issuePage is a list of issues or of pull requests, or the form for a new issue.
type issuePage struct {
	codePage
	Closed  bool // it is about those, and not about the open ones
	List    []issue
	All     int
	Skipped int  // about which the forge says too much
	Refused bool // the person may not see any
	Number  int  // of this page

	New     bool // there is a form
	Name    string
	Problem string
	Unsure  bool // it can be there
	talk
}

// issue is one in a list, or a pull request.
type issue struct {
	forge.Issue
	Title     string
	Agents    []string // that work on it
	Proposals int
	By        string // the agent that proposes it, if it is a pull request
}

// tell says what agents do about it.
func (i *issue) tell(all []tasks.Task) {
	for _, t := range all {
		for _, m := range t.Members {
			switch {
			case m.Proposal != nil && m.Proposal.Pull == i.Number:
				i.By = m.Agent.Name
			case t.Issue == i.Number:
				if t.Open() && i.State == "open" {
					i.Agents = append(i.Agents, m.Agent.Name)
				}
				if m.Proposal != nil {
					i.Proposals++
				}
			}
		}
	}
}

func (s *site) registerIssues(mux *http.ServeMux) {
	mux.HandleFunc("GET /repositories/{id}/issues", func(w http.ResponseWriter, r *http.Request) { s.issues(w, r, "issues") })
	mux.HandleFunc("GET /repositories/{id}/pulls", func(w http.ResponseWriter, r *http.Request) { s.issues(w, r, "pulls") })
	mux.HandleFunc("GET /repositories/{id}/issues/new", func(w http.ResponseWriter, r *http.Request) { s.newIssue(w, r, false) })
	mux.HandleFunc("POST /repositories/{id}/issues", func(w http.ResponseWriter, r *http.Request) { s.newIssue(w, r, true) })
}

// issues shows a list. Here says of what.
func (s *site) issues(w http.ResponseWriter, r *http.Request, here string) {
	query := r.URL.Query()
	number, _ := strconv.Atoi(query.Get("page"))
	p := &issuePage{codePage: codePage{Here: here}, Closed: query.Get("state") == "closed", Number: min(max(number, 1), 1_000_000)}
	part := here
	if r.URL.RawQuery != "" {
		part += "?" + r.URL.RawQuery
	}
	s.about(w, r, &subject{part: part, whole: true, repository: &p.Repository, read: func(ctx context.Context, access string, _, _ int64) error {
		return s.readList(ctx, access, p)
	}, show: func(c *content) { c.Title, c.Issues = p.Lists()+" · "+p.FullName, p }})
}

func (s *site) readList(ctx context.Context, access string, p *issuePage) error {
	if p.Here == "pulls" && !p.Permissions.Pull {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, LongestLook)
	defer cancel()
	state := map[bool]string{false: "open", true: "closed"}[p.Closed]
	list, skipped, total, err := s.forge.List(ctx, access, p.Repository, p.Here, state, p.Number, issuesOnePage)
	if p.Refused = errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrForbidden); p.Refused {
		return nil
	} else if err != nil {
		return err
	}
	p.All, p.Skipped = total, skipped
	numbers := make([]int64, len(list))
	for i, one := range list {
		numbers[i] = one.Number
	}
	var given []tasks.Task
	if p.Permissions.Pull { // others get no word about agents
		if given, err = s.tasks.About(ctx, p.ID, numbers); err != nil {
			return err
		} else if p.Here == "issues" { // who has got a list of pull requests may see them
			if err := s.asSeen(ctx, access, p.Repository, given); err != nil {
				return err
			}
		}
	}
	for _, i := range list {
		one := issue{Issue: i}
		one.Title = title(i.Title)
		one.tell(given)
		p.List = append(p.List, one)
	}
	return nil
}

// Lists says what is in the list.
func (p *issuePage) Lists() string {
	switch {
	case p.New:
		return "A new issue"
	case p.Here == "pulls":
		return "Pull requests"
	}
	return "Issues"
}

// at is the address of a page of this list, or of the other one.
func (p *issuePage) at(closed bool, number int) string {
	query := url.Values{}
	if closed {
		query.Set("state", "closed")
	}
	if number > 1 {
		query.Set("page", strconv.Itoa(number))
	}
	return p.address(p.Here, "", query)
}

func (p *issuePage) OpenOnes() string   { return p.at(false, 1) }
func (p *issuePage) ClosedOnes() string { return p.at(true, 1) }

func (p *issuePage) Newer() string {
	if p.Number == 1 {
		return ""
	}
	return p.at(p.Closed, min(p.Number-1, max(1, (p.All+issuesOnePage-1)/issuesOnePage)))
}

func (p *issuePage) Older() string {
	if p.Number*issuesOnePage >= p.All {
		return ""
	}
	return p.at(p.Closed, p.Number+1)
}

// newIssue shows the form, or does what it asks for.
func (s *site) newIssue(w http.ResponseWriter, r *http.Request, sent bool) {
	p := &issuePage{codePage: codePage{Here: "issues"}, New: true}
	of := &subject{part: "issues/new", whole: true, repository: &p.Repository, problem: &p.Problem,
		read: func(_ context.Context, _ string, _, _ int64) error {
			if !p.Repository.Issues {
				return forge.ErrNotFound
			}
			left := allOfIt
			if p.Talks = !p.Archived; p.Draft != "" {
				preview := p.ofIssue(p.Draft, false, "draft-", &left)
				p.Preview = &preview
			}
			return nil
		},
		show: func(c *content) { c.Title, c.Issues = p.Lists()+" · "+p.FullName, p }}
	if sent {
		of.do = func(ctx context.Context, access string, person, _ int64) error {
			p.Name, p.Draft = strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ").Replace(written(r, "title"))), written(r, "text")
			switch {
			case !p.Repository.Issues:
				return forge.ErrNotFound
			case p.Name == "":
				return objection("Give it a title, so that others know what it is about.")
			case len(p.Name) > longestTitle:
				return objection("Its title is too long. Put some of it into the text.")
			}
			if err := fits(p.Draft); err != nil && p.Draft != "" { // it can be only a title
				return err
			} else if r.PostFormValue("look") != "" {
				return errNotYet
			} else if p.Archived {
				return objection("This repository is archived, so nobody can change anything in it.")
			}
			var number int64
			err := s.sendOnce(ctx, person, func(ctx context.Context) (found bool, err error) {
				number, err = s.forge.Opened(ctx, access, p.Repository, person, p.Name, p.Draft, time.Now().Add(-sentBefore))
				return number > 0, err
			}, func(ctx context.Context) (err error) {
				number, err = s.forge.NewIssue(ctx, access, p.Repository, p.Name, p.Draft)
				return err
			})
			of.then, p.Unsure = "/tasks/"+strconv.FormatInt(number, 10), errors.Is(err, errUnsure)
			return err
		}
	}
	s.about(w, r, of)
}
