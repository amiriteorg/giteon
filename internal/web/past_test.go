package web

import (
	"strings"
	"testing"

	"github.com/amiriteorg/giteon/internal/record"
)

func TestTell(t *testing.T) {
	yes, no := true, false
	const a = "aaaaaaaaaaaaaaa"
	ref := func(after string, taken *bool) []record.Ref {
		return []record.Ref{{Name: "x", Before: "c", After: after, Taken: taken}}
	}
	began := func(number int64, e record.Entry) record.Entry { e.Number = number; return e }
	ends := func(e record.Entry, numbers ...int64) record.Entry { e.Number, e.Ends = 99, numbers; return e }
	pushing, proposing := record.Entry{What: record.Pushing, Agent: "fixer", Refs: ref(a, nil)}, record.Entry{What: record.Proposing, Agent: "fixer", Commit: a}
	merge := func(what string) record.Entry {
		return record.Entry{What: what, Person: 1, Agent: "fixer", Commit: a, Pull: 9, Into: "main"}
	}
	describe := func(what string) record.Entry { return record.Entry{What: what, Agent: "fixer", Commit: a, Pull: 9} }
	for name, tc := range map[string]struct {
		list []record.Entry
		want string
	}{
		"given to one":   {[]record.Entry{{What: record.Given, Person: 1, Agents: []string{"fixer"}, Commit: a, Into: "main"}}, "maria gave it to fixer, to begin at aaaaaaaaaa on main"},
		"given to three": {[]record.Entry{{What: record.Given, Person: 2, Agents: []string{"a", "b", "c"}, Commit: a, Into: "main"}}, "Somebody gave it to a, b and c, to begin at aaaaaaaaaa on main"},
		"read and ended": {[]record.Entry{{What: record.Read, Agent: "fixer"}, {What: record.Ended, Person: 1}}, "fixer got the text of the issue|maria ended it for all"},
		"pushed":         {[]record.Entry{began(4, pushing), ends(record.Entry{What: record.Pushed, Agent: "fixer", Refs: ref(a, &yes)}, 4)}, "fixer pushed aaaaaaaaaa to x"},
		"not pushed":     {[]record.Entry{began(4, pushing), ends(record.Entry{What: record.Pushed, Agent: "fixer", Refs: ref(a, &no)}, 4)}, "fixer tried to push aaaaaaaaaa to x, but the forge refused"},
		"deleted":        {[]record.Entry{{What: record.Pushed, Agent: "fixer", Refs: ref("", &yes)}, {What: record.Pushed, Agent: "fixer", Refs: ref("", &no)}}, "fixer deleted x|fixer tried to delete x, but the forge refused"},
		"the same push twice": {[]record.Entry{began(4, pushing), began(5, pushing), ends(record.Entry{What: record.Pushed, Agent: "fixer", Refs: ref(a, &no)}, 5)},
			"! fixer pushed aaaaaaaaaa to x. Giteon hasn't heard whether the forge took it|fixer tried to push aaaaaaaaaa to x, but the forge refused"},
		"proposed":     {[]record.Entry{began(4, proposing), ends(record.Entry{What: record.Proposed, Agent: "fixer", Commit: a, Pull: 9}, 4)}, "fixer proposed aaaaaaaaaa as #9"},
		"not proposed": {[]record.Entry{began(4, proposing), ends(record.Entry{What: record.Unproposed, Agent: "fixer", Commit: a}, 4)}, "fixer asked to propose aaaaaaaaaa, but that failed"},
		"one of two proposals": {[]record.Entry{began(4, proposing), began(5, proposing), ends(record.Entry{What: record.Unproposed, Agent: "fixer", Commit: a}, 5)},
			"! fixer asked to propose aaaaaaaaaa. Giteon hasn't heard how that ended|fixer asked to propose aaaaaaaaaa, but that failed"},
		"both proposals": {[]record.Entry{began(4, proposing), began(5, proposing), ends(record.Entry{What: record.Unproposed, Agent: "fixer", Commit: a}, 4, 5)}, "fixer asked to propose aaaaaaaaaa, but that failed"},
		"described":      {[]record.Entry{began(4, describe(record.Describing)), ends(describe(record.Described), 4)}, "fixer changed the title or the text of #9"},
		"not described":  {[]record.Entry{began(4, describe(record.Describing)), ends(describe(record.Undescribed), 4)}, "fixer asked to change the title or the text of #9, but the forge refused"},
		"no answer":      {[]record.Entry{began(4, describe(record.Describing))}, "! fixer asked to change the title or the text of #9. Giteon hasn't heard how that ended"},
		"merged":         {[]record.Entry{began(4, merge(record.Merging)), ends(merge(record.Merged), 4)}, "maria merged aaaaaaaaaa of fixer, #9, into main"},
		"not merged":     {[]record.Entry{began(4, merge(record.Merging)), ends(merge(record.Unmerged), 4)}, "maria asked to merge aaaaaaaaaa of fixer, #9, into main, but the forge refused"},
		"merged twice": {[]record.Entry{began(4, merge(record.Merging)), began(5, merge(record.Merging)), ends(merge(record.Unmerged), 5)},
			"! maria asked to merge aaaaaaaaaa of fixer, #9, into main. Giteon hasn't heard how that ended|maria asked to merge aaaaaaaaaa of fixer, #9, into main, but the forge refused"},
		"from a newer Giteon": {[]record.Entry{{What: "sung", Agent: "fixer"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, e := range tell(tc.list, map[int64]string{1: "maria"}) {
				one := e.Who + " " + e.Does
				if e.Commit != "" {
					one += " " + e.Commit
				}
				if one += e.Then; e.Branch != "" {
					one += " " + e.Branch
				}
				if one += e.Rest; e.Open {
					one = "! " + one
				}
				got = append(got, one)
			}
			if strings.Join(got, "|") != tc.want {
				t.Errorf("= %q\nwant %q", strings.Join(got, "|"), tc.want)
			}
		})
	}
}
