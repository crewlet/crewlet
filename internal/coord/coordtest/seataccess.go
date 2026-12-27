package coordtest

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"time"
)

// ---- the seat access ledger -------------------------------------------- //

func (h *fleetHarness) putSeatAccess(kind, handle, value string) {
	h.t.Helper()
	if err := h.f.PutSeatAccessRecord(h.ctx, kind, handle, []byte(value)); err != nil {
		h.t.Fatalf("PutSeatAccessRecord(%q, %q): %v", kind, handle, err)
	}
}

func (h *fleetHarness) seatAccess(kind string) map[string][]byte {
	h.t.Helper()
	got, err := h.f.SeatAccessRecords(h.ctx, kind)
	if err != nil {
		h.t.Fatalf("SeatAccessRecords(%q): %v", kind, err)
	}
	return got
}

func (h *fleetHarness) seatAccessHandles(kind string) []string {
	h.t.Helper()
	return slices.Sorted(maps.Keys(h.seatAccess(kind)))
}

var seatAccessCases = []fleetCase{
	{name: "a record reads back byte for byte under its seat", fn: func(h *fleetHarness) {
		// OPAQUE to this store, like an integration status: a backend
		// that re-encoded would hand the sync a record it never wrote.
		const rec = `{"kind":"datadog","handle":"sre","account":{"vendor_account_id":"u-1"}}`
		h.putSeatAccess("datadog", "sre", rec)
		if got := string(h.seatAccess("datadog")["sre"]); got != rec {
			h.t.Fatalf("read back %q, want %q", got, rec)
		}
	}},

	{name: "one seat's record reads alone, and a seat with none reads absent", fn: func(h *fleetHarness) {
		// ONE KEY: a turn reads its own seat's record, never its
		// integration's whole ledger.
		h.putSeatAccess("datadog", "sre", `{"n":1}`)
		h.putSeatAccess("datadog", "cto", `{"n":2}`)
		h.putSeatAccess("gitlab", "sre", `{"n":3}`)
		got, found, err := h.f.SeatAccessRecord(h.ctx, "datadog", "sre")
		if err != nil || !found || string(got) != `{"n":1}` {
			h.t.Fatalf("SeatAccessRecord(datadog, sre) = %q (found %v, %v), want its own record", got, found, err)
		}
		if got, found, err := h.f.SeatAccessRecord(h.ctx, "slack", "sre"); err != nil || found {
			h.t.Fatalf("a seat with no record at slack reads %q (found %v, %v)", got, found, err)
		}
		if err := h.f.DeleteSeatAccessRecord(h.ctx, "datadog", "sre"); err != nil {
			h.t.Fatalf("DeleteSeatAccessRecord: %v", err)
		}
		if got, found, err := h.f.SeatAccessRecord(h.ctx, "datadog", "sre"); err != nil || found {
			h.t.Fatalf("a deleted record reads %q (found %v, %v)", got, found, err)
		}
	}},

	{name: "records are listed per integration and never across", fn: func(h *fleetHarness) {
		// THE CLASS AND THE KIND ARE BOTH LOAD-BEARING: one seat holds an
		// account at several vendors, and a listing that leaked another
		// vendor's record would have a sync disable an account it never
		// created.
		h.putSeatAccess("datadog", "sre", `{}`)
		h.putSeatAccess("datadog", "cto", `{}`)
		h.putSeatAccess("gitlab", "sre", `{}`)
		h.putIntegration("datadog", `{}`)
		if got, want := h.seatAccessHandles("datadog"), []string{"cto", "sre"}; !slices.Equal(got, want) {
			h.t.Fatalf("datadog listed %v, want %v", got, want)
		}
		if got, want := h.seatAccessHandles("gitlab"), []string{"sre"}; !slices.Equal(got, want) {
			h.t.Fatalf("gitlab listed %v, want %v", got, want)
		}
		if got := h.seatAccessHandles("slack"); len(got) != 0 {
			h.t.Fatalf("slack listed %v, want nothing", got)
		}
	}},

	{name: "the whole ledger lists every integration's records apart, and nothing else", fn: func(h *fleetHarness) {
		// ONE LISTING for a reader of the whole ledger, holding what each
		// integration's own listing holds: a record filed under another
		// integration, or another class, would be an account read as made
		// where it was not.
		h.putSeatAccess("datadog", "sre", `{"n":1}`)
		h.putSeatAccess("datadog", "cto", `{"n":2}`)
		h.putSeatAccess("gitlab", "sre", `{"n":3}`)
		h.putSeatAccess("slack", "nova.1", `{"n":4}`)
		h.putIntegration("datadog", `{}`)
		all, err := h.f.AllSeatAccessRecords(h.ctx)
		if err != nil {
			h.t.Fatalf("AllSeatAccessRecords: %v", err)
		}
		if got, want := slices.Sorted(maps.Keys(all)), []string{"datadog", "gitlab", "slack"}; !slices.Equal(got, want) {
			h.t.Fatalf("the ledger listed integrations %v, want %v", got, want)
		}
		for kind, records := range all {
			want := h.seatAccess(kind)
			if !maps.EqualFunc(records, want, bytes.Equal) {
				h.t.Fatalf("the ledger listed %s as %q, want its own listing's %q", kind, records, want)
			}
		}
	}},

	{name: "the last write wins", fn: func(h *fleetHarness) {
		// Safe because every writer holds the kind's provisioning lease;
		// see coord.SeatAccess.
		h.putSeatAccess("gitlab", "sre", `{"n":1}`)
		h.putSeatAccess("gitlab", "sre", `{"n":2}`)
		if got := string(h.seatAccess("gitlab")["sre"]); got != `{"n":2}` {
			h.t.Fatalf("read back %q, want the second write", got)
		}
	}},

	{name: "a deleted record is gone, the rest survive, and deleting again is fine", fn: func(h *fleetHarness) {
		h.putSeatAccess("jira", "sre", `{}`)
		h.putSeatAccess("jira", "cto", `{}`)
		for range 2 {
			if err := h.f.DeleteSeatAccessRecord(h.ctx, "jira", "sre"); err != nil {
				h.t.Fatalf("DeleteSeatAccessRecord: %v", err)
			}
		}
		if got, want := h.seatAccessHandles("jira"), []string{"cto"}; !slices.Equal(got, want) {
			h.t.Fatalf("listed %v, want %v", got, want)
		}
	}},

	{name: "a handle with a dot survives the round trip as one seat", fn: func(h *fleetHarness) {
		// A dot is the key separator: an unescaped one would split one
		// seat into two segments and the listing would drop it.
		h.putSeatAccess("slack", "nova.1", `{}`)
		if got, want := h.seatAccessHandles("slack"), []string{"nova.1"}; !slices.Equal(got, want) {
			h.t.Fatalf("listed %v, want %v", got, want)
		}
	}},

	{name: "a record the caller mutates afterwards does not change the store", fn: func(h *fleetHarness) {
		value := []byte(`{"n":1}`)
		if err := h.f.PutSeatAccessRecord(h.ctx, "datadog", "sre", value); err != nil {
			h.t.Fatalf("PutSeatAccessRecord: %v", err)
		}
		copy(value, `{"n":9}`)
		if got := string(h.seatAccess("datadog")["sre"]); got != `{"n":1}` {
			h.t.Fatalf("read back %q, want what was written", got)
		}
	}},

	{name: "a watch tells every record there is, where they end, and each change", fn: func(h *fleetHarness) {
		// WHO EACH AGENT IS AT A VENDOR, known on every node: a record of
		// another integration or class filed under this one, or a removal
		// missed, is an event handed to the wrong agent.
		h.putSeatAccess("datadog", "sre", `{"n":1}`)
		h.putSeatAccess("gitlab", "nova.1", `{"n":2}`)
		h.putIntegration("datadog", `{}`)
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchSeatAccess(ctx)
		if err != nil {
			h.t.Fatalf("WatchSeatAccess: %v", err)
		}
		there := map[string]string{}
		for u := next(h, updates, "ledger"); !u.Current; u = next(h, updates, "ledger") {
			there[u.Kind+"/"+u.Handle] = string(u.Value)
		}
		if want := map[string]string{"datadog/sre": `{"n":1}`, "gitlab/nova.1": `{"n":2}`}; !maps.Equal(there, want) {
			h.t.Fatalf("the watch began with %v, want %v", there, want)
		}
		h.putSeatAccess("gitlab", "nova.1", `{"n":3}`)
		if u := next(h, updates, "ledger"); u.Kind != "gitlab" || u.Handle != "nova.1" || string(u.Value) != `{"n":3}` || u.Current {
			h.t.Fatalf("after a write the watch told %+v", u)
		}
		if err := h.f.DeleteSeatAccessRecord(h.ctx, "gitlab", "nova.1"); err != nil {
			h.t.Fatalf("DeleteSeatAccessRecord: %v", err)
		}
		if u := next(h, updates, "ledger"); u.Kind != "gitlab" || u.Handle != "nova.1" || u.Value != nil || u.Current {
			h.t.Fatalf("after a removal the watch told %+v", u)
		}

		// A watch that stopped is told from one that is merely quiet.
		cancel()
		deadline := time.After(stallBudget) //fixedwait:liveness
		for {
			select {
			case _, ok := <-updates:
				if !ok {
					return
				}
			case <-deadline:
				h.t.Fatal("a cancelled watch never closed its channel")
			}
		}
	}},
}
