package gateway

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/amiriteorg/giteon/internal/agents"
)

// A push begins with a list of commands, one for each ref: the old object, the new one, and the name. Git writes each
// in a "pkt-line", which begins with its length in four hexadecimal digits. 0000 ends the list, and the objects follow.
// See gitprotocol-pack(5).
type push struct {
	raw          []byte // the list as it came, up to and with its end
	refs         []string
	capabilities []string // what the client wants from the server
}

const mostCommands = 64 << 10 // bytes in memory, enough for some 500 refs

var (
	errPush = errors.New("the list of refs is not as Git writes it")

	command = regexp.MustCompile(`^(?:[0-9a-f]{40} [0-9a-f]{40}|[0-9a-f]{64} [0-9a-f]{64}) (refs/[^\x00-\x20\x7f]+)$`)
	shallow = regexp.MustCompile(`^shallow (?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// readPush reads the list and leaves the objects in body. It refuses whatever it doesn't know, because Forgejo might
// understand that in another way.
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
		if shallow.MatchString(text) && !found && len(p.refs) == 0 {
			continue
		}
		parts := command.FindStringSubmatch(text)
		if parts == nil {
			return p, fmt.Errorf("%w: a line that is no command", errPush)
		}
		p.refs = append(p.refs, parts[1])
		if found {
			p.capabilities = strings.Fields(capabilities)
		}
	}
}

func (p push) wants(capability string) bool {
	for _, c := range p.capabilities {
		if name, _, _ := strings.Cut(c, "="); name == capability {
			return true
		}
	}
	return false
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
		}
	}
	if p.wants("push-options") {
		for _, ref := range p.refs {
			why[ref] = "push options are not allowed here"
		}
	}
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
