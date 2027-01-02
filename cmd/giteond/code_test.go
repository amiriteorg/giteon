package main

import (
	"encoding/base64"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/web"
)

// treeEntry is something in a folder of the fake forge.
type treeEntry struct {
	name, mode, id string
	size           int
}

// files puts a commit's files into the fake forge, by their paths. A name can begin with a mode and a colon.
func (s *server) files(repository int64, commit string, files map[string]string) {
	s.forge.set(func() {
		c := s.forge.content[repository]
		if c.trees == nil {
			c.trees, c.blobs = map[string][]treeEntry{}, map[string]string{}
		}
		c.trees[commit] = nil
		var put func(folder, name string, mode, text string) // returns nothing, because the ids come last
		folders := map[string][]treeEntry{}
		put = func(folder, name, mode, text string) {
			first, rest, deeper := strings.Cut(name, "/")
			if deeper {
				if !slices.ContainsFunc(folders[folder], func(e treeEntry) bool { return e.name == first }) {
					folders[folder] = append(folders[folder], treeEntry{name: first, mode: "040000"})
				}
				put(path.Join(folder, first), rest, mode, text)
				return
			}
			id := oid("file " + text)
			if c.blobs[id] = text; mode == "160000" {
				id = text
			}
			folders[folder] = append(folders[folder], treeEntry{name, mode, id, len(text)})
		}
		for name, text := range files {
			mode, rest, found := strings.Cut(name, ":")
			if !found {
				mode, rest = "100644", name
			}
			put("", rest, mode, text)
		}
		var store func(folder string) string
		store = func(folder string) string {
			list := folders[folder]
			for i, e := range list {
				if e.mode == "040000" {
					list[i].id = store(path.Join(folder, e.name))
				}
			}
			slices.SortFunc(list, func(a, b treeEntry) int { return strings.Compare(a.name, b.name) })
			id := oid(fmt.Sprint("folder ", list))
			if folder == "" {
				id = commit // the forge calls the outermost folder by the commit's name
			}
			c.trees[id] = list
			return id
		}
		store("")
	})
}

// at returns the id of what is at a path, or nothing.
func (c *content) at(commit, path string) string {
	id := commit
	for name := range strings.SplitSeq(path, "/") {
		i := slices.IndexFunc(c.trees[id], func(e treeEntry) bool { return e.name == name })
		if i < 0 {
			return ""
		}
		id = c.trees[id][i].id
	}
	return id
}

// changes says whether a commit has something else at a path than the one before.
func (c *content) changes(commit, path string) bool {
	before := ""
	if parents := c.commits[commit].parents; len(parents) > 0 {
		before = c.at(parents[0], path)
	}
	return c.at(commit, path) != before
}

func (f *fakeForge) registerCode(in func(pattern string, write bool, next func(w http.ResponseWriter, r *http.Request, id int64, c *content))) {
	in("GET git/trees/{id}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		tree, found := c.trees[r.PathValue("id")]
		if !found {
			answer(w, 400, map[string]any{"message": "secret detail"})
			return
		}
		page, _ := strconv.Atoi(r.FormValue("page"))
		limit, _ := strconv.Atoi(r.FormValue("per_page"))
		list := []any{}
		for _, e := range tree[min(len(tree), (page-1)*limit):min(len(tree), page*limit)] {
			size := e.size
			if e.mode == "160000" {
				size = 0
			}
			list = append(list, map[string]any{"path": e.name, "mode": e.mode, "sha": e.id, "size": size})
		}
		answer(w, 200, map[string]any{"sha": r.PathValue("id"), "tree": list, "total_count": len(tree)})
	})
	in("GET git/blobs/{id}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		text, found := c.blobs[r.PathValue("id")]
		if !found {
			answer(w, 400, map[string]any{"message": "secret detail"})
			return
		}
		answer(w, 200, map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(text)), "encoding": "base64", "size": len(text)})
	})
	in("GET media/{path...}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		text, found := c.blobs[c.at(r.FormValue("ref"), r.PathValue("path"))]
		if !found {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		} else if kept, lfs := c.blobs["lfs "+text]; lfs {
			text = kept
		}
		w.Header().Set("Content-Type", "text/html") // whatever it is
		w.Header().Set("Content-Length", strconv.Itoa(len(text)))
		_, _ = w.Write([]byte(text))
	})
	in("GET git/commits/{id}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		name, diff := strings.CutSuffix(r.PathValue("id"), ".diff")
		if !diff && (r.FormValue("stat") != "false" || r.FormValue("files") != "false" || r.FormValue("verification") != "false") {
			answer(w, 422, nil)
			return
		}
		for id, one := range c.commits {
			if !strings.HasPrefix(id, name) && c.refs["refs/heads/"+name] != id { // the forge also takes a branch here
				continue
			}
			if diff {
				if len(one.parents) == 0 {
					fmt.Fprintf(w, "commit %s\nAuthor: x\n\n    %s\n\n", id, strings.ReplaceAll(one.message, "\n", "\n    "))
				}
				_, _ = w.Write([]byte(c.diffs[id]))
				return
			}
			if one.odd {
				_, _ = w.Write([]byte(`{"created":,`))
				return
			}
			answer(w, 200, one.answer(id))
			return
		}
		answer(w, 404, map[string]any{"message": "secret detail"})
	})
	in("GET git/refs/{ref...}", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		list := []any{}
		for _, name := range slices.Backward(slices.Sorted(maps.Keys(c.refs))) {
			if strings.HasPrefix(name, "refs/"+r.PathValue("ref")) {
				list = append(list, map[string]any{"ref": name, "object": map[string]string{"type": "commit", "sha": c.refs[name]}})
			}
		}
		if len(list) == 0 {
			answer(w, 404, map[string]any{"message": "secret detail"})
			return
		}
		answer(w, 200, list)
	})
	in("GET tags", false, func(w http.ResponseWriter, r *http.Request, _ int64, c *content) {
		var names []string
		for ref := range c.refs {
			if name, tag := strings.CutPrefix(ref, "refs/tags/"); tag {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		page(w, r, names, func(name string) any {
			return map[string]any{"name": name, "commit": map[string]any{"sha": c.refs["refs/tags/"+name]}}
		})
	})
}

// written are the lines of a file on its page, as somebody copies them. The numbers aren't part of it.
func written(body string) string {
	_, body, _ = strings.Cut(body, `<pre class="code">`)
	body, _, _ = strings.Cut(body, "</pre>")
	return html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, ""))
}

// listed are the rows of a folder or of commits.
func listed(body string) (list []string) {
	for _, row := range regexp.MustCompile(`(?s)<li>.*?</li>`).FindAllString(body, -1) {
		list = append(list, plainText(row))
	}
	return list
}

// links are where a page leads, by what they are called. The first of a name counts.
func links(body string) map[string]string {
	found := map[string]string{}
	for _, one := range regexp.MustCompile(`(?s)<a [^>]*href="([^"]*)"[^>]*>(.*?)</a>`).FindAllStringSubmatch(body, -1) {
		if called := plainText(one[2]); found[called] == "" {
			found[called] = html.UnescapeString(one[1])
		}
	}
	return found
}

// newCode is a server on which Alice has a repository with files, and signs her in.
func newCode(t *testing.T) (*server, *http.Client) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m3", "old": "m1", "feature/x": "x1", strings.Repeat("a", 40): "m1"},
		[]string{"m1 - Begin", "m2 m1 Say more\n\nIn two lines,\nwith a <b>reason</b>.", "x1 m2 Try it", "m3 m2 Third"})
	s.history(1, refs, commits...)
	s.forge.set(func() { s.forge.content[1].refs["refs/tags/v1"] = oid("m1") })
	first := map[string]string{"NOTES": "# One\n", "src/a.go": "package a\n"}
	s.files(1, oid("m1"), first)
	second := map[string]string{"NOTES": "# One\n\nAnd more\n", "src/a.go": "package a\n", "src/deep/er/b.go": "package er\n", "zoo.txt": "z",
		"a folder/wíth/file #1?&<b>.txt": "odd\n", "a folder/%2e%2e": "dots\n", "100755:run.sh": "#!/bin/sh\n", "120000:latest": "src/a.go", "160000:other": oid("elsewhere")}
	s.files(1, oid("m2"), second)
	s.files(1, oid("m3"), second)
	second["src/new.go"] = "package a // new\n"
	s.files(1, oid("x1"), second)
	return s, s.signIn(t, alice)
}

func TestFiles(t *testing.T) {
	s, a := newCode(t)
	root := s.want(t, a, "/repositories/1/files", 200)
	if got, want := strings.Split(strings.ReplaceAll(strings.Join(listed(root), "|"), "\u00a0", " "), "|"), []string{"a folder/", "src/", "NOTES 16 bytes", "latest link", "other another repository, at " + oid("elsewhere")[:10], "run.sh program 10 bytes", "zoo.txt 1 byte"}; !slices.Equal(got, want) {
		t.Errorf("the first folder has %q, want %q", got, want)
	}
	for _, part := range []string{"Third carol,", ">3 commits</a>", `<option value="main" selected>main</option>`, `<option value="feature/x">feature/x</option>`, `<option value="refs/tags/v1">v1</option>`,
		`<option value="refs/heads/` + strings.Repeat("a", 40) + `">`} { // otherwise, it would mean a commit
		if !strings.Contains(strings.ReplaceAll(root, "\n", " "), part) && !strings.Contains(plainText(root), part) {
			t.Errorf("the first folder doesn't have %q: %s", part, root)
		}
	}

	// Every link leads to what it says, also with names that an address can't have as they are.
	seen := map[string]string{}
	var visit func(address, name string)
	visit = func(address, name string) {
		body := s.want(t, a, address, 200)
		if !strings.Contains(body, "<ul class=\"rows files\">") {
			seen[name] = written(body)
			return
		}
		_, list, _ := strings.Cut(body, "<ul class=\"rows files\">")
		list, _, _ = strings.Cut(list, "</ul>")
		for called, to := range links(list) {
			visit(to, name+called)
		}
	}
	visit("/repositories/1/files?at=feature%2Fx", "")
	want := map[string]string{"NOTES": "# One\n\nAnd more\n", "src/a.go": "package a\n", "src/deep/er/b.go": "package er\n", "src/new.go": "package a // new\n", "zoo.txt": "z\n",
		"a folder/wíth/file #1?&<b>.txt": "odd\n", "a folder/%2e%2e": "dots\n", "run.sh": "#!/bin/sh\n", "latest": "", "other": ""}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("following all links shows %q, want %q", seen, want)
	}

	// A version stays when somebody goes on from there.
	for at, lines := range map[string]string{"": "# One\n\nAnd more\n", "main": "# One\n\nAnd more\n", "old": "# One\n", "refs/heads/old": "# One\n", "refs/tags/v1": "# One\n", oid("m1"): "# One\n", "refs/heads/" + strings.Repeat("a", 40): "# One\n"} {
		body := s.want(t, a, "/repositories/1/files/NOTES?at="+url.QueryEscape(at), 200)
		if got := written(body); got != lines {
			t.Errorf("NOTES at %q is %q, want %q", at, got, lines)
		}
		to := links(body)
		if back := to["Files"]; at != "" && at != "main" && !strings.Contains(back, "at="+url.QueryEscape(at)) || (at == "" || at == "main") && back != "/repositories/1/files" {
			t.Errorf("from %q, it goes on to %q", at, back)
		}
		if same := to["Permalink"]; same != "/repositories/1/files/NOTES?at="+map[bool]string{true: oid("m1"), false: oid("m3")}[lines == "# One\n"] {
			t.Errorf("the permalink at %q is %q", at, same)
		}
	}
	body := s.want(t, a, "/repositories/1/files/src/a.go", 200)
	for _, part := range []string{"1 line, 10 bytes", "1 commit", "Begin carol,", "Blame", "Raw", "Edit"} {
		if !strings.Contains(plainText(body), part) {
			t.Errorf("the page of a file doesn't say %q: %s", part, plainText(body))
		}
	}
	if !strings.Contains(body, `<a id="L1" href="#L1"`) {
		t.Error("nobody can link to a line")
	}
	if to := links(body)["Edit"]; !strings.HasSuffix(to, "/_edit/main/src/a.go") {
		t.Errorf("somebody can change it at %q", to)
	}
	for _, where := range []string{"refs/tags/v1", oid("m1")} {
		if to, found := links(s.want(t, a, "/repositories/1/files/src/a.go?at="+where, 200))["Edit"]; found {
			t.Errorf("a file at %s can be changed at %q", where, to)
		}
	}

	// What isn't there says so, and the rest of the repository is still at hand.
	for address, says := range map[string]string{
		"files/nothing":                      "main doesn't have it",
		"files/src/a.go/b":                   "main doesn't have it",
		"files/zoo.txt?at=old":               "old doesn't have it",
		"files?at=nothing":                   "finds no branch, tag or commit of this name",
		"files?at=refs%2Ftags%2Fnothing":     "finds no branch, tag or commit of this name",
		"files?at=" + oid("nothing"):         "finds no branch, tag or commit of this name",
		"commits?at=nothing":                 "finds no branch, tag or commit of this name",
		"commits?path=nothing":               "main doesn't have it",
		"commits?page=2":                     "main doesn't have it",
		"commits?page=0":                     "main doesn't have it",
		"commits?page=x":                     "main doesn't have it",
		"commits?page=1048577":               "main doesn't have it",
		"commits/" + oid("nothing"):          "Giteon doesn't find this commit",
		"commits/main":                       "Giteon doesn't find this commit",
		"commits/" + strings.Repeat("a", 40): "a branch may have the same one", // one has
	} {
		if text := plainText(s.want(t, a, "/repositories/1/"+address, 404)); !strings.Contains(text, says) {
			t.Errorf("%s says %q, want %q", address, text, says)
		}
	}
}

// The forge understands more than names, and some of that is a question about the whole history. So it only hears names.
func TestOddNamesOfVersions(t *testing.T) {
	s, a := newCode(t)
	var mu sync.Mutex
	asked := 0
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			mu.Lock()
			defer mu.Unlock()
			if strings.HasSuffix(call, "/commits") || strings.Contains(call, "/git/commits/") {
				asked++
			}
			return false
		}
	})
	calls := func() int { mu.Lock(); defer mu.Unlock(); return asked }
	for _, name := range []string{"main^", "main~1", "main:src", "a b", "@{u}", "a..b", "a/", "/a", "a//b", ".a", "a/.b", "a.lock", "a.", "a*", "a?", "[a", "a\\b", "a\x00", "a\n", "\x7f", "\xff", strings.Repeat("x", 1012), "refs/tags/", "refs/heads/"} {
		for _, page := range []string{"files", "commits"} {
			s.want(t, a, "/repositories/1/"+page+"?at="+url.QueryEscape(name), 404)
			s.want(t, a, "/repositories/1/"+page+"?at="+url.QueryEscape("refs/tags/"+name), 404)
		}
		s.want(t, a, "/repositories/1/commits/"+url.PathEscape(name), 404)
	}
	if n := calls(); n != 0 {
		t.Errorf("Giteon asked the forge %d times for names that no branch can have", n)
	}
	if s.want(t, a, "/repositories/1/files?at=feature/x", 200); calls() == 0 {
		t.Error("control: Giteon didn't ask for a branch either")
	}
}

func TestKindsOfFiles(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m1"}, []string{"m1 - Begin"})
	s.history(1, refs, commits...)
	many := strings.Repeat("x\n", 10001)
	s.files(1, oid("m1"), map[string]string{
		"empty": "", "picture": "\x89PNG\x00\x01", "latin": "gr\xfc\xdfe\n", "windows": "a\r\nb\r\n", "both": "a\r\nb\n", "tabs": "\ta <script>alert(1)</script>\n\n\nb",
		"hidden": "a\u202eb\u200b\nc\n", "flood": strings.Repeat("\u200b", 5001), "large": "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 3145728\n",
		"long": many, "longer": strings.Repeat("x", 512<<10+1), "as long as possible": strings.Repeat("x", 512<<10),
		"120000:in/link": "../tabs", "120000:out": "../../etc/passwd", "120000:root": "/etc/passwd", "160000:module": oid("elsewhere"), "120000:in/up": "..", "120000:long link": strings.Repeat("y", 4097), "120000:as long as a link": strings.Repeat("y", 4096),
		"latin windows": "\xfc\r\n", "like large": "version https://git-lfs.github.com/spec/v1\noid sha256:0\nsize 3\nand more\n", "120000:in/dots": "../.dots",
		"120000:up": "..", "120000:nowhere": "", "120000:latin link": "\xfc", "120000:in/root": "../..",
	})
	a := s.signIn(t, alice)
	for name, want := range map[string]struct{ text, says string }{
		"empty":               {"", "It is empty."},
		"picture":             {"", "It isn't text, so there is nothing to read here."},
		"latin":               {"grüße\n", "It isn't UTF-8. Giteon reads it as Latin-1"},
		"windows":             {"a\nb\n", "Its lines end as on Windows"},
		"both":                {"a␍\nb\n", "2 lines, 5 bytes"},
		"tabs":                {"\ta <script>alert(1)</script>\n\n\nb\n", "4 lines"},
		"hidden":              {"a‹U+202E›b‹U+200B›\nc\n", "There are characters in it that nobody would see"},
		"flood":               {"", "too many characters that nobody would see"},
		"large":               {"version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 3145728\n", "Git LFS keeps what is in it elsewhere, 3 MB of it"},
		"long":                {many[:20000], "Only the first 10000 lines are here."},
		"longer":              {"", "It is too long to show it here."},
		"as long as possible": {strings.Repeat("x", 512<<10) + "\n", "1 line, 512 KB"},
		"in/link":             {"", "It leads to ../tabs"},
		"out":                 {"", "It leads to ../../etc/passwd . Giteon can't follow it there."},
		"root":                {"", "It leads to /etc/passwd . Giteon can't follow it there."},
		"module":              {"", "This is another repository, at commit " + oid("elsewhere")[:10]},
		"in/up":               {"", "It leads to .."},
		"long link":           {"", "It is too long to show it here."},
		"as long as a link":   {"", "It leads to " + strings.Repeat("y", 4096)},
		"latin windows":       {"ü\n", "some letters may be wrong. Its lines end as on Windows"},
		"like large":          {"version https://git-lfs.github.com/spec/v1\noid sha256:0\nsize 3\nand more\n", "4 lines"},
		"in/dots":             {"", "It leads to ../.dots"},
		"up":                  {"", "It leads to .. . Giteon can't follow it there."},
		"in/root":             {"", "It leads to ../.. . Giteon can't follow it there."},
		"nowhere":             {"", "A link"},
		"latin link":          {"", "Giteon can't follow it there."},
	} {
		body := s.want(t, a, "/repositories/1/files/"+strings.ReplaceAll(name, " ", "%20"), 200)
		if got := written(body); got != want.text {
			t.Errorf("%s has %.200q, want %.200q", name, got, want.text)
		}
		if text := strings.ReplaceAll(plainText(body), "\u00a0", " "); !strings.Contains(text, want.says) {
			t.Errorf("the page of %s doesn't say %q: %.600s", name, want.says, text)
		}
		to := links(body)
		if name == "in/link" && to["../tabs"] != "/repositories/1/files/tabs" || name == "in/up" && to[".."] != "/repositories/1/files" || name == "in/dots" && to["../.dots"] != "/repositories/1/files/.dots" {
			t.Errorf("%s leads to %q", name, to)
		}
		if text := plainText(body); name == "nowhere" && strings.Contains(text, "leads to") {
			t.Errorf("an empty link: %s", text)
		}
		if edit := to["Edit"] != ""; edit != slices.Contains([]string{"latin", "windows", "both", "tabs", "hidden", "as long as possible", "latin windows", "like large"}, name) {
			t.Errorf("somebody can change %s: %t", name, edit)
		}
		if media := strings.Contains(to["Raw"], "/media/commit/"); media != (name == "large") {
			t.Errorf("%s itself is at %q", name, to["Raw"])
		}
	}

	// The forge says how long a file is before it sends it. If that isn't what comes, something is missing.
	s.forge.set(func() {
		c := s.forge.content[1]
		c.blobs[oid("file a\r\nb\n")] = "a\r\n"
	})
	s.want(t, a, "/repositories/1/files/both", 503)
	// Something without an id can't be opened, and it isn't clear what it is.
	s.forge.set(func() {
		c := s.forge.content[1]
		c.trees[oid("m2")] = append(slices.Clone(c.trees[oid("m1")]), treeEntry{name: "what", mode: "100644"})
		c.commits[oid("m2")] = commit{parents: []string{oid("m1")}, message: "What", author: "carol", at: time.Now()}
	})
	s.want(t, a, "/repositories/1/files?at="+oid("m1"), 200)
	s.want(t, a, "/repositories/1/files?at="+oid("m2"), 503)
}

func TestLargeFolder(t *testing.T) {
	s := newServer(t)
	refs, commits := withIDs(map[string]string{"main": "m1"}, []string{"m1 - Begin"})
	s.history(1, refs, commits...)
	all := map[string]string{}
	for i := range 2500 {
		all[fmt.Sprintf("many/%04d", i)] = fmt.Sprint(i)
	}
	s.files(1, oid("m1"), all)
	a := s.signIn(t, alice)
	body := s.want(t, a, "/repositories/1/files/many", 200)
	if n := len(listed(body)); n != 1000 || !strings.Contains(plainText(body), "There are 2500 in this folder, and the first 1000 are here.") {
		t.Errorf("a folder with 2500 files shows %d: %.2000s", n, plainText(body))
	}
	if got := written(s.want(t, a, "/repositories/1/files/many/2499", 200)); got != "2499\n" {
		t.Errorf("the last file has %q", got)
	}
	s.want(t, a, "/repositories/1/files/many/2500", 404)
}

// Others decide how long the forge needs for some of this. The page comes without it.
func TestFilesWithoutTheRest(t *testing.T) {
	s, a := newCode(t)
	defer func(d time.Duration) { web.LongestLook = d }(web.LongestLook)
	web.LongestLook = 3 * time.Second
	end := make(chan struct{})
	defer close(end)
	part, n := "", 0
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if s.forge.get(func() int {
				if strings.HasSuffix(call, "/commits") {
					n++
				}
				// The first question about commits is where the branch is. Nothing goes without that.
				return map[bool]int{true: 1}[part != "" && strings.HasSuffix(call, "/"+part) && (part != "commits" || n == 2)]
			}) == 1 {
				<-end
			}
			return false
		}
	})
	for slow, folder := range map[string]string{"branches": "src", "tags": "a%20folder", "commits": "src/deep"} { // Giteon remembers what changed a folder last
		s.forge.set(func() { part, n = slow, 0 })
		start := time.Now()
		body := s.want(t, a, "/repositories/1/files/"+folder, 200)
		if got := listed(body); len(got) == 0 || time.Since(start) > 2*time.Second {
			t.Errorf("without the %s, a folder has %q after %v", slow, got, time.Since(start))
		}
		text := plainText(body)
		if slow == "commits" && strings.Contains(text, "carol") || slow != "commits" && !strings.Contains(text, "Giteon couldn't read all branches and tags.") {
			t.Errorf("without the %s: %s", slow, text)
		}
	}
	// Without the file itself, there is no page. But nobody waits as long as the forge would.
	s.forge.set(func() { part = oid("file # One\n\nAnd more\n") })
	start := time.Now()
	if s.want(t, a, "/repositories/1/files/NOTES", 503); time.Since(start) > 5*time.Second {
		t.Errorf("that there is no page came after %v", time.Since(start))
	}
	s.forge.set(func() { part = "" })
	if text := plainText(s.want(t, a, "/repositories/1/files/src", 200)); !strings.Contains(text, "carol") || strings.Contains(text, "couldn't read") {
		t.Errorf("control: %s", text)
	}
}

func TestCommits(t *testing.T) {
	s := newServer(t)
	var list []string
	last := "-"
	for i := range 120 {
		name := fmt.Sprintf("c%d", i)
		list = append(list, name+" "+last+" Number "+fmt.Sprint(i))
		last = name
	}
	refs, commits := withIDs(map[string]string{"main": "c119", "old": "c60"}, list)
	s.history(1, refs, commits...)
	for i := range 120 {
		s.files(1, oid(fmt.Sprintf("c%d", i)), map[string]string{"a": fmt.Sprint(i / 40), "b": fmt.Sprint(i)})
	}
	a := s.signIn(t, alice)
	page := s.want(t, a, "/repositories/1/commits", 200)
	if got := listed(page); len(got) != 50 || !strings.HasPrefix(got[0], "Number 119 carol ") || !strings.Contains(plainText(page), "120 commits") || links(page)["Newer"] != "" {
		t.Errorf("the first page of commits: %q", got)
	}
	// Somebody pushes while another reads on.
	s.files(1, oid("new"), map[string]string{"a": "2", "b": "119"})
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits[oid("new")] = commit{parents: []string{oid("c119")}, message: "New", author: "carol", at: time.Now()}
		c.refs["refs/heads/main"] = oid("new")
	})
	page = s.want(t, a, links(page)["Older"], 200)
	if got := listed(page); len(got) != 50 || !strings.HasPrefix(got[0], "Number 69 ") {
		t.Errorf("the second page of commits: %q", got)
	}
	newer := links(page)["Newer"]
	page = s.want(t, a, links(page)["Older"], 200)
	if got := listed(page); len(got) != 20 || !strings.HasPrefix(got[19], "Number 0 ") || links(page)["Older"] != "" {
		t.Errorf("the last page of commits: %q", got)
	}
	if got := listed(s.want(t, a, newer, 200)); len(got) != 50 || !strings.HasPrefix(got[0], "Number 119 ") {
		t.Errorf("back on the first page: %q", got)
	}
	if got := listed(s.want(t, a, "/repositories/1/commits", 200)); !strings.HasPrefix(got[0], "New ") {
		t.Errorf("control: the first page now has %q", got[0])
	}

	// Nobody has so many, and the forge would go through all of them.
	n := 0
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, "/commits") {
				s.forge.set(func() { n++ })
			}
			return false
		}
	})
	for number, asked := range map[int]int{1<<20 + 1: 1, 1 << 20: 2, 0: 1} {
		s.want(t, a, fmt.Sprintf("/repositories/1/commits?page=%d", number), 404)
		if got := s.forge.get(func() int { defer func() { n = 0 }(); return n }); got != asked {
			t.Errorf("for page %d, Giteon asked the forge %d times for commits, want %d", number, got, asked)
		}
	}
	s.forge.set(func() { s.forge.refuse = nil })

	// Only what changes something at a path.
	page = s.want(t, a, "/repositories/1/commits?path=a&at=old", 200)
	if got := listed(page); len(got) != 2 || !strings.HasPrefix(got[0], "Number 40 ") || !strings.HasPrefix(got[1], "Number 0 ") || !strings.Contains(plainText(page), "Only those that change a . See all") {
		t.Errorf("the commits of one file: %q in %s", got, plainText(page))
	}
	if to := links(page); to["a"] != "/repositories/1/files/a?at=old" || to["See all"] != "/repositories/1/commits?at=old" || !strings.Contains(page, `<input type="hidden" name="path" value="a">`) {
		t.Errorf("from there, it goes to %q", to)
	}
	page = s.want(t, a, "/repositories/1/commits?path=b", 200)
	if got := listed(s.want(t, a, links(page)["Older"], 200)); !strings.HasPrefix(got[0], "Number 69 ") || len(got) != 50 {
		t.Errorf("the second page of one file's commits: %q", got)
	}
}

func TestCommitPage(t *testing.T) {
	s, a := newCode(t)
	part := func(name string, lines int) string {
		return fmt.Sprintf("diff --git a/%s b/%s\nindex 1111111..2222222 100644\n--- a/%s\n+++ b/%s\n@@ -1,0 +1,%d @@\n%s", name, name, name, name, lines, strings.Repeat("+<i>x</i>\n", lines))
	}
	s.forge.set(func() {
		c := s.forge.content[1]
		c.diffs = map[string]string{
			oid("m1"): "diff --git a/NOTES b/NOTES\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/NOTES\n@@ -0,0 +1 @@\n+# One\n",
			oid("m2"): "diff --git a/old b/new\nsimilarity index 50%\nrename from old\nrename to new\nindex 1111111..2222222 100644\n--- a/old\n+++ b/new\n@@ -1,2 +1,2 @@ func x\n same\n-gone\n+come\n" +
				"diff --git a/away b/away\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/away\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n",
		}
		one := c.commits[oid("m3")]
		one.parents = []string{oid("m2"), oid("x1")}
		one.message = "Merge pull request 'Third' (#3) from x into main\n\nReviewed-on: somewhere"
		c.commits[oid("m3")] = one
	})
	body := s.want(t, a, "/repositories/1/commits/"+oid("m2"), 200)
	text := plainText(body)
	for _, part := range []string{"Say more", "In two lines, with a <b>reason</b>.", "made on " + oid("m1")[:10], "2 files", "+1 −2", "old", "This commit calls it new .", "Line 1 in func x", "This commit deletes this file."} {
		if !strings.Contains(text, part) {
			t.Errorf("the page of a commit doesn't say %q: %s", part, text)
		}
	}
	if !strings.Contains(html.UnescapeString(body), "<del>−gone\n</del><ins>+come\n</ins>") {
		t.Errorf("the lines of a commit: %s", body)
	}
	if n := strings.Count(body, ">Open the file<"); n != 1 {
		t.Errorf("%d links to files that are still there, want 1", n)
	}
	if to := links(body); to[oid("m1")[:10]] != "/repositories/1/commits/"+oid("m1") || to["Open the file"] != "/repositories/1/files/new?at="+oid("m2") || to["The files as they were then"] != "/repositories/1/files?at="+oid("m2") {
		t.Errorf("a commit leads to %q", to)
	}
	if short := s.want(t, a, "/repositories/1/commits/"+oid("m2")[:10], 200); short != body {
		t.Errorf("with the beginning of its name, the commit looks different: %s", short)
	}
	// The forge writes the message above the changes of a first commit.
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m1"), 200)); !strings.Contains(text, "1 file +1 −0 NOTES +1 −0 This commit makes this file. Open the file Line 1 +# One") || strings.Contains(text, "made on") || strings.Contains(text, "doesn't understand") {
		t.Errorf("the first commit: %s", text)
	}
	// This one is the merge of a pull request, and changes nothing.
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m3"), 200)); !strings.Contains(text, "It doesn't change any file.") || !strings.Contains(text, "Third Files") || !strings.Contains(text, "Reviewed-on: somewhere") || !strings.Contains(text, " and "+oid("x1")[:10]) {
		t.Errorf("a merge: %s", text)
	}

	s.forge.set(func() { s.forge.content[1].diffs[oid("m3")] = part("a", 1) })
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m3"), 200)); !strings.Contains(text, "1 file Compared with the first one it was made on +1 −0") {
		t.Errorf("a merge that changes something: %s", text)
	}

	for name, c := range map[string]struct {
		diff  string
		says  string
		files int
		open  int
	}{
		"short":               {part("a", 3) + part("b", 3), "2 files +6 −0", 2, 2},
		"with long files":     {part("a", 1500) + part("b", 1500) + part("c", 3), "3 files +3003 −0", 3, 2},
		"with too many lines": {part("a", 3) + part("b", 7000), "The first 2 files a +3 −0 Open the file Line 1 +<i>x</i> +<i>x</i> +<i>x</i> b the beginning Open the file Line 1", 2, 1},
		"a long new file":     {strings.Replace(part("b", 7000), "index 1", "new file mode 100644\nindex 1", 1), "b the beginning This commit makes this file. Open the file", 1, 0},
		"without its end":     {"diff --git a/a b/a\nnew file mode 100644\n" + strings.Repeat("\n", 7000), "a the beginning What changes in it isn't here.", 1, 1},
		"too long":            {part("a", 3) + "diff --git a/b b/b\nindex 1111111..2222222 100644\n--- a/b\n+++ b/b\n@@ -1,0 +1,2 @@\n+1\n+" + strings.Repeat("x", 600<<10) + "\n", "Only the beginning is here", 2, 2},
		"broken":              {part("a", 3) + "@@ what @@\n", "What it changes a +3 −0 Open the file Line 1 +<i>x</i> +<i>x</i> +<i>x</i> Giteon doesn't understand all of it", 1, 1},
		"cut between files":   {part("a", 5995) + part("b", 3), "The first file a +5995 −0 Open the file Line 1", 1, 0},
		"cut above a file":    {part("a", 3) + "diff --git a/b b/b\nindex 1111111..2222222 100644\n" + strings.Repeat("\n", 7000), "b the beginning What changes in it isn't here.", 2, 2},
		"odd":                 {part("a", 1) + "diff --git a/b b/b\nindex 1111111..2222222 100644\n--- a/b\n+++ b/b\n@@ -1,0 +1,1 @@\n+" + strings.Repeat("\u200b", 9000) + "\n", "What it changes It has too many characters that nobody would see, so its lines aren't here.", 0, 0},
	} {
		s.forge.set(func() { s.forge.content[1].diffs[oid("x1")] = c.diff })
		body := s.want(t, a, "/repositories/1/commits/"+oid("x1"), 200)
		if n, open := strings.Count(body, "<details"), strings.Count(body, "<details open"); n != c.files || open != c.open || !strings.Contains(plainText(body), c.says) {
			t.Errorf("a change that is %s has %d files, %d of them open: %.800s", name, n, open, plainText(body))
		}
		if strings.Contains(body, "xxx") {
			t.Errorf("a change that is %s shows a part of a line as if it were all of it", name)
		}
		// Nobody has read the end, so nobody knows what else the last file has, or how many lines there are.
		for _, part := range []string{"Its text stays the same", "It is empty", "Git doesn't show what is in it", "+7000", "+6003", "+5990", "+4 −0"} {
			if text := plainText(body); strings.Contains(text, part) && strings.Contains(text, "See all of it in the forge") {
				t.Errorf("a change that is %s says %q, which isn't true: %.800s", name, part, text)
			}
		}
	}
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m2"), 200)); strings.Contains(text, "nobody would see") {
		t.Errorf("control: %s", text)
	}
	s.forge.set(func() {
		c := s.forge.content[1]
		one := c.commits[oid("m2")]
		one.message += "\n\nNobody sees\u200b this."
		c.commits[oid("m2")] = one
	})
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("m2"), 200)); !strings.Contains(text, "Nobody sees‹U+200B› this.") || !strings.Contains(text, "There are characters in the message that nobody would see.") {
		t.Errorf("a message with something that nobody sees: %s", text)
	}

	// The message is worth something without the lines.
	s.forge.set(func() { s.forge.refuse = func(call string) bool { return strings.HasSuffix(call, ".diff") } })
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("x1"), 200)); !strings.Contains(text, "Try it") || !strings.Contains(text, "Giteon couldn't read it in time.") {
		t.Errorf("a commit whose lines can't be read: %s", text)
	}
	// But if the forge doesn't know the person any more, trying again doesn't help.
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if strings.HasSuffix(call, ".diff") {
				s.forge.set(func() { clear(s.forge.access) })
			}
			return false
		}
	})
	if text := plainText(s.want(t, a, "/repositories/1/commits/"+oid("x1"), 401)); !strings.Contains(text, "Your sign-in has ended") {
		t.Errorf("a sign-in that ends in the middle: %s", text)
	}
}

func TestWhoSeesFiles(t *testing.T) {
	s, a := newCode(t)
	b := s.signIn(t, bob)
	id, _ := s.newAgent(t, a, "fixer")
	s.call(t, a, "PUT", fmt.Sprintf("/api/v1/repos/5/agents/%s", id), in(time.Hour), 200, apitest.Access)
	s.forge.set(func() {
		copied := *s.forge.content[1]
		s.forge.content[5] = &copied
		s.forge.content[1].diffs = map[string]string{oid("m2"): "diff --git a/secret b/secret\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/secret\n@@ -0,0 +1 @@\n+secret\n"}
	})
	pages := []string{"files", "files/NOTES", "files/src?at=old", "files/NOTES?at=" + oid("m2"), "files/nothing", "commits", "commits?path=NOTES", "commits/" + oid("m2"), "commits/" + oid("m2")[:10]}
	nothing := s.want(t, b, "/repositories/999/files", 404)
	both := func(name string) {
		t.Helper()
		for _, page := range pages { // Alice has just seen all of it, so Giteon knows it
			s.want(t, a, "/repositories/1/"+page, map[bool]int{true: 404, false: 200}[page == "files/nothing"])
			if body := s.want(t, b, "/repositories/1/"+page, 404); body != nothing {
				t.Errorf("%s, Bob sees something else at %s than for what doesn't exist: %s", name, page, body)
			}
		}
	}
	both("before he may see it")
	s.forge.set(func() { s.forge.members[1] = []int64{alice, bob} })
	for page, part := range map[string]string{"files": "NOTES", "files/NOTES": "And more", "commits": "Say more", "commits/" + oid("m2"): "+secret"} {
		if text := plainText(s.want(t, b, "/repositories/1/"+page, 200)); !strings.Contains(text, part) {
			t.Errorf("control: Bob may see it now, and %s has no %q: %s", page, part, text)
		}
	}
	// He may not write, so nobody leads him to an editor that would refuse.
	if _, found := links(s.want(t, b, "/repositories/1/files/NOTES", 200))["Edit"]; found {
		t.Error("Bob may only read, and gets a link to change the file")
	}
	s.forge.set(func() { s.forge.members[1] = []int64{alice} })
	both("after he may not see it any more")

	// In 5, he may see only the issues. In 6, he has nothing that is in 1.
	s.forge.set(func() {
		s.forge.members[5] = []int64{alice, bob}
		s.forge.refuse = func(call string) bool {
			if strings.Contains(call, "/repo-5/") {
				t.Errorf("Bob may not see the code, and Giteon asked %s", call)
			}
			return false
		}
	})
	for _, page := range pages {
		if text := plainText(s.want(t, b, "/repositories/5/"+page, 200)); !strings.Contains(text, "You can't see the code") || strings.Contains(text, "NOTES") || strings.Contains(text, "carol") {
			t.Errorf("Bob may see only the issues, and %s says %s", page, text)
		}
	}
	s.history(6, map[string]string{"main": "m1"}, "m1 - Begin")
	s.files(6, "m1", map[string]string{"a": "a"})
	// Somebody can push a folder that has another one by its id, although it is only in a repository of others.
	s.want(t, a, "/repositories/1/files/src", 200)
	s.forge.set(func() {
		of := s.forge.content[1]
		s.forge.content[6].trees["m1"] = append(s.forge.content[6].trees["m1"], treeEntry{name: "src", mode: "040000", id: of.at(oid("m3"), "src")})
	})
	if text := plainText(s.want(t, b, "/repositories/6/files/src", 503)); strings.Contains(text, "a.go") {
		t.Errorf("through his own repository, Bob sees a folder of another: %s", text)
	}
	for _, page := range []string{"files?at=" + oid("m2"), "commits?at=" + oid("m2"), "commits/" + oid("m2")} {
		if text := plainText(s.want(t, b, "/repositories/6/"+page, 404)); strings.Contains(text, "carol") || strings.Contains(text, "NOTES") {
			t.Errorf("through his own repository, Bob sees %s of another: %s", page, text)
		}
	}
	s.want(t, b, "/repositories/6/files", 200)

	if res, body := s.request(t, s.browser(t), "GET", "/repositories/1/files/NOTES"); res.StatusCode != 303 || strings.Contains(body, "One") {
		t.Errorf("without signing in = %d %s", res.StatusCode, body)
	}
}

func TestEmptyAndArchived(t *testing.T) {
	s, a := newCode(t)
	for _, page := range []string{"files", "files/a", "commits", "commits/" + oid("m1")} {
		if text := plainText(s.want(t, a, "/repositories/2/"+page, 200)); !strings.Contains(text, "Nothing is in it yet") {
			t.Errorf("an empty repository has at %s: %s", page, text)
		}
	}
	if body := s.want(t, a, "/repositories/2/commits/"+oid("m1"), 200); !strings.Contains(body, "<title>Commits · owner/repo-2") {
		t.Errorf("the title of a commit's page in an empty repository: %.300s", body)
	}
	s.forge.set(func() { s.forge.archived = 1 })
	if to := links(s.want(t, a, "/repositories/1/files/NOTES", 200)); to["Edit"] != "" || to["Raw"] == "" {
		t.Errorf("a file that nobody can change leads to %q", to)
	}
}

// Giteon remembers what is in a folder by its id, and asks for everything else again.
func TestFoldersAreReadOnce(t *testing.T) {
	s, a := newCode(t)
	var mu sync.Mutex
	asked := map[string]int{}
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			mu.Lock()
			defer mu.Unlock()
			for _, part := range []string{"/git/trees/", "/git/blobs/", "/commits", "/branches", "repositories/1"} {
				if strings.Contains(call, part) {
					asked[part]++
				}
			}
			return false
		}
	})
	took := func() string {
		mu.Lock()
		defer mu.Unlock()
		defer clear(asked)
		return fmt.Sprint(asked)
	}
	s.want(t, a, "/repositories/1/files/src/deep/er/b.go", 200)
	if got, want := took(), "map[/branches:1 /commits:2 /git/blobs/:1 /git/trees/:4 repositories/1:1]"; got != want {
		t.Errorf("the first time, Giteon asks for %s, want %s", got, want)
	}
	s.want(t, a, "/repositories/1/files/src/deep/er/b.go", 200)
	if got, want := took(), "map[/branches:1 /commits:1 /git/blobs/:1 repositories/1:1]"; got != want {
		t.Errorf("the second time, Giteon asks for %s, want %s", got, want)
	}
	s.files(1, oid("m9"), map[string]string{"src/deep/er/b.go": "package other\n"})
	s.forge.set(func() {
		c := s.forge.content[1]
		c.commits[oid("m9")] = commit{parents: []string{oid("m3")}, message: "Other", author: "dora", at: time.Now()}
		c.refs["refs/heads/main"] = oid("m9")
	})
	if body := s.want(t, a, "/repositories/1/files/src/deep/er/b.go", 200); written(body) != "package other\n" || !strings.Contains(body, "dora") {
		t.Errorf("after a push, the file is %q", written(body))
	}
}

// People send each other links, and not everybody is signed in.
func TestSignInForAPage(t *testing.T) {
	s, _ := newCode(t)
	for _, address := range []string{"/repositories/1/files", "/repositories/1/files/a%20folder/w%C3%ADth/file%20%231%3F&%3Cb%3E.txt?at=feature%2Fx", "/repositories/1/commits?at=old&path=src", "/repositories/1/commits/" + oid("m2"), "/repositories/1/tasks/3"} {
		c := s.browser(t)
		if res, _ := s.request(t, c, "GET", address); res.StatusCode != 303 || res.Header.Get("Location") != "/auth/login" {
			t.Errorf("%s without signing in = %d to %q", address, res.StatusCode, res.Header.Get("Location"))
		}
		if res, _ := s.request(t, c, "GET", s.start(t, c, alice)); res.Header.Get("Location") != address {
			t.Errorf("signing in leads to %q, want %q", res.Header.Get("Location"), address)
		}
	}
	// A browser doesn't keep a cookie of any length. The repository is better than nothing.
	c := s.browser(t)
	s.request(t, c, "GET", "/repositories/1/files/"+strings.Repeat("x", 3000))
	if res, _ := s.request(t, c, "GET", s.start(t, c, alice)); res.Header.Get("Location") != "/repositories/1" {
		t.Errorf("after a long address, signing in leads to %q", res.Header.Get("Location"))
	}
}
