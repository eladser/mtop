package repeat

import "testing"

func TestTail(t *testing.T) {
	for _, c := range []struct {
		keys          string
		times, period int
	}{
		{"", 0, 1}, {"a", 1, 1}, {"ab", 1, 1}, {"baa", 2, 1}, {"baaa", 3, 1},
		{"abab", 2, 2}, {"cababab", 3, 2}, {"bababab", 3, 2}, {"aaab", 1, 1}, {"aaaaaa", 6, 1}, {"abcabcabc", 1, 1},
	} {
		if n, p := Tail([]rune(c.keys)); n != c.times || p != c.period {
			t.Errorf("%q: %d times, period %d", c.keys, n, p)
		}
	}
}
