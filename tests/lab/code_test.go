//go:build lab

package lab

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// GIT-022: files and commits on Giteon's pages are what somebody has pushed, for those who may see it.
func TestCode(t *testing.T) {
	alice, bob := env.newUser(t, "alice"), env.newUser(t, "bob")
	repo, dir := env.newRepo(t, alice, "almanac")
	env.mustGit(t, alice, dir, "tag", "first")
	files := map[string]string{
		"README.md": "# almanac\n", "tides/neap & spring.txt": "seven days\nand <b>seven</b> more\n", "tides/#1?.txt": "odd\n", "tides/100%.txt": "percent\n", "tides/%2e%2e": "dots\n",
		"tides/wíth ünïcode/潮.txt": "潮\n", "tides/a\\b": "backslash\n", "tides/ spaces  here ": "spaces\n", "-dash": "dash\n", "refs/heads/main": "a name like a branch\n",
		"deep/er/and/deep/er/still.go": "package still\n", "+plus&amp;.txt": "plus\n", "tides/\"quoted\".txt": "quoted\n", "'single'.txt": "single\n",
		"app/[slug]/page.go": "package page\n", "app/s/page.go": "package s\n", "app/*.go": "package star\n", ":(top)x": "top\n",
	}
	for name, text := range files {
		if name == "README.md" {
			continue
		}
		at := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		} else if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("tides/100%.txt", filepath.Join(dir, "latest")); err != nil {
		t.Fatal(err)
	}
	env.mustGit(t, alice, dir, "add", "--", ".")
	elsewhere := strings.Repeat("5", 40)
	env.mustGit(t, alice, dir, "update-index", "--add", "--cacheinfo", "160000,"+elsewhere+",other")
	env.mustGit(t, alice, dir, "commit", "-q", "-m", "Write the almanac\n\nFor <all> harbours.")
	env.mustGit(t, alice, dir, "checkout", "-q", "-b", "topic/moon", "first")
	env.commit(t, alice, dir, "moon.txt", "full\n")
	env.mustGit(t, alice, dir, "checkout", "-q", "main")
	env.mustGit(t, alice, dir, "merge", "-q", "--no-ff", "-m", "Merge the moon", "topic/moon")
	env.mustGit(t, alice, dir, "tag", "-a", "-m", "With a note", "v2/final")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "main", "topic/moon", "first", "v2/final")
	files["moon.txt"] = "full\n"
	id := func(name string) string {
		return strings.TrimSpace(env.mustGit(t, alice, dir, "rev-parse", name+"^{commit}"))
	}

	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	code := fmt.Sprintf("/repositories/%d/", made.ID)
	a, b := env.giteonBrowser(t, alice), env.giteonBrowser(t, bob)
	waitFor(t, "the forge to know the last push", func() bool {
		return strings.Contains(a.giteon(t, code+"commits", http.StatusOK), "Merge the moon")
	})
	tags := regexp.MustCompile(`<[^>]*>`)
	words := func(page string) string {
		return strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(page, " "))), " ")
	}
	inside := func(page, begin, end string) string {
		_, page, _ = strings.Cut(page, begin)
		page, _, _ = strings.Cut(page, end)
		return page
	}
	link := regexp.MustCompile(`href="([^"]*)"`)

	// Every link in a folder leads to what Git has there.
	found, toForge := map[string]string{}, map[string]bool{}
	var visit func(address, name string)
	visit = func(address, name string) {
		page := a.giteon(t, address, http.StatusOK)
		for _, l := range link.FindAllStringSubmatch(page, -1) {
			if to := html.UnescapeString(l[1]); strings.HasPrefix(to, env.url(env.gitHost)+"/"+repo) {
				toForge[to] = true
			}
		}
		if strings.Contains(page, `<ul class="rows files">`) {
			for _, row := range regexp.MustCompile(`<li><a href="([^"]*)">([^<]*)</a>`).FindAllStringSubmatch(inside(page, `<ul class="rows files">`, "</ul>"), -1) {
				visit(html.UnescapeString(row[1]), name+html.UnescapeString(row[2]))
			}
			return
		}
		found[name] = html.UnescapeString(tags.ReplaceAllString(inside(page, `<pre class="code">`, "</pre>"), ""))
	}
	visit(code+"files", "")
	for name, want := range files {
		if found[name] != want {
			t.Errorf("%q has %q, want %q", name, found[name], want)
		}
		delete(found, name)
	}
	if len(found) != 2 || found["latest"] != "" || found["other"] != "" {
		t.Errorf("and there is also %q", found)
	}
	// Each link to the forge leads to something, such as who wrote a line, the bare file, and an editor.
	for to := range toForge {
		if strings.HasSuffix(to, "/:%28top%29x") { // the forge itself can't show a file with this name
			continue
		}
		if status, _, _ := a.visit(t, "GET", to, nil); status != http.StatusOK {
			t.Errorf("%s = %d", to, status)
		}
	}
	if len(toForge) < 3*len(files) {
		t.Errorf("only %d links to the forge", len(toForge))
	}
	if text := words(a.giteon(t, code+"files/latest", http.StatusOK)); !strings.Contains(text, "It leads to tides/100%.txt .") {
		t.Errorf("a link: %s", text)
	}
	if text := words(a.giteon(t, code+"files/other", http.StatusOK)); !strings.Contains(text, "This is another repository, at commit 5555555555.") {
		t.Errorf("a module: %s", text)
	}
	if text := words(a.giteon(t, code+"files/tides", http.StatusOK)); !strings.Contains(text, "Write the almanac") || !strings.Contains(text, "1 commit") || strings.Contains(text, "Merge the moon") {
		t.Errorf("the last change of a folder: %s", text)
	}

	// Each version has its own files.
	for at, has := range map[string]bool{"": true, "main": true, "topic%2Fmoon": true, "refs%2Ftags%2Fv2%2Ffinal": true, id("main"): true, id("topic/moon"): true, "refs%2Ftags%2Ffirst": false, id("first"): false} {
		if page := a.giteon(t, code+"files?at="+at, http.StatusOK); strings.Contains(page, ">moon.txt<") != has || !strings.Contains(page, ">README.md<") {
			t.Errorf("at %q, moon.txt is there: %t", at, !has)
		}
	}
	page := a.giteon(t, code+"files", http.StatusOK)
	for _, option := range []string{`value="main" selected>`, `value="topic/moon">`, `value="refs/tags/first">`, `value="refs/tags/v2/final">`} {
		if !strings.Contains(page, "<option "+option) {
			t.Errorf("nobody can choose %s", option)
		}
	}
	for _, address := range []string{"files/nothing", "files/README.md/x", "files?at=nothing", "files?at=refs%2Ftags%2Fmain", "files?at=" + strings.Repeat("1", 40), "files?at=main%5E", "commits/" + strings.Repeat("1", 40), "commits/main", "commits?path=nothing"} {
		a.giteon(t, code+address, http.StatusNotFound)
	}

	// Commits, and what they change.
	row := regexp.MustCompile(`(?s)<li>.*?</li>`)
	var rows []string
	for _, one := range row.FindAllString(inside(a.giteon(t, code+"commits", http.StatusOK), `<ol class="rows commits">`, "</ol>"), -1) {
		rows = append(rows, words(one))
	}
	if len(rows) != 4 || !strings.HasPrefix(rows[0], "Merge the moon ") || !strings.HasPrefix(rows[3], "add README.md ") || !strings.Contains(rows[3], id("first")[:10]) {
		t.Errorf("commits: %q", rows)
	}
	page = a.giteon(t, code+"commits?path=moon.txt", http.StatusOK)
	if n := len(row.FindAllString(inside(page, `<ol class="rows commits">`, "</ol>"), -1)); n != 1 || !strings.Contains(page, "add moon.txt") {
		t.Errorf("%d commits of one file: %s", n, words(page))
	}
	// Git would take these names for a pattern, and the second one for all files.
	env.mustGit(t, alice, dir, "checkout", "-q", "-b", "patterns", "main")
	env.commit(t, alice, dir, "app/s/page.go", "package s // again\n")
	env.mustGit(t, alice, dir, "push", "-q", "origin", "patterns")
	waitFor(t, "the forge to know the branch", func() bool {
		return strings.Contains(a.giteon(t, code+"commits?at=patterns&path=app%2Fs%2Fpage.go", http.StatusOK), "add app/s/page.go")
	})
	for name, want := range map[string]int{"app/s/page.go": 2, "app/[slug]/page.go": 1, "app/[slug]": 1, "app/*.go": 1, ":(top)x": 1, "app": 2} {
		page = a.giteon(t, code+"commits?at=patterns&path="+url.QueryEscape(name), http.StatusOK)
		if n := len(row.FindAllString(inside(page, `<ol class="rows commits">`, "</ol>"), -1)); n != want {
			t.Errorf("%d commits change %s, want %d: %s", n, name, want, words(page))
		}
	}
	page = a.giteon(t, code+"commits/"+id("main^1"), http.StatusOK)
	for _, part := range []string{"Write the almanac", "For <all> harbours.", "made on " + id("first")[:10], fmt.Sprintf("%d files", len(files)), "+seven days +and <b>seven</b> more", "tides/neap & spring.txt", "tides/wíth ünïcode/潮.txt",
		"makes this link to another place", "makes this link to a commit in another repository"} {
		if !strings.Contains(words(page), part) {
			t.Errorf("a commit lacks %q: %s", part, words(page))
		}
	}
	for _, l := range regexp.MustCompile(`href="([^"]*)">Open the file<`).FindAllStringSubmatch(page, -1) {
		a.giteon(t, html.UnescapeString(l[1]), http.StatusOK)
	}
	if text := words(a.giteon(t, code+"commits/"+id("first"), http.StatusOK)); !strings.Contains(text, "1 file +1 −0 README.md +1 −0 This commit makes this file. Open the file Line 1 +# almanac") {
		t.Errorf("the first commit: %s", text)
	}
	if text := words(a.giteon(t, code+"commits/"+id("main")[:12], http.StatusOK)); !strings.Contains(text, "Merge the moon") || !strings.Contains(text, "1 file Compared with the first one it was made on +1 −0 moon.txt") {
		t.Errorf("a merge: %s", text)
	}

	// Bob may see nothing of it, then everything, then nothing again, although Giteon remembers it.
	pages := []string{"files", "files/README.md", "files/tides", "files?at=" + id("first"), "commits", "commits?path=moon.txt", "commits/" + id("first")}
	refused := func() {
		t.Helper()
		for _, address := range pages {
			if body := b.giteon(t, code+address, http.StatusNotFound); strings.Contains(body, "almanac") || strings.Contains(body, "README") {
				t.Errorf("Bob may not see it, and %s says %s", address, words(body))
			}
		}
	}
	refused()
	env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+bob.name, map[string]any{"permission": "read"}, http.StatusNoContent, nil)
	for _, address := range pages {
		b.giteon(t, code+address, http.StatusOK)
	}
	if page := b.giteon(t, code+"files/README.md", http.StatusOK); strings.Contains(page, ">Edit<") {
		t.Error("Bob may only read, and gets a link to an editor")
	}
	env.api(t, alice, "DELETE", "/repos/"+repo+"/collaborators/"+bob.name, nil, http.StatusNoContent, nil)
	refused()
}

// Git has two ways to name what is in it. Names of the newer one are longer.
func TestCodeWithLongNames(t *testing.T) {
	alice := env.newUser(t, "alice")
	var made struct {
		ID       int64
		FullName string `json:"full_name"`
	}
	env.api(t, alice, "POST", "/user/repos", map[string]any{"name": "longer", "private": true, "auto_init": true, "default_branch": "main", "object_format_name": "sha256"}, http.StatusCreated, &made)
	a := env.giteonBrowser(t, alice)
	code := fmt.Sprintf("/repositories/%d/", made.ID)
	page := a.giteon(t, code+"files/README.md", http.StatusOK)
	permalink := regexp.MustCompile(`href="([^"]*\?at=([0-9a-f]{64}))">Permalink`).FindStringSubmatch(page)
	if permalink == nil || !strings.Contains(page, `<pre class="code">`) {
		t.Fatalf("a file: %s", page)
	}
	a.giteon(t, permalink[1], http.StatusOK)
	if page := a.giteon(t, code+"commits/"+permalink[2], http.StatusOK); !strings.Contains(page, "README.md") || !strings.Contains(page, "<ins>") {
		t.Errorf("a commit: %s", page)
	}
}
