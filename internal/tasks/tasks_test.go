package tasks

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/amiriteorg/giteon/internal/compare"
	"github.com/amiriteorg/giteon/internal/forge"
)

// The forge counts lines in one way and writes them in another, so the numbers can differ although nothing is missing. And if
// anything is missing, nobody may believe that they have seen all of it. Git makes the changes here.
func TestComplete(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "diff.algorithm=histogram", "-c", "core.quotePath=false"}, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q")
	random := rand.New(rand.NewPCG(3, 4))
	words := []string{"}", "{", "", "return", "x = 1", "--- a", "+++ b", "if a {", "diff --git a/x b/x"}
	for i := range 20 {
		words = append(words, fmt.Sprint("word ", i))
	}
	text := func(n int) (lines []string) {
		for range n {
			lines = append(lines, words[random.IntN(len(words))])
		}
		return lines
	}
	write := func(name string, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shown := func(diff string, w forge.Work) bool {
		files, understood := compare.Read(diff)
		return understood && complete(diff, files, w)
	}
	const wrong = `{"message":"","url":"https://forge.example/api/swagger"}` + "\n"
	differ, cuts := 0, 0
	for round := range 30 {
		git("rm", "-q", "-r", "--ignore-unmatch", ".")
		var before [6][]string
		for i := range before {
			if before[i] = text([]int{0, 5, 60, 300}[random.IntN(4)]); random.IntN(5) == 0 {
				before[i] = []string{"", "\x00"}
			}
			write(fmt.Sprint("file ", i), strings.Join(before[i], "\n"))
		}
		git("add", "-A")
		git("commit", "-q", "--allow-empty", "-m", "before")
		for i, lines := range before {
			name := filepath.Join(dir, fmt.Sprint("file ", i))
			var err error
			switch random.IntN(10) {
			case 0:
				err = os.Remove(name)
			case 1:
				err = os.Rename(name, name+" \"moved\" é")
			case 2:
				if err = os.Remove(name); err == nil {
					err = os.Symlink("elsewhere", name)
				}
			case 3:
				err = os.Chmod(name, 0o700)
			case 4:
				write(fmt.Sprint("file ", i), "\x00")
			case 5:
				write(fmt.Sprint("file ", i), "")
			default:
				for range 1 + random.IntN(60) {
					if at := random.IntN(len(lines) + 1); at < len(lines) && random.IntN(2) == 0 {
						lines = append(lines[:at:at], lines[at+1:]...)
					} else {
						lines = append(lines[:at:at], append(text(1), lines[at:]...)...)
					}
				}
				write(fmt.Sprint("file ", i), strings.Join(lines, "\n"))
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("commit", "-q", "--allow-empty", "-m", "after")
		// As the forge does both.
		diff, numbers := git("diff", "-p", "HEAD~", "HEAD"), git("diff-tree", "--shortstat", "--find-renames", "HEAD~", "HEAD")
		var w forge.Work
		for word, into := range map[string]*int{"file": &w.Files, "insertion": &w.Additions, "deletion": &w.Deletions} {
			if found := regexp.MustCompile(`(\d+) ` + word).FindStringSubmatch(numbers); found != nil {
				*into, _ = strconv.Atoi(found[1])
			}
		}
		if !shown(diff, w) {
			t.Fatalf("round %d: all of it is there, and %+v:\n%s", round, w, diff)
		}
		added := 0
		files, _ := compare.Read(diff)
		for _, f := range files {
			added += f.Added
		}
		if added != w.Additions {
			differ++
		}
		for range 60 {
			if diff == "" {
				break
			}
			at := random.IntN(len(diff))
			if at > 0 && random.IntN(2) == 0 { // where a line ends
				at = strings.LastIndexByte(diff[:at], '\n') + 1
			}
			if cuts++; shown(diff[:at]+wrong, w) {
				t.Errorf("round %d: only %d of %d bytes are there, and nobody says so", round, at, len(diff))
			}
		}
	}
	t.Logf("%d broken ones; the forge counts other lines in %d of 30", cuts, differ)
	if differ == 0 || cuts < 1000 {
		t.Errorf("control: %d, %d", differ, cuts)
	}
}

// Without the forge's word that something went wrong, its numbers are left.
func TestCompleteByNumbers(t *testing.T) {
	const part = "@@ -%d +%d,2 @@\n-a\n+b\n+c\n"
	one := func(name string) string {
		return strings.ReplaceAll("diff --git a/NAME b/NAME\nindex 1234567..89abcde 100644\n--- a/NAME\n+++ b/NAME\n", "NAME", name)
	}
	parts := fmt.Sprintf(part, 1, 1) + fmt.Sprintf(part, 9, 10)
	mode := "diff --git a/z b/z\nold mode 100644\nnew mode 100755\n"
	w := forge.Work{Files: 3, Additions: 5, Deletions: 1} // other lines than below, but as many more
	w.Additions, w.Deletions = 8+3, 4+3
	for diff, want := range map[string]bool{
		one("x") + parts + one("y") + parts + mode:                                       true,
		one("x") + parts + one("y") + parts:                                              false,
		one("x") + parts + one("y") + fmt.Sprintf(part, 1, 1) + mode:                     false,
		one("x") + parts + one("y") + parts + mode + strings.ReplaceAll(mode, "z", "zz"): false,
		"": false,
	} {
		files, understood := compare.Read(diff)
		if !understood {
			t.Fatalf("not understood: %s", diff)
		}
		if got := complete(diff, files, w); got != want {
			t.Errorf("complete = %v, want %v:\n%s", got, want, diff)
		}
	}
}
