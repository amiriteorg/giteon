package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
)

// The input ends together with the access. A part that already had all it needed must say so too, or the next part finds
// an input that has ended, and blames the forge.
func TestEndBetweenTwoParts(t *testing.T) {
	g := &gateway{limits: Limits{Idle: time.Minute, Again: time.Minute}, log: slog.New(slog.DiscardHandler)}
	for name, tc := range map[string]struct {
		left time.Duration
		want error
	}{"control": {time.Hour, nil}, "the lease runs out": {20 * time.Millisecond, agents.ErrToken}} {
		t.Run(name, func(t *testing.T) {
			l := agents.Lease{Until: time.Now().Add(tc.left)}
			in := g.input(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), l, 1)
			err := g.watched(t.Context(), l, in, func(context.Context) error {
				for start := time.Now(); !in.ended.Load() && time.Since(start) < time.Second; time.Sleep(time.Millisecond) {
				}
				return nil // everything had come in time
			})
			if !errors.Is(err, tc.want) || in.ended.Load() != (tc.want != nil) {
				t.Errorf("= %v, and the input has ended: %v", err, in.ended.Load())
			}
		})
	}
}
