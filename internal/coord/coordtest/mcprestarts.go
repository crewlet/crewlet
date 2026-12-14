package coordtest

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- MCP restarts -------------------------------------------------------- //

func (h *fleetHarness) restart(server string, seat uuid.UUID, at time.Time, by string) coord.MCPRestart {
	h.t.Helper()
	r, err := h.f.PutMCPRestart(h.ctx, coord.MCPRestart{
		Server: server, Seat: seat, At: at, Ask: uuid.New(), By: by, ByKind: iam.ActorHuman,
		OperatorID: sessionOf(by),
	})
	if err != nil {
		h.t.Fatalf("PutMCPRestart(%s, %s): %v", server, seat, err)
	}
	return r
}

var restartSeat = uuid.MustParse("00000000-0000-7000-8000-00000000000a")

var mcpRestartCases = []fleetCase{{
	// THE LATEST WRITE STANDS, in the register's order, whatever its asker's
	// clock said: every node restarts what began before an ask, carried onto
	// its own clock by the record's age, so a later ask restarts a superset of
	// an earlier one's. A server's record and one seat's are two records.
	name: "the latest MCP restart stands, its ask and its stamp with it, per server and per seat",
	fn: func(h *fleetHarness) {
		first := h.restart("tracker", uuid.Nil, h.now().Add(time.Minute), "jane-doe")
		if first.Version == 0 || first.Server != "tracker" || first.Seat != uuid.Nil || first.Ask == uuid.Nil ||
			first.ByKind != iam.ActorHuman || first.OperatorID != sessionOf("jane-doe") ||
			!first.At.Equal(h.now().Add(time.Minute)) || !first.StoredAt.IsZero() {
			h.t.Fatalf("stored %+v, want jane's restart of every instance with a version and its ask, "+
				"and no stamp on a write's answer", first)
		}
		later := h.restart("tracker", uuid.Nil, h.now(), "omar-ali")
		if later.By != "omar-ali" || later.Version == first.Version || later.Ask == first.Ask {
			h.t.Fatalf("a request asked earlier by its clock but written second returned %+v, "+
				"want omar's stored over jane's", later)
		}
		seat := h.restart("tracker", restartSeat, h.now(), "omar-ali")
		if seat.Seat != restartSeat || seat.By != "omar-ali" || seat.Version == later.Version {
			h.t.Fatalf("one seat's restart = %+v, want a record of its own", seat)
		}
		h.jump(time.Hour)
		now, err := coord.ReadStoreNow[coord.InPositions](h.ctx, h.f)
		if err != nil {
			h.t.Fatalf("ReadStoreNow: %v", err)
		}
		entry := coord.MCPRestartEntry("tracker", restartSeat)
		read, found, err := h.f.MCPRestart(h.ctx, entry)
		if err != nil || !found || read.Version != seat.Version || read.Seat != restartSeat || read.Ask != seat.Ask {
			h.t.Fatalf("MCPRestart(%s) = %+v (found %v, %v), want omar's", entry, read, found, err)
		}
		server, found, _ := h.f.MCPRestart(h.ctx, "tracker")
		if !found || server.Ask != later.Ask {
			h.t.Fatalf("the server's own record = %+v (found %v), want omar's", server, found)
		}
		listed, err := h.f.ListMCPRestarts(h.ctx)
		if err != nil || len(listed) != 2 {
			h.t.Fatalf("ListMCPRestarts = %+v, %v; want the server's and the seat's", listed, err)
		}
		// THE REGISTER'S STAMP, on its own clock: an hour of that clock
		// later, each record has stood the hour.
		for what, r := range map[string]coord.MCPRestart{"read": read, "server's": server,
			"first listed": listed[0], "second listed": listed[1]} {
			if !r.StoredAt.StoodFor(now, time.Hour) {
				h.t.Errorf("the %s record's stamp %v has not stood an hour by the register's clock %v",
					what, r.StoredAt, now)
			}
		}
		// Removal is at the version read, so a remove that read an older
		// record cannot take a newer one away.
		if gone, err := h.f.DeleteMCPRestart(h.ctx, entry, first.Version); err != nil || gone {
			h.t.Fatalf("a remove at another record's version = (%v, %v), want a lost race", gone, err)
		}
		if gone, err := h.f.DeleteMCPRestart(h.ctx, entry, 0); err != nil || gone {
			h.t.Fatalf("a remove with no version = (%v, %v), want a lost race", gone, err)
		}
		if gone, err := h.f.DeleteMCPRestart(h.ctx, entry, seat.Version); err != nil || !gone {
			h.t.Fatalf("a remove at the current version = (%v, %v)", gone, err)
		}
		if _, found, _ := h.f.MCPRestart(h.ctx, entry); found {
			h.t.Fatal("a removed restart still reads")
		}
		h.restart("tracker", restartSeat, h.now(), "jane-doe")
	},
}, {
	name: "an MCP restart names its server, instant, ask and author",
	fn: func(h *fleetHarness) {
		ask := uuid.New()
		for _, bad := range []coord.MCPRestart{
			{At: h.now(), Ask: ask, By: "jane-doe", ByKind: iam.ActorHuman},
			{Server: "a@b", At: h.now(), Ask: ask, By: "jane-doe", ByKind: iam.ActorHuman},
			{Server: "tracker", Ask: ask, By: "jane-doe", ByKind: iam.ActorHuman},
			{Server: "tracker", At: h.now(), By: "jane-doe", ByKind: iam.ActorHuman},
			{Server: "tracker", At: h.now(), Ask: ask, ByKind: iam.ActorHuman},
			{Server: "tracker", At: h.now(), Ask: ask, By: "jane-doe"},
		} {
			if _, err := h.f.PutMCPRestart(h.ctx, bad); err == nil {
				h.t.Errorf("PutMCPRestart(%+v) was accepted", bad)
			}
		}
		if all, _ := h.f.ListMCPRestarts(h.ctx); len(all) != 0 {
			h.t.Errorf("a refused restart left %+v behind", all)
		}
	},
}, {
	// Every node builds its copy from this: the records that exist, the
	// marker, then each change, a removal included.
	name: "an MCP restart watch sees a restart and its removal, and lists by entry",
	fn: func(h *fleetHarness) {
		h.restart("wiki", uuid.Nil, h.now(), "jane-doe")
		h.restart("chat", restartSeat, h.now(), "jane-doe")
		all, err := h.f.ListMCPRestarts(h.ctx)
		if err != nil || len(all) != 2 || all[0].Server != "chat" || all[0].Seat != restartSeat ||
			all[1].Server != "wiki" {
			h.t.Fatalf("ListMCPRestarts = %+v, %v; want chat's seat then wiki", all, err)
		}

		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchMCPRestarts(ctx)
		if err != nil {
			h.t.Fatalf("WatchMCPRestarts: %v", err)
		}
		for _, want := range []string{coord.MCPRestartEntry("chat", restartSeat), "wiki"} {
			if u := next(h, updates, "restart"); u.Entry != want || u.Restart == nil || u.Current {
				h.t.Fatalf("update = %+v, want %s's existing restart", u, want)
			}
		}
		if u := next(h, updates, "restart"); !u.Current {
			h.t.Fatalf("update = %+v, want the marker", u)
		}
		stored := h.restart("tracker", uuid.Nil, h.now(), "omar-ali")
		u := next(h, updates, "restart")
		if u.Entry != "tracker" || u.Restart == nil || u.Restart.Version != stored.Version ||
			u.Restart.Server != "tracker" || u.Restart.Seat != uuid.Nil || u.Restart.Ask != stored.Ask ||
			u.Restart.StoredAt.IsZero() {
			h.t.Fatalf("update after a restart = %+v, want tracker's as stored, its ask and its stamp", u)
		}
		if gone, err := h.f.DeleteMCPRestart(h.ctx, "tracker", stored.Version); err != nil || !gone {
			h.t.Fatalf("DeleteMCPRestart = (%v, %v)", gone, err)
		}
		if u = next(h, updates, "restart"); u.Entry != "tracker" || u.Restart != nil {
			h.t.Fatalf("update after a removal = %+v, want tracker's removed", u)
		}
	},
}}
