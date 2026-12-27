package engine

import (
	"testing"
	"time"
)

// A NODE IS BEHIND A DELIVERY TAKEN UNDER SETTINGS ACTIVATED AFTER ITS OWN, and
// before it has any an activation named. The instants are compared as they are
// stored, or a node would read its own activation as a later one.
func TestANodeIsBehindWhatWasActivatedAfterItsOwnSettings(t *testing.T) {
	t.Parallel()
	own := time.Date(2026, 12, 1, 9, 0, 0, 123456000, time.UTC)
	e := &Engine{}
	if !e.behindSettings(own) || !e.SettingsAt().IsZero() {
		t.Errorf("a node with no company is behind: %v, and says its settings are of %v", e.behindSettings(own), e.SettingsAt())
	}
	e.epoch.current.Store(&Company{})
	if !e.behindSettings(own) {
		t.Error("a node whose settings no activation named is not behind one")
	}
	e.epoch.current.Store(&Company{ActivatedAt: own})
	if !e.SettingsAt().Equal(own) {
		t.Errorf("the node says its settings are of %v, want %v", e.SettingsAt(), own)
	}
	for at, behind := range map[time.Time]bool{
		own: false, own.Add(time.Nanosecond): false, own.Add(-time.Hour): false, own.Add(time.Millisecond): true,
	} {
		if got := e.behindSettings(at); got != behind {
			t.Errorf("behind %v: %v, want %v", at, got, behind)
		}
	}
}
