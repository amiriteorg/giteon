package compare

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type repository struct {
	*testing.T
	dir string
}

func (r repository) git(args ...string) (string, error) {
	cmd := exec.CommandContext(r.Context(), "git", args...)
	cmd.Dir = r.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r repository) must(args ...string) string {
	r.Helper()
	out, err := r.git(args...)
	if err != nil {
		r.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

// branch makes a branch from the first commit, with these files. An empty text deletes one.
func (r repository) branch(name string, files map[string]string) []File {
	r.Helper()
	r.must("switch", "-q", "-c", name, "first")
	r.write(files)
	r.must("commit", "-q", "--allow-empty", "-m", name)
	return r.read(r.must("diff", "-M", "first", name))
}

// read is for what Git has written, so all of it has to be understood.
func (r repository) read(diff string) []File {
	r.Helper()
	files, whole := Read(diff)
	if !whole {
		r.Errorf("not all of this is understood:\n%s", diff)
	}
	return files
}

func (r repository) write(files map[string]string) {
	r.Helper()
	for file, text := range files {
		path := filepath.Join(r.dir, file)
		if text == "" {
			_ = os.Remove(path)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			r.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			r.Fatal(err)
		}
	}
	r.must("add", "-A")
}

func newRepository(t *testing.T, files map[string]string) repository {
	r := repository{t, t.TempDir()}
	r.must("init", "-q", "-b", "main")
	r.write(files)
	r.must("commit", "-q", "-m", "first")
	r.must("tag", "first")
	return r
}

func lines(n int, change map[int]string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		if text, found := change[i]; found {
			b.WriteString(text)
		} else {
			fmt.Fprintf(&b, "line %d\n", i)
		}
	}
	return b.String()
}

func TestRead(t *testing.T) {
	r := newRepository(t, map[string]string{"a b/ä\t.txt": lines(30, nil), "gone": "x\n", "old name": lines(20, nil), "picture": "\x00\x01", "end": "no newline"})
	files := r.branch("work", map[string]string{"a b/ä\t.txt": lines(30, map[int]string{3: "--- three\n", 20: "", 28: "line 28\n+++ more\n"}), "gone": "",
		"old name": "", "new name": lines(20, map[int]string{2: "two\n"}), "picture": "\x00\x02", "end": "still none", "empty/new": "1\n"})
	got := map[string]string{}
	for _, f := range files {
		var changes []Span
		for _, p := range f.Parts {
			changes = append(changes, p.Changes...)
		}
		got[f.Name] = fmt.Sprint(f.Before, " ", f.Kind, " +", f.Added, " -", f.Removed, " ", changes)
	}
	want := map[string]string{
		"a b/ä\t.txt": "a b/ä\t.txt changed +2 -2 [{3 4} {20 21} {29 29}]",
		"gone":        "gone deleted +0 -1 [{1 2}]",
		"new name":    "old name renamed +1 -1 [{2 3}]",
		"picture":     "picture changed +0 -0 []",
		"end":         "end changed +1 -1 [{1 2}]",
		"empty/new":   " new +1 -0 [{1 1}]",
	}
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("%q: %q, want %q", name, got[name], want[name])
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d files: %v", len(got), got)
	}
}

// Lines don't say all that a change does.
func TestModes(t *testing.T) {
	r := newRepository(t, map[string]string{"file": "x\n", "run": "x\n", "stop": "x\n", "both": "x\n", "picture": "\x00\x01", "end": "x\n", "to link": lines(20, nil)})
	in := func(name string) string { return filepath.Join(r.dir, name) }
	link := func(to, name string) {
		_ = os.Remove(in(name))
		if err := os.Symlink(to, in(name)); err != nil {
			t.Fatal(err)
		}
	}
	mode := func(name string, mode os.FileMode) {
		if err := os.Chmod(in(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	mode("stop", 0o700)
	link("file", "link")
	r.must("add", "-A")
	r.must("commit", "-q", "--amend", "--no-edit")
	r.must("tag", "-f", "first")

	r.must("switch", "-q", "-c", "work", "first")
	r.write(map[string]string{"both": "y\n", "program": "x\n", "new picture": "\x00\x02", "end": "x"})
	mode("run", 0o700)
	mode("both", 0o700)
	mode("stop", 0o600)
	mode("program", 0o700)
	link("run", "link")
	link("/etc/passwd", "to link")
	if err := os.WriteFile(in("empty"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.must("add", "-A")
	r.must("update-index", "--add", "--cacheinfo", "160000,"+strings.TrimSpace(r.must("rev-parse", "first"))+",module")
	r.must("commit", "-q", "-m", "work")
	diff := r.must("diff", "-M", "first", "work")
	var got []string
	for _, f := range r.read(diff) {
		got = append(got, fmt.Sprintf("%s: %s %q to %q, %d parts, unseen %v", f.Name, f.Kind, f.Was, f.Mode, len(f.Parts), f.Unseen))
	}
	want := []string{
		`both: changed "100644" to "100755", 1 parts, unseen false`,
		`empty: new "" to "100644", 0 parts, unseen false`,
		`end: changed "100644" to "100644", 1 parts, unseen false`,
		`link: changed "120000" to "120000", 1 parts, unseen false`,
		`module: new "" to "160000", 1 parts, unseen false`,
		`new picture: new "" to "100644", 0 parts, unseen true`,
		`program: new "" to "100755", 1 parts, unseen false`,
		`run: changed "100644" to "100755", 0 parts, unseen false`,
		`stop: changed "100755" to "100644", 0 parts, unseen false`,
		`to link: deleted "100644" to "", 1 parts, unseen false`,
		`to link: new "" to "120000", 1 parts, unseen false`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s\nof\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), diff)
	}

	other := r.branch("other", map[string]string{"to link": lines(20, map[int]string{3: "x\n"}), "end": "x\ny\n"})
	rows := Together([][]File{r.read(diff), other, r.read(diff)})
	if len(rows) != len(want) {
		t.Errorf("%d rows for %d entries", len(rows), len(want))
	}
	for _, row := range rows {
		if row.Files[0] == nil || row.Files[2] == nil {
			t.Errorf("%s is missing", row.Name)
		} else if same := row.Files[1] == nil && row.Name != "new picture"; row.Same != same {
			t.Errorf("%s: same is %v", row.Name, row.Same)
		} else if meet := row.Files[1] != nil || row.Name == "new picture"; row.Meet != meet {
			t.Errorf("%s: meet is %v", row.Name, row.Meet)
		}
	}
}

func TestNothingIsLeftOut(t *testing.T) {
	files, whole := Read("diff --git a/one b/two\nsimilarity index 100%\nsomething new\ndiff --git a/x b/x\nindex 1234567..89abcde 100644\n")
	if len(files) != 2 || files[0].Name != "a/one b/two" || files[1].Name != "x" || !files[1].Unseen || whole {
		t.Errorf("got %+v, whole %v", files, whole)
	}
	const start, lines = "diff --git a/x b/x\nindex 1234567..89abcde 100644\n--- a/x\n+++ b/x\n", "@@ -1,2 +1,2 @@\n a\n-b\n+c\n"
	for diff, want := range map[string]bool{
		"":                              true,
		start + lines:                   true,
		start + lines + lines:           true,
		start + lines + start + lines:   true,
		start + lines + "\\ No newline": true,
		"diff --git a/x b/x\nnew file mode 100644\nindex 0000000..e69de29\n": true,
		"diff --git a/x b/x\nold mode 100644\nnew mode 100755\n":             true,
		start:                 false,
		start + start + lines: false,
		start + strings.TrimSuffix(lines, "+c\n"):                  false,
		start + strings.TrimSuffix(lines, "-b\n+c\n") + "+c\n+d\n": false, // one line too many
		start + "@@ -1,2 +1,2 @@\n a\n?b\n":                        false,
		start + lines + " d\n":                                     false,
		start + "@@ -1,2 +1,2 @@\n a\n+c\n+d\n-b\n":                false,
		start + lines + "old mode 100644\n":                        false,
		start + lines + "index 1234567..89abcde\n":                 false,
		start + lines + "{}\n":                                     false,
		"{}\n":                                                     false,
		"{}\n" + start + lines:                                     false,
	} {
		if _, whole := Read(diff); whole != want {
			t.Errorf("whole = %v, want %v: %q", whole, want, diff)
		}
	}
}

// The names that Git gives to nothing depend on the repository.
func TestEmptyFiles(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		r := repository{t, t.TempDir()}
		r.must("init", "-q", "-b", "main", "--object-format="+format)
		r.must("commit", "-q", "--allow-empty", "-m", "first")
		if err := os.WriteFile(filepath.Join(r.dir, "empty"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		r.must("add", "-A")
		r.must("commit", "-q", "-m", "second")
		for _, diff := range []string{r.must("diff", "HEAD~", "HEAD"), r.must("diff", "HEAD", "HEAD~"), r.must("diff", "--full-index", "HEAD~", "HEAD")} {
			if files := r.read(diff); len(files) != 1 || files[0].Name != "empty" || files[0].Unseen {
				t.Errorf("%s: %+v of %s", format, files, diff)
			}
		}
	}
}

// Whatever Git can't merge, Together has to say. Git decides here with real merges.
func TestMeetLikeGit(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	conflicts, clean, more := 0, 0, 0
	for round := range 40 {
		r := newRepository(t, map[string]string{"file": lines(12, nil)})
		change := func(who string) string {
			at := map[int]string{}
			for range 1 + random.IntN(2) {
				n := 1 + random.IntN(12)
				at[n] = []string{"", who + "\n", fmt.Sprintf("line %d\n%s\n", n, who), fmt.Sprintf("%s\nline %d\n", who, n)}[random.IntN(4)]
			}
			return lines(12, at)
		}
		a, b := r.branch("a", map[string]string{"file": change("a")}), r.branch("b", map[string]string{"file": change("b")})
		_, err := r.git("merge", "-q", "--no-edit", "a")
		rows := Together([][]File{a, b})
		if len(rows) != 1 {
			t.Fatalf("round %d: %d rows", round, len(rows))
		}
		switch meet := rows[0].Meet; {
		case err != nil && !meet:
			t.Errorf("round %d: Git can't merge this, and nothing says so:\n%s\n%s", round, r.must("diff", "first", "a"), r.must("diff", "first", "b"))
		case err != nil:
			conflicts++
		case meet:
			more++
		default:
			clean++
		}
	}
	t.Logf("%d conflicts, %d clean, %d only here", conflicts, clean, more)
	if conflicts < 5 || clean < 5 || more > 4 {
		t.Errorf("control: %d conflicts, %d clean, and %d only here", conflicts, clean, more)
	}
}

func TestTogether(t *testing.T) {
	r := newRepository(t, map[string]string{"same": lines(9, nil), "far": lines(30, nil), "near": lines(9, nil), "moved": lines(20, nil), "picture": "\x00\x01"})
	a := r.branch("a", map[string]string{"same": lines(9, map[int]string{4: "x\n"}), "far": lines(30, map[int]string{2: "a\n"}), "near": lines(9, map[int]string{4: "a\n"}),
		"moved": "", "there": lines(20, nil), "picture": "\x00\x02", "only a": "a\n", "both": "a\n"})
	b := r.branch("b", map[string]string{"same": lines(9, map[int]string{4: "x\n"}), "far": lines(30, map[int]string{25: "b\n"}), "near": lines(9, map[int]string{4: "b\n"}),
		"moved": lines(20, map[int]string{3: "b\n"}), "picture": "\x00\x03", "both": "b\n"})
	var got []string
	for _, row := range Together([][]File{a, nil, b}) {
		if len(row.Files) != 3 || row.Files[1] != nil {
			t.Errorf("%s has %d files", row.Name, len(row.Files))
		}
		got = append(got, fmt.Sprint(row.Name, " ", row.Files[0] != nil, " ", row.Files[2] != nil, " same ", row.Same, " meet ", row.Meet))
	}
	want := []string{
		"both true true same false meet true", "near true true same false meet true", "picture true true same false meet true",
		"far true true same false meet false", "moved true true same false meet false", "only a true false same false meet false", "same true true same true meet false",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Two changes with the same lines can still differ in what the file is afterwards.
func TestSameButForTheMode(t *testing.T) {
	r := newRepository(t, map[string]string{"file": "x\n"})
	a := r.branch("a", map[string]string{"file": "y\n"})
	b := r.branch("b", map[string]string{"file": "y\n"})
	if rows := Together([][]File{a, b}); len(rows) != 1 || !rows[0].Same || rows[0].Meet {
		t.Errorf("control: %+v", rows)
	}
	if err := os.Chmod(filepath.Join(r.dir, "file"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.must("commit", "-q", "-a", "--amend", "--no-edit")
	if rows := Together([][]File{a, r.read(r.must("diff", "first", "b"))}); len(rows) != 1 || rows[0].Same || !rows[0].Meet {
		t.Errorf("one also makes it a program: %+v", rows)
	}
}

// Files can also collide because of their names.
func TestMeetInNames(t *testing.T) {
	x, z := lines(20, nil), strings.ReplaceAll(lines(20, nil), "line", "word")
	for name, tc := range map[string]struct {
		changes  [2]map[string]string
		conflict bool
	}{
		"one renames to a name that the other makes": {[2]map[string]string{{"x": "", "y": x}, {"y": "mine\n"}}, true},
		"both rename to the same name":               {[2]map[string]string{{"x": "", "y": x}, {"z": "", "y": z}}, true},
		"one renames to a folder of the other's":     {[2]map[string]string{{"x": "", "n": x}, {"x": "", "n/x": x}}, true},
		"one makes a file, the other a folder":       {[2]map[string]string{{"n": "file\n"}, {"n/a/b": "in it\n"}}, true},
		"two files (control)":                        {[2]map[string]string{{"n": "a\n"}, {"na/n": "b\n"}}, false},
		"the same rename (control)":                  {[2]map[string]string{{"x": "", "y": x}, {"x": "", "y": x}}, false},
		"two files in a folder (control)":            {[2]map[string]string{{"n/a": "a\n", "n/c": "c\n"}, {"n/b": "b\n"}}, false},
	} {
		r := newRepository(t, map[string]string{"x": x, "z": z})
		a, b := r.branch("a", tc.changes[0]), r.branch("b", tc.changes[1])
		_, err := r.git("merge", "-q", "--no-edit", "a")
		meet := slices.ContainsFunc(Together([][]File{a, b}), func(row Row) bool { return row.Meet })
		if meet != tc.conflict || (err != nil) != tc.conflict {
			t.Errorf("%s: meet is %v, and Git says %v", name, meet, err)
		}
	}
}

// Others write what is in a diff.
func FuzzRead(f *testing.F) {
	f.Add("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1 @@ f\n a\n-b\n\\ No newline at end of file\n")
	f.Add("@@ -1 +1 @@\ndiff --git \"a/\\303\" b/\n@@ -0,0 +99999999999999999999 @@\n+\n")
	f.Fuzz(func(t *testing.T, diff string) {
		files, _ := Read(diff)
		more, _ := Read(diff + "x")
		Together([][]File{files, more, files})
	})
}
