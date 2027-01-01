package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/amiriteorg/giteon/internal/agents"
)

func (i *input) over() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.ended
}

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
				for start := time.Now(); !in.over() && time.Since(start) < time.Second; time.Sleep(time.Millisecond) {
				}
				return nil // everything had come in time
			})
			if !errors.Is(err, tc.want) || in.over() != (tc.want != nil) {
				t.Errorf("= %v, and the input has ended: %v", err, in.over())
			}
		})
	}
}

// patient counts how often somebody sets a deadline for reading.
type patient struct {
	*httptest.ResponseRecorder
	deadlines int
}

func (p *patient) SetReadDeadline(time.Time) error {
	p.deadlines++
	return nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// Once all has come, net/http waits for the next request on the connection. So a deadline that passes then is one for that too.
func TestTheConnectionIsForOthers(t *testing.T) {
	g := &gateway{limits: Limits{Idle: time.Minute, Again: time.Minute}, log: slog.New(slog.DiscardHandler)}
	var in *input
	for name, tc := range map[string]struct {
		body readerFunc
		want string
	}{
		"all has come before":            {func([]byte) (int, error) { return 0, io.EOF }, ""},
		"all comes in the same moment":   {func([]byte) (int, error) { in.end(); return 0, io.EOF }, "close"},
		"something could still be there": {func([]byte) (int, error) { return 0, nil }, "close"},
	} {
		w := httptest.NewRecorder()
		in = g.input(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("more")), agents.Lease{Until: time.Now().Add(20 * time.Millisecond)}, 1)
		in.body = tc.body
		_ = g.watched(t.Context(), agents.Lease{Until: in.until}, in, func(context.Context) error {
			_, err := in.Read(make([]byte, 1))
			for start := time.Now(); !in.over() && time.Since(start) < time.Second; time.Sleep(time.Millisecond) {
			}
			return err
		})
		if got := w.Header().Get("Connection"); got != tc.want {
			t.Errorf("%s: Connection is %q, want %q", name, got, tc.want)
		}
	}
	// Without any content, net/http waits for the next request from the beginning.
	w := &patient{ResponseRecorder: httptest.NewRecorder()}
	for _, content := range []string{"", "more"} {
		w.deadlines = 0
		in = g.input(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(content)), agents.Lease{Until: time.Now().Add(20 * time.Millisecond)}, 9)
		_ = g.watched(t.Context(), agents.Lease{Until: in.until}, in, func(ctx context.Context) error {
			_, _ = in.Read(make([]byte, 1))
			<-ctx.Done()
			return nil
		})
		if got := w.Header().Get("Connection"); (w.deadlines > 0 || got != "") != (content != "") {
			t.Errorf("with %q: %d deadlines, and Connection is %q", content, w.deadlines, got)
		}
	}
	// The request is over, and the forge's client still wants to read.
	in = g.input(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("more")), agents.Lease{Until: time.Now().Add(time.Hour)}, 9)
	if n, err := in.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Errorf("control: %d, %v", n, err)
	}
	in.done()
	if n, err := in.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("afterwards: %d, %v", n, err)
	}
}

// What is left is for the day on which a push began. After that, its bytes count for the next one.
func TestAPushOverMidnight(t *testing.T) {
	for name, tc := range map[string]struct {
		until time.Duration
		want  error
	}{"on the same day": {time.Hour, agents.ErrDay}, "after midnight": {-time.Second, nil}} {
		t.Run(name, func(t *testing.T) {
			in := &input{}
			body := &within{readerFunc(func(b []byte) (int, error) {
				in.came.Add(int64(len(b)))
				return len(b), nil
			}), in, 10, time.Now().Add(tc.until)}
			if n, err := body.Read(make([]byte, 10)); n != 10 || err != nil {
				t.Errorf("control: what is left = %d, %v", n, err)
			}
			n, err := body.Read(make([]byte, 1))
			if !errors.Is(err, tc.want) || (n == 1) != (tc.want == nil) || (in.failed.Load() != nil) != (tc.want != nil) {
				t.Errorf("a byte more = %d, %v", n, err)
			}
		})
	}
}
