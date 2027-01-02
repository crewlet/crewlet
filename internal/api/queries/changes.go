package queries

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// ChangesPage is how many changes one answer holds, the newest: past it, the window is
// the question to narrow.
const ChangesPage = 100

// changesSpan is how far back from its end a window with no start goes: what broke
// something is most often what moved the same day.
const changesSpan = 24 * time.Hour

// ChangeKind is what sort of thing changed.
type ChangeKind string

const (
	// ChangeCompany is a revision of the company's configuration that began to serve.
	ChangeCompany ChangeKind = "company"
	// ChangeNode is a node's release, a setting of its own file, or a harness's release
	// on it ([types.NodeChanged]).
	ChangeNode ChangeKind = "node"
	// ChangeStart is a node that started, which is when its file and its release move.
	ChangeStart ChangeKind = "start"
	// ChangeOrder is a node a person told to restart, to drain, to stop, to start or to change its
	// settings, or removed or had back ([types.NodeOrdered]), and what was done about a server that
	// joins ([types.NodeJoinActed]).
	ChangeOrder ChangeKind = "order"
	// ChangeFleet is what the whole fleet has one value of, changed ([types.FleetSettingsChanged]), or a store that its files
	// are to go on without ([types.ObjectStoreGivenUp]).
	ChangeFleet ChangeKind = "fleet"
	// ChangeKey is the key that the whole fleet encrypts under: another one that somebody asked for, or that came into use
	// ([types.FleetKeyActed]).
	ChangeKey ChangeKind = "key"
)

// ChangeKinds is every kind.
var ChangeKinds = []ChangeKind{ChangeCompany, ChangeNode, ChangeStart, ChangeOrder, ChangeFleet, ChangeKey}

// Valid reports whether k is one this build answers with.
func (k ChangeKind) Valid() bool { return slices.Contains(ChangeKinds, k) }

// ChangesAnswer is what changed under the company between two instants: its own
// configuration, what each node runs on, each node's starts, what a person told it to
// do and what the whole fleet has one of, newest first.
type ChangesAnswer struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	// KeptFrom is how far back the event log reaches: of a window that ends before it,
	// what changed is no longer known, which an empty list alone reads as nothing having.
	KeptFrom time.Time   `json:"kept_from"`
	Changes  []ChangeRow `json:"changes"`
	// More is whether the window holds more than are listed, all of them older.
	More bool `json:"more"`
	// Coverage is which nodes' event logs it was read from.
	Coverage eventfan.Coverage `json:"coverage"`
}

// ChangeRow is one of them, from its event-log row.
type ChangeRow struct {
	// ID is the event's.
	ID   string     `json:"id"`
	At   time.Time  `json:"at"`
	Kind ChangeKind `json:"kind"`
	// Node is the node it happened on, "" for the company's configuration, the
	// fleet's settings and its key, which are every node's.
	Node string `json:"node"`
	// Author is who activated the revision, gave the order or changed what the fleet
	// has one of, and Revision the revision's id, each "" for anything a node says of itself.
	Author   string `json:"author" untrusted:"name"`
	Revision string `json:"revision"`
	// Said is what changed, in one sentence: a revision's summary is its author's words,
	// and a setting's value whatever the file holds.
	Said string `json:"said" untrusted:"fence"`
}

// changes answers what changed in the window p names, by default the day before now.
func (s Sources) changes(ctx context.Context, p Params) (any, error) {
	since, err := instantParam(p, "since")
	if err != nil {
		return nil, err
	}
	until, err := instantParam(p, "until")
	if err != nil {
		return nil, err
	}
	// A WINDOW WITH NO END IS ASKED FOR WITH NONE: a node whose clock runs ahead of this
	// one's dates its newest change past this one's now.
	end := cmp.Or(until, s.clock())
	if since.IsZero() {
		since = end.Add(-changesSpan)
	}
	if !end.After(since) {
		return nil, fmt.Errorf("%w: until (%s) is not after since (%s)", ErrBadParams,
			end.Format(time.RFC3339), since.Format(time.RFC3339))
	}
	out := ChangesAnswer{Since: since, Until: end, Changes: []ChangeRow{}}
	var asked eventfan.Listing
	refused := false
	for i, of := range []struct {
		kind  ChangeKind
		event string
		// failed narrows them to whether the record says a failure, nil for either.
		failed *bool
	}{
		{ChangeCompany, types.ConfigRevisionActivated{}.EventType(), nil},
		{ChangeNode, types.NodeChanged{}.EventType(), nil},
		{ChangeStart, types.OrgStarted{}.EventType(), nil},
		// WHAT WAS REFUSED CHANGED NOTHING.
		{ChangeOrder, types.NodeOrdered{}.EventType(), &refused},
		{ChangeOrder, types.NodeJoinActed{}.EventType(), &refused},
		{ChangeFleet, types.FleetSettingsChanged{}.EventType(), &refused},
		{ChangeFleet, types.ObjectStoreGivenUp{}.EventType(), &refused},
		{ChangeKey, types.FleetKeyActed{}.EventType(), &refused},
	} {
		// AT ONE INSTANT, the first page's: floors a moment apart are windows of their own.
		listed, read, err := s.Events.List(ctx, store.ListQuery{Type: of.event, Since: since, Until: until,
			Failed: of.failed, Limit: ChangesPage, FloorAt: asked.FloorAt, At: asked.At})
		if err != nil {
			return nil, err
		}
		if out.More = out.More || listed.More; i == 0 {
			asked, out.Coverage = listed, read
			out.KeptFrom = listed.FloorAt.Add(-store.EventHistory).UTC()
		} else {
			out.Coverage = out.Coverage.And(read)
		}
		for _, rec := range listed.Rows {
			out.Changes = append(out.Changes, changeRow(of.kind, rec))
		}
	}
	slices.SortFunc(out.Changes, func(a, b ChangeRow) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID))
	})
	// A PAGE OF THEM TOGETHER, as [Sources.backupHistory] cuts its own.
	if len(out.Changes) > ChangesPage {
		out.Changes, out.More = out.Changes[:ChangesPage], true
	}
	return out, nil
}

// changeRow is one row of the answer.
func changeRow(kind ChangeKind, rec store.EventRecord) ChangeRow {
	row := ChangeRow{ID: rec.ID, At: rec.Time.UTC(), Kind: kind, Said: rec.Summary}
	switch kind {
	case ChangeCompany:
		row.Author, row.Revision = rec.Source, rec.Tags["revision_id"]
	case ChangeStart:
		// ITS OWN SUMMARY NAMES THE COMPANY, whose every node starts under that name.
		row.Node, row.Said = rec.Tags["node"], "Started"
	case ChangeOrder:
		row.Node, row.Author = rec.Tags["ordered_node"], rec.Actor
	case ChangeFleet, ChangeKey: // Of no node, and least of the one that took the request.
		row.Author = rec.Actor
	default:
		row.Node = rec.Tags["node"]
	}
	return row
}
