package iamdomain_test

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE WIDEST PAGE OF PEOPLE, INVITATIONS OR THE TRAIL FITS ONE ANSWER, so a page
// is cut short of its limit only by a row nothing here can write, and one
// person's credentials always cross whole. Every text is what JSON writes
// widest, a byte as six, where the value's own rule lets it be.
//
// Mutation: raise MaxHistoryPage to 2000 and the trail's page passes the answer.
func TestTheWidestPagesFitOneAnswer(t *testing.T) {
	t.Parallel()
	id := "0197f000-0000-7000-8000-000000000001"
	now := time.Date(2026, 12, 26, 23, 59, 59, 999_000_000, time.UTC)
	login := strings.Repeat("a", iam.MaxLogin)
	wide := func(n int) string { return strings.Repeat("<", n) }
	digest := strings.Repeat("a", 64)
	// An envelope: its version and key id, then the nonce, value and tag in
	// base64.
	sealed := func(n int) string { return "enc:v1:" + digest + ":" + strings.Repeat("a", (n+28)*4/3+3) }

	for name, tc := range map[string]struct {
		row         any
		rows, bound int
	}{
		"people": {rows: iamdomain.MaxPageSize, bound: statelog.AnswerBytes,
			row: iamdomain.PersonRow{ID: id, Kind: iam.KindMachine, Stage: iam.StageSuspended,
				Login: login, NameSealed: []byte(sealed(iamdomain.MaxName)),
				EmailSealed: []byte(sealed(iamdomain.MaxAddress)), Seat: login, IssuerLinked: true,
				Grants: iam.AllGrants, Epoch: 1 << 62, CreatedAt: now, UpdatedAt: now, Version: 1 << 62}},
		"invitations": {rows: iamdomain.MaxPageSize, bound: statelog.AnswerBytes,
			row: iamdomain.InvitationRow{ID: id, Blind: digest, Sealed: sealed(iamdomain.MaxAddress),
				InvitedBy: login, Grants: iam.AllGrants, CreatedAt: now, ExpiresAt: fleettime.StoredDeadline(now),
				RedeemedAt: now, Person: id, Seat: login}},
		"the trail": {rows: iamdomain.MaxHistoryPage, bound: statelog.AnswerBytes,
			row: iamdomain.HistoryRow{ID: id, ObjectKind: "credential", ObjectID: digest,
				PersonID: id, Login: login, Op: iamdomain.OpInvalidate, Actor: login, ActorKind: iam.KindMachine,
				OperatorID: login, Reason: wide(iamdomain.MaxReason), Summary: wide(iamdomain.MaxReason),
				At: now, Version: 1 << 62}},
		// Two KiB a row is what the estate's operation caps them at.
		"one person's credentials": {rows: iamdomain.MaxHeldCredentials, bound: iamdomain.MaxHeldCredentials * 2 << 10,
			row: iamdomain.CredentialRow{ID: id, PersonID: id, Method: iamdomain.MethodToken,
				CreatedAt: now, ExpiresAt: fleettime.StoredDeadline(now), RevokedAt: now,
				Label: wide(iamdomain.MaxTokenLabel), Grants: iam.AllGrants, Superseded: true, SealedUnder: digest}},
	} {
		raw, err := json.Marshal(tc.row)
		if err != nil {
			t.Fatal(err)
		}
		if got := (len(raw) + 1) * tc.rows; got > tc.bound {
			t.Errorf("%s: %d rows of %d bytes take %d, over the %d one answer holds", name, tc.rows,
				len(raw), got, tc.bound)
		}
	}
}

// walked is every row of a list read a page at a time under an answer of one
// byte, which holds one row, and the pages it took.
func walked[T, C any](t *testing.T, read func(C) ([]T, C, bool)) (rows []T, pages int) {
	t.Helper()
	var at C
	for pages < 100 {
		page, next, more := read(at)
		if len(page) != 1 {
			t.Fatalf("a page of one byte holds %d rows, want the one that always crosses", len(page))
		}
		rows, pages = append(rows, page...), pages+1
		if !more {
			return rows, pages
		}
		at = next
	}
	t.Fatal("the list has no end")
	return nil, 0
}

// A LIST CUT TO AN ANSWER'S BYTES IS THE WHOLE LIST IN MORE PAGES: each page
// carries at least a row and the cursor that goes on from its last, so a reader
// that follows the cursor holds every row once and in order. What is never paged
// is refused past the bytes, and a list read here for this node's own use is
// whole.
//
// Mutations: drop the cursor of a page its bytes cut; answer seat claims with a seat
// left out; page the sessions by
// created_at alone, and one of two opened in one millisecond is skipped.
func TestAListCutToAnAnswersBytesIsTheWholeList(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	sarah := bindNewWith(t, rig, "sarah.chen", "sarah-chen", []iam.Grant{iam.GrantWorklet})
	bindNewWith(t, rig, "priya.shah", "platform-lead", []iam.Grant{iam.GrantAdmin})
	rig.credentialsOf(sarah, "password-1", "token-1", "token-2")
	for range 3 {
		rig.openSession(sarah, brokerAt.Add(time.Hour))
	}
	// OPENED IN ONE MILLISECOND, which the log's clock leaves to chance.
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE iam_sessions SET created_at = ?`, brokerAt.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// ONLY BOUND SEATS so far: a list past the bytes at its first half is refused too.
	rig.drain()
	if claims, err := rig.reader(t).SeatClaimsHeld(statelog.WithAnswerBytes(t.Context(), 1), fleetAt(brokerAt)); err == nil {
		t.Errorf("bound seats past an answer's bytes were answered as %+v, not refused", claims)
	}
	for _, seat := range []string{"first-seat", "second-seat"} {
		if _, err := inviteFor(t, rig, seat+"@example.com", rig.vacantSeat(seat)); err != nil {
			t.Fatal(err)
		}
	}
	rig.drain()
	reader, ctx := rig.reader(t), t.Context()
	narrow := statelog.WithAnswerBytes(ctx, 1)
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	same := func(what string, got, want any, rows int) {
		t.Helper()
		if rows < 2 || !reflect.DeepEqual(got, want) {
			t.Errorf("%s in %d pages is\n%+v\nwant\n%+v", what, rows, got, want)
		}
	}

	people, err := reader.People(ctx, iamdomain.PeopleQuery{})
	fatal(err)
	gotPeople, n := walked(t, func(after string) ([]iamdomain.PersonRow, string, bool) {
		page, err := reader.People(narrow, iamdomain.PeopleQuery{After: after})
		fatal(err)
		return page.People, page.Next, page.Next != ""
	})
	same("the directory", gotPeople, people.People, n)

	holdings, err := reader.Holdings(ctx, "")
	fatal(err)
	gotHoldings, n := walked(t, func(after string) ([]iamdomain.PersonHolding, string, bool) {
		page, err := reader.Holdings(narrow, after)
		fatal(err)
		return page.People, page.Next, page.Next != ""
	})
	same("the directory with what each holds", gotHoldings, holdings.People, n)
	// ROOM FOR EVERY PERSON and not for what they hold beside them.
	room := statelog.WithAnswerBytes(ctx, encodedSize(t, people.People))
	if page, err := reader.People(room, iamdomain.PeopleQuery{}); err != nil || page.Next != "" {
		t.Fatalf("the directory has not the room it takes: %+v (%v)", page, err)
	}
	gotHoldings, n = walked(t, func(after string) ([]iamdomain.PersonHolding, string, bool) {
		page, err := reader.Holdings(room, after)
		fatal(err)
		return page.People, page.Next, page.Next != ""
	})
	same("the directory cut by what each holds", gotHoldings, holdings.People, n)
	for i, held := range holdings.People {
		credentials, err := reader.Credentials(ctx, held.Person.ID)
		fatal(err)
		if !reflect.DeepEqual(held.Person, people.People[i]) || !reflect.DeepEqual(held.Credentials, credentials) {
			t.Errorf("%s is held as %+v, want their own row and credentials %+v", held.Person.Login, held, credentials)
		}
	}

	sessions, err := reader.Sessions(ctx, sarah)
	fatal(err)
	gotSessions, n := walked(t, func(after iamdomain.SessionCursor) ([]iamdomain.SessionRecord, iamdomain.SessionCursor, bool) {
		part, next, err := reader.SessionsHeld(narrow, sarah, after)
		fatal(err)
		return part, next, next.Lineage != ""
	})
	same("one person's sessions", gotSessions, sessions, n)
	if len(sessions) != 3 || !sessions[0].CreatedAt.Equal(sessions[2].CreatedAt) {
		t.Errorf("the sessions are %+v, want three opened in one millisecond", sessions)
	}

	every := iamdomain.InvitationsQuery{All: true, Fleet: fleetAt(brokerAt)}
	invitations, err := reader.Invitations(ctx, every)
	fatal(err)
	gotInvitations, n := walked(t, func(after string) ([]iamdomain.InvitationRow, string, bool) {
		q := every
		q.After = after
		page, err := reader.Invitations(narrow, q)
		fatal(err)
		return page.Invitations, page.Next, page.Next != ""
	})
	same("the invitations", gotInvitations, invitations.Invitations, n)

	trail, err := reader.History(ctx, iamdomain.HistoryQuery{})
	fatal(err)
	gotTrail, n := walked(t, func(before uint64) ([]iamdomain.HistoryRow, uint64, bool) {
		page, err := reader.History(narrow, iamdomain.HistoryQuery{Before: before})
		fatal(err)
		return page.Entries, page.Next, page.Next != 0
	})
	same("the trail", gotTrail, trail.Entries, n)

	claims, err := reader.SeatClaims(narrow, every.Fleet)
	if err != nil || len(claims.Bindings) != 2 {
		t.Errorf("this node's own seat claims = %+v, %v, want both", claims, err)
	}
	// ROOM FOR THE BOUND SEATS and not for the invited ones after them.
	room = statelog.WithAnswerBytes(ctx, encodedSize(t, claims.Bindings))
	if claims, err := reader.SeatClaimsHeld(room, every.Fleet); err == nil {
		t.Errorf("seat claims past an answer's bytes were answered as %+v, not refused", claims)
	}
}

// encodedSize is what rows take of an answer, each counted with what separates them.
func encodedSize[T any](t *testing.T, rows []T) int {
	t.Helper()
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return len(encoded) + len(rows)
}
