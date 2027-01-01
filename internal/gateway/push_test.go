package gateway

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
)

const (
	none = "0000000000000000000000000000000000000000"
	one  = "1111111111111111111111111111111111111111"
)

func line(text string) string { return fmt.Sprintf("%04x%s", len(text)+4, text) }

func TestReadPush(t *testing.T) {
	first := none + " " + one + " refs/heads/agents/a/x\x00 report-status-v2 side-band-64k agent=git/2.52"
	second := one + " " + none + " refs/heads/main"
	many := func(n int) (list string, refs []string) {
		asks := "\x00report-status"
		for i := range n {
			refs = append(refs, fmt.Sprintf("refs/heads/%04d", i))
			list, asks = list+line(none+" "+one+" "+refs[i]+asks), ""
		}
		return list, refs
	}
	some, refs := many(500)
	tooMany, _ := many(700)
	for name, tc := range map[string]struct {
		sent string
		refs []string // nil: refused
	}{
		"one":                              {line(first) + "0000PACK", []string{"refs/heads/agents/a/x"}},
		"two":                              {line(first) + line(second) + "0000PACK", []string{"refs/heads/agents/a/x", "refs/heads/main"}},
		"with a line end":                  {line(second+"\x00report-status\n") + "0000", []string{"refs/heads/main"}},
		"from a shallow clone":             {line("shallow "+one) + line(first) + "0000PACK", []string{"refs/heads/agents/a/x"}},
		"SHA-256":                          {line(strings.Repeat("0", 64)+" "+strings.Repeat("1", 64)+" refs/heads/x\x00report-status") + "0000", []string{"refs/heads/x"}},
		"nothing":                          {"0000", []string{}},
		"no end":                           {line(first), nil},
		"cut off":                          {line(first)[:50], nil},
		"no length":                        {"zzzz" + first, nil},
		"a sign in the length":             {"+0f0" + first, nil},
		"a special length":                 {"0001" + line(first) + "0000", nil},
		"an empty line":                    {"0004" + line(first) + "0000", nil},
		"capabilities later":               {line(second) + line(first) + "0000", nil},
		"capabilities twice":               {line(first+"\x00push-options") + "0000", nil},
		"a name after the capabilities":    {line(none+" "+one+" refs/heads/agents/a/x\x00refs/heads/main report-status") + "0000", []string{"refs/heads/agents/a/x"}},
		"shallow after a command":          {line(first) + line("shallow "+one) + "0000", nil},
		"shallow with something else":      {line("shallow "+one+" "+one) + line(first) + "0000", nil},
		"no ref":                           {line(none+" "+one+" HEAD") + "0000", nil},
		"a short object":                   {line("0 1 refs/heads/x") + "0000", nil},
		"capital letters":                  {line(strings.Repeat("A", 40)+" "+one+" refs/heads/x") + "0000", nil},
		"two lengths":                      {line(none+" "+strings.Repeat("1", 64)+" refs/heads/x") + "0000", nil},
		"a space in the name":              {line(none+" "+one+" refs/heads/agents/a/x refs/heads/main") + "0000", nil},
		"a line end in the name":           {line(none+" "+one+" refs/heads/agents/a/x\nrefs/heads/main") + "0000", nil},
		"a signed push":                    {line("push-cert\x00push-options") + line("certificate version 0.1\n") + "0000", nil},
		"500 refs":                         {some + "0000PACK", refs},
		"more than 64 KiB of refs":         {tooMany + "0000", nil},
		"a line that says it is very long": {"ffff" + first, nil},
		"a ref twice":                      {line(first) + line(second) + line(none+" "+one+" refs/heads/main") + "0000", nil},
		"no wish for a report":             {line(none+" "+one+" refs/heads/x\x00side-band-64k") + "0000", nil},
		"no wish for anything":             {line(second) + "0000", nil},
		"more than deletions":              {line(second+"\x00report-status") + "0000PACK", nil},
		"a space that Git knows":           {line(first+" \vpush-options") + "0000", nil},
		"a space that Git doesn't know":    {line(first+"\u00a0push-options") + "0000", nil},
		"a letter in the capabilities":     {line(first+" agent=gît") + "0000", nil},
	} {
		t.Run(name, func(t *testing.T) {
			body := bufio.NewReader(strings.NewReader(tc.sent))
			p, err := readPush(body)
			if tc.refs == nil {
				if !errors.Is(err, errPush) {
					t.Fatalf("read %q, %v; want a refusal", p.refs, err)
				}
				return
			}
			if err != nil || !slices.Equal(p.refs, tc.refs) {
				t.Fatalf("read %q, %v; want %q", p.refs, err, tc.refs)
			}
			if rest, _ := io.ReadAll(body); string(p.raw)+string(rest) != tc.sent {
				t.Error("what goes on to the forge isn't what came")
			}
		})
	}
}

func TestUnoffered(t *testing.T) {
	const service, sha = "001f# service=git-receive-pack\n0000", one + " refs/heads/main\x00report-status delete-refs "
	more := line(one+" refs/heads/x\x00 push-options\n") + "0000"
	for name, tc := range map[string]struct{ offer, want string }{
		"in the middle":         {service + line(sha+"push-options agent=git/2.55.0\n") + more, service + line(sha+"agent=git/2.55.0\n") + more},
		"at the end":            {service + line(sha+"quiet push-options\n") + more, service + line(sha+"quiet\n") + more},
		"in an empty one":       {service + line(none+" capabilities^{}\x00push-options atomic\n") + "0000", service + line(none+" capabilities^{}\x00atomic\n") + "0000"},
		"not there":             {service + line(sha+"agent=git/push-options\n") + more, service + line(sha+"agent=git/push-options\n") + more},
		"without a newline":     {service + line(sha+"push-options quiet") + more, service + line(sha+"quiet") + more},
		"as long as can be":     {service + line(sha+strings.Repeat("x", 65531-len(sha))) + more, service + line(sha+strings.Repeat("x", 65531-len(sha))) + more},
		"nothing at all":        {"", ""},
		"only the service":      {service, service},
		"something else":        {"<html>push-options</html>", "<html>push-options</html>"},
		"it breaks off":         {service + "00f0" + sha + "push-options", service + "00f0" + sha + "push-options"},
		"it breaks off at once": {"00", "00"},
	} {
		for how, reader := range map[string]func(io.Reader) io.Reader{"": func(r io.Reader) io.Reader { return r }, ", byte by byte": iotest.OneByteReader} {
			if got, err := io.ReadAll(unoffered(reader(strings.NewReader(tc.offer)))); err != nil || string(got) != tc.want {
				t.Errorf("%s%s: %q, want %q, %v", name, how, got, tc.want, err)
			}
		}
	}
	broken := errors.New("broken")
	if got, err := io.ReadAll(unoffered(io.MultiReader(strings.NewReader(service), iotest.ErrReader(broken)))); string(got) != service || !errors.Is(err, broken) {
		t.Errorf("the forge breaks off: %q, %v", got, err)
	}
}

// What the forge has done is only what it says. Everything else is unknown.
func TestTaken(t *testing.T) {
	const a, b = "refs/heads/agents/a/x", "refs/heads/agents/a/y"
	band := func(n byte, text string) string { return line(string(n) + text) }
	report := line("unpack ok\n") + line("ok "+a+"\n") + line("ng "+b+" hook declined\n") + "0000"
	for name, tc := range map[string]struct{ capabilities, answer, want string }{
		"both":                       {"report-status", report, "x yes, y no"},
		"in a band":                  {"report-status side-band-64k", band(2, "working\n") + band(1, report) + "0000", "x yes, y no"},
		"without that band":          {"side-band report-status", report, "x yes, y no"}, // Git's server doesn't know this one
		"in two parts":               {"report-status-v2 side-band-64k", band(1, report[:30]) + band(2, "ok "+b) + band(1, report[30:]) + "0000", "x yes, y no"},
		"with options":               {"report-status-v2", line("unpack ok\n") + line("ok "+a+"\n") + line("option refname refs/for/main\n") + "0000", "x yes, y ?"},
		"nothing unpacked":           {"report-status", line("unpack index-pack failed\n") + line("ng "+a+" unpacker error\n") + line("ng "+b+" unpacker error\n") + "0000", "x no, y no"},
		"without line ends":          {"report-status", line("unpack ok") + line("ok "+a) + line("ok "+b) + "0000", "x yes, y yes"},
		"cut off":                    {"report-status", report[:len(report)-30], "x yes, y ?"},
		"cut off at once":            {"report-status", report[:20], ""},
		"another ref":                {"report-status", line("unpack ok\n") + line("ok refs/heads/z\n") + "0000", ""},
		"neither yes nor no":         {"report-status", line("unpack ok\n") + line("maybe "+a+"\n") + "0000", ""},
		"only progress":              {"report-status side-band-64k", band(2, report) + "0000", ""},
		"an error":                   {"report-status side-band-64k", band(3, "ok "+a) + "0000", ""},
		"a report in the first line": {"report-status", line("ok "+a+"\n") + "0000", ""},
		"nothing":                    {"report-status", "", ""},
		"something else":             {"report-status", "<html>ok " + a, ""},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := readPush(bufio.NewReader(strings.NewReader(line(none+" "+one+" "+a+"\x00"+tc.capabilities) + line(one+" "+none+" "+b) + "0000")))
			if err != nil {
				t.Fatal(err)
			}
			var said answer
			for part := range slices.Chunk([]byte(tc.answer), 7) {
				_, _ = said.Write(part)
			}
			var got []string
			for _, r := range p.taken(said.kept) {
				how := "?"
				if r.Taken != nil {
					how = map[bool]string{true: "yes", false: "no"}[*r.Taken]
				}
				got = append(got, strings.TrimPrefix(r.Name, "agents/a/")+" "+how)
			}
			if strings.Join(got, ", ") != tc.want {
				t.Errorf("= %q, want %q", got, tc.want)
			}
			if got := p.changes; got[0].Before != "" || got[0].After != one || got[1].Before != one || got[1].After != "" || got[0].Taken != nil {
				t.Errorf("the changes: %+v", got)
			}
		})
	}
	var said answer
	for _, part := range []string{report, strings.Repeat(" ", mostAnswer), report} {
		if n, err := io.WriteString(&said, part); n != len(part) || err != nil {
			t.Errorf("= %d, %v", n, err)
		}
	}
	if len(said.kept) != 0 {
		t.Errorf("%d bytes of an answer that is too long", len(said.kept))
	}
}

func TestRefusal(t *testing.T) {
	lease := agents.Lease{Agent: agents.Agent{Name: "a"}, Repository: forge.Repository{DefaultBranch: "agents/a/main"}}
	for ref, allowed := range map[string]bool{
		"refs/heads/agents/a/x": true, "refs/heads/agents/a/x/y": true, "refs/heads/agents/a/héé": true, "refs/heads/agents/a/main/x": true, "refs/heads/agents/a/main": false,
		"refs/heads/agents/a": false, "refs/heads/agents/a/": false, "refs/heads/agents/ab/x": false, "refs/heads/agents/A/x": false,
		"refs/heads/agents/a/../../main": false, "refs/heads/main": false, "refs/heads//agents/a/x": false, "refs/tags/agents/a/x": false,
		"refs/for/main/agents/a/x": false, "refs/agents/a/x": false, "refs/pull/1/head": false,
	} {
		if why := (push{refs: []string{ref}}).refusal(lease); (why == nil) != allowed {
			t.Errorf("%s: %v", ref, why)
		}
	}
	if why := (push{refs: []string{"refs/heads/agents/a/h\xe9"}}).refusal(lease)["refs/heads/agents/a/h\xe9"]; why != "the name of a branch has to be valid UTF-8" {
		t.Errorf("a name in Latin-1: %q", why)
	}
	longest := "refs/heads/agents/a/" + strings.Repeat("x", mostName-len("agents/a/"))
	if why := (push{refs: []string{longest}}).refusal(lease); why != nil {
		t.Errorf("a long name: %v", why)
	}
	if why := (push{refs: []string{longest + "x"}}).refusal(lease)[longest+"x"]; why != "the name of a branch can have at most 255 bytes" {
		t.Errorf("a longer name: %q", why)
	}
	mixed := push{refs: []string{"refs/heads/agents/a/x", "refs/heads/main"}}.refusal(lease)
	if len(mixed) != 2 || !strings.Contains(mixed["refs/heads/agents/a/x"], "another ref") || !strings.Contains(mixed["refs/heads/main"], "begin with agents/a/") {
		t.Errorf("two refs, and one of them is wrong: %v", mixed)
	}
	for _, capability := range []string{"push-options", "push-options=x"} {
		if why := (push{refs: []string{"refs/heads/agents/a/x"}, capabilities: []string{capability}}).refusal(lease); why == nil {
			t.Errorf("%s was not refused", capability)
		}
	}
	lease.Repository.Empty = true
	if why := (push{refs: []string{"refs/heads/agents/a/x"}}).refusal(lease)["refs/heads/agents/a/x"]; !strings.Contains(why, "is empty") {
		t.Errorf("the first branch of a repository: %q", why)
	}
}

// FuzzReadPush compares with Git's own server: it must never change a ref that Giteon hasn't seen.
func FuzzReadPush(f *testing.F) {
	path, err := exec.LookPath("git")
	if err != nil {
		f.Skip("no git")
	}
	run := func(t testing.TB, dir string, in []byte, args ...string) string {
		cmd := exec.Command(path, args...)
		cmd.Dir, cmd.Stdin = dir, bytes.NewReader(in)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_AUTHOR_DATE=1700000000 +0000",
			"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid", "GIT_COMMITTER_DATE=1700000000 +0000"}
		out, _ := cmd.Output()
		return strings.TrimSpace(string(out))
	}
	dir := f.TempDir()
	run(f, dir, nil, "init", "-q", "--bare", ".")
	tree := run(f, dir, nil, "hash-object", "-t", "tree", "-w", "/dev/null")
	commit := run(f, dir, nil, "commit-tree", "-m", "x", tree)
	pack := []byte(run(f, dir, nil, "pack-objects", "--stdout", "-q")) // an empty one
	if len(commit) != 40 {
		f.Fatalf("no commit: %q", commit)
	}
	create := func(ref string) string { return none + " " + commit + " " + ref }
	for _, seed := range []string{
		line(create("refs/heads/agents/a/x")+"\x00report-status") + "0000",
		line(create("refs/heads/agents/a/x")+"\x00report-status") + line(create("refs/heads/main")) + "0000",
		line(create("refs/heads/agents/a/x")+"\x00report-status\n") + "0000",
		line("shallow "+commit) + line(create("refs/heads/x")+"\x00report-status") + "0000",
		line(create("refs/heads/agents/a/x")+"\x00report-status\x00"+create("refs/heads/main")) + "0000",
		line(create("refs/heads/agents/a/x")+"\x00report-status") + "0001" + line(create("refs/heads/main")) + "0000",
		"0004" + line(create("refs/heads/main")) + "0000",
		line(create("refs/heads/agents/a/x")+"\nrefs/heads/main") + "0000",
		line("push-cert\x00report-status") + line("certificate version 0.1\n") + line("\n") + line(create("refs/heads/main")+"\n") + line("push-cert-end\n") + "0000",
	} {
		f.Add([]byte(seed))
	}
	// What Git's own server makes of it.
	receive := func(t testing.TB, sent []byte) []string {
		where := filepath.Join(t.TempDir(), "r.git")
		run(t, dir, nil, "clone", "-q", "--bare", "--shared", ".", where)
		run(t, where, append(slices.Clone(sent), pack...), "receive-pack", "--stateless-rpc", ".")
		return strings.Fields(run(t, where, nil, "for-each-ref", "--format=%(refname)"))
	}
	two := line(create("refs/heads/agents/a/x")+"\x00report-status") + line(create("refs/heads/main")) + "0000"
	if got := receive(f, []byte(two)); !slices.Equal(got, []string{"refs/heads/agents/a/x", "refs/heads/main"}) {
		f.Fatalf("control: Git has made %q", got)
	}
	f.Fuzz(func(t *testing.T, sent []byte) {
		p, err := readPush(bufio.NewReader(bytes.NewReader(sent)))
		if err != nil {
			return // Forgejo never sees it
		}
		for _, ref := range receive(t, sent) {
			if !slices.Contains(p.refs, ref) {
				t.Errorf("Git has made %q, but Giteon has read %q", ref, p.refs)
			}
		}
	})
}
