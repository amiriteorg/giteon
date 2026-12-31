// Command drawing makes the picture on the front page from Giteon's own history: a dot for each commit, a branch for each
// pull request. Run it with "go generate ./internal/web" on main, then look at the page.
package main

import (
	"fmt"
	"html"
	"log"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/amiriteorg/giteon/internal/tracks"
)

type commit struct {
	tracks.Commit
	subject, body string
}

type pull struct {
	number int
	title  string
	merge  *commit
	line   tracks.Line
}

var merge = regexp.MustCompile(`^Merge pull request #(\d+) `)

func main() {
	head := strings.TrimSpace(git("rev-parse", "main"))
	commits := read()
	var dots []tracks.Commit
	for _, c := range commits {
		dots = append(dots, c.Commit)
	}
	var pulls []*pull
	var lines []tracks.Line
	for _, l := range tracks.Merged(head, dots) {
		c := commits[slices.IndexFunc(commits, func(c *commit) bool { return c.ID == l.To })]
		found := merge.FindStringSubmatch(c.subject)
		if found == nil {
			log.Fatal("not a pull request: ", c.subject)
		}
		p := &pull{title: strings.Split(c.body, "\n")[0], merge: c, line: l}
		p.number, _ = strconv.Atoi(found[1])
		p.line.Key = found[1]
		pulls, lines = append(pulls, p), append(lines, p.line)
	}
	var b strings.Builder
	b.WriteString("{{/* Made by internal/web/drawing. Don't edit it. */ -}}\n{{define \"tracks\"}}\n")
	draw(&b, "wide", tracks.Draw(head, dots, lines, tracks.Size{Width: 1300, Height: 420, Scale: 1}))
	draw(&b, "narrow", tracks.Draw(head, dots, lines, tracks.Size{Width: 350, Height: 300, Scale: .62}))
	b.WriteString("{{end}}\n{{define \"pulls\"}}\n")
	list(&b, commits, pulls)
	b.WriteString("{{end}}\n")
	if err := os.WriteFile("templates/history.html", []byte(b.String()), 0o644); err != nil {
		log.Fatal(err)
	}
}

func git(args ...string) string {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		log.Fatal("git ", args, ": ", err)
	}
	return string(out)
}

// read returns every commit of main, parents before their children.
func read() (all []*commit) {
	for _, one := range strings.Split(git("log", "--topo-order", "--reverse", "--numstat", "--format=%x1e%H%x1f%P%x1f%ct%x1f%s%x1f%b%x1f", "main"), "\x1e")[1:] {
		part := strings.Split(one, "\x1f")
		seconds, _ := strconv.ParseInt(part[2], 10, 64)
		c := &commit{Commit: tracks.Commit{ID: part[0], Parents: strings.Fields(part[1]), At: time.Unix(seconds, 0).UTC()}, subject: part[3], body: strings.TrimSpace(part[4])}
		for line := range strings.Lines(part[5]) {
			for _, n := range strings.Fields(line)[:min(2, len(strings.Fields(line)))] {
				count, _ := strconv.Atoi(n)
				c.Lines += count
			}
		}
		all = append(all, c)
	}
	return all
}

func draw(b *strings.Builder, name string, p tracks.Picture) {
	fmt.Fprintf(b, "<svg class=\"tracks %s\" viewBox=\"0 0 %g %g\" aria-hidden=\"true\">\n<path class=\"main\" d=\"%s\"/>\n", name, p.Width, p.Height, p.Main)
	each := func(list []tracks.Dot) {
		for _, d := range list {
			fmt.Fprintf(b, "<circle cx=\"%s\" cy=\"%s\" r=\"%s\"/>", d.X, d.Y, d.R)
		}
	}
	for i, t := range p.Tracks {
		class := ""
		if i == len(p.Tracks)-1 {
			class = " class=\"on\""
		}
		fmt.Fprintf(b, "<g data-pull=\"%s\"%s><path class=\"hit\" d=\"%[3]s\"/><path d=\"%[3]s\"/>", t.Key, class, t.Path)
		each(t.Dots)
		if name == "wide" {
			fmt.Fprintf(b, "<text x=\"%s\" y=\"%s\">#%s</text>", t.Top.X, t.Top.Y, t.Key)
		}
		b.WriteString("</g>\n")
	}
	b.WriteString("<g class=\"main\">")
	each(p.Dots)
	b.WriteString("</g>\n</svg>\n")
}

var number = regexp.MustCompile(` \(GIT-\d+(, GIT-\d+)*\)$`)

func list(b *strings.Builder, commits []*commit, pulls []*pull) {
	b.WriteString("<ol class=\"pulls\" aria-live=\"polite\">\n")
	for _, p := range slices.Backward(pulls) {
		class := ""
		if p == pulls[len(pulls)-1] { // without a script, only the last one shows
			class = " class=\"on\""
		}
		fmt.Fprintf(b, "<li data-pull=\"%d\"%s>\n<div><h3><a href=\"https://github.com/amiriteorg/giteon/pull/%[1]d\">%[3]s</a></h3>\n", p.number, class, html.EscapeString(plain(p.title)))
		plural := "s"
		if len(p.line.Commits) == 1 {
			plural = ""
		}
		fmt.Fprintf(b, "<p>Pull request %d, %d commit%s, merged on %s</p>\n"+steps+"</div>\n<ul>\n", p.number, len(p.line.Commits), plural, p.merge.At.Format("2 January 2006"))
		for _, id := range p.line.Commits {
			c := commits[slices.IndexFunc(commits, func(c *commit) bool { return c.ID == id })]
			fmt.Fprintf(b, "<li><code>%s</code> %s</li>\n", id[:7], html.EscapeString(number.ReplaceAllString(c.subject, "")))
		}
		b.WriteString("</ul></li>\n")
	}
	b.WriteString("</ol>\n")
}

const steps = `<div class="step" hidden>` +
	`<button class="plain" type="button" data-step="1" aria-label="The pull request before"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="M10 3 5 8l5 5"/></svg></button>` +
	`<button class="plain" type="button" data-step="-1" aria-label="The pull request after"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="m6 3 5 5-5 5"/></svg></button></div>`

// plain leaves out the package's number and the kind of change.
func plain(title string) string {
	title = strings.TrimPrefix(number.ReplaceAllString(title, ""), "feat: ")
	return strings.ToUpper(title[:1]) + title[1:]
}
