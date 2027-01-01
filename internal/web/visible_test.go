package web

import "testing"

func TestVisible(t *testing.T) {
	for text, want := range map[string]struct {
		shown string
		found bool
	}{
		"Count the waves,\r\n\tthen — «Größe» 潮 مد وجزر\n": {"Count the waves,\n\tthen — «Größe» 潮 مد وجزر\n", false},
		"👩‍💻 ❤️ 👁️‍🗨️ 👍🏽 ☂️":                               {"👩‍💻 ❤️ 👁️‍🗨️ 👍🏽 ☂️", false},
		"if a\u202e == \u2066b":                         {"if a‹U+202E› == ‹U+2066›b", true},
		"Fix it.\U000e0045\U000e0076":                   {"Fix it.‹U+E0045›‹U+E0076›", true},
		"a\u200bb\u00adc\u200dd\ufeff":                  {"a‹U+200B›b‹U+00AD›c‹U+200D›d‹U+FEFF›", true},
		"a\ufe0f\ufe0f\ufe01\U000e0101":                 {"a‹U+FE0F›‹U+FE0F›‹U+FE01›‹U+E0101›", true},
		"1️⃣ #️⃣ 1\ufe0f 5\ufe0f+":                      {"1️⃣ #️⃣ 1‹U+FE0F› 5‹U+FE0F›+", true},
		"☀\u200dA =\ufe0f ^\u200d☀":                     {"☀‹U+200D›A =‹U+FE0F› ^‹U+200D›☀", true},
		"\u2065\ufff0\U000e0080\U000e01f0":              {"‹U+2065›‹U+FFF0›‹U+E0080›‹U+E01F0›", true},
		"« Ça va\u00a0? »\u3000\u202f":                  {"« Ça va\u00a0? »\u3000\u202f", false},
		"a\u200a\u2003b":                                {"a‹U+200A›‹U+2003›b", true},
		"می\u200cخواهم क्\u200dष ক্\u200cষ":             {"می\u200cخواهم क्\u200dष ক্\u200cষ", false},
		"می\u200c\u200cخ خ\u200c a\u200cb":              {"می‹U+200C›‹U+200C›خ خ‹U+200C› a‹U+200C›b", true},
		"〽️ \u2800\U0001d159\U00013441\U00016fe4\ue000": {"〽️ ‹U+2800›‹U+1D159›‹U+13441›‹U+16FE4›‹U+E000›", true},
		"👩🏽‍💻 a🏽":                                       {"👩🏽‍💻 a🏽", false},
		"one\rtwo\x1b[2J\u2028\u3164\x00":               {"one‹U+000D›two‹U+001B›[2J‹U+2028›‹U+3164›‹U+0000›", true},
	} {
		if shown, found := inProse(text); shown != want.shown || found != want.found {
			t.Errorf("inProse(%q) = %q, %t; want %q, %t", text, shown, found, want.shown, want.found)
		}
	}
	if shown := inCode("\ta\u00a0b\u3000c\r"); shown != "\ta‹U+00A0›b‹U+3000›c‹U+000D›" {
		t.Errorf("inCode = %q", shown)
	}
	if shown := inCode("می\u200cخ"); shown != "می‹U+200C›خ" {
		t.Errorf("inCode = %q", shown)
	}
	if shown := inLine("a\tb\nc\u00a0d e"); shown != "a‹U+0009›b‹U+000A›c‹U+00A0›d e" {
		t.Errorf("inLine = %q", shown)
	}
}
