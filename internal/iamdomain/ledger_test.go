package iamdomain_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE LEDGER ANSWERS FIRST, and what that asks of this domain's writer.
//
// The framework answers an operation its ledger already holds BEFORE it runs a
// decide ([statelog.Snap.Held]), collapsed into the copy that landed
// ([statelog.Result.Collapsed]), so whatever a gesture computes inside its
// decide is, on that answer, from a decision nothing published or from none.
// Each case below is a gesture whose answer is such a value, held to handing
// out nothing it cannot vouch for.

// A RETRIED INVALIDATION IS NOT ANNOUNCED AGAIN.
//
// The generation an invalidation announces is read and incremented inside its
// decide, and the retry the ledger answers never runs one, so announcing it
// would say generation zero beside a row that says one.
//
// Nor does the retry say that its clock isn't measured, which only the node that made the end could tell.
//
// Mutations: announce a collapsed result and the retry announces generation 0; say of it what its own decide would have measured.
func TestARetriedInvalidationIsNotAnnouncedAgain(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	op := statelog.NewOpID(time.Now(), "invalidate")
	if _, err := rig.writer.InvalidateAll(rig.t.Context(), op,
		"restored from a backup"); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	rig.drain()
	if seen := rig.events.take(); len(seen) != 1 {
		t.Fatalf("the invalidation announced %d events, want 1", len(seen))
	}
	again, err := rig.writer.InvalidateAll(rig.t.Context(), op,
		"restored from a backup")
	if err != nil || !again.Result.Collapsed || again.Result.Outcome != statelog.OutcomeApplied {
		t.Fatalf("the retry answered %+v (%v), want applied, collapsed into "+
			"the first copy", again, err)
	}
	if again.Unmeasured {
		t.Error("the retry says that its clock isn't measured: the first copy made the end, and nobody can tell what that one's was")
	}
	if seen := rig.events.take(); len(seen) != 0 {
		t.Errorf("the retry announced %#v — its decide never ran, so every "+
			"fact it carries describes nothing that was published", seen)
	}
}

// AN END ASKED FOR AGAIN STATES WHERE THINGS STAND, which a node whose own rows
// won't take the record holds what was ended to: asked again at once it is what the
// first moved to, and after a second end what that one did.
//
// Mutation: state what the decide read, and each repeat states zero, which ends
// nothing there.
func TestAnEndAskedForAgainStatesWhereThingsStand(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	for _, tc := range []struct {
		name string
		end  func(op string) (iamdomain.Ended, error)
	}{
		{"one person's sessions", func(op string) (iamdomain.Ended, error) {
			return rig.writer.EndSessions(t.Context(), rig.writer.Author(), person, "a case", op)
		}},
		{"a suspension", func(op string) (iamdomain.Ended, error) {
			return rig.writer.Suspend(t.Context(), person, op, "a case")
		}},
		{"everybody's sessions", func(op string) (iamdomain.Ended, error) {
			return rig.writer.InvalidateAll(t.Context(), op, "a case")
		}},
	} {
		asked := func(op string, again bool) uint64 {
			t.Helper()
			var ended iamdomain.Ended
			err := rig.during(func() (err error) { ended, err = tc.end(op); return err })
			if err != nil || ended.Result.Collapsed != again || ended.Result.Outcome != statelog.OutcomeApplied {
				t.Fatalf("%s = %+v, %v, want it applied, collapsed = %v", tc.name, ended, err, again)
			}
			return ended.Epoch + ended.Generation // One of the two is always zero.
		}
		op := operationKey()
		first := asked(op, false)
		if got := asked(op, true); got != first || first == 0 {
			t.Errorf("%s asked for again states %d, want the %d it moved to", tc.name, got, first)
		}
		second := asked(operationKey(), false)
		if got := asked(op, true); got != second || second <= first {
			t.Errorf("%s asked for again after another states %d, want %d", tc.name, got, second)
		}
	}
}

// AN END STATES THE NUMBER ON THE LOG while its rows don't hold it yet: the first try landed and
// isn't applied, and the broker's answer to the second, on a later clock, is lost. A node whose own
// rows never take the record ends by this number what was open before, and nothing opened since. Where
// the record can't be read again, it states what this call would have moved it to, which is no less.
// The first try's record is its own though its answer is lost as well.
//
// Mutations: state what this call decided, or what the rows hold; or don't say that the record may be
// an earlier try's; or state what the rows hold where the record can't be read.
func TestAnEndNotAppliedYetStatesTheNumberOnTheLog(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(ctx context.Context, w *iamdomain.Writer, person, op string) (iamdomain.Ended, error){
		"one person's sessions": func(ctx context.Context, w *iamdomain.Writer, person, op string) (iamdomain.Ended, error) {
			return w.EndSessions(ctx, w.Author(), person, "a case", op)
		},
		"a suspension": func(ctx context.Context, w *iamdomain.Writer, person, op string) (iamdomain.Ended, error) {
			return w.Suspend(ctx, person, op, "a case")
		},
		"a password change": func(ctx context.Context, w *iamdomain.Writer, person, op string) (iamdomain.Ended, error) {
			id := "password-" + op
			return w.ChangeOwnPassword(ctx, iamdomain.OwnPassword{PersonID: person, Proved: "password-" + person,
				CredentialID: id, Verifier: sealedDigest(person, id, "a case"), OpID: op, Reason: "a case"})
		},
		"everybody's sessions": func(ctx context.Context, w *iamdomain.Writer, _, op string) (iamdomain.Ended, error) {
			return w.InvalidateAll(ctx, op, "a case")
		},
	} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the first answer lost %v", name, lost), func(t *testing.T) {
				t.Parallel()
				var broker answersLost
				rig := newWriteRigWith(t, func(log statelog.Appender) statelog.Appender {
					broker.Appender, broker.records = log, log.(statelog.LogReader)
					return &broker
				})
				person, op := enrolForSessions(t, rig), operationKey()
				rig.proved(person) // which gives them a password
				// AN APPLIED END OF EVERYBODY'S FIRST: without one the second try finds a record on a subject these rows know
				// nothing of, and is refused as behind before it writes anything.
				if err := rig.draining(func() error {
					_, err := nodeWriter(rig).InvalidateAll(t.Context(), operationKey(), "a case")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				ask := func(at time.Time) iamdomain.Ended {
					t.Helper()
					w := *nodeWriter(rig)
					w.Fleet = fleetAt(at)
					ended, err := end(statelog.WithResolveBudget(t.Context(), 100*time.Millisecond), &w, person, op)
					if err != nil || ended.Result.Outcome != statelog.OutcomePending {
						t.Fatalf("the end = %+v, %v, want it pending", ended, err)
					}
					return ended
				}
				broker.lost.Store(lost)
				first := ask(brokerAt.Add(time.Minute))
				broker.lost.Store(true)
				before := broker.reads.Load()
				again := ask(brokerAt.Add(time.Hour))
				// The number's own read of the record is the last one that a try makes.
				reads := broker.reads.Load()
				broker.unread.Store(reads + reads - before)
				unread := ask(brokerAt.Add(2 * time.Hour))
				if said, least := unread.Epoch+unread.Generation, again.Epoch+again.Generation; said <= least {
					t.Errorf("with the record unread it states %d, want its own number, above the %d on the log", said, least)
				}
				if first.Result.Collapsed || !again.Result.Collapsed {
					t.Errorf("collapsed: %v, then %v, want the second alone", first.Result.Collapsed, again.Result.Collapsed)
				}
				if got, want := again.Epoch+again.Generation, first.Epoch+first.Generation; got != want || want == 0 {
					t.Errorf("asked for again it states %d, want the %d on the log", got, want)
				}
			})
		}
	}
}

// answersLost is a broker that stores an append and whose answer never comes, once lost is set. Its log can't be read the one
// time that unread counts to, none for zero.
type answersLost struct {
	statelog.Appender
	records       statelog.LogReader
	lost          atomic.Bool
	reads, unread atomic.Int64
}

func (a *answersLost) At(ctx context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	if a.reads.Add(1) == a.unread.Load() {
		return "", nil, time.Time{}, false, errors.New("no response from stream")
	}
	return a.records.At(ctx, seq)
}

func (a *answersLost) Append(ctx context.Context, subject, msgID string, expect *uint64, body []byte) (uint64, bool, error) {
	seq, duplicate, err := a.Appender.Append(ctx, subject, msgID, expect, body)
	if a.lost.Load() {
		return 0, false, errors.New("no response from stream")
	}
	return seq, duplicate, err
}

// A RETRIED SESSION START HANDS OUT NO COUNTERS.
//
// A bearer carries the revocation epoch and session generation its session
// was OPENED at, both read inside the start's decide. The retry the ledger
// answers never runs it, so its counters are zeros (a bearer the first
// revocation ended) or, where a later round ran, a round's that did not land.
// The generation is on no record or row to read back.
//
// Mutation: hand a collapsed start's counters out and the retry answers nil.
func TestARetriedSessionStartHandsOutNoCounters(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolSomebody(t, rig, "sarah.chen")
	lineage := uuid.Must(uuid.NewV7()).String()
	start := iamdomain.SessionStart{
		Lineage: lineage, Person: person, Proof: rig.proved(person),
		AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(24 * time.Hour)),
		OpID:              statelog.StepOpID(lineage, "session"),
	}
	if err := rig.during(func() error {
		_, err := rig.writer.OpenSession(rig.t.Context(), start)
		return err
	}); err != nil {
		t.Fatalf("open the session: %v", err)
	}
	var opened iamdomain.SessionOpened
	err := rig.during(func() error {
		var err error
		opened, err = rig.writer.OpenSession(rig.t.Context(), start)
		return err
	})
	if !errors.Is(err, iamdomain.ErrCollapsed) || !opened.Result.Collapsed {
		t.Fatalf("the retry answered %+v (%v), want %v on a collapsed result",
			opened, err, iamdomain.ErrCollapsed)
	}
	// UNAVAILABLE, so every surface answers it as a credential it could not
	// mint (503), never as a fault.
	if !errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("the retry's refusal %v is not %v", err, statelog.ErrUnavailable)
	}
}

// A RETRIED MINT ANSWERS THE TOKEN THAT LANDED, read back: its grants were cut, inside
// the decide, to what its owner held then, which the retry never ran. Only to who holds
// its value, and only while it stands: then it says that it has ended.
//
// Mutations: answer the retry's own decide, and it hands out nothing; leave out the
// verifier or the ending, and a value is handed out that opens nothing.
func TestARetriedMintAnswersTheTokenThatLanded(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	machine := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: machine, Kind: iam.KindMachine, Stage: iam.StageActive,
		Name: "Release pipeline", Login: "ci:release",
		Grants: []iam.Grant{iam.GrantWorklet}, OpID: operationKey(),
		Reason: "a service account",
	}); err != nil {
		t.Fatalf("enrol the service account: %v", err)
	}
	rig.drain()
	mint := iamdomain.TokenMint{
		PersonID: machine, ID: uuid.Must(uuid.NewV7()).String(), Verifier: "sha256:verifier",
		Label: "release", Lifetime: 24 * time.Hour,
		OpID: statelog.NewOpID(time.Now(), "credentials-mint"), Reason: "a token",
	}
	ask := func(in iamdomain.TokenMint) (minted iamdomain.TokenMinted, err error) {
		err = rig.during(func() error {
			minted, err = rig.writer.MintToken(rig.t.Context(), in)
			return err
		})
		return minted, err
	}
	first, err := ask(mint)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	again, err := ask(mint)
	if err != nil || !again.Result.Collapsed || !slices.Equal(again.Grants, first.Grants) || len(again.Grants) == 0 ||
		!again.ExpiresAt.Equal(first.ExpiresAt) || again.Epoch != first.Epoch || again.Generation != first.Generation ||
		again.Result.Position != first.Result.Position {
		t.Errorf("the retry answered %+v (%v), want the first's %+v", again, err, first)
	}
	other := mint
	other.Verifier = "sha256:another"
	if got, err := ask(other); !errors.Is(err, iamdomain.ErrCollapsed) || errors.Is(err, iamdomain.ErrEndedSince) ||
		len(got.Grants) != 0 {
		t.Errorf("a retry with another value answered %+v (%v), want %v", got, err, iamdomain.ErrCollapsed)
	}
	if err := rig.during(func() error {
		_, err := rig.writer.RevokeCredential(rig.t.Context(), iamdomain.CredentialRevocation{PersonID: machine,
			CredentialID: mint.ID, OpID: operationKey(), Reason: "a case"})
		return err
	}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if got, err := ask(mint); !errors.Is(err, iamdomain.ErrEndedSince) || len(got.Grants) != 0 {
		t.Errorf("a retry of a revoked token answered %+v (%v), want %v", got, err, iamdomain.ErrEndedSince)
	}
}

// A PASSWORD LINK ISSUED AGAIN BY A REPEAT IS THE ONE THAT LANDED while it opens, and
// has ended once another replaced it. Mutation: answer the repeat as it came back, and a
// replaced link is handed out.
func TestARetriedPasswordLinkAnswersWhetherItOpens(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t)
	issue := func() iamdomain.PasswordLinkIssue {
		return iamdomain.PasswordLinkIssue{PersonID: rig.dana, CredentialID: uuid.Must(uuid.NewV7()).String(),
			Verifier: "sha256:" + uuid.NewString(), ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(24 * time.Hour)),
			OpID: operationKey(), Reason: "a case"}
	}
	ask := func(in iamdomain.PasswordLinkIssue) (result statelog.Result, err error) {
		err = rig.during(func() error {
			result, err = rig.writer.IssuePasswordLink(rig.t.Context(), in)
			return err
		})
		return result, err
	}
	first := issue()
	if _, err := ask(first); err != nil {
		t.Fatalf("issue: %v", err)
	}
	if again, err := ask(first); err != nil || !again.Collapsed {
		t.Errorf("the repeat answered %+v (%v), want the link that landed", again, err)
	}
	if _, err := ask(issue()); err != nil {
		t.Fatalf("issue another: %v", err)
	}
	if _, err := ask(first); !errors.Is(err, iamdomain.ErrEndedSince) {
		t.Errorf("a repeat of a replaced link answered %v, want %v", err, iamdomain.ErrEndedSince)
	}
}

// A REDEMPTION RETRIED AFTER IT LANDED IS A LINK ALREADY USED.
//
// The ledger answers a retried redemption before the decide that refuses a
// spent link runs; answered as landed, the sign-in surface would open a
// session on it, letting whoever holds the link and first password past any
// second factor enrolled since.
//
// Mutation: answer a collapsed redemption as it came back and the retry lands.
func TestARedemptionRetriedAfterItLandedIsALinkAlreadyUsed(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	seat := rig.vacantSeat("platform-lead")
	issued, err := inviteFor(t, rig, "joiner@example.com", seat)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if _, err := redeemAs(t, rig, issued, "joiner@example.com", issued.Secret, seat); err != nil {
		t.Fatalf("the redemption: %v", err)
	}
	rig.drain()
	if _, err := redeemAs(t, rig, issued, "joiner@example.com", issued.Secret,
		seat); !errors.Is(err, iamdomain.ErrRefused) {
		t.Errorf("the redemption retried after it landed answered %v, want %v",
			err, iamdomain.ErrRefused)
	}
}

// A WRITE ABOUT A REMOVED PERSON IS REFUSED BEFORE IT IS PUBLISHED.
//
// A record whose subject is not the person's own (a session, a claim, a
// spend) names its person in its payload, which the applier's removal gate
// decodes and the publisher's reader of the gates never sees. Published for a
// removed person, every node would drop it and its publisher read back a
// record applied without a ledger row: a broken-estate error about somebody
// absent.
//
// Mutation: drop the refusal from the writer and the log moves, answering a
// fault rather than the deletion.
func TestAWriteAboutARemovedPersonIsRefusedBeforeItIsPublished(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolSomebody(t, rig, "leaver.one")
	if err := rig.during(func() error {
		_, err := rig.writer.Remove(rig.t.Context(), person, operationKey(), "left")
		return err
	}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()
	end, err := rig.log.End(t.Context())
	if err != nil {
		t.Fatalf("End: %v", err)
	}
	lineage := uuid.Must(uuid.NewV7()).String()
	err = rig.during(func() error {
		_, err := rig.writer.OpenSession(rig.t.Context(), iamdomain.SessionStart{
			Lineage: lineage, Person: person,
			Proof:             iamdomain.SessionProof{Password: "theirs"},
			AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(24 * time.Hour)),
			OpID:              statelog.StepOpID(lineage, "session"),
		})
		return err
	})
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonDeleted {
		t.Fatalf("a session for a removed person answered %v, want the "+
			"deletion refusal", err)
	}
	if after, _ := rig.log.End(t.Context()); after != end {
		t.Errorf("the log moved from %d to %d — the record was published for a "+
			"person every node drops", end, after)
	}
}

// A RETRIED ISSUE OF AN INVITATION THE SWEEP COLLECTED IS A KEY ALREADY USED.
//
// The ledger answers the retry before the issue's decide runs, so its terms
// and deadline are read from the invitation's row, and a row this node APPLIED
// and no longer holds is one the retention sweep collected (redeemed or aged
// out). Read as "not applied here yet", the retry would be told to come back
// under the same key, which can never find the row.
//
// Mutation: read an absent row as not yet applied whatever the result says,
// and the retry answers unavailable.
func TestARetriedIssueOfACollectedInvitationIsAKeyAlreadyUsed(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	seat := rig.vacantSeat("platform-lead")
	mint := iamdomain.InviteMint{
		Email: "lapsed@example.com", Grants: []iam.Grant{iam.GrantWorklet},
		Seat: seat,
		// LAPSED LONG BEFORE THE SWEEP BELOW RUNS, so the sweep collects it.
		ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(168 * time.Hour)),
		OpID:      operationKey(), Reason: "onboarding",
	}
	issue := func() (iamdomain.InviteIssued, error) {
		var issued iamdomain.InviteIssued
		err := rig.during(func() error {
			var err error
			issued, err = rig.writer.Invite(rig.t.Context(), mint)
			return err
		})
		return issued, err
	}
	first, err := issue()
	if err != nil || first.Outcome != statelog.OutcomeApplied {
		t.Fatalf("issue: %+v (%v), want applied", first.Result, err)
	}
	rig.drain()
	if err := rig.during(func() error {
		_, err := sweepOn(t.Context(), rig.sweeper(time.Now()), defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	rig.drain()
	if held := rig.column(`SELECT id FROM iam_invites WHERE id = ?`,
		first.ID); len(held) != 0 {
		t.Fatalf("the sweep left invitation %s in place, so this case is not "+
			"reading a collected row at all", first.ID)
	}
	again, err := issue()
	if !errors.Is(err, iamdomain.ErrOperationReused) ||
		errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("the retry of a collected invitation's issue answered %+v (%v), "+
			"want %v — a retry of the same key can never find the row again",
			again.Result, err, iamdomain.ErrOperationReused)
	}
	// AND THE SEAT IS FREE, at a clock the collected invitation would still be
	// open at: the hold is read from the row, which is gone.
	if _, err := inviteFor(t, rig, "next@example.com", seat); err != nil {
		t.Errorf("an invitation onto the seat a collected invitation named "+
			"was refused: %v", err)
	}
}

// EVERY OPERATION A GESTURE DERIVES CARRIES ITS MINT INSTANT.
//
// The publisher judges whether its ledger can vouch for a retry by the mint
// instant read off the id; an id outside the grammar reads as minted at the
// epoch, and once the ledger has lost a row of its kind (monthly for most
// kinds, hourly for a session's) every write under one is answered `unknown`
// unpublished. An enrolment is one record under its caller's key, and the
// sweep derives its id from its plan's instant.
//
// Mutation: name the sweep outside the grammar and the ledger holds an id with
// no instant.
func TestEveryOperationAGestureDerivesCarriesItsMintInstant(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	key := operationKey()
	person, err := iamdomain.CreatedPersonID(key)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah.chen@example.com", Login: "sarah.chen",
		Seat: rig.vacantSeat("sarah-chen"), LinkExpiresAt: firstLinkDeadline,
		OpID: key, Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	wall := time.Now().UTC()
	lineage := uuid.Must(uuid.NewV7()).String()
	if err := rig.during(func() error {
		_, err := rig.writer.OpenSession(rig.t.Context(), iamdomain.SessionStart{
			Lineage: lineage, Person: person, AbsoluteExpiresAt: fleettime.StoredDeadline(wall.Add(time.Hour)),
			OpID: statelog.StepOpID(lineage, "session"), Proof: rig.proved(person),
		})
		return err
	}); err != nil {
		t.Fatalf("open a session: %v", err)
	}
	sweeper := rig.sweeper(wall.Add(defaultHorizons.Sessions + 25*time.Hour))
	var report iamdomain.SweepReport
	if err := rig.during(func() error {
		report, err = sweepOn(t.Context(), sweeper, defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	rig.drain()
	if len(report.Published) == 0 {
		t.Fatalf("the sweep published nothing (plan %+v), so this case is not "+
			"reading a sweep's id at all", report.Plan)
	}
	enrolments, sweeps := 0, 0
	for _, op := range rig.column(`SELECT op_id FROM iam_ops ORDER BY op_id`) {
		at, minted := statelog.OpMintedAt(op)
		if !minted {
			t.Errorf("the ledger holds %q, which carries no mint instant", op)
		}
		if op == key {
			enrolments++
		}
		if env := rig.envelopeOf(op); env.Op == iamdomain.OpSweep {
			sweeps++
			if !at.Equal(report.Plan.At.Truncate(time.Millisecond)) {
				t.Errorf("the sweep's id %q is minted at %s, want its plan's "+
					"instant %s", op, at, report.Plan.At)
			}
		}
	}
	if enrolments != 1 {
		t.Errorf("the ledger holds the enrolment's key %d times, want once — "+
			"one record under the caller's key", enrolments)
	}
	if sweeps != len(report.Published) {
		t.Errorf("the ledger holds %d sweep operations for %d published buckets",
			sweeps, len(report.Published))
	}
}

// enrolSomebody enrols one person holding login, on a seat of their own, and
// answers their id.
func enrolSomebody(t *testing.T, rig *writeRig, login string) string {
	t.Helper()
	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Some Body", Email: login + "@example.com", Login: login,
		Seat:          rig.vacantSeat(strings.ReplaceAll(login, ".", "-")),
		LinkExpiresAt: firstLinkDeadline, OpID: operationKey(), Reason: "a hire",
	}); err != nil {
		t.Fatalf("enrol %s: %v", login, err)
	}
	rig.drain()
	return person
}

// envelopeOf is the envelope of the record the ledger names for op, read off
// the log.
func (r *writeRig) envelopeOf(op string) iamdomain.RecordEnvelope {
	r.t.Helper()
	positions := r.column(`SELECT position FROM iam_ops WHERE op_id = ?`, op)
	if len(positions) != 1 {
		r.t.Fatalf("the ledger names %d positions for %q", len(positions), op)
	}
	packed, err := strconv.ParseInt(positions[0], 10, 64)
	if err != nil {
		r.t.Fatalf("the ledger's position for %q reads %q: %v", op, positions[0], err)
	}
	_, framed, _, ok, err := r.log.At(r.t.Context(), uint64(packed)&(1<<40-1))
	if err != nil || !ok {
		r.t.Fatalf("read the record at %d: %v (held %t)", packed, err, ok)
	}
	body, verdict := r.verifier.Open(framed)
	if verdict != recordseal.Verified {
		r.t.Fatalf("the record at %d did not verify: %s", packed, verdict)
	}
	env, err := iamdomain.DecodeEnvelope(body)
	if err != nil {
		r.t.Fatalf("decode the record at %d: %v", packed, err)
	}
	return env
}
