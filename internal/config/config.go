// Package config reads giteond's settings from the environment. Secrets are read from files, so they
// never show up in a process listing or in `docker inspect`.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
)

// Config is everything giteond needs to start.
type Config struct {
	Listen     string
	DBHost     string
	DBPort     string
	DBName     string
	DBUser     string
	DBPassword string

	URL              *url.URL // where browsers reach giteond
	ForgejoURL       *url.URL // where giteond reaches Forgejo
	ForgejoPublicURL *url.URL // where browsers reach it

	OAuthClientID     string // Giteon's registration with Forgejo
	OAuthClientSecret string
	TokenKey          []byte // encrypts people's Forgejo tokens in the database

	ReaderName, ReaderToken string   // Giteon's own account in Forgejo, for reading repositories that it follows
	WriterName, WriterToken string   // another one, for passing on what agents push
	WebhookURL              *url.URL // where Forgejo reaches giteond
}

// Load reads and validates the configuration. It reports every problem at once.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Listen: ListenAddress(getenv),
		DBPort: orDefault(getenv("GITEON_DB_PORT"), "5432"),
	}
	var errs []error
	required := func(key string) string {
		v := getenv(key)
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", key))
		}
		return v
	}
	c.DBHost = required("GITEON_DB_HOST")
	c.DBName = required("GITEON_DB_NAME")
	c.DBUser = required("GITEON_DB_USER")

	secret := func(key string) string {
		path := required(key)
		if path == "" {
			return ""
		}
		b, err := os.ReadFile(path)
		v := strings.TrimSpace(string(b))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		} else if v == "" {
			errs = append(errs, fmt.Errorf("%s: file is empty", key))
		}
		return v
	}
	c.DBPassword = secret("GITEON_DB_PASSWORD_FILE")
	if raw := secret("GITEON_OAUTH_CLIENT_FILE"); raw != "" {
		var ok bool
		if c.OAuthClientID, c.OAuthClientSecret, ok = strings.Cut(raw, ":"); !ok {
			errs = append(errs, errors.New("GITEON_OAUTH_CLIENT_FILE must hold <client id>:<client secret>"))
		}
	}
	account := func(key string) (name, token string) {
		raw := secret(key)
		name, token, ok := strings.Cut(raw, ":")
		if raw != "" && !ok {
			errs = append(errs, fmt.Errorf("%s must hold <account>:<token>", key))
		}
		return name, token
	}
	c.ReaderName, c.ReaderToken = account("GITEON_READER_FILE")
	c.WriterName, c.WriterToken = account("GITEON_WRITER_FILE")
	if raw := secret("GITEON_TOKEN_KEY_FILE"); raw != "" {
		var err error
		if c.TokenKey, err = hex.DecodeString(raw); err != nil || len(c.TokenKey) != 32 {
			errs = append(errs, errors.New("GITEON_TOKEN_KEY_FILE must hold 64 hexadecimal digits"))
		}
	}

	address := func(key string, schemes ...string) *url.URL {
		raw := required(key)
		if raw == "" {
			return nil
		}
		u, err := url.Parse(raw)
		if err != nil || !slices.Contains(schemes, u.Scheme) || u.Host == "" || u.User != nil {
			// The value is not echoed: a URL with credentials in it would end up in the log.
			errs = append(errs, fmt.Errorf("%s must be a URL with %s and without credentials", key, strings.Join(schemes, " or ")))
			return nil
		}
		return u
	}
	// Browsers accept the session cookie over HTTPS only.
	c.URL = address("GITEON_URL", "https")
	c.ForgejoPublicURL = address("GITEON_FORGEJO_PUBLIC_URL", "https")
	c.ForgejoURL = address("GITEON_FORGEJO_URL", "http", "https")
	c.WebhookURL = address("GITEON_WEBHOOK_URL", "http", "https")
	return c, errors.Join(errs...)
}

// ListenAddress is where giteond listens. The health check needs it without the rest.
func ListenAddress(getenv func(string) string) string {
	return orDefault(getenv("GITEON_LISTEN"), "127.0.0.1:8000")
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
