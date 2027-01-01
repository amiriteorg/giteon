package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/amiriteorg/giteon/internal/compare"
	"github.com/amiriteorg/giteon/internal/forge"
)

// Whoever pushes something decides how long it is.
const (
	longestFile  = 512 << 10
	linesOfFile  = 10000
	longestDiff  = 512 << 10
	linesOfDiff  = 6000
	linesAtOnce  = 2000 // of a diff. Files after that are closed
	oddOfFile    = 5000 // characters that nobody sees, each of which needs several others here
	pagesOfNames = 20   // that Giteon looks through for a name, in one folder
	mostTags     = 50
)

// codePage shows the code at one commit: a folder, a file, its history, or what a commit changes.
type codePage struct {
	forge.Repository
	Here string // names the part of the repository, as in the address

	At                string // what the address says about the version, and nothing for the default branch
	Branch, Tag       string // if it is one
	Commit            forge.Commit
	Path              string
	Branches, Tags    []version
	MoreBranches      int // in all, if some are missing in the list
	Missing, NoChoice bool

	Last    *forge.Commit // that has changed something here
	Changes int           // so many have
	Folder  *codeFolder
	File    *codeFile
	History *codeHistory
	Change  *codeChange
}

type version struct {
	Name, At string
	On       bool
}

type codeFolder struct {
	Rows []row
	All  int
}

type row struct {
	Name, Kind, Size, Address string
	Folder                    bool
}

type codeFile struct {
	Lines  []line
	Size   string
	Kind   string
	Says   string // why there is no text, or what is special about it
	Target string // of a link, in this repository
	Link   string // the same as it is written there
	Cut    bool
	Unseen bool // it has characters that nobody would see
	LFS    bool
}

type line struct {
	Number int
	Text   string
}

type codeHistory struct {
	List         []forge.Commit
	All          int
	Newer, Older string // addresses
	TooLong      bool
}

type codeChange struct {
	Title, Text    string
	Unseen         bool
	Files          []changedFile
	Added, Removed int
	Cut, Unread    bool
	NotAll         bool // Giteon doesn't understand everything in it
}

type changedFile struct {
	side
	Title   string
	Address string // where all of it is, if it is still there
	Open    bool
}

func (s *site) registerCode(mux *http.ServeMux) {
	const page = "/repositories/{id}"
	mux.HandleFunc("GET "+page+"/files", func(w http.ResponseWriter, r *http.Request) { s.code(w, r, "files", s.readPath) })
	mux.HandleFunc("GET "+page+"/files/{path...}", func(w http.ResponseWriter, r *http.Request) { s.code(w, r, "files", s.readPath) })
	mux.HandleFunc("GET "+page+"/commits", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.FormValue("page")) // 0 for a word
		s.code(w, r, "commits", func(ctx context.Context, access string, p *codePage) error {
			if r.FormValue("page") == "" {
				number = 1
			} else if number < 1 || number > 1<<20 {
				return forge.ErrNotFound
			}
			return s.readHistory(ctx, access, p, number)
		})
	})
	mux.HandleFunc("GET "+page+"/commits/{commit}", func(w http.ResponseWriter, r *http.Request) {
		s.code(w, r, "commit", func(ctx context.Context, access string, p *codePage) error {
			return s.readChange(ctx, access, p, r.PathValue("commit"))
		})
	})
}

func (s *site) code(w http.ResponseWriter, r *http.Request, here string, do func(ctx context.Context, access string, p *codePage) error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.notFound(w)
		return
	}
	c, p := content{Forge: s.publicURL}, &codePage{Here: here, At: r.FormValue("at")}
	p.Path = strings.Trim(r.PathValue("path"), "/")
	if here == "commits" {
		p.Path = strings.Trim(r.FormValue("path"), "/")
	}
	if !s.look(w, r, &c, strings.TrimPrefix(r.URL.RequestURI(), repositories), func(ctx context.Context, access string, _ forge.User) error {
		if p.Repository, err = s.forge.Repository(ctx, access, id); err != nil {
			return err
		}
		if !p.Permissions.Pull || p.Empty {
			p.Path, p.At = "", "" // nobody has looked whether that is there
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, LongestLook)
		defer cancel()
		if err := do(ctx, access, p); !errors.Is(err, forge.ErrNotFound) {
			return err
		}
		p.Missing = true // the person may see the code, so they may also hear what isn't there
		return nil
	}) {
		return
	}
	status := http.StatusOK
	if p.Missing {
		status = http.StatusNotFound
	}
	c.Title, c.Code = p.title(), p
	s.show(w, status, c)
}

// commitID is the name of a commit, or as much of it as people usually write.
var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// named says whether Git allows a name for a branch or a tag. The forge understands others too, as questions about history.
func named(name string) bool {
	if strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) }) ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".") || !utf8.ValidString(name) || len(name) > 1000 {
		return false
	}
	return !slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		return part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock")
	})
}

// readVersion finds out which commit the page is about.
func (s *site) readVersion(ctx context.Context, access string, p *codePage) error {
	if p.At == p.DefaultBranch || p.At == "refs/heads/"+p.DefaultBranch {
		p.At = ""
	}
	from := p.At
	if !objectID.MatchString(from) {
		if tag, found := strings.CutPrefix(from, "refs/tags/"); found {
			p.Tag = tag
		} else {
			p.Branch = strings.TrimPrefix(from, "refs/heads/")
			if from == "" {
				p.Branch = p.DefaultBranch
			}
			from = "refs/heads/" + p.Branch
		}
		if !named(from) {
			return forge.ErrNotFound
		}
	}
	list, all, err := s.forge.Commits(ctx, access, p.Repository, from, "", 1)
	if err != nil {
		return err
	} else if len(list) == 0 {
		return forge.ErrNotFound
	}
	if p.Commit = list[0]; p.Path == "" {
		p.Last, p.Changes = &list[0], all
	}
	return nil
}

// readVersions lists what somebody can choose instead.
func (s *site) readVersions(ctx context.Context, access string, p *codePage) {
	ctx, cancel := context.WithTimeout(ctx, LongestLook/3)
	defer cancel()
	var (
		branches []forge.Branch
		tags     []string
		all      int
		errs     [2]error
	)
	each(2, func(i int) {
		if i == 0 {
			branches, all, errs[0] = s.forge.Branches(ctx, access, p.Repository, mostBranches)
		} else {
			tags, _, errs[1] = s.forge.Tags(ctx, access, p.Repository, mostTags)
		}
	})
	p.NoChoice = errs[0] != nil || errs[1] != nil
	if all > len(branches) {
		p.MoreBranches = all
	}
	for _, b := range branches {
		at := b.Name
		if objectID.MatchString(at) || strings.HasPrefix(at, "refs/") { // it would mean something else
			at = "refs/heads/" + at
		}
		p.Branches = append(p.Branches, version{b.Name, at, b.Name == p.Branch})
	}
	for _, name := range tags {
		p.Tags = append(p.Tags, version{name, "refs/tags/" + name, name == p.Tag})
	}
}

// Other is the version of this page if the list doesn't have it: a commit, or a branch that hasn't changed for long.
func (p *codePage) Other() *version {
	if slices.ContainsFunc(slices.Concat(p.Branches, p.Tags), func(v version) bool { return v.On }) {
		return nil
	}
	return &version{Name: p.Version(), At: p.At, On: true}
}

// Version names what the page shows, for people.
func (p *codePage) Version() string {
	switch {
	case p.Branch != "":
		return p.Branch
	case p.Tag != "":
		return p.Tag
	}
	return "commit " + short(p.At)
}

func (p *codePage) title() string {
	switch {
	case p.Missing:
		return "There is nothing here · " + p.FullName
	case p.Change != nil:
		return p.Change.Title + " · " + p.FullName
	case p.Path != "":
		return inLine(p.Path) + " · " + p.FullName
	case p.Here == "commits":
		return "Commits · " + p.FullName
	}
	return "Files · " + p.FullName
}

// address leads to something in this repository, in the same version.
func (p *codePage) address(part, at string, more url.Values) string {
	all := url.Values{}
	if at != "" {
		all.Set("at", at)
	}
	for name := range more {
		if value := more.Get(name); value != "" {
			all.Set(name, value)
		}
	}
	to := repositories + strconv.FormatInt(p.ID, 10) + "/" + part
	if len(all) > 0 {
		to += "?" + all.Encode()
	}
	return to
}

func (p *codePage) fileAt(name, at string) string {
	return p.address(strings.TrimSuffix("files/"+escaped(name), "/"), at, nil)
}

// AsIs leads to the same as it is now, whatever anybody pushes later.
func (p *codePage) AsIs() string { return p.fileAt(p.Path, p.Commit.ID) }

// Files leads to the files of this version, and at the one of a commit.
func (p *codePage) Files() string { return p.fileAt("", p.At) }

// FilesOf leads to the same path in another version.
func (p *codePage) FilesOf(at string) string { return p.fileAt(p.Path, at) }

// All leads to the commits of this version, whatever they change.
func (p *codePage) All() string { return p.address("commits", p.At, nil) }

// Commits leads to the history of this path.
func (p *codePage) Commits() string {
	return p.address("commits", p.At, url.Values{"path": {p.Path}})
}

// Action is where the form goes that chooses another version.
func (p *codePage) Action() string {
	if p.Here == "commits" {
		return p.address("commits", "", nil)
	}
	return p.fileAt(p.Path, "")
}

// crumb is a folder above this path, or the path itself.
type crumb struct{ Name, Address string }

func (p *codePage) Crumbs() (list []crumb) {
	if p.Path == "" {
		return nil
	}
	parts := strings.Split(p.Path, "/")
	for i, name := range parts {
		list = append(list, crumb{inLine(name), p.fileAt(strings.Join(parts[:i+1], "/"), p.At)})
	}
	return list
}

// InForge is where the forge shows the same. Kind is what it calls that, as src or blame.
func (p *codePage) InForge(kind string) string {
	return p.HTMLURL + "/" + kind + "/commit/" + p.Commit.ID + "/" + escaped(p.Path)
}

// Edit is where the forge lets this person change the file, if they may.
func (p *codePage) Edit() string {
	if p.Branch == "" || !p.Permissions.Push || p.Archived || p.File == nil || p.File.Lines == nil || p.File.Cut || p.File.LFS {
		return ""
	}
	return p.HTMLURL + "/_edit/" + escaped(p.Branch) + "/" + escaped(p.Path)
}

func isFolder(e forge.Entry) bool { return e.Mode == "040000" || e.Mode == "40000" }

// find walks from the outermost folder to a path. It compares names that the forge tells, so nobody gets elsewhere with an odd one.
func (s *site) find(ctx context.Context, access string, p *codePage) (forge.Entry, error) {
	here := forge.Entry{Mode: "040000", ID: p.Commit.ID}
	if p.Path == "" {
		return here, nil
	}
next:
	for name := range strings.SplitSeq(p.Path, "/") {
		if !isFolder(here) {
			return here, forge.ErrNotFound
		}
		for page := 1; page <= pagesOfNames; page++ {
			list, all, err := s.folder(ctx, access, p.Repository, here.ID, page)
			if err != nil {
				return here, err
			}
			if i := slices.IndexFunc(list, func(e forge.Entry) bool { return e.Name == name }); i >= 0 {
				here = list[i]
				continue next
			} else if page*forge.PageOfFolder >= all {
				return here, forge.ErrNotFound
			}
		}
		return here, forge.ErrTooLarge
	}
	return here, nil
}

// readPath reads a folder or a file.
func (s *site) readPath(ctx context.Context, access string, p *codePage) error {
	if err := s.readVersion(ctx, access, p); err != nil {
		if errors.Is(err, forge.ErrNotFound) {
			s.readVersions(ctx, access, p)
		}
		return err
	}
	var err error
	each(3, func(i int) {
		switch i {
		case 0:
			s.readVersions(ctx, access, p)
		case 1:
			if p.Path == "" {
				return
			}
			quick, cancel := context.WithTimeout(ctx, LongestLook/3) // Git looks through the whole history for a path that hasn't changed for long
			defer cancel()
			if last, all, err := s.last(quick, access, p.Repository, p.Commit.ID, p.Path); err == nil {
				p.Last, p.Changes = &last, all
			}
		case 2:
			var one forge.Entry
			if one, err = s.find(ctx, access, p); err != nil {
				return
			} else if isFolder(one) {
				err = s.readFolder(ctx, access, p, one)
			} else {
				err = s.readFile(ctx, access, p, one)
			}
		}
	})
	return err
}

func (s *site) readFolder(ctx context.Context, access string, p *codePage, one forge.Entry) error {
	list, all, err := s.folder(ctx, access, p.Repository, one.ID, 1)
	if err != nil {
		return err
	}
	p.Folder = &codeFolder{All: all}
	for _, e := range list {
		r := row{Name: inLine(e.Name), Address: p.fileAt(path.Join(p.Path, e.Name), p.At), Folder: isFolder(e), Size: size(e.Size)}
		switch compare.Mode(e.Mode) {
		case compare.Program:
			r.Kind = "program"
		case compare.Link:
			r.Kind, r.Size = "link", ""
		case compare.Module:
			r.Kind, r.Size = "another repository, at "+short(e.ID), ""
		}
		if r.Folder {
			r.Size = ""
		}
		p.Folder.Rows = append(p.Folder.Rows, r)
	}
	slices.SortStableFunc(p.Folder.Rows, func(a, b row) int {
		switch {
		case a.Folder && !b.Folder:
			return -1
		case b.Folder && !a.Folder:
			return 1
		}
		return 0
	})
	return nil
}

var lfs = regexp.MustCompile(`^version https://git-lfs\.github\.com/spec/v1\n(?:[a-z0-9.-]+ [^\n]*\n)*size ([0-9]{1,18})\n`)

func (s *site) readFile(ctx context.Context, access string, p *codePage, one forge.Entry) error {
	f := &codeFile{Size: size(one.Size)}
	p.File = f
	mode := compare.Mode(one.Mode)
	switch {
	case mode == compare.Module:
		f.Size, f.Says = "", "This is another repository, at commit "+short(one.ID)+". Git only keeps that name here. The file .gitmodules says where it is."
		return nil
	case one.Size > longestFile:
		f.Says = "It is too long to show it here."
		return nil
	case mode == compare.Program:
		f.Kind = "program"
	}
	text, err := s.forge.File(ctx, access, p.Repository, one)
	if err != nil {
		return err
	}
	if mode == compare.Link {
		f.Size, f.Kind, f.Link = "", "link", inLine(string(text))
		if to := string(text); !path.IsAbs(to) && utf8.ValidString(to) {
			if to = path.Join(path.Dir(p.Path), to); to == "." {
				f.Target = p.fileAt("", p.At)
			} else if to != ".." && !strings.HasPrefix(to, "../") {
				f.Target = p.fileAt(to, p.At)
			}
		}
		return nil
	}
	f.read(text)
	return nil
}

// read makes lines of what is in a file.
func (f *codeFile) read(content []byte) {
	if bytes.IndexByte(content, 0) >= 0 {
		f.Says = "It isn't text, so there is nothing to read here."
		return
	}
	if len(content) == 0 {
		f.Says = "It is empty."
		return
	}
	text := string(content)
	if found := lfs.FindStringSubmatch(text); found != nil {
		n, _ := strconv.ParseInt(found[1], 10, 64)
		f.LFS, f.Says = true, "Git LFS keeps what is in it elsewhere, "+size(n)+" of it. Here is only the note that says so."
	}
	if !utf8.Valid(content) {
		letters := make([]rune, len(content))
		for i, b := range content {
			letters[i] = rune(b) // the first 256 characters are those of Latin-1
		}
		text, f.Says = string(letters), "It isn't UTF-8. Giteon reads it as Latin-1, so some letters may be wrong."
	}
	lines, returns := strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n"), strings.Count(text, "\r\n")
	dos := returns > 0 && returns == strings.Count(text, "\n") // then it isn't worth saying on every line
	if dos && f.Says == "" {
		f.Says = "Its lines end as on Windows, with a carriage return."
	}
	if f.Cut = len(lines) > linesOfFile; f.Cut {
		lines = lines[:linesOfFile]
	}
	odd := 0
	for i, one := range lines {
		one = strings.TrimSuffix(one, "\n")
		rest := ""
		if without, found := strings.CutSuffix(one, "\r"); found {
			if one = without; !dos {
				rest = "␍"
			}
		}
		for _, r := range one {
			if r != '\t' && unseen(r) {
				odd++
			}
		}
		if odd > oddOfFile {
			f.Lines, f.Cut, f.Says = nil, false, "It has too many characters that nobody would see, so there is nothing to read here."
			return
		}
		shown, found := visible(one, "\t")
		f.Unseen = f.Unseen || found
		f.Lines = append(f.Lines, line{i + 1, shown + rest})
	}
}

func (s *site) readHistory(ctx context.Context, access string, p *codePage, number int) (err error) {
	p.History = &codeHistory{}
	if err := s.readVersion(ctx, access, p); err != nil {
		if errors.Is(err, forge.ErrNotFound) {
			s.readVersions(ctx, access, p)
		}
		return err
	}
	each(2, func(i int) {
		if i == 0 {
			s.readVersions(ctx, access, p)
			return
		}
		p.History.List, p.History.All, err = s.forge.History(ctx, access, p.Repository, p.Commit.ID, p.Path, number)
	})
	if errors.Is(err, forge.ErrTooLarge) {
		p.History.TooLong = true
		return nil
	} else if err != nil {
		return err
	} else if len(p.History.List) == 0 {
		return forge.ErrNotFound
	}
	// The next pages begin at the same commit, so that nothing moves from one to the other when somebody pushes.
	to := func(page int) string {
		return p.address("commits", p.Commit.ID, url.Values{"path": {p.Path}, "page": {strconv.Itoa(page)}})
	}
	if number > 1 {
		p.History.Newer = to(number - 1)
	}
	if number*forge.PageOfHistory < p.History.All {
		p.History.Older = to(number + 1)
	}
	return nil
}

// CommitAt leads to what a commit changes.
func (p *codePage) CommitAt(id string) string { return p.address("commits/"+id, "", nil) }

func (s *site) readChange(ctx context.Context, access string, p *codePage, id string) (err error) {
	if !commitID.MatchString(id) {
		return forge.ErrNotFound
	}
	if p.Commit, err = s.forge.Commit(ctx, access, p.Repository, id); err != nil {
		return err
	}
	one := &codeChange{}
	p.At, p.Change = p.Commit.ID, one
	title := p.Commit.Subject()
	var unseen [2]bool
	one.Title, unseen[0] = inProse(title)
	one.Text, unseen[1] = inProse(without(title, p.Commit.Content.Message))
	if one.Unseen = unseen[0] || unseen[1]; one.Title == "" {
		one.Title = "A commit without a message"
	}
	diff, cut, err := s.forge.DiffOf(ctx, access, p.Repository, p.Commit.ID, longestDiff)
	if errors.Is(err, forge.ErrSignedOut) || errors.Is(err, forge.ErrNotFound) {
		return err
	} else if err != nil {
		one.Unread = true // the message is worth something too
		return nil
	}
	one.read(diff, cut, func(name string) string { return p.fileAt(name, p.Commit.ID) })
	return nil
}

// without returns a message without its title, which stands above it. For a merge, that isn't always the first line.
func without(title, message string) string {
	lines := strings.Split(strings.TrimSpace(message), "\n")
	if i := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) == title }); i >= 0 {
		lines = slices.Delete(lines, i, i+1)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (c *codeChange) read(diff string, cut bool, address func(name string) string) {
	n, end := 0, 0
	for line := range strings.Lines(diff) {
		if n++; n > linesOfDiff || cut && !strings.HasSuffix(line, "\n") {
			diff, cut = diff[:end], true
			break
		}
		end += len(line)
	}
	files, whole := compare.Read(diff)
	c.Cut, c.NotAll = cut, !cut && !whole
	if odd(files) {
		c.Cut, files = true, nil
	}
	open := 0
	for i := range files {
		f := &files[i]
		n := 0
		for _, part := range f.Parts {
			n += len(part.Lines)
		}
		one := changedFile{side: describe(f), Title: inLine(f.Name), Open: open+n <= linesAtOnce}
		if f.Before != "" && f.Before != f.Name {
			one.Title, one.Name = inLine(f.Before), inLine(f.Name)
		}
		if one.Open {
			open += n
		}
		if f.Kind != compare.Gone {
			one.Address = address(f.Name)
		}
		c.Files = append(c.Files, one)
		c.Added, c.Removed = c.Added+f.Added, c.Removed+f.Removed
	}
}

// Says is for what the lines of a file don't say.
func (c changedFile) Says() bool {
	return c.Kind == compare.New || c.Kind == compare.Gone || c.Name != "" || c.Mode != ""
}
