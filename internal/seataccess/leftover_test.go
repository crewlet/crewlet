package seataccess_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// leaving is a vendor where the engine has a webhook beside each account: turning a seat off
// takes that away first, or leaves it behind, and then the account.
type leaving struct {
	*seataccesstest.Vendor
	left        *seataccess.Leftover
	disconnects bool // whether the last read was for a disconnect
}

func newLeaving(h *harness) *leaving {
	h.v.StepsPerOp = map[seataccess.Op]int{seataccess.OpDisable: 2, seataccess.OpRemove: 2}
	return &leaving{Vendor: h.v}
}

func (v *leaving) Open(ctx context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s, err := v.Vendor.Open(ctx, in)
	return leavingSession{Session: s, of: v}, err
}

type leavingSession struct {
	seataccess.Session
	of *leaving
}

func (s leavingSession) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	s.of.disconnects = in.Disconnect
	return s.Session.Observe(ctx, in)
}

func (s leavingSession) Apply(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	switch op := in.Step.Op; {
	case op == seataccess.OpRevoke:
		return seataccess.StepResult{}, nil // its credential went with its account
	case op != seataccess.OpDisable && op != seataccess.OpRemove:
		return s.Session.Apply(ctx, in)
	case in.Step.Index == 0:
		return seataccess.StepResult{Leftover: s.of.left}, nil
	}
	if s.of.Refuse[in.Step.Op] == nil {
		in.Step.Op, in.Step.Index = seataccess.OpRemove, 0
	}
	return s.Session.Apply(ctx, in)
}

// behind is a webhook that the vendor did not let go.
func behind() *seataccess.Leftover {
	return &seataccess.Leftover{Title: "Webhook left behind", Said: "It is still there", Remedy: "Delete it", ActionURL: "https://vendor.invalid/hooks"}
}

// pass is one sync of c with v at now, which only looks where sink is nil.
func (h *harness) pass(t *testing.T, v seataccess.Vendor, c *config.Company, sink provision.TokenSink, now time.Time,
	with func(*seataccess.SyncInput),
) []integration.Finding {
	t.Helper()
	in := seataccess.SyncInput{Vendor: v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Sink: sink, Pass: "pass-1", By: "reconcile loop",
		Fleet: fleettime.New(func() time.Time { return now }, nil), Now: func() time.Time { return now }}
	if with != nil {
		with(&in)
	}
	report, err := seataccess.Sync(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return report.Findings
}

// WHAT IS LEFT AT THE VENDOR OF A SEAT THAT IS OFF IS TOLD FOR A WEEK by every pass, one that only
// looks included, also of a seat that is in the document no longer: its record stays that long.
func TestWhatASeatLeavesBehindIsToldForAWeek(t *testing.T) {
	t.Parallel()
	const week = 7 * 24 * time.Hour
	on, off := company(&config.RoleConnection{Enabled: yes(), Level: "a"}), company(&config.RoleConnection{Enabled: no(), Level: "a"})
	for name, c := range map[string]struct {
		to   *config.Company
		with func(*seataccess.SyncInput)
		said string
	}{
		"turned off":       {to: off, said: "It is still there"},
		"left the company": {to: &config.Company{Name: "Acme"}, said: "SRE has left the company. It is still there"},
		"its account is removed": {to: off, said: "It is still there", with: func(in *seataccess.SyncInput) {
			in.Asks = map[string]seataccess.Ask{"sre": {Remove: true}}
		}},
	} {
		h := newHarness()
		v := newLeaving(h)
		if found := h.pass(t, v, on, h.sink, at, nil); len(found) > 0 {
			t.Fatalf("%s: the premise: it tells %+v", name, found)
		}
		v.left = behind()
		want := []integration.Finding{{Kind: integration.FindingRegistrationOrphaned, Subject: "sre", Title: "Webhook left behind",
			Detail: c.said, Remedy: "Delete it", ActionURL: "https://vendor.invalid/hooks"}}
		tells := func(when string, found []integration.Finding, want []integration.Finding) {
			t.Helper()
			if !reflect.DeepEqual(found, want) {
				t.Errorf("%s, %s: it tells\n%+v\nwant\n%+v", name, when, found, want)
			}
		}
		tells("as it goes", h.pass(t, v, c.to, h.sink, at, c.with), want)
		if h.v.Account("sre") != nil {
			t.Errorf("%s: its account is there still", name)
		}
		if rec := h.record(t); rec.Held() {
			t.Errorf("%s: the ledger still has it as %+v", name, rec.Account)
		}
		before := len(h.v.Applied)
		tells("in a look", h.pass(t, v, c.to, nil, at.Add(time.Hour), nil), want)
		tells("at the week's end", h.pass(t, v, c.to, h.sink, at.Add(week-time.Minute), nil), want)
		tells("after it", h.pass(t, v, c.to, h.sink, at.Add(week+time.Minute), nil), nil)
		if len(h.v.Applied) != before {
			t.Errorf("%s: the passes after took the steps %q", name, h.v.Applied[before:])
		}
		rec, there := h.ledger.Record(robotsKind, "sre")
		if left := name == "left the company"; there == left || len(rec.Leftovers) > 0 {
			t.Errorf("%s: a week later the ledger has %+v", name, rec)
		}
	}
}

// WHAT IS NOT LEFT ANY MORE IS NOT TOLD: once another try at the same step took it away, and once
// the seat is on again, whose sync sees to it anew.
func TestWhatIsLeftBehindIsForgottenOnceItIsNot(t *testing.T) {
	t.Parallel()
	on, off := company(&config.RoleConnection{Enabled: yes(), Level: "a"}), company(&config.RoleConnection{Enabled: no(), Level: "a"})
	left := func(found []integration.Finding) bool {
		return slices.ContainsFunc(found, func(f integration.Finding) bool { return f.Kind == integration.FindingRegistrationOrphaned })
	}

	h := newHarness()
	v := newLeaving(h)
	h.pass(t, v, on, h.sink, at, nil)
	v.left, h.v.Refuse[seataccess.OpDisable] = behind(), &seataccess.Refusal{Said: "It is busy.", Actor: seataccess.ByYou}
	if found := h.pass(t, v, off, h.sink, at, nil); !left(found) || len(found) != 2 {
		t.Errorf("where the step after it is refused, it tells %+v", found)
	}
	// ONE THAT SAYS NOTHING OF IT leaves the note as it is.
	v.left = nil
	if found := h.pass(t, v, off, h.sink, at, nil); !left(found) {
		t.Errorf("a try that says nothing of it leaves %+v", found)
	}
	v.left = &seataccess.Leftover{Title: behind().Title}
	delete(h.v.Refuse, seataccess.OpDisable)
	if found := h.pass(t, v, off, h.sink, at, nil); len(found) > 0 || len(h.record(t).Leftovers) > 0 {
		t.Errorf("once it is gone it tells %+v, and the record has %+v", found, h.record(t).Leftovers)
	}

	h.pass(t, v, on, h.sink, at, nil)
	v.left = behind()
	if found := h.pass(t, v, off, h.sink, at, nil); !left(found) {
		t.Fatalf("the premise: turned off again it tells %+v", found)
	}
	if found := h.pass(t, v, on, h.sink, at, nil); len(found) > 0 || len(h.record(t).Leftovers) > 0 {
		t.Errorf("on again it tells %+v, and the record has %+v", found, h.record(t).Leftovers)
	}
}

// MORE THAN ONE THING CAN BE LEFT, each under its title: another word on one takes the place of the
// last, and says nothing of the others.
func TestWhatIsLeftBehindIsToldByItsTitle(t *testing.T) {
	t.Parallel()
	h := newHarness()
	v := newLeaving(h)
	h.pass(t, v, company(&config.RoleConnection{Enabled: yes(), Level: "a"}), h.sink, at, nil)
	h.v.Refuse[seataccess.OpDisable] = &seataccess.Refusal{Said: "It is busy.", Actor: seataccess.ByYou} // so that each pass tries again
	for _, c := range []struct {
		left *seataccess.Leftover
		told []string
	}{
		{behind(), []string{"Webhook left behind: It is still there"}},
		{&seataccess.Leftover{Title: "Token left behind", Said: "It is taken still"},
			[]string{"Webhook left behind: It is still there", "Token left behind: It is taken still"}},
		{&seataccess.Leftover{Title: "Webhook left behind", Said: "It is locked"},
			[]string{"Token left behind: It is taken still", "Webhook left behind: It is locked"}},
		{&seataccess.Leftover{Title: "Token left behind"}, []string{"Webhook left behind: It is locked"}},
	} {
		v.left = c.left
		var told []string
		for _, f := range h.pass(t, v, company(&config.RoleConnection{Enabled: no(), Level: "a"}), h.sink, at, nil) {
			if f.Kind == integration.FindingRegistrationOrphaned {
				told = append(told, f.Title+": "+f.Detail)
			}
		}
		if !slices.Equal(told, c.told) {
			t.Errorf("after %+v it tells %q, want %q", *c.left, told, c.told)
		}
	}
}

// THE WORDS OF WHAT IS LEFT ARE HELD TO THE LEDGER'S BOUND, as a vendor's or a program's are, and
// a session is told that it reads for a disconnect.
func TestWhatIsLeftBehindIsBounded(t *testing.T) {
	t.Parallel()
	h := newHarness()
	v := newLeaving(h)
	on := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	if h.pass(t, v, on, h.sink, at, nil); v.disconnects {
		t.Error("a pass reads as for a disconnect")
	}
	long := strings.Repeat("so ", seataccess.MaxSeatAccessTextBytes)
	v.left = &seataccess.Leftover{Title: long, Said: long, Remedy: long, ActionURL: "https://vendor.invalid/" + strings.Repeat("a", seataccess.MaxSeatAccessURLBytes)}
	h.pass(t, v, on, h.sink, at, func(in *seataccess.SyncInput) { in.Disconnect = true })
	if !v.disconnects {
		t.Error("a disconnect reads as any pass does")
	}
	all := h.record(t).Leftovers
	if len(all) != 1 {
		t.Fatalf("the record has %d of it", len(all))
	}
	left := all[0]
	for _, said := range []string{left.Title, left.Said, left.Remedy} {
		if len(said) > seataccess.MaxSeatAccessTextBytes || !strings.HasPrefix(said, "so so ") {
			t.Errorf("the record has %d bytes of it", len(said))
		}
	}
	if left.ActionURL != "" {
		t.Errorf("the record has a link of %d bytes", len(left.ActionURL))
	}
}
