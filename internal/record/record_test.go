package record

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/db"
	"github.com/amiriteorg/giteon/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Run(m) }

func ready(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := pgtest.New(t)
	if err := db.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func add(t *testing.T, pool *pgxpool.Pool, repository int64, e Entry) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return Add(t.Context(), tx, repository, e) }); err != nil {
		t.Error(err)
	}
}

func lines(t *testing.T, pool *pgxpool.Pool, repository, after int64) []string {
	t.Helper()
	var b bytes.Buffer
	if err := Copy(t.Context(), &b, pool, repository, after); err != nil {
		t.Fatal(err)
	}
	return strings.SplitAfter(b.String(), "\n")[:strings.Count(b.String(), "\n")]
}

// Many write at once, more than are read at once, in two repositories. All entries are there, and in a row.
func TestEntriesFollowEachOther(t *testing.T) {
	pool := ready(t)
	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			for n := range 80 {
				add(t, pool, int64(1+i%2), Entry{What: Read, Agent: fmt.Sprint("a", i), Issue: int64(n + 1)})
			}
		})
	}
	all.Wait()
	for range 300 {
		add(t, pool, 1, Entry{What: Ended, Person: 5, Issue: 1})
	}
	for repository, want := range map[int64]int64{1: 620, 2: 320} {
		list := lines(t, pool, repository, 0)
		number, hash, err := Check(strings.NewReader(strings.Join(list, "")), "")
		if err != nil || number != want || int64(len(list)) != want {
			t.Errorf("repository %d: %d lines, the last is %d %s, %v", repository, len(list), number, hash, err)
		}
		// Whoever has a copy only needs what is new.
		_, known, err := Check(strings.NewReader(strings.Join(list[:200], "")), "")
		if err != nil {
			t.Fatal(err)
		}
		if n, last, err := Check(strings.NewReader(strings.Join(lines(t, pool, repository, 200), "")), known); err != nil || n != number || last != hash {
			t.Errorf("the rest of repository %d: %d %s, %v", repository, n, last, err)
		}
	}
	if list := lines(t, pool, 3, 0); len(list) != 0 {
		t.Errorf("a repository without entries: %q", list)
	}
}

func TestCheckNotices(t *testing.T) {
	pool := ready(t)
	for issue := range int64(5) {
		add(t, pool, 1, Entry{What: Given, Person: 5, Agents: []string{"fixer", "scout"}, Issue: issue + 1, Commit: strings.Repeat("a", 40)})
	}
	add(t, pool, 2, Entry{What: Ended, Person: 5, Issue: 3})
	other := lines(t, pool, 2, 0)[0]
	_, head, err := Check(strings.NewReader(strings.Join(lines(t, pool, 1, 0), "")), "")
	if err != nil {
		t.Fatal(err)
	}
	for what, tc := range map[string]struct {
		change func(l []string) []string
		known  string
		want   string
	}{
		"control":                     {func(l []string) []string { return l }, "", ""},
		"a number":                    {func(l []string) []string { l[2] = strings.Replace(l[2], `"person":5`, `"person":6`, 1); return l }, "", "entry 3 doesn't have its hash"},
		"one is missing":              {func(l []string) []string { return append(l[:1:1], l[2:]...) }, "", "entry 3 doesn't follow entry 1"},
		"the first one is missing":    {func(l []string) []string { return l[1:] }, "", "entry 2 doesn't follow entry 0"},
		"two in another order":        {func(l []string) []string { l[1], l[2] = l[2], l[1]; return l }, "", "entry 3 doesn't follow entry 1"},
		"one from elsewhere":          {func(l []string) []string { l[4] = other; return l }, "", "entry 1 doesn't follow entry 4"},
		"it isn't the one known":      {func(l []string) []string { return l[2:] }, head, "entry 3 doesn't follow entry 0"},
		"all of them, and one before": {func(l []string) []string { return l }, head, "entry 1 doesn't follow entry 0"},
		"something else":              {func(l []string) []string { l[3] = "{}\n"; return l }, "", "after entry 3 comes a line that isn't one"},
	} {
		if _, _, err := Check(strings.NewReader(strings.Join(tc.change(lines(t, pool, 1, 0)), "")), tc.known); tc.want == "" && err != nil ||
			tc.want != "" && (!errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// Somebody removes entries and makes the hashes fit again. Without an older hash, the numbers still show it.
func TestCheckNoticesGaps(t *testing.T) {
	entries := func(numbers ...int64) string {
		var b strings.Builder
		previous := ""
		for _, n := range numbers {
			body := fmt.Sprintf(`{"number":%d,"previous":%q}`, n, previous)
			previous = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
			fmt.Fprintf(&b, "{\"hash\":%q,\"entry\":%s}\n", previous, body)
		}
		return b.String()
	}
	for copied, want := range map[string]string{
		entries(1, 2, 3): "",
		entries(1, 3):    "entry 3 doesn't follow entry 1",
		entries(2, 3):    "entry 2 doesn't follow entry 0",
	} {
		if _, _, err := Check(strings.NewReader(copied), ""); want == "" && err != nil || want != "" && (!errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), want)) {
			t.Errorf("%v, want %q", err, want)
		}
	}
}

// Somebody with the database's password changes an entry, and its hash too.
func TestTheHashOfAKeptEntry(t *testing.T) {
	pool := ready(t)
	for range 3 {
		add(t, pool, 1, Entry{What: Merging, Person: 5, Agent: "fixer", Pull: 7})
	}
	_, kept, err := Check(strings.NewReader(strings.Join(lines(t, pool, 1, 0), "")), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, by := range []string{"UPDATE records SET entry = '{}'", "DELETE FROM records WHERE number = 2", "TRUNCATE records"} {
		if _, err := pool.Exec(t.Context(), by); err == nil || !strings.Contains(err.Error(), "records are only added") {
			t.Errorf("%s: %v", by, err)
		}
	}
	if _, err := pool.Exec(t.Context(), `ALTER TABLE records DISABLE TRIGGER records_stay;
		UPDATE records SET entry = replace(entry, '"person":5', '"person":6');
		UPDATE records SET hash = sha256(entry::bytea) WHERE number = 1;
		UPDATE records r SET entry = regexp_replace(entry, '"previous":"[^"]*"', '"previous":"' || (SELECT encode(hash, 'hex') FROM records WHERE number = 1) || '"') WHERE number = 2;
		UPDATE records SET hash = sha256(entry::bytea) WHERE number = 2;
		UPDATE records r SET entry = regexp_replace(entry, '"previous":"[^"]*"', '"previous":"' || (SELECT encode(hash, 'hex') FROM records WHERE number = 2) || '"') WHERE number = 3;
		UPDATE records SET hash = sha256(entry::bytea) WHERE number = 3`); err != nil {
		t.Fatal(err)
	}
	number, now, err := Check(strings.NewReader(strings.Join(lines(t, pool, 1, 0), "")), "")
	if err != nil || number != 3 || now == kept {
		t.Errorf("it follows, but the last hash has to be another one: %d %s, %v, and %s before", number, now, err, kept)
	}
}

func TestOf(t *testing.T) {
	pool := ready(t)
	yes := true
	until := time.Date(2027, 2, 1, 10, 0, 0, 0, time.FixedZone("", 3600))
	const branch, other = "agents/fixer/a<b", "agents/fixer/other"
	pushed := func(branches ...string) Entry {
		e := Entry{What: Pushed, Agent: "fixer"}
		for _, name := range branches {
			e.Refs = append(e.Refs, Ref{Name: name, After: "aa", Taken: &yes})
		}
		return e
	}
	for _, e := range []Entry{
		{What: Allowed, Person: 5, Agent: "fixer", Until: until},
		{What: Given, Person: 5, Agents: []string{"fixer"}, Issue: 7},
		pushed(branch, "agents/fixer/ü"), // 3
		{What: Given, Person: 5, Agents: []string{"fixer"}, Issue: 8},
		{What: Proposed, Agent: "fixer", Issue: 7, Branch: branch, Pull: 9},
		pushed(other),         // 6
		pushed(other, branch), // 7
		{What: Merged, Person: 5, Agent: "fixer", Issue: 7, Branch: branch, Pull: 9},
		pushed(branch), // 9
		{What: Proposing, Agent: "fixer", Issue: 8, Branch: branch},
		pushed(branch), // 11
	} {
		add(t, pool, 1, e)
	}
	add(t, pool, 2, pushed(branch)) // number 1 there
	add(t, pool, 2, Entry{What: Given, Person: 5, Agents: []string{"scout"}, Issue: 7})
	what := func(issue int64, most int) (got string) {
		t.Helper()
		list, more, err := Of(t.Context(), pool, 1, issue, most)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			got += fmt.Sprint(e.Number, e.What, len(e.Refs), " ")
		}
		return got + fmt.Sprint(more)
	}
	// Issue 8 has got the branch of issue 7 in the end. Each has what was pushed for it, and nothing of other branches.
	for _, tc := range []struct {
		issue int64
		most  int
		want  string
	}{
		{7, 10, "2given0 3pushed1 5proposed0 7pushed1 8merged0 false"},
		{7, 5, "2given0 3pushed1 5proposed0 7pushed1 8merged0 false"},
		{7, 4, "3pushed1 5proposed0 7pushed1 8merged0 true"},
		{7, 1, "8merged0 true"},
		{8, 10, "4given0 9pushed1 10proposing0 11pushed1 false"},
		{8, 2, "10proposing0 11pushed1 true"},
		{9, 10, "false"},
	} {
		if got := what(tc.issue, tc.most); got != tc.want {
			t.Errorf("issue %d, %d entries: %s, want %s", tc.issue, tc.most, got, tc.want)
		}
	}
	add(t, pool, 1, Entry{What: Proposing, Agent: "fixer", Issue: 9, Branch: other})
	add(t, pool, 1, Entry{What: Proposing, Agent: "fixer", Issue: 7, Branch: branch}) // and back again
	add(t, pool, 1, pushed(branch))
	if got, want := what(7, 10), "2given0 3pushed1 5proposed0 7pushed1 8merged0 11pushed1 13proposing0 14pushed1 false"; got != want {
		t.Errorf("issue 7 later: %s, want %s", got, want)
	}
	if got, want := what(9, 10), "6pushed1 7pushed1 12proposing0 false"; got != want {
		t.Errorf("issue 9: %s, want %s", got, want)
	}
	for range 3 {
		add(t, pool, 1, pushed(branch))
	}
	if got, want := what(7, 1), "17pushed1 true"; got != want {
		t.Errorf("the newest about issue 7: %s, want %s", got, want)
	}
	list := lines(t, pool, 1, 0)
	if !strings.Contains(list[0], `"until":"2027-02-01T09:00:00Z"`) || !strings.Contains(list[2], "a<b") || !strings.Contains(list[2], "agents/fixer/ü\"") {
		t.Errorf("= %q", list[:3])
	}
}

// An issue has two branches, and one of them was for another issue in between. Most pushes change both, and each issue only has its own.
func TestWhosePushesAre(t *testing.T) {
	pool := ready(t)
	const a, b, c = "agents/fixer/a", "agents/fixer/b", "agents/fixer/c"
	both := Entry{What: Pushed, Agent: "fixer", Refs: []Ref{{Name: a, After: "aa"}, {Name: b, After: "aa"}}}
	proposed := func(issue int64, branch string) Entry {
		return Entry{What: Proposed, Agent: "fixer", Issue: issue, Branch: branch}
	}
	for _, e := range []Entry{both, proposed(7, a), both, proposed(8, a), both, proposed(8, a), both, proposed(7, a), both, proposed(7, b), both, proposed(8, a), both,
		proposed(7, c), {What: Pushed, Agent: "fixer", Refs: []Ref{{Name: c, After: "aa"}}}} {
		add(t, pool, 1, e)
		add(t, pool, 2, proposed(9, a)) // it has nothing to do with the other repository
	}
	for issue, want := range map[int64]string{
		7: "1ab 2 3b 5b 7ab 8 9b 10 11b 13b 14 15c ",
		8: "3a 4 5a 6 9a 11a 12 13a ",
	} {
		list, _, err := Of(t.Context(), pool, 1, issue, 50)
		got := ""
		for _, e := range list {
			got += fmt.Sprint(e.Number)
			for _, r := range e.Refs {
				got += strings.TrimPrefix(r.Name, "agents/fixer/")
			}
			got += " "
		}
		if err != nil || got != want {
			t.Errorf("issue %d: %s, %v, want %s", issue, got, err, want)
		}
	}
}

// The forge works on a push for a while, and on a merge. Meanwhile the branch can have got another issue.
func TestWhatEndsLater(t *testing.T) {
	pool := ready(t)
	const branch = "agents/fixer/a"
	push := func(what string, ends ...int64) Entry {
		return Entry{What: what, Agent: "fixer", Refs: []Ref{{Name: branch, After: "aa"}}, Ends: ends}
	}
	about := func(issue int64, what string, ends ...int64) Entry {
		return Entry{What: what, Agent: "fixer", Issue: issue, Branch: branch, Ends: ends}
	}
	for repository, list := range map[int64][]Entry{
		1: {about(7, Proposing), about(7, Proposed, 1), push(Pushing), about(7, Merging), about(7, Merged, 4), push(Pushed, 3), about(8, Proposing), push(Pushing), push(Pushed, 8)},
		2: {about(7, Proposing), about(7, Merging), about(8, Proposing), about(7, Merged, 2), push(Pushing), push(Pushed, 5)},
	} {
		for _, e := range list {
			add(t, pool, repository, e)
		}
	}
	for _, tc := range []struct {
		repository, issue int64
		want              string
	}{{1, 7, "1 2 3 4 5 6 "}, {1, 8, "7 8 9 "}, {2, 7, "1 2 4 "}, {2, 8, "3 5 6 "}} {
		list, _, err := Of(t.Context(), pool, tc.repository, tc.issue, 50)
		got := ""
		for _, e := range list {
			got += fmt.Sprint(e.Number, " ")
			if e.Issue == 0 && len(e.Refs) != 1 {
				t.Errorf("entry %d without its branch", e.Number)
			}
		}
		if err != nil || got != tc.want {
			t.Errorf("repository %d, issue %d: %s, %v, want %s", tc.repository, tc.issue, got, err, tc.want)
		}
	}
}

// Git takes some 500 branches in one push. Nobody needs the memory for 500 of those at once.
func TestCopyOfLongEntries(t *testing.T) {
	pool := ready(t)
	long := make([]Ref, 500)
	for i := range long {
		long[i] = Ref{Name: fmt.Sprint(strings.Repeat("a", 800), i)}
	}
	for n := range 7 {
		add(t, pool, 1, Entry{What: Pushed, Agent: "fixer", Refs: long[:len(long)-n]})
	}
	var all bytes.Buffer
	parts, longest := 0, 0
	if err := Copy(t.Context(), writer(func(b []byte) (int, error) {
		parts, longest = parts+1, max(longest, len(b))
		return all.Write(b)
	}), pool, 1, 0); err != nil {
		t.Fatal(err)
	}
	if number, _, err := Check(&all, ""); number != 7 || err != nil {
		t.Errorf("= %d, %v", number, err)
	}
	if one := len(lines(t, pool, 1, 0)[0]); parts < 3 || longest > much+one || longest > 1<<20 {
		t.Errorf("%d parts, and the longest has %d bytes. An entry has %d", parts, longest, one)
	}
}

type writer func(b []byte) (int, error)

func (w writer) Write(b []byte) (int, error) { return w(b) }

// What is undone isn't written down either.
func TestAddIsPartOfTheTransaction(t *testing.T) {
	pool := ready(t)
	no := errors.New("no")
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if err := Add(t.Context(), tx, 1, Entry{What: Ended}); err != nil {
			t.Error(err)
		}
		return no
	}); !errors.Is(err, no) {
		t.Fatal(err)
	}
	add(t, pool, 1, Entry{What: Given})
	if list := lines(t, pool, 1, 0); len(list) != 1 || !strings.Contains(list[0], `"number":1`) {
		t.Errorf("= %q", list)
	}
}

// The few lines of Python that docs/record.md has for everybody who doesn't want to trust Giteon's own program.
func TestCheckWithoutGiteon(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("there is no python3")
	}
	pool := ready(t)
	for range 3 {
		add(t, pool, 1, Entry{What: Read, Agent: "fixer<", Issue: 7})
	}
	all := lines(t, pool, 1, 0)
	good, second := strings.Join(all, ""), all[1][9:73]
	check := func(copied string, kept ...string) (string, error) {
		command := exec.CommandContext(t.Context(), python, append([]string{"-I", "-c", program(t)}, kept...)...)
		command.Stdin = strings.NewReader(copied)
		out, err := command.CombinedOutput()
		return string(out), err
	}
	for what, tc := range map[string]struct {
		copied string
		kept   []string
		want   string // "" if it is fine
	}{
		"all":                                  {good, nil, ""},
		"all, and one is known":                {good, []string{"2", second}, ""},
		"only what begins with that":           {all[1] + all[2], []string{"2", second}, ""},
		"only the known one":                   {all[1], []string{"2", second}, ""},
		"another issue":                        {strings.Replace(good, `"issue":7`, `"issue":8`, 1), nil, "entry 1 was changed"},
		"one is missing":                       {all[0] + all[2], nil, "entry 3 doesn't follow entry 1"},
		"the first is missing":                 {all[1] + all[2], nil, "entry 2 doesn't follow entry 0"},
		"all is new, but fits together":        {good, []string{"2", strings.Repeat("0", 64)}, "entry 2 isn't the one that you kept"},
		"only the new ones":                    {all[2], []string{"2", second}, ""},
		"only the new ones, after another one": {all[2], []string{"2", strings.Repeat("0", 64)}, "entry 3 doesn't follow entry 2"},
		"the known one is missing now":         {all[0], []string{"2", second}, "the entry that you kept isn't there"},
		"nothing is left":                      {"", []string{"2", second}, "the entry that you kept isn't there"},
		"one is missing before the known":      {all[0] + all[2], []string{"3", all[2][9:73]}, "entry 3 doesn't follow entry 1"},
		"the first is missing before it":       {all[1] + all[2], []string{"3", all[2][9:73]}, "entry 2 doesn't follow entry 0"},
	} {
		if out, err := check(tc.copied, tc.kept...); tc.want == "" && (err != nil || !strings.Contains(out, all[2][9:73]) && tc.copied != all[1]) || tc.want != "" && (err == nil || !strings.Contains(out, tc.want)) {
			t.Errorf("%s: %s, %v", what, out, err)
		}
	}
}

func program(t *testing.T) string {
	t.Helper()
	page, err := os.ReadFile("../../docs/record.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(page), "```python\n")
	code, _, found := strings.Cut(rest, "```")
	if !found {
		t.Fatal("docs/record.md has no program")
	}
	return code
}
