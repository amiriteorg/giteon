package web

import (
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/record"
)

// event is an entry of the record as a sentence. Its parts stand on the page in this order.
type event struct {
	At           time.Time
	Who, Does    string
	Commit, Then string
	Branch, Rest string
	Open         bool // nobody knows how it ended
}

// tell makes sentences. Of what happens in the forge, only the end is told if there is one. People has the names that the reader may know.
func tell(list []record.Entry, people map[int64]string) (events []event) {
	ended := map[int64]bool{}
	for _, e := range list {
		for _, number := range e.Ends {
			ended[number] = true
		}
	}
	for _, e := range list {
		if ended[e.Number] {
			continue
		}
		who := e.Agent
		if e.Person > 0 {
			if who = people[e.Person]; who == "" {
				who = "Somebody"
			}
		}
		one := event{At: e.At, Who: who, Commit: short(e.Commit)}
		pull := "#" + strconv.FormatInt(e.Pull, 10)
		switch e.What {
		case record.Given:
			one.Does, one.Then, one.Branch = "gave it to "+and(e.Agents)+", to begin at", " on", e.Into
		case record.Ended:
			one.Does = "ended it for all"
		case record.Read:
			one.Does = "got the text of the issue"
		case record.Proposing:
			one.Does, one.Then, one.Open = "asked to propose", ". Giteon hasn't heard how that ended", true
		case record.Proposed:
			one.Does, one.Then = "proposed", " as "+pull
		case record.Unproposed:
			one.Does, one.Then = "asked to propose", ", but that failed"
		case record.Describing:
			one.Does, one.Commit, one.Then, one.Open = "asked to change the title or the text of "+pull, "", ". Giteon hasn't heard how that ended", true
		case record.Described:
			one.Does, one.Commit = "changed the title or the text of "+pull, ""
		case record.Undescribed:
			one.Does, one.Commit, one.Then = "asked to change the title or the text of "+pull, "", ", but the forge refused"
		case record.Merging:
			one.Does, one.Then, one.Branch, one.Rest, one.Open = "asked to merge", " of "+e.Agent+", "+pull+", into", e.Into, ". Giteon hasn't heard how that ended", true
		case record.Merged:
			one.Does, one.Then, one.Branch = "merged", " of "+e.Agent+", "+pull+", into", e.Into
		case record.Unmerged:
			one.Does, one.Then, one.Branch, one.Rest = "asked to merge", " of "+e.Agent+", "+pull+", into", e.Into, ", but the forge refused"
		case record.Pushing, record.Pushed:
			for _, r := range e.Refs {
				one := event{At: e.At, Who: who, Does: "pushed", Commit: short(r.After), Then: " to", Branch: r.Name}
				if r.After == "" {
					one.Does, one.Then = "deleted", ""
				}
				if r.Taken == nil {
					one.Rest, one.Open = ". Giteon hasn't heard whether the forge took it", true
				} else if !*r.Taken && r.After == "" {
					one.Does, one.Rest = "tried to delete", ", but the forge refused"
				} else if !*r.Taken {
					one.Does, one.Rest = "tried to push", ", but the forge refused"
				}
				events = append(events, one)
			}
			continue
		default: // from a newer Giteon
			continue
		}
		events = append(events, one)
	}
	return events
}

func short(commit string) string { return commit[:min(10, len(commit))] }

func and(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
