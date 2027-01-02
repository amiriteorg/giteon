// Package pgtest gives tests an empty database on a real PostgreSQL, the version that Giteon runs on.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
)

var address string

// Run starts PostgreSQL in Docker, runs a package's tests, and removes it. Call it from TestMain.
func Run(m *testing.M) {
	code, err := run(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "PostgreSQL for the tests:", err)
		code = 1
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	_, self, _, _ := runtime.Caller(0)
	lock, err := os.ReadFile(filepath.Join(filepath.Dir(self), "../../infra/images.lock"))
	if err != nil {
		return 0, err
	}
	image := regexp.MustCompile(`(?m)^POSTGRES_IMAGE=(.+)$`).FindSubmatch(lock)
	if image == nil {
		return 0, fmt.Errorf("no POSTGRES_IMAGE in images.lock")
	}
	// Any password will do: the port is open to this machine only, and only for the length of the tests.
	id, err := docker("run", "--detach", "--rm", "--publish", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql",
		"--env", "POSTGRES_PASSWORD=test", string(image[1]), "-c", "fsync=off")
	if err != nil {
		return 0, err
	}
	defer func() { _, _ = docker("rm", "--force", "--volumes", id) }()
	if address, err = docker("port", id, "5432/tcp"); err != nil {
		return 0, err
	}
	pool, err := connect("postgres")
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		if err = pool.Ping(context.Background()); err == nil {
			return m.Run(), nil
		} else if time.Now().After(deadline) {
			return 0, err
		}
	}
}

// New returns a pool for a new, empty database. It goes away with the test, because all of them together would fill the memory.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	admin, err := connect("postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := "t" + strings.ReplaceAll(uuid.New().String(), "-", "")
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	pool, err := connect(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin, err := connect("postgres")
		if err != nil {
			t.Error(err)
			return
		}
		defer admin.Close()
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	return pool
}

func connect(database string) (*pgxpool.Pool, error) {
	return pgxpool.New(context.Background(), "postgres://postgres:test@"+address+"/"+database+"?sslmode=disable")
}

// docker uses the lab's VM if there is one, like infra/scripts/lib.sh.
func docker(args ...string) (string, error) {
	const lab = "colima-giteon-lab"
	if os.Getenv("DOCKER_HOST")+os.Getenv("DOCKER_CONTEXT") == "" && exec.Command("docker", "context", "inspect", lab).Run() == nil {
		args = append([]string{"--context", lab}, args...)
	}
	out, err := exec.Command("docker", args...).Output()
	if exit, ok := err.(*exec.ExitError); ok {
		err = fmt.Errorf("%w: %s", err, exit.Stderr)
	}
	return strings.TrimSpace(string(out)), err
}
