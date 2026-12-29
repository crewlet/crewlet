package seataccess_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// manyProjects is n project ids of size bytes each.
func manyProjects(n, size int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("P%0*d", size-1, i)
	}
	return out
}

// A LANE IS SIZED IN ITS VENDOR'S WORDS: 300 projects with six-byte ids, each
// of which the vendor names in a kilobyte, fit the ledger record by their ids
// and not by their names, which the record keeps. The lane is held before any
// vendor step, since a step whose record cannot be kept is one the next pass
// cannot tell from a change made by hand.
//
// Mutation: size the lane without its vendor's words (fits' words as nil),
// and the account is created.
func TestALaneIsSizedInItsVendorsWords(t *testing.T) {
	t.Parallel()
	projects := manyProjects(300, 6)
	names := map[string]string{}
	for _, p := range projects {
		names[p] = strings.Repeat("n", 1000) + p
	}
	v := seataccesstest.NewVendor(robotsKind, "APP_KEY")
	v.Levels[robots] = []seataccess.Level{{ID: "30", Name: "Developer"}}
	v.Scope[robots] = projects
	v.ScopeNames = map[seataccess.Lane]map[string]string{robots: names}
	ledger := seataccesstest.NewLedger()
	c := &config.Company{Name: "Acme", Roles: []config.Role{{Name: "SRE", Handle: "sre",
		Integrations: atRobots(&config.RoleConnection{Enabled: yes(), Level: "30", Scope: projects})}}}
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: v, Open: seataccess.OpenInput{Config: c}, Ledger: ledger, Sink: seataccesstest.NewSink(),
		Pass: "pass-1", By: "reconcile loop", Now: func() time.Time { return at },
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(v.Applied) != 0 {
		t.Fatalf("the vendor was asked %v for a lane whose record cannot be kept", v.Applied)
	}
	rec, _ := ledger.Record(robotsKind, "sre")
	if got := rec.Lanes[robots].Sync; got == nil || got.Error == nil ||
		got.Error.Step != seataccess.VerbScope {
		t.Fatalf("the lane's sync = %+v, want a scope failure", got)
	}
}

// A LANE GOING OFF IS NEVER HELD: an agent turned off while the document names more
// projects than its record keeps loses its access at the vendor all the same, since
// taking access away is what a person asked for.
//
// Mutation: hold a lane that is going off to the bound too, and the account stays on.
func TestALaneGoingOffIsNotHeldToItsRecordsBound(t *testing.T) {
	t.Parallel()
	projects := manyProjects(5000, 60)
	v := seataccesstest.NewVendor(robotsKind, "APP_KEY")
	v.Levels[robots] = []seataccess.Level{{ID: "30", Name: "Developer"}}
	v.Scope[robots] = projects
	ledger := seataccesstest.NewLedger()
	sync := func(enabled *bool, scope []string) {
		t.Helper()
		c := &config.Company{Name: "Acme", Roles: []config.Role{{Name: "SRE", Handle: "sre",
			Integrations: atRobots(&config.RoleConnection{Enabled: enabled, Level: "30", Scope: scope})}}}
		if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
			Fleet:  fleettime.New(func() time.Time { return at }, nil),
			Vendor: v, Open: seataccess.OpenInput{Config: c}, Ledger: ledger, Sink: seataccesstest.NewSink(),
			Pass: "pass-1", By: "reconcile loop", Now: func() time.Time { return at },
		}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	}
	sync(yes(), projects[:1])
	if acct := v.Account("sre"); acct == nil || !acct.Enabled[robots] {
		t.Fatalf("premise: the first sync left the account off: %+v", acct)
	}
	sync(no(), projects)
	if v.Account("sre").Enabled[robots] {
		t.Errorf("the account is still on after the agent was turned off (took %v)", v.Applied)
	}
}

// A VENDOR'S LONG REFUSAL IS KEPT AT ITS HEAD: a refusal of 100,000 bytes,
// each one JSON writes as six, is recorded cut and marked within
// MaxSeatAccessTextBytes as encoded, so the seat's record stays within its
// class and the store keeps it.
//
// Mutation: put the record without holding its words to their bounds, and the
// store refuses it, so the seat's row reads that its record outgrew the ledger
// rather than what the vendor said.
func TestAVendorsLongRefusalIsKeptAtItsHead(t *testing.T) {
	t.Parallel()
	ledger, err := seataccess.NewCoordLedger(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	v := seataccesstest.NewVendor(robotsKind, "APP_KEY")
	long := strings.Repeat("<", 100_000)
	v.Refuse[seataccess.OpCreate] = &seataccess.Refusal{Said: long, Remedy: long, Actor: seataccess.ByYou}
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: v, Open: seataccess.OpenInput{Config: company(&config.RoleConnection{Enabled: yes(), Level: "a"})},
		Ledger: ledger, Sink: seataccesstest.NewSink(), Pass: "pass-1", By: "reconcile loop",
		Now: func() time.Time { return at },
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	rec, found, err := ledger.SeatRecord(t.Context(), robotsKind, "sre")
	if err != nil || !found {
		t.Fatalf("the seat's record: %v, %v", found, err)
	}
	f := rec.Lanes[robots].Sync.Error
	if f == nil || !strings.HasPrefix(f.Said, "<<<") || !strings.HasPrefix(f.Remedy, "<<<") {
		t.Fatalf("the recorded failure = %.120v, want the vendor's sentence at its head", f)
	}
	for field, text := range map[string]string{"said": f.Said, "remedy": f.Remedy} {
		encoded, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded)-2 > seataccess.MaxSeatAccessTextBytes || len(text) == len(long) {
			t.Errorf("its %s is kept as %d bytes encoded, want it cut within %d", field, len(encoded)-2,
				seataccess.MaxSeatAccessTextBytes)
		}
	}
}

// refusingFirst is a ledger whose first write of one seat's record is refused
// for its size.
type refusingFirst struct {
	*seataccesstest.Ledger
	handle  string
	mu      sync.Mutex
	refused bool
}

func (l *refusingFirst) Put(ctx context.Context, rec seataccess.Record) error {
	l.mu.Lock()
	refuse := rec.Handle == l.handle && !l.refused
	l.refused = l.refused || refuse
	l.mu.Unlock()
	if refuse {
		return fmt.Errorf("%w: %s's record", coord.ErrValueTooLarge, rec.Handle)
	}
	return l.Ledger.Put(ctx, rec)
}

// A RECORD PAST ITS CLASS FAILS ITS SEAT, NEVER THE PASS: the store refusing
// one seat's record for its size keeps the record the pass read with that
// failure on it, and the kind's next seat is still synced.
//
// Mutation: return the refusal as the pass's error, and the next seat is never
// reached.
func TestARecordPastItsClassFailsItsSeatNotThePass(t *testing.T) {
	t.Parallel()
	ledger := &refusingFirst{Ledger: seataccesstest.NewLedger(), handle: "aaa"}
	v := seataccesstest.NewVendor(robotsKind, "APP_KEY")
	block := &config.RoleConnection{Enabled: yes(), Level: "a"}
	c := &config.Company{Name: "Acme", Roles: []config.Role{
		{Name: "A", Handle: "aaa", Integrations: atRobots(block)},
		{Name: "B", Handle: "bbb", Integrations: atRobots(block)},
	}}
	report, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet:  fleettime.New(func() time.Time { return at }, nil),
		Vendor: v, Open: seataccess.OpenInput{Config: c}, Ledger: ledger, Sink: seataccesstest.NewSink(),
		Pass: "pass-1", By: "reconcile loop", Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("Sync: %v, want the refusal kept to its seat", err)
	}
	next, ok := ledger.Record(robotsKind, "bbb")
	if !ok || next.Lanes[robots].Sync == nil || next.Lanes[robots].Sync.Outcome != seataccess.OutcomeOK {
		t.Fatalf("the next seat's record = %+v, %v, want it synced", next, ok)
	}
	refused, ok := ledger.Record(robotsKind, "aaa")
	if f := refused.Lanes[robots].Sync; !ok || f == nil || f.Error == nil || !strings.Contains(f.Error.Said, "outgrew") {
		t.Fatalf("the refused seat's record = %+v, want its failure", refused)
	}
	if !strings.Contains(fmt.Sprint(report.Findings), "outgrew") {
		t.Errorf("findings = %+v, want the refused seat's", report.Findings)
	}
}
