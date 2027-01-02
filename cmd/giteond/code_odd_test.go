package main

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Everybody who can push, or make a link, decides what these pages get. Here are the odd things that they can send.

// Each link on a page has the whole path and the version, and there is one for each folder above. So a page grows with the square of its address.
func TestLongAddresses(t *testing.T) {
	s, a := newCode(t)
	folders, name := strings.Repeat("a/", 14000), strings.Repeat("ü", 4500)
	for address, want := range map[string]string{
		"files/" + folders + "b":                          "too long",
		"files/" + url.PathEscape(name):                   "too long",
		"files?at=" + url.QueryEscape(name):               "too long",
		"commits?path=" + url.QueryEscape(folders):        "too long",
		"commits?at=" + name:                              "too long",
		"files/" + strings.Repeat("a/", 50) + "b":         "too long",
		"files/" + strings.Repeat("a/", 49) + "b":         "main doesn't have it",
		"files/" + strings.Repeat("b", 1001):              "too long",
		"files/" + strings.Repeat("b", 1000):              "main doesn't have it",
		"files?at=refs/tags/" + strings.Repeat("b", 1002): "too long",
	} {
		body := s.want(t, a, "/repositories/1/"+address, 404)
		if text := plainText(body); !strings.Contains(text, want) {
			t.Errorf("%.60s… says %.300q, want %q", address, text, want)
		}
		if len(body) > 200<<10 {
			t.Errorf("%.60s… has a page of %d KB", address, len(body)>>10)
		}
	}
	s.want(t, a, "/repositories/1/files/src/deep/er/b.go", 200)
}

// Giteon remembers who changed a file last, by its path and the commit. Both are parts of the address, and that can have much more in it.
func TestMemoryHasOnlyNames(t *testing.T) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m2"}, []string{"m1 - Begin", "m2 m1 Go on"})
	s.history(1, refs, commits...)
	all := map[string]string{}
	for i := range 300 {
		all[fmt.Sprint("f", i)] = "x"
	}
	s.files(1, oid("m1"), all)
	s.files(1, oid("m2"), all)
	s.forge.set(func() {
		c := s.forge.content[1]
		one := c.commits[oid("m2")]
		one.odd = true // so Giteon only knows its name from the address
		c.commits[oid("m2")] = one
	})
	a := s.signIn(t, alice)
	used := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	rest := "?at=" + oid("m2") + "&x=" + strings.Repeat("x", 30<<10)
	s.want(t, a, "/repositories/1/files/f0"+rest, 200)
	before := used()
	for name := range all {
		s.want(t, a, "/repositories/1/files/"+name+rest, 200)
	}
	if more := used() - before; more > 4<<20 { // all of it is 9 MB
		t.Errorf("after 300 short names in long addresses, Giteon needs %d KB more", more>>10)
	}
}

// Somebody can write something into a commit that the forge can't tell. The files are still there, and so are all other commits.
func TestUnreadableCommits(t *testing.T) {
	s := newServer(t)
	var list []string
	last := "-"
	for i := range 120 {
		name := fmt.Sprintf("c%d", i)
		list = append(list, name+" "+last+" Number "+fmt.Sprint(i))
		last = name
	}
	refs, commits := withIDs(map[string]string{"main": "c119", "main-2": "c5", "old": "c60"}, list)
	s.history(1, refs, commits...)
	for i := range 120 {
		s.files(1, oid(fmt.Sprintf("c%d", i)), map[string]string{"a": fmt.Sprint(i), "b": "b"})
	}
	odd := func(name string, yes bool) {
		s.forge.set(func() {
			c := s.forge.content[1]
			one := c.commits[oid(name)]
			one.odd = yes
			c.commits[oid(name)] = one
			c.refs["refs/tags/v1"] = oid("c119")
			c.diffs = map[string]string{oid("c119"): "diff --git a/a b/a\nindex 1111111..2222222 100644\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-118\n+119\n"}
		})
	}
	a := s.signIn(t, alice)
	odd("c119", true)
	for _, at := range []string{"", "main", "refs/heads/main", "refs/tags/v1", oid("c119")} {
		body := s.want(t, a, "/repositories/1/files/a?at="+url.QueryEscape(at), 200)
		if written(body) != "119\n" || links(body)["Permalink"] != "/repositories/1/files/a?at="+oid("c119") {
			t.Errorf("at %q, a file has %q, and its permalink is %q", at, written(body), links(body)["Permalink"])
		}
		if body := s.want(t, a, "/repositories/1/files?at="+url.QueryEscape(at), 200); len(listed(body)) != 2 || strings.Contains(body, "0001") {
			t.Errorf("at %q, there are %q: %s", at, listed(body), plainText(body))
		}
		if text := plainText(s.want(t, a, "/repositories/1/commits?at="+url.QueryEscape(at), 200)); !strings.Contains(text, "Giteon can't read all of these commits. See them in the forge") || !strings.Contains(text, "120 commits") {
			t.Errorf("at %q, the commits: %s", at, text)
		}
	}
	// The forge can also fail without saying how many there are. It has said that for the version already.
	odd("c119", false)
	var asked atomic.Int32
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/commits") && asked.Add(1) == 2 }
	})
	body := s.want(t, a, "/repositories/1/commits", 200)
	if text := plainText(body); !strings.Contains(text, "Giteon can't read all of these commits.") || !strings.Contains(text, "120 commits") || !strings.Contains(links(body)["Older"], "page=2") || asked.Load() != 2 {
		t.Errorf("without a total, after %d questions: %s", asked.Load(), text)
	}
	s.forge.set(func() { s.forge.refuse = nil })
	odd("c119", true)
	older := links(s.want(t, a, "/repositories/1/commits", 200))["Older"]
	if got := listed(s.want(t, a, older, 200)); len(got) != 50 || !strings.HasPrefix(got[0], "Number 69 ") {
		t.Errorf("after a page with a commit that can't be read: %q", got)
	}
	s.want(t, a, "/repositories/1/commits/"+oid("c119")[:10], 503) // nobody knows its whole name
	for _, at := range []string{"mai", "main/2", "refs/tags/v", oid("c")} {
		s.want(t, a, "/repositories/1/files?at="+url.QueryEscape(at), 404)
	}
	body = s.want(t, a, "/repositories/1/commits/"+oid("c119"), 200)
	if text := plainText(body); !strings.Contains(text, "Giteon can't read what this commit says") || !strings.Contains(text, "1 file +1 −1 a") || !strings.Contains(html.UnescapeString(body), "+119") || strings.Contains(text, "0001") || !strings.Contains(text, "Commit "+oid("c119")[:10]) {
		t.Errorf("the page of such a commit: %s", text)
	}
	s.forge.set(func() { s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, ".diff") } })
	s.want(t, a, "/repositories/1/commits/"+oid("c119"), 503) // nothing of it can be read
	s.forge.set(func() { s.forge.refuse = nil })

	odd("c119", false)

	// There are other ways in which an answer can be of no use.
	how := func(name, how string) {
		s.forge.set(func() {
			c := s.forge.content[1]
			one := c.commits[oid(name)]
			one.how = how
			c.commits[oid(name)] = one
		})
	}
	for _, way := range []string{"long", "nameless"} {
		how("c119", way)
		if got := written(s.want(t, a, "/repositories/1/files/a", 200)); got != "119\n" {
			t.Errorf("if the answer is %s, a file has %q", way, got)
		}
		page := s.want(t, a, "/repositories/1/commits", 200)
		if text := plainText(page); !strings.Contains(text, "Giteon can't read all of these commits") || links(page)["Older"] == "" {
			t.Errorf("if the answer is %s, the commits: %.1000s", way, text)
		}
		s.want(t, a, "/repositories/1/files?at="+oid("c119")[:10], 503)
	}
	how("c119", "")
	how("c0", "gone")
	if text := plainText(s.want(t, a, "/repositories/1/files?at="+oid("c0"), 404)); !strings.Contains(text, "finds no branch, tag or commit of this name") {
		t.Errorf("a commit that isn't in its own history: %s", text)
	}
	how("c0", "")

	// In the middle, people can go on to the next page.
	odd("c60", true)
	first := s.want(t, a, "/repositories/1/commits", 200)
	if n := len(listed(first)); n != 50 {
		t.Errorf("control: the first page has %d commits", n)
	}
	second := s.want(t, a, links(first)["Older"], 200)
	if text := plainText(second); !strings.Contains(text, "Giteon can't read all of these commits") || len(listed(second)) != 0 || !strings.Contains(text, "120 commits") {
		t.Errorf("the second page: %s", text)
	}
	if got := listed(s.want(t, a, links(second)["Older"], 200)); len(got) != 20 || !strings.HasPrefix(got[0], "Number 19 ") {
		t.Errorf("the third page: %q", got)
	}
	if got := listed(s.want(t, a, links(second)["Newer"], 200)); len(got) != 50 || !strings.HasPrefix(got[0], "Number 119 ") {
		t.Errorf("back on the first page: %q", got)
	}
	if text := plainText(s.want(t, a, "/repositories/1/commits?path=a", 200)); strings.Contains(text, "can't read") {
		t.Errorf("the first page of a file: %s", text)
	}
}

// Git's own program makes no such folders. But everybody can push them, and the forge takes them.
func TestNamesThatAreNotClear(t *testing.T) {
	t.Parallel()
	s, a := newCode(t)
	file := func(name, text string) treeEntry { return treeEntry{name, "100644", oid("file " + text), len(text)} }
	s.forge.set(func() {
		c := s.forge.content[1]
		for _, text := range []string{"good", "bad"} {
			c.blobs[oid("file "+text)] = text
		}
		c.trees[oid("m3")] = []treeEntry{file("README.md", "good"), file("README.md", "bad"), file("both", "good"), file("both", "bad"), file("one", "good"), file("src/a.go", "bad"), file("..", "bad"), file(".", "bad"), file("", "bad"), {"src", "040000", oid("inside"), 0}}
		c.trees[oid("inside")] = []treeEntry{file("a.go", "good")}
	})
	page := s.want(t, a, "/repositories/1/files", 200)
	_, list, _ := strings.Cut(page, `<ul class="rows files">`)
	list, _, _ = strings.Cut(list, "</ul>")
	if got := links(list); len(got) != 2 || got["one"] == "" || got["src/"] == "" {
		t.Errorf("these names lead somewhere: %q", got)
	}
	if n := strings.Count(plainText(list), "not clear what Git makes of this name"); n != 8 || len(listed(list)) != 10 {
		t.Errorf("%d names aren't clear: %q", n, listed(list))
	}
	if strings.Contains(page, `class="readme"`) {
		t.Errorf("the page shows one of two files with the same name: %s", plainText(page))
	}
	if text := plainText(s.want(t, a, "/repositories/1/files/both", 404)); !strings.Contains(text, "is there twice") || strings.Contains(text, "good") || strings.Contains(text, "bad") {
		t.Errorf("a name that is there twice: %s", text)
	}
	for _, name := range []string{"src/a.go", "one"} {
		if got := written(s.want(t, a, "/repositories/1/files/"+name, 200)); got != "good\n" {
			t.Errorf("%s has %q", name, got)
		}
	}

	// Giteon doesn't look through a folder of any length.
	many := []treeEntry{file("a", "good")}
	for i := range 70000 {
		many = append(many, file(fmt.Sprintf("b%05d", i), "good"))
	}
	far := append(slices.Clone(many[:2000]), file("a", "bad"))
	s.forge.set(func() {
		s.forge.content[1].trees[oid("x1")] = many[:70000]
		s.forge.content[1].trees[oid("m2")] = many
		s.forge.content[1].trees[oid("m1")] = far
	})
	if got := written(s.want(t, a, "/repositories/1/files/a?at="+oid("x1"), 200)); got != "good\n" {
		t.Errorf("one of 70,000 files has %q", got)
	}
	if text := plainText(s.want(t, a, "/repositories/1/files/a?at="+oid("m2"), 404)); !strings.Contains(text, "There is too much in it") {
		t.Errorf("one of 70,001 files: %s", text)
	}
	if text := plainText(s.want(t, a, "/repositories/1/files/a?at="+oid("m1"), 404)); !strings.Contains(text, "is there twice") {
		t.Errorf("a name that is there twice, far from each other: %s", text)
	}

	// Somebody can also put such folders into each other. This is how many questions one page may take to the forge.
	asked := 0
	s.forge.set(func() {
		c := s.forge.content[1]
		for depth := range 50 {
			list := slices.Clone(many[:2000])
			if depth < 49 {
				list = append(list, treeEntry{"d", "040000", oid(fmt.Sprint("depth ", depth+1)), 0})
			}
			c.trees[oid(fmt.Sprint("depth ", depth))] = list
			small := []treeEntry{file("a", "good"), {"d", "040000", oid(fmt.Sprint("small ", depth+1)), 0}}
			c.trees[oid(fmt.Sprint("small ", depth))] = small
		}
		c.commits[oid("deep")] = commit{message: "Deep", author: "carol", at: time.Now()}
		c.trees[oid("deep")] = []treeEntry{{"large", "040000", oid("depth 1"), 0}, {"small", "040000", oid("small 1"), 0}}
		s.forge.refuse = func(call string) bool {
			if strings.Contains(call, "/git/trees/") {
				s.forge.set(func() { asked++ })
			}
			return false
		}
	})
	deep := func(name string) string {
		return "/repositories/1/files/" + name + "/" + strings.Repeat("d/", 48) + "a?at=" + oid("deep")
	}
	if got := written(s.want(t, a, deep("small"), 200)); got != "good\n" {
		t.Errorf("a file in 49 folders has %q", got)
	}
	s.forge.set(func() { asked = 0 })
	if text := plainText(s.want(t, a, deep("large"), 404)); !strings.Contains(text, "There is too much in it") {
		t.Errorf("a file in 49 large folders: %s", text)
	}
	if n := s.forge.get(func() int { return asked }); n < 60 || n > 70 {
		t.Errorf("for one page, Giteon asked %d times about folders", n)
	}
}

func TestVersionsToChoose(t *testing.T) {
	s, a := newCode(t)
	digits := strings.Repeat("b", 64) // as long as a name in the other kind of repository, so here it can only be a branch
	s.forge.set(func() {
		c := s.forge.content[1]
		c.refs["refs/heads/"+digits], c.refs["refs/heads/"+oid("x1")[:10]] = oid("m1"), oid("m1")
		for i := range 48 {
			c.refs[fmt.Sprintf("refs/tags/t%d", i)] = oid("m1")
		}
	})
	page := s.want(t, a, "/repositories/1/files?at="+digits, 200)
	if text := plainText(page); !strings.Contains(page, `<option value="`+digits+`" selected>`) || strings.Contains(text, "All ") || len(listed(page)) != 2 {
		t.Errorf("a branch of 64 digits: %s", text)
	}
	// A short name is a branch first. Otherwise, it can be the beginning of a commit's.
	for at, want := range map[string]string{oid("x1")[:10]: "# One\n", oid("m2")[:10]: "# One\n\nAnd more\n", oid("m1")[:7]: "# One\n"} {
		body := s.want(t, a, "/repositories/1/files/NOTES?at="+at, 200)
		if got := written(body); got != want {
			t.Errorf("at %s, NOTES has %q", at, got)
		}
		if here := "at=" + oid("m2"); at == oid("m2")[:10] && !strings.Contains(links(body)["Files"], here) {
			t.Errorf("from %s, it goes on to %q", at, links(body)["Files"])
		}
	}
	s.want(t, a, "/repositories/1/files?at="+oid("m2")[:6], 404)

	for _, at := range []string{"main", "refs/heads/main"} { // where links lead anyway
		if to := links(s.want(t, a, "/repositories/1/files?at="+url.QueryEscape(at), 200)); to["zoo.txt"] != "/repositories/1/files/zoo.txt" {
			t.Errorf("at %s, zoo.txt is at %q", at, to["zoo.txt"])
		}
	}

	// A branch can also be called like something else in full.
	s.forge.set(func() {
		c := s.forge.content[1]
		c.refs["refs/heads/refs/tags/v1"], c.refs["refs/heads/"+oid("m1")] = oid("m3"), oid("m3")
	})
	page = s.want(t, a, "/repositories/1/files", 200)
	for _, name := range []string{"refs/tags/v1", oid("m1")} {
		if !strings.Contains(page, `<option value="refs/heads/`+name+`">`+name+`<`) {
			t.Errorf("the branch %s isn't there: %s", name, page)
		}
		for _, main := range []string{"main", name} {
			s.forge.set(func() { s.forge.main = map[int64]string{1: main} })
			for at, want := range map[string]string{name: "# One\n", "refs/heads/" + name: "# One\n\nAnd more\n", "": "# One\n\nAnd more\n"} {
				body := s.want(t, a, "/repositories/1/files/NOTES?at="+url.QueryEscape(at), 200)
				if got := written(body); got != want {
					t.Errorf("if %s is the default, NOTES at %q is %q", main, at, got)
				}
			}
		}
	}
	s.forge.set(func() {
		s.forge.main = nil
		c := s.forge.content[1]
		delete(c.refs, "refs/heads/refs/tags/v1")
		delete(c.refs, "refs/heads/"+oid("m1"))
	})

	choice := func() (string, map[string]string) {
		body := s.want(t, a, "/repositories/1/files", 200)
		_, text, _ := strings.Cut(plainText(body), "Show ")
		text, _, _ = strings.Cut(text, "Third")
		return strings.TrimSpace(text), links(body)
	}
	for letters, want := range map[int]string{1011: "", 1012: "All 7 branches"} { // nobody can open a longer one here
		name := strings.Repeat("l", letters)
		s.forge.set(func() { s.forge.content[1].refs["refs/heads/"+name] = oid("m1") })
		if got, _ := choice(); got != want || strings.Contains(s.want(t, a, "/repositories/1/files", 200), `<option value="`+name+`"`) != (want == "") {
			t.Errorf("with a branch of %d letters, the page says %q", letters, got)
		}
		s.forge.set(func() { delete(s.forge.content[1].refs, "refs/heads/"+name) })
	}
	more := func(kind string, n int) {
		s.forge.set(func() {
			for i := range n {
				s.forge.content[1].refs[fmt.Sprintf("refs/%s/more-%d", kind, i)] = oid("m1")
			}
		})
	}
	more("tags", 1)
	if got, _ := choice(); got != "" {
		t.Errorf("with 50 tags, the page says %q", got)
	}
	more("tags", 2)
	if got, to := choice(); got != "All 51 tags" || !strings.HasSuffix(to[got], "/owner/repo/tags") {
		t.Errorf("with 51 tags, the page says %q", got)
	}
	more("heads", 60)
	if got, to := choice(); got != "All 66 branches , all 51 tags" || !strings.HasSuffix(to["All 66 branches"], "/owner/repo/branches") || !strings.HasSuffix(to["all 51 tags"], "/owner/repo/tags") {
		t.Errorf("with 66 branches, the page says %q", got)
	}
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, "/branches") }
	})
	if got, _ := choice(); got != "All 51 tags Giteon couldn't read all branches and tags." {
		t.Errorf("without the branches, the page says %q", got)
	}
}

// Nobody reads a page that says something else than what programs and agents get.
func TestUnseenCharactersInNames(t *testing.T) {
	const zero, shown = "\u200b", "‹U+200B›"
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"ma" + zero + "in": "m2"}, []string{"m1 - Begin" + zero, "m2 m1 Go" + zero + "on\n\nWith" + zero + "more"})
	s.history(1, refs, commits...)
	s.files(1, oid("m1"), map[string]string{"a": "a"})
	s.files(1, oid("m2"), map[string]string{"fol" + zero + "der/fi" + zero + "le": "a" + zero + "b\n", "120000:li" + zero + "nk": "fol" + zero + "der"})
	s.forge.set(func() {
		s.forge.main = map[int64]string{1: "ma" + zero + "in"}
		c := s.forge.content[1]
		c.refs["refs/tags/v"+zero+"1"] = oid("m2")
		for id, one := range c.commits {
			one.author = "ca" + zero + "rol"
			c.commits[id] = one
		}
		c.diffs = map[string]string{oid("m2"): "diff --git \"a/o\\342\\200\\213ld\" \"b/n\\342\\200\\213ew\"\nsimilarity index 50%\nrename from \"o\\342\\200\\213ld\"\nrename to \"n\\342\\200\\213ew\"\nindex 1111111..2222222 100644\n--- \"a/o\\342\\200\\213ld\"\n+++ \"b/n\\342\\200\\213ew\"\n@@ -1 +1 @@ fu" + zero + "nc\n-a\n+b" + zero + "\n" +
			"diff --git \"a/third\\342\\200\\213file\" \"b/third\\342\\200\\213file\"\nindex 1111111..2222222 100644\n--- \"a/third\\342\\200\\213file\"\n+++ \"b/third\\342\\200\\213file\"\n@@ -1 +1 @@\n-a\n+b\n"}
	})
	a := s.signIn(t, alice)
	path := url.PathEscape("fol" + zero + "der")
	where := func(name string) string { return strings.ReplaceAll(name, "|", shown) }
	for address, want := range map[string][]string{
		"files":                            {"ma|in", "v|1", "fol|der/", "li|nk", "Go|on", "ca|rol"},
		"files/" + path:                    {"fol|der", "fi|le"},
		"files/" + path + "/fi%E2%80%8Ble": {"fol|der / fi|le", "a|b", "Go|on", "ca|rol"},
		"files/li%E2%80%8Bnk":              {"It leads to fol|der"},
		"files/nothing":                    {"ma|in doesn't have it"},
		"files/noth%E2%80%8Bing":           {"noth|ing"},
		"files/nothing?at=refs%2Ftags%2Fv%E2%80%8B1": {"v|1 doesn't have it"},
		"files?at=nothing":                           {"See the files on ma|in"},
		"files?at=refs%2Ftags%2Fv%E2%80%8B1":         {"v|1"},
		"commits":                                    {"Go|on … , and its message says more ca|rol", "Begin| ca|rol"},
		"commits?path=" + path:                       {"Only those that change fol|der"},
		"commits/" + oid("m2"):                       {"Go|on", "With|more", "ca|rol", "o|ld", "calls it n|ew", "third|file", "in fu|nc", "+b|"},
	} {
		status := 200
		if strings.Contains(address, "noth") {
			status = 404
		}
		body := s.want(t, a, "/repositories/1/"+address, status)
		text := plainText(body)
		for _, part := range want {
			if !strings.Contains(text, where(part)) {
				t.Errorf("%s doesn't say %q: %s", address, where(part), text)
			}
		}
		if at := strings.Index(text, zero); at >= 0 {
			t.Errorf("%s has a character that nobody sees after %q", address, text[max(0, at-40):at])
		}
		for _, label := range regexp.MustCompile(`(?:aria-label|title|alt)="([^"]*)"`).FindAllStringSubmatch(body, -1) {
			if strings.Contains(html.UnescapeString(label[1]), zero) {
				t.Errorf("%s has a character that nobody sees in %q", address, label[1])
			}
		}
	}
}

func TestLongMessage(t *testing.T) {
	s, a := newCode(t)
	say := func(text string) string {
		s.forge.set(func() {
			c := s.forge.content[1]
			one := c.commits[oid("m2")]
			one.message = text
			c.commits[oid("m2")] = one
		})
		return plainText(s.want(t, a, "/repositories/1/commits/"+oid("m2"), 200))
	}
	const only = "This is only the beginning of the message. See all of it in the forge"
	long := strings.Repeat("word ", 64<<10/5-3)
	if text := say("Title\n\n" + long + "the end"); !strings.Contains(text, long+"the end") || strings.Contains(text, only) {
		t.Errorf("a message of 64 KB ends with %q", text[max(0, len(text)-300):])
	}
	if text := say("Title\n\n" + long + long + "the end"); !strings.Contains(text, long) || strings.Contains(text, long+long) || !strings.Contains(text, only) || strings.Contains(text, "the end") {
		t.Errorf("a message of 128 KB ends with %q", text[max(0, len(text)-300):])
	}
	// The forge would need much for an even longer one, and so would Giteon. What the commit changes is still there.
	if text := say("Title\n\n" + strings.Repeat("x", 3<<20)); !strings.Contains(text, "Giteon can't read what this commit says") || !strings.Contains(text, "It doesn't change any file.") {
		t.Errorf("a message of 3 MB: %.600s", text)
	}
	if text := plainText(s.want(t, a, "/repositories/1/files/NOTES?at="+oid("m2"), 200)); !strings.Contains(text, "And more") {
		t.Errorf("the files of this commit: %.600s", text)
	}
}

// Somebody can take a commit away in the middle.
func TestCommitThatGoesAway(t *testing.T) {
	s, a := newCode(t)
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, ".diff") {
				s.forge.set(func() { delete(s.forge.content[1].commits, oid("m2")) })
			}
			return false
		}
	})
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m2"), 404)); !strings.Contains(text, "Giteon doesn't find this commit") || strings.Contains(text, "Say more") || strings.Contains(text, "carol") {
		t.Errorf("a commit that goes away: %s", text)
	}
	s.want(t, a, "/repositories/1/commits/"+oid("m1"), 200)
}

// Who pushes decides how long names are, and many of them are on one page. Each of these letters takes 12 bytes where Giteon says that it is there.
func TestLongNamesOnOnePage(t *testing.T) {
	t.Parallel()
	const zero, most = "\u200b", 1400 << 10
	s, a := newCode(t)
	folder := strings.Repeat(zero, 333)
	s.forge.set(func() {
		c := s.forge.content[1]
		one := c.commits[oid("m2")]
		one.author = strings.Repeat(zero, 600<<10)
		c.commits[oid("m2")] = one
		last := oid("m3")
		for i := range 50 {
			id := oid(fmt.Sprint("many ", i))
			c.commits[id] = commit{parents: []string{last}, message: strings.Repeat(zero, 3<<10), author: strings.Repeat(zero, 5<<10), at: time.Now(), began: time.Now()}
			last = id
		}
		c.refs["refs/heads/main"] = last
		var hidden, quotes []treeEntry
		for i := range 1000 {
			hidden = append(hidden, treeEntry{fmt.Sprintf("%04d", i) + strings.Repeat(zero, 560), "100644", oid("file x"), 1})
			quotes = append(quotes, treeEntry{fmt.Sprintf("%04d", i) + strings.Repeat(`"`, 900), "100644", oid("file x"), 1})
		}
		quotes = append(quotes[:999], treeEntry{"zoo", "100644", oid("file x"), 1})
		c.trees[oid("m1")] = []treeEntry{{folder, "040000", oid("hidden"), 0}, {"quotes", "040000", oid("quotes"), 0}}
		for i := range 40 {
			c.refs[fmt.Sprintf("refs/tags/%02d", i)+strings.Repeat("&", 900)] = oid("m1")
			c.refs[fmt.Sprintf("refs/tags/a%02d", i)+strings.Repeat("&", 1000)] = oid("m1")
		}
		c.trees[oid("hidden")], c.trees[oid("quotes")] = hidden, quotes
		c.refs["refs/heads/"+folder] = oid("m1")
	})
	path := url.PathEscape(folder)
	for address, rows := range map[string]int{
		"commits/" + oid("m2"):               0,
		"commits":                            50,
		"files/" + path + "?at=" + path:      50,
		"files/quotes?at=" + path:            50,
		"files/" + path + "?at=" + oid("m1"): 50,
	} {
		body := s.want(t, a, "/repositories/1/"+address, 200)
		if len(body) > most {
			t.Errorf("%.40s… has %d KB", address, len(body)>>10)
		}
		if n := len(listed(body)); n < rows {
			t.Errorf("%.40s… has only %d rows", address, n)
		} else if said := fmt.Sprintf("There are 1000 in this folder, and the first %d are here.", n); address != "commits" && rows > 0 && !strings.Contains(plainText(body), said) {
			t.Errorf("%.40s… has %d rows and doesn't say that", address, n)
		}
		if strings.Contains(body, ">zoo<") {
			t.Errorf("%.40s… has the last row, and not those before it", address)
		}
		if n := strings.Count(body, `<option value="refs/tags/`); !strings.HasPrefix(address, "commits/") && (n < 5 || n > 10 || !strings.Contains(plainText(body), "ll 81 tags")) {
			t.Errorf("%.40s… has %d tags to choose", address, n)
		}
	}
	if body := s.want(t, a, "/repositories/1", 200); len(body) > most {
		t.Errorf("the page about the repository has %d KB", len(body)>>10)
	}
}

// stalled is somebody who reads the beginning of an answer, and the rest only much later.
type stalled struct {
	*httptest.ResponseRecorder
	began chan struct{}
	goOn  chan struct{}
}

func (s stalled) Write(text []byte) (int, error) {
	s.began <- struct{}{}
	<-s.goOn
	return s.ResponseRecorder.Write(text)
}

// stall opens a page, reads the beginning, and the rest only after goOn.
func (s *server) stall(t *testing.T, c *http.Client, address string, goOn chan struct{}, all *sync.WaitGroup) (status int) {
	t.Helper()
	site, _ := url.Parse(s.URL)
	r := httptest.NewRequestWithContext(t.Context(), "GET", address, nil)
	for _, one := range c.Jar.Cookies(site) {
		r.AddCookie(one)
	}
	w := stalled{httptest.NewRecorder(), make(chan struct{}, 1), goOn}
	all.Go(func() { s.giteond.ServeHTTP(w, r) })
	<-w.began
	return w.Code
}

// A page is in the memory until somebody has all of it. Who reads nothing gets only so much, and others don't wait for them.
func TestSlowReaders(t *testing.T) {
	s, a := newCode(t)
	s.forge.set(func() {
		s.forge.members[1] = []int64{alice, bob}
		c := s.forge.content[1]
		text := strings.Repeat(strings.Repeat("&", 12)+"\n", 9000)
		c.blobs[oid("long")] = text
		c.trees[oid("m1")] = []treeEntry{{"long", "100644", oid("long"), len(text)}, {"short", "100644", oid("file z"), 1}}
	})
	b := s.signIn(t, bob)
	for name, most := range map[string]int{"short": 100, "long": 16} { // of 7 KB and of 1 MB
		address := "/repositories/1/files/" + name + "?at=old"
		size := len(s.want(t, a, address, 200))
		if (size > 1<<20) != (name == "long") {
			t.Errorf("the %s page has %d KB", name, size>>10)
		}
		five := func() time.Duration {
			t.Helper()
			began := time.Now()
			for range 5 {
				s.want(t, b, address, 200)
			}
			return time.Since(began)
		}
		alone := five()
		goOn := make(chan struct{})
		var all sync.WaitGroup
		got := 0
		for range most {
			if status := s.stall(t, a, address, goOn, &all); status == 200 {
				got++
			} else if status != 429 {
				t.Errorf("a %s page that nobody reads = %d", name, status)
			}
		}
		if want := min(most, 16<<20/size); got != want || (want == most) != (name == "short") {
			t.Errorf("somebody gets %d %s pages and reads none, and not %d", got, name, want)
		}
		if name == "long" {
			if text := plainText(s.want(t, a, address, 429)); !strings.Contains(text, "Others that you have opened are still on their way to you.") {
				t.Errorf("one more: %s", text)
			}
		}
		if took := five(); took > 2*alone+time.Second {
			t.Errorf("meanwhile, others need %v for five pages, and %v before", took, alone)
		}
		close(goOn)
		all.Wait()
		s.want(t, a, address, 200)
	}
}

// How a form has ended stands on no other page. So it is there even if Giteon can't show the page that belongs to it.
func TestAnswersWithoutRoom(t *testing.T) {
	w := newWork(t)
	w.files(1, name("m2"), map[string]string{"long": strings.Repeat(strings.Repeat("&", 51)+"\n", 10000), "short": "x"})
	w.give(t, "fixer")
	w.propose(t, "fixer", offer("agents/fixer/count", w.commits("agents/fixer/count", "a1", "m2", "many"), "Count them", ""), 201)
	seen := w.seen(t, "fixer")
	w.change(func(c *content) { c.lost = true }) // the answer of the forge
	const lost, full = "The forge didn't say whether it has merged this. Look at the pull request before you try again.", "Others that you have opened are still on their way to you."
	goOn := make(chan struct{})
	var all sync.WaitGroup
	defer all.Wait()
	defer close(goOn)
	for _, file := range []string{"long", "short"} {
		for w.stall(t, w.alice, "/repositories/1/files/"+file, goOn, &all) == 200 {
		}
	}
	if text := plainText(w.want(t, w.alice, page7, 429)); strings.Contains(text, lost) || !strings.Contains(text, full) {
		t.Errorf("control: without a form: %s", text)
	}
	if status, body := w.merge(t, w.alice, "fixer", seen); status != 429 || !strings.Contains(plainText(body), lost+" "+full) || !w.pull(0).merged {
		t.Errorf("after merging, Alice gets %d %s", status, plainText(body))
	}
	if status, body := w.post(t, w.alice, fmt.Sprintf("/repositories/1/pulls/%d/merge", w.pull(0).number), url.Values{"seen": {seen}}); status != 429 || !strings.Contains(plainText(body), "Somebody has already merged or closed this proposal. "+full) {
		t.Errorf("on the page of the pull request, Alice gets %d %s", status, plainText(body))
	}
}

// What people call something has the spaces of their language. What can lead others astray still stands there as its number.
func TestTitlesKeepTheirSpaces(t *testing.T) {
	const french, persian = "Corriger\u00a0: le port", "می\u200cخواهم"
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m2", "asked": "p1", "plain": "p2"}, []string{"m1 - Begin", "m2 m1 " + french, "p1 m1 Other", "p2 m1 " + persian})
	s.history(1, refs, commits...)
	s.files(1, oid("m2"), map[string]string{"a": "a"})
	s.forge.set(func() {
		c := s.forge.content[1]
		c.pulls = []pull{{number: 1, state: "open", updated: time.Now(), title: french + " 1\u202e", from: "asked", head: oid("p1"), base: oid("m1")}}
		c.issues = []issue{{number: 7, title: french + " 7", state: "open"}}
	})
	a := s.signIn(t, alice)
	for page, parts := range map[string][]string{
		"":         {french + " 1‹U+202E›", french + " 7", persian, french + "</a>"},
		"/commits": {french + "</a>"},
		"/files":   {french + "</a>"},
	} {
		body := html.UnescapeString(s.want(t, a, "/repositories/1"+page, 200))
		for _, part := range parts {
			if !strings.Contains(body, part) {
				t.Errorf("%q lacks %q: %s", page, part, plainText(body))
			}
		}
		if strings.Contains(body, "‹U+00A0›") || strings.Contains(body, "‹U+200C›") {
			t.Errorf("%q has the number of a space: %s", page, plainText(body))
		}
	}
}

// The forge replaces what isn't UTF-8 when it tells a name, so Giteon can't ask for that.
func TestNamesThatAreNotUTF8(t *testing.T) {
	s, a := newCode(t)
	const told = "gr\ufffdn"
	s.forge.set(func() {
		c := s.forge.content[1]
		c.trees[oid("m3")] = append(c.trees[oid("m3")], treeEntry{"gr\xfcn", "100644", oid("file z"), 1})
		c.refs["refs/heads/gr\xfcn"], c.refs["refs/tags/gr\xfcn"], c.refs["refs/tags/file"] = oid("m1"), oid("m1"), oid("file z")
	})
	body := s.want(t, a, "/repositories/1/files", 200)
	if to := links(body); strings.Contains(body, `<option value="`+told) || to["All 5 branches"] == "" || to["all 3 tags"] == "" {
		t.Errorf("the versions to choose: %s", body)
	}
	page := links(body)[told]
	body = s.want(t, a, page, 200)
	if written(body) != "z\n" {
		t.Errorf("the file %s: %s", page, body)
	}
	if text := plainText(s.want(t, a, "/repositories/1/commits?path="+url.QueryEscape(told), 404)); !strings.Contains(text, "Its name isn't UTF-8") {
		t.Errorf("its commits: %s", text)
	}
	if text := plainText(s.want(t, a, "/repositories/1/commits?path=nothing", 404)); strings.Contains(text, "UTF-8") {
		t.Errorf("control: the commits of another name: %s", text)
	}
	if text := plainText(s.want(t, a, "/repositories/1/commits?at=nothing&path="+url.QueryEscape(told), 404)); strings.Contains(text, "UTF-8") || !strings.Contains(text, "Giteon finds no branch, tag or commit of this name") {
		t.Errorf("its commits in a version that isn't there: %s", text)
	}
	if text := plainText(s.want(t, a, "/repositories/1/files?at=refs/tags/file", 404)); !strings.Contains(text, "Giteon finds no branch, tag or commit of this name that has files.") {
		t.Errorf("a tag for a file: %s", text)
	}
}

// Git's own program makes no such paths either.
func TestPathsThatLeadElsewhere(t *testing.T) {
	s, a := newCode(t)
	n := 0
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/commits") || strings.Contains(call, "/git/") {
				s.forge.set(func() { n++ })
			}
			return false
		}
		change := func(name string) string {
			return fmt.Sprintf("diff --git \"a/%s\" \"b/%s\"\nindex 1111111..2222222 100644\n--- \"a/%s\"\n+++ \"b/%s\"\n@@ -1 +1 @@\n-a\n+b\n", name, name, name, name)
		}
		s.forge.content[1].diffs = map[string]string{oid("m2"): change("x/../../../agents") + change(`gr\374n`) + change("plain")}
	})
	for path, says := range map[string]string{
		"src/../src": "Nothing in a repository should have such a name.", "..": "Nothing in a repository should have such a name.", "src/./a.go": "Nothing in a repository should have such a name.",
		"src//a.go": "Nothing in a repository should have such a name.", "a\x00": "Nothing in a repository should have such a name.", "gr\xfcn": "Its name isn't UTF-8, so Giteon can't ask for it.",
	} {
		for _, address := range []string{"commits?path=" + url.QueryEscape(path), "files/" + strings.ReplaceAll(url.PathEscape(path), ".", "%2E")} {
			if text := plainText(s.want(t, a, "/repositories/1/"+address, 404)); !strings.Contains(text, says) || !strings.Contains(text, "See all files") {
				t.Errorf("%s says %s", address, text)
			}
		}
	}
	if n := s.forge.get(func() int { return n }); n != 0 {
		t.Errorf("Giteon asked the forge %d times about such paths", n)
	}
	body := s.want(t, a, "/repositories/1/commits/"+oid("m2"), 200)
	if files, open := strings.Count(body, "<details"), strings.Count(body, ">Open the file<"); files != 3 || open != 1 || links(body)["Open the file"] != "/repositories/1/files/plain?at="+oid("m2") {
		t.Errorf("of %d files, %d lead somewhere: %q", files, open, links(body))
	}
}

func TestCommitsWithoutAMessage(t *testing.T) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m1"}, []string{"m1 - Begin"})
	s.history(1, refs, commits...)
	s.files(1, oid("m1"), map[string]string{"a": "a"})
	s.forge.set(func() {
		c := s.forge.content[1]
		one := c.commits[oid("m1")]
		one.message = "\n"
		c.commits[oid("m1")] = one
	})
	a := s.signIn(t, alice)
	for _, page := range []string{"", "/files", "/files/a", "/commits", "/commits/" + oid("m1")} {
		if body := s.want(t, a, "/repositories/1"+page, 200); !strings.Contains(plainText(body), "A commit without a message") || page != "/commits/"+oid("m1") && links(body)["A commit without a message"] != "/repositories/1/commits/"+oid("m1") {
			t.Errorf("%q: %s", page, plainText(body))
		}
	}
}

// Trying again wouldn't help, so the page has to say what does.
func TestSignInEndsInTheMiddle(t *testing.T) {
	for name, one := range map[string]struct{ address, at string }{
		"where the branch is":              {"commits", "/commits"},
		"the history":                      {"commits", "2/commits"},
		"where a branch is, in other ways": {"files", "/git/refs/heads/main"},
		"what a commit says":               {"commits/" + oid("m2"), "/git/commits/" + oid("m2")},
		"what is in a folder":              {"files", "/git/trees/" + oid("m3")},
	} {
		t.Run(name, func(t *testing.T) {
			s, a := newCode(t)
			n := 0
			at, second := strings.CutPrefix(one.at, "2")
			s.forge.set(func() {
				if strings.Contains(at, "refs") {
					c := s.forge.content[1]
					odd := c.commits[oid("m3")]
					odd.odd = true
					c.commits[oid("m3")] = odd
				}
				s.forge.refuse = func(call string) bool {
					if strings.HasSuffix(call, at) {
						s.forge.set(func() {
							if n++; !second || n == 2 {
								clear(s.forge.access)
							}
						})
					}
					return false
				}
			})
			if text := plainText(s.want(t, a, "/repositories/1/"+one.address, 401)); !strings.Contains(text, "Your sign-in has ended") {
				t.Errorf("it says %s", text)
			}
		})
	}
}

// The page about a repository names the same things, and people decide there what they look at.
func TestUnseenInOpenWork(t *testing.T) {
	const zero, shown = "\u200b", "‹U+200B›"
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"ma" + zero + "in": "m2", "fea" + zero + "ture": "f1", "asked": "p1", "new": "n1"}, []string{"m1 - Begin", "m2 m1 Go" + zero + "on", "f1 m1 Bra" + zero + "nch", "p1 m1 Other", "n1 m2 New"})
	s.history(1, refs, commits...)
	s.forge.set(func() {
		c := s.forge.content[1]
		for id, one := range c.commits {
			one.author = "ca" + zero + "rol"
			c.commits[id] = one
		}
		c.pulls = []pull{{number: 1, state: "open", updated: time.Now(), title: "Pu" + zero + "ll", from: "asked", head: oid("p1"), base: oid("m1")},
			{number: 2, state: "open", updated: time.Now(), title: "Left", from: "left", head: oid("p1"), into: "go" + zero + "ne"}}
		s.forge.main = map[int64]string{1: "ma" + zero + "in"}
		c.issues = []issue{{number: 7, title: "Iss" + zero + "ue", state: "open"}}
	})
	body := s.want(t, s.signIn(t, alice), "/repositories/1", 200)
	text := plainText(body)
	for _, part := range []string{"fea|ture , last commit by “ca|rol”", "Bra|nch fea|ture", "Pu|ll asked", "Iss|ue #7", "Go|on ca|rol", "Last on ma|in", "1 commit behind ma|in", "Up to date with ma|in", "Compare fea|ture and open", "go|ne is gone"} {
		if want := strings.ReplaceAll(part, "|", shown); !strings.Contains(text, want) {
			t.Errorf("the page doesn't say %q: %s", want, text)
		}
	}
	if at := strings.Index(text, zero); at >= 0 {
		t.Errorf("there is a character that nobody sees after %q", text[max(0, at-40):at])
	}
}
