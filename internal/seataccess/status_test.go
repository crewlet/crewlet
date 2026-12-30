package seataccess_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/seataccess"
)

// EVERY STATUS IS REACHED, AND BY THE RULE THE AGENTS TAB DRAWS: what needs a
// person outranks what is moving, which outranks what is at rest.
func TestEachLaneReadsAsOneStatus(t *testing.T) {
	t.Parallel()
	on := seataccess.Desired{Enabled: true, Level: "a"}
	step := seataccess.Step{Op: seataccess.OpLevel, By: seataccess.ByCrewlet}
	yours := seataccess.Step{Op: seataccess.OpLevel, By: seataccess.ByYou}
	turnedOff := seataccess.Observed{Exists: true, DisabledBy: seataccess.DisabledByHand}
	failed := &seataccess.SyncResult{Outcome: seataccess.OutcomeFailed}
	ours := &seataccess.SyncResult{Outcome: seataccess.OutcomeFailed, Error: &seataccess.Failure{Actor: seataccess.ByCrewlet}}
	waiting := &seataccess.SyncResult{Outcome: seataccess.OutcomeWaiting}
	unasked := &seataccess.SyncResult{Outcome: seataccess.OutcomeFailed,
		Error: &seataccess.Failure{Actor: seataccess.ByYou, Unasked: true}}
	cases := []struct {
		name              string
		la                seataccess.LaneAnswer
		syncing, departed bool
		want              seataccess.LaneStatus
		unconnected       bool
		disconnecting     bool
	}{
		{"departed", seataccess.LaneAnswer{Desired: on, Sync: failed}, true, true, seataccess.StatusDeparted, true, true},
		{"on where the integration is not", seataccess.LaneAnswer{Desired: on, Sync: failed,
			Observed: seataccess.Observed{Exists: true, Enabled: true}}, true, false, seataccess.StatusUnconnected, true, false},
		{"on where the integration is leaving", seataccess.LaneAnswer{Desired: on, Sync: failed,
			Plan: []seataccess.Step{yours}}, true, false, seataccess.StatusTurningOff, true, true},
		{"on there with nothing to do", seataccess.LaneAnswer{Desired: on}, false, false,
			seataccess.StatusTurningOff, false, true},
		{"still to be turned off there", seataccess.LaneAnswer{Plan: []seataccess.Step{step}}, false, false,
			seataccess.StatusTurningOff, false, true},
		{"off where the integration is leaving", seataccess.LaneAnswer{Observed: seataccess.Observed{Exists: true}},
			false, false, seataccess.StatusOffAccountKept, false, true},
		{"off where the integration is not", seataccess.LaneAnswer{}, false, false, seataccess.StatusOff, true, false},
		{"syncing", seataccess.LaneAnswer{Desired: on, Sync: failed, Plan: []seataccess.Step{step}},
			true, false, seataccess.StatusSyncing, false, false},
		{"a sync running with nothing to take", seataccess.LaneAnswer{Desired: on}, true, false,
			seataccess.StatusInSync, false, false},
		{"refused", seataccess.LaneAnswer{Desired: on, Sync: failed, Plan: []seataccess.Step{step}},
			false, false, seataccess.StatusRefused, false, false},
		{"failed with nobody asked", seataccess.LaneAnswer{Desired: on, Sync: ours, Plan: []seataccess.Step{step}},
			false, false, seataccess.StatusTryingAgain, false, false},
		{"held before the app was asked", seataccess.LaneAnswer{Desired: on, Sync: unasked, Plan: []seataccess.Step{step}},
			false, false, seataccess.StatusNeedsYou, false, false},
		{"changed at the vendor", seataccess.LaneAnswer{Desired: on, Plan: []seataccess.Step{yours},
			Observed: seataccess.Observed{ChangedByHandAt: time.Unix(1, 0)}}, false, false,
			seataccess.StatusChangedAtVendor, false, false},
		{"changed and restored already", seataccess.LaneAnswer{Desired: on,
			Observed: seataccess.Observed{ChangedByHandAt: time.Unix(1, 0)}}, false, false,
			seataccess.StatusInSync, false, false},
		{"turned off at the vendor", seataccess.LaneAnswer{Desired: on, Observed: turnedOff}, false, false,
			seataccess.StatusChangedAtVendor, false, false},
		{"turned off at the vendor, a sync since", seataccess.LaneAnswer{Desired: on, Sync: waiting,
			Observed: turnedOff}, false, false, seataccess.StatusChangedAtVendor, false, false},
		{"turned off at the vendor and here", seataccess.LaneAnswer{Observed: turnedOff}, false, false,
			seataccess.StatusOffAccountKept, false, false},
		{"a step only a person takes", seataccess.LaneAnswer{Desired: on, Plan: []seataccess.Step{step, yours}},
			false, false, seataccess.StatusNeedsYou, false, false},
		{"a sync waiting on a person", seataccess.LaneAnswer{Desired: on, Sync: waiting}, false, false,
			seataccess.StatusNeedsYou, false, false},
		{"next sync", seataccess.LaneAnswer{Desired: on, Plan: []seataccess.Step{step}}, false, false,
			seataccess.StatusNextSync, false, false},
		{"in sync", seataccess.LaneAnswer{Desired: on}, false, false, seataccess.StatusInSync, false, false},
		{"off, account kept", seataccess.LaneAnswer{Observed: seataccess.Observed{Exists: true}}, false, false,
			seataccess.StatusOffAccountKept, false, false},
		{"off", seataccess.LaneAnswer{}, false, false, seataccess.StatusOff, false, false},
	}
	reached := map[seataccess.LaneStatus]bool{}
	for _, c := range cases {
		got := seataccess.StatusOf(seataccess.Answer{Syncing: c.syncing, Unconnected: c.unconnected,
			Disconnecting: c.disconnecting}, c.la, c.departed)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		reached[got] = true
	}
	for _, s := range seataccess.LaneStatuses() {
		if !reached[s] {
			t.Errorf("no case reaches %q, so its rule is untested", s)
		}
		if !s.Valid() || s.Label("Robots") == string(s) {
			t.Errorf("%q has no words of its own", s)
		}
	}
	if got := seataccess.StatusChangedAtVendor.Label("Robots"); got != "Changed at Robots" {
		t.Errorf("changed at the vendor reads %q", got)
	}
	if got := seataccess.StatusUnconnected.Label("SSH"); got != "Waiting for SSH to be connected" {
		t.Errorf("an agent on where the integration is not reads %q", got)
	}
	if seataccess.LaneStatus("drafted").Valid() {
		t.Error("a status the engine never sends is valid")
	}
}

// AN ANSWER'S STATUSES ARE SET FROM THE ANSWER WHOLE: its sync in flight and
// each seat's departure, each beside its words, which a reader that does not
// know the status draws instead.
func TestAnAnswerSetsEveryLanesStatus(t *testing.T) {
	t.Parallel()
	ssh := seataccess.LaneSSH
	answer := seataccess.Answer{Syncing: true, Seats: []seataccess.SeatAnswer{
		{Handle: "sre", Lanes: map[seataccess.Lane]seataccess.LaneAnswer{ssh: {
			Desired: seataccess.Desired{Enabled: true},
			Plan:    []seataccess.Step{{Op: seataccess.OpLevel}}}}},
		{Handle: "qa", Departed: true, Lanes: map[seataccess.Lane]seataccess.LaneAnswer{ssh: {}}},
	}}
	answer.SetStatuses()
	if got := answer.Seats[0].Lanes[ssh].Status; got != seataccess.StatusSyncing {
		t.Errorf("a lane with steps while its sync runs reads %q", got)
	}
	if got := answer.Seats[1].Lanes[ssh].Status; got != seataccess.StatusDeparted {
		t.Errorf("a departed seat's lane reads %q", got)
	}
	for _, seat := range answer.Seats {
		la := seat.Lanes[ssh]
		if want := la.Status.Label("SSH"); la.StatusLabel != want {
			t.Errorf("%s's lane is labelled %q, want %q", seat.Handle, la.StatusLabel, want)
		}
	}
}
