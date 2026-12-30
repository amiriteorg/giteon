// Package auth knows who is signed in. Forgejo checks passwords and second factors; Giteon gets tokens that act
// for the person and keeps them here. A browser gets a random session cookie and never sees a token.
package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/amiriteorg/giteon/internal/forge"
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
)

// Service signs people in and out.
type Service struct {
	db    *pgxpool.Pool
	forge *forge.Client
	box   cipher.AEAD
}

// New returns a service that encrypts tokens with key, which has 32 bytes.
func New(db *pgxpool.Pool, forge *forge.Client, key []byte) (*Service, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("the token key has %d bytes instead of 32", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Service{db: db, forge: forge, box: box}, nil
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
	tokens, err := s.forge.Exchange(r.Context(), query.Get("code"), verifier)
	if errors.Is(err, forge.ErrSignedOut) {
		return fmt.Errorf("%w: %w", ErrStale, err)
	} else if err != nil {
		return err
	}
	user, err := s.forge.User(r.Context(), tokens.Access)
	if err != nil {
		return err
	}
	sealed, err := s.seal(user.ID, tokens)
	if err != nil {
		return err
	}
	token := rand.Text()
	hash, ends := sha256.Sum256([]byte(token)), time.Now().Add(sessionLife)
	// Both of the first two wait for a refresh that is under way, so it can't put older tokens over these.
	err = pgx.BeginFunc(r.Context(), s.db, func(tx pgx.Tx) error {
		// Withdrawing consent ended the person's other sessions. A new consent must not bring them back.
		if _, err := tx.Exec(r.Context(), "DELETE FROM grants WHERE forge_user_id = $1 AND (consent_id <> $2 OR $2 = 0)",
			user.ID, tokens.Consent); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO grants (forge_user_id, consent_id, tokens, access_expires_at, expires_at)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (forge_user_id) DO UPDATE SET consent_id = excluded.consent_id,
			tokens = excluded.tokens, access_expires_at = excluded.access_expires_at, expires_at = excluded.expires_at`,
			user.ID, tokens.Consent, sealed, tokens.ExpiresAt, ends); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), "INSERT INTO sessions (token_sha256, forge_user_id, expires_at) VALUES ($1, $2, $3)",
			hash[:], user.ID, ends); err != nil {
			return err
		}
		// The browser's previous session, and everything that has run out.
		if _, err := tx.Exec(r.Context(), "DELETE FROM sessions WHERE token_sha256 = $1 OR expires_at < now()", sessionHash(r)); err != nil {
			return err
		}
		_, err := tx.Exec(r.Context(), "DELETE FROM grants WHERE expires_at < now()")
		return err
	})
	if err != nil {
		return err
	}
	setCookie(w, sessionCookie, token, sessionLife)
	return nil
}

// End signs this browser out. With a person's last session, their tokens go too.
func (s *Service) End(w http.ResponseWriter, r *http.Request) error {
	hash := sessionHash(r)
	err := pgx.BeginFunc(r.Context(), s.db, func(tx pgx.Tx) error {
		var user int64
		// The lock comes first, so that a sign-in in another browser is either finished or waits.
		err := tx.QueryRow(r.Context(), `SELECT forge_user_id FROM grants
			WHERE forge_user_id = (SELECT forge_user_id FROM sessions WHERE token_sha256 = $1) FOR UPDATE`, hash).Scan(&user)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), "DELETE FROM sessions WHERE token_sha256 = $1", hash); err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `DELETE FROM grants WHERE forge_user_id = $1
			AND NOT EXISTS (SELECT FROM sessions WHERE forge_user_id = $1 AND expires_at > now())`, user)
		return err
	})
	if err != nil {
		return err
	}
	setCookie(w, sessionCookie, "", -1)
	return nil
}

// Do calls ask with an access token of the person who sent the request. It returns forge.ErrSignedOut when
// nobody is signed in, and also when Forgejo says so: then all of the person's sessions end.
func (s *Service) Do(r *http.Request, ask func(ctx context.Context, access string) error) error {
	ctx, hash := r.Context(), sessionHash(r)
	if hash == nil {
		return forge.ErrSignedOut
	}
	var (
		user    int64
		sealed  []byte
		expires time.Time
	)
	err := s.db.QueryRow(ctx, `SELECT forge_user_id, tokens, access_expires_at FROM sessions JOIN grants USING (forge_user_id)
		WHERE token_sha256 = $1 AND sessions.expires_at > now()`, hash).Scan(&user, &sealed, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return forge.ErrSignedOut
	} else if err != nil {
		return err
	}
	if time.Until(expires) < margin {
		if sealed, err = s.refresh(ctx, user); err != nil {
			return err
		}
	}
	tokens, err := s.open(user, sealed)
	if err == nil {
		err = ask(ctx, tokens.Access)
	}
	if errors.Is(err, forge.ErrSignedOut) {
		// Only these tokens. The person may have signed in again in the meantime.
		if _, err := s.db.Exec(ctx, "DELETE FROM grants WHERE forge_user_id = $1 AND tokens = $2", user, sealed); err != nil {
			return err
		}
	}
	return err
}

// refresh replaces a person's tokens and returns the new ones, encrypted. A refresh token works only once, so
// one request does it while the others wait for the row.
func (s *Service) refresh(ctx context.Context, user int64) ([]byte, error) {
	// Once Forgejo has answered, the new tokens must be stored even if the browser has gone away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	var (
		sealed  []byte
		expires time.Time
		refused error
	)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT tokens, access_expires_at FROM grants WHERE forge_user_id = $1 FOR UPDATE", user).Scan(&sealed, &expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return forge.ErrSignedOut
		} else if err != nil || time.Until(expires) >= margin {
			return err
		}
		tokens, err := s.open(user, sealed)
		if err == nil {
			tokens, err = s.forge.Refresh(ctx, tokens.Refresh)
		}
		if errors.Is(err, forge.ErrSignedOut) {
			refused = err
			_, err := tx.Exec(ctx, "DELETE FROM grants WHERE forge_user_id = $1", user)
			return err
		} else if err != nil {
			return err
		}
		if sealed, err = s.seal(user, tokens); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE grants SET tokens = $2, access_expires_at = $3 WHERE forge_user_id = $1", user, sealed, tokens.ExpiresAt)
		return err
	})
	return sealed, errors.Join(err, refused)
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

// sessionHash is how a session is found. The database never holds what a browser would have to send.
func sessionHash(r *http.Request) []byte {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	hash := sha256.Sum256([]byte(c.Value))
	return hash[:]
}

func setCookie(w http.ResponseWriter, name, value string, life time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(life / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if life < 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}
