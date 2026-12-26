package iamdomain_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT A SIGN-IN WRITES FOR ANOTHER NODE NAMES THAT NODE'S AUTHOR and is judged on
// these rows: a session opens and a code is spent while what was proved holds
// here, and neither once the person is suspended, whatever the asker says.
//
// Mutations: give either record its own writer's author, and the trail names the
// data node; skip the judgement for another node's, and the second pair lands.
func TestASignInMadeForAnotherNodeIsJudgedOnTheseRows(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	proof := rig.proved(person)
	rig.setCredentials(person, func(held []iamdomain.Credential) []iamdomain.Credential {
		return append(held, iamdomain.TOTPCredential("app", "sealed", 7))
	})
	proof.Factor = "app"
	by := iamdomain.Author{Name: "sarah-chen", Kind: iam.KindPerson, OperatorID: "session:s1"}
	open := func() error {
		lineage := uuid.Must(uuid.NewV7()).String()
		return rig.during(func() error {
			_, err := rig.node.OpenSessionBy(t.Context(), by, iamdomain.SessionStart{
				Lineage: lineage, Person: person, Proof: proof,
				AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
				OpID:              statelog.StepOpID(lineage, "session"),
			})
			return err
		})
	}
	spend := func(step int64) error {
		return rig.during(func() error {
			_, err := rig.node.SpendSecondFactorBy(t.Context(), by, iamdomain.FactorSpend{
				PersonID: person, Credential: "app", Step: step, OpID: operationKey(), Reason: "spent a code"})
			return err
		})
	}
	if err := spend(8); err != nil {
		t.Fatalf("the spend = %v", err)
	}
	if err := open(); err != nil {
		t.Fatalf("the session = %v", err)
	}
	rig.drain()
	for what, op := range map[string]iamdomain.OpKind{"the spend": iamdomain.OpUpdate, "the session": iamdomain.OpOpen} {
		got := rig.column(`SELECT actor || '|' || operator_id FROM iam_history
			WHERE person_id = ? AND op = ? ORDER BY version DESC LIMIT 1`, person, string(op))
		if len(got) != 1 || got[0] != "sarah-chen|session:s1" {
			t.Errorf("the trail says %v made %s, want the person who signed in", got, what)
		}
	}
	rig.does(func() error {
		_, err := rig.writer.SetStage(t.Context(), person, iam.StageSuspended, operationKey(), "on leave")
		return err
	})
	if err := spend(9); !errors.Is(err, iamdomain.ErrProofOver) {
		t.Errorf("a suspended person's code was spent: %v", err)
	}
	if err := open(); !errors.Is(err, iamdomain.ErrProofOver) {
		t.Errorf("a suspended person's session opened: %v", err)
	}
}

// ONE CODE IS USED ONCE, WHICHEVER NODES IT IS TYPED THROUGH: with its use on the
// log, a second node records none, before its own rows hold the first or after,
// so the sign-in typed there, which opens its session after the use, opens none.
// The second node's writer is asked here itself, not over the estate's router. The
// CONTROL is that node's next code.
//
// Mutation: drop the used step's arm of [iamdomain.FactorSpend.Of].
func TestOneCodeAtTwoNodesIsUsedOnce(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	rig.setCredentials(person, func(held []iamdomain.Credential) []iamdomain.Credential {
		return append(held, iamdomain.TOTPCredential("app", "sealed", 7))
	})
	rig.drain()
	other := rig.stopped(func(*sql.Tx) error { return nil })
	by := iamdomain.Author{Name: "sarah-chen", Kind: iam.KindPerson, OperatorID: "session:s1"}
	spend := func(on *iamdomain.Writer, step int64) error {
		_, err := on.SpendSecondFactorBy(t.Context(), by, iamdomain.FactorSpend{PersonID: person,
			Credential: "app", Step: step, OpID: operationKey(), Reason: "spent a code"})
		return err
	}
	if err := rig.during(func() error { return spend(rig.node, 8) }); err != nil {
		t.Fatalf("the first use = %v", err)
	}
	used, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := spend(other.writer, 8); err == nil {
		t.Error("the same code was used through a node that had not heard of its use")
	}
	if err := other.apply(); err != nil {
		t.Fatal(err)
	}
	if err := spend(other.writer, 8); !errors.Is(err, iamdomain.ErrFactorSpent) {
		t.Errorf("the same code through a node that holds its use = %v, want %v", err, iamdomain.ErrFactorSpent)
	}
	if end, err := rig.end(t.Context()); err != nil || end != used {
		t.Errorf("the log went from %d to %d (%v), want the one use", used, end, err)
	}
	if err := spend(other.writer, 9); err != nil {
		t.Errorf("that node's next code = %v", err)
	}
}

// WHAT WAS PROVED IS JUDGED ON ROWS AS NEW AS THE ONES IT WAS CHECKED ON: a node
// behind them doesn't hold the app or the password yet, and would refuse a right one.
//
// Mutation: leave FactorSpend.After or SessionStart.After out of its request.
func TestWhatWasCheckedOnNewerRowsWaitsForThem(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	proof := rig.proved(person)
	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	after := statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Generation: 1, Seq: end + 5}
	ctx := statelog.WithResolveBudget(t.Context(), time.Millisecond)
	_, spent := rig.writer.SpendSecondFactor(ctx, iamdomain.FactorSpend{PersonID: person, Credential: "app",
		Step: 8, OpID: operationKey(), Reason: "a sign-in", After: after})
	lineage := uuid.Must(uuid.NewV7()).String()
	_, opened := rig.writer.OpenSession(ctx, iamdomain.SessionStart{Lineage: lineage, Person: person,
		Proof: proof, After: after, AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
		OpID: statelog.StepOpID(lineage, "session"), NoWait: true})
	for what, err := range map[string]error{"a code": spent, "a session": opened} {
		var refused *statelog.Unavailable
		if !errors.As(err, &refused) || refused.Reason != statelog.ReasonBehind || refused.Position != after {
			t.Errorf("%s checked on rows this node hasn't applied = %v, want %s at %v", what, err,
				statelog.ReasonBehind, after)
		}
	}
}

// A LOOK-UP SAYS WHERE ITS ROWS STAND, for the node that asked to judge them by,
// and a name two rows hold is a fault of that name's alone.
//
// Mutation: leave At or Lag out of the answer; answer the two rows as any failure.
func TestALookUpSaysWhereItsRowsStand(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	tokenOwner(t, rig, "sam.lee")
	at := statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Generation: 1, Seq: 41}
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: rig.db.Reader(),
		Reached: func() statelog.Position { return at },
		Lag:     func() time.Duration { return 7 * time.Second }})
	if err != nil {
		t.Fatal(err)
	}
	login := rig.column(`SELECT login FROM iam_people WHERE id = ?`, person)[0]
	for name, who := range map[string]string{login: person, "nobody.here": ""} {
		found, err := reader.SignIn(t.Context(), name, "")
		if err != nil || found.Person.ID != who || found.At != at || found.Lag != 7*time.Second {
			t.Errorf("%s resolved %q at %v, %s behind (%v), want %q at %v, 7s", name,
				found.Person.ID, found.At, found.Lag, err, who, at)
		}
	}
	exec(t, rig, `UPDATE iam_people SET login = 'sam.lee'`)
	if _, err := reader.SignIn(t.Context(), "sam.lee", ""); !errors.Is(err, iamdomain.ErrRowUnreadable) ||
		!errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("a login on two rows = %v, want a fault of that name's row", err)
	}
}
