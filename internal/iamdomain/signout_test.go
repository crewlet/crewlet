package iamdomain_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE SESSIONS A BACK-CHANNEL LOGOUT ENDS are read off the applied rows: the
// ones opened under the issuer's session it names, any person's or the named
// person's alone, or every live one of the named person; never a closed one;
// and only by a node whose rows hold the identity log's end, so a session
// whose start it has not applied is never left out unknowingly. Mutation:
// leave the issuer session out of the row the applier writes, or the vouch
// out of the read, and a case goes red.
func TestTheSessionsALogoutEndsAreReadAtTheLogsEnd(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	open := func(under string) string {
		t.Helper()
		lineage := uuid.Must(uuid.NewV7()).String()
		if err := rig.draining(func() error {
			_, err := rig.writer.OpenSession(t.Context(), iamdomain.SessionStart{
				Lineage: lineage, Person: person, IssuerSession: under, Proof: rig.proved(person),
				AbsoluteExpiresAt: fleettime.StoredDeadline(time.Now().UTC().Add(time.Hour)),
				OpID:              "session:" + lineage,
			})
			return err
		}); err != nil {
			t.Fatalf("open: %v", err)
		}
		rig.drain()
		return lineage
	}
	underIssuer, byPassword := open("issuer-session-a"), open("")
	ask := func(person, under string) []string {
		t.Helper()
		end, err := rig.end(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		listed, vouched, err := rig.reader(t).SessionsToSignOut(t.Context(), person, under,
			fleetAt(time.Now()), end)
		if err != nil || !vouched {
			t.Fatalf("read (%q, %q): vouched %v, %v", person, under, vouched, err)
		}
		var lineages []string
		for _, s := range listed {
			lineages = append(lineages, s.Lineage)
		}
		slices.Sort(lineages)
		return lineages
	}
	both := []string{underIssuer, byPassword}
	slices.Sort(both)
	for _, c := range []struct {
		name, person, under string
		want                []string
	}{
		{"the issuer's session", "", "issuer-session-a", []string{underIssuer}},
		{"the issuer's session, held by its person", person, "issuer-session-a", []string{underIssuer}},
		{"the issuer's session, named with somebody else", uuid.NewString(), "issuer-session-a", nil},
		{"another issuer session", "", "issuer-session-b", nil},
		{"every session of the person", person, "", both},
	} {
		if got := ask(c.person, c.under); !slices.Equal(got, c.want) {
			t.Errorf("%s: listed %v, want %v", c.name, got, c.want)
		}
	}

	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, vouched, err := rig.reader(t).SessionsToSignOut(t.Context(), person, "",
		fleetAt(time.Now()), end+1); err != nil || vouched {
		t.Errorf("a node behind the log's end vouched %v (%v), want false", vouched, err)
	}

	// A SIGN-IN SINCE THE LOGOUT ARRIVED LIVES: read at the end the logout
	// arrived at, the person's sessions are those started by then.
	since := open("")
	listed, vouched, err := rig.reader(t).SessionsToSignOut(t.Context(), person, "",
		fleetAt(time.Now()), end)
	if err != nil || !vouched {
		t.Fatalf("read at the logout's end: vouched %v, %v", vouched, err)
	}
	if slices.ContainsFunc(listed, func(s iamdomain.SessionRecord) bool { return s.Lineage == since }) ||
		len(listed) != 2 {
		t.Errorf("at the logout's end listed %+v, want the two started by then and not %s", listed, since)
	}

	if err := rig.draining(func() error {
		_, err := rig.writer.CloseSession(t.Context(), underIssuer, person, "signed out at the issuer",
			"close:"+underIssuer)
		return err
	}); err != nil {
		t.Fatalf("close: %v", err)
	}
	rig.drain()
	if got := ask("", "issuer-session-a"); len(got) != 0 {
		t.Errorf("a closed session is still listed: %v", got)
	}
}

// A PERSON'S SESSIONS FROM BEFORE A REANCHOR ARE STILL THEIRS TO END: the
// reanchor restarts the log's sequence, so a start's sequence may exceed the
// new log's end though it came first. Compared as whole positions, every one
// is listed. Mutation: compare sequences alone and the person's sessions from
// before the reanchor escape every logout of their subject.
func TestALogoutEndsSessionsFromBeforeAReanchor(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	var lineages []string
	for range 2 {
		lineage := uuid.Must(uuid.NewV7()).String()
		if err := rig.draining(func() error {
			_, err := rig.writer.OpenSession(t.Context(), iamdomain.SessionStart{
				Lineage: lineage, Person: person, Proof: rig.proved(person),
				AbsoluteExpiresAt: fleettime.StoredDeadline(time.Now().UTC().Add(time.Hour)),
				OpID:              "session:" + lineage,
			})
			return err
		}); err != nil {
			t.Fatalf("open: %v", err)
		}
		rig.drain()
		lineages = append(lineages, lineage)
	}
	// THE REANCHOR, as these rows see it: the next generation, its log one
	// record long.
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor
			SET generation = generation + 1, seq = 1 WHERE stream = ?`, iamdomain.Domain{}.Stream().Name)
		return err
	}); err != nil {
		t.Fatalf("reanchor the cursor: %v", err)
	}
	listed, vouched, err := rig.reader(t).SessionsToSignOut(t.Context(), person, "", fleetAt(time.Now()), 1)
	if err != nil || !vouched {
		t.Fatalf("read after the reanchor: vouched %v, %v", vouched, err)
	}
	var got []string
	for _, s := range listed {
		got = append(got, s.Lineage)
	}
	slices.Sort(got)
	slices.Sort(lineages)
	if !slices.Equal(got, lineages) {
		t.Errorf("after the reanchor listed %v, want the person's sessions from before it, %v", got, lineages)
	}
}

// A SESSION IS CLOSED ONCE: of two closes racing for one session, one lands
// and the other is refused as [iamdomain.ErrSessionEnded], publishing nothing,
// as is a close of a session that ended earlier. So whatever ended it is the
// one that announces the ending; two logouts naming one session each closed it
// and each announced it.
//
// Mutation: decide a close without reading the row's end, and both land.
func TestASessionIsClosedOnce(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	lineage := rig.openSession(person, time.Now().UTC().Add(time.Hour))
	before, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	closes := make([]error, 2)
	if err := rig.during(func() error {
		var wg sync.WaitGroup
		for i := range closes {
			wg.Go(func() {
				_, closes[i] = rig.writer.CloseSession(t.Context(), lineage, person, "signed out",
					statelog.NewOpID(time.Now(), "close"))
			})
		}
		wg.Wait()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	landed, ended := 0, 0
	for _, err := range closes {
		switch {
		case err == nil:
			landed++
		case errors.Is(err, iamdomain.ErrSessionEnded):
			ended++
		default:
			t.Fatalf("a close failed: %v", err)
		}
	}
	if landed != 1 || ended != 1 {
		t.Fatalf("of two closes racing for one session %d landed and %d were refused as ended (%v), want one each",
			landed, ended, closes)
	}
	var later error
	if err := rig.during(func() error {
		_, later = rig.writer.CloseSession(t.Context(), lineage, person, "signed out at the issuer",
			statelog.NewOpID(time.Now(), "close"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(later, iamdomain.ErrSessionEnded) {
		t.Errorf("a close of a session that ended earlier answered %v, want ErrSessionEnded", later)
	}
	if after, err := rig.end(t.Context()); err != nil || after != before+1 {
		t.Errorf("three closes of one session left the log at %d (%v), want one record past %d", after, err, before)
	}
}

// A SESSION SIGNED OUT ON THE LOG IS NOT CLOSED ON ROWS THAT DON'T HOLD IT YET: the
// close a replacement begins with is decided while the sign-out is on its way here,
// and is refused as ended, so nothing replaces a session its person signed out of.
//
// Mutation: publish a close without arbitrating it on the session.
func TestAReplacedSessionSignedOutMeanwhileIsNotClosedAgain(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	lineage := rig.openSession(person, time.Now().UTC().Add(time.Hour))
	asked := 0
	meanwhile := func(ctx context.Context, _ *iamdomain.Reader) error {
		if asked++; asked > 1 {
			return nil
		}
		_, err := rig.writer.CloseSession(ctx, lineage, person, "signed out", operationKey())
		return err
	}
	err := rig.during(func() error {
		_, err := rig.writer.Judged(rig.reader(t), meanwhile).CloseSession(t.Context(), lineage, person,
			"replaced after confirming it's them", operationKey())
		return err
	})
	if !errors.Is(err, iamdomain.ErrSessionEnded) || asked != 2 {
		t.Errorf("the close = %v after %d snapshots, want it refused as ended on the second", err, asked)
	}
}

// A LOGOUT ENDS A SESSION ANOTHER NODE STILL HONOURS: a session whose deadline
// another node stamped is left off the list only once it has passed at the
// earliest the fleet's time can be, so a node measured forty minutes ahead,
// within two seconds, still ends one its own clock calls long over.
//
// Mutation: bound the list at the latest the fleet's time can be, or at the
// node's own clock, and the session outlives the logout on a node that judges
// it live.
func TestALogoutEndsASessionAnotherNodeStillHonours(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	lineage := uuid.Must(uuid.NewV7()).String()
	if err := rig.draining(func() error {
		_, err := rig.writer.OpenSession(t.Context(), iamdomain.SessionStart{
			Lineage: lineage, Person: person, AbsoluteExpiresAt: fleettime.StoredDeadline(deadline),
			OpID: "session:" + lineage, Proof: rig.proved(person),
		})
		return err
	}); err != nil {
		t.Fatalf("open: %v", err)
	}
	rig.drain()
	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const ahead, within = 40 * time.Minute, 2 * time.Second
	listed := func(fleet time.Time) bool {
		t.Helper()
		clock := fleettime.New(func() time.Time { return fleet.Add(ahead) },
			func() (time.Duration, time.Duration, bool) { return ahead, within, true })
		got, vouched, err := rig.reader(t).SessionsToSignOut(t.Context(), person, "", clock, end)
		if err != nil || !vouched {
			t.Fatalf("read: vouched %v, %v", vouched, err)
		}
		return slices.ContainsFunc(got, func(s iamdomain.SessionRecord) bool { return s.Lineage == lineage })
	}
	if !listed(deadline.Add(within - time.Second)) {
		t.Errorf("a second short of its deadline at the fleet's earliest time, the session was left running")
	}
	if listed(deadline.Add(within)) {
		t.Errorf("past its deadline at the fleet's earliest time, the session was still listed")
	}
}
