// Package tracks draws the history of a repository like Giteon's mark: the main line runs through the middle, and branches
// leave it at 120 degrees. Work that was merged comes back, and work that is still open ends in the open.
package tracks

import (
	"cmp"
	"math"
	"slices"
	"strconv"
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

// Draw places the commits by time, one after the other. The oldest have to come first among those of the same second. The
// picture is as high as its lines need, and at most as high as size.
func Draw(head string, commits []Commit, lines []Line, size Size) Picture {
	const room = 27 // for a number, which has the same size in every picture
	_, above, below := draw(head, commits, lines, size, 0)
	height := min(size.Height, above+below+2*room)
	p, _, _ := draw(head, commits, lines, size, above+(height-above-below)/2)
	p.Height = math.Ceil(height)
	return p
}

// draw also says how far the lines go from the middle.
func draw(head string, commits []Commit, lines []Line, size Size, middle float64) (p Picture, above, below float64) {
	most, open := 1, 0
	for _, l := range lines {
		if most = max(most, len(l.Commits)); l.To == "" {
			open++
		}
	}
	lanes := float64((open + 1) / 2) // on each side
	size.Height *= min(1, .2+.2*lanes+.08*float64(most))

	p = Picture{Size: size}
	all := index(commits)
	left, right := 14*size.Scale, size.Width-14*size.Scale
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

	// What is open has its lanes from the beginning, so merged work goes around them.
	var taken []lane
	nth, side := 0, -1.0
	inTurn := slices.SortedStableFunc(slices.Values(lines), func(a, b Line) int { return cmp.Compare(begins(all, a), begins(all, b)) })
	heights := map[int]float64{}
	for i, l := range inTurn {
		if l.To != "" {
			continue
		}
		height := size.Height * .43 * (1 - float64(nth/2)/lanes)
		if nth%2 == 0 {
			height = -height
		}
		start := left - 30*size.Scale
		if from := all[l.From]; from != nil {
			start = from.x
		}
		heights[i], taken = height, append(taken, lane{start, max(start, ends(all, l, left)), height})
		above, below = max(above, -height), max(below, height)
		nth++
	}
	for i, l := range inTurn {
		from, to := all[l.From], all[l.To]
		if from != nil && !from.used { // it isn't in the picture yet
			from = nil
		}
		if l.To != "" && to != nil {
			height := size.Height * .43 * math.Pow(float64(len(l.Commits))/float64(most), .55)
			start, arms := left-30*size.Scale, 1.0
			if from != nil {
				start, arms = from.x, 2
			}
			// At least a third of the way is beside the main line, so short work stays close to it.
			height = side * min(height, (to.x-start)*slope*2/3/arms)
			own := free(taken, lane{start, to.x, height}, size.Height*.46, 13*size.Scale)
			taken = append(taken, own)
			p.Tracks = append(p.Tracks, returns(all, l, from, to.x, left, middle, own.height, size.Scale))
			above, below = max(above, -own.height), max(below, own.height)
			side = -side
		} else if l.To == "" {
			p.Tracks = append(p.Tracks, stays(all, l, from, left, middle, heights[i], size.Scale))
		}
	}
	return p, above, below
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

// lane is where a branch runs beside the main line.
type lane struct{ from, to, height float64 }

// free finds a height near the one that a branch should have, where nothing else runs at the same time. If there is none
// up to most, it keeps its own.
func free(taken []lane, want lane, most, apart float64) lane {
	for n := range 40 {
		away := apart * float64((n+1)/2) // further out and further in, in turns
		if n%2 == 0 {
			away = -away
		}
		try := math.Copysign(math.Abs(want.height)+away, want.height)
		if math.Abs(want.height)+away < apart || math.Abs(try) > most {
			continue
		}
		if !slices.ContainsFunc(taken, func(l lane) bool {
			return l.from < want.to && want.from < l.to && math.Abs(l.height-try) < apart*.95
		}) {
			want.height = try
			return want
		}
	}
	return want
}

// slope is that of a branch, 30 degrees up or down, so that it leaves the main line at 120 degrees.
const slope = 0.5774

type corner struct{ x, y float64 }

// through returns a path and its height at any x.
func through(corners []corner) (path string, at func(x float64) float64) {
	path = "M" + f(corners[0].x) + " " + f(corners[0].y)
	for _, c := range corners[1:] {
		path += "L" + f(c.x) + " " + f(c.y)
	}
	return path, func(x float64) float64 {
		for i, c := range corners[1:] {
			if before := corners[i]; x <= c.x && c.x > before.x {
				return before.y + (c.y-before.y)*max(0, x-before.x)/(c.x-before.x)
			}
		}
		return corners[len(corners)-1].y
	}
}

// returns leaves its base, runs beside the main line and comes back to it. Below the main line, height is positive, as in
// SVG. If there isn't enough room for all of that, it turns back before it is as far away.
func returns(all map[string]*point, l Line, from *point, to, left, middle, height, scale float64) Track {
	start, base := left-30*scale, middle+height // from before the picture
	if from != nil {
		start, base = from.x, from.y
	}
	own := middle + height
	corners := []corner{{start, base}}
	leaves, back := start+math.Abs(own-base)/slope, to-math.Abs(height)/slope
	top := (leaves + back) / 2
	if leaves <= back {
		corners = append(corners, corner{leaves, own}, corner{back, own})
	} else {
		up := math.Copysign(slope, height)
		top = (start + to + (middle-base)/up) / 2 // where both ways meet
		if (own-base)*height > 0 && top > start && top < to {
			corners = append(corners, corner{top, base + up*(top-start)})
		} else {
			top = start
		}
	}
	path, at := through(append(corners, corner{to, middle}))
	return track(all, l, path, at, top, height, scale)
}

// ends returns where the last commit of a branch is.
func ends(all map[string]*point, l Line, left float64) float64 {
	end := left
	for _, id := range l.Commits {
		if c := all[id]; c != nil {
			end = max(end, c.x)
		}
	}
	return end
}

// stays leaves its base and goes on beside the main line, up to its last commit. It is always in its own lane by then,
// even if it has to be steeper for that.
func stays(all map[string]*point, l Line, from *point, left, middle, height, scale float64) Track {
	start, base, own := left-30*scale, middle+height, middle+height
	if from != nil {
		start, base = from.x, from.y
	}
	end := max(start, ends(all, l, left))
	corners := []corner{{start, base}}
	if leaves := start + math.Abs(own-base)/slope; leaves < end {
		corners = append(corners, corner{leaves, own})
	}
	path, at := through(append(corners, corner{end, own}))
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
