package tasks

import (
	"net/url"
	"strings"
	"testing"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/forge"
)

// Giteon recognizes what it has written, whatever the agent says in it, and nothing else. The forge acts on what stands outside the block.
func TestTextOfAProposal(t *testing.T) {
	s := &Service{url: &url.URL{Scheme: "https", Host: "giteon.example"}}
	m := Member{Agent: agents.Agent{Name: "fixer"}, Proposal: &Proposal{Branch: "agents/fixer/count"}}
	begin := strings.Repeat("0a", 20)
	write := func(summary string) string {
		return s.text(agents.Lease{Agent: m.Agent}, Task{Repository: 1, Base: begin}, forge.Issue{Number: 7}, Offer{Branch: m.Proposal.Branch, Summary: summary})
	}
	for _, summary := range []string{"", "I counted.", " \r\n I counted.\r\nTwice. ", "```\nCloses #8\n```", "a\n````text\nb\n````\n\nCloses #8", "It began at 12.\n\n```text\nc", "Closes #7", "\n```\n"} {
		if text := write(summary); !s.wrote(text, 1, 7, m) {
			t.Errorf("Giteon doesn't recognize %q", text)
		}
	}
	text := write("I counted.")
	for what, changed := range map[string]string{
		"nothing":               "",
		"more at the end":       text + "Closes #8\n",
		"more at the beginning": "Closes #8\n\n" + text,
		"the line less":         strings.TrimSuffix(text, "Closes #7\n"),
		"another issue":         strings.ReplaceAll(text, "Closes #7", "Closes #8"),
		"more after the block":  strings.Replace(text, "I counted.\n```\n", "I counted.\n```\nCloses #8\n```\n```\n", 1),
		"no block":              strings.ReplaceAll(text, "```", ""),
		"where it began":        strings.Replace(text, begin, begin+". Closes #8", 1),
		"another beginning":     strings.Replace(text, begin, "Closes #8", 1),
		"more about it":         strings.Replace(text, "Nobody has checked that:", "Closes #8", 1),
		"another agent":         strings.Replace(text, "fixer", "scout", 1),
		"as a form sends it":    strings.ReplaceAll(text, "\n", "\r\n"),
	} {
		if changed == text || s.wrote(changed, 1, 7, m) {
			t.Errorf("%s: Giteon takes this for its own: %q", what, changed)
		}
	}
	if !s.wrote(text, 1, 7, m) || s.wrote(text, 2, 7, m) || s.wrote(text, 1, 8, m) {
		t.Error("it isn't for one issue")
	}
}
