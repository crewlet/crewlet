package boxhelper_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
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

// WHAT ATTACHES KNOWS WHICH CALL IT LETS ON AND WHICH THE SERVER ANSWERED: it is
// asked of each call with its tool and its arguments, and told of the very call
// once the server answers it, and whether with an error, a tool's or the
// server's own, never of one answered in the server's place, cancelled by the
// model or cut off, which the server may still be acting on.
//
// Mutations, each red: ask without the arguments; tell no answered call; tell no
// error, or a tool's alone; tell a cancelled one, or a cut one.
func TestWhatAttachesKnowsWhichCallItLetsOnAndWhichTheServerAnswered(t *testing.T) {
	t.Parallel()
	press := func(id any, key string) map[string]any {
		c := call(id, "browser_press_key")
		c["params"].(map[string]any)["arguments"] = map[string]any{"key": key}
		return c
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		gated(p, press(1, "Tab"), "held")
		for id, key := range []string{2: "Tab", 3: "a", 4: "b", 5: "c", 6: "d"} {
			if key != "" {
				edit(p, "model", press(id, key))
			}
		}
		edit(p, "model", cancelOf(4))
		edit(p, "server", answered(3, text("pressed")))
		edit(p, "server", map[string]any{"jsonrpc": "2.0", "id": 2, "error": map[string]any{"code": -32603, "message": "no"}})
		edit(p, "server", map[string]any{"jsonrpc": "2.0", "id": 6, "result": map[string]any{"content": []any{}, "isError": true}})
		p.Do(map[string]any{"op": "edit_cut", "text": "cut"}, &struct{}{})
		edit(p, "server", answered(5, text("late")))
		got := edit(p, "model", call(7, "browser_snapshot"))
		var keys []any
		for _, g := range got.Gated[:min(6, len(got.Gated))] {
			if g.Tool != "browser_press_key" {
				t.Errorf("what attaches was asked of a call of %q, want browser_press_key", g.Tool)
			}
			keys = append(keys, g.Args["key"])
		}
		if want := []any{"Tab", "Tab", "a", "b", "c", "d"}; !slices.Equal(keys, want) {
			t.Errorf("what attaches was asked of the keys %v, want %v", keys, want)
		}
		if want := "[{2 false} {1 true} {5 true}]"; fmt.Sprint(got.Flown) != want {
			t.Errorf("what attaches was told the calls %v answered, and failed, want %v", got.Flown, want)
		}
	})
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
// answered, and the supervisor logs each hook's failure, each told of the call,
// the count as the server answered it. Newest alone: the rule is the
// supervisor's, which no Node or pin moves.
//
// Mutations, each red: answer the call with the throw's words; count the calls
// without the one answered, from the connection or from the supervisor.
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
			failed[e.Hook+" "+e.Error] = true
		}
	}
	if !failed["gate told of browser_tabs"] || !failed["onFlight told of browser_tabs"] {
		t.Errorf("the supervisor logged the failed hooks %v, want the gate and the count of calls, told of the call", failed)
	}
}

// AN ANSWER THAT WAITS FOR WHAT ATTACHES IS WRITTEN ONCE, AFTER IT: the model has
// nothing of it until what the count of calls told is done, while the answer to
// another call and a cut's go ahead, the cut answering it no second time; where
// the model is gone by then, nothing is written. On the probe, on each Node.
//
// Mutations, each red: write it at once; hold the others behind it; leave it in
// the table until it is written; write to a model that is gone.
func TestAnAnswerThatWaitsForWhatAttachesIsWrittenOnceAfterIt(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		var got struct {
			Held   []string `json:"held"`
			Passed []string `json:"passed"`
			Done   []string `json:"done"`
			Gone   []string `json:"gone"`
		}
		p.Do(map[string]any{"op": "answer_held"}, &got)
		all := []string{"2 ran", "3 cut", "1 ran"}
		for _, step := range []struct {
			what      string
			got, want []string
		}{
			{"with one answer held back", got.Held, nil},
			{"with the others answered and cut off", got.Passed, all[:2]},
			{"once what held it was done", got.Done, all},
			{"once the model was gone", got.Gone, all},
		} {
			if !slices.Equal(step.got, step.want) {
				t.Errorf("%s the model was written %q, want %q", step.what, step.got, step.want)
			}
		}
	})
}

// WHAT ATTACHES HOLDS AN ANSWER BACK, AND LOSES NONE: a call the server answered
// reaches the model once what an attachment does with it is over, though that
// fails, which is logged; another call is answered meanwhile; and a stop waits for
// no answer held back. Newest alone: the rule is the supervisor's, which no Node
// or pin moves.
//
// Mutations, each red: tell the attachments and wait for none, in the connection
// or in the supervisor; lose the answer where one fails.
func TestWhatAttachesHoldsAnAnswerBackAndLosesNone(t *testing.T) {
	box := boxhelpertest.Start(t, boxhelpertest.Newest(t), boxhelpertest.Options{Route: boxhelpertest.OnPath})
	probe, _ := supervised(t, box, false, nil, "looks")
	m := session(t, box, jobA)
	press := func(key string) *boxhelpertest.Running {
		r := m.Begin("browser_press_key", map[string]any{"key": key})
		var got supervisedAnswer
		probe.Do(map[string]any{"op": "attached", "until": map[string]any{"hook": "look", "text": key}}, &got)
		return r
	}
	first := press("a")
	acted(t, m.Call("browser_tabs", map[string]any{"action": "list"}), "a call beside an answer held back")
	if first.Answered() {
		t.Error("the model had the answer before what attaches was done with it")
	}
	var got supervisedAnswer
	probe.Do(map[string]any{"op": "look_fails"}, &got)
	acted(t, first.Await(), "the call whose answer was held back, once what held it failed")
	probe.Do(map[string]any{"op": "events"}, &got)
	if n := got.kinds("attachment_failed"); n != 1 {
		t.Errorf("the supervisor logged %d failed hooks, want the one that held the answer back", n)
	}
	press("b")
	probe.Do(map[string]any{"op": "stop"}, &got)
	probe.Do(map[string]any{"op": "stopped"}, &got)
	if got.State != "stopped" {
		t.Errorf("a stop beside an answer held back left the supervisor %q, want it stopped", got.State)
	}
}

// ownEdit is the probe's answer to a call of what attaches on its one model
// connection: the request toward the server, beside what edit answers.
type ownEdit struct {
	Request struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	} `json:"request"`
	InFlight []json.RawMessage `json:"in_flight"`
	Flights  []int             `json:"flights"`
}

// tabsEdited is what the probe's edits told onTabs and the own calls' answers.
type tabsEdited struct {
	ToModel []string `json:"toModel"`
	Tabs    []struct {
		Action string `json:"action"`
		Text   string `json:"text"`
	} `json:"tabs"`
	Owned []json.RawMessage `json:"owned"`
}

// ownID is the id a call of what attaches carries: the box's own, which no
// model's client draws.
var ownID = regexp.MustCompile(`^crewlet-[0-9a-f]{32}$`)

// THE SUPERVISOR'S OWN TAB CALL NEVER REACHES THE MODEL: a call of what
// attaches, on a job's model connection under an id of the box's own, never
// counts in flight, a model's request reusing its id is refused, and its
// answer goes to its caller and, for a tab move, to onTabs, never the model;
// a closing connection answers it with nothing. Through the probe's edits on
// each Node; on the newest pair, through the pinned server, another job's
// call gets nothing, the job's own the server's answer while the model's next
// line is its own, and one unanswered within its action bound nothing, the
// server told to cancel it.
//
// Mutations, each red: forward its answer to the model; count it in flight;
// let it wait past its bound; send the server no cancel.
func TestTheSupervisorsOwnTabCallNeverReachesTheModel(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		edit(p, "model", call(1, "browser_snapshot"))
		var own ownEdit
		args := map[string]any{"action": "select", "index": 1}
		p.Do(map[string]any{"op": "edit_own", "tool": "browser_tabs", "args": args}, &own)
		m := own.Request
		if !ownID.MatchString(m.ID) || m.Method != "tools/call" || m.Params.Name != "browser_tabs" ||
			m.Params.Arguments["action"] != "select" || len(own.InFlight) != 1 || !slices.Equal(own.Flights, []int{1}) {
			t.Fatalf("the own call went to the server as %+v, the table holding %d and the counts told %v: want "+
				"a tools/call under an id of the box's own, the model's one call alone in flight", m,
				len(own.InFlight), own.Flights)
		}
		if got := edit(p, "model", call(m.ID, "browser_snapshot")); got.Refused != "id_in_flight" {
			t.Errorf("a model's request reusing the own call's id was answered %+v, want refused", got)
		}
		const listed = "### Result\n- 0: [Held](http://127.0.0.1/)\n- 1: (current) [Other](http://localhost/)"
		var got tabsEdited
		p.Do(map[string]any{"op": "edit", "from": "server", "message": answered(m.ID, text(listed)),
			"boundary": boundary}, &got)
		if len(got.ToModel) != 0 || len(got.Tabs) != 1 || got.Tabs[0].Action != "select" ||
			got.Tabs[0].Text != listed || len(got.Owned) != 1 || !strings.Contains(string(got.Owned[0]), "(current)") {
			t.Errorf("the own call's answer went %q toward the model, told onTabs %+v and its caller %s: want "+
				"the caller and onTabs alone", got.ToModel, got.Tabs, got.Owned)
		}
		p.Do(map[string]any{"op": "edit_own", "tool": "browser_tabs", "args": map[string]any{"action": "list"}}, &own)
		p.Do(map[string]any{"op": "edit_closed"}, &got)
		if len(got.Owned) != 2 || string(got.Owned[1]) != "null" {
			t.Errorf("an own call in flight as its connection closed was answered %s, want nothing", got.Owned)
		}
		var cut struct {
			ToServer []struct {
				ID     string `json:"id"`
				Method string `json:"method"`
				Params struct {
					RequestID string `json:"requestId"`
				} `json:"params"`
			} `json:"to_server"`
			Answered json.RawMessage `json:"answered"`
		}
		p.Do(map[string]any{"op": "own_cut", "tool": "browser_tabs", "args": map[string]any{"action": "list"}}, &cut)
		if s := cut.ToServer; len(s) != 2 || s[0].Method != "tools/call" || s[1].Method != "notifications/cancelled" ||
			s[1].Params.RequestID != s[0].ID || string(cut.Answered) != "null" {
			t.Errorf("an own call past its bound handed the server %+v and was answered %s, want the call, then its "+
				"cancel, and nothing", s, cut.Answered)
		}
	})

	box := boxhelpertest.Start(t, boxhelpertest.Newest(t), boxhelpertest.Options{Route: boxhelpertest.OnPath})
	probe, _ := supervised(t, box, false, nil, "record")
	page := boxhelpertest.NewHeldPage(t)
	d := dial(t, box)
	if got := d.say(t, helloOf(t, box, jobA)); got["ok"] != true {
		t.Fatalf("the hello was answered %v, want ok", got)
	}
	if got := d.say(t, initialize(1)); got["result"] == nil {
		t.Fatalf("initialize was answered %v", got)
	}
	d.write(t, []byte(initialized))
	navigate := map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "browser_navigate", "arguments": map[string]any{"url": page.URL()}}}
	if got := d.say(t, navigate); got["result"] == nil {
		t.Fatalf("the navigate was answered %v", got)
	}
	type ownAnswered struct {
		Answered *struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"answered"`
		supervisedAnswer
	}
	own := func(job, tool string, args map[string]any) ownAnswered {
		var got ownAnswered
		probe.Do(map[string]any{"op": "own_call", "job": job, "tool": tool, "args": args}, &got)
		probe.Do(map[string]any{"op": "own_answer"}, &got)
		return got
	}
	if got := own(jobB, "browser_tabs", map[string]any{"action": "list"}); got.Answered != nil {
		t.Errorf("another job's own call was answered %+v, want nothing", got.Answered)
	}
	got := own(jobA, "browser_tabs", map[string]any{"action": "select", "index": 0})
	tabs := got.calls("tabs")
	if got.Answered == nil || len(got.Answered.Content) == 0 || !strings.Contains(got.Answered.Content[0].Text,
		"(current) [Held]("+page.URL()+")") || len(tabs) != 1 || tabs[0].Job != jobA || tabs[0].Action != "select" {
		t.Errorf("the job's own select was answered %+v, onTabs told %+v: want the server's list, told once",
			got.Answered, tabs)
	}
	snapshot := map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "browser_snapshot", "arguments": map[string]any{}}}
	d.write(t, lineOf(t, snapshot))
	if next := d.answer(t, nil); fmt.Sprint(next["id"]) != "3" {
		t.Errorf("the model's next line was %v, want the answer to its own call", next)
	}
	var waiting supervisedAnswer
	probe.Do(map[string]any{"op": "own_call", "job": jobA, "tool": "browser_evaluate",
		"args": map[string]any{"function": page.Await("own")}}, &waiting)
	page.Arrived("own")
	probe.Do(map[string]any{"op": "advance", "ms": box.Config(t)["mcp"].(map[string]any)["action_ms"]}, &waiting)
	probe.Do(map[string]any{"op": "own_answer"}, &got)
	if got.Answered != nil || !slices.ContainsFunc(got.Events, func(e event) bool { return e.Kind == "own_call_cut" }) {
		t.Errorf("an own call past the server's action bound was answered %+v, want nothing and cut", got.Answered)
	}
	page.Release("own")
	if next := d.say(t, map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list"}); next["result"] == nil {
		t.Errorf("after the own call was cut the model's next request was answered %v", next)
	}
}
