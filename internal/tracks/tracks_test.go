package tracks

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// commits makes a history, one commit a minute. Each is "id parent parent".
func commits(list ...string) (made []Commit) {
	for i, one := range list {
		words := strings.Fields(one)
		made = append(made, Commit{ID: words[0], Parents: words[1:], At: time.Unix(int64(60*i), 0), Lines: 40 * i})
	}
	return made
}

func number(t *testing.T, s string) float64 {
	t.Helper()
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		t.Fatalf("%q is no number", s)
	}
	return n
}

// height returns where a path is at x. It knows what Draw uses: M and L.
func height(t *testing.T, path string, x float64) float64 {
	t.Helper()
	var fromX, fromY float64
	for _, part := range regexp.MustCompile(`([ML])([^ML]*)`).FindAllStringSubmatch(path, -1) {
		var n []float64
		for _, s := range strings.Fields(part[2]) {
			n = append(n, number(t, s))
		}
		toX, toY := n[0], n[1]
		if part[1] != "M" && fromX <= x && x <= toX && toX > fromX {
			return fromY + (toY-fromY)*(x-fromX)/(toX-fromX)
		}
		fromX, fromY = toX, toY
	}
	t.Fatalf("%s doesn't reach %v", path, x)
	return 0
}

func TestMerged(t *testing.T) {
	history := commits("old", "a old", "b1 a", "b2 b1", "m1 a b2", "c1 b1", "c m1", "m2 c c1", "d1 before", "m3 m2 d1", "same m3 m3", "open m3")
	got := Merged("same", history)
	want := []Line{
		{Key: "m1", To: "m1", From: "a", Commits: []string{"b1", "b2"}},
		{Key: "m2", To: "m2", From: "b1", Commits: []string{"c1"}}, // it left work that wasn't merged yet
		{Key: "m3", To: "m3", From: "before", Commits: []string{"d1"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("merged work:\n%+v\nwant:\n%+v", got, want)
	}
	// A commit can merge several lines at once.
	several := commits("a", "b a", "c a", "d a", "m a b c d")
	want = []Line{{Key: "m", To: "m", From: "a", Commits: []string{"b"}}, {Key: "m", To: "m", From: "a", Commits: []string{"c"}}, {Key: "m", To: "m", From: "a", Commits: []string{"d"}}}
	if got := Merged("m", several); !reflect.DeepEqual(got, want) {
		t.Errorf("several lines merged at once:\n%+v\nwant:\n%+v", got, want)
	}
	if got := Merged("nowhere", history); got != nil {
		t.Errorf("without the head: %+v", got)
	}
}

func TestDraw(t *testing.T) {
	size := Size{Width: 1000, Height: 300, Scale: 1}
	history := commits("a", "b1 a", "b2 b1", "m1 a b2", "x1 a", "x2 x1", "y1 m1", "z1 x2", "c m1", "lost elsewhere")
	open := []Line{{Key: "z", From: "x2", Commits: []string{"z1"}}, {Key: "x", From: "a", Commits: []string{"x1", "x2"}, Active: true},
		{Key: "y", From: "m1", Commits: []string{"y1"}}, {Key: "lost", From: "elsewhere", Commits: []string{"lost"}}, {Key: "far", Commits: []string{"unknown"}}}
	p := Draw("c", history, append(Merged("c", history), open...), size)

	tracks := map[string]Track{}
	for _, track := range p.Tracks {
		tracks[track.Key] = track
		for _, dot := range track.Dots {
			if y := height(t, track.Path, number(t, dot.X)); math.Abs(y-number(t, dot.Y)) > 1.5 {
				t.Errorf("a commit of %s is at %s, %s, and its line at %v", track.Key, dot.X, dot.Y, y)
			}
		}
	}
	if len(tracks) != 6 || len(p.Dots) != 3 {
		t.Fatalf("%d tracks, and %d commits on the main line", len(tracks), len(p.Dots))
	}
	middle := p.Dots[0].Y
	if first, last := p.Dots[0], p.Dots[2]; number(t, first.X) >= number(t, last.X) || last.Y != middle {
		t.Errorf("the main line: %+v", p.Dots)
	}
	if number(t, p.Dots[2].R) <= number(t, p.Dots[0].R) {
		t.Error("more lines don't make a larger dot")
	}
	if merged := tracks["m1"]; !strings.HasSuffix(merged.Path, "L"+p.Dots[1].X+" "+middle) || len(merged.Dots) != 2 {
		t.Errorf("merged work doesn't come back at its merge: %+v", merged)
	}
	// What is open leaves the main line, or other work, at the commit where it begins, and ends at its last one.
	for key, from := range map[string]Dot{"x": p.Dots[0], "y": p.Dots[1], "z": tracks["x"].Dots[1]} {
		track := tracks[key]
		if start, _, _ := strings.Cut(strings.TrimPrefix(track.Path, "M"), "L"); start != from.X+" "+from.Y {
			t.Errorf("%s begins at %s, not at %s %s", key, start, from.X, from.Y)
		}
		if last := track.Dots[len(track.Dots)-1]; track.End.X != last.X || track.End.Y != last.Y || track.End.Y == middle {
			t.Errorf("%s ends at %+v, and its last commit is %+v", key, track.End, last)
		}
	}
	if start := number(t, strings.Fields(tracks["lost"].Path[1:])[0]); start >= 0 {
		t.Errorf("work from before the picture begins at %v", start)
	}
	if !tracks["x"].Active || tracks["y"].Active {
		t.Error("a track says something else about who is at it")
	}

	seen := map[string]bool{}
	for _, track := range tracks {
		for _, dot := range track.Dots {
			at := dot.X + " " + dot.Y
			if seen[at] {
				t.Errorf("two commits at %s", at)
			}
			seen[at] = true
		}
	}
}

// Everything has to fit in, whatever a repository looks like.
func TestDrawFitsIn(t *testing.T) {
	for _, size := range []Size{{1300, 300, 1}, {350, 240, .62}} {
		for _, n := range []int{1, 2, 7, 60} {
			for _, lines := range []int{0, 1, 2, 5, 10} {
				t.Run(fmt.Sprintf("%v with %d commits and %d lines", size.Width, n, lines), func(t *testing.T) {
					list := []string{"0"}
					for i := 1; i < n; i++ {
						list = append(list, fmt.Sprintf("%d %d", i, i-1))
					}
					var open []Line
					for i := range lines {
						list = append(list, fmt.Sprintf("open%d %d", i, i%n))
						open = append(open, Line{Key: strconv.Itoa(i), From: strconv.Itoa(i % n), Commits: []string{fmt.Sprintf("open%d", i)}})
					}
					p := Draw(strconv.Itoa(n-1), commits(list...), open, size)
					if p.Height <= 0 || p.Height > size.Height || p.Width != size.Width || len(p.Dots) != n {
						t.Errorf("%v high with %d commits", p.Height, len(p.Dots))
					}
					dots := p.Dots
					for _, track := range p.Tracks {
						dots = append(dots, track.End)
						if y := height(t, track.Path, number(t, track.End.X)); math.Abs(y-number(t, track.End.Y)) > .5 {
							t.Errorf("the end is at %+v, and the line at %v", track.End, y)
						}
					}
					for _, dot := range dots {
						if x, y, r := number(t, dot.X), number(t, dot.Y), number(t, dot.R); x < r || x > p.Width-r || y < r || y > p.Height-r {
							t.Errorf("a dot at %v, %v with %v doesn't fit into %v × %v", x, y, r, p.Width, p.Height)
						}
					}
				})
			}
		}
	}
}

// Work that began on other work leaves from there, which is already away from the middle.
func TestMergedWorkFitsIn(t *testing.T) {
	history := commits("m0", "b1 m0", "b2 b1", "b3 b2", "c1 b3", "c2 c1", "c3 c2", "c4 c3", "b4 b3", "b5 b4", "x m0", "m1 m0 b5", "m2 m1 x", "m3 m2 c4")
	for _, size := range []Size{{1300, 300, 1}, {350, 240, .62}} {
		p := Draw("m3", history, Merged("m3", history), size)
		if len(p.Tracks) != 3 {
			t.Fatalf("%d tracks", len(p.Tracks))
		}
		for _, track := range p.Tracks {
			for _, at := range regexp.MustCompile(`[ML][-0-9.]+ ([-0-9.]+)`).FindAllStringSubmatch(track.Path, -1) {
				if y := number(t, at[1]); y < 0 || y > p.Height {
					t.Errorf("the line of %s at %v in a picture %v high", track.Key, y, p.Height)
				}
			}
			for _, dot := range track.Dots {
				if y, r := number(t, dot.Y), number(t, dot.R); y < r || y > p.Height-r {
					t.Errorf("a commit at %v in a picture %v high", y, p.Height)
				}
			}
		}
	}
}

// Several agents work at the same time, and all make one or two commits. Their lines must not run on top of each other.
func TestLinesKeepApart(t *testing.T) {
	history := []string{"m0"}
	head := "m0"
	for round := range 5 {
		for i := range 6 { // all of them begin at the same commit
			history = append(history, fmt.Sprintf("w%d-%d %s", round, i, head))
		}
		for i := range 6 {
			merge := fmt.Sprintf("m%d-%d", round, i)
			history = append(history, fmt.Sprintf("%s %s w%d-%d", merge, head, round, i))
			head = merge
		}
	}
	var open []Line
	for i := range 4 {
		history = append(history, fmt.Sprintf("o%d m0", i))
		open = append(open, Line{Key: fmt.Sprint("o", i), From: "m0", Commits: []string{fmt.Sprint("o", i)}})
	}
	p := Draw(head, commits(history...), append(Merged(head, commits(history...)), open...), Size{1300, 420, 1})
	type level struct{ from, to, y float64 }
	var levels []level
	for _, track := range p.Tracks {
		var before []float64
		for _, at := range regexp.MustCompile(`[ML]([-0-9.]+) ([-0-9.]+)`).FindAllStringSubmatch(track.Path, -1) {
			x, y := number(t, at[1]), number(t, at[2])
			if before != nil && before[1] == y {
				levels = append(levels, level{before[0], x, y})
			}
			before = []float64{x, y}
		}
	}
	if len(levels) < 10 {
		t.Fatalf("control: only %d lines run beside the main one", len(levels))
	}
	for i, a := range levels {
		for _, b := range levels[:i] {
			if a.from < b.to && b.from < a.to && math.Abs(a.y-b.y) < 8 {
				t.Errorf("two lines run at %v and %v from %v to %v", a.y, b.y, max(a.from, b.from), min(a.to, b.to))
			}
		}
	}
}
