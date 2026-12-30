package ghic

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The contract says a source snapshot is a pack with one commit and no history, and that Git itself
// then proves the commit. This shows that with the commands the README names.
func TestSourceSnapshot(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			git := func(dir string, stdin []byte, args ...string) (string, error) {
				cmd := exec.CommandContext(t.Context(), "git", args...)
				cmd.Dir, cmd.Stdin = dir, bytes.NewReader(stdin)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
					"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
				out, err := cmd.Output()
				return string(out), err
			}
			must := func(dir string, stdin []byte, args ...string) string {
				t.Helper()
				out, err := git(dir, stdin, args...)
				if err != nil {
					t.Fatalf("git %v: %v", args, err)
				}
				return out
			}
			write := func(dir, name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			src, dst := t.TempDir(), t.TempDir()
			must(src, nil, "init", "-q", "--object-format="+format)
			write(src, "removed.txt", "was committed by mistake\n")
			must(src, nil, "add", "removed.txt")
			must(src, nil, "commit", "-qm", "one")
			old := strings.TrimSpace(must(src, nil, "rev-parse", "HEAD:removed.txt"))
			must(src, nil, "rm", "-q", "removed.txt")
			write(src, "app.txt", "current\n")
			must(src, nil, "add", "app.txt")
			must(src, nil, "commit", "-qm", "two")
			oid := strings.TrimSpace(must(src, nil, "rev-parse", "HEAD"))

			objects := oid + "\n" + must(src, nil, "rev-parse", oid+"^{tree}") + must(src, nil, "ls-tree", "-r", "-t", "--object-only", oid)
			pack := []byte(must(src, []byte(objects), "pack-objects", "-q", "--stdout"))

			must(dst, nil, "init", "-q", "--object-format="+format)
			write(filepath.Join(dst, ".git"), "shallow", oid+"\n")
			damaged := bytes.Clone(pack)
			damaged[len(damaged)/2] ^= 1
			if _, err := git(dst, damaged, "index-pack", "--stdin", "--strict"); err == nil {
				t.Error("Git accepted a damaged pack")
			}
			must(dst, pack, "index-pack", "--stdin", "--strict")
			must(dst, nil, "checkout", "-q", "--detach", oid)
			if got, err := os.ReadFile(filepath.Join(dst, "app.txt")); err != nil || string(got) != "current\n" {
				t.Errorf("checkout = %q, %v", got, err)
			}
			if _, err := git(dst, nil, "cat-file", "-e", old); err == nil {
				t.Error("the snapshot contains a file from an earlier commit")
			}
			if n := strings.TrimSpace(must(dst, nil, "rev-list", "--count", "HEAD")); n != "1" {
				t.Errorf("the snapshot has %s commits", n)
			}
		})
	}
}
