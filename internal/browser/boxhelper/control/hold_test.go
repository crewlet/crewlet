package control_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
)

// The jobs a case's model connections and relays name, each a launch id.
const (
	jobA = "0a1b2c3d-0000-4000-8000-00000000000a"
	jobB = "0a1b2c3d-0000-4000-8000-00000000000b"
)

// The engine's words a case's holds carry, each a text no page or server
// writes, so an answer holding one byte for byte is the hold's.
const (
	refusal = "jane has had your browser since 14:05 UTC. Do other work until they hand it back."
	cutOff  = "This browser call was still running 1m30s after jane took your browser, so it was stopped."
	lost    = "jane had your browser from 14:05 UTC, and Crewlet lost touch with it before telling you how " +
		"their control ended."
)

// holdOf is the hold record a relay of job hands on for epoch, as each poll's
// answer states it, its time to live the lease's.
func holdOf(job string, epoch int) map[string]any {
	return map[string]any{"t": "hold", "v": 1, "job": job, "epoch": epoch, "ttl_ms": 30_000, "refusal": refusal,
		"cut": cutOff, "lost": lost}
}

// released is the hold record a relay hands on for an answer stating none.
var released = map[string]any{"t": "hold", "v": 1, "epoch": 0}

// acted fails t unless r is an answer of a call that did what it was asked.
func acted(t *testing.T, r boxhelpertest.Result, what string) {
	t.Helper()
	if r.Error != nil || r.IsError {
		t.Fatalf("%s: answered %+v %q", what, r.Error, r.Text())
	}
}

// holding is a box whose ensure answered ready, the model of job A on its
// held page, and relay.sock dialled and hello'd for job A, as a case plays
// the relay; last is the hold the case last read of its states.
type holding struct {
	box   *boxhelpertest.Box
	page  *boxhelpertest.HeldPage
	model *boxhelpertest.MCP
	relay *boxhelpertest.RelaySock
	last  *browser.StateHold
}

// hold lays a box of the newest pair out as holding says, as o differs from
// the engine's.
func hold(t *testing.T, o boxhelpertest.Options) *holding {
	t.Helper()
	return holdOn(t, boxhelpertest.Newest(t), o)
}

// holdOn lays a box of env out as holding says, as o differs from the
// engine's.
func holdOn(t *testing.T, env boxhelpertest.Env, o boxhelpertest.Options) *holding {
	t.Helper()
	box := boxhelpertest.Start(t, env, o)
	if got := box.Ensure(t); got.Verdict != browser.EnsureReady {
		t.Fatalf("ensure answered %+v", got)
	}
	t.Cleanup(func() { logOnFailure(t, box) })
	h := &holding{box: box, page: boxhelpertest.NewHeldPage(t)}
	h.model = box.MCP(t, jobA)
	h.model.Initialize("2025-11-25", map[string]any{})
	acted(t, h.model.Call("browser_navigate", map[string]any{"url": h.page.URL()}), "the first navigate")
	h.relay = h.dial(t, jobA)
	return h
}

// dial is relay.sock dialled and hello'd for job.
func (h *holding) dial(t *testing.T, job string) *boxhelpertest.RelaySock {
	t.Helper()
	helper, _ := h.box.Config(t)["helper"].(string)
	relay := h.box.DialRelay(t)
	if got := relay.Hello(helper, job); got.T != "hello" {
		t.Fatalf("the relay's hello was answered %s", got.Header)
	}
	return relay
}

// next is the hold of the next state relay carries whose hold is not the last
// one the case read, nil for none.
func (h *holding) next(t *testing.T, relay *boxhelpertest.RelaySock, what string) *browser.StateHold {
	t.Helper()
	var got *browser.StateHold
	relay.Next("state", what, func(r boxhelpertest.Record) bool {
		var s browser.State
		r.Decode(t, &s)
		if same(s.Hold, h.last) {
			return false
		}
		got = s.Hold
		return true
	})
	h.last = got
	return got
}

// same is whether two holds a state reports are one.
func same(a, b *browser.StateHold) bool { return a == b || a != nil && b != nil && *a == *b }

// expect fails t unless the next hold relay carries is job's at epoch in
// phase, none where phase is empty.
func (h *holding) expect(t *testing.T, relay *boxhelpertest.RelaySock, what, job string, epoch int64,
	phase browser.HoldPhase) {
	t.Helper()
	var want *browser.StateHold
	if phase != "" {
		want = &browser.StateHold{Job: job, Epoch: epoch, Phase: phase}
	}
	if got := h.next(t, relay, what); !same(got, want) {
		t.Fatalf("%s: the state's hold is %+v, want %+v", what, got, want)
	}
}

// logOnFailure logs the end of box's supervisor.log where t failed: the
// control logs each hold it places and ends.
func logOnFailure(t *testing.T, box *boxhelpertest.Box) {
	t.Helper()
	if !t.Failed() {
		return
	}
	raw, err := os.ReadFile(filepath.Join(box.Folder, "supervisor.log"))
	if err != nil {
		t.Logf("supervisor.log: %v", err)
		return
	}
	t.Logf("the end of supervisor.log:\n%s", raw[max(0, len(raw)-8<<10):])
}

// A BROWSER CALL DURING A HOLD IS REFUSED IN THE ENGINE'S WORDS: while a
// relay's hold of the job lives, the model's call is answered with the hold's
// refusal, byte for byte, as an error and never fenced, the server never
// asked, so the page the call named was never opened; the hold's end, once
// the model is told of it, hands the model its browser back. Newest alone:
// the hold is the supervisor's, which no Node or Chromium moves.
//
// Mutations, each red: hand the model's calls on while held; hand them on as
// well as refusing them.
func TestABrowserCallDuringAHoldIsRefusedInTheEnginesWords(t *testing.T) {
	h := hold(t, boxhelpertest.Options{})
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "the hold placed with nothing running", jobA, 1, browser.HoldHeld)
	r := h.model.Call("browser_navigate", map[string]any{"url": h.page.URL() + "elsewhere"})
	if r.Error != nil || !r.IsError || r.Text() != refusal {
		t.Errorf("a call while held was answered %+v %q, want an error of the hold's refusal alone", r.Error, r.Text())
	}
	h.relay.Send(released)
	h.expect(t, h.relay, "the hold released", "", 0, "")
	toldOnce(t, h.model.Call("browser_snapshot", nil), "the first call once the hold ended", lost)
	r = h.model.Call("browser_snapshot", nil)
	acted(t, r, "a call once the model was told the hold ended")
	if !strings.Contains(r.Text(), "- Page URL: "+h.page.URL()+"\n") {
		t.Errorf("once the hold ended the browser showed %q, want the page the model was on before the refused "+
			"call: the server ran it", r.Text())
	}
}

// A TAKE IS ARMED ONLY ONCE THE MODEL'S RUNNING CALL HAS ENDED: a hold placed
// while the model's call awaits its page arms, and holds once that call's
// answer, passed to the model whole, has ended it; one placed while a call
// runs that the model then cancels holds at the cancel. Newest alone: the
// count of calls is the supervisor's, which no Node or Chromium moves.
//
// Mutations, each red: hold at placement; arm through a cancel.
func TestATakeIsArmedOnlyOnceTheModelsRunningCallHasEnded(t *testing.T) {
	h := hold(t, boxhelpertest.Options{})
	running := h.model.Begin("browser_evaluate", map[string]any{"function": h.page.Await("first")})
	h.page.Arrived("first")
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "the hold placed over a running call", jobA, 1, browser.HoldArming)
	h.page.Release("first")
	if r := running.Await(); r.Error != nil || r.IsError || !strings.Contains(r.Text(), "released first") {
		t.Errorf("the call running at the take was answered %+v %q, want its own result", r.Error, r.Text())
	}
	h.expect(t, h.relay, "the hold once the running call ended", jobA, 1, browser.HoldHeld)
	h.relay.Send(released)
	h.expect(t, h.relay, "the first hold released", "", 0, "")
	toldOnce(t, h.model.Call("browser_snapshot", nil), "the first call once the first hold ended", lost)
	cancelled := h.model.Begin("browser_evaluate", map[string]any{"function": h.page.Await("second")})
	h.page.Arrived("second")
	h.relay.Send(holdOf(jobA, 2))
	h.expect(t, h.relay, "the second hold placed over a running call", jobA, 2, browser.HoldArming)
	cancelled.Cancel()
	h.expect(t, h.relay, "the second hold once the model cancelled its call", jobA, 2, browser.HoldHeld)
}

// holdSeen is the probe's answer to a hold or a control op: what the call
// answered, the hold, every cut and log entry so far, every record the
// control sent its job's relay and every tab call of its own, and the tabs
// the live hold's report keeps.
type holdSeen struct {
	Answered json.RawMessage    `json:"answered"`
	Hold     *browser.StateHold `json:"hold"`
	Cuts     []struct {
		Job  string `json:"job"`
		Text string `json:"text"`
	} `json:"cuts"`
	Logged []struct {
		Kind  string `json:"kind"`
		Epoch int64  `json:"epoch"`
		Why   string `json:"why"`
		Late  bool   `json:"late"`
	} `json:"logged"`
	Sent []struct {
		Job    string          `json:"job"`
		Header json.RawMessage `json:"header"`
	} `json:"sent"`
	Calls []struct {
		Job  string         `json:"job"`
		Tool string         `json:"tool"`
		Args map[string]any `json:"args"`
	} `json:"calls"`
	Guarded []string `json:"guarded"`
	After   string   `json:"after"`
	Kept    *struct {
		Opened int `json:"opened"`
		Closed int `json:"closed"`
	} `json:"kept"`
}

// holdDo calls the probe's hold, one on the probe's clock under the box's
// bounds, with args: "new" makes it.
func holdDo(t *testing.T, p *boxhelpertest.Probe, call string, args ...any) holdSeen {
	t.Helper()
	if args == nil {
		args = []any{}
	}
	var got holdSeen
	p.Do(map[string]any{"op": "hold", "call": call, "args": args}, &got)
	return got
}

// advance moves the probe's clock ms on, every timer due run.
func advance(p *boxhelpertest.Probe, ms int) {
	p.Do(map[string]any{"op": "advance", "ms": ms}, &struct{}{})
}

// at fails t unless seen's hold is job's at epoch in phase, none where phase
// is empty.
func at(t *testing.T, what string, seen holdSeen, job string, epoch int64, phase browser.HoldPhase) {
	t.Helper()
	var want *browser.StateHold
	if phase != "" {
		want = &browser.StateHold{Job: job, Epoch: epoch, Phase: phase}
	}
	if !same(seen.Hold, want) {
		t.Errorf("%s: the hold is %+v, want %+v", what, seen.Hold, want)
	}
}

// A CALL STILL RUNNING AT THE ARMING BOUND IS CUT OFF: a hold arming over a
// running call, restated as its hub restates it, is still arming a
// millisecond short of browser.ArmLimit past its placement, and at it cuts
// the job's calls off with the hold's own cut and holds. On the probe's clock
// on each Node; and on the newest pair with the bound shortened, a call
// awaiting a page that never answers is answered with the cut, byte for byte,
// as an error, and the hold holds.
//
// Mutations, each red: arm without bound; count the bound from the last
// restatement.
func TestACallStillRunningAtTheArmingBoundIsCutOff(t *testing.T) {
	t.Parallel()
	limit := int(browser.ArmLimit.Milliseconds())
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		holdDo(t, p, "new")
		holdDo(t, p, "flown", jobA, 1)
		at(t, "the hold placed over a running call", holdDo(t, p, "restated", jobA, holdOf(jobA, 1)), jobA, 1,
			browser.HoldArming)
		left := limit - 1
		for ; left > 25_000; left -= 25_000 {
			advance(p, 25_000)
			holdDo(t, p, "restated", jobA, holdOf(jobA, 1))
		}
		advance(p, left)
		if seen := holdDo(t, p, "state"); len(seen.Cuts) != 0 {
			t.Errorf("a millisecond short of the arming bound the hold cut %+v", seen.Cuts)
		} else {
			at(t, "a millisecond short of the arming bound", seen, jobA, 1, browser.HoldArming)
		}
		advance(p, 1)
		seen := holdDo(t, p, "state")
		at(t, "at the arming bound", seen, jobA, 1, browser.HoldHeld)
		if len(seen.Cuts) != 1 || seen.Cuts[0].Job != jobA || seen.Cuts[0].Text != cutOff {
			t.Errorf("at the arming bound the hold cut %+v, want job A's calls with its cut", seen.Cuts)
		}
	})

	h := hold(t, boxhelpertest.Options{Config: map[string]any{"control": map[string]any{"arm_limit_ms": 1500}}})
	running := h.model.Begin("browser_evaluate", map[string]any{"function": h.page.Await("never")})
	h.page.Arrived("never")
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "the hold placed over a call that never ends", jobA, 1, browser.HoldArming)
	if r := running.Await(); r.Error != nil || !r.IsError || r.Text() != cutOff {
		t.Errorf("the call running at the arming bound was answered %+v %q, want an error of the cut alone",
			r.Error, r.Text())
	}
	h.expect(t, h.relay, "the hold once its arming bound cut the call off", jobA, 1, browser.HoldHeld)
}

// A HOLD LAPSES WHEN ITS RENEWALS STOP: a hold never restated lives a
// millisecond short of its time to live and ends at it; one restated every
// 25 seconds lives on, a millisecond short of its time to live past the last
// restatement it lives yet, and at it ends; each end logged as lapsed. On
// the probe's clock on each Node.
//
// Mutations, each red: never lapse; lapse from the placement.
func TestAHoldLapsesWhenItsRenewalsStop(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		holdDo(t, p, "new")
		lapses := func(what string, epoch int64) {
			t.Helper()
			advance(p, 29_999)
			at(t, what+", a millisecond short of its time to live", holdDo(t, p, "state"), jobA, epoch, browser.HoldHeld)
			advance(p, 1)
			seen := holdDo(t, p, "state")
			at(t, what+", at its time to live", seen, "", 0, "")
			if n := len(seen.Logged); n == 0 || seen.Logged[n-1].Kind != "hold_ended" || seen.Logged[n-1].Why != "lapsed" ||
				seen.Logged[n-1].Epoch != epoch {
				t.Errorf("%s, the box logged %+v, want epoch %d's end as lapsed", what, seen.Logged, epoch)
			}
		}
		holdDo(t, p, "restated", jobA, holdOf(jobA, 1))
		lapses("a hold never restated", 1)
		holdDo(t, p, "restated", jobA, holdOf(jobA, 2))
		for range 3 {
			advance(p, 25_000)
			at(t, "a renewal 25 s on", holdDo(t, p, "restated", jobA, holdOf(jobA, 2)), jobA, 2, browser.HoldHeld)
		}
		lapses("a hold whose renewals stopped", 2)
	})
}

// A STALE HOLD NEVER OUTLIVES ITS JOB: a relay's hello of another job, and a
// model connection of another job, each end the hold at once; an earlier
// epoch of the job is ignored; the same epoch is placed again once its hold
// has gone, but never once its ended came, whose lease will not live again;
// a hold naming another job than its relay's is refused, and a hold of epoch
// 0 ends the live one. On the probe's clock on each Node; and on the newest
// pair through relay.sock and the shim, where the refused hold ends the
// relay's connection.
//
// Mutations, each red: ignore another job's hello; take an earlier epoch;
// place an epoch again after its ended.
func TestAStaleHoldNeverOutlivesItsJob(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		holdDo(t, p, "new")
		at(t, "epoch 3 placed", holdDo(t, p, "restated", jobA, holdOf(jobA, 3)), jobA, 3, browser.HoldHeld)
		at(t, "epoch 2 after it", holdDo(t, p, "restated", jobA, holdOf(jobA, 2)), jobA, 3, browser.HoldHeld)
		at(t, "job B's relay's hello", holdDo(t, p, "relayed", jobB), "", 0, "")
		at(t, "epoch 3 again", holdDo(t, p, "restated", jobA, holdOf(jobA, 3)), jobA, 3, browser.HoldHeld)
		at(t, "job A's model connection", holdDo(t, p, "model", jobA), jobA, 3, browser.HoldHeld)
		at(t, "job B's model connection", holdDo(t, p, "model", jobB), "", 0, "")
		at(t, "epoch 4 placed", holdDo(t, p, "restated", jobA, holdOf(jobA, 4)), jobA, 4, browser.HoldHeld)
		at(t, "epoch 4's ended", holdDo(t, p, "closed", jobA, 4), "", 0, "")
		at(t, "epoch 4 again after its ended", holdDo(t, p, "restated", jobA, holdOf(jobA, 4)), "", 0, "")
		at(t, "epoch 5 after it", holdDo(t, p, "restated", jobA, holdOf(jobA, 5)), jobA, 5, browser.HoldHeld)
		var refused string
		if seen := holdDo(t, p, "restated", jobB, holdOf(jobA, 6)); json.Unmarshal(seen.Answered, &refused) != nil ||
			refused != "hold_of_another_job" {
			t.Errorf("a hold of job A from job B's relay was answered %s, want refused as another job's", seen.Answered)
		}
		at(t, "a hold of epoch 0", holdDo(t, p, "restated", jobA, released), "", 0, "")
	})

	h := hold(t, boxhelpertest.Options{})
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "job A's hold placed", jobA, 1, browser.HoldHeld)
	other := h.dial(t, jobB)
	h.relay.AwaitClosed("job A's relay, once job B's said its hello")
	h.expect(t, other, "the state job B's relay is sent", "", 0, "")
	other.Send(holdOf(jobB, 1))
	h.expect(t, other, "job B's hold placed", jobB, 1, browser.HoldHeld)
	h.box.MCP(t, jobA).Initialize("2025-11-25", map[string]any{})
	h.expect(t, other, "job B's hold once job A's model connected", "", 0, "")
	other.Send(holdOf(jobA, 1))
	other.AwaitClosed("job B's relay, once it handed on a hold of job A")
}

// THE NEXT LEASE'S HOLD IS THE LATER ONE of a job, even where the record of the leases' numbers was lost between the
// two, on the numbers as they are, thirteen digits long.
//
// Mutations: count on from the record alone; compare them in 32 bits.
func TestTheNextLeasesHoldIsTheLaterOneAcrossALoss(t *testing.T) {
	t.Parallel()
	older, newer := kvtest.AcrossALoss(t)
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		holdDo(t, p, "new")
		at(t, "the first lease's hold", holdDo(t, p, "restated", jobA, holdOf(jobA, int(older))), jobA, older, browser.HoldHeld)
		at(t, "once it ended", holdDo(t, p, "closed", jobA, older), jobA, 0, "")
		at(t, "the next lease's", holdDo(t, p, "restated", jobA, holdOf(jobA, int(newer))), jobA, newer, browser.HoldHeld)
		at(t, "the first one's, said again", holdDo(t, p, "restated", jobA, holdOf(jobA, int(older))), jobA, newer, browser.HoldHeld)
	})
}

// A HOLD OUTLIVES ITS OWN JOB'S CONNECTIONS: its job's relay saying its hello
// again, its model connection closing and the next one connecting each leave
// it, since only another job's hello says the job is gone. On the probe's
// clock on each Node; and on the newest pair through relay.sock and the shim,
// where the relay that replaced the last is sent the hold, and a call on the
// model's next connection is refused in its words.
//
// Mutations, each red: end the hold at its own job's relay hello; end it as
// the model connection closes.
func TestAHoldOutlivesItsOwnJobsConnections(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		holdDo(t, p, "new")
		at(t, "job A's hold placed", holdDo(t, p, "restated", jobA, holdOf(jobA, 1)), jobA, 1, browser.HoldHeld)
		at(t, "job A's relay's hello again", holdDo(t, p, "relayed", jobA), jobA, 1, browser.HoldHeld)
		at(t, "job A's model connection closed", holdDo(t, p, "model"), jobA, 1, browser.HoldHeld)
		at(t, "job A's next model connection", holdDo(t, p, "model", jobA), jobA, 1, browser.HoldHeld)
	})

	h := hold(t, boxhelpertest.Options{})
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "job A's hold placed", jobA, 1, browser.HoldHeld)
	again := h.dial(t, jobA)
	h.relay.AwaitClosed("job A's relay, once its next said its hello")
	var s browser.State
	first := func(boxhelpertest.Record) bool { return true }
	again.Next("state", "the state job A's next relay is sent", first).Decode(t, &s)
	if want := (&browser.StateHold{Job: jobA, Epoch: 1, Phase: browser.HoldHeld}); !same(s.Hold, want) {
		t.Errorf("job A's next relay was sent the hold %+v, want %+v", s.Hold, want)
	}
	h.model.Close()
	again.Next("checkin", "the check-in once job A's model connection closed", func(r boxhelpertest.Record) bool {
		var c browser.Checkin
		r.Decode(t, &c)
		return !c.Connected
	})
	next := h.box.MCP(t, jobA)
	next.Initialize("2025-11-25", map[string]any{})
	if r := next.Call("browser_snapshot", nil); r.Error != nil || !r.IsError || r.Text() != refusal {
		t.Errorf("a call on job A's next model connection was answered %+v %q, want the hold's refusal", r.Error,
			r.Text())
	}
}

// A HOLD OFF ITS SHAPE IS REFUSED: a hold whose epoch is no positive integer,
// whose time to live is none or past coord.BrowserControlTTL, one of whose
// sentences is missing, empty or past browser.MaxHoldWordsBytes, or which
// sets a key this build does not declare, a release among them, is answered
// bad_hold, which ends its relay's connection, and the live hold stands; one
// at each bound is taken. On the probe's clock on each Node.
//
// Mutations, each red: take any time to live; take a sentence of any length;
// carry out a hold short of a key it sets.
func TestAHoldOffItsShapeIsRefused(t *testing.T) {
	t.Parallel()
	ttlMax := coord.BrowserControlTTL.Milliseconds()
	refused := map[string]func(h map[string]any){
		"an epoch of no integer":          func(h map[string]any) { h["epoch"] = 2.5 },
		"an epoch below 1":                func(h map[string]any) { h["epoch"] = -1 },
		"no time to live":                 func(h map[string]any) { h["ttl_ms"] = 0 },
		"a time to live past the lease's": func(h map[string]any) { h["ttl_ms"] = ttlMax + 1 },
		"no lost words":                   func(h map[string]any) { delete(h, "lost") },
		"an empty refusal":                func(h map[string]any) { h["refusal"] = "" },
		"a cut past the words' bound": func(h map[string]any) {
			h["cut"] = strings.Repeat("x", browser.MaxHoldWordsBytes+1)
		},
		"a key this build does not declare": func(h map[string]any) { h["holder"] = "jane" },
		"a release setting a key this build does not declare": func(h map[string]any) {
			for key := range h {
				delete(h, key)
			}
			h["t"], h["v"], h["epoch"], h["since"] = "hold", 1, 0, 1764940000000
		},
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		holdDo(t, p, "new")
		holdDo(t, p, "restated", jobA, holdOf(jobA, 1))
		for what, change := range refused {
			h := holdOf(jobA, 2)
			change(h)
			seen := holdDo(t, p, "restated", jobA, h)
			var why string
			if json.Unmarshal(seen.Answered, &why) != nil || why != "bad_hold" {
				t.Errorf("a hold of %s was answered %s, want bad_hold", what, seen.Answered)
			}
			at(t, "after a hold of "+what, seen, jobA, 1, browser.HoldHeld)
		}
		h := holdOf(jobA, 2)
		h["ttl_ms"], h["refusal"] = ttlMax, strings.Repeat("x", browser.MaxHoldWordsBytes)
		at(t, "a hold at each bound", holdDo(t, p, "restated", jobA, h), jobA, 2, browser.HoldHeld)
	})
}
