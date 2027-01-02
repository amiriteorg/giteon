package web

import (
	"bytes"
	"cmp"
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
	longestFile    = 512 << 10
	linesOfFile    = 10000
	longestDiff    = 512 << 10
	linesOfDiff    = 6000
	linesAtOnce    = 2000 // of a diff. Files after that are closed
	oddOfFile      = 5000 // characters that nobody sees, each of which needs several others here
	longestPath    = 1000 // and name of a version. Every link on a page has both
	longestVersion = longestPath + len("refs/heads/")
	deepest        = 50           // each folder above is a link too
	pagesOfNames   = deepest + 20 // that Giteon looks through for a path. Most folders have one
	longestImage   = 8 << 20
	mostTags       = 50
	longestLink    = 4096 // as on Linux
	longestText    = 64 << 10
	longestRows    = 1 << 20  // in HTML, of a folder. Each has the path and the version in its address
	longestNames   = 64 << 10 // in HTML, of the branches or tags that somebody can choose
)

const (
	noMessage = "A commit without a message"
	notUTF8   = "Its name isn't UTF-8, so Giteon can't ask for it."
)

// codePage shows the code at one commit: a folder, a file, its history, or what a commit changes.
type codePage struct {
	forge.Repository
	Here string // names the part of the repository, as in the address

	At                string // what the address says about the version, and nothing for the default branch
	AsText            bool   // Markdown as it is written
	Branch, Tag       string // if it is one
	Commit            forge.Commit
	Path              string
	Branches, Tags    []version
	MoreBranches      int // in all, if some are missing in the list
	MoreTags          int
	Missing, NoChoice bool
	Odd               string // why Giteon can't show this, if it is there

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

	Name   string // of the file that says what is in the folder
	Readme *codeFile
}

type row struct {
	Name, Kind, Size, Address string // without an address if it would lead to something else
	Folder                    bool
}

type codeFile struct {
	Lines   []line
	Size    string
	Kind    string
	Says    string // why there is no text, or what is special about it
	Letters string // the part of that which also matters on a page
	Target  string // of a link, in this repository
	Link    string // the same as it is written there
	Cut     bool
	Unseen  bool // it has characters that nobody would see
	LFS     bool

	content string // the lines, as they are in the file
	AsText  string // where Markdown is as somebody has written it
	Prose   *prose // the same as a page, if it is Markdown
	Picture string // where the picture is, if it is one
}

type line struct {
	Number int
	Text   string
}

type codeHistory struct {
	List         []forge.Commit
	All          int
	Newer, Older string // addresses
	Unread       bool
}

type codeChange struct {
	Title, Text    string
	TextCut        bool
	Unseen         bool
	Files          []changedFile
	Added, Removed int
	Cut, Unread    bool
	NotAll         bool // Giteon doesn't understand everything in it
	Odd            bool // it has too many characters that nobody would see
}

// Counted says that all of it is here, so the numbers are right.
func (c *codeChange) Counted() bool { return !c.Cut && !c.Unread && !c.NotAll && !c.Odd }

type changedFile struct {
	side
	By      string // what changes it, in words
	Title   string
	Address string // where all of it is, if it is still there
	Open    bool
}

func (s *site) registerCode(mux *http.ServeMux) {
	const page = "/repositories/{id}"
	mux.HandleFunc("GET "+page+"/files", func(w http.ResponseWriter, r *http.Request) { s.code(w, r, "files", s.readPath) })
	mux.HandleFunc("GET "+page+"/files/{path...}", func(w http.ResponseWriter, r *http.Request) { s.code(w, r, "files", s.readPath) })
	mux.HandleFunc("GET "+page+"/pictures/{path...}", s.picture)
	mux.HandleFunc("GET "+page+"/commits", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.FormValue("page")) // 0 for a word
		if r.FormValue("page") == "" {
			number = 1
		}
		s.code(w, r, "commits", func(ctx context.Context, access string, p *codePage) error {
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
		s.notFound(w, r)
		return
	}
	p := &codePage{Here: here, At: r.FormValue("at"), Path: r.PathValue("path"), AsText: r.FormValue("as") == "text"}
	if here == "commits" {
		p.Path = r.FormValue("path")
	}
	p.Path, p.At = strings.Clone(strings.Trim(p.Path, "/")), strings.Clone(p.At) // what Giteon remembers by these must not keep the whole address
	s.look(w, r, strings.TrimPrefix(r.URL.RequestURI(), repositories), func(ctx context.Context, access string, _ forge.User, c *content) error {
		if p.Repository, err = s.forge.Repository(ctx, access, id); err != nil {
			return err
		} else if err := s.readCode(ctx, access, p, do); err != nil {
			return err
		}
		if p.Missing || p.Odd != "" {
			c.status = http.StatusNotFound
		}
		c.Title, c.Code = p.title(), p
		return nil
	})
}

func (s *site) readCode(ctx context.Context, access string, p *codePage, do func(ctx context.Context, access string, p *codePage) error) error {
	if !p.Permissions.Pull || p.Empty {
		p.Path, p.At = "", "" // nobody has looked whether that is there
		return nil
	}
	switch {
	case len(p.Path) > longestPath || strings.Count(p.Path, "/") >= deepest || len(p.At) > longestVersion:
		p.Odd = "Its address is too long for the pages here."
	case !utf8.ValidString(p.Path):
		p.Odd = notUTF8
	case p.Path != "" && !proper(p.Path):
		p.Odd = "Nothing in a repository should have such a name."
	}
	if p.Odd != "" {
		p.Path, p.At, p.Branch = "", "", p.DefaultBranch
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, LongestLook)
	defer cancel()
	switch err := do(ctx, access, p); {
	case errors.Is(err, forge.ErrNotFound) && p.Here == "commits" && p.Commit.ID != "" && strings.ContainsRune(p.Path, utf8.RuneError):
		p.Odd = notUTF8 // the forge puts this character into the names that it tells
	case errors.Is(err, forge.ErrNotFound):
		p.Missing = true // the person may see the code, so they may also hear what isn't there
	case errors.Is(err, errTwice):
		p.Odd = "Something in its address is there twice, so it isn't clear which one that is."
	case errors.Is(err, forge.ErrTooLarge):
		p.Odd = "There is too much in it for the pages here."
	default:
		return err
	}
	return nil
}

// proper says whether a path leads to itself in an address. Somebody can make others by hand, and Git keeps those too.
func proper(name string) bool {
	return utf8.ValidString(name) && !strings.Contains(name, "\x00") && !slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		return part == "" || part == "." || part == ".."
	})
}

var errTwice = errors.New("a name that is in a folder twice")

// commitID is the name of a commit, or as much of it as people usually write.
var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// named says whether Git allows a name for a branch or a tag. The forge understands others too, as questions about history.
func named(name string) bool {
	if strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) }) ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".") || !utf8.ValidString(name) {
		return false
	}
	return !slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		return part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock")
	})
}

// isID says whether a name is that of a commit in this repository, and not one that a branch could have.
func (p *codePage) isID(name string) bool {
	return objectID.MatchString(name) && (len(name) == 64) == (p.ObjectFormat == "sha256")
}

// plain says whether a name by itself means the branch that has it, and nothing else.
func (p *codePage) plain(name string) bool { return !p.isID(name) && !strings.HasPrefix(name, "refs/") }

// readVersion finds out which commit the page is about.
func (s *site) readVersion(ctx context.Context, access string, p *codePage) error {
	if p.At == p.DefaultBranch && p.plain(p.At) || p.At == "refs/heads/"+p.DefaultBranch {
		p.At = ""
	}
	from := p.At
	if !p.isID(from) {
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
	if errors.Is(err, forge.ErrNotFound) && commitID.MatchString(p.At) && !p.isID(p.At) { // no branch, but it can be the beginning of a commit's name
		one, problem := s.forge.Commit(ctx, access, p.Repository, p.At)
		if problem != nil {
			return problem
		}
		p.At, p.Branch, from = one.ID, "", one.ID
		list, all, err = s.forge.Commits(ctx, access, p.Repository, from, "", 1)
	}
	switch {
	case errors.Is(err, forge.ErrUnavailable): // whatever somebody has written into a commit, its files are there
		if p.Commit.ID = from; !p.isID(from) {
			p.Commit.ID, err = s.forge.PointsTo(ctx, access, p.Repository, from)
			return err
		}
		return nil
	case err != nil:
		return err
	case len(list) == 0:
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
		all      [2]int
		errs     [2]error
	)
	each(2, func(i int) {
		if i == 0 {
			branches, all[0], errs[0] = s.forge.Branches(ctx, access, p.Repository, mostBranches)
		} else {
			tags, all[1], errs[1] = s.forge.Tags(ctx, access, p.Repository, mostTags)
		}
	})
	p.NoChoice = errs[0] != nil || errs[1] != nil
	var list [2][]version
	for _, b := range branches {
		at := b.Name
		if !p.plain(at) {
			at = "refs/heads/" + at
		}
		list[0] = append(list[0], version{inLine(b.Name), at, b.Name == p.Branch})
	}
	for _, name := range tags {
		list[1] = append(list[1], version{inLine(name), "refs/tags/" + name, name == p.Tag})
	}
	p.Branches, p.MoreBranches = fitting(list[0], all[0])
	p.Tags, p.MoreTags = fitting(list[1], all[1])
}

// fitting leaves out what nobody can open here, and what a page has no room for. More is how many there are, if it hasn't all.
func fitting(list []version, all int) (some []version, more int) {
	room := longestNames
	for _, v := range list {
		if len(v.At) > longestVersion || strings.ContainsRune(v.At, utf8.RuneError) { // its name isn't UTF-8, and the forge doesn't tell it
			continue
		} else if room -= inHTML(v.Name) + inHTML(v.At); room < 0 {
			break
		}
		some = append(some, v)
	}
	if len(some) < all {
		more = all
	}
	return some, more
}

// inHTML is how long a text is in a page, where some characters take five.
func inHTML(text string) int {
	return len(text) + 4*strings.Count(text, `"`) + 4*strings.Count(text, "&") + 4*strings.Count(text, "'") + 4*strings.Count(text, "+") + 4*strings.Count(text, "<") + 4*strings.Count(text, ">")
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
		return inLine(p.Branch)
	case p.Tag != "":
		return inLine(p.Tag)
	}
	return "commit " + short(p.At)
}

func (p *codePage) title() string {
	switch {
	case p.Missing:
		return "There is nothing here · " + p.FullName
	case p.Odd != "":
		return "Giteon can't show this · " + p.FullName
	case p.Change != nil:
		return p.Change.Title + " · " + p.FullName
	case p.Path != "":
		return inLine(p.Path) + " · " + p.FullName
	case p.Here != "files":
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
func (p *codePage) AsIs() string { return p.as(p.Commit.ID, p.AsText) }

// AsPage leads from what is written back to the page that it makes.
func (p *codePage) AsPage() string { return p.as(p.At, false) }

func (p *codePage) as(at string, text bool) string {
	return p.address("files/"+escaped(p.Path), at, url.Values{"as": {map[bool]string{true: "text"}[text]}})
}

var lineOfFile = regexp.MustCompile(`^(L[1-9][0-9]{0,5})(-L?[0-9]+)?$`)

// leads is where a link goes that is written in a file of this folder. Nothing is for what isn't on the web or in this repository.
func (p *codePage) leads(folder, to string) string {
	u, err := url.Parse(to)
	if err != nil {
		return ""
	}
	if u.Scheme != "" || u.Host != "" {
		if u.Scheme == "mailto" && u.Opaque != "" || (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			return u.String()
		}
		return ""
	}
	below := ""
	if line := lineOfFile.FindStringSubmatch(u.Fragment); line != nil {
		below = "#" + line[1]
	} else if id := anchor(u.Fragment); id != "" {
		below = (&url.URL{Fragment: id}).String()
	}
	if u.Path == "" {
		return below
	}
	name, found := within(folder, u.Path)
	if !found {
		return ""
	}
	return p.fileAt(name, p.At) + below
}

// shows is the address of a picture that is written in a file of this folder, if it is in this repository.
func (p *codePage) shows(folder, to string) string {
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" {
		return ""
	}
	name, found := within(folder, u.Path)
	if !found || !isPicture(name) {
		return ""
	}
	return p.address("pictures/"+escaped(name), p.Commit.ID, nil)
}

// within finds a path that is written in a file of a folder. From a slash, it goes from the outermost one.
func within(folder, to string) (name string, found bool) {
	if !path.IsAbs(to) {
		to = path.Join(folder, to)
	}
	if to = strings.TrimPrefix(path.Clean(to), "/"); to == "." || to == "" {
		return "", true
	}
	return to, proper(to)
}

// Below leads to something in this folder.
func (p *codePage) Below(name string) string { return p.fileAt(path.Join(p.Path, name), p.At) }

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
	asked := 0
	for name := range strings.SplitSeq(p.Path, "/") {
		if !isFolder(here) {
			return here, forge.ErrNotFound
		}
		found, folder, whole := 0, here.ID, false
		for page := 1; asked < pagesOfNames; page++ {
			asked++
			list, all, err := s.folder(ctx, access, p.Repository, folder, page)
			if err != nil {
				return here, err
			}
			for _, e := range list {
				if e.Name == name {
					here, found = e, found+1
				}
			}
			if whole = page*forge.PageOfFolder >= all; whole {
				break
			}
		}
		switch {
		case found > 1:
			return here, errTwice
		case !whole:
			return here, forge.ErrTooLarge
		case found == 0:
			return here, forge.ErrNotFound
		}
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
	named := map[string]int{}
	for _, e := range list {
		named[e.Name]++
	}
	if i := readme(list); i >= 0 && named[list[i].Name] == 1 {
		f := &codeFile{Size: size(list[i].Size)}
		if text, err := s.forge.File(ctx, access, p.Repository, list[i]); errors.Is(err, forge.ErrSignedOut) {
			return err
		} else if err == nil { // without it, the folder is worth something too, and the list still has it
			f.read(text)
			p.Folder.Name, p.Folder.Readme = list[i].Name, f
			p.makePage(f, p.Path, list[i].Name)
		}
	}
	room := longestRows
	for _, e := range list {
		r := row{Name: inLine(e.Name), Folder: isFolder(e), Size: size(e.Size)}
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
		if named[e.Name] > 1 || !proper(e.Name) || strings.Contains(e.Name, "/") {
			r.Kind = "not clear what Git makes of this name"
		} else {
			r.Address = p.fileAt(path.Join(p.Path, e.Name), p.At)
		}
		if room -= inHTML(r.Name) + inHTML(r.Kind) + inHTML(r.Address); room < 0 {
			break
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

// readme returns which file says what is in a folder.
func readme(list []forge.Entry) int {
	for _, name := range []string{"readme.md", "readme.markdown", "readme", "readme.txt"} {
		if i := slices.IndexFunc(list, func(e forge.Entry) bool {
			mode := compare.Mode(e.Mode)
			return strings.EqualFold(e.Name, name) && !isFolder(e) && mode != compare.Link && mode != compare.Module && e.Size <= longestProse
		}); i >= 0 {
			return i
		}
	}
	return -1
}

func isMarkdown(name string) bool {
	return slices.Contains([]string{".md", ".markdown", ".mdown", ".mkd"}, strings.ToLower(path.Ext(name)))
}

// makePage makes one of a file in a folder, if it is Markdown. If that is too much work, there are only its lines.
func (p *codePage) makePage(f *codeFile, folder, name string) {
	if !isMarkdown(name) || f.Lines == nil || f.Cut || f.LFS || len(f.content) > longestProse {
		return
	}
	f.AsText = p.address("files/"+escaped(path.Join(folder, name)), p.At, url.Values{"as": {"text"}})
	if p.AsText {
		return
	}
	if made, err := readProse(f.content, whereTo{link: func(to string) string { return p.leads(folder, to) }, picture: func(to string) string { return p.shows(folder, to) }}); err == nil {
		f.Prose = &made
	} else {
		f.AsText = ""
	}
}

var lfs = regexp.MustCompile(`^version https://git-lfs\.github\.com/spec/v1\n(?:[a-z0-9.-]+ [^\n]*\n)*size ([0-9]{1,18})\n$`)

func (s *site) readFile(ctx context.Context, access string, p *codePage, one forge.Entry) error {
	f := &codeFile{Size: size(one.Size)}
	p.File = f
	mode := compare.Mode(one.Mode)
	switch {
	case mode == compare.Module:
		f.Size, f.Says = "", "This is another repository, at commit "+short(one.ID)+". Git only keeps that name here. The file .gitmodules says where it is."
		return nil
	case mode != compare.Link && isPicture(p.Path) && one.Size <= longestImage:
		f.Picture = p.address("pictures/"+escaped(p.Path), p.Commit.ID, nil)
		if one.Size > longestFile {
			f.Says = "Giteon hasn't looked into it, because it is long. If you see no picture here, it is something else."
			return nil
		}
	case one.Size > longestFile || mode == compare.Link && one.Size > longestLink:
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
		if to, found := within(path.Dir(p.Path), string(text)); found && !path.IsAbs(string(text)) {
			f.Target = p.fileAt(to, p.At)
		}
		return nil
	}
	f.read(text)
	if f.Picture != "" && !f.LFS {
		if kindOfPicture(p.Path, text) == "" { // only its name says so
			f.Picture = ""
		} else if !isDrawing(p.Path) { // nobody reads its bytes
			*f = codeFile{Size: f.Size, Picture: f.Picture}
		}
	}
	p.makePage(f, path.Dir(p.Path), path.Base(p.Path))
	return nil
}

func (f *codeFile) say(more string) { f.Says = strings.TrimSpace(f.Says + " " + more) }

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
		text = string(letters)
		f.Letters = "It isn't UTF-8. Giteon reads it as Latin-1, so some letters may be wrong."
		f.say(f.Letters)
	}
	f.content = text
	lines, returns := strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n"), strings.Count(text, "\r\n")
	dos := returns > 0 && returns == strings.Count(text, "\n") // then it isn't worth saying on every line
	if dos {
		f.say("Its lines end as on Windows, with a carriage return.")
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
	if number < 1 || number > 1<<20 {
		s.readVersions(ctx, access, p)
		return forge.ErrNotFound
	}
	each(2, func(i int) {
		if i == 0 {
			s.readVersions(ctx, access, p)
			return
		}
		p.History.List, p.History.All, err = s.forge.History(ctx, access, p.Repository, p.Commit.ID, p.Path, number)
	})
	if errors.Is(err, forge.ErrUnavailable) { // one of them can be enough. The forge has just told where the version is
		p.History.Unread, p.History.All = true, cmp.Or(p.History.All, p.Changes)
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
	var unread error
	if p.Commit, err = s.forge.Commit(ctx, access, p.Repository, id); errors.Is(err, forge.ErrUnavailable) && p.isID(id) {
		p.Commit, unread = forge.Commit{ID: id}, err // what it changes is worth something too
	} else if err != nil {
		return err
	}
	one := &codeChange{Title: "Giteon can't read what this commit says"}
	if unread == nil {
		one.message(p.Commit)
	}
	diff, cut, err := s.forge.DiffOf(ctx, access, p.Repository, p.Commit.ID, longestDiff)
	switch {
	case errors.Is(err, forge.ErrSignedOut) || errors.Is(err, forge.ErrNotFound) || err != nil && unread != nil:
		return err
	case err != nil:
		one.Unread = true // and so is the message
	default:
		one.read(diff, cut, "This commit", func(name string) string { return p.fileAt(name, p.Commit.ID) })
	}
	p.At, p.Change = p.Commit.ID, one
	return nil
}

// message is what somebody has written about a commit.
func (c *codeChange) message(of forge.Commit) {
	title, text := of.Subject(), of.Content.Message
	if len(text) > longestText {
		text, c.TextCut = strings.ToValidUTF8(text[:longestText], ""), true
	}
	var unseen [2]bool
	c.Title, unseen[0] = inProse(cmp.Or(title, noMessage))
	c.Text, unseen[1] = inProse(without(title, text))
	c.Unseen = unseen[0] || unseen[1]
}

// without returns a message without its title, which stands above it. For a merge, that isn't always the first line.
func without(title, message string) string {
	lines := strings.Split(strings.TrimSpace(message), "\n")
	if i := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) == title }); i >= 0 {
		lines = slices.Delete(lines, i, i+1)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// read makes files of a diff. By says what changes them, and address where they are then.
func (c *codeChange) read(diff string, cut bool, by string, address func(name string) string) {
	n, end, goesOn := 0, 0, cut // the last file does
	for line := range strings.Lines(diff) {
		if n++; n > linesOfDiff || cut && !strings.HasSuffix(line, "\n") {
			diff, cut, goesOn = diff[:end], true, !strings.HasPrefix(line, "diff --git ")
			break
		}
		end += len(line)
	}
	files, whole := compare.Read(diff)
	c.NotAll = !cut && !whole
	c.show(files, cut, goesOn, by, address)
}

// show puts files on the page. GoesOn says that there is more of the last one.
func (c *codeChange) show(files []compare.File, cut, goesOn bool, by string, address func(name string) string) {
	c.Cut = cut
	if c.Odd = odd(files); c.Odd {
		files = nil
	}
	open := 0
	for i := range files {
		f := &files[i]
		n := 0
		for _, part := range f.Parts {
			n += len(part.Lines)
		}
		one := changedFile{side: describe(f), By: by, Title: inLine(f.Name), Open: open+n <= linesAtOnce}
		if f.Before != "" && f.Before != f.Name {
			one.Title, one.Name = inLine(f.Before), inLine(f.Name)
		}
		if one.Open {
			open += n
		}
		if one.Cut = goesOn && i == len(files)-1; f.Kind != compare.Gone && (!one.Cut || len(f.Parts) > 0) && proper(f.Name) {
			one.Address = address(f.Name)
		}
		c.Files = append(c.Files, one)
		c.Added, c.Removed = c.Added+f.Added, c.Removed+f.Removed
	}
}

// Says is for what the lines of a file don't say.
func (c changedFile) Says() bool {
	return (!c.Cut || len(c.Parts) > 0) && (c.Kind == compare.New || c.Kind == compare.Gone || c.Name != "" || c.Mode != "")
}
