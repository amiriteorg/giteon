package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func file(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func env(t *testing.T, override map[string]string) func(string) string {
	t.Helper()
	m := map[string]string{
		"GITEON_DB_HOST": "db", "GITEON_DB_NAME": "giteon", "GITEON_DB_USER": "giteon",
		"GITEON_DB_PASSWORD_FILE":   file(t, "s3cret\n"),
		"GITEON_OAUTH_CLIENT_FILE":  file(t, "an-id:a-secret"),
		"GITEON_TOKEN_KEY_FILE":     file(t, strings.Repeat("0a", 32)),
		"GITEON_READER_FILE":        file(t, "giteon:a-token"),
		"GITEON_WRITER_FILE":        file(t, "giteon-agents:another-token"),
		"GITEON_WEBHOOK_URL":        "http://giteond:8000/internal/webhooks/forge",
		"GITEON_URL":                "https://giteon.example",
		"GITEON_FORGEJO_URL":        "http://forgejo:3000",
		"GITEON_FORGEJO_PUBLIC_URL": "https://git.giteon.example",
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
	if c.OAuthClientID != "an-id" || c.OAuthClientSecret != "a-secret" || len(c.TokenKey) != 32 {
		t.Errorf("client %q, %q and a key of %d bytes", c.OAuthClientID, c.OAuthClientSecret, len(c.TokenKey))
	}
	if c.WriterName != "giteon-agents" || c.WriterToken != "another-token" {
		t.Errorf("writer %q, %q", c.WriterName, c.WriterToken)
	}
	if c.ReaderName != "giteon" || c.ReaderToken != "a-token" {
		t.Errorf("reader %q, %q", c.ReaderName, c.ReaderToken)
	}
	if c.Listen != "127.0.0.1:8000" {
		t.Errorf("default listen address = %q, want loopback", c.Listen)
	}
}

func TestLoadRejects(t *testing.T) {
	for name, tc := range map[string]struct{ key, value, want string }{
		"missing host":         {"GITEON_DB_HOST", "", "GITEON_DB_HOST is required"},
		"missing secret file":  {"GITEON_DB_PASSWORD_FILE", "/nonexistent", "GITEON_DB_PASSWORD_FILE"},
		"empty secret file":    {"GITEON_DB_PASSWORD_FILE", file(t, "\n"), "file is empty"},
		"half a client":        {"GITEON_OAUTH_CLIENT_FILE", file(t, "hunter2"), "<client id>:<client secret>"},
		"half a reader":        {"GITEON_READER_FILE", file(t, "hunter2"), "<account>:<token>"},
		"short key":            {"GITEON_TOKEN_KEY_FILE", file(t, "0a0a"), "64 hexadecimal digits"},
		"cookies without TLS":  {"GITEON_URL", "http://giteon.example", "a URL with https"},
		"unsupported scheme":   {"GITEON_FORGEJO_URL", "ftp://forgejo", "http or https"},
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
