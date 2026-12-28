package ask

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// staged is a plan whose requests change a draft: one opens it, one writes to it, one has it
// take effect, and one throws it away.
const staged = `{
	"class": "public", "to": "release 2.1", "changes": [{"about": "2.1"}], "staged": true,
	"writes": [
		{"name": "edit", "to": "open an edit", "method": "POST", "url": "https://api.meter.example.com/v1/edits", "as": "company", "answer": {"id": "data.id"}},
		{"to": "put 2.1 in it", "method": "PUT", "url": ["https://api.meter.example.com/v1/edits/", {"from": "edit.id"}, "/tracks"], "as": "company",
			"body": ["{\"of\":\"", {"from": "edit.id"}, "\"}"]},
		{"to": "publish it", "method": "POST", "url": ["https://api.meter.example.com/v1/edits/", {"from": "edit.id"}, ":commit"], "as": "company"}
	],
	"undo": {"to": "throw it away.", "method": "DELETE", "url": ["https://api.meter.example.com/v1/edits/", {"from": "edit.id"}], "as": "company"}
}`

// A REQUEST SAYS WHICH EARLIER ONE BRINGS WHAT IT NEEDS, and where that goes.
func TestAPlanSaysWhereAnIDGoes(t *testing.T) {
	b := newBudget(t, growth.ClassPublic)
	p, err := b.plan(t, json.RawMessage(staged))
	if err != nil {
		t.Fatal(err)
	}
	edits, blank := api+"/v1/edits/", func(at int) []call.Blank { return []call.Blank{{At: at, Of: "edit.id"}} }
	second := p.Writes[1].Sends
	if !p.Staged || p.Writes[0].Name != "edit" || len(p.Writes[0].Sends.Wants()) != 0 || second.URL != edits+"{edit.id}/tracks" ||
		!slices.Equal(second.InURL, blank(len(edits))) || string(second.Body) != `{"of":"{edit.id}"}` || !slices.Equal(second.InBody, blank(len(`{"of":"`))) {
		t.Errorf("it is read as %+v, its second request as %+v", p, second)
	}
	if u := p.Undo; u == nil || u.To != "throw it away" || u.Sends.Method != "DELETE" || u.Sends.URL != edits+"{edit.id}" || !slices.Equal(u.Sends.InURL, blank(len(edits))) {
		t.Errorf("what would undo it is %+v", u)
	}
	if b.requests() != "" {
		t.Errorf("the vendor got %s", b.requests())
	}
}

// A PLAN WHOSE REQUESTS DON'T HANG TOGETHER IS NONE, and its author reads which.
func TestAPlanThatDoesNotHangTogetherIsNone(t *testing.T) {
	type o = map[string]any
	const edits = api + "/v1/edits/"
	first := func(change o) o {
		w := o{"name": "edit", "to": "open an edit", "method": "POST", "url": edits, "as": "company", "answer": o{"id": "id"}}
		maps.Copy(w, change)
		return w
	}
	at := func(from string) o {
		return o{"to": "write to it", "method": "PUT", "url": []any{edits, o{"from": from}}, "as": "company"}
	}
	undo := func(change o) o {
		w := o{"to": "throw it away", "method": "DELETE", "url": []any{edits, o{"from": "edit.id"}}, "as": "company"}
		maps.Copy(w, change)
		return o{"undo": w}
	}
	for name, c := range map[string]struct {
		change o
		want   string
	}{
		"two of one name":           {o{"writes": []any{first(nil), first(nil)}}, `calls two requests "edit"`},
		"a name of words":           {o{"writes": []any{first(o{"name": "The edit"}), at("edit.id")}}, `calls a request "The edit"`},
		"nobody of that name":       {o{"writes": []any{first(nil), at("draft.id")}}, `needs "draft.id", and no earlier one brings it`},
		"nothing of that name":      {o{"writes": []any{first(nil), at("edit.number")}}, `(there is edit.id)`},
		"a name alone":              {o{"writes": []any{first(nil), at("edit")}}, `needs "edit"`},
		"a later one's":             {o{"writes": []any{at("edit.id"), first(nil)}}, `(there is none)`},
		"its own":                   {o{"writes": []any{first(o{"body": []any{o{"from": "edit.id"}}}), at("edit.id")}}, `needs "edit.id"`},
		"one without a name":        {o{"writes": []any{first(o{"name": ""}), at("edit.id")}}, `needs "edit.id"`},
		"a host from an answer":     {o{"writes": []any{first(nil), first(o{"name": "", "url": []any{"https://", o{"from": "edit.id"}, "/v1"}})}}, "where only the host is"},
		"part of a host":            {o{"writes": []any{first(nil), first(o{"name": "", "url": []any{"https://api.", o{"from": "edit.id"}, ".example.com/v1"}})}}, "where only the host is"},
		"each by itself":            {o{"each": true, "staged": false, "undo": nil}, "has each request stand by itself, and one that needs"},
		"staged, each by itself":    {o{"each": true, "writes": []any{first(nil), first(o{"name": ""})}}, "none of its requests stands by itself"},
		"staged with one":           {o{"writes": []any{first(nil)}}, "is staged with one request"},
		"an undo of what is done":   {o{"staged": false}, "it goes with staged"},
		"an undo with a name":       {undo(o{"name": "gone"}), "has an undo with a name, an answer or a file"},
		"an undo that brings":       {undo(o{"answer": o{"id": "id"}}), "has an undo with a name, an answer or a file"},
		"an undo with a file":       {undo(o{"method": "POST", "body": []any{o{"file": "args.image"}}}), "has an undo with a name, an answer or a file"},
		"an undo without a word":    {undo(o{"to": ""}), "one that does not say what it does"},
		"an undo of something else": {undo(o{"url": []any{edits, o{"from": "draft.id"}}}), `needs "draft.id"`},
		"an undo to elsewhere":      {undo(o{"url": []any{"https://", o{"from": "edit.id"}}}), "where only the host is"},
		"an undo nobody can read":   {undo(o{"method": "POST", "body": []any{strings.Repeat("a", maxSent)}}), "sends more than 256 KiB"},
	} {
		t.Run(name, func(t *testing.T) {
			var said o
			if err := json.Unmarshal([]byte(staged), &said); err != nil {
				t.Fatal(err)
			}
			maps.Copy(said, c.change)
			b := newBudget(t, growth.ClassPublic)
			p, err := b.plan(t, said)
			if run := failed(t, err); p != nil || !strings.Contains(run.Why, c.want) {
				t.Errorf("it says %q, want %q", run.Why, c.want)
			}
		})
	}
}

// A RUN HAS THE ANSWERS OF ITS OWN REQUESTS, so none of them names another one's.
func TestOnlyAPlansWritesNameWhatAnotherBrings(t *testing.T) {
	b := newBudget(t, growth.ClassPublic)
	var no error
	b.program["plan"] = func(ctx context.Context, q asktest.Question) (any, error) {
		_, no = q.Send(ctx, protocol.Request{Method: "POST", URL: api + "/v1/search", As: "company", Body: []protocol.Piece{{From: "edit.id"}}})
		return json.RawMessage(staged), nil
	}
	tool, _ := b.Definition.Tool("budget")
	if _, err := b.Plan(t.Context(), "ada", tool, nil); err != nil {
		t.Fatal(err)
	}
	if no == nil || !strings.Contains(no.Error(), "what a plan writes alone") || b.requests() != "" {
		t.Errorf("it says %v, and the vendor got %s", no, b.requests())
	}
}
