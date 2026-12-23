package types

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/redact"
)

// A LISTING SAYS WHAT OF A NODE MOVED, from what to what, on one line, since it never
// reads the payload; and of a credential only that it did.
//
// Mutations: say the two values of a credential; leave a value's lines or its length
// as they are.
func TestAListingSaysWhatOfANodeMoved(t *testing.T) {
	t.Parallel()
	masked := redact.FieldMask
	for name, tc := range map[string]struct {
		event NodeChanged
		want  string
	}{
		"its release": {NodeChanged{What: NodeRelease, Before: "v0.2.1", After: "v0.3.0"},
			"Crewlet went from v0.2.1 to v0.3.0"},
		"a setting": {NodeChanged{What: NodeSetting, Name: "backup.dir", Before: "/srv/a", After: "/srv/b"},
			"`backup.dir` went from /srv/a to /srv/b"},
		"one that was not there": {NodeChanged{What: NodeSetting, Name: "api.port", After: "8443"},
			"`api.port` was set to 8443"},
		"one that is no longer": {NodeChanged{What: NodeSetting, Name: "api.port", Before: "8443"},
			"`api.port` was removed, from 8443"},
		"a credential": {NodeChanged{What: NodeSetting, Name: "stream.token", Before: masked, After: masked},
			"`stream.token` was changed"},
		"a new credential": {NodeChanged{What: NodeSetting, Name: "stream.token", After: masked},
			"`stream.token` was set"},
		"a credential taken out": {NodeChanged{What: NodeSetting, Name: "stream.token", Before: masked},
			"`stream.token` was removed"},
		"a password inside an address": {NodeChanged{What: NodeSetting, Name: "stream.url",
			Before: "nats://crewlet:***@a", After: "nats://crewlet:***@a"}, "`stream.url` was changed"},
		"more than are named": {NodeChanged{What: NodeSetting, More: 13}, "13 more settings of its own file changed"},
		"one more":            {NodeChanged{What: NodeSetting, More: 1}, "1 more setting of its own file changed"},
		"a harness": {NodeChanged{What: NodeHarnessRelease, Name: "claude-code", RunIn: "container",
			Before: "2.1.309", After: "2.1.310"}, "claude-code (container) went from 2.1.309 to 2.1.310"},
		"a value of several lines": {NodeChanged{What: NodeSetting, Name: "a", Before: "x", After: "one\n  two\n"},
			"`a` went from x to one two"},
	} {
		if got := events.New(tc.event, events.TraceContext{}).Summary(); got != tc.want {
			t.Errorf("%s reads %q, want %q", name, got, tc.want)
		}
	}
	long := NodeChanged{What: NodeSetting, Name: "a", Before: strings.Repeat("b", 5000), After: strings.Repeat("c", 5000)}
	if got := long.Summary(); len(got) > 2*maxNodeValueBytes+100 || !strings.Contains(got, "bbb") || !strings.Contains(got, "ccc") {
		t.Errorf("two long values read as %d bytes, want the opening of each", len(got))
	}
}

// WHAT MOVED IS A CLOSED SET, and one a later build adds is read as a value.
func TestWhatOfANodeMovedIsAClosedSet(t *testing.T) {
	t.Parallel()
	for _, what := range NodeChanges {
		if !what.Valid() {
			t.Errorf("%q is not one of its own set", what)
		}
	}
	var read NodeChanged
	if err := json.Unmarshal([]byte(`{"what":"kernel","name":"linux"}`), &read); err != nil || read.What.Valid() {
		t.Errorf("one no build writes yet reads as %+v, %v; want it kept and not valid", read, err)
	}
}
