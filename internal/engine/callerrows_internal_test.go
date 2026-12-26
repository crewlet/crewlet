package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ownRows is this node's own identity copy: a directory, and what it was asked
// to wait for.
type ownRows struct {
	tokenDirectory
	awaited []uint64
}

func (o *ownRows) AwaitApplied(_ context.Context, position uint64) error {
	o.awaited = append(o.awaited, position)
	return nil
}

const (
	callerLineage = "018f3a9c-0000-7000-8000-00000000b0b0"
	callerPerson  = "018f3a9c-0000-7000-8000-0000000000aa"
)

// identityLogMade is when the identity log these cases' rows are on was made.
var identityLogMade = time.Unix(1000, 0).UTC()

// rowsAt is dir with its rows current through seq of that log.
func rowsAt(seq uint64, dir tokenDirectory) tokenDirectory {
	dir.through = iamdomain.Through{KeyedTo: identityLogMade,
		At: statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Seq: seq}}
	return dir
}

// liveCaller is a session a request is served on, as rows applied through at
// hold it; overCaller is the same session after a sign-out.
func liveCaller(at uint64) session.Identity {
	return session.Identity{Applied: at, Generation: 1,
		Session: session.LineageRow{Found: true, Epoch: 2},
		Person: session.PersonRow{Found: true, Epoch: 2, Stage: iam.StageActive,
			Login: "sarah.chen", Seat: "platform-lead"}}
}

func overCaller(at uint64) session.Identity {
	i := liveCaller(at)
	i.Session.Ended = true
	return i
}

// answering is a directory answering every session with identity, current
// through the position it states.
func answering(identity session.Identity) tokenDirectory {
	return rowsAt(identity.Applied, tokenDirectory{
		session: func(string, string) session.Identity { return identity }})
}

// callerRowOf is the row the session table puts the caller on over rows.
func callerRowOf(t *testing.T, rows callerRows) session.Row {
	t.Helper()
	identity, err := rows.session(t.Context(), callerLineage, callerPerson)
	return session.StandingByName(uuid.MustParse(callerLineage), callerPerson, identity, err).Row
}

// A NODE WHOSE IDENTITY COPY IS OUT CHECKS A SESSION AGAINST A DATA NODE'S ROWS,
// and decides on them as it would on its own: a live session is served, one
// signed out elsewhere is over, and rows the answering node cannot vouch for are
// unknown. While the copy is in service no peer is asked.
//
// A peer whose rows are not known to hold what this node's did is not used: one
// behind it, one on another log whatever its number, and any at all where this
// copy cannot name its position. So a sign-out this node has honoured holds.
// Mutations: ask with a zero position in throughPeer and the three are served;
// ask a peer whether or not the copy is out and "in service" reads its rows.
func TestACopyOutOfServiceChecksASessionThroughAPeer(t *testing.T) {
	t.Parallel()
	broken := rowsAt(40, tokenDirectory{err: errors.New("the replicated estate is not open")})
	lagging := liveCaller(50)
	lagging.Lag = statelog.StallGrace + time.Second
	otherLog := answering(liveCaller(900))
	otherLog.through.KeyedTo = identityLogMade.Add(time.Hour)
	unknown := answering(overCaller(40))
	unknown.through = iamdomain.Through{}
	for name, tc := range map[string]struct {
		own, peer tokenDirectory
		inService bool
		want      session.Row
	}{
		"a live session":                         {own: broken, peer: answering(liveCaller(50)), want: session.RowValid},
		"a session signed out elsewhere":         {own: answering(liveCaller(40)), peer: answering(overCaller(50)), want: session.RowEnded},
		"a peer that cannot vouch":               {own: answering(liveCaller(40)), peer: answering(lagging), want: session.RowStalled},
		"a peer behind this node's rows":         {own: answering(overCaller(40)), peer: answering(liveCaller(39)), want: session.RowEnded},
		"a peer on another log":                  {own: answering(overCaller(40)), peer: otherLog, want: session.RowEnded},
		"a copy that can't name its position":    {own: unknown, peer: answering(liveCaller(50)), want: session.RowEnded},
		"in service, whatever a peer answers":    {own: answering(liveCaller(40)), peer: answering(overCaller(50)), inService: true, want: session.RowValid},
		"in service, and a read that fails":      {own: broken, peer: answering(liveCaller(50)), inService: true, want: session.RowStalled},
		"a session a sound peer does not hold":   {own: broken, peer: answering(session.Identity{Applied: 50, Generation: 1}), want: session.RowGone},
		"a copy that had applied nothing at all": {own: rowsAt(0, tokenDirectory{err: errors.New("shut")}), peer: answering(liveCaller(50)), want: session.RowValid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				served.set(tc.peer)
				rows := callerRows{own: &ownRows{tokenDirectory: tc.own},
					peers: statelessWithDirectory(t, served).router}
				if tc.inService {
					rows.peers = nil
				}
				if got := callerRowOf(t, rows); got != tc.want {
					t.Errorf("the session is on row %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// WITH NO PEER ANSWERING, EVERY CELL OF THE SESSION TABLE IS WHAT THIS NODE'S
// OWN ROWS SAY TODAY, so this path lets nobody in and one record a single data
// node cannot read signs nobody out. The one difference is a row the copy does
// not hold: UNKNOWN (503), never gone (401), since the copy is out because its
// rows may be short. Mutation: drop Unproven in callerRows.session and every
// "gone" cell signs its holder out.
func TestWithNoPeerEveryCellOfTheSessionTableIsTheOwnRows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		bearer := session.Bearer{Lineage: uuid.MustParse(callerLineage), Person: callerPerson,
			Epoch: 2, Generation: 1, StartPosition: 40}
		sessions := map[string]session.LineageRow{"absent": {}, "live": {Found: true, Epoch: 2},
			"ended": {Found: true, Epoch: 2, Ended: true}, "of another epoch": {Found: true, Epoch: 1}}
		person := func(epoch uint64, stage iam.Stage) session.PersonRow {
			return session.PersonRow{Found: true, Epoch: epoch, Stage: stage, Login: "sarah.chen"}
		}
		people := map[string]session.PersonRow{"absent": {}, "active": person(2, iam.StageActive),
			"suspended": person(2, iam.StageSuspended), "signed out everywhere": person(3, iam.StageActive)}
		vouches := map[string]iamdomain.Vouch{"vouched for": {}, "lagging": {Lag: statelog.StallGrace + time.Second},
			"deferred": {Deferred: true}}

		own := &ownRows{}
		rows := callerRows{own: own, peers: statelessWithDirectory(t, &directoryCopy{}).router}
		gone := 0
		for sessionIs, row := range sessions {
			for personIs, holder := range people {
				for vouchIs, vouch := range vouches {
					for _, generation := range []uint64{1, 2} {
						for _, applied := range []uint64{39, 41} {
							identity := session.Identity{Applied: applied, Lag: vouch.Lag, Deferred: vouch.Deferred,
								Generation: generation, Session: row, Person: holder}
							own.tokenDirectory = answering(identity)
							today := session.Standing(bearer, identity, nil).Row
							got, err := rows.session(t.Context(), callerLineage, callerPerson)
							now := session.Standing(bearer, got, err).Row
							want := today
							if today == session.RowGone {
								want, gone = session.RowStalled, gone+1
							}
							if now != want {
								t.Errorf("session %s, person %s, %s, generation %d, applied %d: row %q, want %q (today's %q)",
									sessionIs, personIs, vouchIs, generation, applied, now, want, today)
							}
						}
					}
				}
			}
		}
		if gone == 0 {
			t.Error("no cell held a missing row, so nothing here tells unknown from gone")
		}

		own.tokenDirectory = rowsAt(40, tokenDirectory{err: errors.New("shut")})
		if got := callerRowOf(t, rows); got != session.RowStalled {
			t.Errorf("rows that cannot be read put the session on %q, want %q", got, session.RowStalled)
		}
	})
}

// A MACHINE TOKEN AND A TIER A TOKEN'S SEAT ARE CHECKED THE SAME WAY while the
// copy is out: through a peer whose rows hold what this node's did, and with
// none from this node's own, where every verdict is today's but for a token or
// an owner they do not hold, an error (503), and where an unbound token still
// acts as itself, which is how a break-glass token reaches the node it came to
// fix. Mutation: return the absent row in callerRows.machineToken, and a token
// the copy lacks is refused as "no such token".
func TestACopyOutOfServiceChecksTokensThroughAPeer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		presented := credential.Token{ID: routedTokenID, Position: 40, Secret: routedTokenSecret}
		clock := fleettime.New(func() time.Time { return routedNow }, nil)
		check := func(row credential.TokenRow) credential.TokenAnswer {
			return credential.CheckToken(presented, row, clock, statelog.StallGrace).Answer
		}
		served := &directoryCopy{}
		router := statelessWithDirectory(t, served).router
		own := func(at uint64, dir tokenDirectory) callerRows {
			return callerRows{own: &ownRows{tokenDirectory: rowsAt(at, dir)}, peers: router}
		}
		shut := tokenDirectory{err: errors.New("shut")}

		served.set(rowsAt(50, tokenDirectory{token: routedToken(), bound: boundMachine()}))
		row, err := own(45, shut).machineToken(t.Context(), presented)
		if err != nil || check(row) != credential.TokenValid {
			t.Errorf("a good token through a peer checked %s (%v), want valid", check(row), err)
		}
		bound, err := boundRowOf(t.Context(), own(45, shut), "token:ops")
		if err != nil || bound.Seat != "platform-lead" {
			t.Errorf("a bound token through a peer = (%+v, %v), want its seat", bound, err)
		}
		if row, err := own(60, shut).machineToken(t.Context(), presented); err == nil {
			t.Errorf("a token's row from before this node's position was used: %+v", row)
		}
		if bound, err := boundRowOf(t.Context(), own(60, shut), "token:ops"); err == nil {
			t.Errorf("a binding from before this node's position was used: %+v", bound)
		}

		served.set(nil)
		for name, change := range map[string]func(*credential.TokenRow){
			"a good token":            func(*credential.TokenRow) {},
			"a revoked one":           func(r *credential.TokenRow) { r.RevokedAt = routedNow.Add(-time.Hour) },
			"an owner suspended":      func(r *credential.TokenRow) { r.Owner.Stage = iam.StageSuspended },
			"an owner signed out":     func(r *credential.TokenRow) { r.Owner.Epoch++ },
			"rows past the grace":     func(r *credential.TokenRow) { r.Lag = statelog.StallGrace + time.Second },
			"a record it can't read":  func(r *credential.TokenRow) { r.Deferred = true },
			"every token invalidated": func(r *credential.TokenRow) { r.FleetGeneration = r.Generation + 1 },
		} {
			today := routedToken()
			change(&today)
			row, err := own(50, tokenDirectory{token: today}).machineToken(t.Context(), presented)
			if err != nil || check(row) != check(today) {
				t.Errorf("%s with no peer checked %s (%v), want today's %s", name, check(row), err, check(today))
			}
		}
		orphan := routedToken()
		orphan.Owner = credential.TokenOwner{}
		other := presented
		other.ID = "018f3a9c-0000-7000-8000-0000000000f2"
		if row, err := own(50, tokenDirectory{token: routedToken()}).machineToken(t.Context(), other); !errors.Is(err, errAbsentWhileOut) {
			t.Errorf("a token the copy lacks = (%+v, %v), want %v", row, err, errAbsentWhileOut)
		}
		if row, err := own(50, tokenDirectory{token: orphan}).machineToken(t.Context(), presented); !errors.Is(err, errAbsentWhileOut) {
			t.Errorf("a token whose owner the copy lacks = (%+v, %v), want %v", row, err, errAbsentWhileOut)
		}
		if bound, err := boundRowOf(t.Context(), own(50, tokenDirectory{}), "token:ops"); err != nil || bound.Found {
			t.Errorf("an unbound token = (%+v, %v), want it to act as itself", bound, err)
		}
	})
}

// A SESSION HELD BY ITS NAME ALONE is asked for the same way, so a view ticket
// and an assistant grant are not refused beside a page that is served: a peer's
// answer stands only where that node vouches for it; with none, this node's own
// rows answer however old, since a named sign-out ends a session on them too,
// and a session they do not hold is unknown, never over. Mutations: drop the
// vouch in callerRows.standing and the lagging peer's word is used; refuse old
// rows here and a named sign-out is refused with them.
func TestACopyOutOfServiceAsksAPeerWhoseANamedSessionIs(t *testing.T) {
	t.Parallel()
	held := iamdomain.HeldSession{Owner: callerPerson,
		ExpiresAt: fleettime.StoredDeadline(routedNow.Add(time.Hour))}
	over, lagging, older, deferred := held, held, held, held
	over.EndedAt = routedNow
	lagging.Vouch.Lag = statelog.StallGrace + time.Second
	older.Vouch.Lag = lagging.Vouch.Lag + time.Second
	deferred.Vouch.Deferred = true
	clock := fleettime.New(func() time.Time { return routedNow }, nil)
	standing := func(h iamdomain.HeldSession) tokenDirectory {
		return rowsAt(50, tokenDirectory{standing: h})
	}
	broken := rowsAt(40, tokenDirectory{err: errors.New("shut")})
	for name, tc := range map[string]struct {
		own, peer tokenDirectory
		noPeer    bool
		live      bool
		fails     bool
	}{
		"held by a peer":                           {own: broken, peer: standing(held), live: true},
		"ended, a peer says":                       {own: standing(held), peer: standing(over)},
		"nobody's, a peer says":                    {own: broken, peer: standing(iamdomain.HeldSession{})},
		"a lagging peer, and no rows here":         {own: broken, peer: standing(lagging), fails: true},
		"a peer with an unread record, no rows":    {own: broken, peer: standing(deferred), fails: true},
		"no peer, held here":                       {own: standing(held), noPeer: true, live: true},
		"a lagging peer, held here, as far behind": {own: standing(older), peer: standing(lagging), live: true},
		"no peer, ended here":                      {own: standing(over), noPeer: true},
		"no peer, not held here":                   {own: standing(iamdomain.HeldSession{}), noPeer: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				if !tc.noPeer {
					served.set(tc.peer)
				}
				rows := callerRows{own: &ownRows{tokenDirectory: tc.own},
					peers: statelessWithDirectory(t, served).router}
				got, err := rows.standing(t.Context(), callerLineage, 50)
				if (err != nil) != tc.fails || got.Live(clock) != tc.live {
					t.Errorf("the session is live = %v (%v), want %v, failing = %v", got.Live(clock), err,
						tc.live, tc.fails)
				}
				if own := tc.own.standing.Vouch; tc.live && !tc.fails && got.Owner == tc.own.standing.Owner && got.Vouch != own {
					t.Errorf("this node's own rows are answered with %+v, want their own vouch %+v", got.Vouch, own)
				}
			})
		})
	}
}

// ONLY A COPY JUDGED OUT OF SERVICE IS READ PAST, and it is read again the
// moment a verdict finds it sound: a copy nobody has judged and one whose other
// domain is wrong are this node's rows. Mutation: ask the seat copy's verdict in
// Engine.callerRows and the tracker's fault sends every request to a peer.
func TestAPeerIsAskedOnlyWhileTheIdentityCopyIsOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		identity := iamdomain.Domain{}.Name()
		e := &Engine{router: statelessWithDirectory(t, &directoryCopy{}).router}
		withCore(e).iamReader = &iamdomain.Reader{}
		now, verdict := time.Unix(0, 0), wrongOn(identity)
		e.local = localWith(e, func() time.Time { return now },
			func(context.Context, *core) copyVerdict { return verdict })

		asksAPeer := func() bool {
			t.Helper()
			rows, ok := e.callerRows(t.Context())
			if !ok || rows.own == nil {
				t.Fatalf("a data node's rows = (%+v, %v), want its own among them", rows, ok)
			}
			return rows.peers != nil
		}
		if asksAPeer() {
			t.Error("a copy never judged was read past")
		}
		for _, step := range []struct {
			name    string
			verdict copyVerdict
			peer    bool
		}{
			{"the identity copy is wrong", wrongOn(identity), true},
			{"the tracker's copy is wrong", wrongOn(trackerName), false},
			{"the file is shut", copyVerdict{shut: true}, true},
			{"every copy is sound", soundCopy(), false},
		} {
			landed(e.local)
			verdict = step.verdict
			now = now.Add(2 * servingRecheck)
			asksAPeer()
			landed(e.local)
			if got := asksAPeer(); got != step.peer {
				t.Errorf("%s: a peer is asked = %v, want %v", step.name, got, step.peer)
			}
		}
	})
}

// A WRITE PRESENTING A SESSION JUST OPENED WAITS WHERE ITS ROWS ARE: on this
// node's applier while its copy is in service, and otherwise on whichever data
// node answers next, through the router's floor, since the applier here may
// never move again. Mutation: always wait on the own applier.
func TestAWaitForASessionsStartFollowsTheRows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		own := &ownRows{}
		router := statelessWithDirectory(t, &directoryCopy{}).router
		if err := (callerRows{own: own, peers: router}).awaitApplied(t.Context(), 44); err != nil {
			t.Fatal(err)
		}
		stream := iamdomain.Domain{}.Stream().Name
		want := statelog.Unpack(stream, 44)
		if floors := router.Session().Floors([]string{stream}); len(floors) != 1 || floors[0] != want || len(own.awaited) != 0 {
			t.Errorf("with the copy out, floors %v and own waits %v, want %v and none", floors, own.awaited, want)
		}
		if err := (callerRows{own: own}).awaitApplied(t.Context(), 45); err != nil {
			t.Fatal(err)
		}
		if len(own.awaited) != 1 || own.awaited[0] != 45 {
			t.Errorf("in service, own waits %v, want [45]", own.awaited)
		}
	})
}
