package lru_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/lru"
)

// A CACHE HOLDS NO MORE THAN IT WAS GIVEN, and what was asked for last stays longest.
func TestTheLongestUnaskedForGoesFirst(t *testing.T) {
	t.Parallel()
	c := lru.New[string](8, func(s string) int64 { return int64(len(s)) })
	holds := func(want ...string) {
		t.Helper()
		for _, key := range []string{"a", "b", "c", "d", "e"} {
			_, has := c.Get(key)
			wanted := false
			for _, w := range want {
				wanted = wanted || w == key
			}
			if has != wanted {
				t.Errorf("it has %s: %t, want %q", key, has, want)
			}
		}
	}
	for _, key := range []string{"a", "b", "c", "d"} {
		c.Put(key, "12")
	}
	c.Get("a")
	c.Put("e", "1")
	holds("a", "c", "d", "e")

	// ONE THAT WOULD PUSH MOST OF THE OTHERS OUT isn't kept.
	c.Put("b", "123")
	holds("a", "c", "d", "e")

	// The same key again weighs what it holds now.
	c.Put("a", "1")
	c.Put("b", "1")
	holds("a", "b", "c", "d", "e")

	c.RemoveIf(func(key string) bool { return key != "c" })
	holds("c")
	c.Put("a", "12")
	c.Put("b", "12")
	c.Put("d", "12")
	holds("a", "b", "c", "d")
}
