package main

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/apitest"
	"github.com/amiriteorg/giteon/internal/gateway"
)

// working is an agent of Alice that may work in the repositories 1 and 2 of a server with Git.
type working struct {
	*server
	alice             *http.Client
	id, key, token    string // the lease is for repository 1
	bare, other, head string // where the repositories are, and the commit in them
	list, pack        string // the two parts of a push that makes agents/worker/new
}

func newWorking(t *testing.T) *working {
	t.Helper()
	w := &working{server: newServer(t)}
	root, _ := w.serveGit(t)
	w.alice = w.signIn(t, alice)
	w.id, w.key = w.newAgent(t, w.alice, "worker")
	for _, repository := range []string{"1", "2"} {
		w.call(t, w.alice, "PUT", "/api/v1/repos/"+repository+"/agents/"+w.id, in(time.Hour), 200, apitest.Access)
	}
	w.token, _ = w.lease(t, w.key, 1)
	w.bare, w.other = filepath.Join(root, "owner/repo-1.git"), filepath.Join(root, "owner/repo-2.git")
	w.head = git(t, w.bare, nil, "rev-parse", "main")
	git(t, w.other, nil, "fetch", "-q", w.bare, "main")                                                           // so that the same push works there
	pack, err := exec.CommandContext(t.Context(), "git", "-C", w.bare, "pack-objects", "--stdout", "-q").Output() // without any object
	if err != nil {
		t.Fatal(err)
	}
	w.list, w.pack = w.commands("refs/heads/agents/worker/new"), string(pack)
	return w
}

// hurried serves with a limit of one second for ordinary requests, instead of thirty.
func hurried(t *testing.T, h http.Handler) (address string) {
	s := httptest.NewUnstartedServer(h)
	s.Config.ReadTimeout, s.Config.WriteTimeout = time.Second, time.Second
	s.Start()
	t.Cleanup(s.Close)
	return s.URL
}

func (w *working) limited(t *testing.T, limits gateway.Limits) (address string) {
	return hurried(t, w.gateway(limits))
}

func (w *working) gateway(limits gateway.Limits) http.Handler {
	return gateway.Handler(w.agents, limits, slog.New(slog.NewJSONHandler(w.log, nil)))
}

// noticing tells stands when a request has been read as far as sent, and somebody waits for more of it. Before that,
// Giteon may not have looked at the lease and the repository yet.
func noticing(next http.Handler, sent int, stands chan<- struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &noticed{r.Body, sent, stands}
		next.ServeHTTP(w, r)
	})
}

type noticed struct {
	io.ReadCloser
	left   int
	stands chan<- struct{}
}

func (n *noticed) Read(b []byte) (int, error) {
	if n.left == 0 {
		n.left = -1 // only once
		n.stands <- struct{}{}
	}
	read, err := n.ReadCloser.Read(b)
	if n.left > 0 {
		n.left -= read
	}
	return read, err
}

func allStand(t *testing.T, transfers int, stands <-chan struct{}) {
	t.Helper()
	for n := range transfers {
		select {
		case <-stands:
		case <-time.After(20 * time.Second):
			t.Fatalf("only %d of %d transfers have begun", n, transfers)
		}
	}
}

// commands is the list with which a push begins, to make these refs.
func (w *working) commands(refs ...string) (list string) {
	capabilities := "\x00report-status"
	for _, ref := range refs {
		command := strings.Repeat("0", 40) + " " + w.head + " " + ref + capabilities
		list += fmt.Sprintf("%04x%s", len(command)+4, command)
		capabilities = ""
	}
	return list + "0000"
}

func (w *working) refs(t *testing.T, bare string) string {
	t.Helper()
	return git(t, bare, nil, "for-each-ref", "--format=%(refname)")
}

type outcome struct {
	status int
	answer string
	err    error
	took   time.Duration
}

// send posts what body gives, however long that takes.
func send(t *testing.T, method, address, token string, length int64, body io.Reader) outcome {
	t.Helper()
	return sendOver(t, &http.Transport{DisableKeepAlives: true}, method, address, token, length, body)
}

func sendOver(t *testing.T, connections *http.Transport, method, address, token string, length int64, body io.Reader) outcome {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, address, body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = length
	req.Header.Set("Content-Type", "application/x-"+path.Base(req.URL.Path)+"-request")
	req.Header.Set("Authorization", "Bearer "+token)
	began := time.Now()
	res, err := connections.RoundTrip(req)
	if err != nil {
		return outcome{err: err, took: time.Since(began)}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	return outcome{res.StatusCode, string(raw), err, time.Since(began)}
}

// await is for transfers that would go on for a minute or an hour if Giteon didn't end them.
func await(t *testing.T, done <-chan outcome) outcome {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(20 * time.Second):
		t.Fatal("the transfer goes on")
		return outcome{}
	}
}

// slowly gives a text in some parts, with a pause after each.
func slowly(text string, parts int, pause time.Duration) io.Reader {
	r, w := io.Pipe()
	go func() {
		for part := range slices.Chunk([]byte(text), len(text)/parts+1) {
			if _, err := w.Write(part); err != nil {
				return
			}
			time.Sleep(pause)
		}
		_ = w.Close()
	}()
	return r
}

const push, fetch = "/git/1.git/git-receive-pack", "/git/1.git/git-upload-pack"

// Giteon doesn't offer push options, but somebody can send them anyway.
func TestPushOptions(t *testing.T) {
	w := newWorking(t)
	const ref = "refs/heads/agents/worker/options"
	command := strings.Repeat("0", 40) + " " + w.head + " " + ref
	for _, tc := range []struct{ name, body, want string }{
		{"asked for", list("report-status push-options", command) + "000cci.skip0000" + w.pack, "ng " + ref + " push options are not allowed here"},
		{"control", list("report-status", command) + w.pack, "ok " + ref},
	} {
		if got := send(t, "POST", w.plain(t)+push, w.token, -1, strings.NewReader(tc.body)); got.status != 200 || !strings.Contains(got.answer, tc.want) {
			t.Errorf("%s: %+v, want %q", tc.name, got, tc.want)
		}
		if there := strings.Contains(w.refs(t, w.bare), ref); there != (tc.name == "control") {
			t.Errorf("%s: the branch is there: %v", tc.name, there)
		}
	}
}

// giteond gives every request 30 seconds. A large repository over a slow line needs more, as long as something moves.
func TestSlowTransfer(t *testing.T) {
	w := newWorking(t)
	address, body := hurried(t, w.giteond), w.list+w.pack
	if got := send(t, "POST", address+push, w.token, -1, slowly(body, 4, 600*time.Millisecond)); got.err != nil || got.status != 200 || !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
		t.Errorf("the slow push = %+v", got)
	}
	if got := git(t, w.bare, nil, "rev-parse", "refs/heads/agents/worker/new"); got != w.head {
		t.Errorf("the branch is at %s", got)
	}
	// Somebody whose push is refused gets to know why, also after a long time.
	body = w.commands("refs/heads/main") + w.pack
	if got := send(t, "POST", address+push, w.token, -1, slowly(body, 4, 600*time.Millisecond)); got.err != nil || got.status != 200 || !strings.Contains(got.answer, "ng refs/heads/main this agent may only change") {
		t.Errorf("the slow and refused push = %+v", got)
	}
	if got := send(t, "POST", address+"/api/v1/leases", w.key, -1, slowly(body, 4, 600*time.Millisecond)); got.err == nil && got.status < 400 {
		t.Errorf("control: another slow request = %+v", got)
	}
}

// A client decides when it sends the list of refs. Nothing that has changed until then may be missed.
func TestHeldPush(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, w *working)
		status int
		answer string
	}{
		"control": {func(*testing.T, *working) {}, 200, "ok refs/heads/agents/worker/new"},
		"a new key": {func(t *testing.T, w *working) {
			w.call(t, w.alice, "POST", "/api/v1/agents/"+w.id+"/key", "", 200, apitest.Key)
		}, 401, "not valid"},
		"the agent is removed": {func(t *testing.T, w *working) { w.call(t, w.alice, "DELETE", "/api/v1/agents/"+w.id, "", 204, "") }, 401, "not valid"},
		"its owner may only read": {func(_ *testing.T, w *working) {
			w.forge.set(func() { w.forge.members[1] = []int64{bob, alice} })
		}, 403, "owner may not write"},
		"it is the default branch now": {func(_ *testing.T, w *working) {
			w.forge.set(func() { w.forge.main[1] = "agents/worker/new" })
		}, 200, "ng refs/heads/agents/worker/new this is the repository's default branch"},
		"another repository has got the name": {func(_ *testing.T, w *working) {
			w.forge.set(func() { w.forge.names[1], w.forge.names[2] = "moved", "repo-1" })
		}, 200, "ok refs/heads/agents/worker/new"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorking(t)
			address := hurried(t, w.giteond)
			r, in := io.Pipe()
			done := make(chan outcome)
			go func() { done <- send(t, "POST", address+push, w.token, -1, r) }()
			_, _ = io.WriteString(in, w.list[:20])
			time.Sleep(200 * time.Millisecond) // the first check is over
			tc.change(t, w)
			_, _ = io.WriteString(in, w.list[20:]+w.pack)
			_ = in.Close()
			got := <-done
			if got.err != nil || got.status != tc.status || !strings.Contains(got.answer, tc.answer) {
				t.Errorf("= %+v, want %d with %q", got, tc.status, tc.answer)
			}
			if made := strings.Contains(w.refs(t, w.bare), "agents/worker/new"); made != strings.HasPrefix(tc.answer, "ok") {
				t.Errorf("the branch was made: %v", made)
			}
			if got := w.refs(t, w.other); strings.Contains(got, "agents/worker/new") {
				t.Errorf("the push went to another repository: %s", got)
			}
		})
	}
}

// Nor may a transfer go on for long after the access has ended.
func TestTransferEndsWithAccess(t *testing.T) {
	away := func(_ *testing.T, w *working) {
		w.forge.set(func() {
			w.forge.refuse = func(call string) bool { return call == "GET /api/v1/repositories/1" }
		})
	}
	for name, tc := range map[string]struct {
		change func(t *testing.T, w *working)
		status int // 0: it goes on
		reason string
	}{
		"control": {func(*testing.T, *working) {}, 0, ""},
		"control: the forge's API doesn't answer": {away, 0, ""},
		"a new key": {func(t *testing.T, w *working) {
			w.call(t, w.alice, "POST", "/api/v1/agents/"+w.id+"/key", "", 200, apitest.Key)
		}, 401, "not valid"},
		"its owner's account is locked": {func(_ *testing.T, w *working) {
			w.forge.set(func() { w.forge.locked = alice })
		}, 403, "owner may not write"},
		"its owner has withdrawn their consent": {func(_ *testing.T, w *working) { w.forge.withdraw(alice) }, 403, "owner has to sign in"},
		"the lease runs out": {func(t *testing.T, w *working) {
			w.exec(t, "UPDATE leases SET expires_at = now()")
		}, 401, "not valid"},
		"the repository is renamed": {func(_ *testing.T, w *working) {
			w.forge.set(func() { w.forge.names[1] = "moved" })
		}, 409, "another name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorking(t)
			handler := w.gateway(gateway.Limits{Idle: time.Minute, Again: 30 * time.Millisecond, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 9})
			stands := make(chan struct{}, 9)
			begin := func(part string, done chan<- outcome) *io.PipeWriter {
				r, in := io.Pipe()
				address := hurried(t, noticing(handler, len(part), stands))
				go func() { done <- send(t, "POST", address+push, w.token, -1, r) }()
				_, _ = io.WriteString(in, part)
				return in
			}

			// A push whose objects come later, and a fetch whose answer takes a while.
			pushed, fetched, release := make(chan outcome, 1), make(chan outcome, 1), make(chan struct{})
			// Two more pushes stand still before that: in the list, and after Giteon has refused them.
			early, main := make(chan outcome, 2), w.commands("refs/heads/main")
			for _, part := range []string{w.list[:20], main + w.pack[:5]} {
				defer begin(part, early).Close()
			}
			serve := w.forge.git
			w.forge.set(func() {
				w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
					if !strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
						serve(rw, r)
						return
					}
					rw.Header().Set("Content-Type", "application/x-git-upload-pack-result")
					_, _ = io.WriteString(rw, "first")
					_ = http.NewResponseController(rw).Flush()
					stands <- struct{}{}
					select {
					case <-release:
						_, _ = io.WriteString(rw, " last")
					case <-r.Context().Done():
					}
				}
			})
			in, address := begin(w.list+w.pack[:5], pushed), hurried(t, handler)
			go func() { fetched <- send(t, "POST", address+fetch, w.token, 4, strings.NewReader("0000")) }()
			allStand(t, 4, stands)
			if len(pushed)+len(fetched)+len(early) != 0 {
				t.Fatal("control: a transfer has ended before anything has changed")
			}
			tc.change(t, w)
			if tc.status == 0 {
				time.Sleep(200 * time.Millisecond)
				_, _ = io.WriteString(in, w.pack[5:])
				_ = in.Close()
				close(release)
			}
			got := await(t, pushed) // otherwise nothing more comes, and it must end nevertheless
			if tc.status == 0 {
				if got.err != nil || got.status != 200 || !strings.Contains(got.answer, "ok refs/heads/agents/worker/new") {
					t.Errorf("the push = %+v", got)
				}
			} else if got.err != nil || got.status != tc.status || !strings.Contains(got.answer, tc.reason) {
				t.Errorf("the push = %+v, want %d with %q", got, tc.status, tc.reason)
			}
			for range 2 {
				if tc.status == 0 {
					if len(early) != 0 {
						t.Errorf("a push that stands still has ended: %+v", <-early)
					}
				} else if got := await(t, early); got.err != nil || got.status != tc.status || !strings.Contains(got.answer, tc.reason) {
					t.Errorf("a push that has only begun = %+v, want %d with %q", got, tc.status, tc.reason)
				}
			}
			if made := strings.Contains(w.refs(t, w.bare), "agents/worker/new"); made != (tc.status == 0) {
				t.Errorf("the branch was made: %v", made)
			}
			got = await(t, fetched)
			if complete := got.err == nil && got.answer == "first last"; complete != (tc.status == 0) || !strings.HasPrefix(got.answer, "first") {
				t.Errorf("the fetch = %+v", got)
			}
		})
	}
}

// A proxy sends the requests of many people through one connection. If Giteon ends a transfer there, the others go on.
func TestOthersOnTheSameConnection(t *testing.T) {
	t.Parallel()
	w := newWorking(t)
	stands := make(chan struct{}, 1)
	w.forge.set(func() {
		w.forge.git = func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			stands <- struct{}{}
			<-r.Context().Done()
		}
	})
	address, err := url.Parse(w.URL)
	if err != nil {
		t.Fatal(err)
	}
	unfinished, in := io.Pipe()
	defer in.Close()
	go func() { _, _ = io.WriteString(in, w.list+w.pack) }()
	for name, tc := range map[string]struct {
		method, path string
		body         io.Reader
		same         bool // connection afterwards
	}{
		"the list":                    {"GET", "/git/1.git/info/refs?service=git-receive-pack", nil, true},
		"a fetch":                     {"POST", fetch, strings.NewReader("0000"), true},
		"a push":                      {"POST", push, strings.NewReader(w.list + w.pack), true},
		"a push that is still coming": {"POST", push, unfinished, false},
	} {
		t.Run(name, func(t *testing.T) {
			plain, one := hurried(t, w.giteond), &http.Transport{MaxConnsPerHost: 1}
			defer one.CloseIdleConnections()
			ask := func(method, path string, body io.Reader, change func(*http.Request)) (status int, same bool) {
				t.Helper()
				req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { same = i.Reused }}), method, plain+path, body)
				if err != nil {
					t.Fatal(err)
				}
				change(req)
				res, err := one.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				_, _ = io.Copy(io.Discard, res.Body)
				return res.StatusCode, same
			}
			person := func(r *http.Request) {
				for _, c := range w.alice.Jar.Cookies(address) {
					r.AddCookie(c)
				}
			}
			if status, _ := ask("GET", "/api/v1/me", nil, person); status != 200 {
				t.Fatalf("before = %d", status)
			}
			w.token, _ = w.lease(t, w.key, 1)
			w.exec(t, "UPDATE leases SET expires_at = now() + interval '1 second'")
			if status, same := ask(tc.method, tc.path, tc.body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+w.token) }); status != 401 || !same {
				t.Errorf("the transfer = %d, on the same connection: %v", status, same)
			}
			if tc.same {
				allStand(t, 1, stands) // otherwise it ended before the forge had anything to do with it
			}
			for range 3 {
				if status, same := ask("GET", "/api/v1/me", nil, person); status != 200 || same != tc.same {
					t.Errorf("somebody else = %d, on the same connection: %v, want %v", status, same, tc.same)
				}
				tc.same = true
			}
		})
	}
}

// The forge answers and doesn't read everything. Then net/http reads the rest before it sends the header, and waits for the next request.
// If the access ends while the last of the answer goes out, only closing the connection keeps it from others.
func TestTheAccessEndsWithTheAnswer(t *testing.T) {
	w := newWorking(t)
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, _ *http.Request) {
			_ = http.NewResponseController(rw).EnableFullDuplex() // so that it doesn't read the rest itself
			rw.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			rw.Header().Set("Content-Length", "6")
			_, _ = io.WriteString(rw, "answer")
		}
	})
	address, err := url.Parse(w.URL)
	if err != nil {
		t.Fatal(err)
	}
	for name, over := range map[string]bool{"it ends later": false, "it ends then": true} {
		t.Run(name, func(t *testing.T) {
			plain := hurried(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Path == fetch {
					r.Body = &stuck{ReadCloser: r.Body, over: r.Context().Done()}
					rw = &lingering{rw, func() {
						if over {
							time.Sleep(1500 * time.Millisecond)
						}
					}}
				}
				w.giteond.ServeHTTP(rw, r)
			}))
			one := &http.Transport{MaxConnsPerHost: 1}
			defer one.CloseIdleConnections()
			ask := func(method, path string, body io.Reader, change func(*http.Request)) (status int, answer string, same bool, err error) {
				t.Helper()
				req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { same = i.Reused }}), method, plain+path, body)
				if err != nil {
					t.Fatal(err)
				}
				change(req)
				res, err := one.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				all, err := io.ReadAll(res.Body)
				return res.StatusCode, string(all), same, err
			}
			w.token, _ = w.lease(t, w.key, 1)
			if over {
				w.exec(t, "UPDATE leases SET expires_at = now() + interval '1 second'")
			}
			status, answer, _, err := ask("POST", fetch, strings.NewReader("0000more"), func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+w.token) })
			if status != 200 || answer != "answer" || (err != nil) != over {
				t.Errorf("the fetch = %d %q, %v", status, answer, err)
			}
			for n := range 3 {
				status, _, same, _ := ask("GET", "/api/v1/me", nil, func(r *http.Request) {
					for _, c := range w.alice.Jar.Cookies(address) {
						r.AddCookie(c)
					}
				})
				if status != 200 || same != (n > 0 || !over) {
					t.Errorf("somebody else = %d, on the same connection: %v", status, same)
				}
			}
		})
	}
}

// stuck gives Giteon the first four bytes, and lets it wait for more. net/http doesn't read through this.
type stuck struct {
	io.ReadCloser
	begun bool
	over  <-chan struct{}
}

func (s *stuck) Read(b []byte) (int, error) {
	if s.begun {
		<-s.over
		return 0, io.ErrUnexpectedEOF
	}
	s.begun = true
	return io.ReadFull(s.ReadCloser, b[:4])
}

// lingering takes its time after each part of an answer.
type lingering struct {
	http.ResponseWriter
	wait func()
}

func (l *lingering) Unwrap() http.ResponseWriter { return l.ResponseWriter }

func (l *lingering) Write(b []byte) (int, error) {
	n, err := l.ResponseWriter.Write(b)
	_ = http.NewResponseController(l.ResponseWriter).Flush()
	l.wait()
	return n, err
}

func TestTransferLimits(t *testing.T) {
	w := newWorking(t)
	all := w.list + w.pack
	want := "0032want " + w.head + "\n00000009done\n"
	usual := gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: int64(len(want)), Pushed: int64(len(all)), Most: 9, Turns: 9}
	for name, tc := range map[string]struct {
		path, body string
		less       gateway.Limits
		answer     string
	}{
		"push":  {push, all, gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: 1 << 20, Pushed: int64(len(all)) - 1, Most: 9, Turns: 9}, "ok refs/heads/agents/worker/new"},
		"fetch": {fetch, want, gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: int64(len(want)) - 1, Pushed: 1 << 20, Most: 9, Turns: 9}, "PACK"},
	} {
		before := w.refs(t, w.bare)
		for _, length := range []int64{int64(len(tc.body)), -1} { // the client may say it before
			if got := send(t, "POST", w.limited(t, tc.less)+tc.path, w.token, length, strings.NewReader(tc.body)); got.status != 413 || !strings.Contains(got.answer, "more than Giteon takes") {
				t.Errorf("a %s that is too large = %+v", name, got)
			}
			if refs := w.refs(t, w.bare); refs != before {
				t.Errorf("something was changed: %s", refs)
			}
		}
		if got := send(t, "POST", w.limited(t, usual)+tc.path, w.token, -1, strings.NewReader(tc.body)); got.status != 200 || !strings.Contains(got.answer, tc.answer) {
			t.Errorf("control: a %s that is just small enough = %+v", name, got)
		}
	}
	if got := send(t, "GET", w.limited(t, usual)+"/git/1.git/info/refs?service=git-upload-pack", w.token, 4, strings.NewReader("0000")); got.status != 400 {
		t.Errorf("a list with content = %+v", got)
	}

	// Nothing comes any more, although the client has said how much it would be.
	stuck := usual
	stuck.Idle = 300 * time.Millisecond
	address := w.limited(t, stuck)
	for name, tc := range map[string]struct {
		path, body string
		status     int
	}{
		"a push within its list":    {push, w.list[:20], 408},
		"a push within its objects": {push, w.list + w.pack[:5], 408},
		"a refused push":            {push, w.commands("refs/heads/main"), 408},
		"a fetch":                   {fetch, want[:20], 408},
	} {
		r, in := io.Pipe()
		go func() { _, _ = io.WriteString(in, tc.body) }()
		done := make(chan outcome, 1)
		go func() { done <- send(t, "POST", address+tc.path, w.token, int64(len(all)), r) }()
		if got := await(t, done); got.status != tc.status || got.took < stuck.Idle {
			t.Errorf("%s that stops = %+v, want %d", name, got, tc.status)
		}
		_ = in.Close()
	}

	// Something always comes, but the lease has an end.
	large := usual
	large.Pushed = 1 << 20
	address = w.limited(t, large)
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"within its list": {w.list[:20], 401}, "within its objects": {w.list + w.pack[:5], 401}, "a refused one": {w.commands("refs/heads/main"), 401},
	} {
		token, _ := w.lease(t, w.key, 1)
		w.exec(t, "UPDATE leases SET expires_at = now() + interval '1 second'")
		r, in := io.Pipe()
		go func() {
			_, err := io.WriteString(in, tc.body)
			for err == nil {
				time.Sleep(10 * time.Millisecond)
				_, err = io.WriteString(in, "0")
			}
		}()
		done := make(chan outcome, 1)
		go func() { done <- send(t, "POST", address+push, token, -1, r) }()
		if got := await(t, done); got.took < 500*time.Millisecond || got.status != tc.status {
			t.Errorf("a push that never ends, %s = %+v, want %d", name, got, tc.status)
		}
		_ = r.Close()
	}
	token, _ := w.lease(t, w.key, 1)
	w.exec(t, "UPDATE leases SET expires_at = now() + interval '1 second'")
	w.forge.set(func() {
		w.forge.git = func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			for r.Context().Err() == nil {
				_, _ = io.WriteString(rw, "more")
				_ = http.NewResponseController(rw).Flush()
				time.Sleep(10 * time.Millisecond)
			}
		}
	})
	done := make(chan outcome, 1)
	go func() { done <- send(t, "POST", address+fetch, token, -1, strings.NewReader("0000")) }()
	if got := await(t, done); got.err == nil || !strings.HasPrefix(got.answer, "more") || got.took < 500*time.Millisecond {
		t.Errorf("a fetch that never ends = %+v", got)
	}
	if refs := w.refs(t, w.bare); strings.Count(refs, "agents/worker") != 1 {
		t.Errorf("only the control was complete: %s", refs)
	}
}

// Transfers that wait need memory, so nobody may have any number of them. That must not hold up other people.
func TestTransfersAtOnce(t *testing.T) {
	w := newWorking(t)
	b := w.signIn(t, bob)
	w.forge.set(func() { w.forge.members[1] = []int64{alice, bob} })
	id, key := w.newAgent(t, b, "bobs-agent")
	w.forge.set(func() { w.forge.members[1] = []int64{bob, alice} })
	w.call(t, b, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 200, apitest.Access)
	bobs, _ := w.lease(t, key, 1)
	w.forge.set(func() { w.forge.members[1] = []int64{alice, bob} })
	second, secondKey := w.newAgent(t, w.alice, "second")
	w.call(t, w.alice, "PUT", "/api/v1/repos/2/agents/"+second, in(time.Hour), 200, apitest.Access)
	other, _ := w.lease(t, secondKey, 2)

	handler, stands := w.gateway(gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: 1 << 20, Pushed: 1 << 20, Most: 2, Turns: 9}), make(chan struct{}, 2)
	address, held := hurried(t, handler), hurried(t, noticing(handler, 20, stands))
	list := func(repository int, token string) int {
		t.Helper()
		return send(t, "GET", fmt.Sprintf("%s/git/%d.git/info/refs?service=git-upload-pack", address, repository), token, 0, nil).status
	}
	var ends []*io.PipeWriter
	done := make(chan outcome, 2)
	for range 2 {
		r, in := io.Pipe()
		ends = append(ends, in)
		go func() { done <- send(t, "POST", held+push, w.token, -1, r) }()
		_, _ = io.WriteString(in, w.list[:20])
	}
	allStand(t, 2, stands)
	if len(done) != 0 {
		t.Fatalf("control: two at once are allowed, but one = %+v", <-done)
	}
	w.forge.set(func() { w.forge.members[1] = []int64{bob, alice} })
	if status := list(1, bobs); status != 200 {
		t.Errorf("an agent of somebody else = %d", status)
	}
	w.forge.set(func() { w.forge.members[1] = []int64{alice, bob} })
	for name, status := range map[string]int{"the third": list(1, w.token), "another agent of the same person": list(2, other)} {
		if status != 429 {
			t.Errorf("%s = %d", name, status)
		}
	}
	req, _ := http.NewRequestWithContext(t.Context(), "GET", address+"/git/1.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Bearer "+w.token)
	if res, err := http.DefaultClient.Do(req); err != nil {
		t.Error(err)
	} else if res.Body.Close(); res.StatusCode != 429 || res.Header.Get("Retry-After") != "10" {
		t.Errorf("Git isn't told to wait: %d %v", res.StatusCode, res.Header)
	}
	for _, in := range ends {
		_ = in.Close()
		await(t, done)
	}
	for n := range 5 { // each gives its place back
		if status := list(1, w.token); status != 200 {
			t.Errorf("list %d after the others have ended = %d", n, status)
		}
		if got := send(t, "POST", address+fetch, w.token, -1, strings.NewReader("0032want "+w.head+"\n00000009done\n")); got.status != 200 {
			t.Errorf("fetch %d after the others have ended = %+v", n, got)
		}
		if got := send(t, "POST", address+push, w.token, -1, strings.NewReader(w.commands(fmt.Sprintf("refs/heads/agents/worker/%d", n))+w.pack)); !strings.Contains(got.answer, "ok refs/heads/agents/worker") {
			t.Errorf("push %d after the others have ended = %+v", n, got)
		}
	}
}

// Somebody starts all their agents in the same moment. Git gives up when it is refused, so they wait in line.
func TestTransfersWaitInLine(t *testing.T) {
	w := newWorking(t)
	usual := gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: 1 << 20, Pushed: 1 << 20, Most: 2, Line: 3, Wait: time.Minute, Turns: 9}
	// hold begins two pushes that don't end by themselves.
	hold := func(t *testing.T, handler http.Handler) (finish func()) {
		const n = 2
		stands := make(chan struct{}, n)
		held, done, ends := hurried(t, noticing(handler, 20, stands)), make(chan outcome, n), []*io.PipeWriter{}
		for range n {
			r, in := io.Pipe()
			ends = append(ends, in)
			t.Cleanup(func() { _ = in.Close() })
			go func() { done <- send(t, "POST", held+push, w.token, -1, r) }()
			go func() { _, _ = io.WriteString(in, w.list[:20]) }()
		}
		allStand(t, n, stands)
		return func() {
			for _, in := range ends {
				_ = in.Close()
			}
			for range n {
				await(t, done)
			}
		}
	}
	list := func(address string) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			done <- send(t, "GET", address+"/git/1.git/info/refs?service=git-upload-pack", w.token, 0, nil)
		}()
		return done
	}
	still := func(t *testing.T, length time.Duration, all []chan outcome) {
		t.Helper()
		time.Sleep(length)
		for _, one := range all {
			if len(one) != 0 {
				t.Errorf("one doesn't wait: %+v", <-one)
			}
		}
	}

	t.Run("they go on when others have ended", func(t *testing.T) {
		handler := w.gateway(usual)
		address, finish := hurried(t, handler), hold(t, handler)
		waiting := []chan outcome{list(address), list(address), make(chan outcome, 1)}
		go func() {
			waiting[2] <- send(t, "POST", address+fetch, w.token, -1, strings.NewReader("0032want "+w.head+"\n00000009done\n"))
		}()
		still(t, 1500*time.Millisecond, waiting) // an ordinary request ends after a second
		if got := <-list(address); got.status != 429 {
			t.Errorf("one more than the line can take = %+v", got)
		}
		finish()
		for _, one := range waiting {
			if got := <-one; got.status != 200 {
				t.Errorf("one that has waited = %+v", got)
			}
		}
		if got := <-list(address); got.status != 200 {
			t.Errorf("one afterwards = %+v", got)
		}
	})
	t.Run("one that asks before it sends its content", func(t *testing.T) {
		handler := w.gateway(usual)
		address, finish := hurried(t, handler), hold(t, handler)
		conn, err := net.Dial("tcp", strings.TrimPrefix(address, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		want := "0032want " + w.head + "\n00000009done\n"
		_, _ = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", fetch, w.token, len(want))
		time.Sleep(1500 * time.Millisecond) // an ordinary request ends after a second
		finish()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		answers := bufio.NewReader(conn)
		if line, err := answers.ReadString('\n'); err != nil || line != "HTTP/1.1 100 Continue\r\n" {
			t.Fatalf("= %q %v", line, err)
		}
		_, _ = answers.ReadString('\n')
		_, _ = io.WriteString(conn, want)
		if line, err := answers.ReadString('\n'); err != nil || line != "HTTP/1.1 200 OK\r\n" {
			t.Errorf("then %q %v", line, err)
		}
	})
	t.Run("not for ever", func(t *testing.T) {
		short := usual
		short.Wait = 50 * time.Millisecond
		handler := w.gateway(short)
		address, finish := hurried(t, handler), hold(t, handler)
		defer finish()
		for range 5 { // each leaves the line again
			if got := <-list(address); got.status != 429 || got.took < short.Wait {
				t.Errorf("= %+v", got)
			}
		}
	})
	t.Run("their access ends", func(t *testing.T) {
		handler := w.gateway(usual)
		address, finish := hurried(t, handler), hold(t, handler)
		waiting := []chan outcome{list(address), list(address), list(address)}
		still(t, 100*time.Millisecond, waiting)
		w.forge.set(func() { w.forge.members[1] = []int64{bob, alice} }) // Alice may only read now
		finish()
		for _, one := range waiting {
			if got := <-one; got.status != 403 || !strings.Contains(got.answer, "may not write") {
				t.Errorf("= %+v", got)
			}
		}
		w.forge.set(func() { w.forge.members[1] = []int64{alice} })
		// None of them has kept its place.
		finish = hold(t, handler)
		waiting = []chan outcome{list(address), list(address), list(address)}
		still(t, 100*time.Millisecond, waiting)
		finish()
		for _, one := range waiting {
			if got := <-one; got.status != 200 {
				t.Errorf("after the access has come back = %+v", got)
			}
		}
	})
	t.Run("one that sends less than it says is refused, and its connection ends", func(t *testing.T) {
		short := usual
		short.Wait = 50 * time.Millisecond
		handler := w.gateway(short)
		address, finish := hurried(t, handler), hold(t, handler)
		defer finish()
		conn, err := net.Dial("tcp", strings.TrimPrefix(address, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/x-git-upload-pack-request\r\nContent-Length: 100\r\n\r\n0", fetch, w.token)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.ReadAll(conn); err != nil {
			t.Errorf("Giteon doesn't end the connection: %v", err)
		}
	})
}

// waitsFor is a part of a hook. It also ends when a test has failed, and its files are gone.
func waitsFor(file string) string {
	return fmt.Sprintf("while [ -d '%s' ] && [ ! -e '%s' ]; do sleep 0.05; done\n", filepath.Dir(file), file)
}

// The forge works on some pushes at a time. The others have come already, and wait for their turn.
func TestPushesTakeTurns(t *testing.T) {
	w := newWorking(t)
	other, _ := w.lease(t, w.key, 2)
	began, may := filepath.Join(t.TempDir(), "began"), filepath.Join(t.TempDir(), "may")
	hook := fmt.Sprintf("#!/bin/sh\ntouch '%s'\n%s", began, waitsFor(may))
	if err := os.WriteFile(filepath.Join(w.bare, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	limits := gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute}
	begin := func(address, path, token, branch string) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			done <- send(t, "POST", address+path, token, -1, strings.NewReader(w.commands("refs/heads/agents/worker/"+branch)+w.pack))
		}()
		return done
	}
	const second = "/git/2.git/git-receive-pack"
	good := func(name string, got outcome) {
		t.Helper()
		if got.status != 200 || !strings.Contains(got.answer, "ok refs/heads/agents/worker/") {
			t.Errorf("%s = %+v", name, got)
		}
	}

	address := w.limited(t, limits)
	slow := begin(address, push, w.token, "slow")
	waitFor(t, "the first push", func() bool { _, err := os.Stat(began); return err == nil })
	quick := begin(address, second, other, "quick")
	if got := <-begin(w.limited(t, limits), second, other, "elsewhere"); got.status != 200 {
		t.Errorf("control: without the first one = %+v", got)
	}
	time.Sleep(300 * time.Millisecond)
	if len(slow) != 0 || len(quick) != 0 || strings.Contains(w.refs(t, w.other), "quick") {
		t.Errorf("the second push doesn't wait: %d %d %s", len(slow), len(quick), w.refs(t, w.other))
	}
	if err := os.WriteFile(may, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	good("the first", await(t, slow))
	good("the second", await(t, quick))
	good("another one", await(t, begin(address, second, other, "last")))

	// A push that takes the forge long doesn't stop the others.
	if err := os.Remove(may); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(began); err != nil {
		t.Fatal(err)
	}
	limits.Turn = 300 * time.Millisecond
	address = w.limited(t, limits)
	slow = begin(address, push, w.token, "slower")
	waitFor(t, "the slow push", func() bool { _, err := os.Stat(began); return err == nil })
	good("one that comes after a slow one", await(t, begin(address, second, other, "after")))
	if len(slow) != 0 {
		t.Errorf("control: the slow one has ended: %+v", <-slow)
	}
	if err := os.WriteFile(may, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	good("the slow one", await(t, slow))
}

// Whoever has many pushes doesn't hold up somebody with one.
func TestPushesOfOthersComeBetween(t *testing.T) {
	w := newWorking(t)
	b := w.signIn(t, bob)
	w.forge.set(func() { w.forge.members[2] = []int64{bob} })
	id, key := w.newAgent(t, b, "bobs-agent")
	w.call(t, b, "PUT", "/api/v1/repos/2/agents/"+id, in(time.Hour), 200, apitest.Access)
	bobs, _ := w.lease(t, key, 2)
	order, may := filepath.Join(t.TempDir(), "order"), filepath.Join(t.TempDir(), "may")
	hook := fmt.Sprintf("#!/bin/sh\nread -r _ _ ref\necho \"${ref##*/}\" >> '%s'\n%s", order, waitsFor(may))
	for _, bare := range []string{w.bare, w.other} {
		if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sofar := func() string { raw, _ := os.ReadFile(order); return string(raw) }
	address := w.limited(t, gateway.Limits{Idle: time.Minute, Again: time.Hour, Wanted: 1 << 20, Pushed: 1 << 20, Most: 9, Turns: 1, Turn: time.Minute})
	done := make(chan outcome, 5)
	begin := func(path, token, branch string) {
		go func() {
			done <- send(t, "POST", address+path, token, -1, strings.NewReader(w.commands(branch)+w.pack))
		}()
	}
	begin(push, w.token, "refs/heads/agents/worker/alice")
	waitFor(t, "the first push", func() bool { return sofar() == "alice\n" })
	for range 3 {
		begin(push, w.token, "refs/heads/agents/worker/alice")
	}
	waitFor(t, "Alice's pushes", func() bool { return strings.Count(w.log.String(), `"msg":"push"`) == 4 })
	time.Sleep(200 * time.Millisecond)
	begin("/git/2.git/git-receive-pack", bobs, "refs/heads/agents/bobs-agent/bob")
	waitFor(t, "Bob's push", func() bool { return strings.Count(w.log.String(), `"msg":"push"`) == 5 })
	time.Sleep(200 * time.Millisecond)
	if sofar() != "alice\n" {
		t.Fatalf("they don't wait: %q", sofar())
	}
	if err := os.WriteFile(may, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if got := await(t, done); got.status != 200 {
			t.Errorf("= %+v", got)
		}
	}
	if got := sofar(); got != "alice\nalice\nbob\nalice\nalice\n" {
		t.Errorf("they went in this order: %q", got)
	}
}

// Somebody removes an agent at the moment when it is let in.
func TestRemovedWhileBeingLetIn(t *testing.T) {
	s := newServer(t)
	c := s.signIn(t, alice)
	id, _ := s.newAgent(t, c, "fleeting")
	calls := 0
	s.forge.set(func() {
		s.forge.refuse = func(call string) bool {
			if call == "GET /api/v1/repositories/1" {
				if calls++; calls == 2 { // the first is about the administrator, the second about the agent's owner
					s.exec(t, "UPDATE agents SET key_hash = NULL")
				}
			}
			return false
		}
	})
	if body := s.call(t, c, "PUT", "/api/v1/repos/1/agents/"+id, in(time.Hour), 404, ""); !strings.Contains(body, "no such agent") || calls != 2 {
		t.Errorf("after %d calls: %s", calls, body)
	}
	if n := s.count(t, "agent_access"); n != 0 {
		t.Error("the removed agent was let in")
	}
}
