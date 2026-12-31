package web

import "testing"

func TestVisible(t *testing.T) {
	for text, want := range map[string]struct {
		shown string
		found bool
	}{
		"Count the waves,\r\n\tthen — «Größe» 潮 مد وجزر\n": {"Count the waves,\n\tthen — «Größe» 潮 مد وجزر\n", false},
		"👩‍💻 ❤️ 👁️‍🗨️ 👍🏽 ☂️":                               {"👩‍💻 ❤️ 👁️‍🗨️ 👍🏽 ☂️", false},
		"if a\u202e == \u2066b":           {"if a‹U+202E› == ‹U+2066›b", true},
		"Fix it.\U000e0045\U000e0076":     {"Fix it.‹U+E0045›‹U+E0076›", true},
		"a\u200bb\u00adc\u200dd\ufeff":    {"a‹U+200B›b‹U+00AD›c‹U+200D›d‹U+FEFF›", true},
		"a\ufe0f\ufe0f\ufe01\U000e0101":   {"a\ufe0f‹U+FE0F›‹U+FE01›‹U+E0101›", true},
		"one\rtwo\x1b[2J\u2028\u3164\x00": {"one‹U+000D›two‹U+001B›[2J‹U+2028›‹U+3164›‹U+0000›", true},
	} {
		if shown, found := visible(text); shown != want.shown || found != want.found {
			t.Errorf("visible(%q) = %q, %t; want %q, %t", text, shown, found, want.shown, want.found)
		}
	}
}
