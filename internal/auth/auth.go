// Package auth knows who is signed in. Forgejo checks passwords and second factors; Giteon gets tokens that act
// for the person and keeps them here. A browser gets a random session cookie and never sees a token.
package auth

import (
	"context"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/seal"
)

var (
	// ErrStale means that the browser came back from a sign-in that it didn't start, or started long ago.
	ErrStale = errors.New("no sign-in is waiting for this answer")
	// ErrDeclined means that the person did not let Giteon act for them.
	ErrDeclined = errors.New("the person did not consent")
)

const (
	// The prefix makes browsers refuse a cookie that another host set, or that would travel without TLS.
	sessionCookie = "__Host-giteon-session"
	signInCookie  = "__Host-giteon-signin"

	sessionLife = 14 * 24 * time.Hour
	signInLife  = 10 * time.Minute
	// An access token that ends sooner than this is replaced first.
	margin = time.Minute
	// Once Forgejo has handed out new tokens, the old ones are dead. So storing them goes on without the browser.
	finishing = 20 * time.Second
)

// Service signs people in and out.
type Service struct {
	db         *pgxpool.Pool
	forge      *forge.Client
	box        cipher.AEAD
	sessionKey []byte
	refreshes  singleflight.Group
}

// New returns a service. The key protects tokens and sessions in the database. With another key, everybody has to
// sign in again.
func New(db *pgxpool.Pool, forge *forge.Client, key []byte) (*Service, error) {
	sessionKey, err := seal.Key(key, "giteon sessions")
	if err != nil {
		return nil, err
	}
	box, err := seal.New(key, "giteon tokens")
	if err != nil {
		return nil, err
	}
	return &Service{db: db, forge: forge, box: box, sessionKey: sessionKey}, nil
}

// Begin starts a sign-in and returns the address where the browser continues.
func (s *Service) Begin(w http.ResponseWriter) string {
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	setCookie(w, signInCookie, state+"."+verifier, signInLife)
	return s.forge.SignInURL(state, verifier)
}

// Finish completes a sign-in when the browser comes back, and gives the browser a new session.
func (s *Service) Finish(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	var state, verifier string
	if c, err := r.Cookie(signInCookie); err == nil {
		state, verifier, _ = strings.Cut(c.Value, ".")
	}
	setCookie(w, signInCookie, "", -1)
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(query.Get("state"))) != 1 {
		return ErrStale
	}
	if query.Get("error") == "access_denied" {
		return ErrDeclined
	}
	if query.Get("code") == "" {
		return ErrStale
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), finishing)
	defer cancel()
	user, tokens, err := s.forge.Exchange(ctx, query.Get("code"), verifier)
	if errors.Is(err, forge.ErrSignedOut) {
		return fmt.Errorf("%w: %w", ErrStale, err)
	} else if err != nil {
		return err
	}
	sealed, err := s.seal(user, tokens)
	if err != nil {
		return err
	}
	cookie := strconv.FormatInt(user, 10) + "." + rand.Text()
	ends := time.Now().Add(sessionLife)
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Withdrawing consent ended the person's other sessions. A new consent must not bring them back.
		if _, err := tx.Exec(ctx, "DELETE FROM grants WHERE forge_user_id = $1 AND (consent_id <> $2 OR $2 = 0)", user, tokens.Consent); err != nil {
			return err
		}
		// Another browser of the same person may have got newer tokens and stored them first.
		if _, err := tx.Exec(ctx, `INSERT INTO grants (forge_user_id, consent_id, counter, tokens, access_expires_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (forge_user_id) DO UPDATE SET counter = excluded.counter,
			tokens = excluded.tokens, access_expires_at = excluded.access_expires_at, expires_at = excluded.expires_at
			WHERE grants.counter < excluded.counter`,
			user, tokens.Consent, tokens.Counter, sealed, tokens.ExpiresAt, ends); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO sessions (id, forge_user_id, expires_at) VALUES ($1, $2, $3)", s.sessionID(cookie), user, ends)
		return err
	})
	if err != nil {
		return err
	}
	setCookie(w, sessionCookie, cookie, sessionLife)
	return s.end(ctx, r) // the browser's previous session, which may be somebody else's
}

// End signs this browser out. With a person's last session, their tokens go too, unless they have agents that need them.
func (s *Service) End(w http.ResponseWriter, r *http.Request) error {
	if err := s.end(r.Context(), r); err != nil {
		return err
	}
	setCookie(w, sessionCookie, "", -1)
	return nil
}

func (s *Service) end(ctx context.Context, r *http.Request) error {
	user, id := s.session(r)
	if id == nil {
		return nil
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The lock comes first, so that a sign-in in another browser is either finished or waits.
		if _, err := tx.Exec(ctx, "SELECT FROM grants WHERE forge_user_id = $1 FOR UPDATE", user); err != nil {
			return err
		}
		ended, err := tx.Exec(ctx, "DELETE FROM sessions WHERE id = $1 AND forge_user_id = $2", id, user)
		if err != nil || ended.RowsAffected() == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM grants WHERE forge_user_id = $1
			AND NOT EXISTS (SELECT FROM sessions WHERE forge_user_id = $1 AND expires_at > now())
			AND forge_user_id NOT IN (SELECT owner_id FROM agent_owners)`, user)
		if err != nil {
			return err
		}
		// Then they go with the last agent.
		_, err = tx.Exec(ctx, `UPDATE grants SET expires_at = now() WHERE forge_user_id = $1
			AND NOT EXISTS (SELECT FROM sessions WHERE forge_user_id = $1 AND expires_at > now())`, user)
		return err
	})
}

// Sweep deletes what has run out.
func (s *Service) Sweep(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM grants WHERE expires_at < now() AND forge_user_id NOT IN (SELECT owner_id FROM agent_owners)"); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "DELETE FROM sessions WHERE expires_at < now()")
	return err
}

// Do calls ask with an access token of the person who sent the request. It returns forge.ErrSignedOut when
// nobody is signed in, and when Forgejo refuses the tokens. That deletes nothing, because Forgejo also refuses
// them when it has trouble of its own. If the person did withdraw their consent, it refuses them for good.
func (s *Service) Do(r *http.Request, ask func(ctx context.Context, access string) error) error {
	ctx := r.Context()
	user, id := s.session(r)
	if id == nil {
		return forge.ErrSignedOut
	}
	var (
		sealed  []byte
		expires time.Time
	)
	err := s.db.QueryRow(ctx, `SELECT tokens, access_expires_at FROM sessions JOIN grants USING (forge_user_id)
		WHERE id = $1 AND forge_user_id = $2 AND sessions.expires_at > now()`, id, user).Scan(&sealed, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return forge.ErrSignedOut
	} else if err != nil {
		return err
	}
	return s.with(ctx, user, sealed, expires, ask)
}

// As calls ask with an access token of a person who hasn't asked for anything at the moment. It is for what they have
// let an agent do. It returns forge.ErrSignedOut if Giteon has no tokens, or if Forgejo refuses them.
func (s *Service) As(ctx context.Context, user int64, ask func(ctx context.Context, access string) error) error {
	var (
		sealed  []byte
		expires time.Time
	)
	err := s.db.QueryRow(ctx, "SELECT tokens, access_expires_at FROM grants WHERE forge_user_id = $1", user).Scan(&sealed, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return forge.ErrSignedOut
	} else if err != nil {
		return err
	}
	return s.with(ctx, user, sealed, expires, ask)
}

func (s *Service) with(ctx context.Context, user int64, sealed []byte, expires time.Time, ask func(ctx context.Context, access string) error) (err error) {
	if time.Until(expires) < margin {
		sealed, err = s.refresh(ctx, user)
		if err != nil {
			return err
		}
	}
	tokens, err := s.open(user, sealed)
	if err != nil {
		return err
	}
	return ask(ctx, tokens.Access)
}

// refresh replaces a person's tokens and returns the new ones, encrypted. A refresh token works only once, so
// requests at the same time share one refresh. No database connection waits for Forgejo.
func (s *Service) refresh(ctx context.Context, user int64) ([]byte, error) {
	sealed, err, _ := s.refreshes.Do(strconv.FormatInt(user, 10), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishing)
		defer cancel()
		var (
			sealed  []byte
			expires time.Time
		)
		err := s.db.QueryRow(ctx, "SELECT tokens, access_expires_at FROM grants WHERE forge_user_id = $1", user).Scan(&sealed, &expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, forge.ErrSignedOut
		} else if err != nil {
			return nil, err
		}
		if time.Until(expires) >= margin { // somebody else's refresh has just ended
			return sealed, nil
		}
		tokens, err := s.open(user, sealed)
		if err != nil {
			return nil, err
		}
		if tokens, err = s.forge.Refresh(ctx, tokens.Refresh); err != nil {
			return nil, err
		}
		if sealed, err = s.seal(user, tokens); err != nil {
			return nil, err
		}
		// Unless a sign-in has stored newer ones in the meantime.
		_, err = s.db.Exec(ctx, `UPDATE grants SET tokens = $2, access_expires_at = $3, counter = $4
			WHERE forge_user_id = $1 AND consent_id = $5 AND counter < $4`, user, sealed, tokens.ExpiresAt, tokens.Counter, tokens.Consent)
		return sealed, err
	})
	if err != nil {
		return nil, err
	}
	return sealed.([]byte), nil
}

// seal encrypts tokens and binds them to the person, so that a row can't be passed off as somebody else's.
func (s *Service) seal(user int64, t forge.Tokens) ([]byte, error) {
	plain, err := json.Marshal([]string{t.Access, t.Refresh})
	if err != nil {
		return nil, err
	}
	return s.box.Seal(nil, nil, plain, owner(user)), nil
}

func (s *Service) open(user int64, sealed []byte) (forge.Tokens, error) {
	plain, err := s.box.Open(nil, nil, sealed, owner(user))
	var pair []string
	if err == nil {
		err = json.Unmarshal(plain, &pair)
	}
	if err != nil || len(pair) != 2 {
		// The key was changed, so the person has to sign in again.
		return forge.Tokens{}, fmt.Errorf("%w: they can't be decrypted", forge.ErrSignedOut)
	}
	return forge.Tokens{Access: pair[0], Refresh: pair[1]}, nil
}

func owner(user int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(user)) }

// session returns whose session the request's cookie claims to be, and the id of the session in the database. The id
// covers both, so nobody without the key can make a session, or give one to somebody else, by writing to the database.
func (s *Service) session(r *http.Request) (user int64, id []byte) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0, nil
	}
	claimed, _, _ := strings.Cut(c.Value, ".")
	if user, err = strconv.ParseInt(claimed, 10, 64); err != nil || user <= 0 {
		return 0, nil
	}
	return user, s.sessionID(c.Value)
}

// HasSession says whether a browser was signed in. That can have ended.
func (s *Service) HasSession(r *http.Request) bool {
	_, id := s.session(r)
	return id != nil
}

func (s *Service) sessionID(cookie string) []byte {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(cookie))
	return mac.Sum(nil)
}

func setCookie(w http.ResponseWriter, name, value string, life time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(life / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if life < 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}
