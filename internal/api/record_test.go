package api

import "testing"

func TestCopies(t *testing.T) {
	var c copies
	for person := range int64(copiesOfAll / copiesOfOne) {
		for n := range copiesOfOne {
			if !c.begin(person) {
				t.Errorf("copy %d of person %d has to wait", n+1, person)
			}
		}
	}
	const another = 99
	if c.begin(another) {
		t.Error("one more than all may have")
	}
	c.end(0)
	if c.begin(1) {
		t.Error("one more than a person may have")
	}
	if !c.begin(another) {
		t.Error("there is room again")
	}
	c.end(another)
	for person := range int64(copiesOfAll / copiesOfOne) {
		for range copiesOfOne {
			if person > 0 || c.of[0] > 0 {
				c.end(person)
			}
		}
	}
	if c.all != 0 || len(c.of) != 0 {
		t.Errorf("something is left: %d, %v", c.all, c.of)
	}
}
