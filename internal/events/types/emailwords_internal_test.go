package types

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/provenance"
)

// WHAT STAYS OF AN EVENT IS NOBODY'S WORDS, for every event that this build knows: no name on the list is of a field
// that is declared somebody's, nor of one that a producer names as it writes, nor of none at all, which would be a slip
// that a later field makes good. A list a person keeps is only as good as that.
//
// Mutations, each red: list `response`, `prompt_sections.text`, `scope` or a name no event has.
func TestNoNameThatStaysOfAnEventIsOfSomebodysWords(t *testing.T) {
	t.Parallel()
	// AN ADMINISTRATOR'S OWN ACT, which no turn publishes, says why in their words under a name that a turn's
	// events say an engine's code under.
	apart := []string{"repo_config_trust_acted reason"}
	named := map[string]bool{}
	for _, name := range events.RegisteredTypes() {
		payload, _ := events.PayloadFor(name)
		event := events.NewFrom(filled(reflect.ValueOf(payload).Elem().Interface().(events.Payload)), events.NewTrace())
		event.Emails, event.Node, event.DelegationChain = "email", "n1", []string{"a1"}
		wire, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var fields map[string]any
		if err = json.Unmarshal(wire, &fields); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		everyText("", fields, func(path string) { named[path] = true })
		somebodys(reflect.TypeOf(payload), "", false, func(path string) {
			if (emailShown[path] || emailShownLine[path]) && !slices.Contains(apart, name+" "+path) {
				t.Errorf("%s of a %s is somebody's words, and it stays for a reader who may not read them", path, name)
			}
		})
	}
	for _, list := range []map[string]bool{emailShown, emailShownLine} {
		for path := range list {
			// A CALL'S RECORD is an open map ([ToolExecution]), whose names its producers' tests hold.
			if !named[path] && !strings.HasPrefix(path, "tool_executions.") {
				t.Errorf("no event has a %s, which stays for a reader who may not read an email", path)
			}
		}
	}
}

// AN EVENT WITHOUT ITS EMAILS STILL SAYS HOW ITS TURN WENT, and not one word of what it was told, said or wrote: which
// tools ran and how each ended, what failed in the engine's own line, when, on which model and at what cost. A field
// that this build has never heard of is no exception, in any object, and neither is one more in a call's own record.
//
// Mutations, each red: show a name that is not listed, show a failure whole, or let a call's numbers and flags stay
// unlisted.
func TestAnEventWithoutItsEmailsSaysHowItsTurnWent(t *testing.T) {
	t.Parallel()
	event := []byte(`{"id":"e1","type":"agent_phase_completed","timestamp":"2026-12-29T08:00:00Z","source":"agent",
		"emails":"email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7","agent_id":"a1","role":"Support","turn_id":"t1","phase":"executor",
		"system_prompt":"zebra","user_prompt":"zebra","response":"zebra","input_tokens":9007199254740993,"failed":true,
		"user_sections":[{"name":"zebra","content":"zebra","bytes":5}],"round_narration":[{"round":1,"content":"zebra"}],
		"trigger":{"id":"m1","type":"email_received","summary":"zebra","sender":"zebra@example.com","actor":"zebra@example.com",
			"integration":"email","origin":{"kind":"email","id":"m1","reason":"answer","title":"zebra"}},
		"error":"the harness ended with status 1:\nzebra zebra","model":"claude-opus-5",
		"tool_executions":[{"name":"send_email","round":1,"success":false,"arguments":{"to":"zebra"},"output":"zebra",
			"error":"zebra","duration_ms":12,"guess":true,"weight":3}],
		"rounds":[{"round":1,"model":"claude-opus-5","thinking":"zebra"}],"decision":"iterate",
		"step_marks":[{"cause":"wrong_form","problem":"p1","line":"zebra","want":"zebra"}],"newer":{"said":"zebra","n":1},"spoken":"zebra"}`)
	got := WithoutEmailWords(event)
	if strings.Contains(string(got), "zebra") {
		t.Errorf("an email's words are left in %s", got)
	}
	var said struct {
		ID, Type, Emails, Phase, Model, Error, Decision string
		TurnID                                          string      `json:"turn_id"`
		InputTokens                                     json.Number `json:"input_tokens"`
		Failed                                          bool
		Trigger                                         struct {
			Type   string
			Origin TriggerOrigin
		}
		ToolExecutions []map[string]any `json:"tool_executions"`
		StepMarks      []map[string]any `json:"step_marks"`
		Rounds         []map[string]any
	}
	if err := json.Unmarshal(got, &said); err != nil {
		t.Fatal(err)
	}
	if said.ID != "e1" || said.TurnID != "t1" || said.Emails == "" || said.Phase != "executor" || said.Decision != "iterate" ||
		said.InputTokens != "9007199254740993" || !said.Failed || said.Error != "the harness ended with status 1" ||
		said.Trigger.Type != "email_received" || said.Trigger.Origin != (TriggerOrigin{Kind: "email", ID: "m1", Reason: "answer"}) {
		t.Errorf("without its words the event says %s", got)
	}
	if want := []map[string]any{{"name": "send_email", "round": 1.0, "success": false, "duration_ms": 12.0}}; !reflect.DeepEqual(
		said.ToolExecutions, want) {
		t.Errorf("of its call it says %v, want %v", said.ToolExecutions, want)
	}
	if want := []map[string]any{{"cause": "wrong_form", "problem": "p1"}}; !reflect.DeepEqual(said.StepMarks, want) {
		t.Errorf("of the step it marked it says %v, want %v", said.StepMarks, want)
	}
	for _, none := range []string{"", "null", "[1]", `"zebra"`, "{"} {
		if got := WithoutEmailWords([]byte(none)); got != nil {
			t.Errorf("%q, which is no event, is shown as %s", none, got)
		}
	}
	whole := map[string]any{"error": "a\nzebra", "response": "zebra"}
	if FieldsWithoutEmailWords(whole); whole["error"] != "a\nzebra" || whole["response"] != "zebra" {
		t.Errorf("the event itself was changed to %v, which every other reader is shown", whole)
	}
	if long := ReasonLine(strings.Repeat("a", 2*maxReasonLine)); long != strings.Repeat("a", maxReasonLine)+"…" {
		t.Errorf("a failure's line is shown in %d bytes, want %d and the mark of a cut", len(long), maxReasonLine)
	}
}

// everyText calls found with the path of every text in v, a decoded JSON value.
func everyText(path string, v any, found func(string)) {
	switch v := v.(type) {
	case map[string]any:
		for name, field := range v {
			everyText(strings.TrimPrefix(path+"."+name, "."), field, found)
		}
	case []any:
		for _, each := range v {
			everyText(path, each, found)
		}
	case string:
		found(path)
	}
}

// somebodys calls found with the path of every text of ty that is somebody's words: declared so, on the field or on
// one around it, or in a map or an `any`, whose names no type says.
func somebodys(ty reflect.Type, path string, declared bool, found func(string)) {
	switch ty.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		somebodys(ty.Elem(), path, declared, found)
	case reflect.Map:
		if ty != reflect.TypeFor[ToolExecution]() {
			somebodys(ty.Elem(), path, true, found)
		}
	case reflect.Interface, reflect.String:
		if declared || ty.Kind() == reflect.Interface {
			found(path)
		}
	case reflect.Struct:
		for field := range ty.Fields() {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			at := path
			if name != "" {
				at = strings.TrimPrefix(path+"."+name, ".")
			}
			if name != "-" && field.IsExported() {
				somebodys(field.Type, at, declared || field.Tag.Get(provenance.FieldTag) != "", found)
			}
		}
	}
}
