package coordtest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- the settings of the whole fleet --------------------------------------- //

// setFleet is settings, as Ada set them, over what was read at version.
func setFleet(h *fleetHarness, version uint64, settings string) coord.FleetSettings {
	return coord.FleetSettings{Settings: json.RawMessage(settings), By: "ada", ByKind: iam.ActorHuman,
		OperatorID: "ada", At: h.now(), Version: version}
}

// comeTo is how far node saw the fleet come to the settings read at of.
func comeTo(h *fleetHarness, version, of uint64, node string) coord.FleetSettingsState {
	return coord.FleetSettingsState{Of: of, Node: node, At: h.now(), Version: version,
		Settings: map[string]coord.FleetSettingState{"stream.replicas": {Is: json.RawMessage(`1`), Streams: 3,
			Done: 2, Since: h.now(), Waits: "a <member> is away"}}}
}

var fleetSettingsCases = []fleetCase{{
	// OF TWO WHO CHANGE THEM AT ONCE, ONE IS TOLD: the second one's write was made of settings
	// that the first one's changed meanwhile.
	name: "the fleet's settings are written only at the version read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.FleetSettings(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads settings found=%t (%v)", found, err)
		}
		first := setFleet(h, 0, `{"stream":{"replicas":3}}`)
		stored, ok, err := h.f.SetFleetSettings(h.ctx, first)
		if err != nil || !ok || stored.Version == 0 {
			h.t.Fatalf("SetFleetSettings = (%+v, %v, %v)", stored, ok, err)
		}
		if _, over, overErr := h.f.SetFleetSettings(h.ctx, setFleet(h, 0, `{}`)); overErr != nil || over {
			h.t.Fatalf("a write that read none wrote over them: (%v, %v)", over, overErr)
		}
		moved, ok, err := h.f.SetFleetSettings(h.ctx, setFleet(h, stored.Version, `{"stream":{"replicas":1}}`))
		if err != nil || !ok || moved.Version == stored.Version {
			h.t.Fatalf("SetFleetSettings at their version = (%+v, %v, %v)", moved, ok, err)
		}
		if _, stale, staleErr := h.f.SetFleetSettings(h.ctx, stored); staleErr != nil || stale {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", stale, staleErr)
		}
		held, found, err := h.f.FleetSettings(h.ctx)
		if err != nil || !found || !reflect.DeepEqual(held, moved) || string(held.Settings) != `{"stream":{"replicas":1}}` ||
			held.By != "ada" || held.ByKind != iam.ActorHuman || !held.At.Equal(h.now()) {
			h.t.Fatalf("FleetSettings = (%+v, %v, %v), want the last write", held, found, err)
		}
	},
}, {
	// EVERY NODE HEARS OF A CHANGE: the settings as they stand, the marker, then the writes, each taken here before
	// the next is made, since a reader that is behind may be handed the last alone.
	name: "every watch sees the fleet's settings and each change of them",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchFleetSettings(ctx)
		if err != nil {
			h.t.Fatalf("WatchFleetSettings: %v", err)
		}
		if u := next(h, updates, "fleet settings"); !u.Current || u.Settings != nil {
			h.t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
		}
		sees := func(want coord.FleetSettings) {
			h.t.Helper()
			u := next(h, updates, "fleet settings")
			if u.Current || u.Settings == nil {
				h.t.Fatalf("the watch saw %+v, want %+v", u, want)
			}
			if !reflect.DeepEqual(*u.Settings, want) {
				h.t.Fatalf("the watch saw %+v, want %+v", *u.Settings, want)
			}
		}
		stored, ok, err := h.f.SetFleetSettings(h.ctx, setFleet(h, 0, `{"stream":{"replicas":3}}`))
		if err != nil || !ok {
			h.t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
		}
		sees(stored)
		// How far it has come is nobody's change of the settings.
		if _, ok, err = h.f.SetFleetSettingsState(h.ctx, comeTo(h, 0, stored.Version, "node-a")); err != nil || !ok {
			h.t.Fatalf("SetFleetSettingsState = (%v, %v)", ok, err)
		}
		moved, ok, err := h.f.SetFleetSettings(h.ctx, setFleet(h, stored.Version, `{}`))
		if err != nil || !ok {
			h.t.Fatalf("a change after a look at the fleet = (%v, %v), want it written", ok, err)
		}
		sees(moved)
		again, err := h.f.WatchFleetSettings(ctx)
		if err != nil {
			h.t.Fatalf("WatchFleetSettings again: %v", err)
		}
		if u := next(h, again, "fleet settings"); u.Settings == nil || u.Settings.Version != moved.Version {
			h.t.Fatalf("a later watch's first answer = %+v, want the settings as they stand", u)
		}
		if u := next(h, again, "fleet settings"); !u.Current {
			h.t.Fatalf("a later watch's second answer = %+v, want the marker", u)
		}
	},
}, {
	// THE NEXT NODE GOES ON FROM WHAT THE LAST ONE SAW, since when among it, and one that wrote
	// meanwhile is not written over.
	name: "how far the fleet has come is written only at the version read",
	fn: func(h *fleetHarness) {
		if none, found, err := h.f.FleetSettingsState(h.ctx); err != nil || found || none.Version != 0 {
			h.t.Fatalf("an empty store reads a state (%+v, %t, %v)", none, found, err)
		}
		stored, ok, err := h.f.SetFleetSettingsState(h.ctx, comeTo(h, 0, 7, "node-a"))
		if err != nil || !ok || stored.Version == 0 {
			h.t.Fatalf("SetFleetSettingsState = (%+v, %v, %v)", stored, ok, err)
		}
		for _, stale := range []uint64{0, stored.Version + 1} {
			if _, over, overErr := h.f.SetFleetSettingsState(h.ctx, comeTo(h, stale, 7, "node-b")); overErr != nil || over {
				h.t.Fatalf("a write at version %d wrote over it: (%v, %v)", stale, over, overErr)
			}
		}
		held, found, err := h.f.FleetSettingsState(h.ctx)
		if err != nil || !found || !reflect.DeepEqual(held, stored) || held.Of != 7 || held.Node != "node-a" {
			h.t.Fatalf("FleetSettingsState = (%+v, %v, %v), want node-a's", held, found, err)
		}
		if got, want := held.Settings["stream.replicas"], comeTo(h, 0, 7, "").Settings["stream.replicas"]; !reflect.DeepEqual(got, want) {
			h.t.Errorf("read back %+v, want %+v", got, want)
		}
		held.Settings["stream.replicas"] = coord.FleetSettingState{Is: json.RawMessage(`3`), Streams: 3, Done: 3}
		if again, _, readErr := h.f.FleetSettingsState(h.ctx); readErr != nil || again.Settings["stream.replicas"].Done != 2 {
			h.t.Errorf("what a reader changes for itself comes to be stored: %+v (%v)", again, readErr)
		}
		if _, ok, err = h.f.SetFleetSettingsState(h.ctx, held); err != nil || !ok {
			h.t.Fatalf("SetFleetSettingsState at its version = (%v, %v)", ok, err)
		}
	},
}, {
	// WHAT A LATER BUILD KEEPS ON THEM STAYS, on either record and on each setting of the state: during
	// an upgrade a node that is still on the older one may be the next to write.
	name: "what a later build says on the fleet's settings is written back",
	fn: func(h *fleetHarness) {
		later := map[string]json.RawMessage{"weather": json.RawMessage(`{"is":"mild"}`)}
		set, come := setFleet(h, 0, `{"stream":{"replicas":3,"dreams":7}}`), comeTo(h, 0, 1, "node-a")
		one := come.Settings["stream.replicas"]
		set.Extra, come.Extra, one.Extra = later, later, later
		come.Settings["stream.replicas"] = one
		if _, ok, err := h.f.SetFleetSettings(h.ctx, set); err != nil || !ok {
			h.t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
		}
		if _, ok, err := h.f.SetFleetSettingsState(h.ctx, come); err != nil || !ok {
			h.t.Fatalf("SetFleetSettingsState = (%v, %v)", ok, err)
		}
		held, _, err := h.f.FleetSettings(h.ctx)
		if err != nil || !reflect.DeepEqual(held.Extra, later) || !strings.Contains(string(held.Settings), `"dreams":7`) {
			h.t.Errorf("the settings hold %+v (%v), want what the later build said", held, err)
		}
		state, _, err := h.f.FleetSettingsState(h.ctx)
		if err != nil || !reflect.DeepEqual(state.Extra, later) ||
			!reflect.DeepEqual(state.Settings["stream.replicas"].Extra, later) {
			h.t.Errorf("the state holds %+v (%v), want what the later build said", state, err)
		}
	},
}, {
	// REFUSED BEFORE ANYTHING IS STORED: settings nobody could be asked about, and a state that no
	// reader could make anything of.
	name: "the fleet's settings refuse what nobody could read or be asked about",
	fn: func(h *fleetHarness) {
		for name, spoil := range map[string]func(s *coord.FleetSettings){
			"no object":     func(s *coord.FleetSettings) { s.Settings = json.RawMessage(`[1]`) },
			"none at all":   func(s *coord.FleetSettings) { s.Settings = nil },
			"no JSON":       func(s *coord.FleetSettings) { s.Settings = json.RawMessage(`{"a":`) },
			"no author":     func(s *coord.FleetSettings) { s.By = "" },
			"no such kind":  func(s *coord.FleetSettings) { s.ByKind = "weather" },
			"no instant":    func(s *coord.FleetSettings) { s.At = time.Time{} },
			"a wide author": func(s *coord.FleetSettings) { s.By = strings.Repeat("a", coord.MaxActorBytes+1) },
		} {
			bad := setFleet(h, 0, `{}`)
			spoil(&bad)
			if _, _, err := h.f.SetFleetSettings(h.ctx, bad); !errors.Is(err, coord.ErrInvalidFleetSettings) {
				h.t.Errorf("settings with %s = %v, want them refused", name, err)
			}
		}
		for name, spoil := range map[string]func(s *coord.FleetSettingsState, one *coord.FleetSettingState){
			"no node":            func(s *coord.FleetSettingsState, _ *coord.FleetSettingState) { s.Node = "" },
			"no instant":         func(s *coord.FleetSettingsState, _ *coord.FleetSettingState) { s.At = time.Time{} },
			"more done than are": func(_ *coord.FleetSettingsState, one *coord.FleetSettingState) { one.Done = 4 },
			"what it is, wide": func(_ *coord.FleetSettingsState, one *coord.FleetSettingState) {
				one.Is = json.RawMessage(`"` + strings.Repeat("a", coord.MaxFleetSettingIsBytes) + `"`)
			},
		} {
			bad := comeTo(h, 0, 1, "node-a")
			one := bad.Settings["stream.replicas"]
			spoil(&bad, &one)
			bad.Settings["stream.replicas"] = one
			if _, _, err := h.f.SetFleetSettingsState(h.ctx, bad); !errors.Is(err, coord.ErrInvalidFleetSettings) {
				h.t.Errorf("a state with %s = %v, want it refused", name, err)
			}
		}
		if _, found, err := h.f.FleetSettings(h.ctx); err != nil || found {
			h.t.Errorf("a refused write left settings behind: (%t, %v)", found, err)
		}
	},
}}
