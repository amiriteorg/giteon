package forge

import "io"

// shortened reads JSON and leaves out what a string has beyond longest bytes, as it is written there. The answer about a
// pull request contains its text, which can be very long, and the one about a fork contains the original repository.
// Giteon doesn't use those. Names of refs and people are shorter.
type shortened struct {
	from    io.Reader
	inside  bool // a string
	length  int  // of that string so far
	escaped int  // so many bytes still belong to an escape sequence, or -1 if the next one says how many
	leave   bool // the rest of that string
}

const longest = 16 << 10

func (s *shortened) Read(b []byte) (int, error) {
	for {
		n, err := s.from.Read(b)
		kept := 0
		for _, c := range b[:n] {
			if s.keep(c) {
				b[kept] = c
				kept++
			}
		}
		if kept > 0 || err != nil || len(b) == 0 {
			return kept, err
		}
	}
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
