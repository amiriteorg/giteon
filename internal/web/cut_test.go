package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Giteon reads only the beginning of a long diff. Wherever it ends, what the page says about a file has to be true for all of it.
func TestCutAnywhere(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "core.quotePath=false", "-c", "user.name=a", "-c", "user.email=a@example.invalid"}, args...)...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", args, out)
		}
		return string(out)
	}
	commit := func(files map[string]string) {
		t.Helper()
		git("rm", "-rq", "--ignore-unmatch", ".")
		for name, text := range files {
			mode := os.FileMode(0o644)
			if to, found := strings.CutPrefix(text, "link "); found {
				if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
				continue
			} else if text, found = strings.CutPrefix(text, "program "); found {
				mode = 0o755
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
				t.Fatal(err)
			}
		}
		git("add", ".")
		git("commit", "-qm", "x")
	}
	lines := strings.Repeat("one\ntwo\nthree\nfour\n", 10)
	git("init", "-q")
	commit(map[string]string{"a changed": lines, "b old": lines + "b\n", "c gone": "x\n", "d mode": "x\n", "e picture": "a\x00b", "f old": lines + "f\n", "g kind": "x\n",
		"h empty": "", "i\tquoted": "x\n", "z both": lines + "z\n"})
	commit(map[string]string{"a changed": strings.Replace(lines, "two\n", "zwei\n", 1) + "end", "b new": "new\n" + lines + "b\n", "d mode": "program x\n", "e picture": "a\x00c",
		"f new": lines + "f\n", "g kind": "link elsewhere", "i\tquoted": "y\n", "j empty": "", "k new": "program diff --git a/x b/x\n", "z new": "program " + lines + "Z\n"})
	diff := git("diff", "-M", "HEAD~1", "HEAD")
	address := func(name string) string { return "/" + escaped(name) }
	var full codeChange
	if full.read(diff, false, "", address); !full.Counted() || len(full.Files) != 12 {
		t.Fatalf("control: %d files of %s", len(full.Files), diff)
	}
	says := func(f changedFile) [4]string {
		if !f.Says() {
			return [4]string{}
		}
		return [4]string{string(f.Kind), f.Name, f.What, f.Mode}
	}
	for end := range len(diff) {
		var part codeChange
		part.read(diff[:end], true, "", address)
		if part.Counted() {
			t.Fatalf("after %d bytes, it counts what is there", end)
		}
		for i, f := range part.Files {
			whole := full.Files[i]
			if f.Open, whole.Open = false, false; !f.Cut {
				if !reflect.DeepEqual(f, whole) {
					t.Errorf("after %d bytes, file %d is %+v\nwant %+v", end, i, f, whole)
				}
				continue
			}
			if i != len(part.Files)-1 || f.Says() && says(f) != says(whole) || f.Address != "" && f.Address != whole.Address {
				t.Errorf("after %d bytes, the page says of file %d: %+v\nwant %+v", end, i, f, whole)
			}
			for n, p := range f.Parts {
				if p.Line != whole.Parts[n].Line {
					t.Errorf("after %d bytes, file %d has a part at line %d, want %d", end, i, p.Line, whole.Parts[n].Line)
				}
			}
		}
	}
}
