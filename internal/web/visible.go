package web

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	joiner = '\u200d' // makes one picture of two, such as a person with a computer
	inFull = '\ufe0f' // asks for the picture instead of the plain sign
)

// visible replaces characters that nobody sees, or that change the order of others, by their numbers. A person decides
// what agents read and what is merged, so they have to see everything that is there. Found says that there were any.
func visible(text string) (shown string, found bool) {
	var b strings.Builder
	before := ' '
	for _, r := range strings.ReplaceAll(text, "\r\n", "\n") {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == inFull && unicode.IsGraphic(before) && before != ' ' && before != inFull, r == joiner && (before == inFull || unicode.Is(unicode.So, before) || unicode.Is(unicode.Sk, before)):
			b.WriteRune(r)
		case unseen(r):
			fmt.Fprintf(&b, "‹U+%04X›", r)
			found = true
		default:
			b.WriteRune(r)
		}
		before = r
	}
	return b.String(), found
}

func unseen(r rune) bool {
	switch {
	case r == '\u2028' || r == '\u2029', r == '\u034f', r == '\u115f' || r == '\u1160' || r == '\u3164' || r == '\uffa0', r == '\u2800', r == '\u17b4' || r == '\u17b5':
		return true // line ends that look like spaces, and letters without a shape
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Variation_Selector)
}
