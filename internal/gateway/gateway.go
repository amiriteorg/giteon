// Package gateway lets agents reach repositories with Git over HTTP. It checks the lease and asks Forgejo at every
// request, and again and again during a transfer. It reads what a push wants to change, and passes on only that.
package gateway

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/api"
	"github.com/amiriteorg/giteon/internal/forge"
)

// Limits are what one transfer may use. It also ends with the lease.
type Limits struct {
	Idle   time.Duration // how long it may stand still
	Again  time.Duration // after this, and each time again, Giteon checks whether the agent still has access
	Wanted int64         // bytes that a client may send for a fetch
	Pushed int64         // the same for a push
	Most   int           // at the same time, for all agents of a person
	Line   int           // so many others wait until one of them ends
	Wait   time.Duration // but not longer than this
	Turns  int           // so many pushes the forge works on at the same time, for all people
	Turn   time.Duration // after this, the next one begins, even if the forge isn't done with this one
}

// Usual are the limits outside of tests. The forge runs on the same machine, so it has as many processors.
var Usual = Limits{Idle: time.Minute, Again: 10 * time.Second, Wanted: 16 << 20, Pushed: 1 << 30, Most: 20, Line: 200, Wait: 5 * time.Minute, Turns: max(2, runtime.NumCPU()), Turn: 10 * time.Second}

type gateway struct {
	agents *agents.Service
	limits Limits
	log    *slog.Logger
	turns  *turns

	mu    sync.Mutex
	crews map[int64]*crew // of each person
}

// crew is what the agents of one person do.
type crew struct {
	*turns
	all int // transfers that wait or go on
}

// Handler serves /git/{number of the repository}.git.
func Handler(service *agents.Service, limits Limits, log *slog.Logger) http.Handler {
	g := &gateway{agents: service, limits: limits, log: log, turns: newTurns(limits.Turns, limits.Turn), crews: map[int64]*crew{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /git/{repository}/info/refs", g.refs)
	mux.HandleFunc("POST /git/{repository}/git-upload-pack", g.fetch)
	mux.HandleFunc("POST /git/{repository}/git-receive-pack", g.push)
	mux.HandleFunc("/git/", func(w http.ResponseWriter, r *http.Request) {
		g.refuse(w, http.StatusNotFound, "Agents can only fetch and push here. Large files (LFS) don't work yet.")
	})
	return mux
}

var (
	errRenamed = errors.New("the repository was renamed")
	errStopped = errors.New("the client has stopped sending")
)

func (g *gateway) refuse(w http.ResponseWriter, status int, text string) {
	g.answers(w)
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="Giteon", charset="UTF-8"`)
	}
	// Git shows plain text to the person.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text+"\n")
}

// answers gives the answer time, however long the request took.
func (g *gateway) answers(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(g.limits.Idle))
}

// check returns the lease that the request shows, or answers it.
func (g *gateway) check(w http.ResponseWriter, r *http.Request) (l agents.Lease, ok bool) {
	raw, found := strings.CutSuffix(r.PathValue("repository"), ".git")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !found || err != nil || id <= 0 {
		g.refuse(w, http.StatusNotFound, "There is no repository at this address.")
		return l, false
	}
	_, token, _ := r.BasicAuth() // the user name doesn't matter
	if bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found {
		token = bearer
	}
	if token == "" {
		g.refuse(w, http.StatusUnauthorized, "Use a lease as the password.")
		return l, false
	}
	l, err = g.agents.Check(r.Context(), token, id)
	if err != nil {
		g.fail(w, r, err)
		return l, false
	}
	return l, true
}

// start checks a request and waits for a place, or answers it. The agents of one person can't fill the memory with their
// transfers. But somebody can start many agents in one moment, and Git gives up when it is refused. So they stand in line.
// Call end afterwards.
func (g *gateway) start(w http.ResponseWriter, r *http.Request) (l agents.Lease, end func(), ok bool) {
	if l, ok = g.check(w, r); !ok {
		return l, nil, false
	}
	person := l.Agent.Owner
	g.mu.Lock()
	in := g.crews[person]
	if in == nil {
		in = &crew{turns: newTurns(g.limits.Most, 0)}
		g.crews[person] = in
	}
	full := in.all >= g.limits.Most+g.limits.Line
	if !full {
		in.all++
	}
	g.mu.Unlock()
	if full {
		g.refuseMore(w)
		return l, nil, false
	}
	leave := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if in.all--; in.all == 0 {
			delete(g.crews, person)
		}
	}
	if !in.try() {
		ctx, cancel := context.WithTimeout(r.Context(), g.limits.Wait)
		err := in.take(ctx, person)
		cancel()
		if err != nil {
			leave()
			g.refuseMore(w)
			return l, nil, false
		}
		// The first thing it gets can be the word to send its content, and the server's time for that may be over.
		g.answers(w)
		if l, ok = g.check(w, r); !ok { // the access can have ended in the meantime
			in.give()
			leave()
			return l, nil, false
		}
	}
	return l, func() { in.give(); leave() }, true
}

func (g *gateway) refuseMore(w http.ResponseWriter) {
	// With http.maxRetries, Git from version 2.54 on tries again. Without this, it does so at once, all of its times.
	w.Header().Set("Retry-After", "10")
	g.refuse(w, http.StatusTooManyRequests, fmt.Sprintf("All agents of a person can have %d transfers at the same time, and too many others wait already. Try again later.", g.limits.Most))
}

// over tells whether the time of a lease is over. Then that is the reason, whatever else has failed because of it.
func over(l agents.Lease) bool { return !time.Now().Before(l.Until) }

func (g *gateway) fail(w http.ResponseWriter, r *http.Request, err error) {
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		g.refuse(w, http.StatusRequestEntityTooLarge, "This is more than Giteon takes at once.")
	case errors.Is(err, errPush):
		g.refuse(w, http.StatusBadRequest, "Giteon can't read this push: "+err.Error()+".")
	case errors.Is(err, errStopped):
		g.refuse(w, http.StatusRequestTimeout, "The rest of this didn't come.")
	case errors.Is(err, agents.ErrToken):
		g.refuse(w, http.StatusUnauthorized, "This lease is not valid, or not any more. Get a new one with the agent's key.")
	case errors.Is(err, agents.ErrNotAllowed):
		g.refuse(w, http.StatusForbidden, "This lease is for another repository.")
	case errors.Is(err, agents.ErrOwner):
		g.refuse(w, http.StatusForbidden, "The agent's owner may not write to this repository any more.")
	case errors.Is(err, agents.ErrOwnerAway):
		g.refuse(w, http.StatusForbidden, "The agent's owner has to sign in to Giteon again.")
	case errors.Is(err, errRenamed):
		g.refuse(w, http.StatusConflict, "The repository has got another name in the meantime. Try again.")
	case errors.Is(err, forge.ErrForbidden):
		g.refuse(w, http.StatusForbidden, "The forge doesn't allow this. The repository may be archived.")
	default:
		g.log.ErrorContext(r.Context(), "git request failed", "id", w.Header().Get(api.RequestID), "error", err)
		g.refuse(w, http.StatusServiceUnavailable, "The forge does not answer. Try again later.")
	}
}

func (g *gateway) refs(w http.ResponseWriter, r *http.Request) {
	service := r.URL.Query().Get("service")
	if service != "git-upload-pack" && service != "git-receive-pack" {
		g.refuse(w, http.StatusForbidden, "This needs a newer Git.")
		return
	}
	if r.ContentLength != 0 {
		g.refuse(w, http.StatusBadRequest, "Git sends no content here.")
		return
	}
	if l, end, ok := g.start(w, r); ok {
		defer end()
		q := forge.GitRequest{Method: http.MethodGet, Path: "info/refs", Query: url.Values{"service": {service}}, Header: http.Header{}}
		if service == "git-upload-pack" { // a push knows only the first version of the protocol
			q.Header.Set("Git-Protocol", r.Header.Get("Git-Protocol"))
		}
		in := g.input(w, r, l, 0)
		defer in.done()
		g.forward(w, r, l, q, in)
	}
}

func (g *gateway) fetch(w http.ResponseWriter, r *http.Request) {
	if l, end, ok := g.start(w, r); ok {
		defer end()
		in := g.input(w, r, l, g.limits.Wanted)
		defer in.done()
		g.forward(w, r, l, forge.GitRequest{Method: http.MethodPost, Path: "git-upload-pack", Header: r.Header, Body: in}, in)
	}
}

func (g *gateway) push(w http.ResponseWriter, r *http.Request) {
	l, end, ok := g.start(w, r)
	if !ok {
		return
	}
	defer end()
	if r.Header.Get("Content-Encoding") != "" { // Git compresses only what it asks for in a fetch
		g.refuse(w, http.StatusUnsupportedMediaType, "A push must not be compressed as a whole.")
		return
	}
	in := g.input(w, r, l, g.limits.Pushed)
	defer in.done()
	body := bufio.NewReader(in)
	var p push
	err := g.watched(r.Context(), l, in, func(context.Context) (err error) {
		p, err = readPush(body)
		return err
	})
	if err != nil {
		g.fail(w, r, err)
		return
	}
	// The client decides how long that took. Meanwhile the access can have ended, or somebody else's repository can have
	// got the name.
	if l, ok = g.check(w, r); !ok {
		return
	}
	note := []any{"id", w.Header().Get(api.RequestID), "agent", l.Agent.ID, "repository", l.Repository.ID, "refs", len(p.refs)}
	if why := p.refusal(l); why != nil {
		g.log.InfoContext(r.Context(), "push refused", note...)
		// Git reads the answer only after it has sent everything.
		if err := g.watched(r.Context(), l, in, func(context.Context) error {
			_, err := io.Copy(io.Discard, body)
			return err
		}); err != nil {
			g.fail(w, r, err)
			return
		}
		g.answers(w)
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		_, _ = w.Write(p.report(why))
		return
	}
	q := forge.GitRequest{Method: http.MethodPost, Path: "git-receive-pack", Header: http.Header{
		"Content-Type": {"application/x-git-receive-pack-request"}, "Accept": {"application/x-git-receive-pack-result"}},
		Body: io.MultiReader(bytes.NewReader(p.raw), body)}
	g.log.InfoContext(r.Context(), "push", note...)
	g.forward(w, r, l, q, in)
}

// forward passes a request on, and the answer back. in is where the request comes from.
func (g *gateway) forward(w http.ResponseWriter, r *http.Request, l agents.Lease, q forge.GitRequest, in *input) {
	answering, answered := false, false
	err := g.watched(r.Context(), l, in, func(ctx context.Context) error {
		if q.Path == "git-receive-pack" {
			body := g.turns.hold(ctx, l.Agent.Owner, q.Body)
			defer body.end()
			q.Body = body
		}
		answer, err := g.agents.Forward(ctx, l, q)
		if err != nil {
			return err
		}
		defer answer.Body.Close()
		answering = true
		g.answers(w)
		w.Header().Set("Content-Type", answer.ContentType)
		control := http.NewResponseController(w)
		buffer := make([]byte, 32<<10)
		for {
			n, err := answer.Body.Read(buffer)
			if n > 0 {
				g.answers(w)
				if _, err := w.Write(buffer[:n]); err != nil {
					return nil // the client has gone
				}
				_ = control.Flush() // progress, and signs of life
			}
			if errors.Is(err, io.EOF) {
				answered = true
				return nil
			} else if err != nil {
				return err
			}
		}
	})
	if answered && !in.cut {
		return
	}
	if answering && (err != nil || in.cut) { // the header is out, so it can't say any more that the connection closes
		g.log.WarnContext(r.Context(), "git answer ended early", "id", w.Header().Get(api.RequestID), "error", err)
		panic(http.ErrAbortHandler) // so that the client notices too
	} else if err != nil {
		g.fail(w, r, err)
	}
}

// watched does a part of a transfer for as long as the agent has access. If that ends, so does the part, and the reason
// comes back.
func (g *gateway) watched(ctx context.Context, l agents.Lease, in *input, do func(ctx context.Context) error) error {
	ctx, cancel := context.WithDeadlineCause(ctx, l.Until, agents.ErrToken)
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	finished, watching := make(chan struct{}), make(chan struct{})
	var ended error
	go func() {
		defer close(watching)
		if ended = g.watch(ctx, l, finished); ended != nil {
			stop(ended)
			in.end()
		}
	}()
	err := do(ctx)
	close(finished)
	stop(nil) // a question to the forge that is still open
	<-watching
	if in.cut { // all can have come in the same moment
		in.header.Set("Connection", "close")
	}
	if err == nil && ended == nil { // otherwise nothing more can be read, also if this part got all it needed
		return nil
	}
	cause := cmp.Or(ended, context.Cause(ctx))
	if over(l) {
		cause = agents.ErrToken
	}
	// When a client stops sending, net/http also cancels the request's context.
	if cause != nil && !errors.Is(cause, context.Canceled) {
		g.log.InfoContext(ctx, "transfer ended", "id", in.id, "agent", l.Agent.ID, "repository", l.Repository.ID, "reason", cause)
		return cause
	} else if stopped := in.failed.Load(); stopped != nil {
		return fmt.Errorf("%w: %w", errStopped, *stopped)
	}
	return err
}

// watch returns why a transfer has to end, or nil once it has finished. If the forge or the database doesn't answer, it
// goes on until the lease ends.
func (g *gateway) watch(ctx context.Context, l agents.Lease, finished <-chan struct{}) error {
	again := time.NewTicker(g.limits.Again)
	defer again.Stop()
	for {
		select {
		case <-finished:
			return nil
		case <-ctx.Done():
			select {
			case <-finished:
				return nil
			default:
				return context.Cause(ctx)
			}
		case <-again.C:
			now, err := g.agents.Check(ctx, l.Token, l.Repository.ID)
			for _, end := range []error{agents.ErrToken, agents.ErrNotAllowed, agents.ErrOwner, agents.ErrOwnerAway} {
				if errors.Is(err, end) {
					return end
				}
			}
			if err == nil && now.Repository.FullName != l.Repository.FullName {
				return errRenamed // Forgejo looks up the name again when everything has come
			}
		}
	}
}

// input is what a client sends. It may take as long as something comes, but not longer than the lease.
//
// As soon as all of it has come, net/http waits for the end of the connection. If the deadline for reading passes then, it cancels every
// later request on the same connection as well, and a proxy uses one for many people. So nothing may touch the deadline any more.
type input struct {
	id      string // of the request
	header  http.Header
	control *http.ResponseController
	idle    time.Duration
	until   time.Time
	body    io.Reader
	failed  atomic.Pointer[error] // why not everything has come

	mu         sync.Mutex
	all        bool // has come
	ended, cut bool // cut means that something could still have come
}

func (g *gateway) input(w http.ResponseWriter, r *http.Request, l agents.Lease, most int64) *input {
	return &input{id: w.Header().Get(api.RequestID), header: w.Header(), control: http.NewResponseController(w), idle: g.limits.Idle, until: l.Until, body: http.MaxBytesReader(w, r.Body, most),
		all: r.ContentLength == 0} // then net/http waits for the next request from the beginning
}

func (i *input) Read(b []byte) (int, error) {
	i.mu.Lock()
	if all, ended := i.all, i.ended; all || ended {
		i.mu.Unlock()
		if all {
			return 0, io.EOF
		}
		return 0, io.ErrUnexpectedEOF
	}
	limit := time.Now().Add(i.idle)
	if limit.After(i.until) {
		limit = i.until
	}
	_ = i.control.SetReadDeadline(limit)
	i.mu.Unlock()
	n, err := i.body.Read(b)
	if errors.Is(err, io.EOF) {
		i.mu.Lock()
		if i.all = true; !i.ended { // the answer may take longer than the last part of the request
			_ = i.control.SetReadDeadline(time.Time{})
		}
		i.mu.Unlock()
	} else if err != nil {
		i.failed.Store(&err)
	}
	return n, err
}

// end stops a Read that waits, and all later ones.
func (i *input) end() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.ended = true; !i.all {
		i.cut = true
		_ = i.control.SetReadDeadline(time.Now())
	}
}

// done is for when the request is over. Whoever passes it on to the forge can still try to read, and the connection is for others then.
func (i *input) done() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.ended = true
}
