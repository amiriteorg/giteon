package web

import "testing"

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
