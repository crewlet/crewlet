package coordtest

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// aBoard is a board the contract stores, carrying the characters an HTML
// escaping encoder would rewrite, so a round trip that changed its bytes shows.
const aBoard = `{"widgets":[{"id":"n-1","kind":"note","text":"a <b> & c, ünïcode"}]}`

func (h *fleetHarness) saveHomeBoard(handle, board string, revision uint64) (uint64, bool) {
	h.t.Helper()
	landed, ok, err := h.f.SaveHomeBoard(h.ctx, handle, json.RawMessage(board), h.now(), revision)
	if err != nil {
		h.t.Fatalf("SaveHomeBoard(%s at %d): %v", handle, revision, err)
	}
	return landed, ok
}

func (h *fleetHarness) homeBoard(handle string) (coord.HomeBoard, uint64, bool) {
	h.t.Helper()
	b, revision, found, err := h.f.HomeBoard(h.ctx, handle)
	if err != nil {
		h.t.Fatalf("HomeBoard(%s): %v", handle, err)
	}
	return b, revision, found
}

func (h *fleetHarness) homeBoardOwners() []coord.HomeBoardOwner {
	h.t.Helper()
	owners, err := h.f.HomeBoardOwners(h.ctx)
	if err != nil {
		h.t.Fatalf("HomeBoardOwners: %v", err)
	}
	return owners
}

func (h *fleetHarness) forgetHomeBoard(handle string, grace time.Duration, want bool) {
	h.t.Helper()
	gone, err := h.f.ForgetHomeBoard(h.ctx, handle, grace)
	if err != nil || gone != want {
		h.t.Fatalf("ForgetHomeBoard(%s, %v) = (%v, %v), want %v", handle, grace, gone, err, want)
	}
}

func (h *fleetHarness) markHomeBoard(handle string, absent bool) bool {
	h.t.Helper()
	exists, err := h.f.SetHomeBoardAbsence(h.ctx, handle, absent)
	if err != nil {
		h.t.Fatalf("SetHomeBoardAbsence(%s, %v): %v", handle, absent, err)
	}
	return exists
}

// boardMark is handle's listed absence mark, failing unless one board is listed.
func (h *fleetHarness) boardMark(handle string) coord.Absence[coord.InPositions] {
	h.t.Helper()
	got := h.homeBoardOwners()
	if len(got) != 1 || got[0].Handle != handle {
		h.t.Fatalf("HomeBoardOwners answered %v, want %s alone", got, handle)
	}
	return got[0].Absence
}

var homeBoardCases = []fleetCase{
	{name: "a board is saved only at the revision read, and reads back in its own bytes", fn: func(h *fleetHarness) {
		if _, revision, found := h.homeBoard("pm"); found || revision != 0 {
			h.t.Fatalf("an unsaved board read as found %v at %d", found, revision)
		}
		first, ok := h.saveHomeBoard("pm", aBoard, 0)
		if !ok || first == 0 {
			h.t.Fatalf("the first save answered %d, %v", first, ok)
		}
		// ZERO IS "NONE IS STORED": a second screen creating one loses.
		if _, created := h.saveHomeBoard("pm", `{"widgets":[]}`, 0); created {
			h.t.Fatal("a create landed over a stored board")
		}
		b, revision, found := h.homeBoard("pm")
		if !found || revision != first || string(b.Board) != aBoard || !b.UpdatedAt.Equal(h.now()) {
			h.t.Fatalf("read back %s at %d (%v, saved %v), want the board as saved at %d",
				b.Board, revision, found, b.UpdatedAt, first)
		}
		second, ok := h.saveHomeBoard("pm", `{"widgets":[]}`, first)
		if !ok || second <= first {
			h.t.Fatalf("a save at the revision read answered %d, %v, want past %d", second, ok, first)
		}
		// AN OLDER SCREEN would put back what this one removed.
		if _, ok := h.saveHomeBoard("pm", aBoard, first); ok {
			h.t.Fatal("a save at a revision that moved landed")
		}
		if b, revision, _ := h.homeBoard("pm"); revision != second || string(b.Board) != `{"widgets":[]}` {
			h.t.Fatalf("after a refused save the board reads %s at %d, want the second save's", b.Board, revision)
		}
		if _, revision, found := h.homeBoard("sre"); found || revision != 0 {
			h.t.Fatal("one seat's save gave another a board")
		}
	}},

	{name: "a board the contract refuses is never stored", fn: func(h *fleetHarness) {
		for name, board := range map[string]string{
			"an array":       `[{"widgets":[]}]`,
			"null":           `null`,
			"not JSON":       `{"widgets":`,
			"no widgets":     `{"layout":[]}`,
			"widgets object": `{"widgets":{}}`,
			"past the bound": `{"widgets":["` + strings.Repeat("x", coord.MaxHomeBoardBytes) + `"]}`,
		} {
			_, ok, err := h.f.SaveHomeBoard(h.ctx, "pm", json.RawMessage(board), h.now(), 0)
			if !errors.Is(err, coord.ErrInvalidHomeBoard) || ok {
				h.t.Errorf("%s saved (%v, %v), want ErrInvalidHomeBoard", name, ok, err)
			}
		}
		if got := h.homeBoardOwners(); len(got) != 0 {
			h.t.Fatalf("refused boards were stored: %v", got)
		}
	}},

	{name: "a save keeps the absence mark, which only the reconcile moves", fn: func(h *fleetHarness) {
		first, _ := h.saveHomeBoard("pm", aBoard, 0)
		if !h.markHomeBoard("pm", true) {
			h.t.Fatal("SetHomeBoardAbsence found no board just saved")
		}
		// THE MARK MOVES THE REVISION, so a screen holding the old one rereads.
		_, marked, _ := h.homeBoard("pm")
		if _, ok := h.saveHomeBoard("pm", `{"widgets":[]}`, first); ok || marked <= first {
			h.t.Fatalf("a save at the revision before the mark landed (mark at %d, read at %d)", marked, first)
		}
		mark := h.boardMark("pm")
		if !mark.Absent || mark.Since.IsZero() {
			h.t.Fatalf("the marked board lists %+v, want absent since the register's stamp", mark)
		}
		// A SAVE FROM A NODE STILL ON AN OLDER REVISION is no evidence the
		// seat is back: only the reconcile, reading the fleet's, clears it,
		// and the save carries the mark's stamp rather than taking its own.
		h.jump(time.Hour)
		if _, ok := h.saveHomeBoard("pm", `{"widgets":[]}`, marked); !ok {
			h.t.Fatal("a save at the marked revision was refused")
		}
		if got := h.boardMark("pm"); !got.Absent || !got.Since.Equal(mark.Since) {
			h.t.Fatalf("after a save the mark reads %+v, want %+v carried", got, mark)
		}
	}},

	// THE GRACE RUNS ON THE REGISTER'S CLOCK (ADR-0210), from the stamp of
	// the revision that set the mark: no sweeper's clock enters it.
	//
	// Mutation: judge the mark against a caller's instant, or forget at
	// grace minus a minute, and this is red.
	{name: "a board is forgotten only once marked for the grace on the register's clock", fn: func(h *fleetHarness) {
		h.saveHomeBoard("pm", aBoard, 0)
		if mark := h.boardMark("pm"); mark.Absent || !mark.Since.IsZero() {
			h.t.Fatalf("an unmarked board lists %+v, want no absence", mark)
		}
		h.saveHomeBoard("ceo", aBoard, 0)
		// A JUMP MOVES ONLY THE JUDGING CLOCK on coord/kv, so every jump
		// follows the mark it ages.
		h.markHomeBoard("pm", true)
		h.forgetHomeBoard("pm", time.Hour, false)
		h.jump(time.Hour - time.Minute)
		h.forgetHomeBoard("pm", time.Hour, false)
		h.jump(time.Minute)
		h.forgetHomeBoard("pm", time.Hour, true)
		h.forgetHomeBoard("pm", time.Hour, false)
		if _, _, found := h.homeBoard("pm"); found {
			h.t.Fatal("a forgotten board still reads")
		}
		// NEVER FOUND MISSING: no grace forgets it.
		h.forgetHomeBoard("ceo", time.Hour, false)
		if got := h.boardMark("ceo"); got.Absent {
			h.t.Fatalf("a board never marked lists %+v", got)
		}
	}},

	{name: "a board's absence keeps its first sighting, and a return clears it", fn: func(h *fleetHarness) {
		h.saveHomeBoard("pm", aBoard, 0)
		h.markHomeBoard("pm", true)
		first := h.boardMark("pm")
		h.jump(time.Hour)
		h.markHomeBoard("pm", true)
		if got := h.boardMark("pm"); !got.Since.Equal(first.Since) {
			h.t.Fatalf("after a second sighting the mark is %+v, want the first, %+v", got, first)
		}
		h.markHomeBoard("pm", false)
		if got := h.boardMark("pm"); got.Absent || !got.Since.IsZero() {
			h.t.Fatalf("a cleared absence lists as %+v", got)
		}
		// A CLEARED MARK CANNOT BE FORGOTTEN ON: a peer found the seat back.
		h.jump(2 * time.Hour)
		h.forgetHomeBoard("pm", time.Hour, false)
		if b, _, found := h.homeBoard("pm"); !found || string(b.Board) != aBoard {
			h.t.Fatalf("a seat found back lost its board: %s (%v)", b.Board, found)
		}
	}},

	{name: "an absence is marked only on a board that exists", fn: func(h *fleetHarness) {
		if h.markHomeBoard("nobody", true) {
			h.t.Fatal("SetHomeBoardAbsence reported a board for a seat that saved none")
		}
		if got := h.homeBoardOwners(); len(got) != 0 {
			h.t.Fatalf("marking an absence created a board: %v", got)
		}
	}},

	{name: "a board forgotten and saved again lands past every revision it reported", fn: func(h *fleetHarness) {
		h.saveHomeBoard("pm", aBoard, 0)
		h.markHomeBoard("pm", true)
		_, marked, _ := h.homeBoard("pm")
		h.jump(time.Hour)
		h.forgetHomeBoard("pm", time.Hour, true)
		// A SCREEN STILL HOLDING THE OLD REVISION must lose, not win against
		// a board it never read.
		if _, ok := h.saveHomeBoard("pm", aBoard, marked); ok {
			h.t.Fatal("a save at a forgotten board's revision landed")
		}
		again, ok := h.saveHomeBoard("pm", aBoard, 0)
		if !ok || again <= marked {
			h.t.Fatalf("the board saved again landed at %d (%v), want past %d", again, ok, marked)
		}
		if got := h.boardMark("pm"); got.Absent || !got.Since.IsZero() {
			h.t.Fatalf("the board saved again lists %+v, want no absence", got)
		}
	}},

	{name: "of saves from several nodes at one revision exactly one lands", fn: func(h *fleetHarness) {
		read, _ := h.saveHomeBoard("pm", aBoard, 0)
		nodes := h.nodes(4)
		var wg sync.WaitGroup
		landed := make(chan uint64, len(nodes))
		for i, node := range nodes {
			wg.Go(func() {
				board := `{"widgets":[],"by":` + itoa(i) + `}`
				revision, ok, err := node.SaveHomeBoard(h.ctx, "pm", json.RawMessage(board), h.now(), read)
				if err != nil {
					h.t.Errorf("node %d's save failed: %v", i, err)
				}
				if ok {
					landed <- revision
				}
			})
		}
		wg.Wait()
		close(landed)
		var won []uint64
		for revision := range landed {
			won = append(won, revision)
		}
		if len(won) != 1 {
			h.t.Fatalf("%d saves at revision %d landed (%v), want exactly one", len(won), read, won)
		}
		if _, revision, _ := h.homeBoard("pm"); revision != won[0] {
			h.t.Fatalf("the board reads at %d, want the one save that landed, %d", revision, won[0])
		}
	}},

	{name: "every Home board verb needs its seat", fn: func(h *fleetHarness) {
		if _, _, _, err := h.f.HomeBoard(h.ctx, ""); err == nil {
			h.t.Error("a board was read for no seat")
		}
		if _, _, err := h.f.SaveHomeBoard(h.ctx, "", json.RawMessage(aBoard), h.now(), 0); err == nil {
			h.t.Error("a board was saved for no seat")
		}
		if _, err := h.f.SetHomeBoardAbsence(h.ctx, "", true); err == nil {
			h.t.Error("an absence was marked for no seat")
		}
		if _, err := h.f.ForgetHomeBoard(h.ctx, "", time.Hour); err == nil {
			h.t.Error("a board was forgotten for no seat")
		}
	}},
}
