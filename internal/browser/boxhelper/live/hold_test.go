package live_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/live"
)

// holdRecord is a hold record on relay.sock, as a relay hands one on.
type holdRecord struct {
	T string `json:"t"`
	V int    `json:"v"`
	browser.Hold
}

// aHold is a hold of job A at epoch, its words naming it.
func aHold(epoch int64) browser.Hold {
	return browser.Hold{Job: jobA, Epoch: epoch, TTLMS: 30_000, Refusal: "jane has had your browser.",
		Cut: "This browser call was stopped.", Lost: "jane had your browser, and Crewlet lost touch with it."}
}

// nextHold is the next hold record c carries, decoded whole.
func nextHold(t *testing.T, c *boxhelpertest.RelaySock, what string) holdRecord {
	t.Helper()
	var h holdRecord
	c.Next("hold", what, func(boxhelpertest.Record) bool { return true }).Decode(t, &h)
	return h
}

// THE RELAY HANDS ITS SUPERVISOR THE HOLD ITS HUB STATES: each poll's answer
// stating a hold has it handed on whole, and restated with every later answer
// that states it, which renews it; an answer stating none hands on a hold of
// epoch 0; and after a new hello the relay restates its watch and then what is
// left of the newest hold before anything else. On each Node, on a fake bridge
// and a stand-in supervisor.
//
// Mutations, each red: hand a hold on only when it changes; hand nothing on
// for an answer stating none; restate no hold after a hello.
func TestTheRelayHandsItsSupervisorTheHoldItsHubStates(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		r := relayOn(t, env, boxhelpertest.Options{})
		r.bridge.Await("the relay's first poll", 0, boxhelpertest.Verb("poll"))
		if h := nextHold(t, r.conn, "the hold of the first answer"); h.T != "hold" || h.Epoch != 0 || h.Job != "" {
			t.Errorf("the first answer, stating no hold, was handed on as %+v, want a hold of epoch 0 alone", h)
		}
		r.bridge.Place(aHold(1))
		if h := nextHold(t, r.conn, "the placed hold"); h.T != "hold" || h.V != 1 || h.Hold != aHold(1) {
			t.Errorf("the placed hold was handed on as %+v, want %+v whole", h, aHold(1))
		}
		r.bridge.Watch(true, browser.WatchFPS)
		r.conn.Next("watch", "the watch of the next answer", func(rec boxhelpertest.Record) bool {
			var w browser.Watch
			rec.Decode(t, &w)
			return w.On
		})
		if h := nextHold(t, r.conn, "the hold the next answer restates"); h.Hold != aHold(1) {
			t.Errorf("the next answer's hold was handed on as %+v, want %+v restated", h, aHold(1))
		}
		r.bridge.Release()
		if h := nextHold(t, r.conn, "the released hold"); h.Epoch != 0 || h.Job != "" || h.Refusal != "" {
			t.Errorf("an answer stating no hold was handed on as %+v, want a hold of epoch 0 alone", h)
		}
		r.bridge.Place(aHold(2))
		nextHold(t, r.conn, "the second hold")
		r.conn.Close()
		again := r.si.Accept("the relay's next connection")
		again.Answer(helperOf(t, r.box), aBoot)
		h := nextHold(t, again, "the hold restated after the hello")
		whole := h.Hold
		whole.TTLMS = aHold(2).TTLMS
		if whole != aHold(2) || h.TTLMS < 1 || h.TTLMS > aHold(2).TTLMS {
			t.Errorf("after the hello the relay restated the hold %+v, want what is left of %+v", h, aHold(2))
		}
		var order []string
		for _, rec := range again.Records() {
			order = append(order, rec.T)
		}
		order = order[:min(3, len(order))]
		if strings.Join(order, ",") != "hello,watch,hold" {
			t.Errorf("the relay's first records on its new connection were %v, want its hello, its watch, then "+
				"its hold", order)
		}
	})
}

// EVERY RECORD OF A HOLD FITS RELAY.SOCK'S HEADER BOUND: a hold whose three
// sentences each run browser.MaxHoldWordsBytes of a character JSON escapes
// to six bytes, the worst a sentence the box takes can be, and an ended whose
// words run so, each cross relay.sock within live.MaxHeaderBytes with their
// records' own fields, and arrive whole. On each Node, whose JSON writes
// them.
//
// Mutations, each red: bound a header at 64 KiB; bound it at 16 KiB, under
// the worst ended.
func TestEveryRecordOfAHoldFitsRelaySocksHeaderBound(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		r := relayOn(t, env, boxhelpertest.Options{})
		worst := strings.Repeat("\x01", browser.MaxHoldWordsBytes)
		r.bridge.Release(endedCmd(1, worst))
		ended := r.conn.Next("ended", "the worst ended", func(boxhelpertest.Record) bool { return true })
		var e endedRecord
		ended.Decode(t, &e)
		if e.Epoch != 1 || e.Words != worst {
			t.Errorf("the worst ended arrived as epoch %d with %d bytes of words, want epoch 1 with %d", e.Epoch,
				len(e.Words), browser.MaxHoldWordsBytes)
		}
		t.Logf("the worst ended's record takes %d bytes of a header's %d", len(ended.Header), live.MaxHeaderBytes)
		hold := browser.Hold{Job: jobA, Epoch: 2, TTLMS: 30_000, Refusal: worst, Cut: worst, Lost: worst}
		r.bridge.Place(hold)
		rec := r.conn.Next("hold", "the worst hold", func(rec boxhelpertest.Record) bool {
			var h holdRecord
			rec.Decode(t, &h)
			return h.Epoch == 2
		})
		var h holdRecord
		rec.Decode(t, &h)
		if h.Hold != hold {
			t.Errorf("the worst hold arrived as %d, %d and %d bytes of words, want each %d", len(h.Refusal), len(h.Cut),
				len(h.Lost), browser.MaxHoldWordsBytes)
		}
		t.Logf("the worst hold's record takes %d bytes of a header's %d", len(rec.Header), live.MaxHeaderBytes)
	})
}

// relayHeld is the probe's answer to a relay_hold op: each poll the relay
// asked, and every record it handed a supervisor, with the link it went on.
type relayHeld struct {
	Polls []struct {
		At    int64  `json:"at"`
		Query string `json:"query"`
	} `json:"polls"`
	Records []heldRecord `json:"records"`
}

// heldRecord is a record a relay handed its stand-in supervisor, decoded as a
// hold, or as an ended its words too, with the link it went on and when, on
// the probe's clock.
type heldRecord struct {
	holdRecord
	Words string `json:"words"`
	Link  int    `json:"link"`
	At    int64  `json:"at"`
}

// on is every record of type kind the relay handed on link, in order.
func (r relayHeld) on(link int, kind string) []heldRecord {
	var out []heldRecord
	for _, rec := range r.Records {
		if rec.Link == link && rec.T == kind {
			out = append(out, rec)
		}
	}
	return out
}

// relayHold is the probe's relay_hold op in a box of env: polls answered as
// answers say, each {after, hold}, the supervisor's link closed at each of
// breaks, until ms on.
func relayHold(t *testing.T, env boxhelpertest.Env, answers []map[string]any, breaks []int, until int) relayHeld {
	t.Helper()
	var got relayHeld
	boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t).Do(map[string]any{"op": "relay_hold",
		"answers": answers, "breaks": breaks, "until": until}, &got)
	return got
}

// A RELAY RESTATES A HOLD ONLY FOR WHAT ITS ANSWER LEFT IT: after a hello the
// relay hands its supervisor the newest answer's hold for that answer's time
// to live less the time since it came, and not at all once that has run out,
// so a box holds no longer than its hub last said however its relay
// reconnects; a time to live that is no positive integer goes as it came, for
// the supervisor to refuse. On the probe's clock on each Node: one answer
// states a hold for 30 s, no poll is answered after it, and the supervisor's
// link breaks 10 s and 45 s on; another states one for no time at all.
//
// Mutations, each red: restate the hold as its answer stated it; drop a hold
// whose time to live is none.
func TestARelayRestatesAHoldOnlyForWhatItsAnswerLeftIt(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		got := relayHold(t, env, []map[string]any{{"hold": aHold(1)}}, []int{10_000, 45_000}, 50_000)
		answered := got.on(1, "hold")
		if len(answered) != 1 || answered[0].Hold != aHold(1) {
			t.Fatalf("the answer's hold was handed on as %+v, want %+v whole", answered, aHold(1))
		}
		restated := got.on(2, "hold")
		if len(restated) != 1 {
			t.Fatalf("after the hello 10 s on the relay restated %+v, want the hold once", restated)
		}
		age := restated[0].At - answered[0].At
		want := aHold(1)
		want.TTLMS -= age
		if restated[0].Hold != want {
			t.Errorf("%d ms after its answer the hold was restated as %+v, want %+v", age, restated[0].Hold, want)
		}
		if len(got.on(3, "hello")) != 1 {
			t.Fatalf("the relay said no hello on a third link after the break 45 s on: %+v", got.Records)
		}
		if late := got.on(3, "hold"); len(late) != 0 {
			t.Errorf("after the hello 45 s on, past the hold's time to live, the relay restated %+v, want none",
				late)
		}
		none := aHold(1)
		none.TTLMS = 0
		got = relayHold(t, env, []map[string]any{{"hold": none}}, []int{1_000}, 2_000)
		for link := 1; link <= 2; link++ {
			if h := got.on(link, "hold"); len(h) != 1 || h[0].Hold != none {
				t.Errorf("on link %d a hold of no time to live went as %+v, want it as it came, for the "+
					"supervisor to refuse", link, h)
			}
		}
	})
}

// AN ANSWER WHOSE HOLD NAMES ANOTHER JOB IS UNREAD: its hold reaches no
// supervisor and the next poll names the hub and level of the answer before
// it, as after any answer off its shape, and the answer after it is read. On
// the probe's clock on each Node.
//
// Mutation: hand on a hold whatever job it names.
func TestAnAnswerWhoseHoldNamesAnotherJobIsUnread(t *testing.T) {
	t.Parallel()
	other := aHold(2)
	other.Job = jobB
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		got := relayHold(t, env, []map[string]any{{"hold": aHold(1)}, {"hold": other}, {"hold": nil}}, nil, 5_000)
		var handed []string
		for _, h := range got.on(1, "hold") {
			handed = append(handed, fmt.Sprintf("%q at %d", h.Job, h.Epoch))
		}
		if want := []string{fmt.Sprintf("%q at 1", jobA), `"" at 0`}; !slices.Equal(handed, want) {
			t.Errorf("the relay handed on the holds %q, want job A's and then none: job B's is no hold of its job",
				handed)
		}
		var asked []string
		for _, p := range got.Polls {
			asked = append(asked, p.Query)
		}
		want := []string{"hub=&level=0", "hub=probe&level=1", "hub=probe&level=1", "hub=probe&level=3"}
		if !slices.Equal(asked, want) {
			t.Errorf("the relay's polls asked %q, want %q: the unread answer names nothing", asked, want)
		}
	})
}
