package executordomain

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A RESET IS RETAINED BY AN OLDER READER, AND LANDS WHEN IT IS REPLAYED. A
// person's reset names its op as needed, so a build that does not read it
// retains it, never applies around it and restores the plans the person reset;
// it is no gate, so that build defers it rather than stop its log; every later
// record of the seat meets its scope, so the framework holds them behind it
// rather than apply them first; and replayed in log order by the build that
// reads it, it hides the plans of the session read before it. The framework's
// half, retain and replay, is statelog's
// (TestARetainedRecordIsAppliedByTheBuildThatCanReadIt).
//
// Mutation: drop the op's row from versionedFields, make the reset a gate, or
// apply it as nothing, and a check goes red.
func TestAResetIsRetainedByAnOlderReader(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	ranIn(e, servedChat, 100)
	h := e.head(servedSeat, servedChat)
	running := newTurn()
	e.capture(launching(h, capturing(servedSeat, servedChat, running, 1, 1, 100, servedBudget)))
	encoded := e.encode(ConversationSubject(servedSeat, servedChat, running), OpPlansReset,
		seatScope(servedSeat), PlansReset{Handle: servedSeat, ConversationKey: servedChat, Turn: running})
	env, err := Domain{}.Envelope(encoded)
	if err != nil {
		t.Fatalf("envelope the reset: %v", err)
	}
	older := slices.DeleteFunc(slices.Clone(versionedFields), func(f statelog.VersionedField) bool {
		return f.Name == opPlansResetField
	})
	if want := PlanResetNeeds(); !slices.Equal(env.Needs, want) || !slices.Equal(older.Unread(env.Needs), want) ||
		len(versionedFields.Unread(env.Needs)) != 0 {
		t.Errorf("a plan reset needs %q, want %q, which a build before it does not read and this one does",
			env.Needs, want)
	}
	if (Domain{}).InstallsGate(env) {
		t.Error("a plan reset installs a gate, so a build that does not read it stops its log at it " +
			"rather than defer it")
	}
	for _, later := range []struct {
		name  string
		scope statelog.ScopeSet
		meets bool
	}{
		{"the running turn's next capture", seatScope(servedSeat).Resolve(
			ConversationSubject(servedSeat, servedChat, running)), true},
		{"the running turn's end", ScopeSet{Subject: true}.Resolve(
			ConversationSubject(servedSeat, servedChat, running)), true},
		{"the conversation's next begin", ScopeSet{Subject: true}.Resolve(
			ConversationSubject(servedSeat, servedChat, newTurn())), true},
		{"the seat's removal", ScopeSet{Subject: true}.Resolve(SeatSubject(servedSeat)), true},
		{"another seat's capture", seatScope("bo").Resolve(
			ConversationSubject("bo", servedChat, newTurn())), false},
	} {
		if got := env.Scope.Intersects(later.scope); got != later.meets {
			t.Errorf("%s meets the deferred reset's scope %v: %v, want %v — a record "+
				"applied around a deferred reset makes state no newer node holds",
				later.name, env.Scope.Paths, got, later.meets)
		}
	}

	// REPLAYED IN LOG ORDER: the reset, then the capture it held behind it.
	e.applyEncoded(OpPlansReset, encoded)
	e.capture(launching(h, capturing(servedSeat, servedChat, running, 2, 1, 100, servedBudget)))
	read, err := e.reader().Session(t.Context(), servedSeat, running,
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read the running turn's row: %v", err)
	}
	if !read.Session.PlansResetBeforeRead() {
		t.Errorf("the replayed reset leaves the plans of a session read before it (read %s, reset %s)",
			read.Session.ReadThrough, read.Session.PlansReset.Position)
	}
}
