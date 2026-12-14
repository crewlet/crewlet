package live_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/live"
)

// endWords is the engine's words for the end of epoch, a text no page or
// server writes.
func endWords(epoch int64) string {
	return fmt.Sprintf("jane had your browser from 14:05 to 14:%02d UTC, and let it go.", 5+epoch)
}

// endedCmd is a hub's ended command for epoch, in words.
func endedCmd(epoch int64, words string) browser.Command {
	return browser.Command{Kind: browser.CommandEnded, Epoch: epoch, Words: words}
}

// toldCmd is a hub's told command for epoch: a run's wait told the model of
// that end.
func toldCmd(epoch int64) browser.Command {
	return browser.Command{Kind: browser.CommandTold, Epoch: epoch}
}

// endedRecord is an ended record on relay.sock, as a relay hands one on.
type endedRecord struct {
	T     string `json:"t"`
	V     int    `json:"v"`
	Epoch int64  `json:"epoch"`
	Words string `json:"words"`
}

// nextEnded is the next ended record c carries of epoch, decoded whole.
func nextEnded(t *testing.T, c *boxhelpertest.RelaySock, what string, epoch int64) endedRecord {
	t.Helper()
	var e endedRecord
	c.Next("ended", what, func(r boxhelpertest.Record) bool {
		r.Decode(t, &e)
		return e.Epoch == epoch
	}).Decode(t, &e)
	return e
}

// handedOn is what of a person's control c carried, in order: each hold,
// ended and told by its epoch, and any other record by its type, its hello
// and watches aside.
func handedOn(t *testing.T, c *boxhelpertest.RelaySock) []string {
	t.Helper()
	var out []string
	for _, rec := range c.Records() {
		var e endedRecord
		switch rec.T {
		case "hello", "watch":
		case "hold", "ended", "told":
			rec.Decode(t, &e)
			out = append(out, fmt.Sprintf("%s %d", rec.T, e.Epoch))
		default:
			out = append(out, rec.T)
		}
	}
	return out
}

// THE RELAY HANDS A HOLD OVER BEFORE ITS COMMANDS AND ITS END AFTER: from one
// answer stating a hold and an ended of an earlier epoch, the supervisor's
// side reads the hold, then the ended; from one stating none with an ended of
// that hold's epoch and a told of it, the ended, the told (its epoch alone),
// then the hold of epoch 0, so the end reaches the box in the engine's words
// before the hold that carried none is let go; a kind this build does not read
// is logged and handed on to nothing, the commands after it handed on all the
// same. On each Node, on a fake bridge and a stand-in supervisor.
//
// Mutations, each red: hand the commands on before the hold, or the release
// before the commands; hand on a kind this build does not read, a told as
// one, or a told with words.
func TestTheRelayHandsAHoldOverBeforeItsCommandsAndItsEndAfter(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		r := relayOn(t, env, boxhelpertest.Options{})
		r.bridge.Await("the relay's first poll", 0, boxhelpertest.Verb("poll"))
		nextHold(t, r.conn, "the first answer's hold of epoch 0")
		r.bridge.Place(aHold(2), endedCmd(1, endWords(1)))
		if e := nextEnded(t, r.conn, "epoch 1's ended", 1); e.V != 1 || e.Words != endWords(1) {
			t.Errorf("epoch 1's ended was handed on as %+v, want its words whole", e)
		}
		r.bridge.Release(endedCmd(2, endWords(2)), toldCmd(2))
		nextEnded(t, r.conn, "epoch 2's ended", 2)
		var told map[string]any
		r.conn.Next("told", "epoch 2's told", func(boxhelpertest.Record) bool { return true }).Decode(t, &told)
		if want := map[string]any{"t": "told", "v": 1.0, "epoch": 2.0}; !maps.Equal(told, want) {
			t.Errorf("epoch 2's told was handed on as %v, want %v: its epoch alone", told, want)
		}
		r.bridge.Command(browser.Command{Kind: "later", Epoch: 2}, endedCmd(3, endWords(3)))
		nextEnded(t, r.conn, "epoch 3's ended, after a kind this build does not read", 3)
		for _, what := range []string{"the release after epoch 2's ended", "the release after epoch 3's ended"} {
			r.conn.Next("hold", what, func(rec boxhelpertest.Record) bool {
				var e endedRecord
				rec.Decode(t, &e)
				return e.Epoch == 0
			})
		}
		r.relay.AwaitLog("the kind this build does not read, logged", "command_unread")
		want := []string{"hold 0", "hold 2", "ended 1", "ended 2", "told 2", "hold 0", "ended 3", "hold 0"}
		if got := handedOn(t, r.conn); !slices.Equal(got, want) {
			t.Errorf("the relay handed its supervisor %q, want %q: a hold first, its commands in order, a "+
				"release last, and no kind it does not read", got, want)
		}
	})
}

// THE RELAY STAMPS A BATCH AS IT HANDS IT OVER: a hub's batch reaches the
// supervisor's side whole, with dispatched_ms, the relay's clock as it handed
// the batch over: no earlier than the hub queued it and no later than its
// record arrived, so the frame that shows it is timed from the box's own
// handover. On each Node, on a fake bridge and a stand-in supervisor.
//
// Mutation: hand a batch over unstamped.
func TestTheRelayStampsABatchAsItHandsItOver(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		r := relayOn(t, env, boxhelpertest.Options{})
		r.bridge.Await("the relay's first poll", 0, boxhelpertest.Verb("poll"))
		batch := worstBatch(t, 1)
		queued := time.Now().UnixMilli()
		r.bridge.Command(batch.Command(1))
		rec := r.conn.Next("batch", "the batch", func(boxhelpertest.Record) bool { return true })
		arrived := time.Now().UnixMilli()
		var b batchRecord
		rec.Decode(t, &b)
		if b.Seq != batch.Seq || len(b.Events) != len(batch.Events) || b.DispatchedMS < queued ||
			b.DispatchedMS > arrived {
			t.Errorf("the batch arrived as seq %d with %d events, handed over at %d, want seq %d with %d, handed "+
				"over between %d and %d", b.Seq, len(b.Events), b.DispatchedMS, batch.Seq, len(batch.Events), queued,
				arrived)
		}
	})
}

// THE RELAY NAMES A CURSOR ONLY TO THE HUB THAT GAVE IT: its first poll names
// none; after a hub's answers it names that hub's cursor, which moves past
// the commands it handed on; a poll answered by a new hub names that hub's
// own cursor, never the last hub's; and once the seat has moved to a hub of
// an older build, which refuses after, the poll naming the last hub's cursor
// is refused, the next names none and is answered, naming the older hub, and
// no poll to it names one. On the probe's clock, the poll after a refused
// after comes at the backoff's pace, never at once, as does the poll after a
// refusal of one naming none. On each Node.
//
// Mutations, each red: name after=0 before any hub gave a cursor; keep the
// cursor once a poll naming it was refused.
func TestTheRelayNamesACursorOnlyToTheHubThatGaveIt(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		r := relayOn(t, env, boxhelpertest.Options{})
		polled := func(what, query string) boxhelpertest.Request {
			t.Helper()
			return r.bridge.Await(what, 0, func(q boxhelpertest.Request) bool {
				return q.Verb == "poll" && q.Query == query
			})
		}
		if first := r.bridge.Await("the relay's first poll", 0, boxhelpertest.Verb("poll")); first.Query !=
			"hub=&level=0" {
			t.Errorf("the relay's first poll asked %q, want hub=&level=0: no hub has given it a cursor", first.Query)
		}
		hubA := r.bridge.Hub()
		polled("the poll naming hub A's cursor", "hub="+hubA+"&level=0&after=0")
		r.bridge.Command(endedCmd(1, endWords(1)))
		polled("the poll naming the cursor past epoch 1's ended", "hub="+hubA+"&level=0&after=1")
		r.bridge.NewHub()
		hubB := r.bridge.Hub()
		polled("the poll naming hub B, with B's own cursor", "hub="+hubB+"&level=0&after=0")
		r.bridge.Command(endedCmd(2, endWords(2)), endedCmd(3, endWords(3)))
		polled("the poll naming hub B's cursor past its commands", "hub="+hubB+"&level=0&after=2")
		r.bridge.Older()
		hubC := r.bridge.Hub()
		polled("the poll naming hub B without its cursor, once the older hub refused it", "hub="+hubB+"&level=0")
		polled("the poll naming the older hub, with no cursor", "hub="+hubC+"&level=0")
		r.relay.AwaitLog("the refused after, logged", "after_refused")
		for _, q := range r.bridge.Requests() {
			if q.Verb == "poll" && strings.HasPrefix(q.Query, "hub="+hubB+"&level=0&after=1") {
				t.Errorf("a poll named hub B with hub A's cursor: %q", q.Query)
			}
			if q.Verb == "poll" && strings.HasPrefix(q.Query, "hub="+hubC) && strings.Contains(q.Query, "after=") {
				t.Errorf("a poll named the older hub with a cursor: %q", q.Query)
			}
		}

		refused := map[string]any{"status": 400, "code": "invalid_query"}
		got := relayHoldWith(t, env, map[string]any{"until": 10_000, "answers": []map[string]any{
			{"cursor": 3, "commands": []any{}}, refused, {"hub": "older"}, refused}})
		var asked []string
		for _, p := range got.Polls {
			asked = append(asked, p.Query)
		}
		want := []string{"hub=&level=0", "hub=probe&level=1&after=3", "hub=probe&level=1", "hub=older&level=3",
			"hub=older&level=3"}
		if !slices.Equal(asked, want) {
			t.Fatalf("on the probe's clock the relay's polls asked %q, want %q", asked, want)
		}
		for _, i := range []int{2, 4} {
			if gap := got.Polls[i].At - got.Polls[i-1].At; gap < live.RetryBaseMS/2 {
				t.Errorf("poll %d came %d ms after the refusal of the one before, want the backoff's pace", i, gap)
			}
		}
	})
}

// relayHoldWith is the probe's relay_hold op in a box of env, given op's
// fields.
func relayHoldWith(t *testing.T, env boxhelpertest.Env, op map[string]any) relayHeld {
	t.Helper()
	op["op"] = "relay_hold"
	var got relayHeld
	boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t).Do(op, &got)
	return got
}

// THE RELAY MOVES ITS CURSOR ONLY ONCE IT HANDED THE COMMANDS OVER, AND LETS
// THEIR HOLD GO AFTER THEM: on the probe's clock, an answer releasing a placed
// hold with its ended, come while no link answers the relay's hello, leaves
// the cursor where it was, the next poll asked at the backoff's pace; the
// first link to answer a hello after the break is handed the ended, then the
// release, before any record but its watch, and only then does a poll name
// the cursor past the ended, whether a poll is in flight at that hello or the
// relay waits out its backoff, which the hello cuts short. On each Node.
//
// Mutations, each red: move the cursor at the answer; restate the release at
// the hello before the commands no link took; wait out the backoff past a
// hello while commands wait.
func TestTheRelayMovesItsCursorOnlyOnceItHandedTheCommandsOver(t *testing.T) {
	t.Parallel()
	ended := []map[string]any{{"seq": 1, "kind": "ended", "epoch": 1, "words": endWords(1)}}
	release := func(after int) map[string]any { return map[string]any{"after": after, "cursor": 1, "commands": ended} }
	placed := map[string]any{"hold": aHold(1), "cursor": 0, "commands": []any{}}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		inFlight := relayHoldWith(t, env, map[string]any{"until": 9_000, "breaks": []int{1_000},
			"down": [][]int{{1_000, 6_000}}, "answers": []map[string]any{placed, release(2_000), release(5_000)}})
		asked(t, "with a poll in flight at the hello", inFlight, "hub=&level=0", "hub=probe&level=1&after=0",
			"hub=probe&level=2&after=0", "hub=probe&level=3&after=1")
		if gap := inFlight.Polls[2].At - 2_000; gap < live.RetryBaseMS/2 {
			t.Errorf("with no supervisor linked the relay asked again %d ms after the answer, want the backoff's "+
				"pace", gap)
		}
		handedThenReleased(t, "with a poll in flight at the hello", inFlight)

		waiting := relayHoldWith(t, env, map[string]any{"until": 9_000, "breaks": []int{1_000},
			"down": [][]int{{1_000, 3_000}}, "answers": []map[string]any{placed, release(1_500), release(0),
				release(0), release(0), release(0)}})
		asked(t, "with the relay waiting out its backoff at the hello", waiting, "hub=&level=0",
			"hub=probe&level=1&after=0", "hub=probe&level=2&after=0", "hub=probe&level=3&after=0",
			"hub=probe&level=4&after=0", "hub=probe&level=5&after=0", "hub=probe&level=6&after=1")
		if hello, last := handedThenReleased(t, "with the relay waiting out its backoff at the hello", waiting),
			waiting.Polls[len(waiting.Polls)-1]; last.At != hello {
			t.Errorf("the relay asked again past the ended %d ms on, want at the hello that took it, %d ms on: "+
				"the hello ends the backoff's wait", last.At, hello)
		}
	})
}

// asked fails t unless the relay's polls in got asked want, in order.
func asked(t *testing.T, what string, got relayHeld, want ...string) {
	t.Helper()
	var queries []string
	for _, p := range got.Polls {
		queries = append(queries, p.Query)
	}
	if !slices.Equal(queries, want) {
		t.Fatalf("%s the relay's polls asked %q, want %q: the cursor moves once the ended is handed on", what,
			queries, want)
	}
}

// handedThenReleased fails t unless got's first link to answer a hello after
// the break, a second on, carried epoch 1's ended, whole, then the release,
// before any other record but its hello and watch, and no other link carried
// the ended; it answers when that hello came, on the probe's clock.
func handedThenReleased(t *testing.T, what string, got relayHeld) int64 {
	t.Helper()
	link, hello := 0, int64(0)
	var order []string
	for _, rec := range got.Records {
		if link == 0 && rec.T == "hello" && rec.At > 1_000 {
			link, hello = rec.Link, rec.At
		}
		if rec.T == "ended" && (rec.Link != link || rec.Epoch != 1 || rec.Words != endWords(1)) {
			t.Errorf("%s the ended was handed on as %+v on link %d, want epoch 1's words whole on link %d alone",
				what, rec, rec.Link, link)
		}
		if rec.Link == link && rec.T != "hello" && rec.T != "watch" {
			order = append(order, fmt.Sprintf("%s %d", rec.T, rec.Epoch))
		}
	}
	if link == 0 || len(order) < 2 || order[0] != "ended 1" || order[1] != "hold 0" {
		t.Errorf("%s the first link to answer a hello after the break, link %d, was handed %q, want the ended of "+
			"epoch 1 and then the release first", what, link, order)
	}
	return hello
}
