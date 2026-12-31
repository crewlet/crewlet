package coordtest

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- how far the company's files have come ---------------------------------- //

// movedTo is how far node saw the files come by the record of where they are at of, with every part that there is.
func movedTo(h *fleetHarness, version, of uint64, node string) coord.FilesMove {
	return coord.FilesMove{Of: 1<<53 + 1, Record: of, Done: true, Since: h.now(), Waits: "a <member> is away", GoesBy: true,
		Node: node, At: h.now().Add(time.Second), Version: version,
		Pass: &coord.FilesPass{Record: of, Held: coord.FilesAmount{Files: 1, Bytes: 1<<53 + 1}, Copied: coord.FilesAmount{Files: 2, Bytes: 3},
			Damaged: coord.FilesFound{Count: 2, First: []string{"ENG/plan.md", "ENG/<b>.md"}},
			Failed:  coord.FilesFound{Count: 9, First: []string{"ENG/c.md"}}, Lost: coord.FilesFound{Count: 1, First: []string{"ENG/d.md"}},
			Ended: h.now().Add(-time.Minute)},
		Emptying: &coord.FilesEmptying{Bytes: 1<<53 + 1, From: fleetAt(h.now()).DeadlineIn(time.Hour), Waits: "\"ENG/<b>.md\" is only there"}}
}

var filesMoveCases = []fleetCase{{
	// THE NEXT NODE GOES ON FROM WHAT THE LAST ONE SAW, since when among it, and one that wrote meanwhile is not written over.
	name: "how far the company's files have come is written only at the version read",
	fn: func(h *fleetHarness) {
		if none, found, err := h.f.FilesMove(h.ctx); err != nil || found || none.Version != 0 {
			h.t.Fatalf("an empty store says how far they have come: (%+v, %t, %v)", none, found, err)
		}
		said := movedTo(h, 0, 7, "node-a")
		for _, at := range []*time.Time{&said.Since, &said.At, &said.Pass.Ended} { // By a node of another zone, which is nobody's concern.
			*at = at.In(time.FixedZone("east", 3600))
		}
		stored, ok, err := h.f.SetFilesMove(h.ctx, said)
		if err != nil || !ok || stored.Version == 0 {
			h.t.Fatalf("SetFilesMove = (%+v, %v, %v)", stored, ok, err)
		}
		for _, stale := range []uint64{0, stored.Version + 1} {
			if _, over, overErr := h.f.SetFilesMove(h.ctx, movedTo(h, stale, 7, "node-b")); overErr != nil || over {
				h.t.Fatalf("a write at version %d wrote over it: (%v, %v)", stale, over, overErr)
			}
		}
		held, found, err := h.f.FilesMove(h.ctx)
		want := movedTo(h, stored.Version, 7, "node-a")
		if err != nil || !found || !reflect.DeepEqual(held, want) {
			h.t.Fatalf("FilesMove = (%+v, %v, %v), want %+v", held, found, err, want)
		}
		held.Pass.Copied.Files, held.Pass.Damaged.First[0], held.Emptying.Bytes = 3, "another", 4
		if again, _, readErr := h.f.FilesMove(h.ctx); readErr != nil || !reflect.DeepEqual(again, want) {
			h.t.Errorf("what a reader changes for itself comes to be stored: %+v (%v)", again, readErr)
		}
		if held, ok, err = h.f.SetFilesMove(h.ctx, held); err != nil || !ok || held.Version == stored.Version || held.Pass.Copied.Files != 3 {
			h.t.Fatalf("SetFilesMove at its version = (%+v, %v, %v)", held, ok, err)
		}
	},
}, {
	// WHAT A LATER BUILD SAYS STAYS, on the record, on its last look and on what is emptied: during an upgrade a node that is still
	// on the older one may be the next to write, and has no look of its own to say instead.
	name: "what a later build says of how far the files have come is written back",
	fn: func(h *fleetHarness) {
		later := map[string]json.RawMessage{"weather": json.RawMessage(`{"is":"mild"}`)}
		said := movedTo(h, 0, 7, "node-a")
		said.Extra, said.Pass.Extra, said.Emptying.Extra = later, later, later
		if _, ok, err := h.f.SetFilesMove(h.ctx, said); err != nil || !ok {
			h.t.Fatalf("SetFilesMove = (%v, %v)", ok, err)
		}
		held, _, err := h.f.FilesMove(h.ctx)
		if err != nil || held.Pass == nil || !reflect.DeepEqual(held.Extra, later) || !reflect.DeepEqual(held.Pass.Extra, later) ||
			held.Emptying == nil || !reflect.DeepEqual(held.Emptying.Extra, later) {
			h.t.Errorf("it holds %+v (%v), want what the later build said", held, err)
		}
	},
}, {
	// REFUSED BEFORE ANYTHING IS STORED: a word of nobody's, and more than the record has room for.
	name: "how far the files have come refuses what takes too much or is nobody's word",
	fn: func(h *fleetHarness) {
		for name, spoil := range map[string]func(m *coord.FilesMove){
			"no node":               func(m *coord.FilesMove) { m.Node = "" },
			"no instant":            func(m *coord.FilesMove) { m.At = time.Time{} },
			"a wide sentence":       func(m *coord.FilesMove) { m.Waits = strings.Repeat("<", coord.MaxFilesMoveWaitsBytes/6+1) },
			"another of the rest":   func(m *coord.FilesMove) { m.Emptying.Waits = strings.Repeat("<", coord.MaxFilesMoveWaitsBytes/6+1) },
			"more names than files": func(m *coord.FilesMove) { m.Pass.Lost.Count = 0 },
			"too many names": func(m *coord.FilesMove) {
				m.Pass.Damaged = coord.FilesFound{Count: 9, First: make([]string, coord.MaxFilesNamed+1)}
			},
			"a wide name": func(m *coord.FilesMove) {
				m.Pass.Failed.First = []string{strings.Repeat("<", coord.MaxFilesNamedBytes/6+1)}
			},
		} {
			bad := movedTo(h, 0, 7, "node-a")
			spoil(&bad)
			if _, _, err := h.f.SetFilesMove(h.ctx, bad); !errors.Is(err, coord.ErrInvalidFilesMove) {
				h.t.Errorf("with %s = %v, want it refused", name, err)
			}
		}
		if _, found, err := h.f.FilesMove(h.ctx); err != nil || found {
			h.t.Errorf("a refused write left a record behind: (%t, %v)", found, err)
		}
	},
}}
