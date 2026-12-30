package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(t *testing.T, override map[string]string) func(string) string {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := map[string]string{
		"GITEON_DB_HOST": "db", "GITEON_DB_NAME": "giteon", "GITEON_DB_USER": "giteon",
		"GITEON_DB_PASSWORD_FILE": pw, "GITEON_FORGEJO_URL": "http://forgejo:3000",
	}
	for k, v := range override {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func TestLoad(t *testing.T) {
	c, err := Load(env(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.DBPassword != "s3cret" {
		t.Errorf("password = %q, want the file's content without its newline", c.DBPassword)
	}
	if c.Listen != "127.0.0.1:8000" {
		t.Errorf("default listen address = %q, want loopback", c.Listen)
	}
}

func TestLoadRejects(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ key, value, want string }{
		"missing host":         {"GITEON_DB_HOST", "", "GITEON_DB_HOST is required"},
		"missing secret file":  {"GITEON_DB_PASSWORD_FILE", "/nonexistent", "GITEON_DB_PASSWORD_FILE"},
		"empty secret file":    {"GITEON_DB_PASSWORD_FILE", empty, "file is empty"},
		"unsupported scheme":   {"GITEON_FORGEJO_URL", "ftp://forgejo", "http(s) URL"},
		"credentials in a URL": {"GITEON_FORGEJO_URL", "http://admin:hunter2@forgejo", "without credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(t, map[string]string{tc.key: tc.value}))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatal("the error message leaks a credential")
			}
		})
	}
}
