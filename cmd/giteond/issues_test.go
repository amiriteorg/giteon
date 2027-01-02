package main

import (
	"context"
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
	"github.com/amiriteorg/giteon/internal/web"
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
		c.pulls = append(c.pulls, pull{number: 1, state: "closed", merged: true, title: "First", into: "main"}, pull{number: 2, state: "closed", title: "Second", into: "main", opened: time.Date(2026, 12, 31, 23, 30, 0, 0, time.FixedZone("", -5*3600))}, pull{number: 3, state: "open", draft: true, title: "Third", into: "main"})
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
			"/repositories/1/pulls/2 Second #2 by carol, 1 January 2027 Closed without merging",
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
	if to := links(w.want(t, w.alice, "/repositories/1/pulls", 200)); to["New issue"] != "" || to["Open"] != "/repositories/1/pulls" {
		t.Errorf("above the pull requests there are links to %v", to)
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
	w.change(func(c *content) { c.pulls = c.pulls[:1] })
	if text := plainText(w.want(t, w.alice, "/repositories/1/pulls", 200)); strings.Contains(text, "There are no more.") || strings.Contains(text, "Nothing is open") || !strings.Contains(text, "One is missing here") {
		t.Errorf("with only that one: %s", text)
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

	// Who may not see the issues gets no form for a new one either.
	w.forge.set(func() {
		w.forge.refuse, w.forge.forbid = nil, func(call string) bool { return strings.HasSuffix(call, "/repo-1/issues") }
	})
	if body := w.want(t, w.bob, "/repositories/1/issues", 200); links(body)["New issue"] != "" || !strings.Contains(plainText(body), "Nothing is open that you can see.") {
		t.Errorf("who may not see the issues gets: %s", body)
	}
	w.forge.set(func() { w.forge.forbid = nil })
	if body := w.want(t, w.bob, "/repositories/1/issues", 200); links(body)["New issue"] != "/repositories/1/issues/new" {
		t.Errorf("control: who may see them gets: %s", body)
	}

	// The issues can be on another website.
	w.change(func(c *content) { c.tracker = true })
	if body := w.want(t, w.alice, "/repositories/1/issues", 200); links(body)["New issue"] != "" {
		t.Errorf("if they are on another website: %s", body)
	}
	w.want(t, w.alice, "/repositories/1/issues/new", 404)
	if status, _ := w.post(t, w.alice, "/repositories/1/issues", url.Values{"title": {"Title"}}); status != 404 {
		t.Errorf("a new issue there = %d", status)
	}
	if text := plainText(w.want(t, w.alice, "/repositories/1", 200)); strings.Contains(text, "couldn't read the issues") {
		t.Errorf("the page of the repository: %s", text)
	}
}

// When the agents' time is over, a list still says what they have proposed.
func TestListsAfterATask(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	row := func() string {
		text := plainText(w.want(t, w.alice, "/repositories/1/issues", 200))
		_, text, _ = strings.Cut(text, "Count the waves")
		return text
	}
	if text := row(); !strings.Contains(text, "1 proposal") || !strings.Contains(text, "fixer, scout") {
		t.Errorf("control: %s", text)
	}
	w.change(func(c *content) { c.issues[0].state = "closed" }) // as a merge does it
	if text := plainText(w.want(t, w.alice, "/repositories/1/issues?state=closed", 200)); !strings.Contains(text, "1 proposal") || strings.Contains(text, "fixer") {
		t.Errorf("when the issue is closed: %s", text)
	}
	w.change(func(c *content) { c.issues[0].state = "open" })
	if status, _ := w.post(t, w.alice, page7+"/end", url.Values{}); status != 303 {
		t.Fatalf("ending it = %d", status)
	}
	if text := row(); !strings.Contains(text, "1 proposal") || strings.Contains(text, "fixer") || strings.Contains(text, "scout") {
		t.Errorf("afterwards: %s", text)
	}
}

// Who sees only the issues keeps what they have written about a pull request.
func TestWritingWithoutTheCode(t *testing.T) {
	w := newPull(t)
	few := content{refs: map[string]string{"refs/heads/main": name("m1")}, commits: map[string]commit{name("m1"): {}}, pulls: []pull{{number: 9, state: "open", title: "Hidden work", into: "main"}}}
	w.forge.set(func() { w.forge.content[5], w.forge.members[5] = &few, append(w.forge.members[5], bob) })
	w.forge.set(func() { w.forge.archived = 5 })
	for _, form := range []url.Values{{"text": {"Hello <b>"}}, {"text": {"Hello <b>"}, "look": {"yes"}}} {
		_, body := w.post(t, w.bob, "/repositories/5/pulls/9/comment", form)
		if text := plainText(body); !strings.Contains(text, "You can't see the code") || strings.Contains(text, "Hidden work") || !strings.Contains(text, "Copy what you still need. Hello <b>") {
			t.Errorf("for %v: %s", form, text)
		}
	}
}

func TestIssuePage(t *testing.T) {
	w := newWork(t)
	const file = "0123abcd-0123-4567-89ab-0123456789ab"
	w.change(func(c *content) {
		c.issues[0].text = "## Why\n\nSee the [guide](docs/guide.md) and ![a picture](/attachments/" + file + "). This [isn't one](/attachments/" + file + "0).\n"
		c.issues[0].opened = longAgo
		c.issues[0].comments = []map[string]any{says(1, "bob", "**Good** [below](#why) <script>alert(1)</script>", 0, nil), says(2, "judy", "Me too.", time.Hour, nil)}
	})
	body := w.want(t, w.alice, page7, 200)
	for _, part := range []string{`<h3 id="in-why">Why</h3>`, `href="/repositories/1/files/docs/guide.md"`, w.forge.URL + "/owner/repo/attachments/" + file, "#7 by carol, ", "<strong>Good</strong>", `href="#s1-in-why"`, "Me too."} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %q: %s", part, body)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "Some of it wouldn't be on a page") || !strings.HasSuffix(links(body)["isn't one"], "/"+file+"0") || strings.Contains(body, w.forge.URL+"/owner/repo/attachments/"+file+"0") {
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
		status, body := say(w.bob, "**Well** <b onclick=\"x()\">done</b>\r\n\r\n</textarea><script>alert(1)</script>\r\n\r\n# Why", "look")
		if status != 200 || !strings.Contains(body, "<strong>Well</strong>") || !strings.Contains(body, "Others would see it like this.") || strings.Contains(body, "<script>alert") || strings.Contains(body, "onclick=\"x") ||
			!strings.Contains(body, `id="draft-in-why"`) || draft(body) != "**Well** <b onclick=\"x()\">done</b>\n\n</textarea><script>alert(1)</script>\n\n# Why" || len(w.said(number)) != 0 {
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

	w.change(func(c *content) { c.pulls[0].odd = map[string]any{"is_locked": true} })
	if body := w.want(t, w.bob, page5, 200); draft(body) != "no form" {
		t.Errorf("for a pull request, who may only read gets a form: %s", body)
	}
	if body := w.want(t, w.alice, page5, 200); draft(body) != "" {
		t.Errorf("control: for a pull request, who may write gets: %s", body)
	}
	w.change(func(c *content) { c.pulls[0].odd = nil })

	w.meanwhile("/comments", func() { w.forge.archived = 1 })
	if status, body := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"Hello there"}}); status != 422 || len(w.said(7)) != 4 || problemOf(body) != "The forge doesn't take this now. Look at it there." || draft(body) != "Hello there" {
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

// Somebody looks at a comment first because of how it will look, and long comments above it don't take that away.
func TestLookingBelowLongComments(t *testing.T) {
	w := newPull(t)
	w.change(func(c *content) {
		for i := range 20 {
			c.issues[0].comments = append(c.issues[0].comments, says(100+i, "bob", "*First* "+strings.Repeat("much ", 6000), 0, nil))
		}
	})
	_, body := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"**Well**"}, "look": {"yes"}})
	if !strings.Contains(body, "<strong>Well</strong>") {
		t.Errorf("the comment isn't there as others would see it: %.3000s", plainText(body))
	}
	if !strings.Contains(body, "<em>First</em>") || !strings.Contains(body, ">*First* much") {
		t.Error("control: Giteon reads all of the comments above, or none")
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
			body := w.want(t, c, path, 200)
			if strings.Contains(body, path+"/reopen") == (number == 5) || strings.Contains(body, path+"/close") || !strings.Contains(body, ">Closed</h2>") {
				t.Errorf("then, the page of %s is: %s", path, body)
			}
			if number == 5 { // the forge looks at its branches again, and Giteon leaves that to its page
				if to := links(body)["Open it again in the forge"]; to != "https://forge.example/pulls/5" {
					t.Errorf("one can open a pull request again at %q", to)
				}
				if status, _ := does(c, path+"/reopen"); status < 400 || w.state(number) != "closed" {
					t.Errorf("%s opens %s again = %d", what, path, status)
				}
				w.change(func(c *content) { c.pulls[0].state = "open" })
				continue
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
	if body := w.want(t, w.alice, page5, 200); strings.Contains(body, "/close") || strings.Contains(body, "Open it again") {
		t.Errorf("somebody can close it or open it again: %s", body)
	}
	if status, body := does(w.alice, page5+"/close"); status != 422 || problemOf(body) != "Somebody has merged it already." {
		t.Errorf("closing it = %d %s", status, problemOf(body))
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
		{strings.Repeat("é", 128), "Text", "Its title is too long. Put some of it into the text."},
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
	// What agents would read and nobody would see is there as it is written, as on the page of the issue.
	if _, body := w.post(t, w.bob, list, url.Values{"title": {"Title"}, "text": {"**Look** <!-- and this -->"}, "look": {"yes"}}); strings.Contains(body, "<strong>Look</strong>") || !strings.Contains(body, `<div class="text">**Look** &lt;!-- and this --&gt;</div>`) {
		t.Errorf("looking at something hidden first: %s", body)
	}
	if status, _ := w.post(t, dave, list, url.Values{"title": {"Title"}}); status != 404 || count() != 2 {
		t.Errorf("somebody else = %d", status)
	}
	if status, body := w.post(t, w.browser(t), list, url.Values{"title": {"Title"}}); status != 401 || !strings.Contains(body, "Your sign-in has ended") || count() != 2 {
		t.Errorf("without a session = %d %s", status, body)
	}

	status, to := w.post(t, w.bob, list, url.Values{"title": {" \u00a0Count\r\nthe  gulls\u3000? "}, "text": {"All\r\nof them."}})
	if status != 303 || to != "/repositories/1/tasks/9" || count() != 3 {
		t.Fatalf("a new issue = %d %s", status, to)
	}
	w.forge.set(func() {
		if one := w.forge.content[1].issues[2]; one.title != "Count the  gulls\u3000?" || one.text != "All\nof them." || one.by != bob {
			t.Errorf("the forge has %+v", one)
		}
	})
	w.want(t, w.bob, to, 200)
	if status, to := w.post(t, w.alice, list, url.Values{"title": {strings.Repeat("é", 127) + "e"}}); status != 303 || to != "/repositories/1/tasks/10" {
		t.Errorf("only a long title = %d %s", status, to)
	}

	w.change(func(c *content) { c.lost = true })
	if status, body := w.post(t, w.alice, list, url.Values{"title": {"Lost"}, "text": {"Text"}}); status != 422 || !strings.HasPrefix(problemOf(body), "The forge didn't say whether it did that. Look before you try again. <a") || links(body)["See the newest issues"] != list || draft(body) != "Text" {
		t.Errorf("without an answer = %d %s", status, problemOf(body))
	}
	w.change(func(c *content) { c.lost = false })
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/issues" }
	})
	before := count()
	if status, body := w.post(t, w.alice, list, url.Values{"title": {"Lost"}, "text": {"Text"}}); status != 422 || problemOf(body) != "The forge doesn't answer now, so Giteon hasn't sent this. If you have sent it before, look whether it is there already." || count() != before {
		t.Errorf("while nobody knows whether it is there = %d %s", status, problemOf(body))
	}
	w.forge.set(func() { w.forge.refuse, w.forge.archived = nil, 1 })
	if body := w.want(t, w.alice, list+"/new", 200); draft(body) != "no form" || !strings.Contains(body, "is archived") {
		t.Errorf("the form in an archived repository: %s", body)
	}
	if body := w.want(t, w.alice, list, 200); links(body)["New issue"] != "" {
		t.Errorf("there is a link to the form in an archived repository: %s", body)
	}
	n := count()
	if status, body := w.post(t, w.alice, list, url.Values{"title": {"Title"}, "text": {"Text <b>"}}); status != 422 || problemOf(body) != "This repository is archived, so nobody can change anything in it." || count() != n ||
		strings.Count(body, "is archived") != 1 || !strings.Contains(plainText(body), "Copy what you still need. Title Text <b>") {
		t.Errorf("in an archived repository = %d %s", status, body)
	}

	// The second repository has none.
	w.want(t, w.alice, "/repositories/2/issues/new", 404)
	if body := w.want(t, w.alice, "/repositories/2/issues", 200); links(body)["New issue"] != "" {
		t.Errorf("there is a link to the form in a repository without issues: %s", body)
	}
	if body := w.want(t, w.alice, "/repositories/3/issues", 200); links(body)["New issue"] != "/repositories/3/issues/new" {
		t.Errorf("control: a repository without commits can have some, and its list is: %s", body)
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

// What agents get is in the form that gives it to them, because a page of it can look different.
func TestWhatAgentsGetIsInTheForm(t *testing.T) {
	w := newWork(t)
	raw := func(c *http.Client) string {
		t.Helper()
		_, form, _ := strings.Cut(w.want(t, c, page7, 200), `action="`+page7+`/give"`)
		form, _, _ = strings.Cut(form, "</form>")
		if found := regexp.MustCompile(`(?s)<div class="text raw"[^>]*>(.*?)</div>`).FindStringSubmatch(form); found != nil {
			return html.UnescapeString(found[1])
		}
		return "nothing"
	}
	for _, text := range []string{"## Why\n\nCount *them* [all](https://example.org/a?b&c).\n", "1. One <b>wave</b>\n1. Two\n"} {
		w.change(func(c *content) { c.issues[0].text = text })
		if got := raw(w.alice); got != text || !strings.Contains(w.want(t, w.alice, page7, 200), `<div class="prose">`) {
			t.Errorf("the form has %q, want %q", got, text)
		}
		w.give(t, "fixer")
		if got := field(t, w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+w.task(t, "fixer"), "", 200, apitest.Task, withKey(w.leases["fixer"])), "text"); got != text {
			t.Errorf("the agent gets %q, want %q", got, text)
		}
		if got := raw(w.bob); got != "nothing" {
			t.Errorf("who may not give it to agents gets %q", got)
		}
	}
	// It is there only once if the page has it as it is written anyway.
	for _, text := range []string{"", "All\u200b of them.", "All of them. <!-- and this -->"} {
		w.change(func(c *content) { c.issues[0].text = text })
		if got := raw(w.alice); got != "nothing" || strings.Contains(w.want(t, w.alice, page7, 200), "they get exactly this") {
			t.Errorf("for %q, the form has %q", text, got)
		}
	}
	w.change(func(c *content) { c.issues[0].text = "" })
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Only its title.") || !strings.Contains(text, "and nothing that others say below it.") {
		t.Errorf("an issue without a text: %s", text)
	}
	w.change(func(c *content) { c.issues[0].title = "Count\u200b them" })
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Count‹U+200B› them") || !strings.Contains(text, "There are characters in its title that nobody would see.") {
		t.Errorf("with a letter that nobody sees in the title: %s", text)
	}
	w.change(func(c *content) { c.issues[0].title = " \u00a0" })
	if body := w.want(t, w.alice, "/repositories/1/issues", 200); links(body)["No title"] != page7 || links(w.want(t, w.alice, "/repositories/1", 200))["No title"] != page7 {
		t.Errorf("nothing leads to an issue without a title: %s", body)
	}
}

// The same form can come twice: because nobody has heard how the first one ended, or because somebody presses its button twice.
func TestSendingItTwice(t *testing.T) {
	w := newPull(t)
	const unsure = "The forge didn't say whether it did that. Look before you try again."
	count := func() (n int) {
		w.forge.set(func() { n = len(w.forge.content[1].issues) })
		return n
	}
	for path, number := range map[string]int64{page7: 7, page5: 5} {
		say := func(c *http.Client, text string) (int, string) {
			t.Helper()
			return w.post(t, c, path+"/comment", url.Values{"text": {text}})
		}
		w.change(func(c *content) { c.lost = true })
		if status, body := say(w.alice, "One\r\ntwo"); status != 422 || problemOf(body) != unsure {
			t.Fatalf("control: without an answer = %d %s", status, body)
		}
		w.change(func(c *content) { c.lost = false })
		if status, to := say(w.alice, "One\r\ntwo"); status != 303 || to != path+"#last" || len(w.said(number)) != 1 {
			t.Errorf("sending it again = %d %s, and the forge has %q", status, to, w.said(number))
		}
		for _, next := range []struct {
			who  *http.Client
			text string
			want int
		}{{w.alice, "One\r\ntwo!", 2}, {w.alice, "One\r\ntwo", 3}, {w.bob, "One\r\ntwo", 4}, {w.alice, "One\r\ntwo", 5}} { // after others, it is an answer to them
			if status, to := say(next.who, next.text); status != 303 || len(w.said(number)) != next.want {
				t.Errorf("control: %q = %d %s, and the forge has %q", next.text, status, to, w.said(number))
			}
		}

		// What is old, or comes from elsewhere, isn't this one.
		for what, change := range map[string]map[string]any{
			"from long ago, and somebody has changed it now": {"updated_at": time.Now()},
			"on another server": {"created_at": time.Now(), "updated_at": time.Now(), "original_author": "alice"},
		} {
			list := []map[string]any{says(alice, "alice", "Yes", 0, change)}
			w.change(func(c *content) {
				if number == 5 {
					c.pulls[0].comments = list
				} else {
					c.issues[0].comments = list
				}
			})
			if status, _ := say(w.alice, "Yes"); status != 303 || len(w.said(number)) != 2 {
				t.Errorf("one that is %s: %d, and the forge has %q", what, status, w.said(number))
			}
		}

		// A review, or that somebody closes it, is an answer too, although it isn't among the comments.
		n := len(w.said(number))
		if status, _ := say(w.alice, "Yes"); status != 303 || len(w.said(number)) != n {
			t.Errorf("control: again without an answer = %d, and the forge has %q", status, w.said(number))
		}
		w.change(func(c *content) {
			if number == 5 {
				c.pulls[0].reviews = []map[string]any{says(3, "carol", "Not yet", 0, map[string]any{"state": "REQUEST_CHANGES", "submitted_at": time.Now()})}
			} else {
				c.issues[0].events = []map[string]any{{"id": 1000, "type": "close", "created_at": time.Now()}}
			}
		})
		if status, _ := say(w.alice, "Yes"); status != 303 || len(w.said(number)) != n+1 {
			t.Errorf("after something else = %d, and the forge has %q", status, w.said(number))
		}
		w.change(func(c *content) {
			c.pulls[0].comments, c.issues[0].comments = c.pulls[0].comments[:min(2, len(c.pulls[0].comments))], c.issues[0].comments[:min(2, len(c.issues[0].comments))]
		})

		// If Giteon can't look first, it sends nothing.
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool { return strings.HasPrefix(call, "GET ") && strings.HasSuffix(call, "/comments") }
		})
		if status, body := say(w.alice, "Third <b>"); status != 422 || len(w.said(number)) != 2 || draft(body) != "Third <b>" || problemOf(body) != "The forge doesn't answer now, so Giteon hasn't sent this. If you have sent it before, look whether it is there already." {
			t.Errorf("if Giteon can't look first = %d %s, and the forge has %q", status, body, w.said(number))
		}
		w.forge.set(func() { w.forge.refuse = nil })
	}

	// Others can write so much meanwhile that Giteon can't look. That keeps nobody from saying something.
	w.change(func(c *content) {
		c.issues[0].comments = nil
		for i := range 80 {
			c.issues[0].comments = append(c.issues[0].comments, says(100+i, "bob", strings.Repeat("much ", 6000), 0, map[string]any{"updated_at": time.Now()}))
		}
	})
	if status, to := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"Enough"}}); status != 303 || len(w.said(7)) != 81 {
		t.Errorf("after too much = %d %s, and the forge has %d", status, problemOf(to), len(w.said(7)))
	}
	w.change(func(c *content) {
		for _, one := range c.issues[0].comments[:80] {
			one["updated_at"] = longAgo
		}
	})
	if status, to := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"Enough"}}); status != 303 || len(w.said(7)) != 81 {
		t.Errorf("again, when too much is old = %d %s, and the forge has %d", status, problemOf(to), len(w.said(7)))
	}

	// An issue needs the same title and the same text.
	form := func(title, text string) url.Values { return url.Values{"title": {title}, "text": {text}} }
	began := count()
	w.change(func(c *content) { c.lost = true })
	if status, body := w.post(t, w.alice, "/repositories/1/issues", form("Gulls", "All\r\nof them")); status != 422 || !strings.HasPrefix(problemOf(body), unsure+" <a") {
		t.Fatalf("control: without an answer = %d %s", status, body)
	}
	w.change(func(c *content) { c.lost = false })
	status, first := w.post(t, w.alice, "/repositories/1/issues", form("Gulls", "All\r\nof them"))
	if status != 303 || count() != began+1 || !strings.Contains(w.want(t, w.alice, first, 200), "Gulls") {
		t.Errorf("sending it again = %d %s, and the forge has %d", status, first, count())
	}
	for i, next := range []struct {
		who *http.Client
		of  url.Values
	}{{w.alice, form("Gulls", "All")}, {w.alice, form("Terns", "All")}, {w.bob, form("Terns", "All")}, {w.alice, form("Terns", "All")}} {
		if status, to := w.post(t, next.who, "/repositories/1/issues", next.of); status != 303 || count() != began+2+i {
			t.Errorf("control: %v = %d %s, and the forge has %d", next.of, status, to, count())
		}
	}
	for i, tc := range []struct {
		what   string
		change func(i *issue)
		more   int
	}{
		{"as it is (control)", func(*issue) {}, 0},
		{"old", func(i *issue) { i.opened = time.Now().Add(-time.Hour) }, 1},
		{"from another server", func(i *issue) { i.before = "alice" }, 2},
		{"closed", func(i *issue) { i.state = "closed" }, 3},
		{"answered", func(i *issue) { i.comments = []map[string]any{says(1, "bob", "Yes", 0, nil)} }, 4},
	} {
		w.change(func(c *content) { tc.change(&c.issues[len(c.issues)-1]) })
		if status, _ := w.post(t, w.alice, "/repositories/1/issues", form("Terns", "All")); status != 303 || count() != began+5+tc.more {
			t.Errorf("%d: one that is %s = %d, and the forge has %d", i, tc.what, status, count())
		}
	}
}

// A browser gives the first one up when somebody presses the button twice, and Giteon goes on with it.
func TestPressingTheButtonTwice(t *testing.T) {
	w := newWork(t)
	for path, form := range map[string]url.Values{page7 + "/comment": {"text": {"Hello"}}, "/repositories/1/issues": {"title": {"Hello"}}} {
		came := make(chan struct{}, 2)
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool {
				if strings.HasPrefix(call, "POST ") {
					came <- struct{}{}
					time.Sleep(300 * time.Millisecond)
				}
				return false
			}
		})
		ctx, giveUp := context.WithCancel(t.Context())
		gone := make(chan error)
		go func() {
			r, _ := http.NewRequestWithContext(ctx, "POST", w.URL+path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			res, err := w.alice.Do(r)
			if err == nil {
				res.Body.Close()
			}
			gone <- err
		}()
		<-came
		giveUp()
		if err := <-gone; err == nil {
			t.Fatal("control: the browser got an answer to the first one")
		}
		if status, to := w.post(t, w.alice, path, form); status != 303 || len(came) != 0 {
			t.Errorf("the second one to %s = %d %s, and Giteon sends it %d more times", path, status, to, len(came))
		}
	}
	var issues int
	if w.change(func(c *content) { issues = len(c.issues) }); len(w.said(7)) != 1 || issues != 3 {
		t.Errorf("the forge has %q, and %d issues", w.said(7), issues)
	}
}

// Whatever happens to the page afterwards, it says that nobody knows what has become of the form.
func TestNoPageAfterAForm(t *testing.T) {
	const unsure = "The forge didn't say whether it did that. Look before you try again."
	for what, then := range map[string]func(f *fakeForge){
		"the forge is gone":     func(f *fakeForge) { f.refuse = func(string) bool { return true } },
		"the sign-in has ended": func(f *fakeForge) { clear(f.access) },
		"it isn't there":        func(f *fakeForge) { f.members[1] = nil },
	} {
		w := newPull(t)
		for _, path := range []string{page7, page5} {
			w.forge.set(func() {
				w.forge.refuse = func(call string) bool {
					if strings.HasPrefix(call, "POST ") {
						w.forge.set(func() { then(w.forge) })
						return true
					}
					return false
				}
			})
			status, body := w.post(t, w.alice, path+"/comment", url.Values{"text": {"Hello <b>"}})
			if status != 422 || !strings.Contains(plainText(body), unsure) || links(body)["See the page"] != path || !strings.Contains(body, `<div class="text">Hello &lt;b&gt;</div>`) || strings.Contains(body, "secret detail") {
				t.Errorf("if %s = %d %s", what, status, body)
			}
			w = newPull(t)
		}
	}

	// It also comes before the connection ends.
	defer func(d time.Duration) { web.LongestAnswer = d }(web.LongestAnswer)
	web.LongestAnswer = time.Second
	w := newWork(t)
	w.change(func(c *content) { c.lost = true })
	slow, sent := time.Duration(0), false
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if sent = sent || strings.HasPrefix(call, "POST "); sent && call == "GET /api/v1/repos/owner/repo-1/issues/7" {
				time.Sleep(slow)
			}
			return false
		}
	})
	if status, body := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"First"}}); status != 422 || draft(body) != "First" {
		t.Errorf("control: a quick one = %d %s", status, body)
	}
	w.forge.set(func() { slow, sent = 3*time.Second, false })
	began := time.Now()
	if status, body := w.post(t, w.alice, page7+"/comment", url.Values{"text": {"Second"}}); status != 422 || !strings.Contains(plainText(body), unsure) || time.Since(began) > 2*time.Second {
		t.Errorf("a slow one = %d %s after %v", status, body, time.Since(began))
	}
}

// If somebody closes an issue who may write, agents don't go on when somebody else opens it again.
func TestClosingEndsTheTask(t *testing.T) {
	w := newWork(t)
	w.change(func(c *content) { c.issues[0].by = bob }) // who may only read
	w.give(t, "fixer")
	id := w.task(t, "fixer")
	get := func(status int) string {
		t.Helper()
		return w.call(t, w.browser(t), "GET", "/api/v1/tasks/"+id, "", status, "", withKey(w.leases["fixer"]))
	}
	does := func(c *http.Client, what string) {
		t.Helper()
		if status, to := w.post(t, c, page7+"/"+what, url.Values{}); status != 303 {
			t.Fatalf("%s = %d %s", what, status, problemOf(to))
		}
	}
	get(200)
	does(w.bob, "close")
	get(409)
	does(w.bob, "reopen")
	get(200) // nobody who may write has ended it
	does(w.alice, "close")
	get(409)
	does(w.bob, "reopen")
	if got := get(409); field(t, got, "error.code") != "ended" {
		t.Errorf("the agent gets %s", got)
	}
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "It has ended. Nobody can propose anything now.") || !strings.Contains(text, "alice ended it for all") {
		t.Errorf("the page: %s", text)
	}
	does(w.alice, "close") // there is nothing to end
	does(w.alice, "reopen")
	again := func() {
		t.Helper()
		w.change(func(c *content) { c.lost, c.issues[0].state = false, "open" })
		w.forge.set(func() { w.forge.refuse = nil })
		w.give(t, "fixer")
		id = w.task(t, "fixer")
		get(200)
	}
	again()

	// Somebody closes it in the forge. Nothing has ended then, and who may write opens it again or ends it.
	w.change(func(c *content) { c.issues[0].state = "closed" })
	get(409)
	if body := w.want(t, w.alice, page7, 200); !strings.Contains(plainText(body), "so nobody works on it now. If somebody opens it again, the agents go on.") || !strings.Contains(body, page7+"/end") {
		t.Errorf("closed in the forge: %s", body)
	}
	if body := w.want(t, w.bob, page7, 200); strings.Contains(body, page7+"/end") {
		t.Errorf("who may only read could end it: %s", body)
	}
	does(w.alice, "reopen")
	get(200)
	w.change(func(c *content) { c.issues[0].state = "closed" })
	does(w.alice, "end")
	if body := w.want(t, w.alice, page7, 200); !strings.Contains(plainText(body), "so nobody works on it any more.") || strings.Contains(body, page7+"/end") {
		t.Errorf("closed and ended: %s", body)
	}
	does(w.bob, "reopen")
	get(409)

	// The forge closes it, and its answer is lost.
	again()
	w.change(func(c *content) { c.lost = true })
	if status, body := w.post(t, w.alice, page7+"/close", url.Values{}); status != 422 || problemOf(body) != "The forge didn't say whether it did that. Look before you try again." || w.state(7) != "closed" {
		t.Errorf("without an answer = %d %s, and it is %s", status, problemOf(body), w.state(7))
	}
	w.change(func(c *content) { c.lost = false })
	does(w.bob, "reopen")
	get(409)

	// The browser goes away while the forge does it.
	again()
	came, goOn := make(chan bool, 1), make(chan bool)
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasPrefix(call, "PATCH ") {
				came <- true
				<-goOn
			}
			return false
		}
	})
	ctx, giveUp := context.WithCancel(t.Context())
	gone := make(chan error)
	go func() {
		r, _ := http.NewRequestWithContext(ctx, "POST", w.URL+page7+"/close", nil)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		_, err := w.alice.Do(r)
		gone <- err
	}()
	<-came
	giveUp()
	if err := <-gone; err == nil {
		t.Fatal("control: the browser got an answer")
	}
	time.Sleep(50 * time.Millisecond) // until Giteon knows that it is gone
	close(goOn)
	for range 100 {
		if text := plainText(w.want(t, w.alice, page7, 200)); strings.Contains(text, "so nobody works on it any more.") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	does(w.bob, "reopen")
	get(409)

	// What the forge refuses ends nothing.
	again()
	w.change(func(c *content) { c.issues[0].needs = 8 })
	if status, _ := w.post(t, w.alice, page7+"/close", url.Values{}); status != 422 || w.state(7) != "open" {
		t.Errorf("closing what needs another = %d, and it is %s", status, w.state(7))
	}
	get(200)
}

// What becomes of a form doesn't say whether something exists that the person may not see, and a form for an issue does nothing with a pull
// request.
func TestFormsForWhatIsNotThere(t *testing.T) {
	w := newPull(t)
	w.change(func(c *content) { c.issues[0].by = bob })
	send := func(c *http.Client, path string) (int, string) {
		t.Helper()
		status, body := w.post(t, c, path, url.Values{"text": {"Hello"}, "agent": {"1"}, "seen": {"x"}})
		return status, regexp.MustCompile(`/repositories/1/(tasks|pulls)/[0-9]+`).ReplaceAllString(body, "")
	}
	for _, path := range []string{page5 + "/close", page5 + "/comment", page5 + "/merge"} {
		if status, _ := send(w.bob, path); status == 404 {
			t.Errorf("control: who sees it gets 404 for %s", path)
		}
	}
	w.change(func(c *content) { c.blind, c.pulls[0].state, c.pulls[0].comments = bob, "open", nil })
	for _, name := range []string{"close", "comment", "merge"} {
		there, page := send(w.bob, page5+"/"+name)
		missing, other := send(w.bob, "/repositories/1/pulls/99/"+name)
		if there != 404 || missing != 404 || page != other {
			t.Errorf("%s: %d and %d\n%s\n%s", name, there, missing, plainText(page), plainText(other))
		}
	}
	w.change(func(c *content) { c.blind = 0 })

	// The other kind.
	w.change(func(c *content) { c.pulls[0].state = "closed" })
	for _, name := range []string{"close", "reopen", "comment", "give", "end", "merge"} {
		if status, _ := send(w.alice, "/repositories/1/tasks/5/"+name); status != 404 || w.state(5) != "closed" || len(w.said(5)) != 0 {
			t.Errorf("for a pull request at the address of an issue, %s = %d, it is %s and has %q", name, status, w.state(5), w.said(5))
		}
	}
	for _, name := range []string{"close", "comment", "merge"} {
		if status, _ := send(w.alice, "/repositories/1/pulls/7/"+name); status != 404 || w.state(7) != "open" || len(w.said(7)) != 0 {
			t.Errorf("for an issue at the address of a pull request, %s = %d, it is %s and has %q", name, status, w.state(7), w.said(7))
		}
	}
	for path, want := range map[string]string{page7 + "/comment": "303", page7 + "/close": "303"} {
		if status, _ := send(w.alice, path); fmt.Sprint(status) != want {
			t.Errorf("control: %s = %d", path, status)
		}
	}

	// If the forge doesn't say whether it is there, nothing happens, and the text stays.
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repos/owner/repo-1/issues/5" }
	})
	w.change(func(c *content) { c.pulls[0].state = "open" })
	if status, body := send(w.alice, page5+"/comment"); status != 422 || len(w.said(5)) != 0 || !strings.Contains(plainText(body), "The forge doesn't answer now, so nothing has happened. Try again in a moment.") || !strings.Contains(body, `<div class="text">Hello</div>`) {
		t.Errorf("without an answer = %d %s", status, body)
	}
}

// An organization can let people see issues without the pull requests. They hear nothing about what agents propose.
func TestProposalsAreForThoseWhoSeePullRequests(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	pages := map[string]string{page7: "Count them|#100|A person decides which one gets in.|proposed something on|asked to propose|proposed a", "/repositories/1/issues": "1 proposal", "/repositories/1": "1 proposal"}
	all := func(text string) (found []string) {
		for _, parts := range pages {
			for part := range strings.SplitSeq(parts, "|") {
				if strings.Contains(text, part) {
					found = append(found, part)
				}
			}
		}
		return found
	}
	for path, parts := range pages {
		for who, c := range map[string]*http.Client{"Alice": w.alice, "Bob": w.bob} {
			if text := plainText(w.want(t, c, path, 200)); !strings.Contains(text, strings.Split(parts, "|")[0]) {
				t.Errorf("control: %s has for %s: %s", path, who, text)
			}
		}
	}
	w.change(func(c *content) { c.blind = bob })
	for path := range pages {
		text := plainText(w.want(t, w.bob, path, 200))
		if found := all(text); len(found) != 0 || !strings.Contains(text, "Count the waves") || !strings.Contains(text, "fixer") {
			t.Errorf("%s says %q to who may not see pull requests: %s", path, found, text)
		}
		if text := plainText(w.want(t, w.alice, path, 200)); len(all(text)) == 0 {
			t.Errorf("control: %s has for Alice: %s", path, text)
		}
	}
	// Some forges say it in another way.
	w.forge.set(func() { w.forge.forbid = func(call string) bool { return strings.HasSuffix(call, "/repo-1/issues") } })
	if text := plainText(w.want(t, w.bob, page7, 200)); len(all(text)) != 0 || !strings.Contains(text, "Count the waves") {
		t.Errorf("if the forge refuses the list, the page says %q: %s", all(text), text)
	}
	w.forge.set(func() { w.forge.forbid = nil })

	// Nor do they hear of one that is over, or that nobody knows about.
	w.change(func(c *content) { c.pulls[len(c.pulls)-1].state = "closed" })
	w.give(t, "fixer")
	for _, tc := range []struct{ what, sql, alice string }{
		{"is over", "", "fixer proposed"},
		{"is on its way", "UPDATE task_agents SET branch = 'agents/fixer/x', offered = '" + name("x") + "', newest = 0, busy_until = now() + interval '1 hour'", "fixer is proposing something at the moment"},
		{"has no answer", "UPDATE task_agents SET busy_until = now() - interval '1 minute'", "There may be a pull request that isn't on this page."},
	} {
		if tc.sql != "" {
			w.exec(t, tc.sql)
		}
		if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, tc.alice) || strings.Contains(text, "A person decides which one gets in.") {
			t.Errorf("control: of one that %s, Alice hears: %s", tc.what, text)
		}
		text := plainText(w.want(t, w.bob, page7, 200))
		if strings.Contains(text, "propos") && !strings.Contains(text, "They can propose something until") || strings.Contains(text, "proposed") || strings.Contains(text, "proposing") || strings.Contains(text, "There may be") || !strings.Contains(text, "fixer hasn't read it yet") {
			t.Errorf("of one that %s, who may not see pull requests hears: %s", tc.what, text)
		}
	}
	w.exec(t, "UPDATE task_agents SET branch = NULL, offered = NULL, newest = NULL, busy_until = NULL")
	w = newWork(t)
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	w.change(func(c *content) { c.blind = bob })

	// If the forge doesn't say whether somebody may see them, they don't.
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			return strings.Contains(call, "/repo-1/pulls") || strings.HasSuffix(call, "/repo-1/issues")
		}
	})
	for path, says := range map[string]string{page7: "Giteon couldn't read what agents propose, because the forge didn't answer.", "/repositories/1": "Giteon couldn't read the pull requests"} {
		if text := plainText(w.want(t, w.bob, path, 200)); len(all(text)) != 0 || !strings.Contains(text, says) {
			t.Errorf("without an answer, %s says %q: %s", path, all(text), text)
		}
	}
	// What can't be read isn't what somebody may not see.
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/pulls/100") }
	})
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Giteon couldn't read it.") || !strings.Contains(text, "Pull request #100 by the agent fixer") {
		t.Errorf("without the pull request: %s", text)
	}
	// Nor is one for which the forge needs longer than Giteon waits.
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = time.Second
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/pulls/100") {
				time.Sleep(1500 * time.Millisecond)
			}
			return false
		}
	})
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "Giteon couldn't read it.") || !strings.Contains(text, "#100") {
		t.Errorf("without the pull request in time: %s", text)
	}
}

// Neither an answer nor how much Giteon does for it tells that there is something that somebody may not see.
func TestNothingTellsOfProposals(t *testing.T) {
	calls := map[bool]map[string]int{}
	for _, proposed := range []bool{false, true} {
		w := newWork(t)
		w.give(t, "fixer", "scout")
		work := w.commits("agents/fixer/count", "a1", "m2", "many") // everybody sees the branch
		if proposed {
			w.propose(t, "fixer", offer("agents/fixer/count", work, "Count them", ""), 201)
			if status, body := w.merge(t, w.alice, "fixer", "x"); status != 422 || !strings.HasPrefix(problemOf(body), "Something has changed since you loaded the page") {
				t.Errorf("control: for who sees it, merging is %d %s", status, problemOf(body))
			}
		}
		w.change(func(c *content) { c.blind = alice })
		for _, agent := range []string{"fixer", "scout"} {
			if status, body := w.merge(t, w.alice, agent, "x"); status != 422 || problemOf(body) != "There is no such task or proposal any more." {
				t.Errorf("proposed %v: merging what %s may have proposed is %d %s", proposed, agent, status, problemOf(body))
			}
		}
		calls[proposed] = map[string]int{}
		var one sync.Mutex
		path := ""
		w.forge.set(func() {
			w.forge.refuse = func(string) bool {
				one.Lock()
				defer one.Unlock()
				calls[proposed][path]++
				return false
			}
		})
		for _, path = range []string{"/repositories/1/issues", "/repositories/1"} {
			w.want(t, w.alice, path, 200)
		}
	}
	for path, n := range calls[false] {
		if n == 0 || calls[true][path] != n {
			t.Errorf("for %s, Giteon asks the forge %d times, and %d times if an agent has proposed something", path, n, calls[true][path])
		}
	}
}

// Many comments keep nobody from the issue.
func TestSlowComments(t *testing.T) {
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = 1500 * time.Millisecond
	w := newWork(t)
	w.change(func(c *content) { c.issues[0].comments = []map[string]any{says(1, "bob", "Good", 0, nil)} })
	slow := time.Duration(0)
	w.forge.set(func() {
		w.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/issues/7/comments") || call == "GET /api/v1/repos/owner/repo-1/issues" {
				time.Sleep(slow)
			}
			return false
		}
	})
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "bob wrote") {
		t.Errorf("control: quick comments: %s", text)
	}
	w.want(t, w.alice, "/repositories/1/issues", 200)
	w.forge.set(func() { slow = 1800 * time.Millisecond })
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "All of them.") || !strings.Contains(text, "Giteon couldn't read all of it.") || !strings.Contains(text, "Give it to agents") {
		t.Errorf("with slow comments: %s", text)
	}
	began := time.Now()
	if w.want(t, w.alice, "/repositories/1/issues", 503); time.Since(began) > 1700*time.Millisecond {
		t.Errorf("a slow list takes %v", time.Since(began))
	}
}
