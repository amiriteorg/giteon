package main

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
)

// said returns what the forge has below an issue, as "who: what".
func (w *taskWork) said(number int64) (list []string) {
	w.forge.set(func() {
		c := w.forge.content[1]
		var all []map[string]any
		for _, i := range c.issues {
			if i.number == number {
				all = i.comments
			}
		}
		for _, p := range c.pulls {
			if p.number == number {
				all = p.comments
			}
		}
		for _, one := range all {
			list = append(list, fmt.Sprintf("%v: %v", one["user"].(map[string]any)["login"], one["body"]))
		}
	})
	return list
}

func (w *taskWork) state(number int64) (state string) {
	w.forge.set(func() {
		for _, i := range w.forge.content[1].issues {
			if i.number == number {
				state = i.state
			}
		}
		for _, p := range w.forge.content[1].pulls {
			if p.number == number {
				state = p.state
			}
		}
	})
	return state
}

// draft is what somebody can go on writing in the form on a page.
func draft(body string) string {
	if found := regexp.MustCompile(`(?s)<textarea[^>]*>\n(.*?)</textarea>`).FindStringSubmatch(body); found != nil {
		return html.UnescapeString(found[1])
	}
	return "no form"
}

func TestLists(t *testing.T) {
	w := newPull(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", "I counted."), 201)
	w.change(func(c *content) {
		c.issues[1].before = "trudy"
		c.issues[1].comments = []map[string]any{says(1, "bob", "One", 0, nil), says(2, "bob", "Two", 0, nil)}
		for n := range int64(40) {
			c.issues = append(c.issues, issue{number: 200 + n, title: fmt.Sprintf("Old %d", 200+n), state: "closed", opened: longAgo})
		}
		c.pulls = append(c.pulls, pull{number: 1, state: "closed", merged: true, title: "First", into: "main"}, pull{number: 2, state: "closed", title: "Second", into: "main"}, pull{number: 3, state: "open", draft: true, title: "Third", into: "main"})
	})
	rows := func(path string) (list []string) {
		t.Helper()
		_, body, _ := strings.Cut(w.want(t, w.alice, path, 200), `<ul class="rows work">`)
		body, _, _ = strings.Cut(body, "</ul>")
		for _, one := range strings.Split(body, "<li>")[1:] {
			list = append(list, links(one)[regexp.MustCompile(`(?s)<h3><a [^>]*>(.*?)</a>`).FindStringSubmatch(one)[1]]+" "+strings.TrimSpace(plainText(one)))
		}
		return list
	}
	for path, want := range map[string][]string{
		"/repositories/1/issues": {
			"/repositories/1/tasks/8 Another #8 by “trudy” on another server, 1 January 0001 2 comments",
			"/repositories/1/tasks/7 Count the waves #7 by carol, 1 January 0001 fixer 1 proposal",
		},
		"/repositories/1/pulls": {
			"/repositories/1/pulls/100 Count them #100 by the agent fixer, 1 January 0001",
			"/repositories/1/pulls/5 Count more #5 by carol, 24 December 2026",
			"/repositories/1/pulls/3 Third #3 by carol, 1 January 0001 A draft",
		},
		"/repositories/1/pulls?state=closed": {
			"/repositories/1/pulls/2 Second #2 by carol, 1 January 0001 Closed without merging",
			"/repositories/1/pulls/1 First #1 by carol, 1 January 0001 Merged",
		},
	} {
		if got := rows(path); !slices.Equal(got, want) {
			t.Errorf("%s has\n%s\nwant\n%s", path, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	// Thirty are on a page.
	first := w.want(t, w.alice, "/repositories/1/issues?state=closed", 200)
	if got := rows("/repositories/1/issues?state=closed"); len(got) != 30 || !strings.Contains(got[0], "Old 239 ") || !strings.Contains(got[29], "Old 210 ") || links(first)["Newer"] != "" {
		t.Errorf("the first page: %q", got)
	}
	second := links(first)["Older"]
	if got := rows(second); len(got) != 10 || !strings.Contains(got[0], "Old 209 ") || second != "/repositories/1/issues?page=2&state=closed" {
		t.Errorf("the second page, %s: %q", second, got)
	}
	if to := links(w.want(t, w.alice, second, 200)); to["Newer"] != "/repositories/1/issues?state=closed" || to["Older"] != "" {
		t.Errorf("from the second page, one gets to %q and %q", to["Newer"], to["Older"])
	}
	beyond := w.want(t, w.alice, "/repositories/1/issues?state=closed&page=9", 200)
	if text := plainText(beyond); !strings.Contains(text, "There are no more.") || links(beyond)["Newer"] != second {
		t.Errorf("behind the last page: %s", text)
	}
	for _, odd := range []string{"-3", "x", "0", "99999999999999999999"} {
		w.want(t, w.alice, "/repositories/1/issues?page="+odd, 200)
	}
	if to := links(first); to["Open"] != "/repositories/1/issues" || to["Closed"] != "/repositories/1/issues?state=closed" || to["New issue"] != "/repositories/1/issues/new" || to["Issues"] != "/repositories/1/issues" || to["Pull requests"] != "/repositories/1/pulls" {
		t.Errorf("the links: %v", to)
	}
	w.change(func(c *content) { c.issues[0].title, c.issues[0].by, c.pulls[0].long = "Count\u200b them", 99, true })
	if text := plainText(w.want(t, w.alice, "/repositories/1/issues", 200)); !strings.Contains(text, "Count‹U+200B› them #7, 1 January 0001") || strings.Contains(text, "\u200b") {
		t.Errorf("with a letter that nobody sees, by nobody: %s", text)
	}
	if text := plainText(w.want(t, w.alice, "/repositories/1/pulls", 200)); strings.Contains(text, "Count more") || !strings.Contains(text, "Count them #100") || !strings.Contains(text, "One is missing here, because the forge says too much about it.") {
		t.Errorf("with one about which the forge says too much: %s", text)
	}
	w.change(func(c *content) { c.issues, c.noPulls = c.issues[2:], true })
	if text := plainText(w.want(t, w.alice, "/repositories/1/issues", 200)); !strings.Contains(text, "Nothing is open that you can see.") {
		t.Errorf("without open issues: %s", text)
	}
	if text := plainText(w.want(t, w.alice, "/repositories/1/pulls", 200)); !strings.Contains(text, "Nothing is open that you can see.") || strings.Contains(text, "secret detail") {
		t.Errorf("if the forge shows none: %s", text)
	}
}

// Lists say nothing to others, and nothing about agents to who may see only the issues.
func TestWhoSeesLists(t *testing.T) {
	w := newPull(t)
	w.forge.set(func() {
		w.forge.users[10] = "dave"
		w.forge.content[5] = &content{refs: map[string]string{"refs/heads/main": name("m1")}, commits: map[string]commit{name("m1"): {}}, issues: []issue{{number: 7, title: "Seen by all", state: "open"}},
			pulls: []pull{{number: 9, state: "open", title: "Hidden work", into: "main"}}}
		w.forge.members[5] = append(w.forge.members[5], bob)
	})
	w.give(t, "fixer")
	w.exec(t, "INSERT INTO tasks (repository_id, issue, text_hash, target, base, given_by, expires_at) SELECT 5, issue, text_hash, target, base, given_by, expires_at FROM tasks")
	w.exec(t, "INSERT INTO task_agents (task_id, repository_id, agent_id) SELECT t.id, 5, a.agent_id FROM task_agents a, tasks t WHERE t.repository_id = 5")
	dave := w.signIn(t, 10)
	for _, path := range []string{"/repositories/1/issues", "/repositories/1/pulls", "/repositories/1/issues/new"} {
		if text := plainText(w.want(t, dave, path, 404)); !strings.Contains(text, "There is nothing here") || strings.Contains(text, "Count") {
			t.Errorf("%s says to somebody else: %s", path, text)
		}
		w.want(t, w.bob, path, 200) // who may only read
	}
	if text := plainText(w.want(t, w.bob, "/repositories/5/issues", 200)); !strings.Contains(text, "Seen by all") || strings.Contains(text, "fixer") {
		t.Errorf("who may see only the issues gets: %s", text)
	}
	if text := plainText(w.want(t, w.alice, "/repositories/5/issues", 200)); !strings.Contains(text, "fixer") {
		t.Errorf("control: who may see all gets: %s", text)
	}
	if text := plainText(w.want(t, w.alice, "/repositories/1/issues", 200)); strings.Count(text, "fixer") != 1 {
		t.Errorf("agents that work in another repository are here too: %s", text)
	}
	var asked atomic.Int64
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/repo-5/issues") {
				asked.Add(1)
			}
			return false
		}
	})
	if text := plainText(w.want(t, w.bob, "/repositories/5/pulls", 200)); !strings.Contains(text, "You can't see the code") || strings.Contains(text, "Hidden work") {
		t.Errorf("who may see only the issues gets these pull requests: %s", text)
	}
	if asked.Load() != 0 {
		t.Error("Giteon asks the forge for pull requests that somebody may not see")
	}
	if text := plainText(w.want(t, w.alice, "/repositories/5/pulls", 200)); !strings.Contains(text, "Hidden work") || asked.Load() != 1 {
		t.Errorf("control: after %d questions, the pull requests: %s", asked.Load(), text)
	}

	// Whoever isn't signed in gets there afterwards.
	for _, path := range []string{"/repositories/1/issues?state=closed&page=2", "/repositories/1/pulls", "/repositories/1/issues/new"} {
		c := w.browser(t)
		if res, _ := w.request(t, c, "GET", path); res.StatusCode != 303 || res.Header.Get("Location") != "/auth/login" {
			t.Fatalf("without a session = %d to %s", res.StatusCode, res.Header.Get("Location"))
		}
		if res, _ := w.request(t, c, "GET", w.start(t, c, alice)); res.Header.Get("Location") != path {
			t.Errorf("for %s, signing in leads to %s", path, res.Header.Get("Location"))
		}
	}
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/repo-1/issues") } })
	w.want(t, w.alice, "/repositories/1/issues", 503)
}

func TestIssuePage(t *testing.T) {
	w := newWork(t)
	const file = "0123abcd-0123-4567-89ab-0123456789ab"
	w.change(func(c *content) {
		c.issues[0].text = "## Why\n\nSee the [guide](docs/guide.md) and ![a picture](/attachments/" + file + ").\n"
		c.issues[0].opened = longAgo
		c.issues[0].comments = []map[string]any{says(1, "bob", "**Good** [below](#why) <script>alert(1)</script>", 0, nil), says(2, "judy", "Me too.", time.Hour, nil)}
	})
	body := w.want(t, w.alice, page7, 200)
	for _, part := range []string{`<h3 id="in-why">Why</h3>`, `href="/repositories/1/files/docs/guide.md"`, w.forge.URL + "/owner/repo/attachments/" + file, "#7 by carol, ", "<strong>Good</strong>", `href="#s1-in-why"`, "Me too."} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %q: %s", part, body)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "Some of it wouldn't be on a page") {
		t.Errorf("the page has something that it shouldn't: %s", body)
	}
	if got, want := talk(body), []string{"bob wrote, 24 December 2026, 18:00 UTC", "judy wrote, 24 December 2026, 19:00 UTC Me too."}; len(got) != 2 || !strings.HasPrefix(got[0], want[0]) || got[1] != want[1] {
		t.Errorf("people say %q", got)
	}
	if text := w.want(t, w.alice, links(body)["as it is written"], 200); !strings.Contains(text, "## Why") || !strings.Contains(text, "**Good**") || links(text)["as others see it on its page"] != page7 {
		t.Errorf("as it is written: %s", text)
	}

	w.change(func(c *content) { c.issues[0].before = "tru\u200bdy" })
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "#7 by “tru‹U+200B›dy” on another server, 24 December 2026") {
		t.Errorf("one that somebody has imported: %s", text)
	}

	// What an agent reads and nobody would see is there as it is written.
	for _, hidden := range []string{"All of them.\n<!-- and nobody sees this -->", "All of them.\u200b"} {
		w.change(func(c *content) { c.issues[0].text = hidden })
		body := w.want(t, w.alice, page7, 200)
		if !strings.Contains(body, "Some of it wouldn&#39;t be on a page") && !strings.Contains(body, "Some of it wouldn't be on a page") || !strings.Contains(body, "nobody sees this") && !strings.Contains(body, "‹U+200B›") {
			t.Errorf("for %q, the page is: %s", hidden, body)
		}
	}

	// Giteon keeps only the beginning of a long one, and the page says so, however it shows it.
	for text, whole := range map[string]bool{"Short\x7f": true, strings.Repeat("sea ", 9000): false, strings.Repeat("sea ", 9000) + "\u200b<!-- x -->": false, "<!-- x -->" + strings.Repeat("sea ", 9000): false} {
		w.change(func(c *content) { c.issues[0].text = text })
		if body := plainText(w.want(t, w.alice, page7, 200)); strings.Contains(body, "This is only the beginning. See all of it in the forge") == whole || strings.Contains(body, "7F›‹") {
			t.Errorf("with %d bytes: %.300s", len(text), body)
		}
	}

	// The rest of the page is there if the forge doesn't say what people say.
	w.forge.set(func() { w.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/comments") } })
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Giteon couldn't read all of it.") || !strings.Contains(text, "Nobody has given it to agents.") {
		t.Errorf("without the comments: %s", text)
	}
	w.meanwhile("/comments", func() { clear(w.forge.access) })
	if res, body := w.request(t, w.alice, "GET", page7); res.StatusCode != 401 || !strings.Contains(body, "Your sign-in has ended") {
		t.Errorf("if the sign-in ends meanwhile = %d %s", res.StatusCode, body)
	}

	// Bob sees only the issues of the fifth repository. So nothing comes after the comments.
	w = newWork(t)
	few := content{refs: map[string]string{"refs/heads/main": name("m1")}, commits: map[string]commit{name("m1"): {}}, issues: []issue{{number: 9, title: "Few", state: "open", comments: []map[string]any{says(1, "bob", "Good", 0, nil)}}}}
	w.forge.set(func() { w.forge.content[5], w.forge.members[5] = &few, append(w.forge.members[5], bob) })
	w.want(t, w.bob, "/repositories/5/tasks/9", 200) // control
	w.meanwhile("/comments", func() { clear(w.forge.access) })
	if res, body := w.request(t, w.bob, "GET", "/repositories/5/tasks/9"); res.StatusCode != 401 || !strings.Contains(body, "Your sign-in has ended") {
		t.Errorf("if the sign-in ends at last = %d %s", res.StatusCode, body)
	}
}

// What isn't a number of an issue is no question for the forge.
func TestOddNumbers(t *testing.T) {
	w := newPull(t)
	var asked atomic.Int64
	w.forge.set(func() { w.forge.refuse = func(string) bool { asked.Add(1); return false } })
	for _, number := range []string{"0", "-7", "seven", "7x", "99999999999999999999"} {
		for _, part := range []string{"tasks", "pulls"} {
			w.want(t, w.alice, "/repositories/1/"+part+"/"+number, 404)
			if status, _ := w.post(t, w.alice, "/repositories/1/"+part+"/"+number+"/comment", url.Values{"text": {"Hello"}}); status != 404 {
				t.Errorf("a comment on %s %s = %d", part, number, status)
			}
		}
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("Giteon asks the forge %d times", n)
	}
	if w.want(t, w.alice, page7, 200); asked.Load() == 0 {
		t.Error("control: for an issue, it doesn't ask either")
	}
}

// meanwhile changes the forge before it answers a question for the first time.
func (w *taskWork) meanwhile(question string, change func()) {
	var once sync.Once
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, question) {
				once.Do(func() { w.forge.set(change) })
			}
			return false
		}
	})
}

func TestSayingSomething(t *testing.T) {
	w := newPull(t)
	w.forge.set(func() { w.forge.users[10] = "dave" })
	dave := w.signIn(t, 10)
	for path, number := range map[string]int64{page7: 7, page5: 5} {
		say := func(c *http.Client, text string, more ...string) (int, string) {
			t.Helper()
			form := url.Values{"text": {text}}
			for _, name := range more {
				form.Set(name, "yes")
			}
			return w.post(t, c, path+"/comment", form)
		}
		// To look at it first sends nothing.
		status, body := say(w.bob, "**Well** <b onclick=\"x()\">done</b>\r\n\r\n</textarea><script>alert(1)</script>", "look")
		if status != 200 || !strings.Contains(body, "<strong>Well</strong>") || !strings.Contains(body, "Others would see it like this.") || strings.Contains(body, "<script>alert") || strings.Contains(body, "onclick=\"x") ||
			draft(body) != "**Well** <b onclick=\"x()\">done</b>\n\n</textarea><script>alert(1)</script>" || len(w.said(number)) != 0 {
			t.Errorf("looking at it first = %d, %q: %s", status, w.said(number), body)
		}
		for text, problem := range map[string]string{
			"": "Write something first.", " \r\n\t": "Write something first.",
			strings.Repeat("a", 32<<10): "It is too long for one text. Make it shorter, or make two of it.", strings.Repeat("\"", 17<<10): "It is too long for one text. Make it shorter, or make two of it.",
		} {
			status, body := say(w.bob, text)
			_, form, _ := strings.Cut(body, `id="say"`) // where the form is, and not at the top
			if status != 422 || problemOf(form) != problem || len(w.said(number)) != 0 || strings.TrimSpace(text) != "" && draft(body) != text {
				t.Errorf("saying %.20q = %d %.300s, and the draft is %.20q", text, status, problemOf(body), draft(body))
			}
		}
		if status, to := say(w.bob, "First\r\nsecond"); status != 303 || to != path+"#last" {
			t.Errorf("who may read says something = %d %s", status, to)
		}
		if status, to := say(w.alice, strings.Repeat("b", 32<<10-3)); status != 303 || to != path+"#last" {
			t.Errorf("something long = %d %.300s", status, to)
		}
		if got := w.said(number); len(got) != 2 || got[0] != "bob: First\nsecond" || !strings.HasPrefix(got[1], "alice: bbb") {
			t.Errorf("the forge has %.100q", got)
		}
		body = w.want(t, w.alice, path, 200)
		if got := talk(body); len(got) != 2 || !strings.Contains(got[1], "bbb") || strings.Contains(got[1], "only the beginning") || strings.Count(body, `id="last"`) != 1 || draft(body) != "" {
			t.Errorf("the page then has %.300q", got)
		}

		// Others can't, and hear nothing.
		if status, body := say(dave, "Hello"); status != 404 || strings.Contains(body, "Count") || len(w.said(number)) != 2 {
			t.Errorf("somebody else = %d %s", status, body)
		}
		if status, body := say(w.browser(t), "Hello"); status != 401 || !strings.Contains(body, "Your sign-in has ended") || !strings.Contains(body, `<div class="text">Hello</div>`) || len(w.said(number)) != 2 {
			t.Errorf("without a session = %d %s", status, body)
		}
		other := func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }
		if status, _ := w.post(t, w.alice, path+"/comment", url.Values{"text": {"Hello"}}, other); status != 403 || len(w.said(number)) != 2 {
			t.Errorf("from another site = %d", status)
		}

		// If nobody knows whether it is there, the page says so, and shows that it is.
		w.change(func(c *content) { c.lost = true })
		status, body = say(w.alice, "Lost")
		if status != 422 || problemOf(body) != "The forge didn't say whether it did that. Look before you try again." || draft(body) != "Lost" || !strings.HasSuffix(talk(body)[2], "Lost") {
			t.Errorf("without an answer = %d %s, %q", status, problemOf(body), talk(body))
		}
		w.change(func(c *content) { c.lost = false })
	}

	// Somebody has closed it to others.
	w.change(func(c *content) { c.issues[0].locked = true })
	if body := w.want(t, w.bob, page7, 200); draft(body) != "no form" {
		t.Errorf("who may only read gets a form: %s", body)
	}
	if status, body := w.post(t, w.bob, page7+"/comment", url.Values{"text": {"Hello <b>"}}); status != 422 || len(w.said(7)) != 3 || !strings.Contains(body, "Count the waves") ||
		problemOf(body) != "The forge doesn't let you do that here. Somebody may have closed this to others." || !strings.Contains(plainText(body), "Copy what you still need. Hello <b>") {
		t.Errorf("who may only read = %d %s", status, body)
	}
	if body := w.want(t, w.alice, page7, 200); draft(body) != "" {
		t.Errorf("control: who may write gets: %s", body)
	}
	if status, _ := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"Hello"}}); status != 303 || len(w.said(7)) != 4 {
		t.Errorf("control: who may write = %d", status)
	}
	w.change(func(c *content) { c.issues[0].locked = false })

	w.meanwhile("/comments", func() { w.forge.archived = 1 })
	if status, body := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"Hello"}}); status != 422 || len(w.said(7)) != 4 || problemOf(body) != "The forge doesn't take this now. Look at it there." || draft(body) != "Hello" {
		t.Errorf("if somebody archives it meanwhile = %d %s", status, problemOf(body))
	}

	w.forge.set(func() { w.forge.archived = 1 })
	for _, path := range []string{page7, page5} {
		if body := w.want(t, w.alice, path, 200); draft(body) != "no form" || strings.Contains(body, "/close") {
			t.Errorf("there is a form in an archived repository: %s", body)
		}
		if status, body := w.post(t, w.alice, path+"/comment", url.Values{"text": {"Hello"}}); status != 422 || len(w.said(7)) != 4 || problemOf(body) != "This repository is archived, so nobody can change anything in it." || !strings.Contains(plainText(body), "Copy what you still need. Hello") {
			t.Errorf("in an archived repository = %d %s", status, plainText(body))
		}
	}
}

func TestClosing(t *testing.T) {
	w := newPull(t)
	w.change(func(c *content) { c.issues[1].by, c.pulls[0].by = bob, bob })
	does := func(c *http.Client, path string) (int, string) {
		t.Helper()
		return w.post(t, c, path, url.Values{})
	}
	for path, number := range map[string]int64{"/repositories/1/tasks/8": 8, page5: 5} { // Bob may only read, and has opened both
		if body := w.want(t, w.bob, path, 200); !strings.Contains(body, path+"/close") {
			t.Errorf("who has opened it can't close it: %s", body)
		}
		for what, c := range map[string]*http.Client{"who has opened it": w.bob, "who may write": w.alice} {
			if status, to := does(c, path+"/close"); status != 303 || to != path || w.state(number) != "closed" {
				t.Errorf("%s closes %s = %d %s", what, path, status, to)
			}
			if body := w.want(t, c, path, 200); !strings.Contains(body, path+"/reopen") || strings.Contains(body, path+"/close") || !strings.Contains(body, ">Closed</h2>") {
				t.Errorf("then, the page of %s is: %s", path, body)
			}
			if status, to := does(c, path+"/reopen"); status != 303 || to != path || w.state(number) != "open" {
				t.Errorf("%s opens %s again = %d %s", what, path, status, to)
			}
		}
	}
	if body := w.want(t, w.bob, page7, 200); strings.Contains(body, "/close") {
		t.Errorf("Bob may close Carol's issue: %s", body)
	}
	if status, body := does(w.bob, page7+"/close"); status != 422 || problemOf(body) != "The forge doesn't let you do that here. Somebody may have closed this to others." || w.state(7) != "open" {
		t.Errorf("closing Carol's issue = %d %s", status, problemOf(body))
	}
	w.change(func(c *content) { c.issues[0].needs = 8 })
	if status, body := does(w.alice, page7+"/close"); status != 422 || problemOf(body) != "It depends on something that is still open. The forge shows what that is." || w.state(7) != "open" {
		t.Errorf("closing what needs another = %d %s", status, problemOf(body))
	}
	w.change(func(c *content) { c.issues[1].state = "closed" })
	if status, _ := does(w.alice, page7+"/close"); status != 303 || w.state(7) != "closed" {
		t.Errorf("control: closing it afterwards = %d", status)
	}

	// What is merged stays like that.
	w.change(func(c *content) { c.pulls[0].updated = longAgo })
	if status, _ := w.mergeIt(t, w.alice, w.seenThere(t, page5)); status != 303 {
		t.Fatalf("merging = %d", status)
	}
	if body := w.want(t, w.alice, page5, 200); strings.Contains(body, "/reopen") {
		t.Errorf("somebody can open it again: %s", body)
	}
	if status, body := does(w.alice, page5+"/reopen"); status != 422 || problemOf(body) != "Somebody has merged it already." {
		t.Errorf("opening it again = %d %s", status, problemOf(body))
	}
	w.forge.set(func() { w.forge.archived = 1 })
	if status, _ := does(w.alice, "/repositories/1/tasks/8/reopen"); status != 422 || w.state(8) != "closed" {
		t.Errorf("in an archived repository = %d, and it is %s", status, w.state(8))
	}
}

func TestNewIssue(t *testing.T) {
	w := newWork(t)
	w.forge.set(func() { w.forge.users[10] = "dave" })
	dave := w.signIn(t, 10)
	const list = "/repositories/1/issues"
	count := func() (n int) {
		w.forge.set(func() { n = len(w.forge.content[1].issues) })
		return n
	}
	body := w.want(t, w.bob, list+"/new", 200)
	if draft(body) != "" || !strings.Contains(body, "exactly as it is written") {
		t.Errorf("the form: %s", body)
	}
	for _, tc := range []struct {
		title, text, problem string
	}{
		{" \u00a0", "Text", "Give it a title, so that others know what it is about."},
		{strings.Repeat("é", 256), "Text", "Its title is too long. Put some of it into the text."},
		{"Title", strings.Repeat("a", 40<<10), "It is too long for one text. Make it shorter, or make two of it."},
		{"Title", "  \n", "Write something first."},
	} {
		status, body := w.post(t, w.bob, list, url.Values{"title": {tc.title}, "text": {tc.text}})
		if status != 422 || problemOf(body) != tc.problem || draft(body) != tc.text || count() != 2 {
			t.Errorf("%.10q = %d %.300s", tc.title, status, problemOf(body))
		}
	}
	status, body := w.post(t, w.bob, list, url.Values{"title": {`"><b>Title`}, "text": {"**Look**"}, "look": {"yes"}})
	if status != 200 || !strings.Contains(body, "<strong>Look</strong>") || !strings.Contains(body, `value="&#34;&gt;&lt;b&gt;Title"`) || draft(body) != "**Look**" || count() != 2 {
		t.Errorf("looking at it first = %d: %s", status, body)
	}
	if status, _ := w.post(t, dave, list, url.Values{"title": {"Title"}}); status != 404 || count() != 2 {
		t.Errorf("somebody else = %d", status)
	}
	if status, body := w.post(t, w.browser(t), list, url.Values{"title": {"Title"}}); status != 401 || !strings.Contains(body, "Your sign-in has ended") || count() != 2 {
		t.Errorf("without a session = %d %s", status, body)
	}

	status, to := w.post(t, w.bob, list, url.Values{"title": {"  Count \r\n the gulls "}, "text": {"All\r\nof them."}})
	if status != 303 || to != "/repositories/1/tasks/9" || count() != 3 {
		t.Fatalf("a new issue = %d %s", status, to)
	}
	w.forge.set(func() {
		if one := w.forge.content[1].issues[2]; one.title != "Count the gulls" || one.text != "All\nof them." || one.by != bob {
			t.Errorf("the forge has %+v", one)
		}
	})
	w.want(t, w.bob, to, 200)
	if status, to := w.post(t, w.alice, list, url.Values{"title": {strings.Repeat("é", 255)}}); status != 303 || to != "/repositories/1/tasks/10" {
		t.Errorf("only a long title = %d %s", status, to)
	}

	w.change(func(c *content) { c.lost = true })
	if status, body := w.post(t, w.alice, list, url.Values{"title": {"Lost"}, "text": {"Text"}}); status != 422 || problemOf(body) != "The forge didn't say whether it did that. Look before you try again." || draft(body) != "Text" {
		t.Errorf("without an answer = %d %s", status, problemOf(body))
	}
	w.forge.set(func() { w.forge.archived = 1 })
	if body := w.want(t, w.alice, list+"/new", 200); draft(body) != "no form" || !strings.Contains(body, "is archived") {
		t.Errorf("the form in an archived repository: %s", body)
	}
	if body := w.want(t, w.alice, list, 200); links(body)["New issue"] != "" {
		t.Errorf("there is a link to the form in an archived repository: %s", body)
	}
	n := count()
	if status, body := w.post(t, w.alice, list, url.Values{"title": {"Title"}}); status != 422 || problemOf(body) != "This repository is archived, so nobody can change anything in it." || count() != n {
		t.Errorf("in an archived repository = %d %s", status, problemOf(body))
	}

	// The second repository has none.
	w.want(t, w.alice, "/repositories/2/issues/new", 404)
	if body := w.want(t, w.alice, "/repositories/2/issues", 200); links(body)["New issue"] != "" {
		t.Errorf("there is a link to the form in a repository without issues: %s", body)
	}
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasPrefix(call, "POST ") {
				t.Errorf("Giteon asks for %s", call)
			}
			return false
		}
	})
	if status, _ := w.post(t, w.alice, "/repositories/2/issues", url.Values{"title": {"Title"}}); status != 404 {
		t.Errorf("a new issue in a repository without issues = %d", status)
	}

	// What somebody may do can end while they do it.
	for what, tc := range map[string]struct {
		change func(f *fakeForge)
		status int
		says   string
	}{
		"nothing (control)": {func(*fakeForge) {}, 303, "/repositories/1/tasks/"},
		"the sign-in":       {func(f *fakeForge) { clear(f.access) }, 401, "Your sign-in has ended"},
		"the consent":       {func(f *fakeForge) { f.narrow[bob] = []string{"openid"} }, 403, "Giteon needs more access"},
		"all rights":        {func(f *fakeForge) { f.members[1] = []int64{alice} }, 404, "There is nothing here"},
	} {
		w := newWork(t)
		w.meanwhile("POST /api/v1/repos/owner/repo-1/issues", func() { tc.change(w.forge) })
		status, body := w.post(t, w.bob, list, url.Values{"title": {"Title"}, "text": {"Line <b>\r\n\xff"}})
		if status != tc.status || !strings.Contains(body, tc.says) || strings.Contains(body, "secret detail") {
			t.Errorf("if %s ends = %d %s", what, status, plainText(body))
		}
		if what == "nothing (control)" {
			continue
		}
		if text := strings.Join(strings.Fields(html.UnescapeString(body)), " "); !strings.Contains(text, `<div class="text">Title</div> <div class="text">Line <b> �</div>`) || strings.Contains(body, "<b>") || !strings.Contains(body, "Copy what you still need.") {
			t.Errorf("if %s ends, the text is gone: %s", what, body)
		}
	}
	nobody := w.browser(t)
	if status, body := w.post(t, nobody, page7+"/comment", url.Values{"text": {strings.Repeat("&", 20_000)}}); status != 401 || !strings.Contains(body, "Some of it is too long for this page.") {
		t.Errorf("without a session, a long comment = %d %.3000s", status, body)
	}
	for _, form := range []url.Values{{}, {"text": {" \r\n"}}} { // nothing is lost
		if status, to := w.post(t, nobody, page7+"/comment", form); status != 303 || to != "/auth/login" {
			t.Errorf("without a session, the form %v = %d %s", form, status, to)
		}
	}
}

// A new issue goes to agents as somebody has written it here, and what others say below it doesn't.
func TestAgentsGetWhatIsWritten(t *testing.T) {
	w := newWork(t)
	_, to := w.post(t, w.alice, "/repositories/1/issues", url.Values{"title": {"Count"}, "text": {"Line\r\n\r\n* one"}})
	if status, _ := w.post(t, w.bob, to+"/comment", url.Values{"text": {"And do something else"}}); status != 303 {
		t.Fatalf("a comment = %d", status)
	}
	form := url.Values{"seen": {hidden(w.want(t, w.alice, to, 200), to+"/give", "seen")}, "agent": {w.ids["fixer"]}}
	if status, answer := w.post(t, w.alice, to+"/give", form); status != 303 {
		t.Fatalf("giving = %d %s", status, problemOf(answer))
	}
	got := w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.taskOf(t, "fixer", 9), "", 200, apitest.Task, withKey(w.leases["fixer"]))
	if field(t, got, "title") != "Count" || field(t, got, "text") != "Line\n\n* one" || strings.Contains(got, "something else") {
		t.Errorf("the agent gets %s", got)
	}
}
