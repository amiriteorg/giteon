// Package forge talks to Forgejo, always as the person whose request is being answered. Forgejo decides what
// they may see, and nothing here remembers an earlier answer.
package forge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

var (
	// ErrSignedOut means that Forgejo no longer accepts the tokens: the person withdrew their consent, the
	// account is gone, or they were replaced.
	ErrSignedOut = errors.New("the forge does not accept the tokens")
	ErrForbidden = errors.New("the forge forbids it")
	ErrNotFound  = errors.New("the forge has no such thing, or does not say")
	// ErrUnavailable covers everything else, from a timeout to an answer that makes no sense.
	ErrUnavailable = errors.New("the forge did not answer as expected")
)

// Scopes is what a person consents to. Forgejo asks once and keeps the first answer until the person withdraws
// it, so this has to cover what Giteon will do for them and not only what it does today.
var scopes = []string{"read:user", "read:organization", "write:repository", "write:issue"}

// Tokens act for one person.
type Tokens struct {
	Access, Refresh string
	ExpiresAt       time.Time // of the access token
	// Consent changes when the person withdraws their consent and gives it again. 0 means that it can't be read.
	Consent int64
}

// Client reaches one Forgejo instance.
type Client struct {
	api   *url.URL
	oauth oauth2.Config
	http  *http.Client
}

// New returns a client. Browsers reach the forge at public, giteond at internal. Sign-ins return to callback.
func New(internal, public *url.URL, clientID, clientSecret, callback string) *Client {
	return &Client{
		api: internal.JoinPath("api/v1"),
		oauth: oauth2.Config{
			ClientID: clientID, ClientSecret: clientSecret, RedirectURL: callback, Scopes: scopes,
			Endpoint: oauth2.Endpoint{
				AuthURL:   public.JoinPath("login/oauth/authorize").String(),
				TokenURL:  internal.JoinPath("login/oauth/access_token").String(),
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		http: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// SignInURL is where a browser goes to sign in.
func (c *Client) SignInURL(state, verifier string) string {
	return c.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

// Exchange turns the code that a browser brought back into tokens.
func (c *Client) Exchange(ctx context.Context, code, verifier string) (Tokens, error) {
	return tokens(c.oauth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, c.http), code, oauth2.VerifierOption(verifier)))
}

// Refresh trades a refresh token for new tokens. The old one is used up, whether or not the answer arrives.
func (c *Client) Refresh(ctx context.Context, refresh string) (Tokens, error) {
	source := c.oauth.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, c.http), &oauth2.Token{RefreshToken: refresh})
	return tokens(source.Token())
}

func tokens(t *oauth2.Token, err error) (Tokens, error) {
	var refused *oauth2.RetrieveError
	switch {
	case errors.As(err, &refused) && refused.Response.StatusCode == http.StatusBadRequest &&
		(refused.ErrorCode == "invalid_grant" || refused.ErrorCode == "unauthorized_client"):
		return Tokens{}, fmt.Errorf("%w: %s: %s", ErrSignedOut, refused.ErrorCode, refused.ErrorDescription)
	case refused != nil: // without the body, which nobody has checked for secrets
		return Tokens{}, fmt.Errorf("%w: token endpoint: status %d, %s: %s", ErrUnavailable,
			refused.Response.StatusCode, refused.ErrorCode, refused.ErrorDescription)
	case err != nil:
		return Tokens{}, fmt.Errorf("%w: token endpoint: %w", ErrUnavailable, err)
	case t.RefreshToken == "" || t.Expiry.IsZero():
		return Tokens{}, fmt.Errorf("%w: token endpoint: no refresh token or no expiry", ErrUnavailable)
	}
	return Tokens{Access: t.AccessToken, Refresh: t.RefreshToken, ExpiresAt: t.Expiry, Consent: consent(t.AccessToken)}, nil
}

// consent reads from an access token, which is a JWT, which consent it belongs to. Nobody has to check the
// signature: the token came straight from Forgejo.
func consent(access string) int64 {
	var claims struct {
		Grant int64 `json:"gnt"`
	}
	parts := strings.Split(access, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return 0
	}
	return claims.Grant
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
	DefaultBranch string    `json:"default_branch"`
	ObjectFormat  string    `json:"object_format_name"`
	HTMLURL       string    `json:"html_url"`
	CloneURL      string    `json:"clone_url"`
	SSHURL        string    `json:"ssh_url"`
	UpdatedAt     time.Time `json:"updated_at"`
	Permissions   struct {
		Admin, Push, Pull bool
	} `json:"permissions"`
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
// page follows.
func (c *Client) Repositories(ctx context.Context, access string, order Order, page, limit int) (list []Repository, more bool, err error) {
	header, err := c.get(ctx, access, "user/repos", url.Values{
		"order_by": {string(order)}, "page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}, &list)
	if err != nil {
		return nil, false, err
	}
	total, err := strconv.Atoi(header.Get("X-Total-Count"))
	if err != nil {
		return nil, false, fmt.Errorf("%w: a list without its total", ErrUnavailable)
	}
	return list, page*limit < total, nil
}

// Repository returns one repository, or ErrNotFound if the person may not know that it exists.
func (c *Client) Repository(ctx context.Context, access string, id int64) (Repository, error) {
	var r Repository
	_, err := c.get(ctx, access, "repositories/"+strconv.FormatInt(id, 10), nil, &r)
	if err == nil && r.ID != id {
		err = fmt.Errorf("%w: another repository than asked for", ErrUnavailable)
	}
	return r, err
}

func (c *Client) get(ctx context.Context, access, path string, query url.Values, into any) (http.Header, error) {
	target := c.api.JoinPath(path)
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrSignedOut
	case http.StatusForbidden:
		return nil, ErrForbidden
	case http.StatusNotFound:
		return nil, ErrNotFound
	default:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(into); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return res.Header, nil
}
