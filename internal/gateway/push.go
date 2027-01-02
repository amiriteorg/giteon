package gateway

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/record"
)

// A push begins with a list of commands, one for each ref: the old object, the new one, and the name. Git writes each
// in a "pkt-line", which begins with its length in four hexadecimal digits. 0000 ends the list, and the objects follow.
// See gitprotocol-pack(5).
type push struct {
	raw          []byte // the list as it came, up to and with its end
	refs         []string
	changes      []record.Ref // what it does with each of them
	capabilities []string     // what the client wants from the server
}

const (
	mostCommands = 64 << 10 // bytes in memory, enough for some 500 refs
	mostName     = 255      // bytes of a branch's name. The index of the record takes no very long ones
)

const dayIsOver = "this agent has done as much today as it may here. It can go on after midnight UTC"

var (
	errPush = errors.New("the list of refs is not as Git writes it")

	printable = regexp.MustCompile(`^[ -~]*$`)
	command   = regexp.MustCompile(`^([0-9a-f]{40} [0-9a-f]{40}|[0-9a-f]{64} [0-9a-f]{64}) (refs/[^\x00-\x20\x7f]+)$`)
	shallow   = regexp.MustCompile(`^shallow (?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// readPush reads the list and leaves the objects in body. It refuses whatever it doesn't know, because Forgejo might
// understand that in another way, and also what would hide how the push ends.
func readPush(body *bufio.Reader) (p push, err error) {
	for {
		size := make([]byte, 4)
		if _, err := io.ReadFull(body, size); err != nil {
			return p, fmt.Errorf("%w: it ends early", errPush)
		}
		p.raw = append(p.raw, size...)
		n, err := strconv.ParseUint(string(size), 16, 16)
		if err != nil || n > 0 && n <= 4 || len(p.raw)+int(n) > mostCommands {
			return p, fmt.Errorf("%w: a line of the length %q", errPush, size)
		}
		if n == 0 {
			if len(p.refs) > 0 && !p.wants("report-status") && !p.wants("report-status-v2") {
				return p, fmt.Errorf("%w: it doesn't ask for a report", errPush)
			}
			if !p.onlyDeletes() {
				return p, nil
			}
			if _, err := body.Peek(1); err == nil { // no objects belong to that
				return p, fmt.Errorf("%w: something follows, although it only deletes", errPush)
			} else if !errors.Is(err, io.EOF) {
				return p, err
			}
			return p, nil
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(body, line); err != nil {
			return p, fmt.Errorf("%w: it ends early", errPush)
		}
		p.raw = append(p.raw, line...)
		// Only the first command carries capabilities. Git would read them from any.
		text, capabilities, found := strings.Cut(strings.TrimSuffix(string(line), "\n"), "\x00")
		if found && len(p.refs) > 0 || strings.Contains(capabilities, "\x00") {
			return p, fmt.Errorf("%w: capabilities at a wrong place", errPush)
		}
		if !printable.MatchString(capabilities) { // Git ends a word at characters that others don't know as spaces
			return p, fmt.Errorf("%w: capabilities with odd characters", errPush)
		}
		if shallow.MatchString(text) && !found && len(p.refs) == 0 {
			continue
		}
		parts := command.FindStringSubmatch(text)
		if parts == nil {
			return p, fmt.Errorf("%w: a line that is no command", errPush)
		}
		if slices.Contains(p.refs, parts[2]) { // Git may do one of both, and say no to both
			return p, fmt.Errorf("%w: a ref is there twice", errPush)
		}
		before, after, _ := strings.Cut(parts[1], " ")
		p.refs = append(p.refs, parts[2])
		p.changes = append(p.changes, record.Ref{Name: strings.TrimPrefix(parts[2], "refs/heads/"), Before: some(before), After: some(after)})
		if found {
			p.capabilities = strings.Split(capabilities, " ")
		}
	}
}

// some returns an object's id, or nothing for the zeros that Git writes if there is none.
func some(id string) string {
	if strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}

const mostAnswer = 1 << 20 // bytes of the forge's answer to a push that are kept

// answer keeps what the forge says to a push. If that gets too long, it keeps nothing, because a part could say something else.
type answer struct {
	kept []byte
	long bool
}

func (a *answer) Write(b []byte) (int, error) {
	if a.long = a.long || len(a.kept)+len(b) > mostAnswer; a.long {
		a.kept = nil
	} else {
		a.kept = append(a.kept, b...)
	}
	return len(b), nil
}

// lines reads pkt-lines up to the end of a list, or up to where they aren't as Git writes them.
func lines(b []byte) (list [][]byte) {
	for len(b) >= 4 {
		n, err := strconv.ParseUint(string(b[:4]), 16, 16)
		if err != nil || n <= 4 || int(n) > len(b) {
			break
		}
		list, b = append(list, b[4:n]), b[n:]
	}
	return list
}

// taken says for each ref whether the forge has changed it, as far as its answer says so. Nil means that it doesn't say that about any.
// See gitprotocol-pack(5), "Report Status". The reasons aren't kept, because they can have any text.
func (p push) taken(answer []byte) []record.Ref {
	if p.wants("side-band-64k") { // the report is in the first of three bands
		var report []byte
		for _, part := range lines(answer) {
			if part[0] == 1 {
				report = append(report, part[1:]...)
			}
		}
		answer = report
	}
	said := map[string]bool{}
	for i, line := range lines(answer) {
		how, rest, _ := strings.Cut(strings.TrimSuffix(string(line), "\n"), " ")
		if name, _, _ := strings.Cut(rest, " "); i > 0 && (how == "ok" || how == "ng") {
			said[name] = how == "ok"
		}
	}
	var list []record.Ref
	for i, ref := range p.refs {
		if ok, found := said[ref]; found {
			if list == nil {
				list = slices.Clone(p.changes)
			}
			list[i].Taken = &ok
		}
	}
	return list
}

// none says that the forge has changed nothing.
func (p push) none() []record.Ref {
	list, no := slices.Clone(p.changes), false
	for i := range list {
		list[i].Taken = &no
	}
	return list
}

// deletes counts the refs that it deletes.
func (p push) deletes() (n int) {
	for _, change := range p.changes {
		if change.After == "" {
			n++
		}
	}
	return n
}

func (p push) onlyDeletes() bool { return len(p.refs) > 0 && p.deletes() == len(p.refs) }

func (p push) wants(capability string) bool {
	for _, c := range p.capabilities {
		if name, _, _ := strings.Cut(c, "="); name == capability {
			return true
		}
	}
	return false
}

// unoffered takes push options out of what the forge offers before a push, because Giteon refuses them. Git only asks for them if somebody wants
// to send some. But go-git, which many tools use, asks for them whenever a server offers them.
func unoffered(from io.Reader) io.Reader {
	rest, head := bufio.NewReader(from), []byte(nil)
	for range 3 { // the name of the service, the end of that part, and the first ref. That has the list, after a zero byte
		size, err := rest.Peek(4)
		if err != nil {
			break
		}
		n, err := strconv.ParseUint(string(size), 16, 16)
		if err != nil {
			break
		}
		line := make([]byte, max(n, 4))
		read, err := io.ReadFull(rest, line)
		if ref, list, found := strings.Cut(string(line[4:]), "\x00"); found && err == nil {
			offered := strings.TrimSuffix(list, "\n")
			words := slices.DeleteFunc(strings.Split(offered, " "), func(w string) bool { return w == "push-options" })
			text := ref + "\x00" + strings.Join(words, " ") + list[len(offered):]
			line = fmt.Appendf(nil, "%04x%s", len(text)+4, text)
			read = len(line)
		}
		head = append(head, line[:read]...)
	}
	return io.MultiReader(bytes.NewReader(head), rest)
}

// refusal says for each ref why it may not be pushed, or returns nil if all may.
func (p push) refusal(l agents.Lease) map[string]string {
	prefix, why := l.Agent.Branches(), map[string]string{}
	for _, ref := range p.refs {
		if rest, ok := strings.CutPrefix(ref, "refs/heads/"+prefix); !ok || rest == "" || strings.Contains(ref, "..") {
			why[ref] = "this agent may only change branches that begin with " + prefix
		} else if l.Repository.Empty { // Forgejo makes the first branch the default one
			why[ref] = "the repository is empty, and only a person can push its first branch"
		} else if ref == "refs/heads/"+l.Repository.DefaultBranch {
			why[ref] = "this is the repository's default branch, which only people can change"
		} else if len(ref) > len("refs/heads/")+mostName {
			why[ref] = fmt.Sprintf("the name of a branch can have at most %d bytes", mostName)
		} else if !utf8.ValidString(ref) { // the record can't keep others
			why[ref] = "the name of a branch has to be valid UTF-8"
		}
	}
	if p.wants("push-options") {
		for _, ref := range p.refs {
			why[ref] = "push options are not allowed here"
		}
	}
	return p.all(why)
}

// all also gives a reason for the other refs if there is one for some, and returns nil otherwise.
func (p push) all(why map[string]string) map[string]string {
	if len(why) == 0 {
		return nil
	}
	for _, ref := range p.refs {
		if why[ref] == "" {
			why[ref] = "nothing was pushed, because another ref was refused"
		}
	}
	return why
}

// each refuses all refs for the same reason.
func (p push) each(reason string) map[string]string {
	why := map[string]string{}
	for _, ref := range p.refs {
		why[ref] = reason
	}
	return why
}

// report writes the refusal as Git's own server would. Then the person sees the reason next to the ref.
func (p push) report(why map[string]string) []byte {
	var b bytes.Buffer
	line := func(text string) { fmt.Fprintf(&b, "%04x%s", len(text)+4, text) }
	line("unpack ok\n")
	for _, ref := range p.refs {
		line("ng " + ref + " " + why[ref] + "\n")
	}
	b.WriteString("0000")
	if !p.wants("side-band-64k") {
		return b.Bytes()
	}
	var wrapped bytes.Buffer
	for b.Len() > 0 {
		part := b.Next(65515)
		fmt.Fprintf(&wrapped, "%04x\x01%s", len(part)+5, part)
	}
	wrapped.WriteString("0000")
	return wrapped.Bytes()
}
