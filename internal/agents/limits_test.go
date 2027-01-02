package agents

import (
	"errors"
	"testing"
	"time"
)

func TestAgain(t *testing.T) {
	now := time.Now()
	day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day()+1, 0, 0, 0, 0, time.UTC)
	if got := Midnight(); !got.Equal(day) && time.Now().Before(day) {
		t.Errorf("the next day begins at %v, want %v", got, day)
	}
	for err, want := range map[error]time.Duration{ErrDay: day.Sub(now), ErrPace: now.Truncate(time.Minute).Add(time.Minute).Sub(now), ErrTooMany: 0, nil: 0} {
		got := time.Duration(Again(err)) * time.Second
		if late := got - want; (late < -time.Second || late > time.Second) && time.Now().Before(now.Truncate(time.Minute).Add(time.Minute)) {
			t.Errorf("after %v an agent can go on in %v, want %v", err, got, want)
		}
	}
}

func TestCallsCountByTheMinute(t *testing.T) {
	var c calls
	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	for n := range MostCalls + 1 {
		if err := c.count(1, at.Add(time.Duration(n)*time.Millisecond)); errors.Is(err, ErrPace) != (n == MostCalls) {
			t.Fatalf("call %d: %v", n+1, err)
		}
	}
	if err := c.count(2, at.Add(59*time.Second)); err != nil {
		t.Errorf("another agent: %v", err)
	}
	if err := c.count(1, at.Add(59*time.Second)); !errors.Is(err, ErrPace) {
		t.Errorf("in the last second: %v", err)
	}
	if err := c.count(1, at.Add(time.Minute)); err != nil {
		t.Errorf("in the next minute: %v", err)
	}
}
