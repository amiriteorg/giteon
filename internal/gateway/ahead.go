package gateway

import (
	"bytes"
	"context"
	"io"
	"sync"
)

// ahead reads the forge's answer to a push as soon as it comes, and keeps what the client hasn't taken yet. The forge closes the connection
// after its answer if the client sends more than a push. Then whatever nobody has read is lost, and a client could take its time until that.
type ahead struct {
	ctx     context.Context
	mu      sync.Mutex
	changed *sync.Cond
	kept    bytes.Buffer
	err     error // after everything that is kept
	over    error // why nothing is kept any more
}

// readAhead reads until from ends, and that has to end with ctx. Whoever reads from the result has to go on until an error. Then all is done.
func readAhead(ctx context.Context, from io.Reader) *ahead {
	a := &ahead{ctx: ctx}
	a.changed = sync.NewCond(&a.mu)
	go func() {
		buffer := make([]byte, 32<<10)
		for {
			n, err := from.Read(buffer)
			a.mu.Lock()
			if a.over == nil {
				a.kept.Write(buffer[:n])
			}
			a.err = err
			a.changed.Broadcast()
			for err == nil && a.kept.Len() > mostAnswer { // nobody looks for a report in so long an answer
				a.changed.Wait()
			}
			a.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return a
}

func (a *ahead) Read(b []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.kept.Len() > 0 && a.ctx.Err() != nil { // a client that reads slowly can't go on with it
		a.over = context.Cause(a.ctx)
		a.kept.Reset()
		a.changed.Broadcast()
	}
	for a.kept.Len() == 0 && a.err == nil {
		a.changed.Wait()
	}
	if a.over != nil {
		return 0, a.over
	} else if a.kept.Len() == 0 {
		return 0, a.err
	}
	n, err := a.kept.Read(b)
	a.changed.Broadcast()
	return n, err
}
