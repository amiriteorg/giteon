package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/web"
)

const page5 = "/repositories/1/pulls/5"

var longAgo = time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)

// newPull is a repository with a pull request that no agent has made.
func newPull(t *testing.T) *taskWork {
	t.Helper()
	w := newWork(t)
	w.commits("topic", "t1", "m2", "many")
	w.change(func(c *content) {
		c.pulls = []pull{{number: 5, state: "open", title: "Count more", text: "## Why\n\nSee the [guide](docs/guide.md).", from: "topic", into: "main", source: 1, live: true, opened: longAgo, updated: longAgo}}
	})
	return w
}

func (w *taskWork) mergeIt(t *testing.T, c *http.Client, seen string) (int, string) {
	t.Helper()
	return w.post(t, c, page5+"/merge", url.Values{"seen": {seen}})
}

// seenThere returns what the form on the page of a pull request has, or nothing if there is none.
func (w *taskWork) seenThere(t *testing.T, path string) string {
	t.Helper()
	return hidden(w.want(t, w.alice, path, 200), path+"/merge", "seen")
}

// talk returns what people say on a page, as text.
func talk(body string) (list []string) {
	_, body, _ = strings.Cut(body, `id="said"`)
	body, _, _ = strings.Cut(body, "</section>")
	for _, one := range strings.Split(body, `<p class="says">`)[1:] {
		list = append(list, plainText(one))
	}
	return list
}

func TestPullRequest(t *testing.T) {
	w := newPull(t)
	body := w.want(t, w.alice, page5, 200)
	for _, part := range []string{
		"<title>Count more · owner/repo-1 · Giteon</title>", "#5 by carol, ", "24 December 2026, 18:00 UTC",
		`<h3 id="in-why">Why</h3>`, `href="/repositories/1/files/docs/guide.md?at=` + name("t1") + `"`,
		`<code>topic</code> is meant for <code>main</code>`, "It fits.", `href="/repositories/1/commits/` + name("t1") + `"`,
		`href="/repositories/1/files/waves.go?at=` + name("t1") + `"`, "1 file", "The forge adds a commit that says so.",
	} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %q: %s", part, body)
		}
	}
	if !strings.Contains(signs(body), "<ins>+many\n</ins>") || strings.Contains(body, "What people say") {
		t.Errorf("the lines are missing, or there is a talk: %s", body)
	}

	status, where := w.mergeIt(t, w.alice, w.seenThere(t, page5))
	if status != 303 || where != page5 || !w.pull(0).merged {
		t.Fatalf("merging = %d %s", status, problemOf(where))
	}
	text := plainText(w.want(t, w.alice, page5, 200))
	for _, part := range []string{"topic is in main .", "alice merged it, ", "1 commit", "1 file +1 −1"} {
		if !strings.Contains(text, part) {
			t.Errorf("after merging, the page lacks %q: %s", part, text)
		}
	}
	if strings.Contains(text, "Merge") && w.seenThere(t, page5) != "" {
		t.Error("there is still a form")
	}
	what := " by 7 !5 into main " + name("t1")[:6]
	w.says(t, 1, 2, "merging"+what, "merged"+what) // after the two agents were let in
}

// Only who may see a pull request gets its page, and only who may write can merge it.
func TestWhoSeesAPullRequest(t *testing.T) {
	w := newPull(t)
	w.forge.set(func() { w.forge.users[10] = "dave" })
	dave := w.signIn(t, 10)
	seen := w.seenThere(t, page5)

	body := w.want(t, w.bob, page5, 200)
	if !strings.Contains(body, "Count more") || strings.Contains(body, "Merge") {
		t.Errorf("who may only read gets: %s", body)
	}
	if status, answer := w.mergeIt(t, w.bob, seen); status != 422 || problemOf(answer) != "Only people who may write to this repository can do that." || w.pull(0).merged {
		t.Errorf("merging as who may only read = %d %s", status, problemOf(answer))
	}
	for path, c := range map[string]*http.Client{page5: dave, "/repositories/1/pulls/6": w.alice, "/repositories/1/pulls/7": w.alice, "/repositories/1/pulls/0": w.alice, "/repositories/1/pulls/x": w.alice} {
		if body := w.want(t, c, path, 404); !strings.Contains(body, "There is nothing here") || strings.Contains(body, "Count") {
			t.Errorf("%s: %s", path, body)
		}
	}
	if status, _ := w.mergeIt(t, dave, seen); status != 404 || w.pull(0).merged {
		t.Errorf("merging as somebody else = %d", status)
	}
	w.change(func(c *content) { c.blind = bob })
	w.want(t, w.bob, page5, 404)
	w.want(t, w.alice, page5, 200)
	w.change(func(c *content) { c.blind = 0 })

	// Bob sees only the issues of the fifth repository.
	w.forge.set(func() {
		w.forge.content[5] = &content{refs: map[string]string{"refs/heads/main": name("m1")}, commits: map[string]commit{name("m1"): {}}, pulls: []pull{{number: 9, state: "open", title: "Hidden work", into: "main"}}}
		w.forge.members[5] = append(w.forge.members[5], bob)
	})
	if text := plainText(w.want(t, w.bob, "/repositories/5/pulls/9", 200)); !strings.Contains(text, "You can't see the code") || strings.Contains(text, "Hidden work") {
		t.Errorf("who sees only the issues gets %s", text)
	}
	if text := plainText(w.want(t, w.alice, "/repositories/5/pulls/9", 200)); !strings.Contains(text, "Hidden work") {
		t.Errorf("control: who sees all gets %s", text)
	}

	// Whoever isn't signed in gets there afterwards.
	c := w.browser(t)
	if res, _ := w.request(t, c, "GET", page5); res.StatusCode != 303 || res.Header.Get("Location") != "/auth/login" {
		t.Fatalf("without a session = %d to %s", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := w.request(t, c, "GET", w.start(t, c, alice)); res.Header.Get("Location") != page5 {
		t.Errorf("signing in leads to %s", res.Header.Get("Location"))
	}
	if status, _ := w.mergeIt(t, w.browser(t), seen); status != 303 || w.pull(0).merged {
		t.Errorf("merging without a session = %d", status)
	}
	// The same form works for who may use it.
	if status, answer := w.mergeIt(t, w.alice, seen); status != 303 || !w.pull(0).merged {
		t.Errorf("control: merging = %d %s", status, problemOf(answer))
	}
}

// Somebody merges what they have seen, and nothing else.
func TestMergingAPullRequest(t *testing.T) {
	w := newPull(t)
	var reset content
	w.change(func(c *content) { reset = *c })
	const changed = "The proposal or the branch that it is for has changed since you loaded the page. Look at it again, then merge it."
	for name_, tc := range map[string]struct {
		change  func(c *content)
		problem string
	}{
		"nothing (control)": {func(*content) {}, ""},
		"a comment (control)": {func(c *content) {
			c.pulls[0].comments = []map[string]any{{"id": 1, "body": "Now", "created_at": longAgo, "updated_at": longAgo}}
		}, ""},
		"another push": {func(c *content) {
			c.commits[name("t2")] = commit{parents: []string{name("t1")}, at: time.Now()}
			c.refs["refs/heads/topic"], c.diffs[name("t2")] = name("t2"), fmt.Sprintf(change, "few")
		}, changed},
		"another title": {func(c *content) { c.pulls[0].title = "Count less" }, changed},
		"main goes on": {func(c *content) {
			c.commits[name("m3")] = commit{parents: []string{name("m2")}, at: time.Now()}
			c.refs["refs/heads/main"] = name("m3")
		}, changed},
		"changed a moment ago":   {func(c *content) { c.pulls[0].updated = time.Now() }, changed},
		"closed":                 {func(c *content) { c.pulls[0].state = "closed" }, "Somebody has already merged or closed this proposal."},
		"too few approvals":      {func(c *content) { c.needs = 1 }, "Too few people have approved exactly this commit. They can do that in the pull request."},
		"against a rule":         {func(c *content) { c.unmerged = "Does not have enough approvals" }, "Too few people have approved it. They can do that in the pull request."},
		"an approval before":     {func(c *content) { c.needs, c.pulls[0].reviews = 1, approves(name("m2"), false) }, "Too few people have approved exactly this commit. They can do that in the pull request."},
		"an approval (control)":  {func(c *content) { c.needs, c.pulls[0].reviews = 1, approves(name("t1"), false) }, ""},
		"an approval that ended": {func(c *content) { c.needs, c.pulls[0].reviews = 1, approves(name("t1"), true) }, "Too few people have approved exactly this commit. They can do that in the pull request."},
	} {
		t.Run(name_, func(t *testing.T) {
			w.change(func(c *content) {
				*c = reset
				c.pulls, c.diffs, c.refs, c.commits = slices.Clone(c.pulls), maps.Clone(c.diffs), maps.Clone(c.refs), maps.Clone(c.commits)
			})
			seen := w.seenThere(t, page5)
			if seen == "" {
				t.Fatal("control: there is no form")
			}
			w.change(tc.change)
			status, answer := w.mergeIt(t, w.alice, seen)
			if tc.problem == "" {
				if status != 303 || !w.pull(0).merged {
					t.Errorf("merging = %d %s", status, problemOf(answer))
				}
				return
			}
			if status != 422 || problemOf(answer) != tc.problem || w.pull(0).merged {
				t.Errorf("merging = %d %s", status, problemOf(answer))
			}
			if !strings.Contains(answer, "Count") {
				t.Errorf("the page with the problem doesn't show the pull request: %s", answer)
			}
		})
	}
	w.change(func(c *content) { *c = reset })
	for _, seen := range []string{"", "0000"} {
		if status, answer := w.mergeIt(t, w.alice, seen); status != 422 || problemOf(answer) != changed {
			t.Errorf("merging with %q = %d %s", seen, status, problemOf(answer))
		}
	}
}

func approves(commit string, dismissed bool) []map[string]any {
	return []map[string]any{{"id": 1, "user": map[string]any{"id": 2, "login": "bob"}, "state": "APPROVED", "commit_id": commit, "official": true, "dismissed": dismissed, "submitted_at": longAgo}}
}

// What an agent proposes can be merged on both pages, and only the commit that it has proposed.
func TestPullRequestOfAnAgent(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer")
	done := w.commits("agents/fixer/count", "a1", "m2", "many")
	w.propose(t, "fixer", offer("agents/fixer/count", done, "Count them", ""), 201)
	w.change(func(c *content) { c.pulls[0].updated = longAgo })
	const its = "/repositories/1/pulls/100"
	if body := w.want(t, w.alice, page7, 200); strings.Count(body, `href="`+its+`"`) != 2 {
		t.Errorf("the page of the issue doesn't lead there: %s", body)
	}
	body := w.want(t, w.alice, its, 200)
	if !strings.Contains(plainText(body), "The agent fixer proposes it for an issue.") || !strings.Contains(body, `href="`+page7+`"`) {
		t.Errorf("the page doesn't say whose it is: %s", body)
	}
	seen := w.seenThere(t, its)
	before := w.commits("agents/fixer/count", "a2", "a1", "more")
	if text := plainText(w.want(t, w.alice, its, 200)); !strings.Contains(text, "fixer has pushed something newer, and hasn't proposed it yet.") || w.seenThere(t, its) != "" {
		t.Errorf("with a newer push to %s: %s", before, text)
	}
	if status, _ := w.post(t, w.alice, its+"/merge", url.Values{"seen": {seen}}); status != 422 || w.pull(0).merged {
		t.Errorf("merging then = %d", status)
	}
	w.change(func(c *content) { c.refs["refs/heads/agents/fixer/count"] = done })
	had := len(w.recorded(t, 1, 0))
	if status, answer := w.post(t, w.alice, its+"/merge", url.Values{"seen": {w.seenThere(t, its)}}); status != 303 || !w.pull(0).merged {
		t.Fatalf("merging = %d %s", status, problemOf(answer))
	}
	what := " by 7 fixer #7 !100 agents/fixer/count into main " + done[:6]
	w.says(t, 1, int64(had), "merging"+what, "merged"+what)
}

func TestPullRequestsWithoutAForm(t *testing.T) {
	w := newPull(t)
	var reset content
	w.change(func(c *content) { reset = *c })
	onward := func(c *content) {
		c.commits[name("m3")] = commit{parents: []string{name("m2")}, at: time.Now()}
		c.refs["refs/heads/main"] = name("m3")
	}
	for name_, tc := range map[string]struct {
		change func(c *content)
		has    string
		form   bool
	}{
		"main goes on (control)": {onward, "It fits, though main has changed since.", true},
		"from a copy (control)":  {func(c *content) { c.pulls[0].source = 3 }, "topic in a copy of this repository is meant for main", true},
		"a gone branch": {func(c *content) {
			c.pulls[0].from, c.pulls[0].live, c.pulls[0].head, c.pulls[0].base, c.pulls[0].mergeBase = "refs/pull/5/head", false, name("t1"), name("m2"), name("m2")
			c.refs["refs/pull/5/head"] = name("t1")
			c.pulls[0].files, c.pulls[0].added, c.pulls[0].removed = 1, 1, 1
		}, "A branch that is gone is meant for main", true},
		"draft":                      {func(c *content) { c.pulls[0].draft = true }, "It is still a draft.", false},
		"conflicts":                  {func(c *content) { c.pulls[0].conflicts = true }, "It doesn't fit onto main, or the forge is still checking that.", false},
		"lines (control)":            {func(c *content) { c.diffs[name("t1")] += longer(5900) }, "It fits.", true},
		"too many lines":             {func(c *content) { c.diffs[name("t1")] += longer(6100) }, "It is too long to show all of it here.", false},
		"too long":                   {func(c *content) { c.diffs[name("t1")] += strings.Repeat("+"+strings.Repeat("a", 1000)+"\n", 600) }, "It is too long to show all of it here.", false},
		"characters without a shape": {func(c *content) { c.diffs[name("t1")] = fmt.Sprintf(change, strings.Repeat("\x01", 100<<10)) }, "It has too many characters that nobody would see, so its lines aren't here.", false},
		"one line that is too long":  {func(c *content) { c.diffs[name("t1")] = fmt.Sprintf(change, strings.Repeat("a", 600<<10)) }, "Only the beginning is here.", false},
		"a picture": {func(c *content) {
			c.diffs[name("t1")] += "diff --git a/map.png b/map.png\nindex bdc955b..8835708 100644\nBinary files a/map.png and b/map.png differ\n"
		}, "Git doesn't show all that changes in its files.", false},
		"rebasing, and main goes on": {func(c *content) { onward(c); c.style = "rebase" }, "Its author can put the work onto the last commit on main as one commit.", false},
		"rebasing (control)":         {func(c *content) { c.style = "rebase" }, "The forge puts its commits after the last one on main.", true},
		"squashing (control)":        {func(c *content) { c.style = "squash" }, "The forge makes one commit of all that is in it.", true},
		"only forward (control)":     {func(c *content) { c.style = "fast-forward-only" }, "The commits stay as they are.", true},
		"a late forge":               {func(c *content) { c.pulls[0].lateHead = name("m2") }, "The forge is still reading what somebody has pushed.", false},
		"closed":                     {func(c *content) { c.pulls[0].state, c.pulls[0].closed = "closed", longAgo }, "Somebody closed it without merging, 24 December 2026, 18:00 UTC", false},
	} {
		t.Run(name_, func(t *testing.T) {
			w.change(func(c *content) {
				*c = reset
				c.pulls, c.diffs, c.refs, c.commits = slices.Clone(c.pulls), maps.Clone(c.diffs), maps.Clone(c.refs), maps.Clone(c.commits)
			})
			seen := w.seenThere(t, page5)
			w.change(tc.change)
			body := w.want(t, w.alice, page5, 200)
			if text := plainText(body); !strings.Contains(strings.ReplaceAll(text, " .", "."), tc.has) {
				t.Errorf("the page lacks %q: %s", tc.has, text[:min(len(text), 4000)])
			}
			if lines := strings.Contains(signs(body), "+many"); lines == slices.Contains([]string{"a late forge", "characters without a shape", "one line that is too long"}, name_) {
				t.Errorf("lines: %v", lines)
			}
			if form := w.seenThere(t, page5) != ""; form != tc.form || form != strings.Contains(body, "Merge it below") {
				t.Errorf("form = %v", form)
			}
			if tc.form {
				seen = w.seenThere(t, page5)
			}
			if !tc.form { // what the page would have without one
				if status, answer := w.mergeIt(t, w.alice, ""); status != 422 || w.pull(0).merged {
					t.Errorf("merging without having seen anything = %d %s", status, problemOf(answer))
				}
			}
			if status, answer := w.mergeIt(t, w.alice, seen); tc.form != (status == 303) || tc.form != w.pull(0).merged {
				t.Errorf("merging = %d %s", status, problemOf(answer))
			}
		})
	}
	w.change(func(c *content) { *c = reset })
	w.forge.set(func() { w.forge.archived = 1 })
	if body := w.want(t, w.alice, page5, 200); strings.Contains(body, "Merge") || !strings.Contains(body, "It fits.") {
		t.Errorf("in an archived repository: %s", body)
	}
}

// longer is a file with so many new lines.
func longer(lines int) string {
	return fmt.Sprintf("diff --git a/more.txt b/more.txt\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/more.txt\n@@ -0,0 +1,%d @@\n", lines) + strings.Repeat("+more\n", lines)
}

// After a pull request is decided, the page shows what it was. The branches can be anywhere then.
func TestDecidedPullRequest(t *testing.T) {
	w := newPull(t)
	if status, _ := w.mergeIt(t, w.alice, w.seenThere(t, page5)); status != 303 {
		t.Fatal(status)
	}
	w.commits("topic", "t2", "t1", "later")
	w.commits("main", "m9", "m2", "elsewhere")
	w.change(func(c *content) {
		c.pulls[0].live, c.pulls[0].head, c.refs["refs/pull/5/head"] = false, name("t2"), name("t1")
	})
	body := w.want(t, w.alice, page5, 200)
	if text := plainText(body); !strings.Contains(text, "1 commit") || !strings.Contains(body, "/commits/"+name("t1")) || strings.Contains(body, name("t2")) {
		t.Errorf("what was merged isn't there: %s", text)
	}
	w.forge.set(func() { w.forge.refuse = func(asked string) bool { return strings.HasSuffix(asked, "/pulls/5.diff") } })
	if text := plainText(w.want(t, w.alice, page5, 200)); !strings.Contains(text, "Merged Giteon couldn't read what it changes.") {
		t.Errorf("without its lines: %s", text)
	}
	w.forge.set(func() { w.forge.refuse = func(asked string) bool { return strings.HasSuffix(asked, "/pulls/5") } })
	if text := plainText(w.want(t, w.alice, page5, 200)); !strings.Contains(text, "Merged Giteon couldn't read what it changes.") {
		t.Errorf("without more than its text: %s", text)
	}
	w.forge.set(func() { w.forge.refuse = nil })
	w.change(func(c *content) { c.diffs[name("t2")] = c.diffs[name("t1")] })
	if body := w.want(t, w.alice, page5, 200); !strings.Contains(signs(body), "+many") || !strings.Contains(body, "waves.go?at="+name("t1")) {
		t.Errorf("its lines are missing: %s", plainText(body))
	}
}

func says(id int, by, text string, after time.Duration, more map[string]any) map[string]any {
	all := map[string]any{"id": id, "user": map[string]any{"id": id, "login": by}, "body": text, "html_url": fmt.Sprintf("https://forge.example/said/%d", id),
		"created_at": longAgo.Add(after), "updated_at": longAgo.Add(after), "submitted_at": longAgo.Add(after)}
	maps.Copy(all, more)
	return all
}

func TestWhatPeopleSay(t *testing.T) {
	w := newPull(t)
	w.change(func(c *content) {
		c.pulls[0].comments = []map[string]any{
			says(1, "bob", "# Why\n\n**Good** [below](#why) <script>alert(1)</script>", time.Hour, nil),
			says(4, "carol", "Done\u200b", 4*time.Hour, map[string]any{"updated_at": longAgo.Add(5 * time.Hour)}),
		}
		c.pulls[0].reviews = []map[string]any{
			says(2, "dave", "Please not", 2*time.Hour, map[string]any{"state": "REQUEST_CHANGES", "commit_id": name("m2"), "comments_count": 2}),
			says(3, "erin", "", 3*time.Hour, map[string]any{"state": "APPROVED", "commit_id": name("t1")}),
			says(5, "frank", "", 6*time.Hour, map[string]any{"state": "APPROVED", "commit_id": name("t1"), "dismissed": true}),
			says(6, "grace", "not sent yet", 7*time.Hour, map[string]any{"state": "PENDING"}),
			says(7, "heidi", "", 8*time.Hour, map[string]any{"state": "REQUEST_REVIEW"}),
			says(8, "ivan", "", 9*time.Hour, map[string]any{"state": "COMMENT"}),
			says(9, "judy", "", 10*time.Hour, map[string]any{"state": "COMMENT", "comments_count": 1, "commit_id": name("t1")}),
		}
	})
	body := w.want(t, w.bob, page5, 200)
	want := []string{
		"bob wrote, 24 December 2026, 19:00 UTC One thing in it isn't on this page, such as a hidden note. An agent may read that too. See what is written Why Good below alert(1)",
		"dave asks for changes, 24 December 2026, 20:00 UTC . That was about an earlier commit Please not 2 comments on single lines , in the forge",
		"erin approves it, 24 December 2026, 21:00 UTC",
		"carol wrote, 24 December 2026, 22:00 UTC , and changed it later There are characters in it that nobody would see, but that programs and agents read. Here they look like ‹U+200B›. Done‹U+200B›",
		"frank approves it, which doesn't count any more, 25 December 2026, 00:00 UTC",
		"judy wrote, 25 December 2026, 04:00 UTC 1 comment on single lines , in the forge",
	}
	if got := talk(body); !slices.Equal(got, want) {
		t.Errorf("people say\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each text has its own anchors, so that a link in it leads to its own heading.
	for _, part := range []string{`<h3 id="in-why">`, `<h2 id="s1-in-why">`, `<a href="#s1-in-why">below</a>`, `href="https://forge.example/said/2"`, `href="/repositories/1/pulls/5?as=text"`} {
		if !strings.Contains(body, part) {
			t.Errorf("the page lacks %q", part)
		}
	}
	plain := w.want(t, w.bob, page5+"?as=text", 200)
	for _, part := range []string{"**Good** [below](#why) &lt;script&gt;alert(1)&lt;/script&gt;", "See the [guide](docs/guide.md).", "Done‹U+200B›", "Show its texts as pages again"} {
		if !strings.Contains(signs(plain), part) && !strings.Contains(plain, part) {
			t.Errorf("as it is written, the page lacks %q: %s", part, plain)
		}
	}
}

// Anybody can write as much as they want. That must not take the page from others.
func TestPeopleSayTooMuch(t *testing.T) {
	w := newPull(t)
	set := func(comments []map[string]any, text string) {
		w.change(func(c *content) { c.pulls[0].comments, c.pulls[0].text = comments, text })
	}
	var many []map[string]any
	for i := range 103 {
		many = append(many, says(i+1, "bob", fmt.Sprintf("Number %d.", i+1), time.Duration(i)*time.Minute, nil))
	}
	set(many, "")
	body := w.want(t, w.alice, page5, 200)
	if got := talk(body); len(got) != 100 || !strings.HasSuffix(got[0], "Number 4.") || !strings.HasSuffix(got[99], "Number 103.") || !strings.Contains(body, "3 earlier comments are only in the forge.") {
		t.Errorf("of 103 comments: %d, %v", len(got), got)
	}
	if !strings.Contains(body, "Nobody has written anything about it.") {
		t.Error("the page doesn't say that there is no text")
	}

	// Of a long text, there is the beginning. Others are complete.
	set([]map[string]any{says(1, "bob", strings.Repeat("wave ", 20_000)+"end", 0, nil), says(2, "bob", "Short.", time.Minute, nil)}, strings.Repeat("sea ", 20_000)+"end")
	body = w.want(t, w.alice, page5, 200)
	if got := talk(body); len(got) != 2 || !strings.HasSuffix(got[0], "This is only the beginning. See all of it in the forge") || !strings.HasSuffix(got[1], "Short.") || strings.Count(body, "This is only the beginning.") != 2 ||
		strings.Contains(body, "7F") || strings.Contains(body, "end<") || !strings.Contains(body, `<a href="https://forge.example/said/1">See all of it in the forge</a>`) {
		t.Errorf("with a long text: %s", plainText(body)[:2000])
	}

	// A page can become much longer than what somebody has written. The last texts are pages, and the first ones are as they are written.
	comments := []map[string]any{says(1, "bob", "**first**", 0, nil)}
	for i := range 18 {
		comments = append(comments, says(i+2, "bob", fmt.Sprintf("Long %d:\n\n", i+1)+strings.Repeat("- [a](b)\n", 3000), time.Duration(i+1)*time.Second, nil))
	}
	set(append(comments, says(20, "bob", "**last**", time.Minute, nil)), "")
	body = w.want(t, w.alice, page5, 200)
	if !strings.Contains(body, "<strong>last</strong>") || !strings.Contains(body, "<p>Long 18:</p>") || !strings.Contains(body, "Long 1:\n\n- [a](b)") || len(body) < 3<<20 || len(body) > 5<<20 {
		t.Errorf("with texts that become long: %d bytes", len(body))
	}

	// If it is too much for Giteon, the rest of the page is there.
	var all []map[string]any
	for i := range 80 {
		all = append(all, says(i+1, "bob", strings.Repeat("x", 40<<10), 0, nil))
	}
	set(all, "My **text**")
	body = w.want(t, w.alice, page5, 200)
	if len(talk(body)) != 0 || !strings.Contains(body, "Giteon couldn't read all of it.") || !strings.Contains(body, "<strong>text</strong>") || w.seenThere(t, page5) == "" {
		t.Errorf("with too many long comments: %s", plainText(body)[:2000])
	}
}

// One thing that the forge doesn't tell is only missing.
func TestPullRequestWithoutSomeAnswers(t *testing.T) {
	w := newPull(t)
	w.change(func(c *content) {
		c.pulls[0].comments = []map[string]any{says(1, "bob", "A comment", 0, nil)}
		c.pulls[0].reviews = []map[string]any{says(2, "bob", "A review", time.Minute, map[string]any{"state": "COMMENT"})}
	})
	const api = "GET /api/v1/repos/owner/repo-1/"
	for call, tc := range map[string]struct {
		lacks, has string
		form       bool
	}{
		"nothing":           {"couldn't read", "A review", true},
		"issues/5/comments": {"A comment", "Giteon couldn't read all of it.", true},
		"pulls/5/reviews":   {"A review", "Giteon couldn't read all of it.", true},
		"pulls/5":           {"many", "Giteon couldn't read what it changes.", false},
		"pulls/5.diff":      {"many", "Giteon couldn't read what it changes.", false},
		"commits":           {"many", "Giteon couldn't read what it changes.", false},
	} {
		w.forge.set(func() { w.forge.refuse = func(asked string) bool { return asked == api+call } })
		text := plainText(w.want(t, w.alice, page5, 200))
		if strings.Contains(text, tc.lacks) || !strings.Contains(text, tc.has) || !strings.Contains(text, "See the guide .") || (w.seenThere(t, page5) != "") != tc.form {
			t.Errorf("without %s: %s", call, text)
		}
	}
	w.forge.set(func() { w.forge.refuse = func(asked string) bool { return asked == api+"issues/5" } })
	w.want(t, w.alice, page5, 503)
	w.forge.set(func() { // the forge doesn't know Bob any more
		w.forge.refuse = func(asked string) bool {
			if asked == api+"issues/5/comments" {
				w.forge.set(func() { clear(w.forge.access) })
			}
			return false
		}
	})
	if res, body := w.request(t, w.bob, "GET", page5); strings.Contains(body, "Count more") || strings.Contains(body, "couldn't read") {
		t.Errorf("a sign-in that ended = %d %s", res.StatusCode, plainText(body))
	}
	w.forge.set(func() { w.forge.refuse = nil })
	w.alice = w.signIn(t, alice)

	// What takes long is missing too, and the page comes in time.
	longest := web.LongestLook
	web.LongestLook = 400 * time.Millisecond
	t.Cleanup(func() { web.LongestLook = longest })
	w.forge.set(func() {
		w.forge.refuse = func(asked string) bool {
			if asked == api+"pulls/5" {
				time.Sleep(600 * time.Millisecond)
			}
			return false
		}
	})
	if text := plainText(w.want(t, w.alice, page5, 200)); !strings.Contains(text, "Giteon couldn't read what it changes.") || !strings.Contains(text, "Count more") {
		t.Errorf("with a slow answer: %s", text)
	}
}

// The other pages lead there.
func TestWaysToAPullRequest(t *testing.T) {
	w := newPull(t)
	for _, path := range []string{"/", "/repositories/1"} {
		body := w.want(t, w.alice, path, 200)
		if n := len(regexp.MustCompile(`<a [^>]*href="`+page5+`"`).FindAllString(body, -1)); n != 2 {
			t.Errorf("%s has %d links to it: %s", path, n, body)
		}
	}
}

// Each page says which agent has proposed this, and not another one for the same issue or in another repository.
func TestPullRequestsOfSeveralAgents(t *testing.T) {
	w := newWork(t)
	w.give(t, "fixer", "scout")
	// Its lines are too many for the page where it stands beside others, but not for its own.
	done := w.commits("agents/fixer/count", "a1", "m2", "many")
	w.change(func(c *content) { c.diffs[done] += longer(4000) })
	w.propose(t, "fixer", offer("agents/fixer/count", done, "Count them", ""), 201)
	w.propose(t, "scout", offer("agents/scout/count", w.commits("agents/scout/count", "a2", "m2", "few"), "Count few", ""), 201)
	w.change(func(c *content) {
		for i := range c.pulls {
			c.pulls[i].updated = longAgo
		}
	})
	for number, agent := range map[string]string{"100": "fixer", "101": "scout"} {
		if text := plainText(w.want(t, w.alice, "/repositories/1/pulls/"+number, 200)); !strings.Contains(text, "The agent "+agent+" proposes it for an issue.") {
			t.Errorf("the page of #%s doesn't say that it is from %s: %s", number, agent, text[:min(len(text), 2000)])
		}
	}
	if w.seenThere(t, "/repositories/1/pulls/100") == "" || w.seenThere(t, "/repositories/1/pulls/101") == "" {
		t.Error("one of them has no form")
	}
	if text := plainText(w.want(t, w.alice, page7, 200)); !strings.Contains(text, "It is too long to show all of it beside others.") || !strings.Contains(text, "Only the beginning of A is here.") {
		t.Errorf("beside others: %s", text[:min(len(text), 4000)])
	}

	w.forge.set(func() { w.forge.content[5] = w.forge.content[1] })
	if text := plainText(w.want(t, w.alice, "/repositories/5/pulls/100", 200)); !strings.Contains(text, "Count them") || strings.Contains(text, "proposes it for an issue") {
		t.Errorf("one with the same number in another repository: %s", text[:min(len(text), 2000)])
	}
}

// What is long is there in part, and the page says which part.
func TestLongPullRequest(t *testing.T) {
	w := newPull(t)
	var whole string
	w.change(func(c *content) { whole = c.diffs[name("t1")] })
	w.change(func(c *content) { c.diffs[name("t1")] += longer(6100) })
	if text := plainText(w.want(t, w.alice, page5, 200)); !strings.Contains(text, "waves.go +1 −1") || strings.Contains(text, "waves.go the beginning") {
		t.Errorf("a file before a long one: %s", text)
	}
	w.change(func(c *content) { c.diffs[name("t1")] = longer(6100) })
	if text := plainText(w.want(t, w.alice, page5, 200)); !strings.Contains(text, "more.txt the beginning") {
		t.Errorf("only a long file: %.3000s", text)
	}

	last := "t1"
	w.change(func(c *content) { c.diffs[name("t1")] = whole })
	for i := range 59 {
		next := fmt.Sprint("x", i)
		w.commits("topic", next, last, "many")
		last = next
	}
	text := plainText(w.want(t, w.alice, page5, 200))
	if !strings.Contains(text, "60 commits") || !strings.Contains(text, "Only the last 50 are here. See all of them in the forge") || !strings.Contains(text, "It fits.") || strings.Contains(text, "main has changed") {
		t.Errorf("with 60 commits: %s", text)
	}

	w.change(func(c *content) { c.pulls[0].title = "Count\u200b more" })
	if text := plainText(w.want(t, w.alice, page5, 200)); !strings.Contains(text, "There are characters in its title") || !strings.Contains(text, "Count‹U+200B› more") || strings.Contains(text, "\u200b") {
		t.Errorf("with a character in its title that nobody sees: %s", text)
	}

	reviews := func(n int) (list []map[string]any) {
		for i := range n {
			list = append(list, says(i+1, "bob", fmt.Sprintf("Number %d.", i+1), time.Duration(i)*time.Minute, map[string]any{"state": "COMMENT"}))
		}
		return list
	}
	for n, all := range map[int]bool{51: true, 200: true, 201: false} {
		w.change(func(c *content) { c.pulls[0].reviews = reviews(n) })
		body := w.want(t, w.alice, page5, 200)
		if got := talk(body); !strings.Contains(got[len(got)-1], fmt.Sprintf("Number %d.", min(n, 200))) || strings.Contains(body, "Giteon couldn't read all of it.") == all {
			t.Errorf("with %d reviews, the last one is %q", n, got[len(got)-1])
		}
	}
}
