package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
)

type agentsPage struct {
	List         []agentView
	Others       []guest            // agents of other people that this person can stop
	Repositories []forge.Repository // where this person may let agents in
	Days         []int
	Problem      string // what was wrong with the form
	Name, Guest  string // what somebody typed
	Key          string // shown once
	KeyOf, URL   string
}

type agentView struct {
	agents.Agent
	Places []place
}

type place struct {
	ID    int64
	Name  string // empty if the person can't see it any more, or the forge says too much about it
	URL   string
	Until time.Time
	Today agents.Use
}

// Used says what an agent has done there today, and nothing if that is nothing.
func (p place) Used() string {
	u := p.Today
	if u == (agents.Use{}) {
		return ""
	}
	text := fmt.Sprintf("%d of %d changes today, and %s of %s", u.Changes, agents.MostChanges, size(u.Bytes), size(agents.MostBytes))
	if u.Over() {
		text += ". It has to wait until midnight UTC"
	}
	return text
}

// size writes a number of bytes as people do.
func size(n int64) string {
	for _, unit := range []struct {
		name string
		of   int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}} {
		if n >= unit.of {
			return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/float64(unit.of)), ".0") + "\u00a0" + unit.name
		}
	}
	if n == 1 {
		return "1\u00a0byte"
	}
	return fmt.Sprint(n, "\u00a0bytes")
}

type guest struct {
	Agent agents.Agent
	Owner string // empty if the forge doesn't say it
	Place place
}

func (s *site) registerAgents(mux *http.ServeMux) {
	mux.HandleFunc("GET /agents", func(w http.ResponseWriter, r *http.Request) {
		s.agentsPage(w, r, func(context.Context, string, int64, *agentsPage) error { return nil })
	})
	mux.HandleFunc("POST /agents", func(w http.ResponseWriter, r *http.Request) {
		s.agentsPage(w, r, func(ctx context.Context, _ string, person int64, p *agentsPage) error {
			p.Name = r.PostFormValue("name")
			made, key, err := s.agents.Create(ctx, person, p.Name)
			if err == nil {
				p.Name, p.Key, p.KeyOf = "", key, made.Name
			}
			return err
		})
	})
	change := func(name string, do func(ctx context.Context, access string, person, agent int64, r *http.Request, p *agentsPage) error) {
		mux.HandleFunc("POST /agents/{agent}/"+name, func(w http.ResponseWriter, r *http.Request) {
			s.agentsPage(w, r, func(ctx context.Context, access string, person int64, p *agentsPage) error {
				agent, err := strconv.ParseInt(r.PathValue("agent"), 10, 64)
				if err != nil {
					return agents.ErrNoAgent
				}
				return do(ctx, access, person, agent, r, p)
			})
		})
	}
	change("key", func(ctx context.Context, _ string, person, agent int64, _ *http.Request, p *agentsPage) (err error) {
		if p.Key, err = s.agents.NewKey(ctx, person, agent); err != nil {
			p.Key = ""
			return err
		}
		mine, err := s.agents.Of(ctx, person)
		for _, a := range mine {
			if a.ID == agent {
				p.KeyOf = a.Name
			}
		}
		return err
	})
	change("remove", func(ctx context.Context, _ string, person, agent int64, _ *http.Request, _ *agentsPage) error {
		return s.agents.Remove(ctx, person, agent)
	})
	repository := func(ctx context.Context, access string, r *http.Request) (forge.Repository, error) {
		id, err := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
		if err != nil {
			return forge.Repository{}, forge.ErrNotFound
		}
		return s.forge.Repository(ctx, access, id)
	}
	allow := func(ctx context.Context, access string, person, agent int64, r *http.Request) error {
		found, err := repository(ctx, access, r)
		if err != nil {
			return err
		}
		if !found.Permissions.Admin {
			return errNotAdministrator
		}
		days, err := strconv.Atoi(r.PostFormValue("days"))
		if err != nil || days < 1 || days > 90 {
			return agents.ErrUntil
		}
		// A minute less, because clocks differ and 90 days are the most.
		_, err = s.agents.Allow(ctx, person, found, agent, time.Now().Add(time.Duration(days)*24*time.Hour-time.Minute))
		return err
	}
	change("allow", func(ctx context.Context, access string, person, agent int64, r *http.Request, _ *agentsPage) error {
		return allow(ctx, access, person, agent, r)
	})
	mux.HandleFunc("POST /agents/allow", func(w http.ResponseWriter, r *http.Request) {
		s.agentsPage(w, r, func(ctx context.Context, access string, person int64, p *agentsPage) error {
			p.Guest = r.PostFormValue("name")
			other, err := s.agents.Named(ctx, p.Guest)
			if err == nil {
				err = allow(ctx, access, person, other.ID, r)
			}
			return err
		})
	})
	change("disallow", func(ctx context.Context, access string, person, agent int64, r *http.Request, _ *agentsPage) error {
		found, err := repository(ctx, access, r)
		if err != nil {
			return err
		}
		return s.agents.Disallow(ctx, person, found, agent)
	})
}

var errNotAdministrator = errors.New("not an administrator of the repository")

// agentsPage does what a form asks for, and shows all agents of the person.
func (s *site) agentsPage(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, access string, person int64, p *agentsPage) error) {
	p := &agentsPage{Days: []int{1, 7, 30, 90}, URL: s.url.JoinPath("/").String()}
	c := content{Title: "Agents", Forge: s.publicURL, Agents: p}
	status := http.StatusOK
	var user forge.User
	err := s.auth.Do(r, func(ctx context.Context, access string) (err error) {
		user, err = s.forge.User(ctx, access)
		return err
	})
	if err == nil {
		err = s.auth.Do(r, func(ctx context.Context, access string) error {
			if err := do(ctx, access, user.ID, p); err != nil {
				if p.Problem = problem(err); p.Problem == "" {
					return err
				}
				status = http.StatusUnprocessableEntity
			}
			return s.listAgents(ctx, access, user.ID, p)
		})
	}
	if errors.Is(err, forge.ErrSignedOut) && r.Method == http.MethodGet {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	c.Person = user.Login
	if r.Method == http.MethodPost && status == http.StatusOK && p.Key == "" { // so that reloading doesn't do it again
		http.Redirect(w, r, "/agents", http.StatusSeeOther)
		return
	}
	s.show(w, r, status, c)
}

func (s *site) listAgents(ctx context.Context, access string, person int64, p *agentsPage) error {
	mine, err := s.agents.Of(ctx, person)
	if err != nil {
		return err
	}
	places, err := s.agents.AccessOf(ctx, person)
	if err != nil {
		return err
	}
	list, _, _, err := s.forge.Repositories(ctx, access, forge.ByLastUpdate, 1, 50)
	if err != nil {
		return err
	}
	known := map[int64]forge.Repository{}
	var administrated []int64
	for _, r := range list {
		known[r.ID] = r
		if r.Permissions.Admin {
			administrated = append(administrated, r.ID)
		}
		if r.Permissions.Admin && !r.Archived {
			p.Repositories = append(p.Repositories, r)
		}
	}
	find := func(id int64) (forge.Repository, error) {
		r, found := known[id]
		if !found {
			r, err = s.forge.Repository(ctx, access, id)
			if err != nil && !errors.Is(err, forge.ErrNotFound) && !errors.Is(err, forge.ErrTooLarge) {
				return r, err
			}
			known[id] = r
		}
		return r, nil
	}
	for _, a := range mine {
		view := agentView{Agent: a}
		for _, x := range places {
			if x.Agent.ID != a.ID {
				continue
			}
			r, err := find(x.Repository)
			if err != nil {
				return err
			}
			view.Places = append(view.Places, place{x.Repository, r.FullName, r.HTMLURL, x.Until, x.Today})
		}
		p.List = append(p.List, view)
	}
	others, err := s.agents.OfOthers(ctx, person, administrated)
	if err != nil {
		return err
	}
	names := map[int64]map[int64]string{} // of the people in each repository
	for _, x := range others {
		r, err := find(x.Repository)
		if err != nil {
			return err
		}
		if !r.Permissions.Admin { // any more, so it is for somebody else to end this
			continue
		}
		if names[r.ID] == nil {
			if names[r.ID], err = s.forge.Writers(ctx, access, r); err != nil {
				return err
			}
		}
		p.Others = append(p.Others, guest{x.Agent, names[r.ID][x.Agent.Owner], place{x.Repository, r.FullName, r.HTMLURL, x.Until, x.Today}})
	}
	return nil
}

// problem says what somebody can do about an error. It returns nothing if the whole page has failed.
func problem(err error) string {
	for known, text := range map[error]string{
		agents.ErrName:      "Choose a name with 2 to 40 small letters, digits and single hyphens.",
		agents.ErrTaken:     "An agent has this name, or had it. Choose another.",
		agents.ErrTooMany:   "You have as many agents as Giteon allows. Remove one first.",
		agents.ErrNames:     "You have used as many names as Giteon allows. The names of agents that you removed count too.",
		agents.ErrUntil:     "Choose for how long the agent may work there.",
		agents.ErrNoAgent:   "There is no such agent, or it doesn't work there any more.",
		agents.ErrOwner:     "The agent's owner can't write to this repository, so the agent can't either.",
		agents.ErrOwnerAway: "The agent's owner has to sign in to Giteon first.",
		errNotAdministrator: "Only an administrator of the repository can let an agent in.",
		forge.ErrNotFound:   "Choose a repository.",
	} {
		if errors.Is(err, known) {
			return text
		}
	}
	return ""
}
