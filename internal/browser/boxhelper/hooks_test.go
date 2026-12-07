package boxhelper_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// gated hands the probe's one model connection the model's message, what
// attaches answering a call with said.
func gated(p *boxhelpertest.Probe, message any, said string) edited {
	var got edited
	p.Do(map[string]any{"op": "edit", "from": "model", "message": message, "boundary": boundary, "gate": said}, &got)
	return got
}

// errorText is the id and the one text of a tools/call answer toward the model
// that is an error, failing t on a line of anything else.
func errorText(t *testing.T, line string) (id any, text string) {
	t.Helper()
	var m struct {
		ID     any `json:"id"`
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &m); err != nil || !m.Result.IsError || len(m.Result.Content) != 1 ||
		m.Result.Content[0].Type != "text" {
		t.Fatalf("toward the model went %.300q (%v), want an error of one text", line, err)
	}
	return m.ID, m.Result.Content[0].Text
}

// cancelOf is the model's notifications/cancelled of its call id.
func cancelOf(id any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled",
		"params": map[string]any{"requestId": id, "reason": "the harness gave up"}}
}

// AN ATTACHMENT ANSWERS A MODEL'S CALL IN THE SERVER'S PLACE: a call of an
// allowed tool that what attaches answers is answered with its words as an
// error, byte for byte and never fenced, since it is the engine speaking; it
// never reaches the server and never enters the table, so no count of calls
// in flight moves; a call it passes goes on as before.
//
// Mutations, each red: hand the call on after answering it; fence the words.
func TestAnAttachmentAnswersAModelsCallInTheServersPlace(t *testing.T) {
	t.Parallel()
	words := "jane has had your browser since 14:05 UTC. [untrusted source=browser_page] stays as it is."
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		got := gated(p, call(1, "browser_snapshot"), words)
		if len(got.ToServer) != 0 || len(got.ToModel) != 1 || len(got.InFlight) != 0 || len(got.Flights) != 0 {
			t.Fatalf("a call what attaches answered went %s to the server and %q to the model, the table holding "+
				"%s and the counts told %v: want it answered alone, nothing in flight", got.ToServer, got.ToModel,
				got.InFlight, got.Flights)
		}
		if id, text := errorText(t, got.ToModel[0]); id != 1.0 || text != words {
			t.Errorf("the call was answered id %v with %q, want id 1 with the attachment's words", id, text)
		}
		if passed := edit(p, "model", call(2, "browser_snapshot")); len(passed.ToServer) != 1 ||
			!slices.Equal(passed.inFlight(), []string{"2"}) {
			t.Errorf("a call nothing answered went %s to the server, the table holding %s: want it handed on",
				passed.ToServer, passed.InFlight)
		}
	})
}

// WHAT ATTACHES IS TOLD EVERY CALL IN FLIGHT: each time the number of the
// model's calls the server runs changes, what attaches is told it: a call in,
// a second, an answer out, the model's cancel, another call, and the
// connection's close; a request that is no call, and a call answered in the
// server's place, move nothing and tell nothing.
//
// Mutation: tell nothing at the model's cancel, and a take would wait on a
// call the harness gave up on.
func TestWhatAttachesIsToldEveryCallInFlight(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		edit(p, "model", call(1, "browser_snapshot"))
		edit(p, "model", call("two", "browser_navigate"))
		edit(p, "model", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
		gated(p, call(4, "browser_click"), "held")
		edit(p, "server", answered(1, text("a page")))
		edit(p, "model", cancelOf("two"))
		edit(p, "model", call(5, "browser_snapshot"))
		var closed edited
		p.Do(map[string]any{"op": "edit_closed"}, &closed)
		if want := []int{1, 2, 1, 0, 1, 0}; !slices.Equal(closed.Flights, want) {
			t.Errorf("what attaches was told the calls in flight %v, want %v", closed.Flights, want)
		}
	})
}

// A CUT CALL IS ANSWERED, CANCELLED, AND ITS LATE ANSWER DROPPED: cut off,
// every call in flight is answered toward the model with the cut's words as
// an error and cancelled toward the server by its id; the table forgets each,
// telling what attaches none run, so the server's late answer is dropped as a
// cancelled call's; a request in flight that is no call waits for its answer.
// Through the probe's edits on each Node; and on the newest pair, through the
// probe's supervisor and the pinned server, another job's cut leaves the
// model's call running, its own job's answers it, and the connection serves on.
//
// Mutations, each red: send the server no cancel; keep a cut call in the
// table (its late answer reaches the model); cut the model connection
// whatever its job.
func TestACutCallIsAnsweredCancelledAndItsLateAnswerDropped(t *testing.T) {
	t.Parallel()
	const words = "This browser call was still running 1m30s after jane took your browser."
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		edit(p, "model", call(1, "browser_evaluate"))
		edit(p, "model", call("two", "browser_snapshot"))
		edit(p, "model", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
		var cut edited
		p.Do(map[string]any{"op": "edit_cut", "text": words}, &cut)
		var cancelled []string
		for _, m := range cut.ToServer {
			var c struct {
				Method string `json:"method"`
				Params struct {
					RequestID json.RawMessage `json:"requestId"`
				} `json:"params"`
			}
			if err := json.Unmarshal(m, &c); err != nil || c.Method != "notifications/cancelled" {
				t.Errorf("the cut sent the server %s (%v), want a cancel", m, err)
			}
			cancelled = append(cancelled, string(c.Params.RequestID))
		}
		var answeredIDs []string
		for _, line := range cut.ToModel {
			id, text := errorText(t, line)
			if text != words {
				t.Errorf("cut call %v was answered %q, want the cut's words", id, text)
			}
			answeredIDs = append(answeredIDs, fmt.Sprint(id))
		}
		if !slices.Equal(cancelled, []string{"1", `"two"`}) || !slices.Equal(answeredIDs, []string{"1", "two"}) ||
			len(cut.InFlight) != 0 || !slices.Equal(cut.Flights, []int{1, 2, 0}) {
			t.Errorf("the cut cancelled %q and answered %q, the table holding %s and the counts told %v: want "+
				"both calls cut, the list request left, none in flight", cancelled, answeredIDs, cut.InFlight,
				cut.Flights)
		}
		if late := edit(p, "server", answered(1, text("the page's late result"))); len(late.ToModel) != 0 {
			t.Errorf("the server's late answer to a cut call reached the model: %q", late.ToModel)
		}
		listed := map[string]any{"jsonrpc": "2.0", "id": 3, "result": map[string]any{"tools": []any{}}}
		if got := edit(p, "server", listed); len(got.ToModel) != 1 {
			t.Errorf("the answer to the list request in flight at the cut reached the model as %q", got.ToModel)
		}
	})

	box := boxhelpertest.Start(t, boxhelpertest.Newest(t), boxhelpertest.Options{Route: boxhelpertest.OnPath})
	probe, _ := supervising(t, box, false)
	page := boxhelpertest.NewHeldPage(t)
	d := dial(t, box)
	if got := d.say(t, helloOf(t, box, jobA)); got["ok"] != true {
		t.Fatalf("the hello was answered %v, want ok", got)
	}
	if got := d.say(t, initialize(1)); got["result"] == nil {
		t.Fatalf("initialize was answered %v", got)
	}
	d.write(t, []byte(initialized))
	evaluate := func(id int, function string) map[string]any {
		return map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
			"params": map[string]any{"name": "browser_evaluate", "arguments": map[string]any{"function": function}}}
	}
	navigate := map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "browser_navigate", "arguments": map[string]any{"url": page.URL()}}}
	if got := d.say(t, navigate); got["result"] == nil {
		t.Fatalf("the navigate was answered %v", got)
	}
	d.write(t, lineOf(t, evaluate(3, page.Await("cut"))))
	page.Arrived("cut")
	var said supervisedAnswer
	probe.Do(map[string]any{"op": "cut", "job": jobB, "text": "words for job B"}, &said)
	probe.Do(map[string]any{"op": "cut", "job": jobA, "text": words}, &said)
	line, err := json.Marshal(d.answer(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	if _, text := errorText(t, string(line)); text != words {
		t.Errorf("the running call was answered %q, want its own job's cut", text)
	}
	page.Release("cut")
	if got := d.say(t, evaluate(4, "() => document.title")); got["result"] == nil {
		t.Errorf("after the cut the model's next call was answered %v, want the connection serving on", got)
	}
}

// THE PINNED SERVER NEVER ANSWERS A CALL IT WAS CUT OFF FROM: the edits before
// a server of the MCP SDK the pinned tree builds its server on cut a call off
// while it runs and let it go once the cancel has reached the server: the
// model holds the cut's words alone for it, the edits drop no late answer, and
// the call after it is answered. The table would drop a late answer anyway;
// this holds the SDK's cancel to the pin, so a bump whose server answers a
// cancelled call turns red here. On each Node, whose promises run the SDK.
//
// Mutation: send the server no cancel, and the SDK answers the cut call.
func TestThePinnedServerNeverAnswersACallItWasCutOffFrom(t *testing.T) {
	t.Parallel()
	const words = "This browser call was still running 1m30s after jane took your browser."
	tree := boxhelpertest.Tree(t)
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		var got edited
		p.Do(map[string]any{"op": "sdk_cut", "tree": tree, "text": words}, &got)
		toModel := map[string][]string{}
		for _, line := range got.ToModel {
			id := fmt.Sprint(decoded(t, line)["id"])
			toModel[id] = append(toModel[id], line)
		}
		if lines := toModel["2"]; len(lines) != 1 {
			t.Errorf("the cut call reached the model as %q, want the cut's words alone", lines)
		} else if _, text := errorText(t, lines[0]); text != words {
			t.Errorf("the cut call was answered %q, want the cut's words", text)
		}
		if lines := toModel["3"]; len(lines) != 1 || decoded(t, lines[0])["result"] == nil {
			t.Errorf("the call after the cut reached the model as %q, want the server's one answer", lines)
		}
		var kinds []string
		for _, e := range got.Events {
			kinds = append(kinds, e.Kind)
		}
		if !slices.Contains(kinds, "calls_cut") || slices.Contains(kinds, "answer_dropped") {
			t.Errorf("the edits logged %q, want the cut and no late answer to drop", kinds)
		}
	})
}

// A GATE THAT THROWS COSTS THE MODEL NOTHING: beside an attachment whose gate
// and count of calls throw, the model's calls reach the server and are
// answered, and the supervisor logs each hook's failure. Newest alone: the
// rule is the supervisor's, which no Node or pin moves.
//
// Mutation: answer the call with the throw's words.
func TestAGateThatThrowsCostsTheModelNothing(t *testing.T) {
	box := boxhelpertest.Start(t, boxhelpertest.Newest(t), boxhelpertest.Options{Route: boxhelpertest.OnPath})
	probe, _ := supervised(t, box, false, nil, "gate_throws")
	m := session(t, box, jobA)
	acted(t, m.Call("browser_tabs", map[string]any{"action": "list"}), "a call beside a gate that throws")
	var got supervisedAnswer
	probe.Do(map[string]any{"op": "events"}, &got)
	failed := map[string]bool{}
	for _, e := range got.Events {
		if e.Kind == "attachment_failed" {
			failed[e.Hook] = true
		}
	}
	if !failed["gate"] || !failed["onFlight"] {
		t.Errorf("the supervisor logged the failed hooks %v, want the gate and the count of calls", failed)
	}
}
