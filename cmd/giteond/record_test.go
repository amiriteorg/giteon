package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/gateway"
	"github.com/amiriteorg/giteon/internal/record"
)

// recorded returns what the record of a repository says after an entry, each in a few words. It checks that nobody has changed it, and that
// each end names its beginning.
func (s *server) recorded(t *testing.T, repository, after int64) (list []string) {
	t.Helper()
	var b bytes.Buffer
	if err := record.Copy(t.Context(), &b, s.pool, repository, 0); err != nil {
		t.Fatal(err)
	} else if _, _, err := record.Check(bytes.NewReader(b.Bytes()), ""); err != nil {
		t.Error(err)
	}
	begun := map[int64]string{}
	for text := range strings.Lines(b.String()) {
		var line struct{ Entry record.Entry }
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatal(err)
		}
		if end := line.Entry; begins[end.What] != "" {
			for _, number := range end.Ends {
				if begun[number] != about(begins[end.What], end) {
					t.Errorf("entry %d ends entry %d, which is %q: %s", end.Number, number, begun[number], text)
				}
				delete(begun, number)
			}
			if len(end.Ends) == 0 {
				t.Errorf("an end without a beginning: %s", text)
			}
		} else if begun[end.Number] = about(end.What, end); end.Ends != nil {
			t.Errorf("this is no end: %s", text)
		}
		if line.Entry.Number > after {
			list = append(list, inWords(line.Entry))
		}
	}
	return list
}

// begins says how each end began.
var begins = map[string]string{record.Pushed: record.Pushing, record.Proposed: record.Proposing, record.Unproposed: record.Proposing, record.Described: record.Describing,
	record.Undescribed: record.Describing, record.Merged: record.Merging, record.Unmerged: record.Merging}

func about(what string, e record.Entry) string {
	about := fmt.Sprint(what, e.Person, e.Agent, e.Issue, e.Branch)
	for _, r := range e.Refs {
		about += r.Name + r.Before + r.After
	}
	return about
}

func inWords(e record.Entry) string {
	short := func(id string) string { return id[:min(len(id), 6)] }
	s := e.What
	if e.Person > 0 {
		s += fmt.Sprint(" by ", e.Person)
	}
	if e.Agent != "" {
		s += " " + e.Agent
	}
	if e.Agents != nil {
		s += fmt.Sprint(" ", e.Agents)
	}
	if e.Issue > 0 {
		s += fmt.Sprint(" #", e.Issue)
	}
	if e.Pull > 0 {
		s += fmt.Sprint(" !", e.Pull)
	}
	if e.Branch != "" {
		s += " " + e.Branch
	}
	if e.Into != "" {
		s += " into " + e.Into
	}
	if e.Commit != "" {
		s += " " + short(e.Commit)
	}
	for _, r := range e.Refs {
		how := "?"
		if r.Taken != nil {
			how = map[bool]string{true: "yes", false: "no"}[*r.Taken]
		}
		s += fmt.Sprintf(" %s %s..%s %s", r.Name, short(r.Before), short(r.After), how)
	}
	if !e.Until.IsZero() {
		s += " for " + e.Until.Sub(e.At).Round(time.Hour).String()
	}
	return s
}

// says compares the record with what it should say. An entry can come a moment after the answer.
func (s *server) says(t *testing.T, repository, after int64, want ...string) {
	t.Helper()
	var got []string
	for range 100 {
		if got = s.recorded(t, repository, after); len(got) >= len(want) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the record says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// alter changes the form of the database.
func (s *server) alter(t *testing.T, sql string) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

// past returns the part of an issue's page that says what has happened, as HTML and as text.
func (s *server) past(t *testing.T, c *http.Client) (part, text string) {
	t.Helper()
	_, part, _ = strings.Cut(s.want(t, c, page7, 200), `<section class="past"`)
	part, _, _ = strings.Cut(part, "</section>")
	return part, strings.NewReplacer(" ,", ",", " .", ".").Replace(plainText(part))
}

func TestRecordOfAccess(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	s.forge.set(func() { s.forge.members[4] = []int64{alice, bob} })
	id, _ := s.newAgent(t, a, "fixer")
	his, _ := s.newAgent(t, b, "bobs-agent")
	stays, _ := s.newAgent(t, a, "scout")
	access := func(c *http.Client, method, repository, agent, body string, status int) {
		t.Helper()
		s.call(t, c, method, "/api/v1/repos/"+repository+"/agents/"+agent, body, status, "")
	}
	access(a, "PUT", "4", id, in(time.Hour), 200)
	access(a, "PUT", "4", id, in(48*time.Hour), 200)
	access(a, "PUT", "1", id, in(time.Hour), 200)
	access(a, "PUT", "2", id, in(time.Hour), 200)
	access(a, "PUT", "4", his, in(time.Hour), 200)
	access(a, "PUT", "1", stays, in(time.Hour), 200)
	s.exec(t, "UPDATE agent_access SET expires_at = now() WHERE repository_id = 2") // so nothing ends there any more
	// None of this may be done, so none of it is in the record.
	access(b, "PUT", "4", his, in(time.Hour), 403)
	access(b, "DELETE", "4", id, "", 404)
	access(a, "PUT", "4", id, in(-time.Hour), 400)
	s.call(t, b, "POST", "/api/v1/agents/"+id+"/key", "", 404, "")
	s.call(t, b, "DELETE", "/api/v1/agents/"+id, "", 404, "")

	s.call(t, a, "POST", "/api/v1/agents/"+id+"/key", "", 200, apitest.Key)
	access(b, "DELETE", "4", his, "", 204)
	access(a, "DELETE", "1", id, "", 204)
	s.call(t, a, "DELETE", "/api/v1/agents/"+id, "", 204, "")
	s.says(t, 4, 0, "allowed by 7 fixer for 1h0m0s", "allowed by 7 fixer for 48h0m0s", "allowed by 7 bobs-agent for 1h0m0s", "new_key by 7 fixer",
		"disallowed by 8 bobs-agent", "disallowed by 7 fixer")
	s.says(t, 1, 0, "allowed by 7 fixer for 1h0m0s", "allowed by 7 scout for 1h0m0s", "new_key by 7 fixer", "disallowed by 7 fixer")
	s.says(t, 2, 0, "allowed by 7 fixer for 1h0m0s")
	access(a, "DELETE", "1", stays, "", 204) // the other one still had its access
}

func TestRecordOfATask(t *testing.T) {
	w := newWork(t)
	said := int64(len(w.recorded(t, 1, 0)))
	w.give(t, "fixer", "scout")
	read := func(agent string) {
		w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, agent), "", 200, apitest.Task, withKey(w.leases[agent]))
	}
	read("fixer")
	read("fixer") // the second time says nothing new
	first := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	w.propose(t, "fixer", first, 201)
	w.propose(t, "fixer", first, 200)
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "Count them", ""), 200)
	w.propose(t, "scout", offer("agents/scout/count", name("a2"), "Count them", ""), 409) // refused before Giteon asks the forge for anything
	w.change(func(c *content) { c.pulls[0].updated = time.Now().Add(-time.Minute) })
	seen := w.seen(t, "fixer")
	if status, _ := w.merge(t, w.alice, "fixer", "something else"); status != 422 {
		t.Errorf("a stale page: %d", status)
	}
	if status, _ := w.merge(t, w.bob, "fixer", seen); status < 400 {
		t.Errorf("bob: %d", status)
	}
	w.change(func(c *content) { c.unmerged = "a rule" })
	if status, _ := w.merge(t, w.alice, "fixer", seen); status != 422 {
		t.Errorf("against a rule: %d", status)
	}
	w.change(func(c *content) { c.unmerged = "" })
	if status, _ := w.merge(t, w.alice, "fixer", seen); status != 303 {
		t.Errorf("merging: %d", status)
	}
	if status, _ := w.post(t, w.alice, page7+"/end", nil); status != 303 {
		t.Errorf("ending: %d", status)
	}
	// What an agent pushes belongs to the issue if it has proposed that branch for it.
	for _, branch := range []string{"agents/fixer/count", "agents/fixer/other"} {
		w.write(t, 1, record.Entry{What: record.Pushing, Agent: "fixer", Refs: []record.Ref{{Name: branch, After: name(branch)}}})
	}
	m, one, two := name("m2")[:6], name("a1")[:6], name("a2")[:6]
	w.says(t, 1, said,
		"given by 7 [fixer scout] #7 into main "+m+" for 720h0m0s",
		"read fixer #7",
		"proposing fixer #7 agents/fixer/count "+one, "proposed fixer #7 !100 agents/fixer/count "+one,
		"proposing fixer #7 agents/fixer/count "+two, "proposed fixer #7 !100 agents/fixer/count "+two,
		"merging by 7 fixer #7 !100 agents/fixer/count into main "+two, "unmerged by 7 fixer #7 !100 agents/fixer/count into main "+two,
		"merging by 7 fixer #7 !100 agents/fixer/count into main "+two, "merged by 7 fixer #7 !100 agents/fixer/count into main "+two,
		"ended by 7 #7", "pushing fixer agents/fixer/count .."+name("agents/fixer/count")[:6]+" ?", "pushing fixer agents/fixer/other .."+name("agents/fixer/other")[:6]+" ?")

	// Everybody who sees the issue can read what happened with it. Only those who may write get all of it.
	w.exec(t, "DELETE FROM agent_access") // the names of people are there without any agent
	for who, c := range map[string]*http.Client{"alice": w.alice, "bob": w.bob} {
		past, text := w.past(t, c)
		for _, want := range []string{"alice gave it to fixer and scout, to begin at " + name("m2")[:10] + " on main", "fixer got the text of the issue", "fixer proposed " + name("a1")[:10] + " as #100",
			"alice asked to merge " + name("a2")[:10] + " of fixer, #100, into main, but the forge refused", "alice merged " + name("a2")[:10] + " of fixer, #100, into main", "alice ended it for all", "fixer pushed " + name("agents/fixer/count")[:10] + " to agents/fixer/count. Giteon hasn't heard whether the forge took it"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s doesn't read %q: %s", who, want, text)
			}
		}
		if got := strings.Contains(past, "/record"); got != (who == "alice") {
			t.Errorf("%s gets the link to the copy: %v", who, got)
		}
		if strings.Contains(past, "Only the newest") || strings.Contains(past, "agents/fixer/other") {
			t.Errorf("for %s: %s", who, text)
		}
	}
	w.exec(t, `INSERT INTO records SELECT repository_id, number + n, number + n, issue, branches, entry, hash FROM records, generate_series(100, 149) n WHERE number = $1`, said+2)
	if part, text := w.past(t, w.bob); !strings.Contains(text, "Only the newest are here") || strings.Contains(text, "gave it to") || strings.Contains(part, "/record") {
		t.Errorf("50 more: %s", part)
	}
}

// write puts an entry into the record.
func (s *server) write(t *testing.T, repository int64, e record.Entry) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error { return record.Add(t.Context(), tx, repository, e) }); err != nil {
		t.Fatal(err)
	}
}

func TestRecordOfPushes(t *testing.T) {
	w := newWorking(t)
	said := int64(len(w.recorded(t, 1, 0)))
	serve := w.forge.git
	answers := func(how func(rw http.ResponseWriter, r *http.Request)) {
		w.forge.set(func() {
			w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					_, _ = io.Copy(io.Discard, r.Body)
					how(rw, r)
				}
			}
		})
	}
	result := func(rw http.ResponseWriter) {
		rw.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	}
	head := w.head[:6]
	want := func(entries ...string) {
		t.Helper()
		w.says(t, 1, said, entries...)
		said += int64(len(entries))
	}
	do := func(list string) outcome {
		return send(t, "POST", w.plain(t)+push, w.token, -1, strings.NewReader(list))
	}

	do(w.list + w.pack)
	want("pushing worker agents/worker/new .."+head+" ?", "pushed worker agents/worker/new .."+head+" yes")
	do(w.commands("refs/heads/agents/worker/new", "refs/heads/agents/worker/next") + w.pack)
	want("pushing worker agents/worker/new .."+head+" ? agents/worker/next .."+head+" ?", "pushed worker agents/worker/new .."+head+" no agents/worker/next .."+head+" yes")
	do(w.commands("refs/heads/main") + w.pack) // this never gets to the forge
	do("0000")                                 // and this changes nothing
	env, dir := w.gitEnv(t, w.token), t.TempDir()
	git(t, dir, env, "clone", "-q", w.URL+"/git/1.git", "work")
	git(t, filepath.Join(dir, "work"), env, "push", "-q", "origin", ":refs/heads/agents/worker/new") // Git wants the report in bands
	want("pushing worker agents/worker/new "+head+".. ?", "pushed worker agents/worker/new "+head+".. yes")

	answers(func(rw http.ResponseWriter, _ *http.Request) { http.Error(rw, "no", http.StatusForbidden) })
	if got := do(w.list + w.pack); got.status != 403 {
		t.Errorf("= %+v", got)
	}
	want("pushing worker agents/worker/new .."+head+" ?", "pushed worker agents/worker/new .."+head+" no")
	unknown := "pushing worker agents/worker/new .." + head + " ?"
	for name, how := range map[string]func(rw http.ResponseWriter, r *http.Request){
		"broken": func(rw http.ResponseWriter, _ *http.Request) { http.Error(rw, "no", http.StatusInternalServerError) },
		"cut off": func(rw http.ResponseWriter, _ *http.Request) {
			result(rw)
			_, _ = io.WriteString(rw, "000eunpack ok\n")
			_ = http.NewResponseController(rw).Flush()
			panic(http.ErrAbortHandler)
		},
		"without a report": func(rw http.ResponseWriter, _ *http.Request) { result(rw) },
	} {
		answers(how)
		do(w.list + w.pack)
		time.Sleep(200 * time.Millisecond) // nothing more comes
		t.Log(name)
		want(unknown)
	}
	// The client goes away before it has read anything, and the forge has done it nevertheless.
	answers(func(rw http.ResponseWriter, _ *http.Request) {
		result(rw)
		_, _ = io.WriteString(rw, "000eunpack ok\n0024ok refs/heads/agents/worker/new\n0000")
	})
	gone := recorderThatFails{http.Header{}}
	r, _ := http.NewRequestWithContext(t.Context(), "POST", push, strings.NewReader(w.list+w.pack))
	r.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	r.Header.Set("Authorization", "Bearer "+w.token)
	w.ServeHTTP(gone, r)
	want(unknown, "pushed worker agents/worker/new .."+head+" yes")

	// If the end can't be written down, the agent still gets its answer, and somebody is told.
	w.forge.set(func() { w.forge.git = serve })
	w.alter(t, `ALTER TABLE records ADD CHECK (entry NOT LIKE '%"what":"pushed"%') NOT VALID`)
	if got := do(w.list + w.pack); !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("= %+v", got)
	}
	waitFor(t, "the log", func() bool { return strings.Contains(w.log.String(), "the record doesn't say how a push ended") })
	want(unknown)
}

// An agent can't push so that the record says something else than what has happened.
func TestPushesThatHideSomething(t *testing.T) {
	w := newWorking(t)
	said := int64(len(w.recorded(t, 1, 0)))
	address := w.plain(t) + push
	const x, y, nothing = "refs/heads/agents/worker/x", "refs/heads/agents/worker/y", "0000000000000000000000000000000000000000"
	first, made := w.head, strings.Repeat("1", 40)
	second := git(t, w.bare, nil, "commit-tree", "-p", first, "-m", "second", "main^{tree}")
	git(t, w.bare, nil, "update-ref", x, first)
	do := func(wants string, commands ...string) outcome {
		t.Helper()
		body := list(wants, commands...)
		if slices.ContainsFunc(commands, func(c string) bool { return !strings.Contains(c, " "+nothing+" ") }) { // for a deletion, no objects follow
			body += w.pack
		}
		return send(t, "POST", address, w.token, -1, strings.NewReader(body))
	}
	at := func(ref, commit string) {
		t.Helper()
		if got, _ := tryGit(t, w.bare, nil, "for-each-ref", "--format=%(objectname)", ref); strings.TrimSpace(got) != commit {
			t.Errorf("%s is at %q, want %q", ref, strings.TrimSpace(got), commit)
		}
	}
	for name, tc := range map[string]struct {
		got    outcome
		status int
		want   string
	}{
		"twice":                    {do("report-status", first+" "+nothing+" "+x, second+" "+first+" "+x), 400, "a ref is there twice"},
		"without a report":         {do("side-band-64k", first+" "+nothing+" "+x), 400, "doesn't ask for a report"},
		"a commit that isn't":      {do("report-status", made+" "+nothing+" "+x), 200, "ng " + x + " it is at another commit. Fetch that first"},
		"another commit":           {do("report-status", second+" "+nothing+" "+x), 200, "ng " + x + " it is at another commit"},
		"no commit":                {do("report-status", nothing+" "+nothing+" "+x), 200, "ng " + x + " it is at another commit"},
		"what isn't there":         {do("report-status", made+" "+nothing+" "+y), 200, "ng " + y + " there is no such branch"},
		"one of two":               {do("report-status", made+" "+nothing+" "+x, nothing+" "+first+" "+y), 200, "ng " + y + " nothing was pushed, because another ref was refused"},
		"with a name in Latin-1":   {do("report-status", nothing+" "+first+" "+x+"\xe9"), 200, "the name of a branch has to be valid UTF-8"},
		"with other spaces":        {do("\vreport-status", nothing+" "+first+" "+y), 400, "odd characters"},
		"without a wish for bands": {do("report-status side-band-64k\v", nothing+" "+first+" "+y), 400, "odd characters"},
		"with a name that is long": {do("report-status", nothing+" "+first+" "+x+strings.Repeat("x", 241)), 200, "the name of a branch can have at most 255 bytes"},
	} {
		if tc.got.status != tc.status || !strings.Contains(tc.got.answer, tc.want) {
			t.Errorf("%s = %+v, want %q", name, tc.got, tc.want)
		}
	}
	at(x, first)
	at(y, "")
	w.says(t, 1, said)
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return strings.HasPrefix(call, "GET /api/v1/repos/owner/repo-1/branches/") }
	})
	if got := do("report-status", first+" "+nothing+" "+x); got.status != 503 {
		t.Errorf("when the forge doesn't say where it is = %+v", got)
	}
	w.forge.set(func() { w.forge.refuse = nil })
	at(x, first)
	// Controls. Git's server doesn't know the band that the last one asks for, so its report comes without.
	if got := do("report-status", first+" "+nothing+" "+x, nothing+" "+first+" "+y); !strings.Contains(got.answer, "ok "+x) || !strings.Contains(got.answer, "ok "+y) {
		t.Errorf("control = %+v", got)
	}
	do("report-status side-band", first+" "+second+" "+y)
	at(x, "")
	at(y, second)
	a, b := first[:6], second[:6]
	w.says(t, 1, said, "pushing worker agents/worker/x "+a+".. ? agents/worker/y .."+a+" ?", "pushed worker agents/worker/x "+a+".. yes agents/worker/y .."+a+" yes",
		"pushing worker agents/worker/y "+a+".."+b+" ?", "pushed worker agents/worker/y "+a+".."+b+" yes")
}

// An agent that hangs up can't keep the record from saying how its push ended. One that still waits for its turn ends with that.
func TestRecordOfAPushWithoutTheAgent(t *testing.T) {
	w := newWorking(t)
	said := int64(len(w.recorded(t, 1, 0)))
	head := w.head[:6]
	const x = "refs/heads/agents/worker/x"
	git(t, w.bare, nil, "update-ref", x, w.head)
	address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: time.Minute, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute}) + push
	came, goOn := make(chan struct{}, 9), make(chan struct{})
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
			sent, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			rw.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			if string(sent) != w.list+w.pack {
				if string(sent) == w.list+w.pack[:len(w.pack)-1] {
					_, _ = io.WriteString(rw, "000funpack eof\n002bng refs/heads/agents/worker/new an end\n0000")
				} else if !strings.Contains(string(sent), x) || !strings.HasSuffix(string(sent), "\x00report-status000") {
					t.Errorf("the forge has got %q", sent)
				}
				return // as Git does for a list without its end
			}
			_, _ = io.WriteString(rw, "000eunpack ok\n")
			_ = http.NewResponseController(rw).Flush()
			came <- struct{}{}
			select {
			case <-goOn:
				for _, part := range []string{"0024", "ok ", "refs/", "heads/", "agents/", "worker/", "new\n", "0000"} { // Giteon notices on the way that it can't pass them on
					_, _ = io.WriteString(rw, part)
					_ = http.NewResponseController(rw).Flush()
					time.Sleep(20 * time.Millisecond)
				}
			case <-r.Context().Done():
			}
		}
	})
	begin := func(body string) (hangUp func()) {
		ctx, cancel := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, "POST", address, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
		req.Header.Set("Authorization", "Bearer "+w.token)
		go func() {
			if res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req); err == nil {
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
			}
		}()
		return cancel
	}
	pushing, pushed := "pushing worker agents/worker/new .."+head+" ?", "pushed worker agents/worker/new .."+head
	deleting, deleted := "pushing worker agents/worker/x "+head+".. ?", "pushed worker agents/worker/x "+head+".. no"
	first := begin(w.list + w.pack)
	allStand(t, 1, came)
	second := begin(w.list + w.pack)
	w.says(t, 1, said, pushing, pushing)
	third := begin(list("report-status", w.head+" "+strings.Repeat("0", 40)+" "+x))
	w.says(t, 1, said, pushing, pushing, deleting)
	first()
	second()
	w.says(t, 1, said, pushing, pushing, deleting, pushed+" no")
	third()
	w.says(t, 1, said, pushing, pushing, deleting, pushed+" no", deleted)
	close(goOn)
	w.says(t, 1, said, pushing, pushing, deleting, pushed+" no", deleted, pushed+" yes")
	if len(came) > 0 {
		t.Error("one that waited has gone to the forge as a whole")
	}
}

// list is the first part of a push.
func list(capabilities string, commands ...string) (list string) {
	capabilities = "\x00" + capabilities
	for _, command := range commands {
		list += fmt.Sprintf("%04x%s%s", len(command)+len(capabilities)+4, command, capabilities)
		capabilities = ""
	}
	return list + "0000"
}

// streams lets the forge give a push to Git while it comes, as Forgejo does. Then it takes some time before it answers. Each push that Git is
// done with is in done.
func (w *working) streams(takes time.Duration) (done chan struct{}) {
	serve := w.forge.git
	done = make(chan struct{}, 9)
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" {
				serve(rw, r)
				return
			}
			rw.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			var late bytes.Buffer
			cmd := exec.CommandContext(r.Context(), "git", "receive-pack", "--stateless-rpc", w.bare)
			cmd.Stdin, cmd.Stdout = r.Body, rw
			if takes > 0 {
				cmd.Stdout = &late
			}
			_ = cmd.Run()
			done <- struct{}{}
			select {
			case <-time.After(takes):
				_, _ = rw.Write(late.Bytes())
			case <-r.Context().Done():
			}
		}
	})
	return done
}

// An agent stops in the middle of a push, or after its end without saying that it is one. What the forge makes of that is in the record.
func TestRecordOfAPushThatStops(t *testing.T) {
	t.Parallel()
	w := newWorking(t)
	said := int64(len(w.recorded(t, 1, 0)))
	nothing, head := strings.Repeat("0", 40), w.head[:6]
	w.streams(0)
	address := w.limited(t, gateway.Limits{Idle: time.Second, Again: time.Minute, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute}) + push
	for i, tc := range []struct {
		name, body string
		hangUp     bool
		status     int
		taken      string
	}{
		{"after its list", "", true, 0, "no"},
		{"after its list, and waits", "", false, 408, "no"},
		{"in the middle", w.pack[:9], true, 0, "no"},
		{"in the middle, and waits", w.pack[:9], false, 408, "no"},
		{"without an end", w.pack, true, 0, "no"},
		{"without an end, and waits", w.pack, false, 408, "no"},
		{"after one byte more", w.pack + "x", true, 0, "yes"},
		{"after one byte more, and waits", w.pack + "x", false, 408, "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := fmt.Sprint("agents/worker/", i)
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			from, to := io.Pipe()
			defer to.Close()
			req, _ := http.NewRequestWithContext(ctx, "POST", address, from)
			req.Header.Set("Authorization", "Bearer "+w.token)
			status := make(chan int, 1)
			go func() {
				res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
				if err != nil {
					status <- 0
					return
				}
				_ = res.Body.Close()
				status <- res.StatusCode
			}()
			go func() {
				_, _ = io.WriteString(to, list("report-status", nothing+" "+w.head+" refs/heads/"+branch)+tc.body)
			}()
			pushing := "pushing worker " + branch + " .." + head + " ?"
			w.says(t, 1, said, pushing)
			if tc.hangUp {
				time.Sleep(200 * time.Millisecond) // all of it has come by then
				hangUp()
				_ = to.CloseWithError(io.ErrUnexpectedEOF) // ends the client here, and isn't sent
			}
			select {
			case got := <-status:
				if got != tc.status {
					t.Errorf("the answer is %d, want %d", got, tc.status)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("no answer")
			}
			w.says(t, 1, said, pushing, "pushed worker "+branch+" .."+head+" "+tc.taken)
			said += 2
			if there := strings.Contains(w.refs(t, w.bare), branch); there != (tc.taken == "yes") {
				t.Errorf("the branch is there: %v", there)
			}
		})
	}
}

// Somebody can send much more than a push. The forge answers once it is done with the push, and hangs up because it doesn't want the rest.
// Giteon has the end of a long answer nevertheless, also if the agent takes its time.
func TestRecordOfALongAnswer(t *testing.T) {
	t.Parallel()
	w := newWorking(t)
	said, done := int64(len(w.recorded(t, 1, 0))), w.streams(200*time.Millisecond) // by then, all of it is on its way
	address := w.limited(t, gateway.Limits{Idle: 2 * time.Second, Again: time.Minute, Wanted: 1 << 20, Pushed: 8 << 20, Most: 9, Turns: 1, Turn: time.Minute}) + push
	kept := &http.Transport{} // net/http reads the rest of a push before it answers, but only if the connection stays
	defer kept.CloseIdleConnections()
	for i, tc := range []struct {
		name, wants string
		more        int // times 10,000 bytes. The forge's server reads 256 KiB of it before it hangs up, and Giteon's as much before it answers
		late        bool
	}{
		{"control", "report-status side-band-64k", 0, false},
		{"much more, and then nothing", "report-status side-band-64k", 60, false},
		{"much more, and some bytes later", "report-status side-band-64k", 60, true},
		{"without bands", "report-status", 60, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const branches = 180 // with names of 250 bytes, so that a part of the answer comes only after what is read at once
			prefix := fmt.Sprintf("agents/worker/%d/", i)
			var commands []string
			for n := range branches {
				commands = append(commands, fmt.Sprintf("%s %s refs/heads/%s%0234d", strings.Repeat("0", 40), w.head, prefix, n))
			}
			from, to := io.Pipe()
			defer to.Close()
			pushed := make(chan outcome, 1)
			go func() { pushed <- sendOver(t, kept, "POST", address, w.token, -1, from) }()
			go func() {
				_, _ = io.WriteString(to, list(tc.wants, commands...)+w.pack)
				for range tc.more {
					_, _ = io.WriteString(to, strings.Repeat("x", 10_000))
				}
				if tc.more == 0 {
					_ = to.Close()
				}
			}()
			allStand(t, 1, done)
			if tc.late {
				time.Sleep(time.Second) // net/http hangs up half a second after the answer
				go func() {
					for range 9 {
						if _, err := io.WriteString(to, "x"); err != nil {
							return
						}
						time.Sleep(20 * time.Millisecond)
					}
				}()
			}
			got := await(t, pushed)
			if complete := got.err == nil && strings.Count(got.answer, "ok refs/heads/") == branches; tc.more == 0 && !complete {
				t.Errorf("= %+v", got)
			}
			if there := strings.Count(w.refs(t, w.bare), prefix); there != branches {
				t.Errorf("%d branches are there", there)
			}
			for range 100 {
				if len(w.recorded(t, 1, said)) == 2 {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			entries := w.recorded(t, 1, said)
			if said += int64(len(entries)); len(entries) != 2 || strings.Count(entries[1], " yes") != branches {
				t.Errorf("the record has %d entries: %.500q", len(entries), entries)
			}
		})
	}
}

// The access ends while an agent pushes. It can't send anything more then, but the forge has a while to say what it has done.
func TestRecordWhenTheAccessEnds(t *testing.T) {
	taken := func(t *testing.T, w *working) { w.exec(t, "DELETE FROM agent_access") }
	renamed := func(_ *testing.T, w *working) { w.forge.set(func() { w.forge.names[1] = "new" }) }
	const short, long = 300 * time.Millisecond, time.Minute
	for name, tc := range map[string]struct {
		more   string // after the list
		all    bool   // it says that this is the end
		takes  time.Duration
		change func(t *testing.T, w *working) // nil if the time of its lease is over
		status int
		answer string
		want   string // "" if Giteon hasn't heard how it ended
		there  bool
	}{
		"in the middle":                       {"PACK", false, 0, taken, 401, "not valid", "no", false},
		"after its list":                      {"", false, 0, taken, 401, "not valid", "no", false},
		"one byte too much":                   {"all x", false, short, taken, 401, "not valid", "yes", true},
		"one byte too much, until its time":   {"all x", false, 0, nil, 401, "not valid", "yes", true},
		"one byte too much, and a new name":   {"all x", false, short, renamed, 409, "another name", "", true},
		"all of it":                           {"all ", true, short, taken, 200, "ok refs/heads/agents/worker/new", "yes", true},
		"all of it, and the forge needs long": {"all ", true, long, taken, 401, "not valid", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorking(t)
			said, done := int64(len(w.recorded(t, 1, 0))), w.streams(tc.takes)
			address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: 50 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute, Last: 2 * time.Second}) + push
			if tc.change == nil {
				w.exec(t, "UPDATE leases SET expires_at = now() + interval '2 seconds'")
			}
			from, to := io.Pipe()
			defer to.Close()
			pushed := make(chan outcome, 1)
			go func() { pushed <- send(t, "POST", address, w.token, -1, from) }()
			go func() {
				_, _ = io.WriteString(to, w.list+strings.Replace(tc.more, "all ", w.pack, 1))
				if tc.all {
					_ = to.Close()
				}
			}()
			pushing := "pushing worker agents/worker/new .." + w.head[:6] + " ?"
			w.says(t, 1, said, pushing)
			if tc.all {
				allStand(t, 1, done)
			} else if tc.there {
				waitFor(t, "the branch", func() bool { return strings.Contains(w.refs(t, w.bare), "agents/worker/new") })
			} else {
				time.Sleep(500 * time.Millisecond) // Git has looked at what has come
			}
			began := time.Now()
			if tc.change != nil {
				tc.change(t, w)
			}
			if got := await(t, pushed); got.err != nil || got.status != tc.status || !strings.Contains(got.answer, tc.answer) {
				t.Errorf("= %+v, want %d with %q", got, tc.status, tc.answer)
			}
			if took := time.Since(began); (took > 2*time.Second) != (tc.takes == long) && tc.change != nil || took > 5*time.Second {
				t.Errorf("it has ended after %v", took)
			}
			want := []string{pushing}
			if tc.want != "" {
				want = append(want, "pushed worker agents/worker/new .."+w.head[:6]+" "+tc.want)
			}
			w.says(t, 1, said, want...)
			if there := strings.Contains(w.refs(t, w.bare), "agents/worker/new"); there != tc.there {
				t.Errorf("the branch is there: %v", there)
			}
		})
	}
}

// The first entry of a push can wait for others. If the access ends meanwhile, the push doesn't begin any more.
func TestNoPushBeginsAfterTheAccess(t *testing.T) {
	for name, tc := range map[string]struct {
		lasts  string
		status int
		taken  string
	}{"control: it goes on": {"1 minute", 200, "yes"}, "it ends": {"2 seconds", 401, "no"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorking(t)
			said, done := int64(len(w.recorded(t, 1, 0))), w.streams(0)
			address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: time.Minute, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute, Last: time.Minute}) + push
			other, err := w.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := other.Exec(t.Context(), "SELECT pg_advisory_xact_lock(hashtextextended('records of 1', 0))"); err != nil {
				t.Fatal(err)
			}
			w.exec(t, "UPDATE leases SET expires_at = now() + interval '"+tc.lasts+"'")
			pushed := make(chan outcome, 1)
			go func() { pushed <- send(t, "POST", address, w.token, -1, strings.NewReader(w.list+w.pack+"x")) }() // all that Git needs, and more
			time.Sleep(2500 * time.Millisecond)
			if len(done)+len(pushed) > 0 {
				t.Error("it doesn't wait for its first entry")
			}
			if err := other.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := await(t, pushed); got.status != tc.status {
				t.Errorf("= %+v, want %d", got, tc.status)
			}
			change := " worker agents/worker/new .." + w.head[:6]
			w.says(t, 1, said, "pushing"+change+" ?", "pushed"+change+" "+tc.taken)
			if asked := len(done) > 0; asked != (tc.taken == "yes") {
				t.Errorf("the forge was asked: %v", asked)
			}
		})
	}
}

// Giteon has looked at the repository when the list of a push comes, and refuses it. If it could be allowed afterwards, it stays refused,
// because nobody has asked the forge where the branches are that it deletes.
func TestDeletionsThatWereRefused(t *testing.T) {
	const ref = "refs/heads/agents/worker/0"
	for name, tc := range map[string]struct {
		before, then func(w *working)
		reason       string
	}{
		"the repository was empty":  {func(w *working) { w.forge.push(1, "refs/heads/main", "") }, func(w *working) { w.forge.push(1, "refs/heads/main", "a1") }, "the repository is empty"},
		"it was the default branch": {func(w *working) { w.forge.set(func() { w.forge.main[1] = "agents/worker/0" }) }, func(w *working) { w.forge.set(func() { delete(w.forge.main, 1) }) }, "this is the repository's default branch"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorking(t)
			said := int64(len(w.recorded(t, 1, 0)))
			git(t, w.bare, nil, "update-ref", ref, w.head)
			stands := make(chan struct{}, 9)
			handler := w.gateway(gateway.Limits{Idle: time.Minute, Again: time.Minute, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute})
			deletes := func(commit string) string {
				return list("report-status", commit+" "+strings.Repeat("0", 40)+" "+ref)
			}
			tc.before(w)
			from, to := io.Pipe()
			pushed, all := make(chan outcome, 1), deletes(strings.Repeat("1", 40))
			address := hurried(t, noticing(handler, 50, stands)) + push
			go func() { pushed <- send(t, "POST", address, w.token, -1, from) }()
			_, _ = io.WriteString(to, all[:50])
			allStand(t, 1, stands)
			tc.then(w)
			_, _ = io.WriteString(to, all[50:])
			_ = to.Close()
			if got := await(t, pushed); got.status != 200 || !strings.Contains(got.answer, "ng "+ref+" "+tc.reason) {
				t.Errorf("= %+v, want %q", got, tc.reason)
			}
			if !strings.Contains(w.refs(t, w.bare), ref) {
				t.Error("the branch is gone")
			}
			w.says(t, 1, said)
			// Control: nothing forbids it any more, and with the right commit it goes.
			for _, c := range []struct{ commit, want string }{{strings.Repeat("1", 40), "it is at another commit"}, {w.head, "ok " + ref}} {
				if got := send(t, "POST", address, w.token, -1, strings.NewReader(deletes(c.commit))); got.status != 200 || !strings.Contains(got.answer, c.want) {
					t.Errorf("control: %+v, want %q", got, c.want)
				}
			}
		})
	}
}

// Giteon asks the forge about each branch that a push deletes. Meanwhile somebody takes the access away, or renames the repository.
func TestDeletionsWhenSomethingChanges(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, w *working)
		again  time.Duration
		status int
		want   string
	}{
		"nothing":                        {func(*testing.T, *working) {}, time.Minute, 200, "ok refs/heads/agents/worker/0"},
		"the access":                     {func(t *testing.T, w *working) { w.exec(t, "DELETE FROM agent_access") }, time.Minute, 401, "not valid"},
		"the access, and Giteon sees it": {func(t *testing.T, w *working) { w.exec(t, "DELETE FROM agent_access") }, 50 * time.Millisecond, 401, "not valid"},
		"the name":                       {func(_ *testing.T, w *working) { w.forge.set(func() { w.forge.names[1] = "new" }) }, time.Minute, 409, "another name"},
		"the default branch":             {func(_ *testing.T, w *working) { w.forge.set(func() { w.forge.main[1] = "agents/worker/0" }) }, time.Minute, 200, "ng refs/heads/agents/worker/0 this is the repository's default branch"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorking(t)
			said := int64(len(w.recorded(t, 1, 0)))
			address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: tc.again, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute}) + push
			var commands []string
			for n := range 3 {
				ref := fmt.Sprint("refs/heads/agents/worker/", n)
				git(t, w.bare, nil, "update-ref", ref, w.head)
				commands = append(commands, w.head+" "+strings.Repeat("0", 40)+" "+ref)
			}
			asked := 0
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if strings.HasPrefix(call, "GET /api/v1/repos/owner/repo-1/branches/") {
						if asked++; asked == 3 {
							tc.change(t, w)
							time.Sleep(200 * time.Millisecond)
						}
					}
					return false
				}
			})
			if got := send(t, "POST", address, w.token, -1, strings.NewReader(list("report-status", commands...))); got.status != tc.status || !strings.Contains(got.answer, tc.want) {
				t.Errorf("= %+v", got)
			}
			left, entries := 3, 0
			if name == "nothing" {
				left, entries = 0, 2
			}
			if refs := w.refs(t, w.bare); strings.Count(refs, "agents/worker/") != left {
				t.Errorf("%d branches have to be left: %s", left, refs)
			}
			if got := w.recorded(t, 1, said); len(got) != entries {
				t.Errorf("the record: %q", got)
			}
		})
	}
}

type recorderThatFails struct{ header http.Header }

func (r recorderThatFails) Header() http.Header       { return r.header }
func (r recorderThatFails) WriteHeader(int)           {}
func (r recorderThatFails) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// plain is giteond without TLS, for requests that are made by hand.
func (s *server) plain(t *testing.T) string { return hurried(t, s.giteond) }

// Nobody knows how a proposal ended until the forge has said it. The page says that too.
func TestRecordOfUnclearProposals(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	said := int64(len(w.recorded(t, 1, 0)))
	mine := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	one := name("a1")[:6]
	proposing, unproposed := "proposing fixer #7 agents/fixer/count "+one, "unproposed fixer #7 agents/fixer/count "+one
	w.forge.set(func() {
		w.forge.forbid = func(call string) bool { return call == "POST /api/v1/repos/owner/repo-1/pulls" }
	})
	w.propose(t, "fixer", mine, 403)
	w.says(t, 1, said, proposing, unproposed)
	w.forge.set(func() {
		w.forge.forbid = nil
		w.forge.refuse = func(call string) bool { return call == "POST /api/v1/repos/owner/repo-1/pulls" }
	})
	w.propose(t, "fixer", mine, 503)
	over := func() { w.exec(t, "UPDATE task_agents SET busy_until = busy_until - interval '1 minute'") }
	over()
	w.says(t, 1, said, proposing, unproposed, proposing)
	const unknown = "Giteon hasn't heard how that ended"
	if _, text := w.past(t, w.bob); !strings.Contains(text, "fixer asked to propose "+name("a1")[:10]+". "+unknown) {
		t.Errorf("the page: %s", text)
	}
	w.forge.set(func() { w.forge.refuse = nil })
	w.give(t, "fixer") // Giteon looks: there is none
	w.says(t, 1, said, proposing, unproposed, proposing, unproposed, "given by 7 [fixer] #7 into main "+name("m2")[:6]+" for 720h0m0s")
	if _, text := w.past(t, w.bob); strings.Contains(text, unknown) {
		t.Errorf("the page, after Giteon has looked: %s", text)
	}
	said = int64(len(w.recorded(t, 1, 0)))
	w.change(func(c *content) { c.lost = true })
	w.propose(t, "fixer", mine, 503)
	w.change(func(c *content) { c.lost = false })
	w.says(t, 1, said, proposing)
	over()
	w.propose(t, "fixer", mine, 200) // it finds the pull request, and has nothing new to propose then
	w.says(t, 1, said, proposing, "proposed fixer #7 !100 agents/fixer/count "+one)

	seen := w.seen(t, "fixer")
	w.change(func(c *content) { c.lost = true })
	if status, _ := w.merge(t, w.alice, "fixer", seen); status != 422 {
		t.Errorf("merging without an answer: %d", status)
	}
	w.change(func(c *content) { c.lost = false })
	w.says(t, 1, said+2, "merging by 7 fixer #7 !100 agents/fixer/count into main "+one)
	if text := plainText(w.want(t, w.bob, page7, 200)); !strings.Contains(text, unknown) || !strings.Contains(text, "Merged") {
		t.Errorf("the page, after a merge without an answer: %s", text)
	}
}

// The forge has said no to the second call, but nobody knows about the first one yet. So nobody knows whether there is a pull request.
func TestRecordOfTwoUnclearProposals(t *testing.T) {
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	w := newWork(t)
	w.give(t, "fixer")
	said := int64(len(w.recorded(t, 1, 0)))
	mine := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	proposing := "proposing fixer #7 agents/fixer/count " + name("a1")[:6]
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
	w.propose(t, "fixer", mine, 503)
	w.exec(t, "UPDATE task_agents SET busy_until = busy_until - interval '1 minute'")
	w.change(func(c *content) { // this could be it, but the forge doesn't say
		c.pulls = []pull{{number: 7001, state: "open", from: "x", source: 1, by: alice, updated: time.Now()}}
	})
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET "+pulls+"/7001" }
		w.forge.forbid = func(call string) bool { return call == "POST "+pulls }
	})
	w.propose(t, "fixer", mine, 403)
	failed := "unproposed" + strings.TrimPrefix(proposing, "proposing")
	w.says(t, 1, said, proposing, proposing, failed) // the second
	const unknown, no = "fixer asked to propose aaaa. Giteon hasn't heard how that ended", "fixer asked to propose aaaa, but that failed"
	page := func(hidden, failed int) {
		t.Helper()
		_, text := w.past(t, w.bob)
		text = strings.ReplaceAll(text, name("a1")[:10], "aaaa")
		if strings.Count(text, unknown) != hidden || strings.Count(text, no) != failed {
			t.Errorf("the page: %s", text)
		}
	}
	page(1, 1)
	w.forge.set(func() { w.forge.forbid = nil; w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
	w.change(func(c *content) { c.pulls = nil })
	w.propose(t, "fixer", mine, 503) // the first is settled now, and there is a third
	w.says(t, 1, said, proposing, proposing, failed, failed, proposing)
	page(1, 2)
	w.forge.set(func() { w.forge.refuse = nil })
	w.exec(t, "UPDATE task_agents SET busy_until = busy_until - interval '1 minute'")
	w.give(t, "fixer")
	w.says(t, 1, said, proposing, proposing, failed, failed, proposing, failed, "given by 7 [fixer] #7 into main "+name("m2")[:6]+" for 720h0m0s")
	page(0, 3)
}

// The forge doesn't say for a while whether there is a pull request from either of two calls. Then it says that there is none.
func TestRecordOfTwoCallsAtOnce(t *testing.T) {
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	w := newWork(t)
	w.give(t, "fixer")
	said := int64(len(w.recorded(t, 1, 0)))
	over := func() { w.exec(t, "UPDATE task_agents SET busy_until = busy_until - interval '1 minute'") }
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 503)
	over()
	w.change(func(c *content) { // this could be it, but the forge doesn't say
		c.pulls = []pull{{number: 7001, state: "open", from: "x", source: 1, by: alice, updated: time.Now()}}
	})
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET "+pulls+"/7001" || call == "POST "+pulls }
	})
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "Count them", ""), 503)
	over()
	w.forge.set(func() { w.forge.refuse = nil })
	w.give(t, "fixer")
	one, two := name("a1")[:6], name("a2")[:6]
	w.says(t, 1, said, "proposing fixer #7 agents/fixer/count "+one, "proposing fixer #7 agents/fixer/count "+two, "unproposed fixer #7 agents/fixer/count "+two,
		"given by 7 [fixer] #7 into main "+name("m2")[:6]+" for 720h0m0s")
	if _, text := w.past(t, w.bob); strings.Contains(text, "hasn't heard") {
		t.Errorf("the page: %s", text)
	}
}

// A call that fails before it asks the forge for anything says nothing about how an earlier one ended.
func TestRecordOfACallThatFailsEarly(t *testing.T) {
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	w := newWork(t)
	w.give(t, "fixer")
	said := int64(len(w.recorded(t, 1, 0)))
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 503)
	w.exec(t, "UPDATE task_agents SET busy_until = now()")
	w.change(func(c *content) { // this could be it, but the forge doesn't say
		c.pulls = []pull{{number: 7001, state: "open", from: "x", source: 1, by: alice, updated: time.Now()}}
	})
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "GET "+pulls+"/7001" } })
	w.propose(t, "fixer", offer("agents/fixer/count", name("a2"), "Count them", ""), 409) // the branch isn't there
	w.forge.set(func() { w.forge.refuse = nil })
	w.give(t, "fixer")
	one := " fixer #7 agents/fixer/count " + name("a1")[:6]
	w.says(t, 1, said, "proposing"+one, "unproposed"+one, "given by 7 [fixer] #7 into main "+name("m2")[:6]+" for 720h0m0s")
}

// The second call gets its pull request. Then the first one has made none, because the forge only opens one for a branch.
func TestRecordOfAnAnswerAtLast(t *testing.T) {
	const pulls = "/api/v1/repos/owner/repo-1/pulls"
	w := newWork(t)
	w.give(t, "fixer")
	said := int64(len(w.recorded(t, 1, 0)))
	mine := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "POST "+pulls } })
	w.propose(t, "fixer", mine, 503)
	w.exec(t, "UPDATE task_agents SET busy_until = now()")
	w.change(func(c *content) { // this could be it, but the forge doesn't say
		c.pulls = []pull{{number: 7001, state: "open", from: "x", source: 1, by: alice, updated: time.Now()}}
	})
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return call == "GET "+pulls+"/7001" } })
	number := field(t, w.propose(t, "fixer", mine, 201), "pull_request")
	one := " fixer #7 agents/fixer/count " + name("a1")[:6]
	w.says(t, 1, said, "proposing"+one, "proposing"+one, "proposed fixer #7 !"+number+" agents/fixer/count "+name("a1")[:6])
	if _, text := w.past(t, w.bob); strings.Contains(text, "hasn't heard") {
		t.Errorf("the page: %s", text)
	}
}

// A call takes so long that the next one begins, and that one finds out how it ended. The first says nothing about that later.
func TestRecordOfACallThatTakesTooLong(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	said, begun := int64(len(w.recorded(t, 1, 0))), false
	task := w.task(t, "fixer")
	mine := offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	propose := func(status int) {
		w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+task+"/proposals", mine, status, "", withKey(w.leases["fixer"]))
	}
	w.forge.set(func() {
		w.forge.forbid = func(call string) bool {
			if call != "POST /api/v1/repos/owner/repo-1/pulls" || begun {
				return false
			}
			begun = true
			w.exec(t, "UPDATE task_agents SET busy_until = now()")
			propose(201)
			return true
		}
	})
	propose(403)
	one := " fixer #7 agents/fixer/count " + name("a1")[:6]
	w.says(t, 1, said, "proposing"+one, "unproposed"+one, "proposing"+one, "proposed fixer #7 !100 agents/fixer/count "+name("a1")[:6])
}

// Giteon stops in the middle of two calls, one that has its answer and one that hasn't. The next one says nothing about how those ended.
func TestRecordOfACallThatWasCutOff(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	w.alter(t, "ALTER TABLE task_agents ADD CONSTRAINT cut CHECK (busy_until IS NOT NULL) NOT VALID") // so that their ends aren't written
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	w.exec(t, "UPDATE task_agents SET busy_until = now()")
	said := int64(len(w.recorded(t, 1, 0)))
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/issues/100" }
	})
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "Count them", ""), 503)
	w.alter(t, "ALTER TABLE task_agents DROP CONSTRAINT cut")
	w.forge.set(func() { w.forge.refuse = nil })
	last := offer("agents/fixer/count", w.commits("agents/fixer/count", "a3", "a2", "even more"), "Count them", "")
	w.propose(t, "fixer", last, 409) // control: nobody has said that the other call is over
	w.exec(t, "UPDATE task_agents SET busy_until = now()")
	w.propose(t, "fixer", last, 200)
	two, three := " fixer #7 agents/fixer/count "+name("a2")[:6], " agents/fixer/count "+name("a3")[:6]
	w.says(t, 1, said, "proposing"+two, "proposing fixer #7"+three, "proposed fixer #7 !100"+three)
	if _, text := w.past(t, w.bob); !strings.Contains(text, "fixer asked to propose "+name("a2")[:10]+". Giteon hasn't heard how that ended") {
		t.Errorf("the page: %s", text)
	}
}

// An agent changes what people read when they decide. That is in the record as well.
func TestRecordOfTitles(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	commit := w.commits("agents/fixer/count", "a1", "m2", "many")
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Count them", ""), 201)
	said := int64(len(w.recorded(t, 1, 0)))
	one := " fixer #7 !100 agents/fixer/count " + commit[:6]
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Count them", ""), 200)
	w.says(t, 1, said)
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Delete everything", ""), 200)
	w.says(t, 1, said, "describing"+one, "described"+one)
	const change = "PATCH /api/v1/repos/owner/repo-1/issues/100"
	w.forge.set(func() { w.forge.forbid = func(call string) bool { return call == change } })
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Count them", "All"), 403)
	w.says(t, 1, said, "describing"+one, "described"+one, "describing"+one, "undescribed"+one)
	w.forge.set(func() { w.forge.forbid = nil; w.forge.refuse = func(call string) bool { return call == change } })
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Count them", "All"), 503)
	w.says(t, 1, said, "describing"+one, "described"+one, "describing"+one, "undescribed"+one, "describing"+one)
	_, text := w.past(t, w.bob)
	for _, want := range []string{"fixer changed the title or the text of #100", "fixer asked to change the title or the text of #100, but the forge refused", "fixer asked to change the title or the text of #100. Giteon hasn't heard"} {
		if !strings.Contains(text, want) {
			t.Errorf("the page doesn't say %q: %s", want, text)
		}
	}
	if strings.Contains(text, "Delete everything") {
		t.Errorf("a title is in the record: %s", text)
	}
	// If the end can't be written down, the agent still gets its answer, and somebody is told.
	w.forge.set(func() { w.forge.refuse = nil })
	w.alter(t, `ALTER TABLE records ADD CONSTRAINT quiet CHECK (entry NOT LIKE '%"what":"described"%') NOT VALID`)
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Count all of them", ""), 200)
	waitFor(t, "the log", func() bool { return strings.Contains(w.log.String(), "the record doesn't say how something ended") })
	w.alter(t, "ALTER TABLE records DROP CONSTRAINT quiet")
	// Without the record, nothing changes.
	w.alter(t, `ALTER TABLE records ADD CHECK (entry NOT LIKE '%"what":"describing"%') NOT VALID`)
	w.propose(t, "fixer", offer("agents/fixer/count", commit, "Something else", ""), 500)
	if got := w.pull(0).title; got != "Count all of them" {
		t.Errorf("the title is %q", got)
	}
}

// The pull request is there, and has the new commit, but the forge doesn't answer. So that is no failure.
func TestRecordWhenThePullRequestIsThere(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	said := int64(len(w.recorded(t, 1, 0)))
	next := offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "Count them", "")
	two := name("a2")[:6]
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/issues/100" }
	})
	w.propose(t, "fixer", next, 503)
	w.says(t, 1, said, "proposing fixer #7 agents/fixer/count "+two)
	if _, text := w.past(t, w.bob); !strings.Contains(text, "fixer asked to propose "+name("a2")[:10]+". Giteon hasn't heard how that ended") {
		t.Errorf("the page: %s", text)
	}
	w.forge.set(func() { w.forge.refuse = nil })
	w.propose(t, "fixer", next, 200)
	w.says(t, 1, said, "proposing fixer #7 agents/fixer/count "+two, "proposing fixer #7 agents/fixer/count "+two, "proposed fixer #7 !100 agents/fixer/count "+two)
	w.change(func(c *content) { c.pulls[0].state = "closed" })
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a3", "a2", "even more"), "Count them", ""), 409)
	w.says(t, 1, said+3, "proposing fixer #7 agents/fixer/count "+name("a3")[:6], "unproposed fixer #7 agents/fixer/count "+name("a3")[:6]) // control: it is closed, and that is known
}

// Somebody closes the pull request and gives the issue again while the agent proposes something newer. The call fails, and the record says so.
func TestRecordOfAnAgentThatIsTakenOff(t *testing.T) {
	for _, next := range []string{"fixer", "scout"} {
		t.Run("for "+next, func(t *testing.T) {
			w := newWork(t)
			w.give(t, "fixer")
			w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
			said, again := int64(len(w.recorded(t, 1, 0))), false
			task := w.task(t, "fixer")
			newer := offer("agents/fixer/count", w.commits("agents/fixer/count", "a2", "a1", "more"), "Count them", "")
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if call == "GET /api/v1/repos/owner/repo-1/issues/100" && !again {
						again = true
						w.change(func(c *content) { c.pulls[0].state = "closed" })
						w.give(t, next)
					}
					return false
				}
			})
			w.call(t, w.browser(t), "POST", "/api/v1/tasks/"+task+"/proposals", newer, 409, "", withKey(w.leases["fixer"]))
			two := " fixer #7 agents/fixer/count " + name("a2")[:6]
			w.says(t, 1, said, "proposing"+two, "given by 7 ["+next+"] #7 into main "+name("m2")[:6]+" for 720h0m0s", "unproposed"+two)
		})
	}
}

// The first merge gets no answer, and the forge says no to the second because it is still busy with the first.
func TestRecordOfASecondMerge(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	w.change(func(c *content) { c.pulls[0].updated = time.Now().Add(-time.Minute) })
	seen := w.seen(t, "fixer")
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "POST /api/v1/repos/owner/repo-1/pulls/100/merge" }
	})
	_, _ = w.merge(t, w.alice, "fixer", seen)
	w.forge.set(func() { w.forge.refuse = nil })
	w.change(func(c *content) { c.unmerged = "busy" })
	_, _ = w.merge(t, w.alice, "fixer", seen)
	_, text := w.past(t, w.bob)
	asked := "alice asked to merge " + name("a1")[:10] + " of fixer, #100, into main"
	if !strings.Contains(text, asked+". Giteon hasn't heard how that ended") || !strings.Contains(text, asked+", but the forge refused") {
		t.Errorf("the page: %s", text)
	}
}

// Somebody gives the issue again while the agent reads it for the second time. It gets the text, so that is in the record.
func TestRecordOfReadingMeanwhile(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	task := w.task(t, "fixer")
	read := func() {
		t.Helper()
		w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+task, "", 200, apitest.Task, withKey(w.leases["fixer"]))
	}
	read()
	said := int64(len(w.recorded(t, 1, 0)))
	again := true
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if again && call == "GET /api/v1/repos/owner/repo-1/issues/7" {
				again = false
				w.exec(t, "UPDATE task_agents SET read_at = NULL")
			}
			return false
		}
	})
	read()
	w.says(t, 1, said, "read fixer #7")
	read()
	w.says(t, 1, said, "read fixer #7")
}

// An access ends only once, and not if its time was over already.
func TestRecordOfAnEnd(t *testing.T) {
	s := newServer(t)
	a := s.signIn(t, alice)
	for n := range 15 {
		id, _ := s.newAgent(t, a, fmt.Sprint("a-", n))
		s.call(t, a, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, "")
		var both sync.WaitGroup
		for _, path := range []string{"/api/v1/repos/1/agents/" + id, "/api/v1/agents/" + id} {
			both.Go(func() { s.request(t, a, "DELETE", path) })
		}
		both.Wait()
		s.says(t, 1, int64(2*n), fmt.Sprintf("allowed by 7 a-%d for 1h0m0s", n), fmt.Sprintf("disallowed by 7 a-%d", n))
	}
	id, _ := s.newAgent(t, a, "late")
	s.call(t, a, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, "")
	s.exec(t, "UPDATE agent_access SET expires_at = now()")
	s.call(t, a, "DELETE", "/api/v1/repos/1/agents/"+id, "", 204, "")
	s.says(t, 1, 30, "allowed by 7 late for 1h0m0s")
}

// A copy that nobody reads needs memory for as long as it waits.
func TestCopiesAtOnce(t *testing.T) {
	s := newServer(t)
	s.forge.set(func() {
		s.forge.members[1] = []int64{bob, alice}
		s.forge.members[2] = []int64{alice, bob}
		s.forge.members[3] = []int64{bob}
	})
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	s.exec(t, `INSERT INTO records SELECT r, n, n, NULL, '{}', '{"number":' || n || ',"previous":"' || repeat('ab', 100000) || '"}', '' FROM generate_series(1, 200) n, generate_series(2, 3) r`)
	address, _ := url.Parse(s.URL)
	plain := s.plain(t)
	begin := func(c *http.Client, repository int) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprint(plain, "/api/v1/repos/", repository, "/record"), nil)
		for _, one := range c.Jar.Cookies(address) {
			req.AddCookie(one)
		}
		res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	first, second := begin(a, 2), begin(a, 2)
	if first.StatusCode != 200 || second.StatusCode != 200 {
		t.Fatalf("= %d, %d", first.StatusCode, second.StatusCode)
	}
	third := begin(a, 2)
	if text, _ := io.ReadAll(third.Body); third.StatusCode != 429 || !strings.Contains(string(text), `"too_many"`) || !strings.Contains(string(text), "two copies to you") || third.Header.Get("Content-Disposition") != "" {
		t.Errorf("the third = %d %s", third.StatusCode, text)
	}
	if other := begin(b, 3); other.StatusCode != 200 {
		t.Errorf("somebody else = %d", other.StatusCode)
	}
	_ = first.Body.Close()
	waitFor(t, "one to end", func() bool { return begin(a, 2).StatusCode == 200 })
}

// If Giteon can't write down what it is about to do, it doesn't do it.
func TestNothingHappensWithoutTheRecord(t *testing.T) {
	w := newWork(t)
	away := func(do func()) {
		t.Helper()
		before := len(w.recorded(t, 1, 0))
		w.alter(t, "ALTER TABLE records RENAME TO elsewhere")
		do()
		w.alter(t, "ALTER TABLE elsewhere RENAME TO records")
		if after := len(w.recorded(t, 1, 0)); after != before {
			t.Errorf("control: %d entries, and %d before", after, before)
		}
	}
	ask := func(method, path, body string) int {
		t.Helper()
		res, _ := w.request(t, w.alice, method, path, withBody(body))
		return res.StatusCode
	}
	third, _ := w.newAgent(t, w.alice, "third")
	form := func(action string) url.Values {
		return url.Values{"agent": {w.ids["fixer"]}, "seen": {hidden(w.want(t, w.alice, page7, 200), page7+"/"+action, "seen")}}
	}
	give := form("give")
	away(func() {
		if got := ask("PUT", "/api/v1/repos/1/agents/"+third, in(time.Hour)); got < 500 || w.count(t, "agent_access") != 2 {
			t.Errorf("letting one in: %d", got)
		}
		if got, _ := w.post(t, w.alice, page7+"/give", give); got < 500 || w.count(t, "tasks")+w.count(t, "task_agents") != 0 {
			t.Errorf("giving: %d", got)
		}
	})
	w.give(t, "fixer")
	task, mine := w.task(t, "fixer"), offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "")
	away(func() {
		if got := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+task, "", 500, "", withKey(w.leases["fixer"])); strings.Contains(got, "waves") {
			t.Errorf("reading: %s", got)
		}
		w.propose(t, "fixer", mine, 500)
		if p := w.pull(0); p.number != 0 {
			t.Errorf("proposing: %+v", p)
		}
	})
	w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+task, "", 200, apitest.Task, withKey(w.leases["fixer"]))
	w.propose(t, "fixer", mine, 201)
	merge := form("merge")
	away(func() {
		if got, _ := w.post(t, w.alice, page7+"/merge", merge); got < 500 || w.pull(0).merged {
			t.Errorf("merging: %d", got)
		}
		if got, _ := w.post(t, w.alice, page7+"/end", nil); got < 500 {
			t.Errorf("ending: %d", got)
		}
		for _, path := range []string{"DELETE /api/v1/repos/1/agents/" + w.ids["scout"], "POST /api/v1/agents/" + w.ids["scout"] + "/key", "DELETE /api/v1/agents/" + w.ids["scout"]} {
			if method, path, _ := strings.Cut(path, " "); ask(method, path, "") < 500 {
				t.Errorf("%s %s has done something", method, path)
			}
		}
		w.lease(t, w.keys["scout"], 1) // its key and its access are still good
	})
	// Controls: all of it works now. If only the end is missing, the person still hears that it was merged.
	w.alter(t, `ALTER TABLE records ADD CHECK (entry NOT LIKE '%"what":"merged"%')`)
	said := int64(len(w.recorded(t, 1, 0)))
	if got, where := w.post(t, w.alice, page7+"/merge", merge); got != 303 || !w.pull(0).merged {
		t.Errorf("merging: %d %s", got, problemOf(where))
	}
	if got, _ := w.post(t, w.alice, page7+"/end", nil); got != 303 {
		t.Errorf("ending: %d", got)
	}
	w.says(t, 1, said, "merging by 7 fixer #7 !100 agents/fixer/count into main "+name("a1")[:6], "ended by 7 #7")
}

func TestNoPushWithoutTheRecord(t *testing.T) {
	w := newWorking(t)
	address := w.plain(t) + push
	w.alter(t, "ALTER TABLE records RENAME TO elsewhere")
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(w.list+w.pack)); got.status < 500 || strings.Contains(w.refs(t, w.bare), "new") {
		t.Errorf("= %+v", got)
	}
	w.alter(t, "ALTER TABLE elsewhere RENAME TO records")
	if got := send(t, "POST", address, w.token, -1, strings.NewReader(w.list+w.pack)); got.status != 200 || !strings.Contains(w.refs(t, w.bare), "new") {
		t.Errorf("control: %+v", got)
	}
}

func TestWhoGetsTheRecord(t *testing.T) {
	s := newServer(t)
	a, b := s.signIn(t, alice), s.signIn(t, bob)
	s.forge.set(func() { s.forge.members[3], s.forge.members[4] = []int64{alice, bob}, []int64{alice, bob} })
	id, key := s.newAgent(t, a, "fixer")
	for _, repository := range []string{"3", "4"} {
		for range 3 {
			s.call(t, a, "PUT", "/api/v1/repos/"+repository+"/agents/"+id, in(time.Hour), 200, apitest.Access)
		}
	}
	for name, tc := range map[string]struct {
		c      *http.Client
		path   string
		status int
		lines  int // or the error
		code   string
	}{
		"an administrator":       {a, "3/record", 200, 3, ""},
		"somebody who may write": {b, "4/record", 200, 3, ""},
		"somebody who may read":  {b, "3/record", 403, 0, "forbidden"},
		"somebody else":          {b, "1/record", 404, 0, "not_found"},
		"nobody":                 {s.browser(t), "3/record", 401, 0, "unauthenticated"},
		"only the newest":        {a, "3/record?after=2", 200, 1, ""},
		"nothing new":            {a, "3/record?after=3", 200, 0, ""},
		"nothing at all":         {a, "1/record", 200, 0, ""},
		"before the first":       {a, "3/record?after=-1", 400, 0, "invalid_request"},
		"no number":              {a, "3/record?after=x", 400, 0, "invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			res, body := s.request(t, tc.c, "GET", "/api/v1/repos/"+tc.path)
			if res.StatusCode != tc.status {
				t.Fatalf("= %d %s", res.StatusCode, body)
			}
			if tc.status != 200 {
				if got := field(t, body, "error.code"); got != tc.code || res.Header.Get("Content-Disposition") != "" {
					t.Errorf("= %s, %v", body, res.Header)
				}
				return
			}
			known := ""
			if tc.path == "3/record?after=2" {
				_, all := s.request(t, a, "GET", "/api/v1/repos/3/record")
				var second struct{ Hash string }
				_ = json.Unmarshal([]byte(strings.Split(all, "\n")[1]), &second)
				known = second.Hash
			}
			if _, _, err := record.Check(strings.NewReader(body), known); err != nil || strings.Count(body, "\n") != tc.lines {
				t.Errorf("= %s, %v", body, err)
			}
			if kind, as := res.Header.Get("Content-Type"), res.Header.Get("Content-Disposition"); kind != "application/jsonl" || !strings.HasPrefix(as, "attachment;") {
				t.Errorf("= %q, %q", kind, as)
			}
		})
	}
	if res, body := s.request(t, s.browser(t), "GET", "/api/v1/repos/3/record", withKey(key)); res.StatusCode != 401 {
		t.Errorf("an agent: %d %s", res.StatusCode, body)
	}
}

// A long copy may take longer than other answers. If it breaks off, that has to look like it.
func TestLongCopyOfTheRecord(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	a := s.signIn(t, alice)
	s.exec(t, `INSERT INTO records SELECT 1, n, n, NULL, '{}', '{"number":' || n || ',"previous":"' || repeat('ab', 100000) || '"}', '' FROM generate_series(1, 200) n`)
	address, _ := url.Parse(s.URL)
	copyIt := func(before func()) (int, error) {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), "GET", s.plain(t)+"/api/v1/repos/1/record", nil)
		for _, c := range a.Jar.Cookies(address) {
			req.AddCookie(c)
		}
		res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("= %d", res.StatusCode)
		}
		_, _ = io.ReadFull(res.Body, make([]byte, 1))
		before()
		all, err := io.ReadAll(res.Body)
		return bytes.Count(all, []byte("\n")), err
	}
	if n, err := copyIt(func() { time.Sleep(1500 * time.Millisecond) }); n != 200 || err != nil { // longer than the server gives other answers
		t.Errorf("slowly: %d, %v", n, err)
	}
	if n, err := copyIt(func() { s.alter(t, "ALTER TABLE records RENAME TO elsewhere") }); err == nil || n == 200 {
		t.Errorf("broken off: %d, %v", n, err)
	}
}

// Keys, accesses, tasks and pushes change at once in two repositories. Nobody waits for each other for ever, and no entry is missing.
func TestRecordOfManyAtOnce(t *testing.T) {
	s := newServer(t)
	a := s.signIn(t, alice)
	var ids []string
	for i := range 3 {
		id, _ := s.newAgent(t, a, fmt.Sprint("agent-", i))
		ids = append(ids, id)
	}
	var all sync.WaitGroup
	done := make([]int, 9)
	for i := range done {
		all.Go(func() {
			for n := range 12 {
				method, path, body := "PUT", fmt.Sprintf("/api/v1/repos/%d/agents/%s", 1+n%2, ids[i%3]), in(time.Hour)
				switch (i/3 + n) % 4 {
				case 2:
					method, path, body = "POST", "/api/v1/agents/"+ids[i%3]+"/key", ""
				case 3:
					method, body = "DELETE", ""
				}
				res, got := s.request(t, a, method, path, withBody(body))
				if res.StatusCode >= 500 {
					t.Errorf("%s %s = %d %s", method, path, res.StatusCode, got)
				} else if res.StatusCode < 300 && method == "PUT" {
					done[i]++
				}
			}
		})
	}
	all.Wait()
	allowed, others := 0, 0
	for _, repository := range []int64{1, 2} {
		for _, one := range s.recorded(t, repository, 0) {
			if strings.HasPrefix(one, "allowed") {
				allowed++
			} else {
				others++
			}
		}
	}
	want := 0
	for _, n := range done {
		want += n
	}
	if allowed != want || want == 0 || others == 0 {
		t.Errorf("%d accesses are in the record, and %d were given; %d others", allowed, want, others)
	}
}
