package web

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	joiner = '\u200d' // makes one picture of two, such as a person with a computer
	apart  = '\u200c' // changes how two letters look that stand side by side, and so does the joiner
	inFull = '\ufe0f' // asks for the picture instead of the plain sign
	keycap = '\u20e3' // draws a key around a digit
)

// A person decides what agents read and what is merged, so they have to see everything that is there. These three replace
// characters that nobody sees, that look like a space, or that change the order of others, by their numbers.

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

// inProse is for what people write to each other. Some languages have spaces of their own, or write a word differently with a
// character between two letters. Found says that something was replaced.
func inProse(text string) (shown string, found bool) {
	return visible(strings.ReplaceAll(text, "\r\n", "\n"), "\n\t\u00a0\u202f\u3000"+string(apart))
}

// title is for what people call something.
func title(text string) string {
	shown, _ := inProse(text)
	if strings.TrimSpace(shown) == "" { // nobody could point at it
		return "No title"
	}
	return shown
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
			(r == apart || r == joiner) && strings.ContainsRune(allowed, apart) && joins(before) && joins(after),
			!unseen(r), r != apart && strings.ContainsRune(allowed, r):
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
	return unicode.Is(unicode.So, r) || strings.ContainsRune("‼⁉ℹ↔⤴⤵〰〽◻◼◽◾", r)
}

func unseen(r rune) bool {
	return r != ' ' && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Zs, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) ||
		strings.ContainsRune("\u2800\U0001d159\U00013441\U00016fe4", r) // letters without anything in them, as one for blind people that has no dots
}

// joins is for letters whose form depends on what stands beside them.
func joins(r rune) bool {
	return unicode.In(r, unicode.Arabic, unicode.Syriac, unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya,
		unicode.Tamil, unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Sinhala, unicode.Khmer, unicode.Myanmar)
}

// elsewhere names somebody on another server. Whoever runs that server can call people anything, also with quotation marks.
func elsewhere(name string) string {
	return "“" + strings.NewReplacer("“", `"`, "”", `"`).Replace(inLine(name)) + "” on another server"
}
