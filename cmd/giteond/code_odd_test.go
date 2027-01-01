package main

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"testing"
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

// Giteon remembers who changed a file last, by its path. The path is a part of the address, and that can have much more in it.
func TestMemoryHasOnlyNames(t *testing.T) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m1"}, []string{"m1 - Begin"})
	s.history(1, refs, commits...)
	all := map[string]string{}
	for i := range 300 {
		all[fmt.Sprint("f", i)] = "x"
	}
	s.files(1, oid("m1"), all)
	a := s.signIn(t, alice)
	used := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	rest := strings.Repeat("x", 30<<10)
	s.want(t, a, "/repositories/1/files/f0?x="+rest, 200)
	before := used()
	for name := range all {
		s.want(t, a, "/repositories/1/files/"+name+"?x="+rest, 200)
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
		if text := plainText(s.want(t, a, "/repositories/1/commits?at="+url.QueryEscape(at), 200)); !strings.Contains(text, "Giteon can't read all of these commits. See them in the forge") || strings.Contains(text, " 0 commits") {
			t.Errorf("at %q, the commits: %s", at, text)
		}
	}
	for _, at := range []string{"mai", "main/2", "refs/tags/v", oid("c")} {
		s.want(t, a, "/repositories/1/files?at="+url.QueryEscape(at), 404)
	}
	body := s.want(t, a, "/repositories/1/commits/"+oid("c119"), 200)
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
		if text := plainText(s.want(t, a, "/repositories/1/commits", 200)); !strings.Contains(text, "Giteon can't read all of these commits") {
			t.Errorf("if the answer is %s, the commits: %.1000s", way, text)
		}
	}
	how("c119", "")
	how("c0", "gone")
	if text := plainText(s.want(t, a, "/repositories/1/files?at="+oid("c0"), 404)); !strings.Contains(text, "no such branch, tag or commit") {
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
	s, a := newCode(t)
	file := func(name, text string) treeEntry { return treeEntry{name, "100644", oid("file " + text), len(text)} }
	s.forge.set(func() {
		c := s.forge.content[1]
		for _, text := range []string{"good", "bad"} {
			c.blobs[oid("file "+text)] = text
		}
		c.trees[oid("m3")] = []treeEntry{file("both", "good"), file("both", "bad"), file("one", "good"), file("src/a.go", "bad"), file("..", "bad"), file(".", "bad"), file("", "bad"), {"src", "040000", oid("inside"), 0}}
		c.trees[oid("inside")] = []treeEntry{file("a.go", "good")}
	})
	page := s.want(t, a, "/repositories/1/files", 200)
	_, list, _ := strings.Cut(page, `<ul class="rows files">`)
	list, _, _ = strings.Cut(list, "</ul>")
	if got := links(list); len(got) != 2 || got["one"] == "" || got["src/"] == "" {
		t.Errorf("these names lead somewhere: %q", got)
	}
	if n := strings.Count(plainText(list), "not clear what Git makes of this name"); n != 6 || len(listed(list)) != 8 {
		t.Errorf("%d names aren't clear: %q", n, listed(list))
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
	for i := range 20000 {
		many = append(many, file(fmt.Sprintf("b%05d", i), "good"))
	}
	s.forge.set(func() {
		s.forge.content[1].trees[oid("x1")] = many[:20000]
		s.forge.content[1].trees[oid("m2")] = many
	})
	if got := written(s.want(t, a, "/repositories/1/files/a?at="+oid("x1"), 200)); got != "good\n" {
		t.Errorf("one of 20,000 files has %q", got)
	}
	if text := plainText(s.want(t, a, "/repositories/1/files/a?at="+oid("m2"), 404)); !strings.Contains(text, "There is too much in it") {
		t.Errorf("one of 20,001 files: %s", text)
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
		body := s.want(t, a, "/repositories/1/files/README.md?at="+at, 200)
		if got := written(body); got != want {
			t.Errorf("at %s, README.md has %q", at, got)
		}
		if here := "at=" + oid("m2"); at == oid("m2")[:10] && !strings.Contains(links(body)["Files"], here) {
			t.Errorf("from %s, it goes on to %q", at, links(body)["Files"])
		}
	}
	s.want(t, a, "/repositories/1/files?at="+oid("m2")[:6], 404)

	choice := func() (string, map[string]string) {
		body := s.want(t, a, "/repositories/1/files", 200)
		_, text, _ := strings.Cut(plainText(body), "Show ")
		text, _, _ = strings.Cut(text, "Third")
		return strings.TrimSpace(text), links(body)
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
		"commits":                                    {"Go|on ca|rol", "Begin|"},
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
	if text := plainText(s.want(t, a, "/repositories/1/files/README.md?at="+oid("m2"), 200)); !strings.Contains(text, "And more") {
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
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m2"), 404)); !strings.Contains(text, "There is no such commit") || strings.Contains(text, "Say more") || strings.Contains(text, "carol") {
		t.Errorf("a commit that goes away: %s", text)
	}
	s.want(t, a, "/repositories/1/commits/"+oid("m1"), 200)
}
