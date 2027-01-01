package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/amiriteorg/giteon/internal/forge"
)

func TestMemoryForgetsWhatWasUsedLongestAgo(t *testing.T) {
	m := newMemory[string, int](100)
	has := func(key string, want bool) {
		t.Helper()
		if _, found := m.all[key]; found != want {
			t.Errorf("it has %s: %t", key, found)
		}
	}
	m.put("a", 1, 40)
	m.put("b", 2, 40)
	if value, found := m.get("a"); !found || value != 1 {
		t.Errorf("a = %d %t", value, found)
	}
	m.put("c", 3, 40) // too much, and b was used longest ago
	has("a", true)
	has("b", false)
	has("c", true)
	m.put("a", 4, 60) // instead of the old one, and exactly as much as there may be
	has("c", true)
	if value, _ := m.get("a"); value != 4 || m.size != 100 {
		t.Errorf("a = %d, and all are %d", value, m.size)
	}
	m.put("d", 5, 101) // more than all of it
	if len(m.all) != 0 || m.order.Len() != 0 || m.size != 0 {
		t.Errorf("%d, %d and %d are left", len(m.all), m.order.Len(), m.size)
	}
}

// Whoever pushes something decides how long these names are. If they didn't count, the memory would have no limit.
func TestMemoryCountsNames(t *testing.T) {
	long := strings.Repeat("x", 1000)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/git/trees/") {
			var list []any
			for i := range 100 {
				list = append(list, map[string]any{"path": fmt.Sprint(i, long), "mode": "100644", "sha": "1"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": list, "total_count": 100})
			return
		}
		w.Header().Set("X-Total-Count", "1")
		_, _ = fmt.Fprintf(w, `[{"sha": "1", "commit": {"message": "x", "author": {"name": %q}}}]`, long)
	}))
	defer fake.Close()
	at, _ := url.Parse(fake.URL)
	s := &site{forge: forge.New(at, at, "", "", ""), known: newKnown()}
	if _, _, err := s.folder(t.Context(), "", forge.Repository{FullName: "a/b"}, "1", 1); err != nil || s.known.folders.size < 100*1000 {
		t.Errorf("a folder with 100 KB of names counts as %d bytes: %v", s.known.folders.size, err)
	}
	if _, _, err := s.last(t.Context(), "", forge.Repository{FullName: "a/b"}, "1", long+long); err != nil || s.known.lasts.size < 3*1000 {
		t.Errorf("a commit with 3 KB of names counts as %d bytes: %v", s.known.lasts.size, err)
	}
}
