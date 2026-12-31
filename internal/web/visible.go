package web

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	joiner = '\u200d' // makes one picture of two, such as a person with a computer
	inFull = '\ufe0f' // asks for the picture instead of the plain sign
	keycap = '\u20e3' // draws a key around a digit
)

// A person decides what agents read and what is merged, so they have to see everything that is there. These three replace
// characters that nobody sees, that look like others, or that change the order of others, by their numbers.

// inLine is for one line of code, and for names.
func inLine(text string) string {
	shown, _ := visible(text, "")
	return shown
}

// inCode is for a line of code, where people expect tabs.
func inCode(text string) string {
	shown, _ := visible(text, "\t")
	return shown
}

// inProse is for what people write to each other. Some languages have spaces of their own. Found says that something was replaced.
func inProse(text string) (shown string, found bool) {
	return visible(strings.ReplaceAll(text, "\r\n", "\n"), "\n\t\u00a0\u202f\u3000")
}

func visible(text, allowed string) (shown string, found bool) {
	var b strings.Builder
	letters := []rune(text)
	at := func(i int) rune {
		if i < 0 || i >= len(letters) {
			return ' '
		}
		return letters[i]
	}
	for i, r := range letters {
		before, after := at(i-1), at(i+1)
		switch {
		case r == inFull && (picture(before) || after == keycap && strings.ContainsRune("0123456789#*", before)),
			r == joiner && (before == inFull && picture(at(i-2)) || picture(before) || before >= '🏻' && before <= '🏿') && picture(after),
			!unseen(r), strings.ContainsRune(allowed, r):
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, "‹U+%04X›", r)
			found = true
		}
	}
	return b.String(), found
}

// picture is for signs that can have colors.
func picture(r rune) bool {
	return unicode.Is(unicode.So, r) || strings.ContainsRune("‼⁉ℹ↔⤴⤵〰◻◼◽◾", r)
}

func unseen(r rune) bool {
	return r != ' ' && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Zs, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) ||
		r == '\u2800' // a letter for blind people, without any dots
}
