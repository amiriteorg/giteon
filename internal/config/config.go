// Package config reads giteond's settings from the environment. Secrets are read from files, so they
// never show up in a process listing or in `docker inspect`.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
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
	ForgejoURL *url.URL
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

	if path := required("GITEON_DB_PASSWORD_FILE"); path != "" {
		b, err := os.ReadFile(path)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("GITEON_DB_PASSWORD_FILE: %w", err))
		case strings.TrimSpace(string(b)) == "":
			errs = append(errs, errors.New("GITEON_DB_PASSWORD_FILE: file is empty"))
		default:
			c.DBPassword = strings.TrimSpace(string(b))
		}
	}

	if raw := required("GITEON_FORGEJO_URL"); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			// The value is not echoed: a URL with credentials in it would end up in the log.
			errs = append(errs, errors.New("GITEON_FORGEJO_URL must be an http(s) URL without credentials"))
		} else {
			c.ForgejoURL = u
		}
	}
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
