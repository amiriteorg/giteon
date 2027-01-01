package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/amiriteorg/giteon/internal/tasks"
)

// All of this is for agents. People give and merge on Giteon's pages, because nothing else has a sign-in yet.
func (a *api) registerTasks(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/tasks", a.paced(a.answer(a.tasksOf)))
	mux.HandleFunc("GET /api/v1/tasks/{task}", a.paced(a.answer(func(r *http.Request) (any, error) { return a.task(r, r.PathValue("task")) })))
	mux.HandleFunc("POST /api/v1/tasks/{task}/proposals", a.paced(a.propose))
}

type proposal struct {
	Branch      string    `json:"branch"`
	Commit      string    `json:"commit"`
	PullRequest int64     `json:"pull_request"`
	ProposedAt  time.Time `json:"proposed_at"`
}

type task struct {
	ID         string    `json:"id"`
	Repository string    `json:"repository"`
	Issue      int64     `json:"issue"`
	Target     string    `json:"target"`
	Base       string    `json:"base"`
	Until      time.Time `json:"until"`
	Proposal   *proposal `json:"proposal,omitempty"`
	// Only for one task.
	Title    string `json:"title,omitempty"`
	Text     string `json:"text,omitempty"`
	Branches string `json:"branches,omitempty"`
	CloneURL string `json:"clone_url,omitempty"`
}

func describeProposal(p tasks.Proposal) *proposal {
	return &proposal{p.Branch, p.Commit, p.Pull, p.At}
}

func describeTask(from tasks.Task, agent int64) task {
	t := task{ID: strconv.FormatInt(from.ID, 10), Repository: strconv.FormatInt(from.Repository, 10), Issue: from.Issue, Target: from.Target, Base: from.Base, Until: from.Until}
	for _, m := range from.Members {
		if m.Agent.ID == agent && m.Proposal != nil {
			t.Proposal = describeProposal(*m.Proposal)
		}
	}
	return t
}

// answer writes what ask returns.
func (a *api) answer(ask func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		made, err := ask(r)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		write(w, http.StatusOK, made)
	}
}

func (a *api) tasksOf(r *http.Request) (any, error) {
	who, list, skipped, err := a.tasks.For(r.Context(), bearer(r))
	if err != nil {
		return nil, err
	}
	answer := struct {
		Tasks   []task `json:"tasks"`
		Skipped int    `json:"skipped,omitempty"`
	}{make([]task, len(list)), skipped}
	for i, one := range list {
		answer.Tasks[i] = describeTask(one, who.ID)
	}
	return answer, nil
}

func (a *api) task(r *http.Request, number string) (any, error) {
	n, _ := id(number) // 0 is no task either
	found, text, err := a.tasks.Read(r.Context(), bearer(r), n)
	if err != nil {
		return nil, err
	}
	me := found.Members[0].Agent
	t := describeTask(found, me.ID)
	t.Title, t.Text, t.Branches, t.CloneURL = text.Title, text.Text, me.Branches(), a.cloneURL(t.Repository)
	return t, nil
}

func (a *api) propose(w http.ResponseWriter, r *http.Request) {
	var body struct{ Branch, Commit, Title, Summary string }
	if err := read(r, &body); err != nil {
		a.fail(w, r, err)
		return
	}
	n, _ := id(r.PathValue("task"))
	made, isNew, err := a.tasks.Propose(r.Context(), bearer(r), n, tasks.Offer(body))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if isNew {
		status = http.StatusCreated
	}
	write(w, status, describeProposal(made))
}
