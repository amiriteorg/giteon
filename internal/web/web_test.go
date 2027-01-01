package web

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
)

// pages are all kinds of pages with everything that they can show.
func pages(t *testing.T) map[string]string {
	now := time.Now()
	repositories := []forge.Repository{{ID: 1, FullName: "maria/one", HTMLURL: "https://git.example/maria/one", Issues: true, UpdatedAt: now}, {ID: 2, FullName: "maria/two", Empty: true}}
	fixer := agents.Agent{ID: 1, Name: "fixer", UsedAt: &now}
	in := place{ID: 1, Name: "maria/one", URL: "https://git.example/maria/one", Until: now}
	open := &repositoryPage{Repository: repositories[0], Agents: []agents.Access{{Agent: fixer, Until: now}}, More: true, Commits: 2}
	open.Permissions.Pull, open.PullRequests = true, true
	commits := []forge.Commit{{ID: "b", HTMLURL: "https://git.example/maria/one/commit/b"}, {ID: "a"}}
	open.Work = []*work{{Branch: "agents/fixer/x", list: commits[:1]}, {Branch: "y", Pull: &forge.OpenPull{Number: 1, HTMLURL: "https://git.example/maria/one/pulls/1"}}}
	open.describe(commits)
	empty := *open
	empty.Latest = nil
	code := codePage{Repository: open.Repository, Here: "files", Branch: "main", Commit: commits[0], Last: &commits[0], Branches: []version{{"main", "main", true}}, Tags: []version{{"v1", "refs/tags/v1", false}}, MoreBranches: 60}
	folder, file, history, change, missing := code, code, code, code, code
	folder.Folder = &codeFolder{Rows: []row{{Name: "a", Address: "/repositories/1/files/a", Folder: true}, {Name: "b", Size: "1 byte", Address: "/repositories/1/files/b"}}, All: 3}
	file.Path, file.File = "a/b", &codeFile{Lines: []line{{1, "x"}}, Size: "1 byte", Says: "It has one.", Link: "../c", Cut: true, Unseen: true}
	history.Here, history.Path, history.History = "commits", "a", &codeHistory{List: commits, All: 2, Newer: "/repositories/1/commits", Older: "/repositories/1/commits"}
	change.Here, change.Change = "commit", &codeChange{Title: "x", Text: "y", Unseen: true, Cut: true, Files: []changedFile{{side: side{Kind: "new", What: "file", Parts: []piece{{Runs: []run{{"comes", "+x"}}}}}, Title: "a", Address: "/repositories/1/files/a"}}}
	missing.Missing = true
	one := forge.Issue{Number: 3, Title: "x", State: "open", HTMLURL: "https://git.example/maria/one/issues/3", Comments: 1}
	said := talk{Said: []said{{By: "jonas", Does: "wrote", At: now, Lines: 1, Address: "https://git.example/maria/one/issues/3#c", Text: words{Plain: "z", Cut: true}}}, Earlier: 1, Silent: true, Talks: true, Draft: "a", Preview: &words{Plain: "a", Unseen: true}, Wrong: "No.", Closes: true}
	change.History = &codeHistory{List: commits, All: 2}
	all := map[string]string{}
	for name, c := range map[string]content{
		"folder":           {Title: "Files", Person: "maria", Code: &folder},
		"file":             {Title: "b", Person: "maria", Code: &file},
		"commits":          {Title: "Commits", Person: "maria", Code: &history},
		"commit":           {Title: "x", Person: "maria", Code: &change},
		"no such file":     {Title: "No", Person: "maria", Code: &missing},
		"repository":       {Title: "maria/one", Person: "maria", Repository: open},
		"empty repository": {Title: "maria/one", Person: "maria", Repository: &empty},
		"hidden code":      {Title: "maria/one", Person: "maria", Repository: &repositoryPage{Repository: repositories[0]}},
		"issue":            {Title: "x", Person: "maria", Task: &taskPage{codePage: code, Issue: one, Title: "x", Text: words{Plain: "y"}, talk: said}},
		"pull request":     {Title: "x", Person: "maria", Pull: &pullPage{codePage: change, Issue: one, Title: "x", talk: said}},
		"issues":           {Title: "Issues", Person: "maria", Issues: &issuePage{codePage: codePage{Repository: open.Repository, Here: "issues"}, List: []issue{{Issue: one, Title: "x", Agents: []string{"fixer"}, Proposals: 1}}, All: 70, Number: 2}},
		"new issue":        {Title: "A new issue", Person: "maria", Issues: &issuePage{codePage: codePage{Repository: open.Repository, Here: "issues"}, New: true, Problem: "No.", talk: said}},
		"front":            {Front: "https://giteon.example"},
		"repositories":     {Title: "Repositories", Person: "maria", Forge: "https://git.example/", Repositories: repositories, Working: map[int64][]string{1: {"fixer"}}, Skipped: 1, More: true, Waiting: []forge.Waiting{{Number: 1, Title: "x"}}},
		"none":             {Title: "Repositories", Person: "maria", Forge: "https://git.example/"},
		"agents": {Title: "Agents", Person: "maria", Agents: &agentsPage{Days: []int{1}, URL: "https://giteon.example/", Repositories: repositories, Problem: "No.", Key: "key", KeyOf: "fixer",
			List: []agentView{{fixer, []place{in}}}, Others: []guest{{fixer, "jonas", in}}}},
		"message": {Title: "No", Text: "No.", Link: "/", Action: "Back", RequestID: "1", Written: []string{"a"}, Longer: true},
	} {
		var b strings.Builder
		if err := page.Execute(&b, c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		all[name] = b.String()
	}
	return all
}

// Browsers leave out what the policy forbids and say nothing, so a page would only look wrong.
func TestPagesKeepToThePolicy(t *testing.T) {
	allowed := map[string]bool{} // what the policy allows from here
	for _, directive := range strings.Split(ContentSecurityPolicy, "; ") {
		if name, from, _ := strings.Cut(directive, " "); from == "'self'" {
			allowed[name] = true
		} else if from != "'none'" {
			t.Errorf("the policy allows more than Giteon's own files: %s", directive)
		}
	}
	inline := regexp.MustCompile(`(?i)<style|\sstyle\s*=|\son[a-z]+\s*=|<script(?:\s[^>]*)?>[^<]`)
	loads := map[string]*regexp.Regexp{
		"script-src":  regexp.MustCompile(`<script[^>]*\ssrc="([^"]*)"`),
		"style-src":   regexp.MustCompile(`<link rel="stylesheet" href="([^"]*)"`),
		"font-src":    regexp.MustCompile(`<link rel="preload" href="([^"]*)" as="font"|url\("?([^")]*)"?\) format`),
		"img-src":     regexp.MustCompile(`<link rel="icon" href="([^"]*)"|\ssrc(?:set)?="([^"]*\.(?:avif|webp|png|svg)|data:[^"]*|https?:[^"]*)"|image: url\("?([^")]*)"?\)`),
		"form-action": regexp.MustCompile(`<form[^>]*\saction="([^"]*)"`),
	}
	check := func(page string) (wrong []string, used map[string]bool) {
		if found := inline.FindString(page); found != "" {
			wrong = append(wrong, found)
		}
		used = map[string]bool{}
		for directive, load := range loads {
			for _, found := range load.FindAllStringSubmatch(page, -1) {
				used[directive] = true
				address := strings.Join(found[1:], "")
				if !allowed[directive] || !strings.HasPrefix(address, "/") || strings.HasPrefix(address, "//") {
					wrong = append(wrong, directive+" "+address)
				}
			}
		}
		return wrong, used
	}
	all := pages(t)
	all["style.css"] = string(files[addresses["style.css"]].content)
	needed := map[string]bool{}
	for name, page := range all {
		wrong, used := check(page)
		if len(wrong) != 0 {
			t.Errorf("%s has what the policy forbids: %q", name, wrong)
		}
		for directive := range used {
			needed[directive] = true
		}
	}
	for directive := range loads {
		if !needed[directive] {
			t.Errorf("control: nothing needs %s", directive)
		}
	}
	for _, page := range []string{`<p style="color:red">`, `<a onclick="x()">`, `<script>x()</script>`, `<script defer>x()</script>`, `<script src="https://x.example/x.js">`, `<link rel="stylesheet" href="https://x.example/x.css">`,
		`<img src="https://x.example/x">`, `<img src="data:image/png;base64,">`, `<form method="post" action="https://git.example/">`, `@font-face { src: url("https://x.example/x.woff2") format("woff2") }`, `a { background-image: url(data:image/png) }`} {
		if wrong, _ := check(page); len(wrong) == 0 {
			t.Errorf("control: %s would not be noticed", page)
		}
	}
}

// The forge's plain address leads whoever isn't signed in there back to Giteon, so a link to it could go in a circle.
func TestLinksToTheForge(t *testing.T) {
	all := pages(t)
	s := &site{publicURL: "https://git.example/", log: slog.New(slog.DiscardHandler)}
	w := httptest.NewRecorder()
	s.fail(w, httptest.NewRequest("GET", "/", nil), forge.ErrForbidden)
	all["not ready"] = w.Body.String()
	w = httptest.NewRecorder()
	s.signedOut(w, httptest.NewRequest("GET", "/", nil))
	all["signed out"] = w.Body.String()
	for name, page := range all {
		if strings.Contains(page, `href="https://git.example/"`) || !slices.Contains([]string{"front", "message", "agents", "hidden code", "issues", "new issue"}, name) && !strings.Contains(page, `href="https://git.example/`) {
			t.Errorf("%s has a link to the forge's plain address, or none to the forge: %s", name, page)
		}
	}
}

func TestFiles(t *testing.T) {
	get := func(address string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		serveFile(w, httptest.NewRequest("GET", address, nil))
		return w
	}
	named := regexp.MustCompile(`/static/[0-9a-f]{12}/[a-z-]+\.([a-z0-9]+)`)
	kinds := map[string]string{"avif": "image/avif", "css": "text/css; charset=utf-8", "js": "text/javascript; charset=utf-8", "png": "image/png", "svg": "image/svg+xml", "webp": "image/webp", "woff2": "font/woff2"}
	todo := []string{pages(t)["front"]}
	seen := map[string]bool{}
	for len(todo) > 0 {
		for _, found := range named.FindAllStringSubmatch(todo[0], -1) {
			address := found[0]
			if seen[address] {
				continue
			}
			seen[address] = true
			w := get(address)
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != kinds[found[1]] || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
				t.Errorf("%s = %d %v", address, w.Code, w.Header())
			}
			if found[1] == "css" { // it names the fonts
				todo = append(todo, w.Body.String())
			}
			// Under an address that a browser keeps for a year, there must never be anything else.
			if w := get(strings.Replace(address, "/static/", "/static/0", 1)); w.Code != http.StatusNotFound || w.Header().Get("Cache-Control") != "" {
				t.Errorf("%s with another hash = %d %v", address, w.Code, w.Header())
			}
		}
		todo = todo[1:]
	}
	if card := `content="https://giteon.example` + addresses["card.png"] + `"`; !strings.Contains(pages(t)["front"], card) {
		t.Errorf("no whole address for the picture that goes with a link: %s", card) // others can't find it otherwise
	}
	if len(seen) != len(files) {
		t.Errorf("the front page and its style use %d files of %d", len(seen), len(files))
	}
	if bare := regexp.MustCompile(`url\("[^/][^"]*"\)`).Find(files[addresses["style.css"]].content); bare != nil {
		t.Errorf("the style names a file without its address: %s", bare)
	}
}

// People go back and forth between Giteon's pages and the forge's.
func TestForgeHasTheSameColours(t *testing.T) {
	theme, err := os.ReadFile("../../infra/config/forgejo/public/assets/css/theme-forgejo-auto.css")
	if err != nil {
		t.Fatal(err)
	}
	style, err := fs.ReadFile(static, "static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"page", "raised", "line", "edge", "ink", "quiet", "track", "accent", "field"} {
		// For light and dark, in this order. The style has both in one line, and the theme one after the other.
		values := func(css []byte) string {
			var got []string
			for _, found := range regexp.MustCompile(`[ {]--`+name+`: ([^;]+);`).FindAllSubmatch(css, -1) {
				got = append(got, regexp.MustCompile(`#[0-9a-f]{6}\b`).FindAllString(string(found[1]), -1)...)
			}
			return strings.Join(got, " ")
		}
		want := 2
		if name == "field" {
			want = 1
		}
		if here, there := values(style), values(theme); here != there || strings.Count(here, "#") != want {
			t.Errorf("%s: %q here, and %q in the forge", name, here, there)
		}
	}
}

func TestPagesOfAllTogether(t *testing.T) {
	l, now := newLooks(pagesAtOnce, pagesOne), t.Context()
	soon, cancel := context.WithTimeout(now, 50*time.Millisecond)
	defer cancel()
	var ends []func()
	for person := range int64(pagesAtOnce) {
		end, ok := l.begin(now, person)
		if !ok {
			t.Fatalf("no place for person %d", person)
		}
		ends = append(ends, end)
	}
	if _, ok := l.begin(soon, 99); ok {
		t.Errorf("a place for more than %d", pagesAtOnce)
	}
	time.AfterFunc(50*time.Millisecond, ends[0])
	if _, ok := l.begin(now, 99); !ok || len(l.of) != pagesAtOnce {
		t.Errorf("no place after somebody has left, and %d people are counted", len(l.of))
	}
}
