package forge

import (
	"bytes"
	"encoding/json"
	"io"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

// busy makes sure that nobody has to ask again without a reason.
type busy struct {
	t *testing.T
	io.Reader
}

func (b *busy) Read(into []byte) (int, error) {
	n, err := b.Reader.Read(into)
	if n == 0 && err == nil {
		b.t.Fatal("neither data nor an error")
	}
	return n, err
}

// counted counts how often somebody reads.
type counted struct {
	io.Reader
	times int
}

func (c *counted) Read(into []byte) (int, error) {
	c.times++
	return c.Reader.Read(into)
}

// However little somebody asks for, a long text must not be read byte by byte.
func TestShortenedIsFast(t *testing.T) {
	from := &counted{Reader: strings.NewReader(`"` + strings.Repeat("a", 1<<20) + `"`)}
	short, err := io.ReadAll(iotest.OneByteReader(&shortened{from: from}))
	if err != nil || len(short) != longest+2 || from.times > 40 {
		t.Errorf("%d bytes are left after %d reads, %v", len(short), from.times, err)
	}
}

func TestLongNames(t *testing.T) {
	name := strings.Repeat("<", 4096)
	raw, _ := json.Marshal(name)
	var got string
	if err := json.NewDecoder(&shortened{from: bytes.NewReader(raw)}).Decode(&got); err != nil || got != name {
		t.Errorf("a name of 4,096 bytes has %d, %v", len(got), err)
	}
}

// Whatever is short stays as it is, and long texts lose only their end.
func TestShortened(t *testing.T) {
	texts := []string{"", "a", `"`, `\`, `\\"`, "é", "€", "😀", "<", "\n", "\u2028", "\x00", `\u0022`, "a\\", "\ufffd"}
	for round := range 300 {
		r := rand.New(rand.NewPCG(1, uint64(round)))
		value := map[string]any{}
		for range 1 + r.IntN(5) {
			var b strings.Builder
			parts := r.IntN(10)
			if r.IntN(3) == 0 {
				parts = longest/6 + r.IntN(longest)
			}
			for range parts {
				b.WriteString(texts[r.IntN(len(texts))])
			}
			value["name "+texts[r.IntN(len(texts))]] = []any{b.String(), 1.5, true, nil, "after"}
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		from := io.Reader(bytes.NewReader(raw))
		if r.IntN(20) == 0 {
			from = iotest.OneByteReader(from)
		}
		short, err := io.ReadAll(&busy{t, iotest.HalfReader(&shortened{from: from})})
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) < longest && !bytes.Equal(raw, short) {
			t.Fatalf("round %d: something short has changed", round)
		}
		var got map[string]any
		if err := json.Unmarshal(short, &got); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		for name, list := range value {
			text := list.([]any)[0].(string)
			after, _ := got[name].([]any)
			if len(after) != 5 {
				t.Fatalf("round %d: %q is %v", round, name, after)
			}
			cut, _ := after[0].(string)
			written, _ := json.Marshal(text)
			if !strings.HasPrefix(text, cut) || len(written)-2 <= longest && cut != text {
				t.Fatalf("round %d: %d bytes became %d", round, len(text), len(cut))
			}
			if written, _ := json.Marshal(cut); len(written) > longest+12 || len(cut) < min(len(text), longest/6-2) {
				t.Fatalf("round %d: %d bytes became %d", round, len(text), len(cut))
			}
			if !reflect.DeepEqual(after[1:], list.([]any)[1:]) {
				t.Fatalf("round %d: what follows is %v", round, after[1:])
			}
		}
	}
}

// A text can have the same character at its end that says that there is more of it.
func TestWhole(t *testing.T) {
	del := string(missing)
	for _, text := range []string{"", "a", del, "a" + del, del + "a" + del + del, strings.Repeat("a", longest), strings.Repeat("a", longest-1) + del, strings.Repeat(del, longest)} {
		for _, more := range []string{"", "b", del, strings.Repeat(del, 3), strings.Repeat("b", 40<<10)} {
			raw, err := json.Marshal([]string{text + more, "after"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if err := json.NewDecoder(iotest.HalfReader(&shortened{from: bytes.NewReader(raw), marks: true})).Decode(&got); err != nil || got[1] != "after" {
				t.Fatalf("%.20q: %v %v", text, got, err)
			}
			want, cut := text+more, false
			if len(want) > longest {
				want, cut = want[:longest], true
			}
			if s, more := whole(got[0]); s != want || more != cut {
				t.Errorf("%.20q with %d bytes: %d bytes, cut: %v", text+want, len(want), len(s), more)
			}
		}
	}
}
