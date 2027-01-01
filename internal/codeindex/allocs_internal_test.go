package codeindex

import (
	"testing"

	"github.com/crewlet/crewlet/internal/alloctest"
)

// allocations is the bytes and heap objects f allocates ([alloctest.Of]). Every call measured here allocates,
// so a reading of none fails rather than passing every bound.
func allocations(t testing.TB, f func()) (bytes, objects uint64) {
	t.Helper()
	objects, bytes = alloctest.Of(f)
	if bytes == 0 {
		t.Fatal("the memory profile saw nothing that the measured call allocated")
	}
	return bytes, objects
}
