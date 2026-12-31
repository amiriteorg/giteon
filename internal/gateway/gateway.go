// Package gateway lets agents reach repositories with Git over HTTP. It checks the lease and asks Forgejo at every
// request, reads what a push wants to change, and passes on only that.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/api"
	"github.com/amiriteorg/giteon/internal/forge"
)

const (
	// A transfer may take this long, and may stand still for this long.
	longest, idle = time.Hour, time.Minute
	// Bytes that a client may send.
	mostWanted, mostPushed = 16 << 20, 1 << 30
)

type gateway struct {
	agents *agents.Service
	log    *slog.Logger
}

// Handler serves /git/{number of the repository}.git.
func Handler(service *agents.Service, log *slog.Logger) http.Handler {
	g := &gateway{service, log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /git/{repository}/info/refs", g.refs)
	mux.HandleFunc("POST /git/{repository}/git-upload-pack", g.fetch)
	mux.HandleFunc("POST /git/{repository}/git-receive-pack", g.push)
	mux.HandleFunc("/git/", func(w http.ResponseWriter, r *http.Request) {
		refuse(w, http.StatusNotFound, "Agents can only fetch and push here. Large files (LFS) don't work yet.")
	})
	return mux
}

func refuse(w http.ResponseWriter, status int, text string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="Giteon", charset="UTF-8"`)
	}
	// Git shows plain text to the person.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text+"\n")
}

// check returns the lease that the request shows, or answers it.
func (g *gateway) check(w http.ResponseWriter, r *http.Request) (l agents.Lease, ok bool) {
	raw, found := strings.CutSuffix(r.PathValue("repository"), ".git")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !found || err != nil || id <= 0 {
		refuse(w, http.StatusNotFound, "There is no repository at this address.")
		return l, false
	}
	_, token, _ := r.BasicAuth() // the user name doesn't matter
	if bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found {
		token = bearer
	}
	if token == "" {
		refuse(w, http.StatusUnauthorized, "Use a lease as the password.")
		return l, false
	}
	l, err = g.agents.Check(r.Context(), token, id)
	if err != nil {
		g.fail(w, r, err)
		return l, false
	}
	return l, true
}

func (g *gateway) fail(w http.ResponseWriter, r *http.Request, err error) {
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		refuse(w, http.StatusRequestEntityTooLarge, "This is more than Giteon takes at once.")
	case errors.Is(err, agents.ErrToken):
		refuse(w, http.StatusUnauthorized, "This lease is not valid, or not any more. Get a new one with the agent's key.")
	case errors.Is(err, agents.ErrNotAllowed):
		refuse(w, http.StatusForbidden, "This lease is for another repository.")
	case errors.Is(err, agents.ErrOwner):
		refuse(w, http.StatusForbidden, "The agent's owner may not write to this repository any more.")
	case errors.Is(err, agents.ErrOwnerAway):
		refuse(w, http.StatusForbidden, "The agent's owner has to sign in to Giteon again.")
	case errors.Is(err, agents.ErrNotShared):
		refuse(w, http.StatusForbidden, "Agents have no access to this repository any more. An administrator of it can let them in again.")
	default:
		g.log.ErrorContext(r.Context(), "git request failed", "id", w.Header().Get(api.RequestID), "error", err)
		refuse(w, http.StatusServiceUnavailable, "The forge does not answer. Try again later.")
	}
}

func (g *gateway) refs(w http.ResponseWriter, r *http.Request) {
	service := r.URL.Query().Get("service")
	if service != "git-upload-pack" && service != "git-receive-pack" {
		refuse(w, http.StatusForbidden, "This needs a newer Git.")
		return
	}
	if l, ok := g.check(w, r); ok {
		q := forge.GitRequest{Method: http.MethodGet, Path: "info/refs", Query: url.Values{"service": {service}}, Header: http.Header{}}
		if service == "git-upload-pack" { // a push knows only the first version of the protocol
			q.Header.Set("Git-Protocol", r.Header.Get("Git-Protocol"))
		}
		g.forward(w, r, l, q, nil, mostWanted)
	}
}

func (g *gateway) fetch(w http.ResponseWriter, r *http.Request) {
	if l, ok := g.check(w, r); ok {
		g.forward(w, r, l, forge.GitRequest{Method: http.MethodPost, Path: "git-upload-pack", Header: r.Header}, nil, mostWanted)
	}
}

func (g *gateway) push(w http.ResponseWriter, r *http.Request) {
	l, ok := g.check(w, r)
	if !ok {
		return
	}
	if r.Header.Get("Content-Encoding") != "" { // Git compresses only what it asks for in a fetch
		refuse(w, http.StatusUnsupportedMediaType, "A push must not be compressed as a whole.")
		return
	}
	body := bufio.NewReader(&patient{http.NewResponseController(w), http.MaxBytesReader(w, r.Body, mostPushed)})
	p, err := readPush(body)
	if err != nil {
		refuse(w, http.StatusBadRequest, "Giteon can't read this push: "+err.Error()+".")
		return
	}
	if why := p.refusal(l.Agent.Branches()); why != nil {
		g.log.InfoContext(r.Context(), "push refused", "id", w.Header().Get(api.RequestID), "agent", l.Agent.ID, "repository", l.Repository.ID, "refs", len(p.refs))
		// Git reads the answer only after it has sent everything.
		_, _ = io.Copy(io.Discard, body)
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		_, _ = w.Write(p.report(why))
		return
	}
	q := forge.GitRequest{Method: http.MethodPost, Path: "git-receive-pack", Header: http.Header{
		"Content-Type": {"application/x-git-receive-pack-request"}, "Accept": {"application/x-git-receive-pack-result"}}}
	g.log.InfoContext(r.Context(), "push", "id", w.Header().Get(api.RequestID), "agent", l.Agent.ID, "repository", l.Repository.ID, "refs", len(p.refs))
	g.forward(w, r, l, q, io.MultiReader(bytes.NewReader(p.raw), body), mostPushed)
}

// forward passes the request on, and the answer back. Without a body, it takes the request's own.
func (g *gateway) forward(w http.ResponseWriter, r *http.Request, l agents.Lease, q forge.GitRequest, body io.Reader, most int64) {
	control := http.NewResponseController(w)
	if body == nil {
		body = &patient{control, http.MaxBytesReader(w, r.Body, most)}
	}
	if q.Method != http.MethodGet {
		q.Body = body
	} else {
		_ = control.SetReadDeadline(time.Time{}) // nothing more comes
	}
	ctx, cancel := context.WithTimeout(r.Context(), longest)
	defer cancel()
	answer, err := g.agents.Forward(ctx, l.Repository, q)
	if err != nil {
		g.fail(w, r, err)
		return
	}
	defer answer.Body.Close()
	w.Header().Set("Content-Type", answer.ContentType)
	buffer := make([]byte, 32<<10)
	for {
		n, err := answer.Body.Read(buffer)
		if n > 0 {
			_ = control.SetWriteDeadline(time.Now().Add(idle))
			if _, err := w.Write(buffer[:n]); err != nil {
				return
			}
			_ = control.Flush() // progress, and signs of life
		}
		if errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			g.log.WarnContext(r.Context(), "git answer ended early", "id", w.Header().Get(api.RequestID), "error", err)
			panic(http.ErrAbortHandler) // so that the client notices too
		}
	}
}

// patient lets a client send for as long as something comes.
type patient struct {
	control *http.ResponseController
	io.Reader
}

func (p *patient) Read(b []byte) (int, error) {
	_ = p.control.SetReadDeadline(time.Now().Add(idle))
	n, err := p.Reader.Read(b)
	if err != nil { // the answer may take longer than the last part of the request
		_ = p.control.SetReadDeadline(time.Time{})
	}
	return n, err
}
