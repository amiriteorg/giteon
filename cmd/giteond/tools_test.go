package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/amiriteorg/giteon/internal/apitest"
)

const modern = "2026-07-28"

// message writes a request as programs of this version of the protocol do.
func message(method, params string) string {
	if params != "" {
		params += ", "
	}
	return `{"jsonrpc": "2.0", "id": 5, "method": "` + method + `", "params": {` + params +
		`"_meta": {"io.modelcontextprotocol/protocolVersion": "` + modern + `", "io.modelcontextprotocol/clientCapabilities": {}}}}`
}

// speak sends a message to the tools, and returns the status and the answer.
func (s *server) speak(t *testing.T, path, token, body string, change ...func(*http.Request)) (*http.Response, string) {
	t.Helper()
	var m struct {
		Method string
		Params struct{ Name string }
	}
	_ = json.Unmarshal([]byte(body), &m)
	return s.request(t, s.browser(t), "POST", path, append([]func(*http.Request){func(r *http.Request) {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("MCP-Protocol-Version", modern)
		r.Header.Set("Mcp-Method", m.Method)
		if m.Params.Name != "" {
			r.Header.Set("Mcp-Name", m.Params.Name)
		}
		if token != "" {
			withKey(token)(r)
		}
	}}, change...)...)
}

// used is what a tool says, and whether something was wrong.
func (s *server) used(t *testing.T, path, token, name, arguments string) (text string, wrong bool) {
	t.Helper()
	res, body := s.speak(t, path, token, message("tools/call", `"name": "`+name+`", "arguments": `+arguments))
	var got struct {
		ID     int
		Result struct {
			ResultType string
			Content    []struct{ Type, Text string }
			IsError    bool
		}
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || res.StatusCode != 200 || got.ID != 5 || got.Result.ResultType != "complete" || len(got.Result.Content) != 1 || got.Result.Content[0].Type != "text" {
		t.Fatalf("%s %s = %d %s", name, arguments, res.StatusCode, body)
	}
	return got.Result.Content[0].Text, got.Result.IsError
}

func values(t *testing.T, body string) (v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

// An agent does all of its work on a task with tools, and gets the same answers as from the API.
func TestTools(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	key, id := w.keys["fixer"], w.task(t, "fixer")
	spec := apitest.Load(t)
	same := func(name, arguments, path, form string) string {
		t.Helper()
		text, wrong := w.used(t, "/mcp", key, name, arguments)
		want := w.call(t, w.browser(t), "GET", path, "", 200, form, withKey(key))
		if spec.Check(t, form, text); wrong || !reflect.DeepEqual(values(t, text), values(t, want)) {
			t.Errorf("%s says %v %s, and the API %s", name, wrong, text, want)
		}
		return text
	}
	same("list_tasks", "{}", "/api/v1/tasks", apitest.Tasks)
	text := same("read_task", `{"task": "`+id+`"}`, "/api/v1/tasks/"+id, apitest.Task)
	if field(t, text, "title") != "Count the waves" || field(t, text, "clone_url") != w.URL+"/git/1.git" || field(t, text, "branches") != "agents/fixer/" {
		t.Errorf("the task: %s", text)
	}
	if !strings.Contains(text, "<!-- and nobody sees this -->") { // a browser would need other characters, and a model would have to read them
		t.Errorf("the text: %s", text)
	}
	if other := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", 200, apitest.Task, withKey(w.leases["fixer"])); !reflect.DeepEqual(values(t, other), values(t, text)) {
		t.Errorf("with a lease: %s", other)
	}

	commit := w.commits("agents/fixer/count", "a1", "m2", "many")
	offered := strings.Replace(offer("agents/fixer/count", commit, "Count them", "I counted."), "{", `{"task": "`+id+`", `, 1)
	text, wrong := w.used(t, "/mcp/write", key, "propose", offered)
	if spec.Check(t, apitest.Proposal, text); wrong || field(t, text, "commit") != commit {
		t.Errorf("proposing: %s", text)
	}
	if p := w.pull(0); p.title != "Count them" || p.head != commit || !strings.Contains(p.text, "I counted.") {
		t.Errorf("the pull request: %+v", p)
	}
	if again, wrong := w.used(t, "/mcp/write", key, "propose", offered); wrong || again != text {
		t.Errorf("proposing again: %s, before %s", again, text)
	}
	if body := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(body, "A Count them by the agent fixer, at "+commit[:10]) {
		t.Errorf("the page: %s", body)
	}
}

// The address that reads doesn't have the tool that writes, and no address has one that merges.
func TestToolsThatWrite(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	names := func(path string) string {
		t.Helper()
		_, body := w.speak(t, path, w.keys["fixer"], message("tools/list", ""))
		var got struct {
			Result struct {
				Tools []struct {
					Name        string
					Annotations struct{ ReadOnlyHint, DestructiveHint, IdempotentHint, OpenWorldHint *bool }
				}
			}
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		var list []string
		for _, one := range got.Result.Tools {
			a := one.Annotations
			if a.ReadOnlyHint == nil || a.DestructiveHint == nil || a.IdempotentHint == nil || a.OpenWorldHint == nil {
				t.Fatalf("%s: a program would guess what it does", one.Name)
			}
			list = append(list, fmt.Sprint(one.Name, " ", *a.ReadOnlyHint))
		}
		return strings.Join(list, ", ")
	}
	if got := names("/mcp"); got != "list_tasks true, read_task true" {
		t.Errorf("/mcp has %s", got)
	}
	if got := names("/mcp/write"); got != "list_tasks true, read_task true, propose false" {
		t.Errorf("/mcp/write has %s", got)
	}
	arguments := strings.Replace(offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), "{", `{"task": "`+w.task(t, "fixer")+`", `, 1)
	call := message("tools/call", `"name": "propose", "arguments": `+arguments)
	if _, body := w.speak(t, "/mcp", w.keys["fixer"], call); field(t, body, "error.code") != "-32602" || w.pull(0).number != 0 {
		t.Errorf("proposing where one can only read: %s", body)
	}
	if text, wrong := w.used(t, "/mcp/write", w.keys["fixer"], "propose", arguments); wrong || w.pull(0).number == 0 { // control
		t.Errorf("proposing: %s", text)
	}
}

// Tools grant nothing: each asks for everything that the API asks for, at each call.
func TestToolsRefuse(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	id, key := w.task(t, "fixer"), w.keys["fixer"]
	branch := "agents/fixer/count"
	commit := w.commits(branch, "a1", "m2", "many")
	arguments := func(task, branch, commit, title string) string {
		return strings.Replace(offer(branch, commit, title, ""), "{", `{"task": "`+task+`", `, 1)
	}
	read := `{"task": "` + id + `"}`

	for _, token := range []string{"", "giteon_agent_x", w.leases["fixer"]} {
		for _, path := range []string{"/mcp", "/mcp/write"} {
			for _, method := range []string{"tools/list", "server/discover", "tools/call", "initialize"} {
				res, body := w.speak(t, path, token, message(method, `"name": "list_tasks"`))
				if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") != "Bearer" || field(t, body, "error.code") != "unauthenticated" {
					t.Errorf("%s at %s with %q = %d %s", method, path, token, res.StatusCode, body)
				}
			}
		}
	}
	if res, body := w.request(t, w.alice, "POST", "/mcp", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(message("tools/list", ""))) }); res.StatusCode != 401 {
		t.Errorf("a person's sign-in opens the tools: %d %s", res.StatusCode, body)
	}

	for what, tc := range map[string]struct{ key, name, arguments, want string }{
		"somebody else's task":     {w.keys["scout"], "read_task", read, "not_found: "},
		"no task":                  {key, "read_task", `{"task": "999"}`, "not_found: "},
		"no number":                {key, "read_task", `{"task": "x"}`, "not_found: "},
		"a number that isn't text": {key, "read_task", `{"task": ` + id + `}`, "invalid_request: The arguments"},
		"more arguments":           {key, "read_task", `{"task": "` + id + `", "as": "alice"}`, "invalid_request: The arguments"},
		"arguments for nothing":    {key, "list_tasks", `{"all": true}`, "invalid_request: The arguments"},
		"another's branch":         {key, "propose", arguments(id, "agents/scout/count", commit, "Count"), "invalid_request: An agent proposes only its own"},
		"another's task":           {w.keys["scout"], "propose", arguments(id, "agents/scout/count", commit, "Count"), "not_found: "},
		"another commit":           {key, "propose", arguments(id, branch, name("m2"), "Count"), "moved: "},
		"a title that acts":        {key, "propose", arguments(id, branch, commit, "Closes #8"), "invalid_request: A title"},
	} {
		if text, wrong := w.used(t, "/mcp/write", tc.key, tc.name, tc.arguments); !wrong || !strings.HasPrefix(text, tc.want) {
			t.Errorf("%s: %v %s", what, wrong, text)
		}
	}
	if w.pull(0).number != 0 {
		t.Errorf("there is a pull request: %+v", w.pull(0))
	}

	// The agent has a task in another repository too. The other agent has one that nobody else hears of.
	w.history(2, map[string]string{"main": name("m2")}, name("m1")+" - Begin", name("m2")+" "+name("m1")+" Go on")
	w.forge.set(func() {
		w.forge.content[2].issues = []issue{{number: 9, title: "Count the boats", text: "All of them.", state: "open"}, {number: 10, title: "Count the gulls", state: "open"}}
	})
	for agent, page := range map[string]string{"fixer": "/repositories/2/tasks/9", "scout": "/repositories/2/tasks/10"} {
		w.call(t, w.alice, "PUT", "/api/v1/repos/2/agents/"+w.ids[agent], in(time.Hour), 200, apitest.Access)
		form := url.Values{"seen": {hidden(w.want(t, w.alice, page, 200), page+"/give", "seen")}, "agent": {w.ids[agent]}}
		if status, where := w.post(t, w.alice, page+"/give", form); status != 303 {
			t.Fatalf("giving = %d %s", status, problemOf(where))
		}
	}

	// Everything ends at the next call, as with a lease.
	working := func(want, issues string) {
		t.Helper()
		text, wrong := w.used(t, "/mcp/write", key, "read_task", read)
		if want == "" && wrong || want != "" && (!wrong || !strings.HasPrefix(text, want)) {
			t.Errorf("reading = %v %s, want %q", wrong, text, want)
		}
		text, wrong = w.used(t, "/mcp", key, "list_tasks", "{}")
		if !wrong {
			var list struct{ Tasks []struct{ Issue int } }
			if err := json.Unmarshal([]byte(text), &list); err != nil {
				t.Fatal(err)
			}
			text = fmt.Sprint(list.Tasks)
		}
		if !strings.HasPrefix(text, issues) {
			t.Errorf("the list = %s, want %s", text, issues)
		}
	}
	const both, one, none = "[{9} {7}]", "[{9}]", "[]"
	working("", both)
	w.change(func(c *content) { c.issues[0].title = "Count all waves" })
	working("changed: ", both)
	w.change(func(c *content) { c.issues[0].title, c.issues[0].state = "Count the waves", "closed" })
	working("ended: ", both)
	w.change(func(c *content) { c.issues[0].state = "open" })
	working("", both)
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/issues/7") } })
	working("unavailable: ", both)
	w.forge.set(func() { w.forge.refuse = nil })
	working("", both)
	w.forge.set(func() { w.forge.status = 500 })
	working("unavailable: ", "unavailable: ") // and not that there is nothing to do
	w.forge.set(func() { w.forge.status = 0 })
	working("", both)
	var members []int64
	w.forge.set(func() {
		members = w.forge.members[1]
		w.forge.members[1] = []int64{bob, alice, reader}
	})
	working("forbidden: The agent's owner may not write", one)
	w.forge.set(func() { w.forge.members[1] = []int64{bob} })
	working("forbidden: The agent's owner may not write", one)
	w.forge.set(func() { w.forge.members[1] = members })
	working("", both)
	w.call(t, w.alice, "DELETE", "/api/v1/repos/1/agents/"+w.ids["fixer"], "", 204, "")
	working("not_found: ", one)
	w.call(t, w.alice, "PUT", "/api/v1/repos/1/agents/"+w.ids["fixer"], in(time.Hour), 200, apitest.Access)
	working("", both)
	w.exec(t, "UPDATE agent_access SET expires_at = now()") // nobody has swept it away yet
	working("not_found: ", none)
	w.exec(t, "UPDATE agent_access SET expires_at = now() + interval '1 hour'")
	working("", both)
	w.forge.withdraw(alice)
	working("forbidden: The agent's owner has to sign in", "forbidden: The agent's owner has to sign in")
	w.alice = w.signIn(t, alice)
	working("", both)
	w.call(t, w.alice, "POST", "/api/v1/agents/"+w.ids["fixer"]+"/key", "", 200, apitest.Key)
	if res, body := w.speak(t, "/mcp/write", key, message("tools/call", `"name": "read_task", "arguments": `+read)); res.StatusCode != 401 {
		t.Errorf("with the old key = %d %s", res.StatusCode, body)
	}
}

// listed says how many tasks of each repository fixer gets, and how many repositories Giteon has skipped.
func (w *taskWork) listed(t *testing.T) string {
	t.Helper()
	text, wrong := w.used(t, "/mcp", w.keys["fixer"], "list_tasks", "{}")
	if wrong {
		return text
	}
	var got struct {
		Tasks   []struct{ Repository string }
		Skipped int
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, one := range got.Tasks {
		seen[one.Repository]++
	}
	return fmt.Sprint(seen, " ", got.Skipped)
}

// more gives fixer tasks in another repository, after those that it has.
func (w *taskWork) more(t *testing.T, repository, tasks int) {
	t.Helper()
	w.forge.set(func() { w.forge.members[int64(repository)] = []int64{alice, bob} })
	w.exec(t, "INSERT INTO agent_access (agent_id, repository_id, allowed_by, expires_at) VALUES ($1, $2, 1, now() + interval '1 hour')", w.ids["fixer"], repository)
	w.exec(t, `WITH t AS (INSERT INTO tasks (repository_id, issue, text_hash, target, base, given_by, expires_at)
		SELECT $2, n, '', 'main', '', 1, now() + interval '1 hour' FROM generate_series(1, $3::int) n RETURNING id)
		INSERT INTO task_agents (task_id, repository_id, agent_id) SELECT id, $2, $1 FROM t`, w.ids["fixer"], repository, tasks)
}

// Repositories that an agent has lost, or that the forge can't describe, don't hide its tasks in others.
func TestListOfManyRepositories(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	list := func() string { t.Helper(); return w.listed(t) }
	more := func(repository, tasks int) { t.Helper(); w.more(t, repository, tasks) }
	more(20, 120)
	if got := list(); got != "map[20:100] 0" {
		t.Errorf("the last 100: %s", got)
	}
	w.forge.set(func() { w.forge.members[20] = []int64{bob, alice} })
	if got := list(); got != "map[1:1] 0" {
		t.Errorf("without those that are lost: %s", got)
	}
	more(21, 1)
	w.forge.set(func() { w.forge.long = 21 })
	if got := list(); got != "map[1:1] 1" {
		t.Errorf("without one that is too long: %s", got)
	}
	w.forge.set(func() { w.forge.long = 0 })
	if got := list(); got != "map[1:1 21:1] 0" {
		t.Errorf("control: %s", got)
	}
	w.exec(t, "UPDATE task_agents SET off = true WHERE repository_id = 21")
	if got := list(); got != "map[1:1] 0" {
		t.Errorf("taken off in one: %s", got)
	}
	for id := 30; id < 140; id++ {
		more(id, 1)
	}
	var asked, now, most atomic.Int32
	count := func(fails bool) {
		asked.Store(0)
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if strings.HasPrefix(call, "GET /api/v1/repositories/") {
					asked.Add(1)
					if n := now.Add(1); n > most.Load() {
						most.Store(n)
					}
					time.Sleep(20 * time.Millisecond)
					now.Add(-1)
					return fails
				}
				return false
			}
		})
	}
	count(false)
	if got := list(); !strings.Contains(got, " 139:1") || strings.Contains(got, " 39:1") || asked.Load() != 100 {
		t.Errorf("control, %d questions: %s", asked.Load(), got)
	} else if most.Load() < 2 || most.Load() > 8 {
		t.Errorf("%d questions at once", most.Load())
	}
	count(true)
	if got := list(); !strings.HasPrefix(got, "unavailable: ") || asked.Load() > 20 {
		t.Errorf("the forge fails, and hears %d questions all the same: %s", asked.Load(), got)
	}
}

// Giteon asks the forge about 100 repositories at most, and the agent hears that there are others.
func TestListOfTooManyRepositories(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	lose := func(from, to int) {
		for id := from; id < to; id++ {
			w.more(t, id, 1)
			w.forge.set(func() { w.forge.members[int64(id)] = []int64{bob, alice} })
		}
	}
	lose(30, 129)
	if got := w.listed(t); got != "map[1:1] 0" {
		t.Errorf("it has lost 99: %s", got)
	}
	lose(129, 130)
	if got := w.listed(t); got != "map[] 1" {
		t.Errorf("it has lost the latest 100: %s", got)
	}
}

// An agent's access to a repository ends when Giteon already asks the forge.
func TestListWhileAccessEnds(t *testing.T) {
	for end, want := range map[string]string{
		"": "map[1:1 20:1] 0",
		"DELETE FROM agent_access WHERE repository_id = 1":                   "map[20:1] 0",
		"UPDATE agent_access SET expires_at = now() WHERE repository_id = 1": "map[20:1] 0",
	} {
		w := newWork(t)
		w.give(t, "fixer")
		w.more(t, 20, 1)
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if end != "" && call == "GET /api/v1/repositories/20" {
					w.exec(t, end)
				}
				return false
			}
		})
		if got := w.listed(t); got != want {
			t.Errorf("after %q the list is %s", end, got)
		}
	}
}

// Giteon doesn't wait longer than 20 seconds for a list, however slow the forge is.
func TestListOfASlowForge(t *testing.T) {
	t.Parallel()
	w := newWork(t)
	w.give(t, "fixer")
	for id := 30; id < 56; id++ { // with the first one 27, and Giteon asks about 8 at once
		w.more(t, id, 1)
	}
	if got := w.listed(t); !strings.Contains(got, " 55:1] 0") {
		t.Errorf("control: %s", got)
	}
	enough := make(chan struct{})
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasPrefix(call, "GET /api/v1/repositories/") {
				select {
				case <-time.After(6 * time.Second): // Giteon waits for each answer, but four times that is too long
				case <-enough:
				}
			}
			return false
		}
	})
	began := time.Now()
	got := w.listed(t)
	took := time.Since(began)
	if close(enough); !strings.HasPrefix(got, "unavailable: ") || took > 23*time.Second {
		t.Errorf("after %s: %s", took, got)
	}
	if log := w.log.String(); !strings.Contains(log, "it takes too long for all repositories") {
		t.Errorf("it failed for another reason: %s", log)
	}
}

// What the protocol asks of a server, and how older programs begin.
func TestToolsProtocol(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	key := w.keys["fixer"]
	list := message("tools/list", "")
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) {
			if r.Header.Set(name, value); value == "" {
				r.Header.Del(name)
			}
		}
	}
	call := message("tools/call", `"name": "list_tasks"`)
	for what, tc := range map[string]struct {
		body   string
		change func(*http.Request)
		status int
		code   string // of the mistake, or nothing
	}{
		"fine":                          {list, nil, 200, "<nil>"},
		"fine, calling":                 {call, nil, 200, "<nil>"},
		"a name that is written out":    {call, header("Mcp-Name", "=?base64?bGlzdF90YXNrcw==?="), 200, "<nil>"},
		"another name, written out":     {call, header("Mcp-Name", "=?base64?cHJvcG9zZQ==?="), 400, "-32020"},
		"a name that isn't finished":    {call, header("Mcp-Name", "=?base64?bGlzdF90YXNrcw=="), 400, "-32020"},
		"another name":                  {call, header("Mcp-Name", "propose"), 400, "-32020"},
		"no name":                       {call, header("Mcp-Name", ""), 400, "-32020"},
		"a name that nobody needs":      {message("tools/list", `"name": "list_tasks"`), header("Mcp-Name", ""), 200, "<nil>"},
		"another method":                {list, header("Mcp-Method", "tools/call"), 400, "-32020"},
		"no method":                     {list, header("Mcp-Method", ""), 400, "-32020"},
		"another version in the header": {list, header("MCP-Protocol-Version", "2025-11-25"), 400, "-32020"},
		"no version in the header":      {list, header("MCP-Protocol-Version", ""), 400, "-32020"},
		"an unknown version":            {strings.ReplaceAll(list, modern, "1900-01-01"), header("MCP-Protocol-Version", "1900-01-01"), 400, "-32022"},
		"no version in the message":     {strings.ReplaceAll(list, "protocolVersion", "x"), nil, 400, "-32602"},
		"no capabilities":               {strings.ReplaceAll(list, "clientCapabilities", "x"), nil, 400, "-32602"},
		"an unknown method":             {message("resources/list", ""), nil, 404, "-32601"},
		"a handshake":                   {message("initialize", ""), nil, 404, "-32601"},
		"an unknown tool":               {message("tools/call", `"name": "merge"`), nil, 200, "-32602"},
		"no JSON":                       {"{", nil, 400, "-32700"},
		"several messages":              {"[" + list + "]", nil, 400, "-32700"},
		"a message after it":            {list + list, nil, 400, "-32700"},
		"something after it":            {list + "}", nil, 400, "-32700"},
		"too much after it":             {list + strings.Repeat(" ", 1<<20), nil, 400, "-32700"},
		"the end of the line":           {list + "\r\n", nil, 200, "<nil>"},
		"nothing to do":                 {`{"jsonrpc": "2.0", "id": 5}`, nil, 400, "-32600"},
		"no number":                     {strings.Replace(list, `"id": 5`, `"id": null`, 1), nil, 400, "-32600"},
		"another JSON-RPC":              {strings.Replace(list, `"2.0"`, `"1.0"`, 1), nil, 400, "-32600"},
		"too long":                      {`{"jsonrpc": "` + strings.Repeat("2", 1<<20) + `"}`, nil, 400, "-32700"},
	} {
		if tc.change == nil {
			tc.change = func(*http.Request) {}
		}
		res, body := w.speak(t, "/mcp", key, tc.body, tc.change)
		if res.StatusCode != tc.status || field(t, body, "error.code") != tc.code && tc.code != "<nil>" || (tc.code == "<nil>") == strings.Contains(body, `"error"`) || res.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s = %d %s, want %d and %s", what, res.StatusCode, body, tc.status, tc.code)
		}
		if tc.code == "-32022" && (!strings.Contains(body, `"supported":["2026-07-28","2025-11-25","2025-06-18"]`) || field(t, body, "error.data.requested") != "1900-01-01") {
			t.Errorf("%s: %s", what, body)
		}
	}

	_, body := w.speak(t, "/mcp", key, message("server/discover", ""))
	for name, want := range map[string]string{"id": "5", "result.supportedVersions": "[2026-07-28 2025-11-25 2025-06-18]", "result.resultType": "complete", "result.cacheScope": "public", "result.ttlMs": "3.6e+06"} {
		if field(t, body, name) != want {
			t.Errorf("%s: %s", name, body)
		}
	}
	if !strings.Contains(body, `"io.modelcontextprotocol/serverInfo":{"name":"giteon"`) || !strings.Contains(body, `"capabilities":{"tools":{}}`) || !strings.Contains(field(t, body, "result.instructions"), "only reads") {
		t.Errorf("what it can do: %s", body)
	}
	if res, body := w.speak(t, "/mcp", key, `{"jsonrpc": "2.0", "method": "notifications/initialized"}`); res.StatusCode != 202 || body != "" {
		t.Errorf("a notification = %d %s", res.StatusCode, body)
	}
	for _, method := range []string{"GET", "DELETE"} {
		if res, body := w.request(t, w.browser(t), method, "/mcp", withKey(key)); res.StatusCode != 405 || res.Header.Get("Allow") != "POST" {
			t.Errorf("%s = %d %s", method, res.StatusCode, body)
		}
	}
	for origin, status := range map[string]int{"https://elsewhere.example": 403, w.URL: 200} {
		if res, body := w.speak(t, "/mcp", key, list, header("Origin", origin)); res.StatusCode != status {
			t.Errorf("from %s = %d %s", origin, res.StatusCode, body)
		}
	}

	// Older programs begin with a handshake, and send no _meta.
	old := func(version, method, params string) (int, string) {
		t.Helper()
		res, body := w.speak(t, "/mcp/write", key, `{"jsonrpc": "2.0", "id": "a", "method": "`+method+`", "params": {`+params+`}}`, header("MCP-Protocol-Version", version), header("Mcp-Method", ""), header("Mcp-Name", ""))
		return res.StatusCode, body
	}
	for asked, want := range map[string]string{"2025-11-25": "2025-11-25", "2025-06-18": "2025-06-18", "2024-11-05": "2025-11-25", "2030-01-01": "2025-11-25"} {
		if status, body := old("", "initialize", `"protocolVersion": "`+asked+`", "capabilities": {}, "clientInfo": {"name": "x", "version": "1"}`); status != 200 || field(t, body, "result.protocolVersion") != want || field(t, body, "result.serverInfo.name") != "giteon" || field(t, body, "id") != "a" {
			t.Errorf("a handshake for %s = %d %s", asked, status, body)
		}
	}
	for method, want := range map[string]string{"ping": `"result":{}`, "tools/list": `"propose"`, "tools/call": `"isError":false`, "server/discover": "-32601"} {
		status, body := old("2025-06-18", method, `"name": "list_tasks"`)
		if status != 200 || !strings.Contains(body, want) || strings.Contains(body, "resultType") || strings.Contains(body, "ttlMs") {
			t.Errorf("%s of an older program = %d %s", method, status, body)
		}
	}
	if status, body := old("2024-11-05", "tools/list", ""); status != 400 || field(t, body, "error.code") != "-32602" {
		t.Errorf("a version that Giteon doesn't have = %d %s", status, body)
	}
}

// People see that an agent works, also when it never asks for a lease.
func TestToolsShowThatAnAgentWorks(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	id := w.task(t, "fixer")
	w.exec(t, "UPDATE agents SET used_at = NULL")
	worked := func() int { return w.count(t, "agents WHERE used_at > now() - interval '1 minute'") }
	w.used(t, "/mcp", w.keys["fixer"], "list_tasks", "{}")
	if n := worked(); n != 0 {
		t.Errorf("%d agents have worked, but one only asked whether there is something to do", n)
	}
	w.used(t, "/mcp", w.keys["fixer"], "read_task", `{"task": "`+id+`"}`)
	if n := worked(); n != 1 {
		t.Errorf("%d agents have worked, and not one", n)
	}
	w.exec(t, "UPDATE agents SET used_at = now() - interval '1 hour'")
	w.used(t, "/mcp", w.keys["fixer"], "read_task", `{"task": "`+id+`"}`)
	if n := worked(); n != 1 {
		t.Errorf("after an hour, %d agents have worked, and not one", n)
	}
	// If Giteon can't write that down, the agent can work all the same.
	w.exec(t, "UPDATE agents SET used_at = NULL")
	if _, err := w.pool.Exec(t.Context(), "ALTER TABLE agents ADD CONSTRAINT broken CHECK (used_at IS NULL)"); err != nil {
		t.Fatal(err)
	}
	if text, wrong := w.used(t, "/mcp", w.keys["fixer"], "read_task", `{"task": "`+id+`"}`); wrong || worked() != 0 {
		t.Errorf("it can't be written down: %s", text)
	}
}

// The tool for proposing asks for the same as the API.
func TestToolsMatchTheDescription(t *testing.T) {
	w := newWork(t)
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Properties map[string]map[string]any
		Required   []string
	}
	var described struct {
		Paths map[string]struct {
			Post struct {
				RequestBody struct {
					Content map[string]struct{ Schema schema }
				} `yaml:"requestBody"`
			}
		}
		Components struct{ Schemas map[string]map[string]any }
	}
	if err := yaml.Unmarshal(raw, &described); err != nil {
		t.Fatal(err)
	}
	want := described.Paths["/api/v1/tasks/{task}/proposals"].Post.RequestBody.Content["application/json"].Schema
	_, body := w.speak(t, "/mcp/write", w.keys["fixer"], message("tools/list", ""))
	var got struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema schema
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	tool := got.Result.Tools[2].InputSchema
	if task := tool.Properties["task"]; task["pattern"] != described.Components.Schemas["Id"]["pattern"] || tool.Required[0] != "task" {
		t.Errorf("the task: %v", task)
	}
	delete(tool.Properties, "task")
	plain := func(s schema) (out map[string]map[string]any) { // numbers have other types in YAML
		raw, _ := json.Marshal(s.Properties)
		_ = json.Unmarshal(raw, &out)
		return out
	}
	if !reflect.DeepEqual(plain(tool), plain(want)) || !reflect.DeepEqual(tool.Required[1:], want.Required) {
		t.Errorf("the tool asks for %v %v, and the API for %v %v", tool.Required, plain(tool), want.Required, plain(want))
	}
}
