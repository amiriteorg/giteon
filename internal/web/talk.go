package web

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"html/template"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/tasks"
)

const (
	mostSaid       = 100      // comments and reviews, the last ones
	mostWords      = 4 << 20  // bytes of HTML in all of them
	longestWritten = 32 << 10 // bytes of what somebody writes here, in JSON. Giteon keeps no more of a text when it reads that again
	longestUnsaid  = 64 << 10 // bytes of HTML on a page that has no form for it
	longestTitle   = 255      // bytes. The forge has no room for more

	sentBefore = 10 * time.Minute // Giteon looks for so long whether something is there already
)

// space is what is left on a page for what people have written.
type space struct {
	read int // bytes that Giteon reads as Markdown. What comes then is there as somebody has written it
	made int // and bytes of HTML that it writes. What doesn't fit is only in the forge
}

var allOfIt = space{longestProse, mostWords}

// talk is what people say about an issue or a pull request, and where this person can say something too.
type talk struct {
	Said    []said
	Earlier int  // that aren't here
	Silent  bool // some of it couldn't be read

	Talks   bool   // this person may say something
	Draft   string // what they have written and not sent yet
	Preview *words // the same as others would see it
	Wrong   string // why Giteon didn't send it
	Closes  bool   // this person may close it, or open it again
}

// words are what somebody has written to others.
type words struct {
	Prose   *prose
	Written string        // where the text is as somebody has written it
	Plain   template.HTML // the same here, if there is no page of it
	Unseen  bool
	Cut     bool
	Long    bool // there is no room for it
}

// said is a comment or a review.
type said struct {
	By, Does string
	At       time.Time
	Later    bool // somebody has changed it since
	Before   bool // it is about an earlier commit
	Lines    int  // comments on single lines
	Address  string
	Text     words
}

// one is something that somebody has said, before Giteon makes a page of its text.
type one struct {
	said
	text string
	cut  bool
}

func commented(comments []forge.Comment) (all []one) {
	for _, c := range comments {
		its := one{said{By: c.User.Login, Does: "wrote", At: c.At, Later: c.UpdatedAt.Sub(c.At) > time.Second, Address: c.HTMLURL}, c.Text, c.Cut}
		if c.Before != "" {
			its.By = elsewhere(c.Before)
		}
		all = append(all, its)
	}
	return all
}

// listen puts together what people have said, in the order in which they did.
func (t *talk) listen(all []one, p *codePage, itself string, left *space) {
	if t.Draft != "" {
		preview := p.words(t.Draft, false, "draft-", "", left)
		t.Preview = &preview
	}
	slices.SortStableFunc(all, func(a, b one) int { return a.At.Compare(b.At) })
	t.Earlier = max(0, len(all)-mostSaid)
	all = all[t.Earlier:]
	t.Said = make([]said, len(all))
	for i, one := range slices.Backward(all) { // if there is too much, the last ones are more important
		one.Text = p.words(one.text, one.cut, "s"+strconv.Itoa(i+1)+"-", itself, left)
		t.Said[i] = one.said
	}
}

// may says what this person can do. The forge decides again when they try.
func (t *talk) may(i forge.Issue, person int64, p *codePage) {
	t.Talks = !p.Archived && (!i.Locked || p.Permissions.Push)
	t.Closes = !p.Archived && (p.Permissions.Push || i.User.ID == person)
}

// Newest is where the last of what people say is in the list.
func (t *talk) Newest() int { return len(t.Said) - 1 }

// registerTalk adds what people can do on a page with a talk. Again says that they can also open it again.
func (s *site) registerTalk(mux *http.ServeMux, path string, again bool, page func(r *http.Request) (*subject, *codePage, *talk)) {
	mux.HandleFunc("POST "+path+"/comment", func(w http.ResponseWriter, r *http.Request) {
		of, p, t := page(r)
		of.then, of.problem = "#last", &t.Wrong
		of.do = func(ctx context.Context, access string, person, number int64) error {
			return s.say(ctx, access, p, t, person, number, r)
		}
		s.about(w, r, of)
	})
	for name, open := range map[string]bool{"close": false, "reopen": true} {
		if open && !again {
			continue
		}
		mux.HandleFunc("POST "+path+"/"+name, func(w http.ResponseWriter, r *http.Request) {
			of, p, _ := page(r)
			of.do = func(ctx context.Context, access string, person, number int64) error {
				return s.open(ctx, access, p, person, number, open)
			}
			s.about(w, r, of)
		})
	}
}

// attached is how the forge writes the address of a file that somebody has added to a text.
var attached = regexp.MustCompile(`^(?:/[^/?#]+/[^/?#]+)?/attachments/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

// words makes a page of a text, as long as there is something left for that. Own keeps its anchors apart from those of others, and itself
// leads to the page that it is on.
func (p *codePage) words(text string, cut bool, own, itself string, left *space) words {
	if text == "" {
		return words{}
	}
	if !p.AsText && len(text) <= left.read {
		left.read -= len(text)
		made, err := readProse(text, whereTo{link: func(to string) string {
			if file := attached.FindStringSubmatch(to); file != nil {
				return p.HTMLURL + "/attachments/" + file[1]
			}
			return p.leads("", to)
		}, picture: func(to string) string {
			if p.Commit.ID == "" {
				return ""
			}
			return p.shows("", to)
		}, own: own})
		if err == nil && len(made.HTML) <= left.made {
			left.made -= len(made.HTML)
			one := words{Prose: &made, Unseen: made.Unseen, Cut: cut}
			if itself != "" {
				one.Written = itself + "?as=text"
			}
			return one
		}
	}
	return asWritten(text, cut, left)
}

// ofIssue is the same for the text of an issue, which agents can get. If a page of it leaves something out, it is there as it is written.
func (p *codePage) ofIssue(text string, cut bool, own string, left *space) words {
	one := p.words(text, cut, own, "", left)
	if made := one.Prose; made != nil && (made.Hidden > 0 || made.Unseen) {
		return asWritten(text, cut, left)
	}
	return one
}

// asWritten is a text without a page of it.
func asWritten(text string, cut bool, left *space) words {
	shown, unseen := inProse(text)
	plain := html.EscapeString(shown)
	if len(plain) > left.made {
		return words{Long: true}
	}
	left.made -= len(plain)
	return words{Plain: template.HTML(plain), Unseen: unseen, Cut: cut}
}

// objection is why something that a form asks for isn't done, in words for the person.
type objection string

func (o objection) Error() string { return string(o) }

// errNotYet says that somebody only wants to see what they have written.
var errNotYet = errors.New("nobody has sent it yet")

// fits says what is wrong with a text that somebody wants to send.
func fits(text string) error {
	if strings.TrimSpace(text) == "" {
		return objection("Write something first.")
	} else if written, err := json.Marshal(text); err != nil || len(written) > longestWritten {
		return objection("It is too long for one text. Make it shorter, or make two of it.")
	}
	return nil
}

// written takes what somebody has written in a form, as others read it: browsers send lines as Windows ends them.
func written(r *http.Request, name string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(r.PostFormValue(name), "\r\n", "\n"), "\ufffd")
}

// unsaid is what somebody has written in a form, for a page without that form. Nobody counts such a page, so it has to be short.
func unsaid(r *http.Request) (texts []string, longer bool) {
	left := longestUnsaid
	for _, name := range []string{"title", "text"} {
		text := strings.ToValidUTF8(r.PostForm.Get(name), "\ufffd")
		if strings.TrimSpace(text) == "" {
			continue
		} else if left -= inHTML(text); left < 0 {
			return texts, true
		}
		texts = append(texts, text)
	}
	return texts, false
}

// say sends what somebody has written, or shows it to them first.
func (s *site) say(ctx context.Context, access string, p *codePage, t *talk, person, number int64, r *http.Request) error {
	t.Draft = written(r, "text")
	if err := fits(t.Draft); err != nil {
		return err
	} else if r.PostFormValue("look") != "" {
		return errNotYet
	} else if p.Archived {
		return objection("This repository is archived, so nobody can change anything in it.")
	}
	return s.sendOnce(ctx, person, func(ctx context.Context) (bool, error) {
		return s.forge.Said(ctx, access, p.Repository, number, person, t.Draft, time.Now().Add(-sentBefore))
	}, func(ctx context.Context) error {
		return s.forge.Say(ctx, access, p.Repository, number, t.Draft)
	})
}

// sendOnce sends something to the forge, unless it is there already. The same form can come twice: somebody presses its button twice, or
// again because nobody knows how the first one ended. That one goes on if the browser gives it up for the second.
func (s *site) sendOnce(ctx context.Context, person int64, there func(ctx context.Context) (bool, error), send func(ctx context.Context) error) error {
	end, ok := s.sending.begin(ctx, person)
	if !ok {
		return errBusy
	}
	defer end()
	until, _ := ctx.Deadline()
	ctx, cancel := context.WithDeadline(context.WithoutCancel(ctx), until)
	defer cancel()
	switch found, err := there(ctx); {
	case found:
		return nil
	case errors.Is(err, forge.ErrUnavailable) && !errors.Is(err, forge.ErrTooLarge):
		return objection("The forge doesn't answer now, so Giteon hasn't sent this. If you have sent it before, look whether it is there already.")
	}
	return unsent(send(ctx)) // others can write too much meanwhile, or the person may not see it. Then the forge says what they may
}

// open closes an issue or a pull request, or opens an issue again. Whoever has opened it may do that too, also if they may only read. So if
// somebody closes it who may write, its task ends. Otherwise, others could set the agents going again.
func (s *site) open(ctx context.Context, access string, p *codePage, person, number int64, open bool) error {
	if p.Archived { // the forge wouldn't mind
		return objection("This repository is archived, so nobody can change anything in it.")
	}
	until, _ := ctx.Deadline()
	ctx, cancel := context.WithDeadline(context.WithoutCancel(ctx), until) // both or none, also if the browser goes away
	defer cancel()
	err := unsent(s.forge.Open(ctx, access, p.Repository, number, open))
	if open || !p.Permissions.Push || err != nil && !errors.Is(err, errUnsure) { // the forge may have closed it without saying so
		return err
	} else if ended := s.tasks.End(ctx, person, p.Repository, number); ended != nil && !errors.Is(ended, tasks.ErrNoTask) {
		return ended
	}
	return err
}

// errUnsure means that nobody knows whether the forge has done something.
const errUnsure = objection("The forge didn't say whether it did that. Look before you try again.")

// unsent says why the forge didn't take something.
func unsent(err error) error {
	var refused *forge.Refused
	switch {
	case err == nil || errors.Is(err, forge.ErrSignedOut) || errors.Is(err, forge.ErrConsent) || errors.Is(err, forge.ErrNotFound):
		return err
	case errors.Is(err, forge.ErrForbidden):
		return objection("The forge doesn't let you do that here. Somebody may have closed this to others.")
	case errors.As(err, &refused) && strings.Contains(refused.Why, "open dependencies"):
		return objection("It depends on something that is still open. The forge shows what that is.")
	case errors.As(err, &refused) && strings.Contains(refused.Why, "already merged"):
		return objection("Somebody has merged it already.")
	case errors.As(err, &refused):
		return objection("The forge doesn't take this now. Look at it there.")
	}
	return errUnsure
}
