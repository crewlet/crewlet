package chatlet_test

import "testing"

func TestZZBeside(t *testing.T) {
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	for z := range 3 {
		a.opensRoom(2 + z)
	}
	a.sync()
	b.sync()
	w.again(1)
	a.replaced(older)
	for z := range 6 {
		a.opensRoom(10 + z)
	}
	a.sync()
	w.trimmedTo(5)
	w.nodes = []*fleetNode{b}
	b.sync()
	t.Fatalf("ZZ b up %v holds %v at %+v", b.up(), b.rooms(), b.stands())
}
