package coordtest

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// someInstructions are instructions the contract stores, carrying the
// characters an HTML escaping encoder would rewrite.
const someInstructions = `{"length":"brief","text":"Say <it> & stop, ünïcode"}`

var instructionsCases = []fleetCase{
	{name: "instructions are saved only at the revision read, and read back in their own bytes", fn: func(h *fleetHarness) {
		save := func(handle, doc string, revision uint64) (uint64, bool) {
			h.t.Helper()
			landed, ok, err := h.f.SaveSeatInstructions(h.ctx, handle, json.RawMessage(doc), h.now(), revision)
			if err != nil {
				h.t.Fatalf("SaveSeatInstructions(%s at %d): %v", handle, revision, err)
			}
			return landed, ok
		}
		first, ok := save("pm", someInstructions, 0)
		if !ok || first == 0 {
			h.t.Fatalf("the first save answered %d, %v", first, ok)
		}
		if _, created := save("pm", `{}`, 0); created {
			h.t.Fatal("a create landed over stored instructions")
		}
		s, revision, found, err := h.f.SeatInstructions(h.ctx, "pm")
		if err != nil || !found || revision != first || string(s.Instructions) != someInstructions {
			h.t.Fatalf("read back %s at %d (%v, %v), want them as saved at %d",
				s.Instructions, revision, found, err, first)
		}
		if _, ok := save("pm", `{}`, first); !ok {
			h.t.Fatal("a save at the revision read was refused")
		}
		if _, ok := save("pm", someInstructions, first); ok {
			h.t.Fatal("a save at a revision that moved landed")
		}
		if _, _, found, _ := h.f.SeatInstructions(h.ctx, "sre"); found {
			h.t.Fatal("one seat's save gave another instructions")
		}
	}},

	{name: "instructions the contract refuses are never stored", fn: func(h *fleetHarness) {
		for name, doc := range map[string]string{
			"an array":       `[]`,
			"null":           `null`,
			"not JSON":       `{"text":`,
			"past the bound": `{"text":"` + strings.Repeat("x", coord.MaxAssistantInstructionsBytes) + `"}`,
		} {
			_, ok, err := h.f.SaveSeatInstructions(h.ctx, "pm", json.RawMessage(doc), h.now(), 0)
			if !errors.Is(err, coord.ErrInvalidAssistantInstructions) || ok {
				h.t.Errorf("%s saved (%v, %v), want ErrInvalidAssistantInstructions", name, ok, err)
			}
		}
		if _, _, err := h.f.SaveSeatInstructions(h.ctx, "", json.RawMessage(`{}`), h.now(), 0); err == nil {
			h.t.Error("instructions were saved for no seat")
		}
	}},

	{name: "instructions are forgotten only once marked for the grace on the register's clock, keeping the mark across saves", fn: func(h *fleetHarness) {
		first, _, saveErr := h.f.SaveSeatInstructions(h.ctx, "pm", json.RawMessage(someInstructions), h.now(), 0)
		if saveErr != nil {
			h.t.Fatal(saveErr)
		}
		// NEVER FOUND MISSING: not even no grace forgets them.
		if gone, err := h.f.ForgetSeatInstructions(h.ctx, "pm", 0); err != nil || gone {
			h.t.Fatalf("unmarked instructions forgotten (%v, %v)", gone, err)
		}
		if exists, err := h.f.SetSeatInstructionsAbsence(h.ctx, "pm", true); err != nil || !exists {
			h.t.Fatalf("SetSeatInstructionsAbsence = (%v, %v)", exists, err)
		}
		_, marked, _, _ := h.f.SeatInstructions(h.ctx, "pm")
		if marked <= first {
			h.t.Fatalf("the mark left the revision at %d", marked)
		}
		listed, listErr := h.f.SeatInstructionsOwners(h.ctx)
		if listErr != nil || len(listed) != 1 || !listed[0].Absence.Absent || listed[0].Absence.Since.IsZero() {
			h.t.Fatalf("owners read %v (%v), want pm absent since the register's stamp", listed, listErr)
		}
		h.jump(time.Hour - time.Minute)
		if _, ok, err := h.f.SaveSeatInstructions(h.ctx, "pm", json.RawMessage(`{}`), h.now(), marked); err != nil || !ok {
			h.t.Fatalf("a save at the marked revision = (%v, %v)", ok, err)
		}
		owners, listErr := h.f.SeatInstructionsOwners(h.ctx)
		if want := []coord.SeatInstructionsOwner{{Handle: "pm", Absence: listed[0].Absence}}; listErr != nil ||
			!slices.EqualFunc(owners, want, func(a, b coord.SeatInstructionsOwner) bool {
				return a.Handle == b.Handle && a.Absence.Absent == b.Absence.Absent && a.Absence.Since.Equal(b.Absence.Since)
			}) {
			h.t.Fatalf("owners read %v (%v), want %v carried across the save", owners, listErr, want)
		}
		if gone, err := h.f.ForgetSeatInstructions(h.ctx, "pm", time.Hour); err != nil || gone {
			h.t.Fatalf("instructions marked a minute short of the grace forgotten (%v, %v)", gone, err)
		}
		h.jump(time.Minute)
		if gone, err := h.f.ForgetSeatInstructions(h.ctx, "pm", time.Hour); err != nil || !gone {
			h.t.Fatalf("instructions marked for the grace kept (%v, %v)", gone, err)
		}
		if _, _, found, _ := h.f.SeatInstructions(h.ctx, "pm"); found {
			h.t.Fatal("forgotten instructions still read")
		}
	}},
}
