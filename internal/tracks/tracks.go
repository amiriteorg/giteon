// Package tracks draws the history of a repository as a particle detector would show it: the main line runs through the
// middle, work that was merged leaves it and comes back, and work that is still open ends in the open.
package tracks

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Commit is a dot.
type Commit struct {
	ID      string
	Parents []string
	At      time.Time
	Lines   int // changed; more of them make a larger dot
}

// Line is work beside the main line.
type Line struct {
	Key     string
	Commits []string // the oldest first
	From    string   // the commit that it leaves
	To      string   // its merge, or empty while it is open
	Active  bool     // somebody is at it
}

// Size is that of the picture. A history with little in it gets a lower one. Scale makes dots smaller, for a small
// picture.
type Size struct{ Width, Height, Scale float64 }

// Dot is a commit in the picture.
type Dot struct{ X, Y, R string }

// Track is a line in the picture.
type Track struct {
	Line
	Path string
	Dots []Dot
	Top  Dot // where a label goes, a bit away from the track
	End  Dot // of work that is open: a ring
}

// Picture is what a template needs for the drawing.
type Picture struct {
	Size
	Main   string
	Dots   []Dot // of the main line
	Tracks []Track
}

type point struct {
	Commit
	x, y float64
	used bool // by the main line, or by a track
}

// Merged finds the work that was merged into the main line, by its merge commits, the oldest first. The picture begins
// somewhere in the history, so a line can begin before it.
func Merged(head string, commits []Commit) []Line {
	all, line := index(commits), map[string]bool{}
	for c := all[head]; c != nil; c = first(all, c) {
		line[c.ID] = true
	}
	var merged []Line
	for _, c := range inOrder(commits) {
		if len(c.Parents) < 2 || !line[c.ID] {
			continue
		}
		for _, parent := range c.Parents[1:] {
			l := Line{Key: c.ID, To: c.ID, From: parent}
			for x := all[parent]; x != nil && !line[x.ID]; x = first(all, x) {
				line[x.ID] = true
				l.Commits, l.From = append(l.Commits, x.ID), ""
				if len(x.Parents) > 0 {
					l.From = x.Parents[0]
				}
			}
			slices.Reverse(l.Commits)
			if len(l.Commits) > 0 {
				merged = append(merged, l)
			}
		}
	}
	return merged
}

func index(commits []Commit) map[string]*point {
	all := map[string]*point{}
	for _, c := range commits {
		all[c.ID] = &point{Commit: c}
	}
	return all
}

func inOrder(commits []Commit) []Commit {
	return slices.SortedStableFunc(slices.Values(commits), func(a, b Commit) int { return cmp.Compare(a.At.Unix(), b.At.Unix()) })
}

func first(all map[string]*point, c *point) *point {
	if len(c.Parents) == 0 {
		return nil
	}
	return all[c.Parents[0]]
}

// Draw places the commits by time, one after the other. The oldest have to come first among those of the same second.
func Draw(head string, commits []Commit, lines []Line, size Size) Picture {
	most, open := 1, 0
	for _, l := range lines {
		if most = max(most, len(l.Commits)); l.To == "" {
			open++
		}
	}
	lanes := float64((open + 1) / 2) // on each side
	size.Height *= min(1, .2+.2*lanes+.08*float64(most))

	p := Picture{Size: size}
	all := index(commits)
	left, right, middle := 14*size.Scale, size.Width-14*size.Scale, size.Height/2
	step := min((right-left)/math.Max(1, float64(len(all)-1)), 110*size.Scale)
	for i, c := range inOrder(commits) {
		all[c.ID].x, all[c.ID].y = left+step*float64(i), middle
	}
	for c := all[head]; c != nil; c = first(all, c) {
		c.used = true
		p.Dots = append(p.Dots, c.dot(size.Scale))
	}
	slices.Reverse(p.Dots)
	p.Main = "M" + f(left) + " " + f(middle) + "H" + f(right)

	nth, side := 0, -1.0
	for _, l := range slices.SortedStableFunc(slices.Values(lines), func(a, b Line) int { return cmp.Compare(begins(all, a), begins(all, b)) }) {
		from, to := all[l.From], all[l.To]
		if from != nil && !from.used { // it isn't in the picture yet
			from = nil
		}
		if l.To != "" && to != nil {
			height := size.Height * .43 * math.Pow(float64(len(l.Commits))/float64(most), .55)
			p.Tracks = append(p.Tracks, arc(all, l, from, to.x, left, middle, side*height, size.Scale))
			side = -side
		} else if l.To == "" {
			height := size.Height * .43 * (1 - float64(nth/2)/lanes)
			if nth%2 == 0 {
				height = -height
			}
			p.Tracks = append(p.Tracks, stays(all, l, from, left, middle, height, size.Scale))
			nth++
		}
	}
	return p
}

// begins puts merged work first, as others can begin on it. Then what is open and begins first gets the outer place, so
// that fewer lines cross.
func begins(all map[string]*point, l Line) float64 {
	from := all[l.From]
	if l.To != "" || from == nil {
		return -1
	}
	return from.x
}

// arc leaves its base and comes back to the main line, like the track of a particle in a magnetic field. Below the main
// line, height is positive, as in SVG.
func arc(all map[string]*point, l Line, from *point, to, left, middle, height, scale float64) Track {
	const points = 48
	start, base := left-30*scale, middle+height/2 // from before the picture
	if from != nil {
		start, base = from.x, from.y
	}
	room := middle * .93 // work that began on other work can be further away from the middle than its own height
	at := func(x float64) float64 {
		u := min(1, max(0, (x-start)/(to-start)))
		y := base + (middle-base)*u*u*(3-2*u) + height*math.Pow(math.Sin(math.Pi*math.Pow(u, .85)), .8)
		return min(middle+room, max(middle-room, y))
	}
	var path strings.Builder
	path.WriteString("M" + f(start) + " " + f(base))
	top := start
	for i := 1; i <= points; i++ {
		// Close together at both ends, where the arc is steep.
		x := start + (to-start)*(1-math.Cos(math.Pi*float64(i)/points))/2
		y := at(x)
		if i == points {
			y = middle
		}
		if (y-at(top))*height > 0 {
			top = x
		}
		path.WriteString("L" + f(x) + " " + f(y))
	}
	return track(all, l, path.String(), at, top, height, scale)
}

// stays leaves its base and goes on beside the main line, up to its last commit.
func stays(all map[string]*point, l Line, from *point, left, middle, height, scale float64) Track {
	start, base, end := left-30*scale, middle+height, left
	if from != nil {
		start, base = from.x, from.y
	}
	for _, id := range l.Commits {
		if c := all[id]; c != nil {
			end = max(end, c.x)
		}
	}
	turn := min(end-start, 90*scale) // the way from the main line to its own
	at := func(x float64) float64 {
		u := 1.0
		if turn > 0 {
			u = min(1, max(0, (x-start)/turn))
		}
		return base + (middle+height-base)*u*u*(3-2*u)
	}
	// With its handles at a third and two thirds, this curve is what at computes.
	path := "M" + f(start) + " " + f(base) + "C" + f(start+turn/3) + " " + f(base) + " " + f(start+turn*2/3) + " " + f(middle+height) + " " + f(start+turn) + " " + f(middle+height)
	if end > start+turn {
		path += "H" + f(end)
	}
	t := track(all, l, path, at, end, height, scale)
	t.End = Dot{f(end), f(at(end)), "8"} // in every size, as it has a letter in it
	return t
}

func track(all map[string]*point, l Line, path string, at func(float64) float64, top, height, scale float64) Track {
	t := Track{Line: l, Path: path}
	for _, id := range l.Commits {
		if c := all[id]; c != nil && !c.used {
			c.used, c.y = true, at(c.x)
			t.Dots = append(t.Dots, c.dot(scale))
		}
	}
	offset := -9.0
	if height > 0 {
		offset = 20
	}
	t.Top = Dot{X: f(top), Y: f(at(top) + offset)}
	return t
}

func (c *point) dot(scale float64) Dot {
	return Dot{f(c.x), f(c.y), f(scale * (2.4 + .62*math.Log2(1+float64(c.Lines)/40)))}
}

func f(x float64) string { return strconv.FormatFloat(math.Round(x*10)/10, 'f', -1, 64) }
