package sandbox

import "testing"

// keeps is [Coordinator.keepBox] of run where no stop cuts it: whether the box is kept.
func keeps(t *testing.T, c *Coordinator, run PendingRun) bool {
	t.Helper()
	kept, err := c.keepBox(t.Context(), run)
	if err != nil {
		t.Fatalf("keepBox: %v", err)
	}
	return kept
}

// fits is whether [Coordinator.roomFor] made room for need, one that could not count it
// having made none.
func fits(t *testing.T, c *Coordinator, m *Manager, keeper diskKeeper, need int64) bool {
	t.Helper()
	room, err := c.roomFor(t.Context(), m, keeper, need)
	return room && err == nil
}
