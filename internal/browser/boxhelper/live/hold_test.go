package live_test

import (
	"encoding/json"
	"fmt"
	"reflect"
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

// EVERY RECORD OF A HOLD FITS RELAY.SOCK'S HEADER BOUND: a batch queued from
// a body at browser.MaxBatchBytes, a hold whose three sentences each run
// browser.MaxHoldWordsBytes, and an ended whose words run so, each of a
// character JSON escapes to six bytes, the longest it writes any, cross
// relay.sock within live.MaxHeaderBytes with their records' own fields, and
// arrive whole; a hold's report the supervisor sends at the most the relay
// posts, browser.MaxOutcomeBytes with its hubs, and an answer copying
// browser.MaxTextChars four-byte code points cross whole and are posted so.
// On each Node, whose JSON writes them.
//
// Mutations, each red: bound a header at 64 KiB; at 16, 20 and 63 KiB, under
// the worst batch, ended and report; copy 30,000 code points.
func TestEveryRecordOfAHoldFitsRelaySocksHeaderBound(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		r := relayOn(t, env, boxhelpertest.Options{})
		batch := worstBatch(t, 1)
		r.bridge.Command(batch.Command(1))
		queued := r.conn.Next("batch", "the worst batch", func(boxhelpertest.Record) bool { return true })
		var b batchRecord
		queued.Decode(t, &b)
		if b.T != "batch" || b.Epoch != 1 || b.Seq != batch.Seq || b.Boot != batch.Boot ||
			!reflect.DeepEqual(b.Events, batch.Events) {
			t.Errorf("the worst batch arrived as epoch %d, seq %d with %d events, want epoch 1, seq %d with its %d "+
				"events as queued", b.Epoch, b.Seq, len(b.Events), batch.Seq, len(batch.Events))
		}
		t.Logf("the worst batch's record takes %d bytes of a header's %d", len(queued.Header), live.MaxHeaderBytes)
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
		report := worstReport(t, 2, browser.MaxOutcomeBytes-len(`,"hubs":1`))
		r.conn.Send(report)
		posted := r.bridge.Await("the worst report", 0, boxhelpertest.Verb("outcome"))
		var got, sent browser.HoldReport
		if err := json.Unmarshal(posted.Body, &got); err != nil || len(posted.Body) != browser.MaxOutcomeBytes {
			t.Fatalf("the worst report was posted as %d bytes (%v), want %d", len(posted.Body), err,
				browser.MaxOutcomeBytes)
		}
		sent.Hubs = 1
		if err := json.Unmarshal(mustJSON(t, report), &sent); err != nil || !reflect.DeepEqual(got, sent) {
			t.Errorf("the worst report was posted as %+v, want it as sent with the one hub that stated it", got)
		}
		copied := strings.Repeat("\U0001D11E", browser.MaxTextChars)
		r.conn.Send(map[string]any{"t": "outcome", "v": 1, "epoch": 2, "seq": 1, "result": "applied", "applied": 1,
			"copied": copied, "copied_cut": true})
		answered := r.bridge.Await("the widest copy's answer", posted.N, boxhelpertest.Verb("outcome"))
		var o struct {
			Seq       int64  `json:"seq"`
			Copied    string `json:"copied"`
			CopiedCut bool   `json:"copied_cut"`
		}
		if err := json.Unmarshal(answered.Body, &o); err != nil || o.Seq != 1 || o.Copied != copied || !o.CopiedCut {
			t.Errorf("the widest copy's answer was posted as %d bytes (%v), want its %d code points whole",
				len(answered.Body), err, browser.MaxTextChars)
		}
		t.Logf("the widest copy's answer takes %d bytes of a header's %d", len(answered.Body), live.MaxHeaderBytes)
	})
}

// batchRecord is a batch record on relay.sock, as a relay hands one on,
// stamped with when it did.
type batchRecord struct {
	T            string `json:"t"`
	V            int    `json:"v"`
	Epoch        int64  `json:"epoch"`
	DispatchedMS int64  `json:"dispatched_ms"`
	browser.Batch
}

// worstBatch is a batch of seq whose body takes browser.MaxBatchBytes as JSON
// writes it: select events, each choosing a value of a control character JSON
// writes as six bytes, MaxOptionValueBytes of them but the last's, which runs
// to the bound, its last few bytes plain where six do not divide what is left.
func worstBatch(t *testing.T, seq int64) browser.Batch {
	t.Helper()
	chosen := func(value string) browser.Event {
		return browser.Event{Kind: browser.EventSelect, Select: "s1", Value: value}
	}
	b := browser.Batch{Seq: seq, Boot: aBoot}
	for len(mustJSON(t, b)) <= browser.MaxBatchBytes {
		b.Events = append(b.Events, chosen(strings.Repeat("\x01", browser.MaxOptionValueBytes)))
	}
	b.Events[len(b.Events)-1] = chosen("a")
	pad := browser.MaxBatchBytes - len(mustJSON(t, b)) + 1
	last := strings.Repeat("\x01", pad/6) + strings.Repeat("a", pad%6)
	b.Events[len(b.Events)-1] = chosen(last)
	if got := len(mustJSON(t, b)); got != browser.MaxBatchBytes || len(last) > browser.MaxOptionValueBytes ||
		len(b.Events) > browser.MaxBatchEvents {
		t.Fatalf("the worst batch takes %d bytes in %d events, its last value %d, want %d within the bounds", got,
			len(b.Events), len(last), browser.MaxBatchBytes)
	}
	return b
}

// worstReport is a hold's report of epoch, as the supervisor sends it,
// whose record takes bytes as JSON writes it: one tab's title padded with a
// control character JSON writes as six bytes.
func worstReport(t *testing.T, epoch, bytes int) map[string]any {
	t.Helper()
	tab := map[string]any{"id": "t1", "title": "", "origin": "https://example.com"}
	report := map[string]any{"t": "hold_report", "v": 1, "epoch": epoch, "id": "0123456789abcdef",
		"origins": []string{"https://example.com"}, "tabs_opened": []any{tab}, "tabs_closed": []any{}, "more": 0,
		"model_refused": 1, "cut": false}
	pad := bytes - len(mustJSON(t, report))
	tab["title"] = strings.Repeat("\x01", pad/6) + strings.Repeat("a", pad%6)
	if got := len(mustJSON(t, report)); got != bytes {
		t.Fatalf("the worst report takes %d bytes, want %d", got, bytes)
	}
	return report
}

// THE RELAY POSTS EVERY OUTCOME UNTIL TAKEN OR FOR THIRTY SECONDS: a hold's
// report the supervisor sends is posted to the outcome verb as it came, t and
// id kept, with how many hubs' answers stated its hold, two here; retried at
// the verb's backoff through a 503 and a 404 of a node of another build until
// a 204 takes it; posted once where a 400 refuses it; every post turned away,
// given up live.OutcomeGiveUpMS after the first; and a second report of the
// epoch, its hold placed again, posted beside the first's retries. On the
// probe's clock on each Node.
//
// Mutations, each red: post once; leave hubs out; post on past the give-up;
// post one report an epoch at a time.
func TestTheRelayPostsEveryOutcomeUntilTakenOrForThirtySeconds(t *testing.T) {
	t.Parallel()
	report := map[string]any{"t": "hold_report", "v": 1, "epoch": 1, "id": "0123456789abcdef",
		"origins": []string{"https://example.com"}, "tabs_opened": []any{}, "tabs_closed": []any{}, "more": 0,
		"model_refused": 2, "cut": false}
	again := map[string]any{"t": "hold_report", "v": 1, "epoch": 1, "id": "fedcba9876543210", "origins": []string{},
		"tabs_opened": []any{}, "tabs_closed": []any{}, "more": 0, "model_refused": 0, "cut": false}
	answers := []map[string]any{{"hold": aHold(1), "hub": "h1"}, {"hold": aHold(1), "hub": "h2"},
		{"hold": nil, "hub": "h2"}}
	refused := func(status int, code string, n int) []map[string]any {
		return slices.Repeat([]map[string]any{{"status": status, "code": code}}, n)
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		postedOf := func(reports []any, outcomes []map[string]any) []heldPost {
			var got relayHeld
			probe.Do(map[string]any{"op": "relay_hold", "answers": answers, "until": 40_000,
				"reports": reports, "outcomes": outcomes}, &got)
			return got.Posts
		}
		posted := func(outcomes []map[string]any) []heldPost {
			return postedOf([]any{[]any{1_000, report}}, outcomes)
		}
		got := posted(append(refused(503, "unavailable", 1), refused(404, "no_route", 1)...))
		var at []int64
		for _, p := range got {
			at = append(at, p.At)
			if p.Body["hubs"] != 2.0 || p.Body["t"] != "hold_report" || p.Body["model_refused"] != 2.0 {
				t.Errorf("the report was posted as %v, want it as sent, t kept, with the two hubs that stated it",
					p.Body)
			}
		}
		if want := []int64{1_000, 1_100, 1_300}; !slices.Equal(at, want) {
			t.Errorf("through a 503 and a 404 the report was posted at %v ms, want %v, until the 204", at, want)
		}
		if got := posted(refused(400, "invalid_body", 1)); len(got) != 1 {
			t.Errorf("a report refused 400 was posted %d times, want once", len(got))
		}
		got = posted(refused(503, "unavailable", 100))
		if last := got[len(got)-1].At; len(got) < 3 || last >= 1_000+live.OutcomeGiveUpMS {
			t.Errorf("every post turned away, the report was posted %d times, the last at %d ms, want it given "+
				"up %d ms after the first", len(got), last, live.OutcomeGiveUpMS)
		}
		var both []string
		for _, p := range postedOf([]any{[]any{1_000, report}, []any{1_050, again}}, refused(503, "unavailable", 1)) {
			both = append(both, fmt.Sprintf("%v at %d", p.Body["id"], p.At))
		}
		want := []string{"0123456789abcdef at 1000", "fedcba9876543210 at 1050", "0123456789abcdef at 1100"}
		if !slices.Equal(both, want) {
			t.Errorf("a second report of the epoch while the first was retried was posted as %q, want %q", both, want)
		}
	})
}

// relayHeld is the probe's answer to a relay_hold op: each poll the relay
// asked, every record it handed a supervisor, with the link it went on, and
// each outcome it posted.
type relayHeld struct {
	Polls []struct {
		At    int64  `json:"at"`
		Query string `json:"query"`
	} `json:"polls"`
	Records []heldRecord `json:"records"`
	Posts   []heldPost   `json:"posts"`
}

// heldPost is an outcome a relay posted, when on the probe's clock and its
// body.
type heldPost struct {
	At   int64          `json:"at"`
	Body map[string]any `json:"body"`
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
