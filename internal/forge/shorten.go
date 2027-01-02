package forge

import "io"

// shortened reads JSON and leaves out what a string has beyond longest bytes, as it is written there. The answer about a
// pull request contains its text, which can be very long, and the one about a fork contains the original repository.
// Giteon doesn't use those. Names of refs and people are shorter.
type shortened struct {
	from    io.Reader
	buffer  [32 << 10]byte // its own, because json and io.ReadAll sometimes ask for a single byte
	kept    []byte         // what nobody has read yet
	err     error          // comes after that
	inside  bool           // a string
	length  int            // of that string so far
	escaped int            // so many bytes still belong to an escape sequence, or -1 if the next one says how many
	leave   bool           // the rest of that string
	marks   bool           // it says so with missing, in place of what it leaves out
	made    []byte         // the room for kept
}

// marked is for an answer with texts that people read. One that goes on beyond what Giteon keeps of it ends in missing then. Wherever a
// text has this character itself, it is there twice. See whole.
type marked struct{ into any }

const missing = '\x7f' // JSON has it as it is

// Enough for every name that somebody can push: a path on Linux has at most 4,096 bytes, and JSON needs up to six for
// each. Git can copy longer names from another server. Two of those can become the same here.
const longest = 32 << 10

func (s *shortened) Read(b []byte) (int, error) {
	for len(s.kept) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		var n int
		n, s.err = s.from.Read(s.buffer[:])
		s.kept = s.made[:0]
		for _, c := range s.buffer[:n] {
			left := s.leave
			if s.keep(c) {
				s.kept = append(s.kept, c)
			}
			if s.marks && (s.leave && !left || !s.leave && c == missing) {
				s.kept = append(s.kept, missing)
			}
		}
		s.made = s.kept
	}
	n := copy(b, s.kept)
	s.kept = s.kept[n:]
	return n, nil
}

func (s *shortened) keep(c byte) bool {
	switch {
	case !s.inside:
		s.inside, s.length, s.leave = c == '"', 0, false
		return true
	case s.escaped < 0:
		s.escaped = 0
		if c == 'u' {
			s.escaped = 4
		}
	case s.escaped > 0:
		s.escaped--
	case c == '"':
		s.inside = false
		return true
	default:
		if s.length >= longest && c&0xc0 != 0x80 { // not in the middle of a character
			s.leave = true
		}
		if c == '\\' {
			s.escaped = -1
		}
	}
	s.length++
	return !s.leave
}
