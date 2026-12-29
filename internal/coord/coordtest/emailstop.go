package coordtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- the stop of email --------------------------------------------------- //

// emailStop is email stopped by the person holding seat by, for reason.
func (h *fleetHarness) emailStop(by, reason string) coord.EmailStop {
	return coord.EmailStop{By: by, ByKind: iam.ActorHuman, OperatorID: sessionOf(by), Reason: reason,
		At: h.now().In(time.FixedZone("east", 3600))}
}

var emailStopCases = []fleetCase{{
	// THE FIRST STOP STANDS, with its author and reason, until somebody lifts the very
	// one they read: a second stop overwrites nothing, a lift that read another one
	// lifts nothing, and a lifted stop leaves room for the next.
	name: "email is stopped once and lifted only at the stop that was read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.EmailStop(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads a stop found=%t (%v)", found, err)
		}
		if lifted, err := h.f.DeleteEmailStop(h.ctx, 1); err != nil || lifted {
			h.t.Fatalf("lifting no stop = (%v, %v), want nothing lifted and no error", lifted, err)
		}
		first, stopped, err := h.f.CreateEmailStop(h.ctx, h.emailStop("jane-doe", "Maya wrote to the wrong customer"))
		if err != nil || !stopped || first.Version == 0 {
			h.t.Fatalf("CreateEmailStop = (%+v, %v, %v)", first, stopped, err)
		}
		if _, again, againErr := h.f.CreateEmailStop(h.ctx, h.emailStop("omar-ali", "the bill")); againErr != nil || again {
			h.t.Fatalf("a second stop = (%v, %v), want the first left as it stands", again, againErr)
		}
		held, found, err := h.f.EmailStop(h.ctx)
		if err != nil || !found || held != first || held.Lost != (coord.EmailLoss{}) || held.By != "jane-doe" || held.ByKind != iam.ActorHuman ||
			held.OperatorID != sessionOf("jane-doe") || held.Reason != "Maya wrote to the wrong customer" ||
			!held.At.Equal(h.now()) || held.At.Location() != time.UTC {
			h.t.Fatalf("EmailStop = (%+v, %v, %v), want jane's stop whole, in UTC", held, found, err)
		}
		for _, version := range []uint64{0, first.Version + 1} {
			if lifted, liftErr := h.f.DeleteEmailStop(h.ctx, version); liftErr != nil || lifted {
				h.t.Fatalf("lifting at version %d = (%v, %v), want the stop left standing", version, lifted, liftErr)
			}
		}
		if lifted, liftErr := h.f.DeleteEmailStop(h.ctx, first.Version); liftErr != nil || !lifted {
			h.t.Fatalf("lifting the stop that was read = (%v, %v)", lifted, liftErr)
		}
		if _, still, readErr := h.f.EmailStop(h.ctx); readErr != nil || still {
			h.t.Fatalf("a lifted stop reads found=%t (%v)", still, readErr)
		}
		lost := h.emailStop("omar-ali", "the log of emails lost records")
		lost.Lost = coord.EmailLoss{After: lost.At.Add(-time.Hour), Upto: lost.At}
		second, stopped, err := h.f.CreateEmailStop(h.ctx, lost)
		if err != nil || !stopped || second.Version == first.Version {
			h.t.Fatalf("a stop after a lift = (%+v, %v, %v), want one of its own", second, stopped, err)
		}
		if held, _, err = h.f.EmailStop(h.ctx); err != nil || held != second || !held.Lost.Holds(lost.Lost) || held.Lost.Upto.Location() != time.UTC {
			h.t.Fatalf("EmailStop = (%+v, %v), want omar's stop with the loss it is for, in UTC", held, err)
		}
		if lifted, err := h.f.DeleteEmailStop(h.ctx, first.Version); err != nil || lifted {
			h.t.Fatalf("lifting the earlier stop = (%v, %v), want the later one left standing", lifted, err)
		}
	},
}, {
	// ANOTHER STOP TAKES ITS PLACE IN ONE STEP, at the version that was read: a watch hears
	// the second and no lift between the two, since a node that hears one sends email.
	name: "a stop of email is replaced without a moment of none",
	fn: func(h *fleetHarness) {
		if _, replaced, err := h.f.ReplaceEmailStop(h.ctx, h.emailStop("jane-doe", "a customer complained"), 0); err != nil || replaced {
			h.t.Fatalf("replacing no stop = (%v, %v), want nothing written and no error", replaced, err)
		}
		first, _, err := h.f.CreateEmailStop(h.ctx, h.emailStop("jane-doe", "a customer complained"))
		if err != nil {
			h.t.Fatalf("CreateEmailStop: %v", err)
		}
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		const what = "email stop"
		updates, err := h.f.WatchEmailStop(ctx)
		if err != nil {
			h.t.Fatalf("WatchEmailStop: %v", err)
		}
		next(h, updates, what)
		next(h, updates, what)
		for _, version := range []uint64{0, first.Version + 1} {
			if _, replaced, missErr := h.f.ReplaceEmailStop(h.ctx, h.emailStop("omar-ali", "the bill"), version); missErr != nil || replaced {
				h.t.Fatalf("replacing at version %d = (%v, %v), want the stop left standing", version, replaced, missErr)
			}
		}
		unasked := h.emailStop("omar-ali", "")
		if _, _, err = h.f.ReplaceEmailStop(h.ctx, unasked, first.Version); !errors.Is(err, coord.ErrInvalidEmailStop) {
			h.t.Fatalf("a stop with no reason = %v, want it refused", err)
		}
		second, replaced, err := h.f.ReplaceEmailStop(h.ctx, h.emailStop("omar-ali", "the bill"), first.Version)
		if err != nil || !replaced || second.Version == first.Version || second.At.Location() != time.UTC {
			h.t.Fatalf("ReplaceEmailStop = (%+v, %v, %v)", second, replaced, err)
		}
		if held, found, err := h.f.EmailStop(h.ctx); err != nil || !found || held != second {
			h.t.Fatalf("EmailStop = (%+v, %v, %v), want omar's stop whole", held, found, err)
		}
		if u := next(h, updates, what); u.Current || u.Stop == nil || *u.Stop != second {
			h.t.Fatalf("the watch saw %+v, want the second stop at once", u)
		}
	},
}, {
	// EVERY NODE HEARS IT: the stop as it stands, the marker, then each change, a lift
	// among them, and a watch opened while one stands begins with it.
	name: "a watch of email hears it stopped and lifted",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		const what = "email stop"
		updates, err := h.f.WatchEmailStop(ctx)
		if err != nil {
			h.t.Fatalf("WatchEmailStop: %v", err)
		}
		if u := next(h, updates, what); !u.Current || u.Stop != nil {
			h.t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
		}
		stop, _, err := h.f.CreateEmailStop(h.ctx, h.emailStop("jane-doe", "a customer complained"))
		if err != nil {
			h.t.Fatalf("CreateEmailStop: %v", err)
		}
		if u := next(h, updates, what); u.Current || u.Stop == nil || *u.Stop != stop {
			h.t.Fatalf("the watch saw %+v, want the stop %+v", u, stop)
		}
		again, err := h.f.WatchEmailStop(ctx)
		if err != nil {
			h.t.Fatalf("WatchEmailStop again: %v", err)
		}
		if u := next(h, again, what); u.Current || u.Stop == nil || *u.Stop != stop {
			h.t.Fatalf("a later watch's first answer = %+v, want the stop as it stands", u)
		}
		if u := next(h, again, what); !u.Current {
			h.t.Fatalf("a later watch's second answer = %+v, want the marker", u)
		}
		if lifted, err := h.f.DeleteEmailStop(h.ctx, stop.Version); err != nil || !lifted {
			h.t.Fatalf("DeleteEmailStop = (%v, %v)", lifted, err)
		}
		for name, w := range map[string]<-chan coord.EmailStopUpdate{"first": updates, "later": again} {
			if u := next(h, w, what); u.Current || u.Stop != nil {
				h.t.Fatalf("the %s watch saw %+v, want the stop lifted", name, u)
			}
		}
	},
}, {
	// NOBODY'S STOP IS NOBODY'S TO ASK ABOUT: one without an author, a reason or an
	// instant is refused before anything is stored.
	name: "a stop of email nobody could be asked about is refused",
	fn: func(h *fleetHarness) {
		for name, bad := range map[string]func(*coord.EmailStop){
			"no author":           func(s *coord.EmailStop) { s.By = "" },
			"an unknown author":   func(s *coord.EmailStop) { s.ByKind = "robot" },
			"an author too long":  func(s *coord.EmailStop) { s.By = strings.Repeat("a", coord.MaxActorBytes+1) },
			"no reason":           func(s *coord.EmailStop) { s.Reason = "" },
			"a reason of a blank": func(s *coord.EmailStop) { s.Reason = " \n" },
			"a reason too long": func(s *coord.EmailStop) {
				s.Reason = strings.Repeat("é", coord.MaxEmailStopReasonRunes+1)
			},
			"no instant": func(s *coord.EmailStop) { s.At = time.Time{} },
		} {
			stop := h.emailStop("jane-doe", "a customer complained")
			bad(&stop)
			if _, _, err := h.f.CreateEmailStop(h.ctx, stop); !errors.Is(err, coord.ErrInvalidEmailStop) {
				h.t.Errorf("a stop with %s = %v, want it refused", name, err)
			}
		}
		if _, found, err := h.f.EmailStop(h.ctx); err != nil || found {
			h.t.Errorf("a refused stop was stored: found=%t (%v)", found, err)
		}
	},
}, {
	// WHAT A LIFTED STOP WAS FOR STAYS ANSWERED: the record of it is no stop to whoever reads or watches that one,
	// stands when it is lifted, and is written only at the version read, so of two nodes that tell of a loss at
	// once neither writes over what the other said.
	name: "a loss of the log of emails is written only at the version read and outlasts the stop",
	fn: func(h *fleetHarness) {
		if none, err := h.f.EmailLosses(h.ctx); err != nil || len(none.Runs) != 0 || none.Version != 0 {
			h.t.Fatalf("an empty store reads the losses %+v (%v)", none, err)
		}
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		const what = "email stop"
		updates, err := h.f.WatchEmailStop(ctx)
		if err != nil {
			h.t.Fatalf("WatchEmailStop: %v", err)
		}
		next(h, updates, what)
		east := time.FixedZone("east", 3600)
		first := coord.EmailLoss{Upto: h.now().In(east), Stopped: true}
		if written, setErr := h.f.SetEmailLosses(h.ctx, coord.EmailLosses{Runs: []coord.EmailLoss{first}}); setErr != nil || !written {
			h.t.Fatalf("SetEmailLosses = (%v, %v)", written, setErr)
		}
		held, err := h.f.EmailLosses(h.ctx)
		if err != nil || held.Version == 0 || len(held.Runs) != 1 || !held.Runs[0].After.IsZero() || !held.Runs[0].Upto.Equal(first.Upto) ||
			held.Runs[0].Upto.Location() != time.UTC || !held.Runs[0].Stopped {
			h.t.Fatalf("EmailLosses = (%+v, %v), want the first in UTC", held, err)
		}
		later := coord.EmailLoss{After: h.now().Add(time.Hour).In(east), Upto: h.now().Add(2 * time.Hour).In(east)}
		more := coord.EmailLosses{Runs: []coord.EmailLoss{first, later}}
		for _, version := range []uint64{0, held.Version + 1} {
			more.Version = version
			if written, missErr := h.f.SetEmailLosses(h.ctx, more); missErr != nil || written {
				h.t.Fatalf("a write at version %d = (%v, %v), want the first left as it stands", version, written, missErr)
			}
		}
		stop, _, err := h.f.CreateEmailStop(h.ctx, h.emailStop("jane-doe", "a customer complained"))
		if err != nil {
			h.t.Fatalf("CreateEmailStop: %v", err)
		}
		if u := next(h, updates, what); u.Current || u.Stop == nil || *u.Stop != stop {
			h.t.Fatalf("the watch of the stop saw %+v, want the stop and nothing of the loss before it", u)
		}
		if lifted, liftErr := h.f.DeleteEmailStop(h.ctx, stop.Version); liftErr != nil || !lifted {
			h.t.Fatalf("DeleteEmailStop = (%v, %v)", lifted, liftErr)
		}
		if _, stands, readErr := h.f.EmailStop(h.ctx); readErr != nil || stands {
			h.t.Fatalf("with a loss alone, a stop reads found=%t (%v)", stands, readErr)
		}
		more.Version = held.Version
		if written, setErr := h.f.SetEmailLosses(h.ctx, more); setErr != nil || !written {
			h.t.Fatalf("SetEmailLosses at its version = (%v, %v)", written, setErr)
		}
		moved, err := h.f.EmailLosses(h.ctx)
		if err != nil || moved.Version == held.Version || len(moved.Runs) != 2 || moved.Runs[0] != held.Runs[0] ||
			!moved.Runs[1].After.Equal(later.After) || !moved.Runs[1].Upto.Equal(later.Upto) || moved.Runs[1].After.Location() != time.UTC ||
			moved.Runs[1].Stopped {
			h.t.Fatalf("EmailLosses = (%+v, %v), want both in UTC, at a version of their own", moved, err)
		}
		if written, staleErr := h.f.SetEmailLosses(h.ctx, held); staleErr != nil || written {
			h.t.Fatalf("a write at the version before = (%v, %v), want the second left standing", written, staleErr)
		}
	},
}, {
	// A RUN THAT HOLDS NOTHING would have a node tell of the same record on every beat, and one more than are kept
	// would grow the record with every loss.
	name: "a loss of the log of emails that holds no record is refused",
	fn: func(h *fleetHarness) {
		whole := coord.EmailLoss{Upto: h.now()}
		for name, bad := range map[string][]coord.EmailLoss{
			"no run":                     nil,
			"no end":                     {whole, {}},
			"an end at its beginning":    {{After: h.now(), Upto: h.now()}},
			"an end before it has begun": {{After: h.now(), Upto: h.now().Add(-time.Second)}},
			"one more run than are kept": slices.Repeat([]coord.EmailLoss{whole}, coord.MaxEmailLosses+1),
		} {
			if _, err := h.f.SetEmailLosses(h.ctx, coord.EmailLosses{Runs: bad}); !errors.Is(err, coord.ErrInvalidEmailLoss) {
				h.t.Errorf("losses with %s = %v, want them refused", name, err)
			}
		}
		if held, err := h.f.EmailLosses(h.ctx); err != nil || held.Version != 0 {
			h.t.Errorf("a refused loss was stored: %+v (%v)", held, err)
		}
	},
}}
