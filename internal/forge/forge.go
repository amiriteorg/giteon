// Package forge talks to Forgejo, always as the person whose request is being answered. Forgejo decides what
// they may see, and nothing here remembers an earlier answer.
package forge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

var (
	// ErrSignedOut means that Forgejo does not accept the tokens. Usually the person withdrew their consent, or the
	// account is gone. But Forgejo says the same when it can't read its own database.
	ErrSignedOut = errors.New("the forge does not accept the tokens")
	ErrForbidden = errors.New("the forge forbids it")
	// ErrConsent means that the person's consent covers less than Giteon asks for. Forgejo keeps the scopes of the
	// first time, and anybody can send people a link to its page that asks for fewer.
	ErrConsent  = fmt.Errorf("%w: the person's consent does not cover it", ErrForbidden)
	ErrNotFound = errors.New("the forge has no such thing, or does not say")
	// ErrConflict means that something else is there already, or has changed.
	ErrConflict = errors.New("the forge has something else there")
	// ErrUnavailable covers everything else, from a timeout to an answer that makes no sense.
	ErrUnavailable = errors.New("the forge did not answer as expected")
	// ErrTooLarge means that the answer is longer than Giteon wants to read.
	ErrTooLarge = fmt.Errorf("%w: its answer is too large", ErrUnavailable)
)

// Scopes is what a person consents to. Forgejo asks once and keeps the first answer until the person withdraws
// it, so this has to cover what Giteon will do for them and not only what it does today.
var scopes = []string{"openid", "read:user", "read:organization", "write:repository", "write:issue"}

// Users decide how long many answers are, and giteond has little memory. An answer can need several times its length.
const (
	// So many people can ask for a small answer that it isn't worth counting them.
	smallAnswer = 64 << 10
	// For anything longer, somebody has to wait until fewer than largeAtOnce others read one.
	maxAnswer, largeAtOnce, largeWait = 2 << 20, 4, 5 * time.Second
	// These count what is left after long texts were shortened. Before that, a page of a list can have maxPage, because
	// Giteon can read it in smaller parts. For everything else, there is no other way. The time ends that too.
	maxPage, maxSent = 64 << 20, 1 << 30
)

// keptConnections to the forge stay open for a while when nobody needs them, so that the next one doesn't need a new one.
const keptConnections = 100

// MaxList is for those that look at repositories, who are few. All refs come in one answer, about 300 bytes for each, so
// this is enough for some 28,000. It is a variable for tests, because eight megabytes take the race detector seconds.
var MaxList int64 = 8 << 20

// size limits an answer: as it was sent, and what is left of it.
type size struct{ sent, kept int64 }

// Tokens act for one person.
type Tokens struct {
	Access, Refresh string
	ExpiresAt       time.Time // of the access token
	// Consent changes when the person withdraws their consent and gives it again. 0 means that it can't be read.
	Consent int64
	// Counter grows with every set of tokens for one consent. Only the last refresh token works.
	Counter int64
}

// Client reaches one Forgejo instance.
type Client struct {
	base  *url.URL
	api   *url.URL
	oauth oauth2.Config
	http  *http.Client
	large chan struct{} // has one for everybody who reads a large answer
	git   *http.Client  // for transfers
}

// New returns a client. Browsers reach the forge at public, giteond at internal. Sign-ins return to callback.
func New(internal, public *url.URL, clientID, clientSecret, callback string) *Client {
	// Go keeps only two connections open otherwise. With many people and agents, nearly every question then needs a new
	// one, and after a while the machine has no free ports left. Nor does this ask for a compressed answer: the forge is
	// next door, and Git compresses by itself.
	connections := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, DisableCompression: true,
		MaxIdleConnsPerHost: keptConnections, IdleConnTimeout: time.Minute}
	elsewhere := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		base: internal,
		api:  internal.JoinPath("api/v1"),
		oauth: oauth2.Config{
			ClientID: clientID, ClientSecret: clientSecret, RedirectURL: callback, Scopes: scopes,
			Endpoint: oauth2.Endpoint{
				AuthURL:   public.JoinPath("login/oauth/authorize").String(),
				TokenURL:  internal.JoinPath("login/oauth/access_token").String(),
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		http:  &http.Client{Transport: connections, Timeout: 10 * time.Second, CheckRedirect: elsewhere},
		large: make(chan struct{}, largeAtOnce),
		git:   &http.Client{Transport: connections, CheckRedirect: elsewhere}, // without a limit for the time
	}
}

// SignInURL is where a browser goes to sign in.
func (c *Client) SignInURL(state, verifier string) string {
	return c.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

// Exchange turns the code that a browser brought back into tokens, and says for whom they are. From then on, the
// person's earlier refresh token no longer works.
func (c *Client) Exchange(ctx context.Context, code, verifier string) (user int64, t Tokens, err error) {
	answer, err := c.oauth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, c.http), code, oauth2.VerifierOption(verifier))
	if t, err = tokens(answer, err); err != nil {
		return 0, Tokens{}, err
	}
	var id struct {
		Subject int64 `json:"sub,string"`
	}
	raw, _ := answer.Extra("id_token").(string)
	if raw == "" {
		return 0, Tokens{}, ErrConsent
	}
	if err := claims(raw, &id); err != nil || id.Subject <= 0 {
		return 0, Tokens{}, fmt.Errorf("%w: token endpoint: it doesn't say who signed in", ErrUnavailable)
	}
	return id.Subject, t, nil
}

// Refresh trades a refresh token for new tokens. The old one is used up, whether or not the answer arrives.
func (c *Client) Refresh(ctx context.Context, refresh string) (Tokens, error) {
	source := c.oauth.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, c.http), &oauth2.Token{RefreshToken: refresh})
	return tokens(source.Token())
}

func tokens(t *oauth2.Token, err error) (Tokens, error) {
	var refused *oauth2.RetrieveError
	switch {
	case errors.As(err, &refused):
		// Without the body, which nobody has checked for secrets.
		kind := ErrUnavailable
		// A wrong secret has the same code as a wrong token, but it is Giteon's own fault.
		if (refused.ErrorCode == "invalid_grant" || refused.ErrorCode == "unauthorized_client") &&
			!strings.Contains(refused.ErrorDescription, "client secret") {
			kind = ErrSignedOut
		}
		return Tokens{}, fmt.Errorf("%w: token endpoint: status %d, %s: %s", kind,
			refused.Response.StatusCode, refused.ErrorCode, refused.ErrorDescription)
	case err != nil:
		return Tokens{}, fmt.Errorf("%w: token endpoint: %w", ErrUnavailable, cause(err))
	case t.RefreshToken == "" || t.Expiry.IsZero():
		return Tokens{}, fmt.Errorf("%w: token endpoint: no refresh token or no expiry", ErrUnavailable)
	}
	var in struct {
		Consent int64 `json:"gnt"`
		Counter int64 `json:"cnt"`
	}
	if claims(t.RefreshToken, &in) != nil || in.Counter == 0 {
		in.Consent = 0
	}
	return Tokens{Access: t.AccessToken, Refresh: t.RefreshToken, ExpiresAt: t.Expiry, Consent: in.Consent, Counter: in.Counter}, nil
}

// claims reads a JWT. Nobody has to check its signature: it came straight from Forgejo.
func claims(token string, into any) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, into)
}

// cause leaves out the address from a failed request, because it names a repository.
func cause(err error) error {
	var failed *url.Error
	if errors.As(err, &failed) {
		return failed.Err
	}
	return err
}

// User is a person's account.
type User struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	FullName string `json:"full_name"`
}

// Repository is a repository as one person sees it.
type Repository struct {
	ID            int64     `json:"id"`
	FullName      string    `json:"full_name"`
	Description   string    `json:"description"`
	Private       bool      `json:"private"`
	Archived      bool      `json:"archived"`
	Empty         bool      `json:"empty"`
	Issues        bool      `json:"has_issues"`        // but not if they are on another website
	PullRequests  bool      `json:"has_pull_requests"` // mirrors have none, and an administrator can switch them off
	DefaultBranch string    `json:"default_branch"`
	MergeStyle    string    `json:"default_merge_style"`
	ObjectFormat  string    `json:"object_format_name"`
	HTMLURL       string    `json:"html_url"`
	CloneURL      string    `json:"clone_url"`
	SSHURL        string    `json:"ssh_url"`
	UpdatedAt     time.Time `json:"updated_at"`
	Permissions   struct {
		Admin, Push, Pull bool
	} `json:"permissions"`
	Tracker *struct{} `json:"external_tracker"` // that website
}

// User returns the person that the token acts for.
func (c *Client) User(ctx context.Context, access string) (User, error) {
	var u User
	_, err := c.get(ctx, access, "user", nil, &u)
	if err == nil && (u.ID <= 0 || u.Login == "") {
		err = fmt.Errorf("%w: a user without an id or a name", ErrUnavailable)
	}
	return u, err
}

// Order is how a list of repositories is sorted.
type Order string

const (
	ByID         Order = "id"
	ByLastUpdate Order = "recentupdate"
)

// Repositories lists what the person owns, was invited to, or reaches through a team. More says whether another
// page follows, and skipped how many are missing on this one because the forge's answer about them is too long.
func (c *Client) Repositories(ctx context.Context, access string, order Order, page, limit int) (list []Repository, skipped int, more bool, err error) {
	list, skipped, total, err := readPage[Repository](ctx, c, access, "user/repos", url.Values{"order_by": {string(order)}}, page, limit, maxAnswer)
	return list, skipped, page*limit < total, err
}

// readPage reads one page of a list. If it is too long, it reads one thing at a time and skips only what is too long by
// itself. Otherwise somebody could make a list useless for others by adding one thing to it.
func readPage[T any](ctx context.Context, c *Client, access, path string, query url.Values, page, limit int, most int64) (list []T, skipped, total int, err error) {
	read := func(page, limit int) (some []T, err error) {
		q := maps.Clone(query)
		q.Set("page", strconv.Itoa(page))
		q.Set("limit", strconv.Itoa(limit))
		header, err := c.do(ctx, access, http.MethodGet, path, q, nil, &some, size{maxPage, most})
		if err != nil && !errors.Is(err, ErrTooLarge) {
			return nil, err
		}
		var wrong error
		if total, wrong = strconv.Atoi(header.Get("X-Total-Count")); wrong != nil {
			return nil, fmt.Errorf("%w: a list without its total", ErrUnavailable)
		}
		return some, err
	}
	if list, err = read(page, limit); !errors.Is(err, ErrTooLarge) {
		return list, 0, total, err
	}
	list = nil
	for n := (page - 1) * limit; n < min(page*limit, total); n++ {
		one, err := read(n+1, 1)
		if errors.Is(err, ErrTooLarge) {
			skipped++
		} else if err != nil {
			return nil, 0, 0, err
		}
		if err == nil {
			list = append(list, one...)
		}
	}
	return list, skipped, total, nil
}

// Repository returns one repository, or ErrNotFound if the person may not know that it exists.
func (c *Client) Repository(ctx context.Context, access string, id int64) (Repository, error) {
	var r Repository
	_, err := c.get(ctx, access, "repositories/"+strconv.FormatInt(id, 10), nil, &r)
	if err == nil && r.ID != id {
		err = fmt.Errorf("%w: another repository than asked for", ErrUnavailable)
	}
	r.Issues = r.Issues && r.Tracker == nil
	return r, err
}

func (c *Client) get(ctx context.Context, access, path string, query url.Values, into any) (http.Header, error) {
	return c.do(ctx, access, http.MethodGet, path, query, nil, into, size{maxSent, maxAnswer})
}

// getLong is for answers that can be long, and only for those that look at repositories.
func (c *Client) getLong(ctx context.Context, access, path string, query url.Values, into any) (http.Header, error) {
	return c.do(ctx, access, http.MethodGet, path, query, nil, into, size{maxSent, MaxList})
}

// send changes something. Forgejo's answer doesn't matter as long as it is a yes.
func (c *Client) send(ctx context.Context, access, method, path string, body any) error {
	_, err := c.do(ctx, access, method, path, nil, body, nil, size{})
	return err
}

func (c *Client) do(ctx context.Context, access, method, path string, query url.Values, body, into any, limit size) (http.Header, error) {
	target := c.api.JoinPath(path)
	target.RawQuery = query.Encode()
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), content)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, cause(err))
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
	case http.StatusUnauthorized:
		return nil, ErrSignedOut
	case http.StatusForbidden:
		var why struct{ Message string }
		_ = json.NewDecoder(io.LimitReader(res.Body, 8<<10)).Decode(&why)
		if strings.Contains(why.Message, "required scope") {
			return nil, ErrConsent
		}
		return nil, ErrForbidden
	case http.StatusNotFound:
		return nil, ErrNotFound
	case http.StatusConflict, http.StatusMethodNotAllowed, http.StatusPreconditionFailed, http.StatusLocked: // a rule or the state of something is against it
		var why struct{ Message string }
		_ = json.NewDecoder(io.LimitReader(res.Body, 8<<10)).Decode(&why)
		if refused := (&Refused{why.Message}); res.StatusCode == http.StatusConflict {
			return nil, fmt.Errorf("%w: %w", ErrConflict, refused)
		} else {
			return nil, refused
		}
	default:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, res.StatusCode)
	}
	if into == nil {
		return res.Header, nil
	}
	if whole, it := into.(*bytes.Buffer); it && res.ContentLength > 0 {
		if res.ContentLength >= limit.kept {
			return nil, ErrTooLarge
		}
		whole.Grow(int(res.ContentLength) + bytes.MinRead) // without that, it would take twice as much
	}
	if as, it := into.(io.Writer); it { // as the forge sends it
		if _, err := io.Copy(as, io.LimitReader(res.Body, limit.kept)); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		return res.Header, nil
	}
	return res.Header, c.read(ctx, res.Body, limit, into)
}

func (c *Client) read(ctx context.Context, sent io.Reader, limit size, into any) error {
	all := &io.LimitedReader{R: sent, N: limit.sent}
	body := &shortened{from: all}
	if m, marks := into.(marked); marks {
		body.marks, into = true, m.into
	}
	start, err := io.ReadAll(io.LimitReader(body, smallAnswer))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if len(start) == smallAnswer && limit.kept == maxAnswer {
		select {
		case c.large <- struct{}{}:
			defer func() { <-c.large }()
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrUnavailable, ctx.Err())
		case <-time.After(largeWait):
			return fmt.Errorf("%w: too many read large answers", ErrUnavailable)
		}
	}
	rest := &io.LimitedReader{R: body, N: limit.kept - int64(len(start))}
	if err := json.NewDecoder(io.MultiReader(bytes.NewReader(start), rest)).Decode(into); err != nil && (rest.N <= 0 || all.N <= 0) {
		return ErrTooLarge
	} else if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return nil
}
