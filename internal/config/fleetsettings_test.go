package config

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// fleetSettingsOf is what the fleet has by text, as the coordination store hands it over.
func fleetSettingsOf(t *testing.T, text string) FleetSettings {
	t.Helper()
	f, err := ReadFleetSettings(json.RawMessage(text))
	if err != nil {
		t.Fatalf("%s isn't read: %v", text, err)
	}
	return f
}

// fleetMove is the move of the fleet's setting at path.
func fleetMove(path string, before, after any) SettingMove {
	return SettingMove{Path: path, SettingRule: RuleOf(path), Before: before, After: after}
}

// WHAT THE FLEET HAS IS WHAT SOMEBODY SET FOR IT, and what nobody set, or has any more, isn't in it: a stream is then left as
// it is. What a change moves is said by path, with what it was.
//
// Mutations: keep a block that gives nothing; leave the null out of the patch; say a move that is none.
func TestTheFleetHasWhatSomebodySetForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, was, patch, is string
		values               map[string]any
		moves                []SettingMove
	}{
		{"the first", "", `{"stream": {"replicas": 3}}`, `{"stream":{"replicas":3}}`,
			map[string]any{"stream.replicas": int64(3)}, []SettingMove{fleetMove("stream.replicas", nil, int64(3))}},
		{"one beside another", `{"stream":{"replicas":3}}`, `{"stream": {"event_retention_hours": 720.5}}`,
			`{"stream":{"event_retention_hours":720.5,"replicas":3}}`,
			map[string]any{"stream.replicas": int64(3), "stream.event_retention_hours": 720.5},
			[]SettingMove{fleetMove("stream.event_retention_hours", nil, 720.5)}},
		{"another value, a whole number written as a fraction", `{"stream":{"replicas":3}}`, `{"stream": {"replicas": 5.0}}`,
			`{"stream":{"replicas":5}}`, map[string]any{"stream.replicas": int64(5)},
			[]SettingMove{fleetMove("stream.replicas", int64(3), int64(5))}},
		{"the one it has", `{"stream":{"replicas":3}}`, `{"stream": {"replicas": 3}}`, `{"stream":{"replicas":3}}`,
			map[string]any{"stream.replicas": int64(3)}, nil},
		{"nobody sets it any more", `{"stream":{"event_retention_hours":24,"replicas":3}}`, `{"stream": {"replicas": null}}`,
			`{"stream":{"event_retention_hours":24}}`, map[string]any{"stream.event_retention_hours": int64(24)},
			[]SettingMove{fleetMove("stream.replicas", int64(3), nil)}},
		{"nor the last one", `{"stream":{"replicas":3}}`, `{"stream": {"replicas": null}}`, `{}`, map[string]any{},
			[]SettingMove{fleetMove("stream.replicas", int64(3), nil)}},
		{"nothing", "", `{}`, `{}`, map[string]any{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			change, err := fleetSettingsOf(t, tc.was).Change(jsonObject(t, tc.patch))
			if err != nil {
				t.Fatalf("%s is refused: %v", tc.patch, err)
			}
			text, err := change.Is.Text()
			if err != nil || string(text) != tc.is {
				t.Errorf("%s makes %s of %q (%v), want %s", tc.patch, text, tc.was, err, tc.is)
			}
			if got := fleetSettingsOf(t, string(text)).Values(); !reflect.DeepEqual(got, tc.values) {
				t.Errorf("the fleet has %v by %s, want %v", got, text, tc.values)
			}
			if !reflect.DeepEqual(change.Moves, tc.moves) {
				t.Errorf("%s moves %+v, want %+v", tc.patch, change.Moves, tc.moves)
			}
		})
	}
}

// A VALUE THAT NO STREAM COULD HAVE IS REFUSED, by its setting and with what it may be, and with every other one in the
// change. None is one: a zero, by which a node's file leaves a setting to somebody else, is null here. A size is a number of
// bytes, and said as somebody reads one.
//
// Mutations: let a zero in; take the fraction for a number of copies; drop a bound; stop at the first; say a size in bytes, or
// not that it is one.
func TestWhatNoFleetCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		patch string
		want  []string // The path, the kind and words of each refusal.
	}{
		{`{"stream": {"replicas": 0}}`, []string{"stream.replicas|out_of_range|give null"}},
		{`{"stream": {"replicas": -1}}`, []string{"stream.replicas|out_of_range|more than 0"}},
		{`{"stream": {"replicas": 6}}`, []string{"stream.replicas|out_of_range|at most 5"}},
		{`{"stream": {"replicas": 2.5}}`, []string{"stream.replicas|shape|a whole number"}},
		{`{"stream": {"replicas": "3"}}`, []string{"stream.replicas|shape|a number"}},
		{`{"stream": {"replicas": "${COPIES}"}}`, []string{"stream.replicas|shape|a number"}},
		{`{"stream": {"replicas": {"a": 1}}}`, []string{"stream.replicas|shape|a number"}},
		{`{"stream": {"event_retention_hours": 0}}`, []string{"stream.event_retention_hours|out_of_range|give null"}},
		{`{"stream": {"event_retention_hours": 0.2}}`, []string{"stream.event_retention_hours|out_of_range|at least 0.25"}},
		{`{"stream": {"event_retention_hours": 1e12}}`, []string{"stream.event_retention_hours|out_of_range|at most 87600"}},
		{`{"stream": {"usage_log_max_bytes": 5}}`, []string{"stream.usage_log_max_bytes|out_of_range|must be 64 MiB to 64 GiB, got 5 bytes"}},
		{`{"stream": {"usage_log_max_bytes": 137438953472}}`, []string{"stream.usage_log_max_bytes|out_of_range|to 64 GiB, got 128 GiB"}},
		{`{"stream": {"usage_log_max_bytes": "16GiB"}}`, []string{"stream.usage_log_max_bytes|shape|a number of bytes"}},
		{`{"stream": 3}`, []string{"stream|shape|a block of settings"}},
		{`{"stream": null}`, []string{"stream|shape|a block of settings"}},
		{`{"stream": {"copies": 3}}`, []string{"stream.copies|unknown_field|crewlet fleet settings"}},
		{`{"replicas": 3}`, []string{"replicas|unknown_field|crewlet fleet settings"}},
		{`{"stream": {"replicas": 9, "event_retention_hours": 0.1}}`, []string{
			"stream.event_retention_hours|out_of_range|at least 0.25", "stream.replicas|out_of_range|at most 5"}},
	} {
		t.Run(tc.patch, func(t *testing.T) {
			t.Parallel()
			change, err := fleetSettingsOf(t, `{"stream":{"replicas":3}}`).Change(jsonObject(t, tc.patch))
			if err == nil {
				t.Fatalf("%s is taken: %+v", tc.patch, change)
			}
			said := Problems(err)
			if len(said) != len(tc.want) {
				t.Fatalf("%s is refused by %+v, want %d refusals", tc.patch, said, len(tc.want))
			}
			for i, want := range tc.want {
				parts := strings.Split(want, "|")
				if said[i].Path != parts[0] || said[i].Kind != parts[1] || !strings.Contains(said[i].Message, parts[2]) {
					t.Errorf("%s is refused by %+v, want %s", tc.patch, said[i], want)
				}
			}
		})
	}
}

// A NODE'S OWN SETTING ISN'T SET FOR THE FLEET, whatever else is wrong with the change, and each is named with the command
// that changes it on a node.
//
// Mutations: judge the values first; let another class in.
func TestANodesOwnSettingIsNotSetForTheFleet(t *testing.T) {
	t.Parallel()
	_, err := FleetSettings{}.Change(jsonObject(t,
		`{"node": {"max_concurrent": 4}, "api": {"port": 1}, "stream": {"replicas": 77}}`))
	own, ok := errors.AsType[*NodeSettingError](err)
	if !ok || !slices.Equal(own.Paths, []string{"api.port", "node.max_concurrent"}) {
		t.Fatalf("a change of two settings of a node is refused by %v", err)
	}
	if !strings.Contains(err.Error(), "crewlet fleet set NODE node.max_concurrent=VALUE") {
		t.Errorf("the refusal doesn't say how it is changed: %v", err)
	}
}

// WHAT A LATER BUILD SET STAYS while the fleet's nodes are of two builds: a setting this one doesn't know, and a value that
// it couldn't take, are kept by a change of another and gone by for none.
//
// Mutations: refuse what isn't known; go by a value past this build's bounds; write what this build knows alone.
func TestWhatALaterBuildSetForTheFleetStays(t *testing.T) {
	t.Parallel()
	const later = `{"broker":{"new":{"a":[]}},"stream":{"event_retention_hours":"forever","new_one":1,"replicas":7}}`
	if got := fleetSettingsOf(t, later).Values(); len(got) != 0 {
		t.Errorf("this build goes by %v", got)
	}
	change, err := fleetSettingsOf(t, later).Change(jsonObject(t, `{"stream": {"replicas": 3}}`))
	if err != nil {
		t.Fatal(err)
	}
	text, err := change.Is.Text()
	const want = `{"broker":{"new":{"a":[]}},"stream":{"event_retention_hours":"forever","new_one":1,"replicas":3}}`
	if err != nil || string(text) != want {
		t.Errorf("a change of one makes %s (%v), want %s", text, err, want)
	}
	if _, err := ReadFleetSettings(json.RawMessage(`[1]`)); err == nil {
		t.Error("a list is read as the fleet's settings")
	}
}

// WHAT THE FLEET HAS GOES BEFORE WHAT A NODE'S OWN FILE GIVES, and what nobody set for it leaves the file's. The file's
// configuration stays as it was read, which is what the node's own settings are shown from.
//
// Mutations: lay the file over the fleet; write into the file's own; lose a setting beside it.
func TestTheFleetsSettingsGoBeforeANodesOwn(t *testing.T) {
	t.Parallel()
	own := DefaultBootstrap()
	own.Stream.Replicas, own.Stream.EventRetentionHours, own.Stream.StoreMaxBytes = 1, 48, 1<<30
	before := own.Stream
	is, err := fleetSettingsOf(t, `{"stream":{"replicas":3}}`).Over(&own)
	if err != nil {
		t.Fatal(err)
	}
	if s := is.Stream; s.Replicas != 3 || s.EventRetentionHours != 48 || s.StoreMaxBytes != 1<<30 {
		t.Errorf("this node goes by %d copies, %v hours and %d bytes, want the fleet's 3 and its own 48 and %d",
			s.Replicas, s.EventRetentionHours, s.StoreMaxBytes, 1<<30)
	}
	if !reflect.DeepEqual(own.Stream, before) {
		t.Errorf("the node's own came to be %+v", own.Stream)
	}
	if is, err = (FleetSettings{}).Over(&own); err != nil || !reflect.DeepEqual(*is, own) {
		t.Errorf("a fleet nobody set anything for changes the node's own: %+v, %v", is, err)
	}
}

// ONE NODE'S FILE DOESN'T CHANGE WHAT THE WHOLE FLEET HAS: the change is refused with the command that does, and only after a
// setting with a procedure of its own, whose steps come first.
//
// Mutations: let it through; judge the file's faults first; name the procedure's setting among the fleet's.
func TestANodesFileDoesNotChangeWhatTheFleetHas(t *testing.T) {
	t.Parallel()
	refusal := func(patch string) error {
		_, err := parsedNode(t, nodeText).Change(jsonObject(t, patch), nodeEnv(t))
		return err
	}
	err := refusal(`{"stream": {"replicas": 3, "event_retention_hours": -2}, "node": {"max_concurrent": -1}}`)
	fleets, ok := errors.AsType[*FleetSettingError](err)
	if !ok || !slices.Equal(movesSaid(fleets.Moves), []string{"stream.event_retention_hours fleet", "stream.replicas fleet"}) {
		t.Fatalf("a change of what the fleet has is refused by %v", err)
	}
	if !strings.Contains(err.Error(), "crewlet fleet set stream.replicas=VALUE") {
		t.Errorf("the refusal doesn't say how it is changed: %v", err)
	}
	err = refusal(`{"stream": {"replicas": 3}, "store": {"path": "/elsewhere"}}`)
	if steps, ok := errors.AsType[*ProcedureError](err); !ok || !slices.Equal(movesSaid(steps.Moves), []string{"store.path procedure"}) {
		t.Errorf("a change with a procedure in it is refused by %v", err)
	}
}

// EVERY SETTING OF THE FLEET IS A NUMBER, which is all that judgeFleetValue judges: a new one of another type needs its words
// there first, or nobody could set it.
//
// Mutation: give the class to a setting that is a text.
func TestEverySettingOfTheFleetIsANumber(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, s := range Settings() {
		if s.Class != SettingFleet {
			continue
		}
		seen[s.Path] = true
		if s.Type != SettingInteger && s.Type != SettingNumber || s.Minimum == nil && s.Maximum == nil || s.Secret {
			t.Errorf("%s is %s, from %v to %v", s.Path, s.Type, s.Minimum, s.Maximum)
		}
	}
	if got, want := slices.Sorted(maps.Keys(seen)), slices.Sorted(slices.Values(fleetSettings)); !slices.Equal(got, want) {
		t.Errorf("the fleet has one value of %q, by the rules of %q", got, want)
	}
}

// WHAT SOMEBODY SET FOR THE FLEET STANDS IN THE PLACE OF WHAT A NODE GIVES, of those settings alone, and in its place among them
// where the node says nothing of one.
//
// Mutations: keep what the node gives beside it; leave out what the node says nothing of; put it at the end.
func TestWhatTheFleetHasSetIsInForceOnEveryNode(t *testing.T) {
	t.Parallel()
	own := []SettingInForce{{Path: "node.id", Value: "node-a", From: FromFile},
		{Path: "stream.replicas", Value: int64(1), From: FromFlag, By: "-replicas"},
		{Path: "stream.sync", Value: "always", From: FromDefault}}
	set, err := ReadFleetSettings([]byte(`{"stream": {"replicas": 3, "event_retention_hours": 24}, "later": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []SettingInForce{own[0], {Path: "stream.event_retention_hours", Value: int64(24), From: FromFleet},
		{Path: "stream.replicas", Value: int64(3), From: FromFleet}, own[2]}
	if got := set.InForce(own); !reflect.DeepEqual(got, want) {
		t.Errorf("in force is %+v, want %+v", got, want)
	}
	if got := (FleetSettings{}).InForce(own); !reflect.DeepEqual(got, own) {
		t.Errorf("with nothing set for the fleet, in force is %+v, want %+v", got, own)
	}
}
