package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

func (a *api) registerAgents(mux *http.ServeMux) {
	anybody := func(forge.Repository) bool { return true } // who can see the repository; the rest follows
	mux.HandleFunc("GET /api/v1/agents", a.as(a.listAgents))
	mux.HandleFunc("POST /api/v1/agents", a.as(a.createAgent))
	mux.HandleFunc("DELETE /api/v1/agents/{agent}", a.as(a.removeAgent))
	mux.HandleFunc("POST /api/v1/agents/{agent}/key", a.as(a.newKey))
	mux.HandleFunc("GET /api/v1/repos/{id}/agents", a.with(reads, a.agentsIn))
	mux.HandleFunc("PUT /api/v1/repos/{id}/agents/{agent}", a.with(administrates, a.allow))
	mux.HandleFunc("DELETE /api/v1/repos/{id}/agents/{agent}", a.with(anybody, a.disallow))
	// For agents, with their key.
	mux.HandleFunc("GET /api/v1/agent", a.paced(a.thisAgent))
	mux.HandleFunc("POST /api/v1/leases", a.paced(a.lease))
}

// paced lets an agent call only so often.
func (a *api) paced(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := a.agents.Pace(r.Context(), bearer(r)); err != nil {
			a.fail(w, r, err)
			return
		}
		next(w, r)
	}
}

// as calls next with the number of the person who asks, which Forgejo has just confirmed.
func (a *api) as(next func(w http.ResponseWriter, r *http.Request, person int64) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var user forge.User
		err := a.auth.Do(r, func(ctx context.Context, access string) (err error) {
			user, err = a.forge.User(ctx, access)
			return err
		})
		if err == nil {
			err = next(w, r, user.ID)
		}
		if err != nil {
			a.fail(w, r, err)
		}
	}
}

func read(r *http.Request, into any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil || d.More() {
		return errInvalid
	}
	return nil
}

func id(raw string) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0, forge.ErrNotFound
	}
	return n, nil
}

type accessTo struct {
	ID    string    `json:"id"`
	Until time.Time `json:"until"`
	Today *used     `json:"today,omitempty"`
}

// used is how much of its day an agent has used up in a repository.
type used struct {
	Changes     int   `json:"changes"`
	MostChanges int   `json:"most_changes"`
	Bytes       int64 `json:"bytes"`
	MostBytes   int64 `json:"most_bytes"`
}

func describeUse(u agents.Use) *used {
	return &used{u.Changes, agents.MostChanges, u.Bytes, agents.MostBytes}
}

type agent struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Branches     string     `json:"branches"`
	CreatedAt    time.Time  `json:"created_at"`
	UsedAt       *time.Time `json:"used_at,omitempty"`
	Repositories []accessTo `json:"repositories"`
}

func describeAgent(from agents.Agent, list []agents.Access) agent {
	a := agent{ID: strconv.FormatInt(from.ID, 10), Name: from.Name, Branches: from.Branches(), CreatedAt: from.CreatedAt, UsedAt: from.UsedAt, Repositories: []accessTo{}}
	for _, x := range list {
		if x.Agent.ID == from.ID {
			a.Repositories = append(a.Repositories, accessTo{strconv.FormatInt(x.Repository, 10), x.Until, describeUse(x.Today)})
		}
	}
	return a
}

func (a *api) listAgents(w http.ResponseWriter, r *http.Request, person int64) error {
	mine, err := a.agents.Of(r.Context(), person)
	if err != nil {
		return err
	}
	access, err := a.agents.AccessOf(r.Context(), person)
	if err != nil {
		return err
	}
	answer := struct {
		Agents []agent `json:"agents"`
	}{make([]agent, len(mine))}
	for i, one := range mine {
		answer.Agents[i] = describeAgent(one, access)
	}
	write(w, http.StatusOK, answer)
	return nil
}

type keyAnswer struct {
	Agent *agent `json:"agent,omitempty"`
	Key   string `json:"key"`
}

func (a *api) createAgent(w http.ResponseWriter, r *http.Request, person int64) error {
	var body struct{ Name string }
	if err := read(r, &body); err != nil {
		return err
	}
	made, key, err := a.agents.Create(r.Context(), person, body.Name)
	if err != nil {
		return err
	}
	shown := describeAgent(made, nil)
	write(w, http.StatusCreated, keyAnswer{&shown, key})
	return nil
}

func (a *api) newKey(w http.ResponseWriter, r *http.Request, person int64) error {
	n, err := id(r.PathValue("agent"))
	if err != nil {
		return err
	}
	key, err := a.agents.NewKey(r.Context(), person, n)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, keyAnswer{Key: key})
	return nil
}

func (a *api) removeAgent(w http.ResponseWriter, r *http.Request, person int64) error {
	n, err := id(r.PathValue("agent"))
	if err == nil {
		err = a.agents.Remove(r.Context(), person, n)
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type agentIn struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Owner string    `json:"owner"`
	Until time.Time `json:"until"`
	Today *used     `json:"today,omitempty"` // only for those who may also see the record
}

func (a *api) agentsIn(ctx context.Context, w http.ResponseWriter, _ *http.Request, access string, repository forge.Repository) error {
	list, err := a.agents.In(ctx, repository.ID)
	if err != nil {
		return err
	}
	writers, err := a.forge.Writers(ctx, access, repository)
	if err != nil {
		return err
	}
	answer := struct {
		Agents []agentIn `json:"agents"`
	}{make([]agentIn, len(list))}
	for i, x := range list {
		answer.Agents[i] = agentIn{ID: strconv.FormatInt(x.Agent.ID, 10), Name: x.Agent.Name, Owner: writers[x.Agent.Owner], Until: x.Until}
		if writes(repository) {
			answer.Agents[i].Today = describeUse(x.Today)
		}
	}
	write(w, http.StatusOK, answer)
	return nil
}

func (a *api) allow(ctx context.Context, w http.ResponseWriter, r *http.Request, access string, repository forge.Repository) error {
	n, err := id(r.PathValue("agent"))
	if err != nil {
		return err
	}
	var body struct{ Until time.Time }
	if err := read(r, &body); err != nil {
		return err
	}
	person, err := a.forge.User(ctx, access)
	if err != nil {
		return err
	}
	x, err := a.agents.Allow(ctx, person.ID, repository, n, body.Until)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, accessTo{ID: strconv.FormatInt(x.Repository, 10), Until: x.Until})
	return nil
}

func (a *api) disallow(ctx context.Context, w http.ResponseWriter, r *http.Request, access string, repository forge.Repository) error {
	n, err := id(r.PathValue("agent"))
	if err != nil {
		return err
	}
	person, err := a.forge.User(ctx, access)
	if err != nil {
		return err
	}
	if err := a.agents.Disallow(ctx, person.ID, repository, n); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func bearer(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

func (a *api) thisAgent(w http.ResponseWriter, r *http.Request) {
	who, list, err := a.agents.Who(r.Context(), bearer(r))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	write(w, http.StatusOK, describeAgent(who, list))
}

func (a *api) lease(w http.ResponseWriter, r *http.Request) {
	var body struct{ Repository string }
	if err := read(r, &body); err != nil {
		a.fail(w, r, err)
		return
	}
	n, err := id(body.Repository)
	if err != nil {
		a.fail(w, r, errInvalid)
		return
	}
	l, err := a.agents.Lease(r.Context(), bearer(r), n)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	write(w, http.StatusCreated, struct {
		Token         string    `json:"token"`
		ExpiresAt     time.Time `json:"expires_at"`
		CloneURL      string    `json:"clone_url"`
		Repository    string    `json:"repository"`
		DefaultBranch string    `json:"default_branch"`
		Branches      string    `json:"branches"`
	}{l.Token, l.Until, a.cloneURL(body.Repository), l.Repository.FullName, l.Repository.DefaultBranch, l.Agent.Branches()})
}

// cloneURL is where Git finds a repository for agents.
func (a *api) cloneURL(repository string) string {
	return a.url.JoinPath("git", repository+".git").String()
}

// failAgent returns what to answer to an error about agents.
func failAgent(err error) (status int, code, message string) {
	for _, known := range []struct {
		err           error
		status        int
		code, message string
	}{
		{errArguments, http.StatusBadRequest, "invalid_request", "The arguments don't have the form that the tool asks for."},
		{agents.ErrName, http.StatusBadRequest, "invalid_request", "A name has 2 to 40 characters: small letters, digits, and single hyphens between them."},
		{agents.ErrUntil, http.StatusBadRequest, "invalid_request", "The end has to be in the next 90 days."},
		{agents.ErrTaken, http.StatusConflict, "name_taken", "An agent has this name, or had it."},
		{agents.ErrTooMany, http.StatusTooManyRequests, "too_many", "There are too many already. Remove some, or wait until some have ended."},
		{agents.ErrPace, http.StatusTooManyRequests, "too_many", fmt.Sprintf("The agent has called Giteon %d times in this minute. It can go on in the next one.", agents.MostCalls)},
		{agents.ErrDay, http.StatusTooManyRequests, "too_many", "The agent has done as much today as it may in this repository. It can go on after midnight UTC."},
		{agents.ErrNames, http.StatusTooManyRequests, "too_many", "You have used as many names as Giteon allows. The names of agents that you removed count too."},
		{agents.ErrNoAgent, http.StatusNotFound, "not_found", "There is no such agent, or it is somebody else's."},
		{agents.ErrToken, http.StatusUnauthorized, "unauthenticated", "This needs the key of an agent."},
		{agents.ErrNotAllowed, http.StatusForbidden, "forbidden", "The agent may not work in this repository."},
		{agents.ErrOwner, http.StatusForbidden, "forbidden", "The agent's owner may not write to this repository."},
		{agents.ErrOwnerAway, http.StatusForbidden, "forbidden", "The agent's owner has to sign in to Giteon first."},
		{tasks.ErrNoTask, http.StatusNotFound, "not_found", "There is no such task for this agent."},
		{tasks.ErrEnded, http.StatusConflict, "ended", "Somebody has ended the task, its time is over, or its issue is closed."},
		{tasks.ErrChanged, http.StatusConflict, "changed", "The issue has another text now. Somebody has to read it and give it to agents again."},
		{tasks.ErrNoPulls, http.StatusConflict, "no_pull_requests", "The repository can't have pull requests at the moment."},
		{tasks.ErrTitle, http.StatusBadRequest, "invalid_request", "A title is one line with 120 characters at most, and all of them can be seen. It can't have numbers of issues, names of people or addresses in it, such as #1, @name or https://."},
		{tasks.ErrSummary, http.StatusBadRequest, "invalid_request", "A summary has 8000 characters at most, and fewer if many of them are long in JSON, as < and emoji are. None of them is a zero."},
		{tasks.ErrBranch, http.StatusBadRequest, "invalid_request", "An agent proposes only its own branches, with names of at most 250 letters, digits and . _ / - from ASCII."},
		{tasks.ErrBusy, http.StatusConflict, "busy", "Another call proposes something for this task at the moment, or the forge didn't answer the last one. Try again in a few seconds. It can take a minute."},
		{tasks.ErrMoved, http.StatusConflict, "moved", "The branch isn't at this commit. Push it first, and name its last commit in full."},
		{tasks.ErrBase, http.StatusConflict, "other_base", "The work doesn't contain the commit at which the task begins."},
		{tasks.ErrNothingNew, http.StatusConflict, "nothing_new", "Everything up to this commit is merged already."},
		{tasks.ErrOtherTask, http.StatusConflict, "other_task", "The agent has used this branch for another task. Make a new one for this task."},
		{tasks.ErrDecided, http.StatusConflict, "decided", "Somebody has merged or closed this proposal already."},
	} {
		if errors.Is(err, known.err) {
			return known.status, known.code, known.message
		}
	}
	var other *tasks.OtherBranch
	if errors.As(err, &other) {
		return http.StatusConflict, "other_branch", "For this task, the agent has begun with the branch " + other.Name + ". Push to that one."
	}
	return 0, "", ""
}
