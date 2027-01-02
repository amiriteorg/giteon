//go:build lab

package lab

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// GIT-022: people write issues and comments and close them, and the forge keeps all of it under their names.
func TestIssuePages(t *testing.T) {
	// The owner comes last, so that cleaning up begins with the repository.
	bob, carol, dave, alice := env.newUser(t, "bob"), env.newUser(t, "carol"), env.newUser(t, "dave"), env.newUser(t, "alice")
	repo, dir := env.newRepo(t, alice, "harbor")
	for u, right := range map[*user]string{bob: "write", carol: "read"} {
		env.api(t, alice, "PUT", "/repos/"+repo+"/collaborators/"+u.name, map[string]any{"permission": right}, http.StatusNoContent, nil)
	}
	var made struct{ ID int64 }
	env.api(t, alice, "GET", "/repos/"+repo, nil, http.StatusOK, &made)
	at := fmt.Sprintf("/repositories/%d", made.ID)
	b, c, d := env.giteonBrowser(t, bob), env.giteonBrowser(t, carol), env.giteonBrowser(t, dave)
	nobody := &browser{Client: env.client()}
	plain := func(body string) string {
		return html.UnescapeString(strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")), " "))
	}
	send := func(of *browser, path string, form url.Values) (status int, to, problem string) {
		t.Helper()
		status, to, body := of.visit(t, "POST", env.url(env.giteonHost)+at+path, form)
		if found := regexp.MustCompile(`(?s)role="alert">(.*?)</p>`).FindStringSubmatch(body); found != nil {
			problem = html.UnescapeString(found[1])
		}
		return status, to, problem
	}
	type issue struct {
		Number      int64
		Title, Body string
		State       string
		User        struct{ Login string }
	}
	all := func(kind string) (list []issue) {
		t.Helper()
		env.api(t, alice, "GET", "/repos/"+repo+"/issues?state=all&type="+kind, nil, http.StatusOK, &list)
		return list
	}

	// Carol may only read, and that is enough for an issue.
	wanted := url.Values{"title": {"The light is out"}, "text": {"Since **Monday**,\r\nsays <i>somebody</i>.\r\n\r\n* See [the log](log.txt)"}}
	if status, _, _ := send(d, "/issues", wanted); status != http.StatusNotFound || len(all("issues")) != 0 {
		t.Errorf("somebody else opens an issue = %d", status)
	}
	if status, _, _ := send(nobody, "/issues", wanted); status != http.StatusUnauthorized || len(all("issues")) != 0 {
		t.Errorf("without a session = %d", status)
	}
	status, to, problem := send(c, "/issues", wanted)
	if status != http.StatusSeeOther || to != at+"/tasks/1" {
		t.Fatalf("opening an issue = %d %s %s", status, to, problem)
	}
	// The same form again is the same issue.
	if status, again, problem := send(c, "/issues", wanted); status != http.StatusSeeOther || again != to {
		t.Errorf("sending it twice = %d %s %s", status, again, problem)
	}
	if list := all("issues"); len(list) != 1 || list[0].Title != "The light is out" || list[0].Body != "Since **Monday**,\nsays <i>somebody</i>.\n\n* See [the log](log.txt)" || list[0].User.Login != carol.name {
		t.Errorf("the forge has %+v", list)
	}
	for who, one := range map[string]*browser{"who has opened it": c, "who may write": b} {
		body := one.giteon(t, to, http.StatusOK)
		if !strings.Contains(body, "<strong>Monday</strong>") || !strings.Contains(body, `href="`+at+`/files/log.txt"`) || !strings.Contains(body, at+"/tasks/1/close") || !strings.Contains(plain(body), "#1 by "+carol.name+", ") {
			t.Errorf("the page of %s: %s", who, plain(body))
		}
	}
	if body := d.giteon(t, to, http.StatusNotFound); strings.Contains(body, "The light is out") {
		t.Errorf("somebody else gets: %s", plain(body))
	}

	// A pull request has the same below it.
	env.mustGit(t, bob, dir, "switch", "-q", "-c", "lamp")
	env.commit(t, bob, dir, "lamp.txt", "new\n")
	env.mustGit(t, bob, dir, "push", "-q", "origin", "lamp")
	env.waitForBranch(t, bob, repo, "lamp", strings.TrimSpace(env.mustGit(t, bob, dir, "rev-parse", "HEAD")))
	env.api(t, bob, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": "A new lamp", "head": "lamp", "base": "main"}, http.StatusCreated, nil)
	for path, title := range map[string]string{"/tasks/1": "The light is out", "/pulls/2": "A new lamp"} {
		number := path[len(path)-1:]
		said := func() (list []string) {
			t.Helper()
			var all []struct {
				Body string
				User struct{ Login string }
			}
			env.api(t, alice, "GET", "/repos/"+repo+"/issues/"+number+"/comments", nil, http.StatusOK, &all)
			for _, one := range all {
				list = append(list, one.User.Login+": "+one.Body)
			}
			return list
		}
		if status, _, _ := send(d, path+"/comment", url.Values{"text": {"Hello"}}); status != http.StatusNotFound || len(said()) != 0 {
			t.Errorf("somebody else says something about %s = %d", path, status)
		}
		if status, _, _ := send(nobody, path+"/comment", url.Values{"text": {"Hello"}}); status != http.StatusUnauthorized || len(said()) != 0 {
			t.Errorf("somebody without a session, about %s = %d", path, status)
		}
		if status, _, _ := send(c, path+"/comment", url.Values{"text": {"Is it *wet*?"}, "look": {"yes"}}); status != http.StatusOK || len(said()) != 0 {
			t.Errorf("looking at a comment on %s first = %d, and it has %q", path, status, said())
		}
		if status, to, problem := send(c, path+"/comment", url.Values{"text": {"Is it *wet*?\r\nOr old?"}}); status != http.StatusSeeOther || to != at+path+"#last" {
			t.Errorf("who may read says something about %s = %d %s %s", path, status, to, problem)
		}
		if status, to, problem := send(c, path+"/comment", url.Values{"text": {"Is it *wet*?\r\nOr old?"}}); status != http.StatusSeeOther || to != at+path+"#last" {
			t.Errorf("the same about %s again = %d %s %s", path, status, to, problem)
		}
		if got := said(); len(got) != 1 || got[0] != carol.name+": Is it *wet*?\nOr old?" {
			t.Errorf("the forge has %q below %s", got, path)
		}
		if body := b.giteon(t, at+path, http.StatusOK); !strings.Contains(body, "Is it <em>wet</em>?") || !strings.Contains(plain(body), carol.name+" wrote, ") {
			t.Errorf("the page with the comment: %s", plain(body))
		}

		// As long as Giteon takes a text, the forge does too, and Giteon shows all of it.
		long := strings.Repeat("ü", 16<<10-2) + "!"
		if status, _, problem := send(b, path+"/comment", url.Values{"text": {long}}); status != http.StatusSeeOther || said()[1] != bob.name+": "+long {
			t.Errorf("a long text = %d %s", status, problem)
		}
		if body := b.giteon(t, at+path, http.StatusOK); !strings.Contains(body, long) || strings.Contains(body, "This is only the beginning") {
			t.Errorf("the page doesn't have all of a long text: %.3000s", plain(body))
		}

		state := func() string {
			t.Helper()
			var now issue
			env.api(t, alice, "GET", "/repos/"+repo+"/issues/"+number, nil, http.StatusOK, &now)
			return now.State
		}
		lists := func(closed string) bool {
			t.Helper()
			list := at + map[string]string{"1": "/issues", "2": "/pulls"}[number]
			return strings.Contains(c.giteon(t, list+closed, http.StatusOK), `href="`+at+path+`">`+title)
		}
		if !lists("") || lists("?state=closed") {
			t.Errorf("the lists are wrong about %s, which is open", path)
		}
		if status, _, _ := send(d, path+"/close", nil); status != http.StatusNotFound || state() != "open" {
			t.Errorf("somebody else closes %s = %d", path, status)
		}
		// The same form again is the same comment, until something else happens there.
		done := func(after string, want int) {
			t.Helper()
			status, _, problem := send(b, path+"/comment", url.Values{"text": {"Done."}})
			n := 0
			for _, one := range said() {
				if one == bob.name+": Done." {
					n++
				}
			}
			if status != http.StatusSeeOther || n != want {
				t.Errorf("saying the same about %s after %s = %d %s, and it is there %d times", path, after, status, problem, n)
			}
		}
		done("nothing", 1)
		done("itself", 1)
		times := 1
		if number == "2" {
			env.api(t, carol, "POST", "/repos/"+repo+"/pulls/2/reviews", map[string]any{"event": "COMMENT", "body": "Not yet."}, http.StatusOK, nil)
			times++
			done("a review", times)
			done("itself", times)
		}
		if status, _, _ := send(b, map[string]string{"1": "/pulls/1", "2": "/tasks/2"}[number]+"/close", nil); status != http.StatusNotFound || state() != "open" {
			t.Errorf("closing %s at the address of the other kind = %d, and it is %s", path, status, state())
		}
		if status, _, problem := send(b, path+"/close", nil); status != http.StatusSeeOther || state() != "closed" {
			t.Errorf("who may write closes %s = %d %s", path, status, problem)
		}
		if lists("") || !lists("?state=closed") {
			t.Errorf("the lists are wrong about %s, which is closed", path)
		}
		if status, _, problem := send(b, path+"/reopen", nil); number == "1" && (status != http.StatusSeeOther || state() != "open") || number == "2" && (status < 400 || state() != "closed") {
			t.Errorf("who may write opens %s again = %d %s", path, status, problem)
		}
		if number == "2" { // only in the forge, which looks at its branches then
			env.api(t, bob, "PATCH", "/repos/"+repo+"/issues/2", map[string]any{"state": "open"}, http.StatusCreated, nil)
		}
		done("closing and opening it", times+1)
		// Carol has opened the issue, and not the pull request.
		if status, _, problem := send(c, path+"/close", nil); number == "1" && (status != http.StatusSeeOther || state() != "closed") ||
			number == "2" && (status != http.StatusUnprocessableEntity || !strings.HasPrefix(problem, "The forge doesn't let you do that here.") || state() != "open") {
			t.Errorf("who may read closes %s = %d %s", path, status, problem)
		}
	}

	// The forge keeps as much of a title as Giteon takes, in every language.
	title := strings.Repeat("灯", 84) + "é."
	if status, to, problem := send(c, "/issues", url.Values{"title": {title}, "text": {"Later"}}); status != http.StatusSeeOther || to != at+"/tasks/3" || all("issues")[0].Title != title {
		t.Errorf("a long title = %d %s %s", status, to, problem)
	}
	if status, _, _ := send(c, "/issues", url.Values{"title": {title + "!"}}); status != http.StatusUnprocessableEntity || len(all("issues")) != 2 {
		t.Errorf("control: a longer title = %d", status)
	}

	// A new repository has no commits yet, and can have issues. If somebody turns them off, there is nowhere to write one.
	var empty struct{ ID int64 }
	env.api(t, alice, "POST", "/user/repos", map[string]any{"name": "shore", "private": true}, http.StatusCreated, &empty)
	first := env.giteonBrowser(t, alice)
	list := fmt.Sprintf("/repositories/%d/issues", empty.ID)
	form := `href="` + list + `/new"`
	if body := first.giteon(t, list, http.StatusOK); !strings.Contains(body, form) {
		t.Errorf("without commits, the list is: %s", plain(body))
	}
	if status, to, _ := first.visit(t, "POST", env.url(env.giteonHost)+list, wanted); status != http.StatusSeeOther || to != strings.TrimSuffix(list, "issues")+"tasks/1" {
		t.Errorf("an issue in a repository without commits = %d %s", status, to)
	}
	if body := first.giteon(t, list, http.StatusOK); !strings.Contains(body, "The light is out") {
		t.Errorf("with the first issue, the list is: %s", plain(body))
	}
	env.api(t, alice, "PATCH", "/repos/"+alice.name+"/shore", map[string]any{"has_issues": false}, http.StatusOK, nil)
	if body := first.giteon(t, list, http.StatusOK); strings.Contains(body, form) || strings.Contains(body, "The light is out") {
		t.Errorf("after turning them off, the list is: %s", plain(body))
	}
	first.giteon(t, list+"/new", http.StatusNotFound)
	if status, _, _ := first.visit(t, "POST", env.url(env.giteonHost)+list, wanted); status != http.StatusNotFound {
		t.Errorf("an issue then = %d", status)
	}

	env.api(t, alice, "PATCH", "/repos/"+repo, map[string]any{"archived": true}, http.StatusOK, nil)
	for _, path := range []string{"/tasks/1/comment", "/tasks/1/reopen", "/pulls/2/close", "/issues"} {
		if status, _, problem := send(b, path, url.Values{"text": {"Hello"}, "title": {"Hello"}}); status != http.StatusUnprocessableEntity || !strings.Contains(problem, "archived") {
			t.Errorf("%s in an archived repository = %d %s", path, status, problem)
		}
	}
	if list := append(all("issues"), all("pulls")...); len(list) != 3 || list[0].State != "open" || list[1].State != "closed" || list[2].State != "open" {
		t.Errorf("then the forge has %+v", list)
	}
}
