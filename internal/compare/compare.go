// Package compare reads what Git says about a change, and finds where two changes meet.
package compare

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// File is what a change does to one file.
type File struct {
	Name           string // afterwards, or before if it is gone
	Before         string // empty if the file is new
	Kind           Kind
	Added, Removed int
	Parts          []Part
	Unseen         bool // something in it changes that Git doesn't show, as in a picture
	Was, Mode      Mode // empty if Git doesn't say it
}

// Mode is what Git calls the type of a file and the permission to run it.
type Mode string

const (
	Plain   Mode = "100644"
	Program Mode = "100755"
	Link    Mode = "120000"
	Module  Mode = "160000" // a commit of another repository
)

// Kind says what happens to a file.
type Kind string

const (
	Changed Kind = "changed"
	New     Kind = "new"
	Gone    Kind = "deleted"
	Renamed Kind = "renamed"
)

// Part is a piece of a file, with some lines around those that change.
type Part struct {
	Heading string // the function or so in which it is
	Lines   []Line
	Changes []Span
}

// Line is one line of a part. Before and After are its numbers, or 0 where it isn't.
type Line struct {
	Before, After int
	Text          string
	Unended       bool // the file ends here, without a newline
}

// Span is what a change replaces in the file as it was: the lines from From up to but without To. If both are the same, it
// adds something before that line.
type Span struct{ From, To int }

// Meets says whether Git couldn't put both changes together by itself. It also gives up if they touch each other.
func (s Span) Meets(o Span) bool { return s.From <= o.To && o.From <= s.To }

// nothing is how Git names the contents of an empty file, or of none.
var nothing = regexp.MustCompile(`^(0+|e69de29[0-9a-f]*|473a0f4[0-9a-f]*)$`)

var (
	part   = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$`)
	header = regexp.MustCompile(`^(old mode|new mode|new file mode|deleted file mode|similarity index|dissimilarity index|rename from|rename to|index|---|\+\+\+|Binary files) (.+)$`)
)

// Read reads a diff in Git's format. It has an entry for each file in it, also if it doesn't understand what happens there.
// Whole says that it has understood every line, and that no file ends too early.
func Read(diff string) (files []File, whole bool) {
	var (
		file          *File
		now           *Part
		before, after int  // the next lines
		left, right   int  // so many follow in this part
		waits         bool // for a part, or for the word that Git doesn't show any
	)
	whole = true
	for text := range strings.Lines(diff) {
		text = strings.TrimSuffix(text, "\n")
		if now != nil && len(now.Lines) > 0 && strings.HasPrefix(text, `\ `) {
			now.Lines[len(now.Lines)-1].Unended = true
			continue
		}
		if now != nil && (left > 0 || right > 0) {
			line, sign := Line{}, byte(' ')
			if text != "" { // some programs cut spaces off the end
				sign, line.Text = text[0], text[1:]
			}
			whole = whole && strings.IndexByte(" +-", sign) >= 0
			if sign != '+' {
				line.Before, before, left = before, before+1, left-1
			}
			if sign != '-' {
				line.After, after, right = after, after+1, right-1
			}
			switch sign {
			case '+':
				file.Added++
				now.change(before, before)
			case '-':
				file.Removed++
				now.change(line.Before, before)
			}
			now.Lines = append(now.Lines, line)
			whole = whole && left >= 0 && right >= 0
			continue
		}
		if names, found := strings.CutPrefix(text, "diff --git "); found {
			files = append(files, File{Kind: Changed, Name: names, Before: names})
			whole = whole && !waits
			file, now, waits = &files[len(files)-1], nil, false
			// Only for files without any lines, where nothing else has the name. Without a rename, both are the same.
			if half := (len(names) - 1) / 2; len(names) > 4 && names[half] == ' ' && name(names[:half]) == name(names[half+1:]) {
				file.Name = name(names[half+1:])
				file.Before = file.Name
			}
			continue
		}
		if file == nil {
			whole = false
			continue
		}
		if found := part.FindStringSubmatch(text); found != nil {
			number := func(i int) int {
				if found[i] == "" {
					return 1
				}
				n, _ := strconv.Atoi(found[i])
				return n
			}
			before, left, after, right = number(1), number(2), number(3), number(4)
			if left == 0 { // then Git names the line before
				before++
			}
			if right == 0 {
				after++
			}
			file.Unseen, waits = false, false
			file.Parts = append(file.Parts, Part{Heading: found[5]})
			now = &file.Parts[len(file.Parts)-1]
			continue
		}
		found := header.FindStringSubmatch(text)
		if found == nil || now != nil {
			whole = false
			continue
		}
		switch rest := found[2]; found[1] {
		case "---":
			if rest != "/dev/null" {
				file.Before = name(rest)
			}
		case "+++":
			if rest != "/dev/null" {
				file.Name = name(rest)
			} else if file.Before != "" {
				file.Name = file.Before
			}
		case "old mode":
			file.Was = Mode(rest)
		case "new mode":
			file.Mode = Mode(rest)
		case "new file mode":
			file.Kind, file.Before, file.Mode = New, "", Mode(rest)
		case "deleted file mode":
			file.Kind, file.Was = Gone, Mode(rest)
		case "index":
			contents, mode, same := strings.Cut(rest, " ")
			if same {
				file.Was, file.Mode = Mode(mode), Mode(mode)
			}
			before, after, _ := strings.Cut(contents, "..")
			waits = !nothing.MatchString(before) || !nothing.MatchString(after)
			file.Unseen = waits
		case "Binary files":
			file.Unseen, waits = true, false
		case "rename from":
			file.Kind, file.Before = Renamed, unquoted(rest)
		case "rename to":
			file.Kind, file.Name = Renamed, unquoted(rest)
		}
	}
	return files, whole && !waits && left <= 0 && right <= 0
}

// change notes that the lines from from up to to are replaced. Lines that go and come one after the other are one change.
func (p *Part) change(from, to int) {
	if n := len(p.Changes); n > 0 && p.Changes[n-1].To == from && p.last() {
		p.Changes[n-1].To = to
		return
	}
	p.Changes = append(p.Changes, Span{from, to})
}

// last says that the last line was a changed one.
func (p *Part) last() bool {
	l := p.Lines[len(p.Lines)-1]
	return l.Before == 0 || l.After == 0
}

func name(text string) string {
	text = unquoted(strings.TrimSuffix(text, "\t")) // Git adds one if there are spaces in it
	if _, rest, found := strings.Cut(text, "/"); found {
		return rest // without a/ or b/
	}
	return text
}

// unquoted reads a name as Git writes it if it has odd characters.
func unquoted(text string) string {
	if plain, err := strconv.Unquote(text); err == nil && strings.HasPrefix(text, `"`) {
		return plain
	}
	return text
}

// Row is a file that at least one of several changes touches. Files has one entry for each of them, or nil. If a change puts
// something else in the place of a file, as a link, Git says that as two, and there are two rows.
type Row struct {
	Name  string
	Files []*File
	Same  bool // all that touch it do the same
	Meet  bool // at least two change the same lines, or do things that don't go together
}

// Together puts changes side by side that begin at the same commit. The files where they meet come first.
func Together(changes [][]File) (rows []Row) {
	type place struct {
		name  string
		again int
	}
	at := map[place]int{}
	for i, files := range changes {
		for n := range files {
			f := &files[n]
			key := place{cmp.Or(f.Before, f.Name), 0}
			for n, found := at[key]; found && rows[n].Files[i] != nil; n, found = at[key] {
				key.again++
			}
			if _, found := at[key]; !found {
				at[key] = len(rows)
				rows = append(rows, Row{Name: key.name, Files: make([]*File, len(changes))})
			}
			rows[at[key]].Files[i] = f
		}
	}
	for i := range rows {
		r := &rows[i]
		var all []*File
		for _, f := range r.Files {
			if f != nil {
				all = append(all, f)
			}
		}
		if len(all) < 2 {
			continue
		}
		r.Same = true
		for n, a := range all {
			for _, b := range all[:n] {
				same := a.same(b)
				r.Same = r.Same && same
				r.Meet = r.Meet || !same && a.meets(b)
			}
		}
	}
	collide(rows)
	slices.SortStableFunc(rows, func(a, b Row) int {
		switch {
		case a.Meet != b.Meet:
			return map[bool]int{true: -1, false: 1}[a.Meet]
		default:
			return strings.Compare(a.Name, b.Name)
		}
	})
	return rows
}

// collide marks files that end up in the same place although they come from different ones, or where one needs a folder with
// the name of the other.
func collide(rows []Row) {
	type comer struct{ row, change int }
	comers := map[string][]comer{} // the files that weren't there under this name before
	for i, r := range rows {
		for n, f := range r.Files {
			if f != nil && f.Kind != Gone && f.Name != f.Before {
				comers[f.Name] = append(comers[f.Name], comer{i, n})
			}
		}
	}
	for name, here := range comers {
		for at := len(name); at > 0; at = strings.LastIndexByte(name[:at], '/') {
			for _, other := range comers[name[:at]] {
				for _, one := range here {
					if one.change != other.change && one.row != other.row {
						rows[one.row].Meet, rows[other.row].Meet = true, true
					}
				}
			}
		}
	}
}

func (f *File) same(o *File) bool {
	return f.Kind == o.Kind && f.Name == o.Name && f.Mode == o.Mode && !f.Unseen && !o.Unseen &&
		slices.EqualFunc(f.Parts, o.Parts, func(a, b Part) bool { return slices.Equal(a.Lines, b.Lines) })
}

// meets is for two that don't do the same.
func (f *File) meets(o *File) bool {
	moved := f.Name != f.Before && o.Name != o.Before && f.Name != o.Name // to different places
	if f.Before == "" || o.Before == "" || f.Kind == Gone || o.Kind == Gone || moved || f.Unseen || o.Unseen {
		return true
	}
	for _, a := range f.Parts {
		for _, b := range o.Parts {
			for _, one := range a.Changes {
				if slices.ContainsFunc(b.Changes, one.Meets) {
					return true
				}
			}
		}
	}
	return false
}
