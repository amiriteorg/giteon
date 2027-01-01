package gateway

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
)

func TestAnswersAreReadAhead(t *testing.T) {
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		size, before int // so much is read before anybody asks for it
		end          error
	}{
		"nothing": {0, 0, io.EOF}, "a report": {100_000, 100_000, io.EOF}, "one that breaks off": {100_000, 100_000, broken},
		"much more": {5 << 20, mostAnswer + 32<<10, io.EOF}, // whatever a client doesn't take stays with the forge
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				want, came := strings.Repeat("0123456789abcdef", tc.size/16), 0
				a := readAhead(t.Context(), io.MultiReader(io.TeeReader(strings.NewReader(want), writerFunc(func(b []byte) { came += len(b) })), iotest.ErrReader(tc.end)))
				synctest.Wait()
				if came != tc.before {
					t.Errorf("%d bytes have come, want %d", came, tc.before)
				}
				var got strings.Builder
				if _, err := io.Copy(&got, a); err != nil && !errors.Is(err, tc.end) || got.String() != want {
					t.Errorf("%d of %d bytes, %v", got.Len(), len(want), err)
				}
				if _, err := a.Read(make([]byte, 1)); !errors.Is(err, tc.end) {
					t.Errorf("at the end: %v", err)
				}
			})
		})
	}
}

// Somebody who reads slowly can't go on with what is kept for them when the time is over.
func TestWhatIsKeptEnds(t *testing.T) {
	for name, size := range map[string]int{"while the forge goes on": 100_000, "while the forge waits": 5 << 20} {
		for _, complete := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					over := errors.New("over")
					ctx, end := context.WithCancelCause(t.Context())
					rest := io.Reader(readerFunc(func([]byte) (int, error) {
						<-ctx.Done()
						return 0, context.Cause(ctx)
					}))
					if complete {
						rest = strings.NewReader("")
					}
					a, b := readAhead(ctx, io.MultiReader(strings.NewReader(strings.Repeat("x", size)), rest)), make([]byte, 10)
					synctest.Wait()
					if n, err := a.Read(b); n != 10 || err != nil {
						t.Errorf("before: %d, %v", n, err)
					}
					end(over)
					for range 2 {
						if n, err := a.Read(b); n != 0 || !errors.Is(err, over) {
							t.Errorf("afterwards: %d, %v", n, err)
						}
					}
				}) // here, nobody may read from the forge any more
			})
		}
	}
}

type writerFunc func([]byte)

func (f writerFunc) Write(b []byte) (int, error) { f(b); return len(b), nil }
