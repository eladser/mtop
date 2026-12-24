// Package repeat spots an agent going in circles. The test in `mtop agent`
// and the live view share it, so a loop means the same in both.
package repeat

// Loop is how many times in a row make a loop.
const Loop = 3

// Tail is how many times the end of keys repeats, and whether it's one key
// (1) or a pair taking turns (2).
func Tail[T comparable](keys []T) (times, period int) {
	run := func(p int) int {
		n := 0
		for i := len(keys); i >= p; i -= p {
			for j := range p {
				if keys[i-p+j] != keys[len(keys)-p+j] {
					return n
				}
			}
			n++
		}
		return n
	}
	one := run(1)
	if two := run(2); one < 2 && two > 1 {
		return two, 2
	}
	return one, 1
}
