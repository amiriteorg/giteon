// Command drawing makes the picture on the front page from Giteon's own history: a dot for each commit, an arc for each
// pull request. Run it with "go generate ./internal/web" on main, then look at the page.
package main

import (
	"cmp"
	"fmt"
	"html"
	"log"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type commit struct {
	hash, subject string
	parents       []string
	at            time.Time
	lines         int // changed
	pull          int // 0 on the main line
	x, y          float64
}

type pull struct {
	number     int
	title      string
	base, last *commit // where it leaves another line, and its merge
	commits    []*commit
	side       float64
}

var merge = regexp.MustCompile(`^Merge pull request #(\d+) `)

func main() {
	commits, order := read()
	pulls := assign(commits, order)
	var b strings.Builder
	b.WriteString("{{/* Made by internal/web/drawing. Don't edit it. */ -}}\n{{define \"tracks\"}}\n")
	draw(&b, "wide", order, pulls, 1300, 420, 1)
	draw(&b, "narrow", order, pulls, 350, 300, .62)
	b.WriteString("{{end}}\n{{define \"pulls\"}}\n")
	list(&b, pulls)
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

// read returns every commit of main, the oldest first.
func read() (map[string]*commit, []*commit) {
	all := map[string]*commit{}
	var order []*commit
	for _, one := range strings.Split(git("log", "--topo-order", "--reverse", "--numstat", "--format=%x1e%H%x1f%P%x1f%ct%x1f%s%x1f%b%x1f", "main"), "\x1e")[1:] {
		part := strings.Split(one, "\x1f")
		seconds, _ := strconv.ParseInt(part[2], 10, 64)
		c := &commit{hash: part[0], parents: strings.Fields(part[1]), at: time.Unix(seconds, 0).UTC(), subject: part[3]}
		for line := range strings.Lines(part[5]) {
			for _, n := range strings.Fields(line)[:min(2, len(strings.Fields(line)))] {
				count, _ := strconv.Atoi(n)
				c.lines += count
			}
		}
		if merge.MatchString(c.subject) { // the title of the pull request is in the body
			c.subject += "\n" + strings.TrimSpace(part[4])
		}
		all[c.hash] = c
		order = append(order, c)
	}
	slices.SortStableFunc(order, func(a, b *commit) int { return cmp.Compare(a.at.Unix(), b.at.Unix()) })
	return all, order
}

func assign(all map[string]*commit, order []*commit) []*pull {
	seen := map[*commit]bool{}
	for c := all[strings.TrimSpace(git("rev-parse", "main"))]; c != nil; c = first(all, c) {
		seen[c] = true // the main line
	}
	var pulls []*pull
	for _, c := range order {
		found := merge.FindStringSubmatch(c.subject)
		if found == nil {
			continue
		}
		p := &pull{last: c, title: strings.Split(c.subject, "\n")[1], side: 1}
		p.number, _ = strconv.Atoi(found[1])
		if len(pulls)%2 == 0 {
			p.side = -1
		}
		for x := all[c.parents[1]]; x != nil && !seen[x]; x = first(all, x) {
			seen[x], x.pull = true, p.number
			p.commits = append([]*commit{x}, p.commits...)
			p.base = first(all, x)
		}
		pulls = append(pulls, p)
	}
	return pulls
}

func first(all map[string]*commit, c *commit) *commit {
	if len(c.parents) == 0 {
		return nil
	}
	return all[c.parents[0]]
}

func draw(b *strings.Builder, name string, order []*commit, pulls []*pull, width, height, scale float64) {
	const points = 48
	left, right := 14*scale, width-14*scale
	middle := height * .5
	for i, c := range order {
		c.x, c.y = left+(right-left)*float64(i)/float64(len(order)-1), middle
	}
	most := 0
	for _, p := range pulls {
		most = max(most, len(p.commits))
	}
	fmt.Fprintf(b, "<svg class=\"tracks %s\" viewBox=\"0 0 %g %g\" aria-hidden=\"true\">\n", name, width, height)
	fmt.Fprintf(b, "<path class=\"main\" d=\"M%s %sH%s\"/>\n", f(order[0].x), f(middle), f(order[len(order)-1].x))
	for _, p := range pulls {
		from, to := p.base, p.last
		tall := height * .43 * math.Pow(float64(len(p.commits))/float64(most), .55)
		// The arc leaves its base and comes back to the main line, like the track of a particle in a magnetic field.
		at := func(x float64) float64 {
			u := (x - from.x) / (to.x - from.x)
			return from.y + (middle-from.y)*u*u*(3-2*u) + p.side*tall*math.Pow(math.Sin(math.Pi*math.Pow(u, .85)), .8)
		}
		class := ""
		if p == pulls[len(pulls)-1] {
			class = " class=\"on\""
		}
		var track strings.Builder
		fmt.Fprintf(&track, "M%s %s", f(from.x), f(from.y))
		top := from.x
		for i := 1; i <= points; i++ {
			// Close together at both ends, where the arc is steep.
			x := from.x + (to.x-from.x)*(1-math.Cos(math.Pi*float64(i)/points))/2
			y := at(x)
			if i == points {
				y = middle
			}
			if (y-at(top))*p.side > 0 {
				top = x
			}
			fmt.Fprintf(&track, "L%s %s", f(x), f(y))
		}
		fmt.Fprintf(b, "<g data-pull=\"%d\"%s><path class=\"hit\" d=\"%[3]s\"/><path d=\"%[3]s\"/>", p.number, class, track.String())
		for _, c := range p.commits {
			c.y = at(c.x)
			dot(b, c, scale)
		}
		offset := -9.0
		if p.side > 0 {
			offset = 20
		}
		if name == "wide" {
			fmt.Fprintf(b, "<text x=\"%s\" y=\"%s\">#%d</text>", f(top), f(at(top)+offset), p.number)
		}
		b.WriteString("</g>\n")
	}
	b.WriteString("<g class=\"main\">")
	for _, c := range order {
		if c.pull == 0 {
			dot(b, c, scale)
		}
	}
	b.WriteString("</g>\n</svg>\n")
}

func dot(b *strings.Builder, c *commit, scale float64) {
	fmt.Fprintf(b, "<circle cx=\"%s\" cy=\"%s\" r=\"%s\"/>", f(c.x), f(c.y), f(scale*(2.4+.62*math.Log2(1+float64(c.lines)/40))))
}

var number = regexp.MustCompile(` \(GIT-\d+(, GIT-\d+)*\)$`)

func list(b *strings.Builder, pulls []*pull) {
	b.WriteString("<ol class=\"pulls\" aria-live=\"polite\">\n")
	for _, p := range slices.Backward(pulls) {
		class := ""
		if p == pulls[len(pulls)-1] { // without a script, only the last one shows
			class = " class=\"on\""
		}
		fmt.Fprintf(b, "<li data-pull=\"%d\"%s>\n<div><h3><a href=\"https://github.com/amiriteorg/giteon/pull/%[1]d\">%[3]s</a></h3>\n", p.number, class, html.EscapeString(plain(p.title)))
		plural := "s"
		if len(p.commits) == 1 {
			plural = ""
		}
		fmt.Fprintf(b, "<p>Pull request %d, %d commit%s, merged on %s</p>\n"+steps+"</div>\n<ul>\n", p.number, len(p.commits), plural, p.last.at.Format("2 January 2006"))
		for _, c := range p.commits {
			fmt.Fprintf(b, "<li><code>%s</code> %s</li>\n", c.hash[:7], html.EscapeString(number.ReplaceAllString(c.subject, "")))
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

func f(x float64) string { return strconv.FormatFloat(math.Round(x*10)/10, 'f', -1, 64) }
