package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/gateway"
	"github.com/amiriteorg/giteon/internal/record"
)

// has sets what the agent has done in repository 1 today.
func (w *working) has(t *testing.T, changes int, bytes int64) {
	t.Helper()
	w.hasDone(t, w.id, changes, bytes)
}

func (s *server) hasDone(t *testing.T, agent string, changes int, bytes int64) {
	t.Helper()
	s.exec(t, `INSERT INTO agent_use VALUES ($1::text::bigint, 1, (now() AT TIME ZONE 'UTC')::date, $2, $3)
		ON CONFLICT (agent_id, repository_id, day) DO UPDATE SET changes = excluded.changes, bytes = excluded.bytes`, agent, changes, bytes)
}

// use is what Giteon has counted in a repository today.
func (w *working) use(t *testing.T, repository int64) (u agents.Use) {
	t.Helper()
	if err := w.pool.QueryRow(t.Context(), "SELECT coalesce(sum(changes), 0), coalesce(sum(bytes), 0) FROM agent_use WHERE agent_id = $1::text::bigint AND repository_id = $2 AND day = (now() AT TIME ZONE 'UTC')::date",
		w.id, repository).Scan(&u.Changes, &u.Bytes); err != nil {
		t.Fatal(err)
	}
	return u
}

const overNow = "this agent has done as much today as it may here. It can go on after midnight UTC"

func TestChangesOfADay(t *testing.T) {
	w := newWorking(t)
	said := int64(len(w.recorded(t, 1, 0)))
	address := w.plain(t) + push
	head := w.head[:6]
	two := w.commands("refs/heads/agents/worker/one", "refs/heads/agents/worker/two") + w.pack

	for changes, want := range map[int]error{agents.MostChanges + 1: agents.ErrDay, agents.MostChanges: nil} { // on a day with nothing yet
		tx, err := w.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := agents.Count(t.Context(), tx, 1, 1, changes); !errors.Is(err, want) {
			t.Errorf("%d changes: %v, want %v", changes, err, want)
		}
		_ = tx.Rollback(t.Context())
	}
	w.has(t, agents.MostChanges-1, 0)
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(two)); got.status != 200 || strings.Count(got.answer, overNow) != 2 {
		t.Errorf("two changes when one is left = %+v", got)
	}
	if got := w.use(t, 1); got != (agents.Use{Changes: agents.MostChanges - 1}) {
		t.Errorf("a refused push counts: %+v", got)
	}
	if refs := w.refs(t, w.bare); strings.Contains(refs, "agents/") {
		t.Errorf("the forge has got it: %s", refs)
	}
	w.has(t, agents.MostChanges-2, 0)
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(two)); strings.Count(got.answer, "ok refs/heads/agents/worker/") != 2 {
		t.Errorf("control: two changes when two are left = %+v", got)
	}
	if got := w.use(t, 1); got.Changes != agents.MostChanges || got.Bytes != int64(len(two)) {
		t.Errorf("counted %+v, want %d bytes", got, len(two))
	}
	w.says(t, 1, said, "pushing worker agents/worker/one .."+head+" ? agents/worker/two .."+head+" ?", "pushed worker agents/worker/one .."+head+" yes agents/worker/two .."+head+" yes")

	// From now on Git hears it before it sends anything, and it can still fetch.
	env, dir := w.gitEnv(t, w.token), t.TempDir()
	git(t, dir, env, "clone", "-q", w.URL+"/git/1.git", "work")
	dir = filepath.Join(dir, "work")
	deleting := []string{"push", "-q", "origin", ":refs/heads/agents/worker/one"}
	for _, tries := range []string{"0", "3"} { // since 2.54, Git can try again by itself, and then it wouldn't show the reason
		if out, err := tryGit(t, dir, env, append([]string{"-c", "http.maxRetries=" + tries}, deleting...)...); err == nil || !strings.Contains(out, overNow) {
			t.Errorf("git that tries %s times more shows %q, %v", tries, out, err)
		}
	}
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "/git/1.git/info/refs?service=git-receive-pack", nil)
	req.Header.Set("Authorization", "Bearer "+w.token)
	answer := httptest.NewRecorder()
	w.ServeHTTP(answer, req)
	if answer.Code != 403 || answer.Body.String() != overNow+".\n" || answer.Header().Get("Retry-After") != "" {
		t.Errorf("= %d %s, %v", answer.Code, answer.Body, answer.Header())
	}

	// It is over for this agent in this repository on this day, and for nobody else.
	list := func(repository int64, lease string, want int) {
		t.Helper()
		if got := send(t, "GET", fmt.Sprintf("%s/git/%d.git/info/refs?service=git-receive-pack", w.plain(t), repository), lease, 0, nil); got.status != want {
			t.Errorf("the list for a push to %d = %+v, want %d", repository, got, want)
		}
	}
	list(1, w.token, 403)
	lease, _ := w.lease(t, w.key, 2)
	list(2, lease, 200)
	if got := send(t, "POST", w.plain(t)+"/git/2.git/git-receive-pack", lease, -1, strings.NewReader(w.list+w.pack)); !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("another repository = %+v", got)
	}
	if got := w.use(t, 2); got.Changes != 1 {
		t.Errorf("another repository has %+v", got)
	}
	id, key := w.newAgent(t, w.alice, "second")
	w.call(t, w.alice, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, "")
	lease, _ = w.lease(t, key, 1)
	list(1, lease, 200)
	if got := send(t, "POST", address, lease, -1, strings.NewReader(w.commands("refs/heads/agents/second/new")+w.pack)); !strings.Contains(got.answer, "ok refs/heads/agents/second/new") {
		t.Errorf("another agent = %+v", got)
	}
	w.call(t, w.alice, "DELETE", "/api/v1/repos/1/agents/"+w.id, "", 204, "")
	w.call(t, w.alice, "PUT", "/api/v1/repos/1/agents/"+w.id, in(time.Hour), 200, "")
	w.token, _ = w.lease(t, w.key, 1)
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(w.list+w.pack)); !strings.Contains(got.answer, overNow) {
		t.Errorf("a new access is a new day: %+v", got)
	}
	if err := w.agents.Sweep(t.Context()); err != nil || w.use(t, 1).Changes != agents.MostChanges {
		t.Errorf("today is forgotten: %v", err)
	}
	w.exec(t, "UPDATE agent_use SET day = day - 1 WHERE changes = $1", agents.MostChanges)
	if out, err := tryGit(t, dir, w.gitEnv(t, w.token), deleting...); err != nil {
		t.Errorf("the next day: %s", out)
	}
	if got := w.use(t, 1); got.Changes != 1 {
		t.Errorf("the next day has %+v", got)
	}
	if err := w.agents.Sweep(t.Context()); err != nil || w.count(t, "agent_use") != 3 {
		t.Errorf("%d days are left: %v", w.count(t, "agent_use"), err)
	}
}

// Together, pushes at the same time get no more than what is left.
func TestChangesAtOnce(t *testing.T) {
	w := newWorking(t)
	w.has(t, agents.MostChanges-5, 0)
	l, err := w.agents.Check(t.Context(), w.token, 1)
	if err != nil {
		t.Fatal(err)
	}
	var all sync.WaitGroup
	var went atomic.Int64
	for range 20 {
		all.Go(func() {
			if _, _, err := w.agents.Push(t.Context(), l, []record.Ref{{Name: "agents/worker/new"}}); err == nil {
				went.Add(1)
			} else if !errors.Is(err, agents.ErrDay) {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if got := w.use(t, 1); went.Load() != 5 || got.Changes != agents.MostChanges {
		t.Errorf("%d of 20 went through when 5 were left, and %d changes count", went.Load(), got.Changes)
	}
}

// To delete branches, Giteon asks the forge where they are. That costs something, and is for nothing if the day is over.
func TestDeletionsWhenTheDayIsOver(t *testing.T) {
	w := newWorking(t)
	said := int64(len(w.recorded(t, 1, 0)))
	var asked atomic.Int64
	w.forge.set(func() {
		tip := w.forge.tip
		w.forge.tip = func(repository int64, branch string) string {
			asked.Add(1)
			return tip(repository, branch)
		}
	})
	var commands []string
	for _, name := range []string{"one", "two"} {
		git(t, w.bare, nil, "update-ref", "refs/heads/agents/worker/"+name, w.head)
		commands = append(commands, w.head+" "+strings.Repeat("0", 40)+" refs/heads/agents/worker/"+name)
	}
	both := list("report-status", commands...)
	for _, tc := range []struct {
		name    string
		changes int
		bytes   int64
		want    string
		asked   int64
	}{
		{"no change is left", agents.MostChanges, 0, overNow, 0}, {"one is left for two", agents.MostChanges - 1, 0, overNow, 0}, {"no byte is left", 0, agents.MostBytes, overNow, 0},
		{"control", agents.MostChanges - 2, 0, "ok refs/heads/agents/worker/", 2},
	} {
		asked.Store(0)
		w.has(t, tc.changes, tc.bytes)
		got := send(t, "POST", w.plain(t)+push, w.token, -1, strings.NewReader(both))
		if got.status != 200 || strings.Count(got.answer, tc.want) != 2 || asked.Load() != tc.asked {
			t.Errorf("%s: %+v, and the forge was asked %d times", tc.name, got, asked.Load())
		}
		if gone := !strings.Contains(w.refs(t, w.bare), "agents/"); gone != (tc.name == "control") {
			t.Errorf("%s: the branches are gone: %v", tc.name, gone)
		}
	}
	w.says(t, 1, said, "pushing worker agents/worker/one "+w.head[:6]+".. ? agents/worker/two "+w.head[:6]+".. ?", "pushed worker agents/worker/one "+w.head[:6]+".. yes agents/worker/two "+w.head[:6]+".. yes")
}

func TestBytesOfADay(t *testing.T) {
	w := newWorking(t)
	all := w.list + w.pack
	size := int64(len(all))
	want := func(what string, changes int, bytes int64) {
		t.Helper()
		if got := w.use(t, 1); got != (agents.Use{Changes: changes, Bytes: bytes}) {
			t.Errorf("%s: counted %+v, want %d and %d", what, got, changes, bytes)
		}
	}
	address := w.plain(t) + push
	w.has(t, 0, agents.MostBytes-size+1)
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(all)); got.status != 403 || got.answer != overNow+".\n" {
		t.Errorf("a byte more than is left = %+v", got)
	}
	want("a byte more", 1, agents.MostBytes+1)
	if refs := w.refs(t, w.bare); strings.Contains(refs, "agents/") {
		t.Errorf("the forge has got all: %s", refs)
	}
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(all)); got.status != 200 || !strings.Contains(got.answer, "ng refs/heads/agents/worker/new "+overNow) {
		t.Errorf("when nothing is left = %+v", got)
	}
	want("after that", 1, agents.MostBytes+1)
	if got := send(t, "GET", w.plain(t)+"/git/1.git/info/refs?service=git-receive-pack", w.token, 0, nil); got.status != 403 || got.answer != overNow+".\n" {
		t.Errorf("the list when nothing is left = %+v", got)
	}
	w.has(t, 0, agents.MostBytes-size)
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(all)); !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("control: as much as is left = %+v", got)
	}
	want("as much as is left", 1, agents.MostBytes)

	w.has(t, 0, agents.MostBytes-1)
	l, err := w.agents.Check(t.Context(), w.token, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []error{nil, agents.ErrDay} { // the last byte, and one more
		if err := w.agents.Spend(t.Context(), l, 1); !errors.Is(err, want) {
			t.Errorf("a push that goes on: %v, want %v", err, want)
		}
	}

	// What has come counts, also if nobody takes it.
	w.has(t, 0, 0)
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(w.commands("refs/heads/main")+w.pack)); !strings.Contains(got.answer, "ng refs/heads/main") {
		t.Errorf("another branch = %+v", got)
	}
	want("never for the forge", 0, 0)
	serve := w.forge.git
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Error(rw, "no", http.StatusForbidden)
		}
	})
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(all)); got.status != 403 {
		t.Errorf("a forge that refuses = %+v", got)
	}
	want("refused by the forge", 1, size)
	w.forge.set(func() { w.forge.git = serve })
	r, in := io.Pipe()
	go func() {
		_, _ = io.WriteString(in, all[:len(all)-5])
		_ = in.CloseWithError(errors.New("the line is dead"))
	}()
	send(t, "POST", address, w.token, -1, r)
	waitFor(t, "the bytes of a push that broke off", func() bool { return w.use(t, 1) == agents.Use{Changes: 2, Bytes: 2*size - 5} })

	// Each of two pushes at once has enough left, but not both. Giteon notices that while they go on.
	w.has(t, 0, agents.MostBytes-1000)
	address = w.limited(t, gateway.Limits{Idle: time.Minute, Again: 50 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 9})
	done := make(chan outcome, 2)
	for n := range 2 {
		r, in := io.Pipe()
		defer in.Close()
		text := w.commands(fmt.Sprintf("refs/heads/agents/worker/both-%d", n)) + "PACK"
		go func() {
			_, _ = io.WriteString(in, text+strings.Repeat("x", 600-len(text))) // and nothing more, but not its end
		}()
		go func() { done <- send(t, "POST", address+push, w.token, -1, r) }()
	}
	if got := await(t, done); got.status != 403 || got.answer != overNow+".\n" {
		t.Errorf("two at once = %+v", got)
	}
	waitFor(t, "the bytes of both", func() bool { return w.use(t, 1) == agents.Use{Changes: 2, Bytes: agents.MostBytes + 200} })
}

// Others use up the day while the forge is at work on a push that it has all of. Ending that one would save nothing, and nobody would know
// whether the forge has done it.
func TestAPushThatHasComeIsNotEnded(t *testing.T) {
	w := newWorking(t)
	all := w.list + w.pack
	address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: 300 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 9})
	came, goOn := make(chan struct{}, 1), make(chan struct{})
	serve := w.forge.git
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			came <- struct{}{}
			<-goOn
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			serve(rw, r)
		}
	})
	done := make(chan outcome, 1)
	go func() { done <- send(t, "POST", address+push, w.token, -1, strings.NewReader(all)) }()
	allStand(t, 1, came)
	w.exec(t, "UPDATE agent_use SET bytes = bytes + $1", int64(agents.MostBytes)) // some of its own may be there already
	waitFor(t, "its bytes", func() bool { return w.use(t, 1).Bytes == agents.MostBytes+int64(len(all)) })
	time.Sleep(700 * time.Millisecond)
	close(goOn)
	if got := await(t, done); !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("= %+v", got)
	}
	if got := w.use(t, 1); got != (agents.Use{Changes: 1, Bytes: agents.MostBytes + int64(len(all))}) {
		t.Errorf("counted %+v", got)
	}
}

// The same, but the rest comes while Giteon still counts what came before.
func TestTheRestComesWhileGiteonCounts(t *testing.T) {
	w := newWorking(t)
	all := w.list + w.pack
	done := w.streams(time.Second)
	address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: 100 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 9, Turn: time.Minute, Last: 200 * time.Millisecond})
	said := int64(len(w.recorded(t, 1, 0)))
	r, in := io.Pipe()
	pushed := make(chan outcome, 1)
	go func() { pushed <- send(t, "POST", address+push, w.token, -1, r) }()
	_, _ = io.WriteString(in, all[:len(all)-10])
	waitFor(t, "the first part", func() bool { return w.use(t, 1).Bytes == int64(len(all)-10) })
	w.exec(t, "UPDATE agent_use SET bytes = bytes + $1", int64(agents.MostBytes))
	free := w.holdUse(t)
	_, _ = io.WriteString(in, all[len(all)-10:len(all)-5])
	w.countsNow(t)
	_, _ = io.WriteString(in, all[len(all)-5:])
	_ = in.Close()
	select {
	case <-done: // Git has made the branch, and the forge needs another second for its answer
	case <-time.After(20 * time.Second):
		t.Fatal("the forge never got all of it")
	}
	free()
	if got := await(t, pushed); !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("= %+v", got)
	}
	w.says(t, 1, said, "pushing worker agents/worker/new .."+w.head[:6]+" ?", "pushed worker agents/worker/new .."+w.head[:6]+" yes")
}

// holdUse lets everybody wait who wants to count something, until free.
func (w *working) holdUse(t *testing.T) (free func()) {
	t.Helper()
	tx, err := w.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT FROM agent_use FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback(t.Context()) }
}

// countsNow waits until somebody does.
func (w *working) countsNow(t *testing.T) {
	t.Helper()
	waitFor(t, "Giteon to count", func() bool {
		return w.count(t, "pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'") > 0
	})
}

// A long push pays as it goes, and never twice for the same bytes.
func TestALongPushPaysAsItGoes(t *testing.T) {
	w := newWorking(t)
	all := w.list + w.pack
	address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: 20 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 9})
	r, in := io.Pipe()
	done := make(chan outcome, 1)
	go func() { done <- send(t, "POST", address+push, w.token, -1, r) }()
	_, _ = io.WriteString(in, all[:len(all)-10])
	waitFor(t, "the first part", func() bool { return w.use(t, 1).Bytes == int64(len(all)-10) })
	time.Sleep(100 * time.Millisecond)
	_, _ = io.WriteString(in, all[len(all)-10:])
	_ = in.Close()
	if got := await(t, done); !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("= %+v", got)
	}
	want := agents.Use{Changes: 1, Bytes: int64(len(all))}
	if got := w.use(t, 1); got != want {
		t.Errorf("counted %+v, want %+v", got, want)
	}
	// One that never gets to the forge costs nothing, however long it takes.
	if got := send(t, "POST", address+push, w.token, -1, slowly(w.commands("refs/heads/main")+w.pack, 4, 60*time.Millisecond)); !strings.Contains(got.answer, "ng refs/heads/main") {
		t.Errorf("another branch = %+v", got)
	}
	if got := w.use(t, 1); got != want {
		t.Errorf("after a refused one it is %+v, want %+v", got, want)
	}
}

// A push ends while Giteon counts some of its bytes, because another push of the agent makes that wait. They count once.
func TestBytesCountOnce(t *testing.T) {
	w := newWorking(t)
	address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: 30 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 9})
	came, goOn := make(chan struct{}, 1), make(chan struct{})
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			came <- struct{}{}
			<-goOn
			rw.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			_, _ = io.WriteString(rw, "000eunpack ok\n0024ok refs/heads/agents/worker/new\n0000")
		}
	})
	for n := range 10 { // the moment in which the wait is over is another one each time
		w.has(t, 0, 0)
		said := int64(len(w.recorded(t, 1, 0)))
		r, in := io.Pipe()
		done := make(chan outcome, 1)
		go func() { done <- send(t, "POST", address+push, w.token, -1, r) }()
		_, _ = io.WriteString(in, w.list)
		waitFor(t, "the list", func() bool { return w.use(t, 1).Bytes == int64(len(w.list)) })
		free := w.holdUse(t)
		_, _ = io.WriteString(in, w.pack)
		_ = in.Close()
		allStand(t, 1, came)
		w.countsNow(t)
		goOn <- struct{}{}
		time.Sleep(time.Duration(n) * 300 * time.Microsecond)
		free()
		await(t, done)
		w.says(t, 1, said, "pushing worker agents/worker/new .."+w.head[:6]+" ?", "pushed worker agents/worker/new .."+w.head[:6]+" yes")
		if got, want := w.use(t, 1).Bytes, int64(len(w.list+w.pack)); got != want {
			t.Errorf("%d: counted %d, want %d", n, got, want)
		}
	}
}

func TestProposalsOfADay(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	said := int64(len(w.recorded(t, 1, 0)))
	done := func(want int) {
		t.Helper()
		var got int
		if err := w.pool.QueryRow(t.Context(), "SELECT changes FROM agent_use WHERE agent_id = $1::text::bigint", w.ids["fixer"]).Scan(&got); err != nil || got != want {
			t.Errorf("%d changes, want %d: %v", got, want, err)
		}
	}
	first := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	w.hasDone(t, w.ids["fixer"], agents.MostChanges, 0)
	if body := w.propose(t, "fixer", first, 429); !strings.Contains(body, `"too_many"`) || !strings.Contains(body, "It can go on after midnight UTC.") {
		t.Errorf("= %s", body)
	}
	w.says(t, 1, said)
	w.propose(t, "scout", offer("agents/scout/count", w.commits("agents/scout/count", "b1", "m2", "others"), "Count them", ""), 201)
	w.hasDone(t, w.ids["fixer"], agents.MostChanges-1, 0)
	w.propose(t, "fixer", first, 201)
	done(agents.MostChanges)
	w.propose(t, "fixer", first, 200) // nothing new
	done(agents.MostChanges)
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "Count them", ""), 429)
	w.propose(t, "fixer", offer("agents/fixer/count", name("a2"), "Another title", ""), 429)
	if got := w.pull(1); w.forge.get(func() int { return len(w.forge.content[1].pulls) }) != 2 || got.title != "Count them" {
		t.Errorf("the forge has %+v", got)
	}
	one, two := name("a1")[:6], name("b1")[:6]
	w.says(t, 1, said, "proposing scout #7 agents/scout/count "+two, "proposed scout #7 !100 agents/scout/count "+two,
		"proposing fixer #7 agents/fixer/count "+one, "proposed fixer #7 !101 agents/fixer/count "+one)

	// A new title is a change too.
	w.commits("agents/fixer/count", "a1", "m2", "many")
	again := offer("agents/fixer/count", name("a1"), "Another title", "")
	w.propose(t, "fixer", again, 429)
	w.hasDone(t, w.ids["fixer"], agents.MostChanges-1, 0)
	w.propose(t, "fixer", again, 200)
	done(agents.MostChanges)
	if got := w.pull(1).title; got != "Another title" {
		t.Errorf("control: the title is %q", got)
	}
	// With a new commit, the title belongs to that.
	w.hasDone(t, w.ids["fixer"], agents.MostChanges-1, 0)
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "A third title", "And a text"), 200)
	done(agents.MostChanges)
	if got := w.pull(1).title; got != "A third title" {
		t.Errorf("the title is %q", got)
	}
	// What a person does is no change of the agent.
	w.change(func(c *content) { c.pulls[1].updated = time.Now().Add(-time.Minute) })
	if status, _ := w.merge(t, w.alice, "fixer", w.seen(t, "fixer")); status != 303 {
		t.Errorf("merging = %d", status)
	}
	done(agents.MostChanges)
}

// Nothing is pushed if Giteon can't count it.
func TestNoPushWithoutCounting(t *testing.T) {
	w := newWorking(t)
	w.alter(t, "ALTER TABLE agent_use RENAME TO gone")
	if got := send(t, "GET", w.plain(t)+"/git/1.git/info/refs?service=git-receive-pack", w.token, 0, nil); got.status != 503 {
		t.Errorf("the list = %+v", got)
	}
	if got := send(t, "POST", w.plain(t)+push, w.token, -1, strings.NewReader(w.list+w.pack)); got.status != 503 {
		t.Errorf("the push = %+v", got)
	}
	if refs := w.refs(t, w.bare); strings.Contains(refs, "agents/") {
		t.Errorf("the forge has got it: %s", refs)
	}
	if got := send(t, "GET", w.plain(t)+"/git/1.git/info/refs?service=git-upload-pack", w.token, 0, nil); got.status != 200 {
		t.Errorf("control: fetching = %+v", got)
	}
}

func TestWhatAnAgentHasUsed(t *testing.T) {
	w := newWorking(t)
	w.forge.set(func() { w.forge.members[4] = []int64{alice, bob} })
	today := func(c *http.Client, path, form string, change ...func(*http.Request)) string {
		t.Helper()
		body := w.call(t, c, "GET", path, "", 200, form, change...)
		if n := strings.Count(body, `"today":`); n != map[bool]int{true: 1, false: 2}[strings.Contains(path, "/repos/")] { // it works in two
			t.Errorf("%s has %d: %s", path, n, body)
		}
		_, text, _ := strings.Cut(body, `"today":`)
		text, _, _ = strings.Cut(text, "}")
		return text
	}
	ways := func(want string) {
		t.Helper()
		for name, got := range map[string]string{
			"the agent":         today(w.browser(t), "/api/v1/agent", apitest.Agent, withKey(w.key)),
			"its owner":         today(w.alice, "/api/v1/agents", apitest.Agents),
			"in the repository": today(w.alice, "/api/v1/repos/1/agents", apitest.AgentsIn),
		} {
			if want := fmt.Sprintf(`{%s,"most_bytes":%d`, want, int64(agents.MostBytes)); strings.Join(strings.Fields(got), "") != want {
				t.Errorf("%s reads %s, want %s", name, got, want)
			}
		}
	}
	ways(`"changes":0,"most_changes":1000,"bytes":0`)
	if body := w.want(t, w.alice, "/agents", 200); strings.Contains(body, `class="used"`) {
		t.Errorf("the page says that nothing was pushed: %s", body)
	}
	w.has(t, 12, 3<<20+200<<10)
	w.exec(t, "INSERT INTO agent_use SELECT agent_id, repository_id, day - 1, 500, 500 FROM agent_use")
	w.hasDone(t, "999", 77, 77) // somebody else's
	ways(fmt.Sprintf(`"changes":12,"most_changes":1000,"bytes":%d`, 3<<20+200<<10))
	page := plainText(w.want(t, w.alice, "/agents", 200))
	if !strings.Contains(page, "12 of 1000 changes today, and 3.2 MB of 10 GB") || strings.Contains(page, "midnight") {
		t.Errorf("the page: %s", page)
	}
	w.has(t, 1000, 700)
	if page := plainText(w.want(t, w.alice, "/agents", 200)); !strings.Contains(page, "1000 of 1000 changes today, and 700 bytes of 10 GB. It has to wait until midnight UTC") {
		t.Errorf("the page of a day that is over: %s", page)
	}
	// Those who may only read see who is let in, but not what it does, as with the record.
	b := w.signIn(t, bob)
	w.forge.set(func() { w.forge.members[3] = []int64{alice, bob} })
	w.call(t, w.alice, "PUT", "/api/v1/repos/3/agents/"+w.id, in(time.Hour), 200, "")
	for name, tc := range map[string]struct {
		c    *http.Client
		sees int
	}{"a reader": {b, 0}, "control": {w.alice, 1}} {
		if body := w.call(t, tc.c, "GET", "/api/v1/repos/3/agents", "", 200, apitest.AgentsIn); !strings.Contains(body, `"name":"worker"`) || strings.Count(body, `"today"`) != tc.sees {
			t.Errorf("%s sees %s", name, body)
		}
	}
	w.has(t, 3, agents.MostBytes)
	if page := plainText(w.want(t, w.alice, "/agents", 200)); !strings.Contains(page, "3 of 1000 changes today, and 10 GB of 10 GB. It has to wait until midnight UTC") {
		t.Errorf("the page when no byte is left: %s", page)
	}
	bobs, _ := w.newAgent(t, b, "bobs")
	w.call(t, w.alice, "PUT", "/api/v1/repos/4/agents/"+bobs, in(time.Hour), 200, "")
	w.exec(t, "INSERT INTO agent_use VALUES ($1::text::bigint, 4, (now() AT TIME ZONE 'UTC')::date, 3, 0)", bobs)
	if page := plainText(w.want(t, w.alice, "/agents", 200)); !strings.Contains(page, "3 of 1000 changes today, and 0 bytes of 10 GB") {
		t.Errorf("what somebody else's agent has done: %s", page)
	}
}

// minute waits for the next one if this one is nearly over, because the calls of an agent count by the minute.
func minute(t *testing.T) {
	t.Helper()
	if left := time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)); left < 15*time.Second {
		time.Sleep(left)
	}
}

func TestCallsOfAMinute(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	task := w.task(t, "fixer")
	minute(t)
	for n := 0; ; n++ {
		if err := w.agents.Pace(t.Context(), w.keys["fixer"]); errors.Is(err, agents.ErrPace) {
			break
		} else if err != nil || n > agents.MostCalls {
			t.Fatalf("after %d calls: %v", n, err)
		}
	}
	nobody := w.browser(t)
	for path, with := range map[string]string{
		"GET /api/v1/agent": w.keys["fixer"], "POST /api/v1/leases": w.keys["fixer"], "GET /api/v1/tasks": w.keys["fixer"],
		"GET /api/v1/tasks/" + task: w.leases["fixer"], "POST /api/v1/tasks/" + task + "/proposals": w.leases["fixer"],
	} {
		method, path, _ := strings.Cut(path, " ")
		res, body := w.request(t, nobody, method, path, withKey(with))
		after, err := strconv.Atoi(res.Header.Get("Retry-After"))
		if res.StatusCode != 429 || !strings.Contains(body, `"too_many"`) || !strings.Contains(body, "600 times in this minute") || err != nil || after < 1 || after > 60 {
			t.Errorf("%s %s = %d %s, after %q", method, path, res.StatusCode, body, res.Header.Get("Retry-After"))
		}
	}
	for path, name := range map[string]string{"/mcp": "list_tasks", "/mcp/write": "list_tasks"} {
		if text, wrong := w.used(t, path, w.keys["fixer"], name, "{}"); !wrong || !strings.Contains(text, "too_many: The agent has called Giteon 600 times in this minute. It can go on in the next one.") {
			t.Errorf("%s says %q", path, text)
		}
	}
	// Others go on, and so does everything that is no call.
	w.call(t, nobody, "GET", "/api/v1/tasks", "", 200, apitest.Tasks, withKey(w.keys["scout"]))
	w.call(t, nobody, "GET", "/api/v1/tasks", "", 401, "", withKey("giteon_agent_nobody"))
	w.want(t, w.alice, page7, 200)
	if res, body := w.speak(t, "/mcp", w.keys["fixer"], message("tools/list", "")); res.StatusCode != 200 || !strings.Contains(body, "list_tasks") {
		t.Errorf("the list of tools = %d %s", res.StatusCode, body)
	}
}
