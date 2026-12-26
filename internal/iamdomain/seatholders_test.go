package iamdomain_test

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE DIRECTORY SAYS WHO HOLDS EACH SEAT, AT WHAT STAGE — and who held one
// until they were removed.
//
// Contact routing reads it: an active holder routes, a suspended one must
// not, and a removal must not route MORE than the suspension before it. The
// removal arm needs the tombstone: without it the released seat reads as
// nobody's and falls back to the chart's contact map, which still names the
// leaver's own accounts.
func TestSeatHoldersNamesWhoHoldsEachSeatAndAtWhatStage(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)

	active := bindNew(t, rig, "sarah.chen", "sarah-chen")
	suspended := bindNew(t, rig, "priya.shah", "platform-lead")
	removed := bindNew(t, rig, "omar.haddad", "ops-lead")

	if _, err := rig.writer.SetStage(t.Context(), suspended, iam.StageSuspended,
		"op-suspend", "on leave"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	rig.drain()
	if _, err := rig.writer.Remove(t.Context(), removed, "op-remove",
		"left the company"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()

	holders := holdersBySeat(t, reader)
	want := map[string]iamdomain.SeatHolder{
		"sarah-chen":    {Seat: "sarah-chen", Person: active, Stage: iam.StageActive},
		"platform-lead": {Seat: "platform-lead", Person: suspended, Stage: iam.StageSuspended},
		"ops-lead":      {Seat: "ops-lead", Person: removed, Removed: true},
	}
	assertHolders(t, holders, want)

	// A NEW HOLDER IS THE SEAT'S LAST WORD, and the tombstone stops being
	// read, or the seat could never route again.
	successor := bindNew(t, rig, "lena.fischer", "ops-lead")
	want["ops-lead"] = iamdomain.SeatHolder{
		Seat: "ops-lead", Person: successor, Stage: iam.StageActive}
	assertHolders(t, holdersBySeat(t, reader), want)

	// AND MOVING THAT SUCCESSOR OFF IT DOES NOT BRING THE LEAVER BACK. The
	// tombstone spoke only for the binding the removal released; read from
	// the seat's current rows alone, it would withhold the seat again,
	// indefinitely, whatever its contact map now names.
	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{
		PersonID: successor, Seat: seatRef(rig.vacantSeat("support-lead")),
		OpID: "op-move", Reason: "moved teams"}); err != nil {
		t.Fatalf("move: %v", err)
	}
	rig.drain()
	delete(want, "ops-lead")
	want["support-lead"] = iamdomain.SeatHolder{
		Seat: "support-lead", Person: successor, Stage: iam.StageActive}
	assertHolders(t, holdersBySeat(t, reader), want)

	// AND A SUCCESSOR REMOVED WHILE HOLDING IT leaves a tombstone for THEIR
	// binding: the rule is per removal, not per seat.
	second := bindNew(t, rig, "noor.aziz", "ops-lead")
	if _, err := rig.writer.Remove(t.Context(), second, "op-remove-second",
		"left the company"); err != nil {
		t.Fatalf("remove the second holder: %v", err)
	}
	rig.drain()
	want["ops-lead"] = iamdomain.SeatHolder{Seat: "ops-lead", Person: second, Removed: true}
	assertHolders(t, holdersBySeat(t, reader), want)
}

// ONE SEAT'S HOLDER IS THE DIRECTORY'S ANSWER FOR THAT SEAT, read by itself.
//
// [iamdomain.Reader.Requester], read on every tool call of a seat's turn,
// must answer what [iamdomain.Reader.SeatHolders] answers for the seat
// through every step that moves its standing. Two rows on one seat: the
// lowest id answers, as the listing names it first. An empty seat is refused,
// since every unbound row holds it.
//
// Mutation: read the removals without the unstamped guard on
// `seat_rebound_by` and the seat the successor left reads as the leaver's;
// keep the highest id of the seat's rows and the planted second row answers;
// read no removal at all and the removed seats read as nobody's.
func TestOneSeatsHolderIsTheDirectorysAnswerForThatSeat(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	seats := []string{"sarah-chen", "platform-lead", "ops-lead", "support-lead", "unheld"}
	assertEach := func(step string, want map[string]iamdomain.SeatHolder) {
		t.Helper()
		for _, seat := range seats {
			got, held, err := reader.Requester(t.Context(), seat)
			w, wantHeld := want[seat]
			if err != nil || held != wantHeld || got.SeatHolder != w {
				t.Errorf("%s: seat %s's holder = (%+v, %v, %v), want (%+v, %v)", step,
					seat, got, held, err, w, wantHeld)
			}
		}
	}

	active := bindNew(t, rig, "sarah.chen", "sarah-chen")
	suspended := bindNew(t, rig, "priya.shah", "platform-lead")
	removed := bindNew(t, rig, "omar.haddad", "ops-lead")
	if _, err := rig.writer.SetStage(t.Context(), suspended, iam.StageSuspended,
		"op-suspend", "on leave"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	rig.drain()
	if _, err := rig.writer.Remove(t.Context(), removed, "op-remove",
		"left the company"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()
	want := map[string]iamdomain.SeatHolder{
		"sarah-chen":    {Seat: "sarah-chen", Person: active, Stage: iam.StageActive},
		"platform-lead": {Seat: "platform-lead", Person: suspended, Stage: iam.StageSuspended},
		"ops-lead":      {Seat: "ops-lead", Person: removed, Removed: true},
	}
	assertEach("a suspension and a removal", want)

	successor := bindNew(t, rig, "lena.fischer", "ops-lead")
	want["ops-lead"] = iamdomain.SeatHolder{Seat: "ops-lead", Person: successor,
		Stage: iam.StageActive}
	assertEach("a successor's bind", want)

	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{
		PersonID: successor, Seat: seatRef(rig.vacantSeat("support-lead")),
		OpID: "op-move", Reason: "moved teams"}); err != nil {
		t.Fatalf("move: %v", err)
	}
	rig.drain()
	delete(want, "ops-lead")
	want["support-lead"] = iamdomain.SeatHolder{Seat: "support-lead", Person: successor,
		Stage: iam.StageActive}
	assertEach("the successor moving off", want)

	second := bindNew(t, rig, "noor.aziz", "ops-lead")
	if _, err := rig.writer.Remove(t.Context(), second, "op-remove-second",
		"left the company"); err != nil {
		t.Fatalf("remove the second holder: %v", err)
	}
	rig.drain()
	want["ops-lead"] = iamdomain.SeatHolder{Seat: "ops-lead", Person: second, Removed: true}
	assertEach("a second removal", want)

	// TWO ROWS ON ONE SEAT, a retained record's residue: the lowest id
	// answers.
	plant(t, rig, `UPDATE iam_people SET seat_id = 'sarah-chen' WHERE id = ?`, suspended)
	delete(want, "platform-lead")
	assertEach("two rows on one seat", want)
	if all := holdersBySeatAll(t, reader)["sarah-chen"]; len(all) != 2 || all[0] != want["sarah-chen"] {
		t.Errorf("the whole listing names sarah-chen's holders as %+v, want %+v first",
			all, want["sarah-chen"])
	}

	if got, held, err := reader.Requester(t.Context(), ""); !errors.Is(err,
		iamdomain.ErrInvalid) || held {
		t.Errorf("no seat's holder = (%+v, %v, %v), want %v", got, held, err,
			iamdomain.ErrInvalid)
	}
}

// THE REQUESTER IS THE SEAT'S HOLDER WITH THEIR GRANTS, admin among them,
// suspended holders included (their stage is the asker's to weigh); a
// removal carries none. A seat's turn holds every app verb to them
// (internal/engine's turnRequesters), so a holder without grants would use no
// app and a removal with them would keep its access.
//
// Mutation: answer the holder without opening the document (Grants left
// nil) — every holder reads as using nothing.
func TestTheRequesterIsTheSeatHolderWithTheirGrants(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	worker := bindNewWith(t, rig, "sarah.chen", "sarah-chen", []iam.Grant{iam.GrantWorklet, iam.GrantDoclet})
	boss := bindNewWith(t, rig, "priya.shah", "platform-lead", []iam.Grant{iam.GrantAdmin})
	leaver := bindNewWith(t, rig, "omar.haddad", "ops-lead", []iam.Grant{iam.GrantChatlet})
	if _, err := rig.writer.SetStage(t.Context(), boss, iam.StageSuspended, "op-suspend",
		"on leave"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	rig.drain()
	if _, err := rig.writer.Remove(t.Context(), leaver, "op-remove", "left the company"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()

	for _, tc := range []struct {
		seat   string
		holder iamdomain.SeatHolder
		grants []iam.Grant
	}{
		{"sarah-chen", iamdomain.SeatHolder{Seat: "sarah-chen", Person: worker, Stage: iam.StageActive},
			[]iam.Grant{iam.GrantWorklet, iam.GrantDoclet}},
		{"platform-lead", iamdomain.SeatHolder{Seat: "platform-lead", Person: boss, Stage: iam.StageSuspended},
			[]iam.Grant{iam.GrantAdmin}},
		{"ops-lead", iamdomain.SeatHolder{Seat: "ops-lead", Person: leaver, Removed: true}, nil},
	} {
		got, held, err := reader.Requester(t.Context(), tc.seat)
		if err != nil || !held || got.SeatHolder != tc.holder {
			t.Errorf("seat %s's requester = (%+v, %v, %v), want the holder %+v", tc.seat, got, held, err,
				tc.holder)
			continue
		}
		if !slices.Equal(got.Grants, tc.grants) {
			t.Errorf("seat %s's requester carries grants %v, want %v", tc.seat, got.Grants, tc.grants)
		}
	}
	if got, held, err := reader.Requester(t.Context(), "unheld"); err != nil || held || got.Grants != nil {
		t.Errorf("a seat nobody holds = (%+v, %v, %v), want nobody, holding nothing", got, held, err)
	}
}

// A SEAT'S HOLDER IS VOUCHED FOR AS A LOGIN'S ROW IS: not where this node holds a
// record it could not decode about them, and nobody else's holder is touched. A
// seat no current holder speaks for, empty or left by somebody removed, is
// covered by any such record, since it may be the one that binds the seat.
//
// Mutations: probe nobody's bucket for a holder, and the bystander is covered;
// probe the leaver's for the seat they left, and it isn't.
func TestASeatsHolderIsVouchedForOnlyWhereNothingRetainedCoversThem(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	// EACH IN A BUCKET OF THEIR OWN, which is all a retained record names.
	var ids []string
	for len(ids) < 3 {
		id := uuid.Must(uuid.NewV7()).String()
		if !slices.ContainsFunc(ids, func(held string) bool {
			return iamdomain.BucketOf(held) == iamdomain.BucketOf(id)
		}) {
			ids = append(ids, id)
		}
	}
	about, leaver, bystander := ids[0], ids[1], ids[2]
	bindAs(t, rig, about, "sarah.chen", "sarah-chen", nil)
	bindAs(t, rig, leaver, "omar.haddad", "ops-lead", nil)
	bindAs(t, rig, bystander, "priya.shah", "platform-lead", nil)
	if _, err := rig.writer.Remove(t.Context(), leaver, operationKey(), "left the company"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()
	assertUnread := func(step string, want map[string]bool) {
		t.Helper()
		for seat, unread := range want {
			got, _, err := reader.Requester(t.Context(), seat)
			if err != nil || got.Vouch.Deferred != unread {
				t.Errorf("%s: seat %s is covered by a record unread = %v (%v), want %v", step, seat,
					got.Vouch.Deferred, err, unread)
			}
		}
	}
	assertUnread("nothing retained", map[string]bool{
		"sarah-chen": false, "platform-lead": false, "ops-lead": false, "unheld": false})
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		return retainUnread(t.Context(), tx, about)
	}); err != nil {
		t.Fatal(err)
	}
	assertUnread("a record about one holder retained", map[string]bool{
		"sarah-chen": true, "platform-lead": false, "ops-lead": true, "unheld": true})
}

// holdersBySeatAll is the directory's whole answer grouped by seat, in the
// order it lists them.
func holdersBySeatAll(t *testing.T, reader *iamdomain.Reader) map[string][]iamdomain.SeatHolder {
	t.Helper()
	holders, err := reader.SeatHolders(t.Context())
	if err != nil {
		t.Fatalf("SeatHolders: %v", err)
	}
	out := map[string][]iamdomain.SeatHolder{}
	for _, h := range holders {
		out[h.Seat] = append(out[h.Seat], h)
	}
	return out
}

// THE APPLIER RE-DERIVES A REMOVAL'S SEAT whenever the checkpoint's rule set
// differs from this build's.
//
// A removal tombstone's `seat_id` (replicated migration 0122) is DERIVED
// ([statelog.Deriver]); [iamdomain.Applier.Rederive] recomputes it from the
// row's claims for rows derived under another rule set (a reanchor's
// checkpoint, or the column's default), else the seat reads as nobody's where
// the tombstone should withhold it. It writes only rows that differ, so a
// second run writes nothing.
//
// Mutation: leave the tombstones alone in Rederive and the planted rows keep
// the default; derive every tombstone's seat as empty and both lose theirs.
func TestTheApplierRederivesARemovalsSeat(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	if rig.applier.DerivationVersion() < 2 {
		t.Fatalf("the identity applier derives at %d, below the rule set that "+
			"derives a removal's seat", rig.applier.DerivationVersion())
	}
	omar := bindNew(t, rig, "omar.haddad", "ops-lead")
	noor := bindNew(t, rig, "noor.aziz", "data-lead")
	for _, person := range []string{omar, noor} {
		if _, err := rig.writer.Remove(t.Context(), person, "op-remove-"+person,
			"left the company"); err != nil {
			t.Fatalf("remove %s: %v", person, err)
		}
		rig.drain()
	}
	removalSeats := func() string {
		t.Helper()
		return strings.Join(rig.column(
			`SELECT person_id || ' ' || seat_id FROM iam_removed ORDER BY person_id`), ",")
	}
	maintained := removalSeats()

	// AS ROWS DERIVED UNDER ANOTHER RULE SET MIGHT HOLD THEM: the column's
	// default, and one value the rule here would never derive.
	plant(t, rig, `UPDATE iam_removed SET seat_id = ''`)
	plant(t, rig, `UPDATE iam_removed SET seat_id = 'stale' WHERE person_id = ?`, noor)
	if _, held, err := reader.Requester(t.Context(), "ops-lead"); err != nil || held {
		t.Fatalf("the planted default still names omar's seat (%v, %v): the case "+
			"proves nothing", held, err)
	}
	rederive := func() int {
		t.Helper()
		var rows int
		if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
			var err error
			rows, err = rig.applier.Rederive(t.Context(), tx, statelog.ApplyOptions{
				Now: brokerAt, StoredAt: brokerAt})
			return err
		}); err != nil {
			t.Fatalf("Rederive: %v", err)
		}
		return rows
	}
	if rows := rederive(); rows != 2 {
		t.Errorf("the re-derivation wrote %d rows, want the two that differ", rows)
	}
	want := strings.Join([]string{omar + " ops-lead", noor + " data-lead"}, ",")
	if omar > noor {
		want = strings.Join([]string{noor + " data-lead", omar + " ops-lead"}, ",")
	}
	if derived := removalSeats(); derived != want || derived != maintained {
		t.Errorf("the re-derived seats are %s, the applied ones %s, want %s",
			derived, maintained, want)
	}
	if got, held, err := reader.Requester(t.Context(), "ops-lead"); err != nil || !held ||
		got.SeatHolder != (iamdomain.SeatHolder{Seat: "ops-lead", Person: omar, Removed: true}) {
		t.Errorf("after the re-derivation ops-lead's holder = (%+v, %v, %v), want "+
			"omar's tombstone", got, held, err)
	}
	if rows := rederive(); rows != 0 {
		t.Errorf("a second re-derivation wrote %d rows over rows it derived", rows)
	}
}

// THE APPLIER TELLS THIS NODE ONLY WHEN A SEAT'S STANDING MAY HAVE MOVED.
//
// Its listener rebuilds the whole notify registry, so a sign-in (the bulk of
// this log's traffic) must not signal; a suspension, a seat move, a service
// account's unbind and a removal must, or contact routing waits for the
// periodic safety net.
func TestTheApplierSignalsTheDirectoryOnlyWhenAStandingMoved(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)

	person := bindNew(t, rig, "sarah.chen", "sarah-chen")
	if rig.directory.Load() == 0 {
		t.Fatal("an enrolment onto a seat moved nothing the directory reads")
	}
	machine := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: machine, Kind: iam.KindMachine, Stage: iam.StageActive,
		Name: "Release pipeline", Login: "svc:release",
		Seat: rig.vacantSeat("release-desk"), OpID: "op-enrol-machine",
		Reason: "the pipeline",
	}); err != nil {
		t.Fatalf("enrol the service account onto a seat: %v", err)
	}
	rig.drain()
	rig.vacantSeat("sarah-desk")
	proof := rig.proved(person)

	for _, step := range []struct {
		name  string
		moves bool
		do    func() error
	}{
		{"a sign-in", false, func() error {
			_, err := rig.writer.OpenSession(t.Context(), iamdomain.SessionStart{
				Lineage: uuid.NewString(), Person: person, OpID: "op-session", Proof: proof,
				AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(12 * time.Hour)),
			})
			return err
		}},
		{"a suspension", true, func() error {
			_, err := rig.writer.SetStage(t.Context(), person, iam.StageSuspended,
				"op-suspend", "on leave")
			return err
		}},
		{"a move to another seat", true, func() error {
			_, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: person, Seat: seatRef("sarah-desk"), OpID: "op-move", Reason: "moved teams"})
			return err
		}},
		{"a move back", true, func() error {
			_, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: person, Seat: seatRef("sarah-chen"), OpID: "op-move-back"})
			return err
		}},
		{"a service account's unbind", true, func() error {
			_, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: machine, Seat: seatRef(""), OpID: "op-unbind", Reason: "acts as itself"})
			return err
		}},
		{"a removal", true, func() error {
			_, err := rig.writer.Remove(t.Context(), person, "op-remove", "left")
			return err
		}},
	} {
		rig.directory.Store(0)
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		rig.drain()
		if moved := rig.directory.Load() > 0; moved != step.moves {
			t.Errorf("%s signalled the directory: %v, want %v", step.name,
				moved, step.moves)
		}
	}
}

// bindNew creates one active person on a seat, in one record, answering
// their id.
func bindNew(t *testing.T, rig *writeRig, login, seat string) string {
	t.Helper()
	return bindNewWith(t, rig, login, seat, nil)
}

// bindNewWith is bindNew for a person handed grants.
func bindNewWith(t *testing.T, rig *writeRig, login, seat string, grants []iam.Grant) string {
	t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	bindAs(t, rig, id, login, seat, grants)
	return id
}

// bindAs is bindNewWith for a person whose id the case picks.
func bindAs(t *testing.T, rig *writeRig, id, login, seat string, grants []iam.Grant) {
	t.Helper()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: id, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: login, Email: login + "@example.com", Login: login,
		Seat: rig.vacantSeat(seat), LinkExpiresAt: firstLinkDeadline, Grants: grants,
		OpID: "op-enrol-" + id, Reason: "a hire",
	}); err != nil {
		t.Fatalf("enrol %s onto %s: %v", login, seat, err)
	}
	rig.drain()
}

// seatRef is a seat an identity edit names, "" for none.
func seatRef(seat string) *string { return &seat }

// holdersBySeat is the directory's answer keyed by seat, refusing a seat the
// answer names twice.
func holdersBySeat(t *testing.T, reader *iamdomain.Reader) map[string]iamdomain.SeatHolder {
	t.Helper()
	holders, err := reader.SeatHolders(t.Context())
	if err != nil {
		t.Fatalf("SeatHolders: %v", err)
	}
	out := make(map[string]iamdomain.SeatHolder, len(holders))
	for _, h := range holders {
		if _, dup := out[h.Seat]; dup {
			t.Fatalf("seat %q answered twice: %+v", h.Seat, holders)
		}
		out[h.Seat] = h
	}
	return out
}

func assertHolders(t *testing.T, got, want map[string]iamdomain.SeatHolder) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("the directory names %d seats, want %d: %+v", len(got), len(want), got)
	}
	for seat, w := range want {
		if g := got[seat]; g != w {
			t.Errorf("seat %q: got %+v, want %+v", seat, g, w)
		}
	}
}

// THE CLAIMS READ IS EXACTLY THE BOUND PRINCIPALS AND THE OPEN INVITATIONS,
// with what a seat listing needs of each and the same values a directory page
// and the invitation listing carry.
//
// The seat listing and a seat-removing company write read it instead of
// walking the directory, so it must match the walk: every binding and open
// invitation, and nobody unbound, redeemed, aged out or cancelled.
//
// Mutation: drop the open predicate from the invitations' half and the aged
// out and redeemed ones are claims; drop the invitations' half and the open
// one is not.
func TestSeatClaimsIsEveryBindingAndEveryOpenInvitation(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)

	sarah := bindNew(t, rig, "sarah.chen", "sarah-chen")
	priya := bindNew(t, rig, "priya.shah", "platform-lead")
	if _, err := rig.writer.SetStage(t.Context(), priya, iam.StageSuspended,
		"op-suspend", "on leave"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	rig.drain()
	// MOVED OFF A SEAT, which then holds nobody.
	omar := bindNew(t, rig, "omar.haddad", "ops-lead")
	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{
		PersonID: omar, Seat: seatRef(rig.vacantSeat("ops-desk")),
		OpID: "op-move", Reason: "moved teams"}); err != nil {
		t.Fatalf("move: %v", err)
	}
	rig.drain()
	// A SERVICE ACCOUNT BOUND TO A SEAT is a binding of its kind, and one
	// acting as itself is none.
	release := uuid.Must(uuid.NewV7()).String()
	for _, m := range []iamdomain.Creation{{
		PersonID: release, Kind: iam.KindMachine, Stage: iam.StageActive,
		Login: "svc:release", Seat: rig.vacantSeat("release-desk"),
		OpID: "op-release", Reason: "the pipeline",
	}, {
		PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindMachine,
		Stage: iam.StageActive, Login: "svc:ci", OpID: "op-ci",
		Reason: "the pipeline",
	}} {
		if err := rig.enrol(m); err != nil {
			t.Fatalf("enrol %s: %v", m.Login, err)
		}
	}
	rig.drain()

	// THE INVITATIONS: one open, one that ages out before the read, one
	// redeemed and one cancelled — and only the first holds anything.
	open := issueOnto(t, rig, "lena@example.com", "support-lead",
		brokerAt.Add(168*time.Hour))
	issueOnto(t, rig, "noor@example.com", "data-lead", brokerAt.Add(time.Hour))
	redeemed := issueOnto(t, rig, "kai@example.com", "infra-lead",
		brokerAt.Add(168*time.Hour))
	if _, err := redeemAs(t, rig, redeemed, "kai@example.com", redeemed.Secret,
		"infra-lead"); err != nil {
		t.Fatalf("redeem: %v", err)
	}
	cancelled := issueOnto(t, rig, "ida@example.com", "qa-lead",
		brokerAt.Add(168*time.Hour))
	if err := rig.during(func() error {
		_, err := rig.writer.CancelInvitation(t.Context(), cancelled.ID,
			operationKey(), "sent to the wrong address")
		return err
	}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	rig.drain()

	claims, err := reader.SeatClaims(t.Context(), fleetAt(brokerAt.Add(2*time.Hour)))
	if err != nil {
		t.Fatalf("SeatClaims: %v", err)
	}
	got := map[string]iamdomain.SeatBinding{}
	for _, b := range claims.Bindings {
		got[b.Person] = b
	}
	if len(got) != 5 {
		t.Fatalf("read %d bindings, want the five principals still bound — "+
			"three people, the redeemer and a service account: %+v",
			len(claims.Bindings), claims.Bindings)
	}
	page, err := reader.People(t.Context(), iamdomain.PeopleQuery{Limit: iamdomain.MaxPageSize})
	if err != nil {
		t.Fatalf("People: %v", err)
	}
	for _, row := range page.People {
		if row.Seat == "" {
			continue
		}
		if b := got[row.ID]; !reflect.DeepEqual(b, row.Binding()) {
			t.Errorf("person %s: the claims read says %+v, the directory page %+v",
				row.ID, b, row.Binding())
		}
	}
	if got[sarah].Stage != iam.StageActive || got[priya].Stage != iam.StageSuspended {
		t.Errorf("stages read back as %q and %q", got[sarah].Stage, got[priya].Stage)
	}
	if got[release].Kind != iam.KindMachine || got[release].Seat != "release-desk" ||
		got[sarah].Kind != iam.KindPerson {
		t.Errorf("kinds read back as %+v and %+v", got[release], got[sarah])
	}
	if _, bound := got[omar]; !bound || got[omar].Seat != "ops-desk" {
		t.Errorf("the moved person reads %+v, want them on ops-desk", got[omar])
	}

	if len(claims.Invitations) != 1 {
		t.Fatalf("read %d open invitations, want only the one still open: %+v",
			len(claims.Invitations), claims.Invitations)
	}
	inv := claims.Invitations[0]
	listed, err := reader.Invitations(t.Context(), iamdomain.InvitationsQuery{
		Fleet: fleetAt(brokerAt.Add(2 * time.Hour)), Limit: iamdomain.MaxPageSize})
	if err != nil {
		t.Fatalf("Invitations: %v", err)
	}
	if len(listed.Invitations) != 1 || listed.Invitations[0].ID != inv.Invitation {
		t.Fatalf("the invitation listing holds %+v, the claims read %+v — the "+
			"two read one predicate", listed.Invitations, claims.Invitations)
	}
	row := listed.Invitations[0]
	if inv.Invitation != open.ID || inv.Seat != "support-lead" ||
		inv.InvitedBy != row.InvitedBy || inv.Sealed != row.Sealed ||
		!inv.ExpiresAt.Equal(row.ExpiresAt) || !inv.CreatedAt.Equal(row.CreatedAt) {
		t.Errorf("the open invitation reads %+v, the listing %+v", inv, row)
	}
	address, err := rig.sealer.OpenInvitation(inv.Invitation, inv.Sealed)
	if err != nil || address != "lena@example.com" {
		t.Errorf("the claim's address opens as %q (%v), want lena's", address, err)
	}
}

// issueOnto issues one invitation onto a seat the rig's company holds, expiring
// at expires, answering the issue.
func issueOnto(t *testing.T, rig *writeRig, address, seat string,
	expires time.Time) iamdomain.InviteIssued {

	t.Helper()
	var issued iamdomain.InviteIssued
	if err := rig.during(func() error {
		var err error
		issued, err = rig.writer.Invite(t.Context(), iamdomain.InviteMint{
			Email: address, Grants: []iam.Grant{iam.GrantWorklet},
			Seat: rig.vacantSeat(seat), ExpiresAt: fleettime.StoredDeadline(expires),
			OpID: operationKey(), Reason: "onboarding",
		})
		return err
	}); err != nil {
		t.Fatalf("invite %s onto %s: %v", address, seat, err)
	}
	rig.drain()
	return issued
}

// ONE CLAIM PER SEAT: WHOEVER IS BOUND TO IT, AND WHOEVER IS ON THEIR WAY.
//
// Read before removing a human seat and by the seat listing: a suspended
// holder keeps theirs, a removed or moved one does not, an open invitation
// holds its seat.
//
// TWO RESIDUES ANSWER DIFFERENTLY: two rows on a seat are the unknown arm
// (which holds it is unknowable); of two OPEN INVITATIONS the newer answers,
// as refusing would down the listing a week over what this build never writes.
//
// Mutation: answer the first of two rows and the duplicate is a holder; refuse
// two invitations and the second residue is the unknown arm.
func TestClaimsBySeatAnswersOneClaimPerSeat(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)

	sarah := bindNew(t, rig, "sarah.chen", "sarah-chen")
	priya := bindNew(t, rig, "priya.shah", "platform-lead")
	if _, err := rig.writer.SetStage(t.Context(), priya, iam.StageSuspended,
		"op-suspend", "on leave"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	rig.drain()
	omar := bindNew(t, rig, "omar.haddad", "ops-lead")
	if _, err := rig.writer.Remove(t.Context(), omar, "op-remove",
		"left the company"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()
	lena := bindNew(t, rig, "lena.fischer", "support-lead")
	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{
		PersonID: lena, Seat: seatRef(rig.vacantSeat("support-desk")),
		OpID: "op-move", Reason: "moved teams"}); err != nil {
		t.Fatalf("move: %v", err)
	}
	rig.drain()
	invited := issueOnto(t, rig, "noor@example.com", "data-lead",
		brokerAt.Add(168*time.Hour))

	claimsAt := func() (map[string]iamdomain.SeatClaim, error) {
		t.Helper()
		claims, err := reader.SeatClaims(t.Context(), fleetAt(brokerAt))
		if err != nil {
			t.Fatalf("SeatClaims: %v", err)
		}
		return iamdomain.ClaimsBySeat(claims)
	}
	bySeat, err := claimsAt()
	if err != nil {
		t.Fatalf("ClaimsBySeat: %v", err)
	}
	if len(bySeat) != 4 {
		t.Errorf("ClaimsBySeat answers %d seats, want four — a removed holder "+
			"and a seat its holder moved off claim nothing: %+v", len(bySeat), bySeat)
	}
	for seat, want := range map[string]string{
		"sarah-chen": sarah, "platform-lead": priya, "support-desk": lena,
	} {
		if c := bySeat[seat]; c.Holder == nil || c.Holder.Person != want ||
			c.Invitation != nil {
			t.Errorf("seat %s is claimed by %+v, want person %s alone", seat, c, want)
		}
	}
	if c := bySeat["platform-lead"]; c.Holder == nil ||
		c.Holder.Stage != iam.StageSuspended || c.Holder.Login != "priya.shah" {
		t.Errorf("the suspended holder reads %+v", c.Holder)
	}
	if c := bySeat["data-lead"]; c.Holder != nil || c.Invitation == nil ||
		c.Invitation.Invitation != invited.ID {
		t.Errorf("the invited seat is claimed by %+v, want invitation %s",
			c, invited.ID)
	}

	// TWO OPEN INVITATIONS ON ONE SEAT: the newer answers, never the
	// unknown arm.
	older := issueOnto(t, rig, "kai@example.com", "infra-lead",
		brokerAt.Add(168*time.Hour))
	plant(t, rig, `UPDATE iam_invites SET seat_id = 'data-lead',
		created_at = (SELECT created_at - 1000 FROM iam_invites WHERE id = ?)
		WHERE id = ?`, invited.ID, older.ID)
	bySeat, err = claimsAt()
	if err != nil {
		t.Fatalf("two open invitations on one seat answered %v, want the newer", err)
	}
	if c := bySeat["data-lead"]; c.Invitation == nil ||
		c.Invitation.Invitation != invited.ID {
		t.Errorf("two open invitations on one seat answered %+v, want the newer, "+
			"%s", c, invited.ID)
	}

	// TWO ROWS ON ONE SEAT, as a retained record's residue leaves them.
	plant(t, rig, `UPDATE iam_people SET seat_id = 'sarah-chen' WHERE id = ?`, priya)
	if held, err := claimsAt(); !errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("ClaimsBySeat over a seat two rows bind = %+v (%v), want the "+
			"unknown arm", held, err)
	}
}

// plant writes a residue straight into the estate: a state the writer does
// not produce but a retained record or a restore can leave behind.
func plant(t *testing.T, rig *writeRig, query string, args ...any) {
	t.Helper()
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), query, args...)
		return err
	}); err != nil {
		t.Fatalf("plant %q: %v", query, err)
	}
}

// A REMOVAL'S SAY ENDS AT THE NEXT BIND.
//
// Unstamped by Lena's bind, Omar's tombstone would withhold the seat's
// contact identities for ever while she held it.
func TestARemovalsSayEndsAtTheNextBind(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	omar := bindNew(t, rig, "omar.haddad", "ops-lead")
	if _, err := rig.writer.Remove(t.Context(), omar, "op-remove",
		"left the company"); err != nil {
		t.Fatalf("remove omar: %v", err)
	}
	rig.drain()
	assertHolders(t, holdersBySeat(t, reader), map[string]iamdomain.SeatHolder{
		"ops-lead": {Seat: "ops-lead", Person: omar, Removed: true},
	})

	// LENA ARRIVES ON A SEAT OF HER OWN and is moved onto his.
	lena := bindNew(t, rig, "lena.fischer", "lena-desk")
	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: lena, Seat: seatRef("ops-lead"), OpID: "op-bind-lena"}); err != nil {
		t.Fatalf("move lena: %v", err)
	}
	rig.drain()
	assertHolders(t, holdersBySeat(t, reader), map[string]iamdomain.SeatHolder{
		"ops-lead": {Seat: "ops-lead", Person: lena, Stage: iam.StageActive},
	})

	// AND IT STAYS ENDED when she moves off it: the seat goes back to the
	// company, not to Omar's tombstone.
	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: lena, Seat: seatRef("lena-desk"), OpID: "op-move-lena", Reason: "moved teams"}); err != nil {
		t.Fatalf("move lena back: %v", err)
	}
	rig.drain()
	assertHolders(t, holdersBySeat(t, reader), map[string]iamdomain.SeatHolder{
		"lena-desk": {Seat: "lena-desk", Person: lena, Stage: iam.StageActive},
	})
}

// A SEAT THE RUNNING COMPANY DOES NOT HOLD IS A VALUE THE CALLER TYPED, NOT A
// FAULT.
//
// An administrator who mistypes a handle reads this refusal, so it must not
// surface as a 500. A seat an applied revision removed answers as one never
// created: the running company is the only organisation there is.
//
// The control is the bind to a human seat the company holds: it lands.
func TestBindingASeatTheRunningCompanyDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := bindNew(t, rig, "sarah.chen", "sarah-chen")
	rig.seatOnly("departed")
	rig.dropSeat("departed")
	for _, seat := range []string{"no-such-seat", "departed"} {
		_, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: person, Seat: seatRef(seat), OpID: "op-typo-" + seat, Reason: "a typo"})
		if !errors.Is(err, iamdomain.ErrInvalid) {
			t.Errorf("a bind to %s answered %v, want %v", seat, err,
				iamdomain.ErrInvalid)
		}
	}
	if got := rig.column(`SELECT seat_id FROM iam_people WHERE id = ?`,
		person); len(got) != 1 || got[0] != "sarah-chen" {
		t.Errorf("after the refused binds sarah holds %v, want sarah-chen", got)
	}
}

// A WRITER HANDED NO ORGANISATION REFUSES EVERY SEAT BIND AS UNAVAILABLE —
// here a move from the seat a person holds to another.
//
// The check is advisory, but a writer with nothing to ask must neither call
// a real seat a typo nor bind unchecked: unavailable is cleared by a retry on
// a node that runs a company.
//
// The control is the same bind through the rig's own writer, which holds the
// organisation: it lands.
func TestABindWithNoSeatLookupIsUnavailable(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := bindNew(t, rig, "sarah.chen", "sarah-desk")
	rig.seatOnly("sarah-chen")
	deps := rig.nodeDeps
	deps.Seats = nil
	blind, err := iamdomain.NewWriter(deps)
	if err != nil {
		t.Fatalf("build a writer with no organisation: %v", err)
	}
	_, err = blind.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: person, Seat: seatRef("sarah-chen"), OpID: "op-bind-blind"})
	if !errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("a bind through a writer with no organisation answered %v, "+
			"want %v", err, statelog.ErrUnavailable)
	}
	if _, err := rig.writer.SetIdentity(t.Context(), iamdomain.IdentityEdit{PersonID: person, Seat: seatRef("sarah-chen"), OpID: "op-bind-seen"}); err != nil {
		t.Fatalf("the control: a bind through the rig's writer was refused: %v", err)
	}
	rig.drain()
	if got := rig.column(`SELECT seat_id FROM iam_people WHERE id = ?`,
		person); len(got) != 1 || got[0] != "sarah-chen" {
		t.Errorf("after the control sarah holds %v, want sarah-chen", got)
	}
}

// A SEAT BINDING CARRIES ITS HOLDER'S SEALED NAME.
//
// The seat listing shows every holder to everybody; shown by login, it would
// disclose sign-in names. So the binding carries the DISPLAY name, sealed as
// the row seals it, for the surface to open; a row with no name carries none.
//
// Mutation: drop the column from the claims read and the name never opens.
func TestASeatBindingCarriesTheHoldersSealedName(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Sarah Chen", Email: "sarah@example.com", Login: "sarah.chen",
		Seat: rig.vacantSeat("sarah-chen"), LinkExpiresAt: firstLinkDeadline,
		OpID: operationKey(), Reason: "a hire",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	machine := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: machine, Kind: iam.KindMachine, Stage: iam.StageActive,
		Login: "svc:release", Seat: rig.vacantSeat("release-desk"),
		OpID: operationKey(), Reason: "the pipeline",
	}); err != nil {
		t.Fatalf("enrol the pipeline: %v", err)
	}
	rig.drain()
	claims, err := rig.reader(t).SeatClaims(t.Context(), fleetAt(brokerAt))
	if err != nil {
		t.Fatalf("SeatClaims: %v", err)
	}
	named := map[string][]byte{}
	for _, b := range claims.Bindings {
		named[b.Person] = b.NameSealed
	}
	sealed, ok := named[person]
	if !ok || len(sealed) == 0 {
		t.Fatalf("the person's binding carries no sealed name: %v", claims.Bindings)
	}
	if opened, err := rig.sealer.Open(person, iamdomain.FieldName,
		string(sealed)); err != nil || opened != "Sarah Chen" {
		t.Errorf("the binding's name opens to %q (%v), want the holder's", opened, err)
	}
	// A principal with no name carries the column as sealed, so the listing
	// opens every row one way, and it opens to nothing.
	if opened, err := rig.sealer.Open(machine, iamdomain.FieldName,
		string(named[machine])); err != nil || opened != "" {
		t.Errorf("a principal with no name opens to %q (%v), want nothing", opened, err)
	}
}
