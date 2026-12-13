package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// The hand-back's channel: the input server answering only for the
// incarnation the seat's lease names, through the control the bridge's
// verdict finds, reading a request whole, and the asker following the seat's
// lease to whoever holds it.

// The holder the cases' inputs name, the node asking, and the seat.
const (
	inputOwner = "node-b:5e2a7c9d-0000-4000-8000-0000000000b2"
	inputAsker = "node-a"
)

var inputSeat = uuid.MustParse("3b8d1f6a-2c4e-4a7b-9e10-5d7f9a1c3e24")

// caseWires are the cases' halves of the input channel, under the fleet's one
// key.
var caseWires = sync.OnceValue(func() *Wires {
	w, err := NewWires(recordseal.OneKey("k1", "the input cases' fleet key material"))
	if err != nil {
		panic(err)
	}
	return w
})

// jobOpenings is a stand-in for the bridge's openings: one verdict and one
// job's control for every job.
type jobOpenings struct {
	verdict httprelay.Verdict
	job     *Job
}

func (o jobOpenings) Opening(uuid.UUID, string, string) (*Job, httprelay.Verdict) {
	return o.job, o.verdict
}

// noServer is a broker the direct cases never register on: they hand the
// server its requests themselves.
type noServer struct{}

func (noServer) Serve(context.Context, string, int, queue.AnswerFunc) (queue.Unsubscribe, error) {
	return nil, errors.New("no broker")
}

// newInputServer is an input server of inputOwner's over openings.
func newInputServer(t *testing.T, openings Openings) *inputServer {
	t.Helper()
	s, err := buildInputServer(InputServerOptions{Node: incarnation.Node(inputOwner), Owner: inputOwner,
		Broker: noServer{}, Wires: caseWires(), Openings: openings, Held: signedasktest.Uncounted})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// handBackOf is owner's hand-back of launch's browser under their tenure at
// epoch, saying h, as the node serving them asks inputOwner.
func handBackOf(launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64, h HandBack) inputRequest {
	return inputRequest{V: InputWireVersion, ID: signedask.NewID(), Deadline: time.Now().Add(browser.InputBudget),
		BudgetMS: browser.InputBudget.Milliseconds(), Holder: inputOwner, Node: inputAsker, Seat: inputSeat,
		TurnID: "run-1", LaunchID: launch, Actor: actor(owner), Epoch: epoch, Kind: kindHandBack, HandBack: h}
}

// askInput has s answer req as sealed by ch, and opens the reply: false for a
// request answered with nothing.
func askInput[Q signedask.Request](t *testing.T, s *inputServer, ch *signedask.Channel[Q, inputReply],
	req Q) (inputReply, bool) {
	t.Helper()
	sealed, err := ch.SealRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	return answerInput(t, s, sealed, req)
}

// answerInput has s answer the sealed request req, and opens the reply.
func answerInput[Q signedask.Request](t *testing.T, s *inputServer, sealed []byte, req Q) (inputReply, bool) {
	t.Helper()
	raw, err := s.answer(t.Context(), sealed)
	if err != nil || raw == nil {
		return inputReply{}, false
	}
	id, _ := req.Binding()
	rep, why, err := caseWires().inputs.OpenReply(raw, id)
	if err != nil || why != "" {
		t.Fatalf("the reply did not open: %v %s", err, why)
	}
	return rep, true
}

// heldUntouched fails t where launch's tenure at epoch has ended or j has
// queued anything for its box.
func heldUntouched(t *testing.T, what string, s *store, j *opened, launch uuid.UUID, epoch int64) {
	t.Helper()
	synctest.Wait()
	if p := pollOf(t, j); tenureOf(t, s, launch, epoch).Ended() || p.Hold == nil || len(p.Commands) != 0 {
		t.Errorf("%s: the tenure ended %v, and the job states %+v with %+v queued; want it held and nothing "+
			"queued", what, tenureOf(t, s, launch, epoch).Ended(), p.Hold, p.Commands)
	}
}

// AN INPUT THE FLEET DID NOT SIGN PLAYS NOTHING: a hand-back sealed under a key
// this node does not hold, one whose seal was changed, and a replay of one
// already taken each get no reply, and none ends the tenure or queues a word
// for the box. The hand-back the fleet signed is carried out, once.
//
// Mutation: carry out a request the channel did not admit, and the one under
// a key this node does not hold ends the tenure.
func TestAnInputTheFleetDidNotSignPlaysNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		said := HandBack{Result: browser.HandBackDone, Note: handedNote}

		elsewhere, err := signedask.New[inputRequest, inputReply](InputChannel,
			recordseal.OneKey("k9", "another fleet's key material"), InputClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		if rep, ok := askInput(t, srv, elsewhere, handBackOf(launch, owner, epoch, said)); ok {
			t.Errorf("a hand-back under a key this node does not hold was answered %s", rep.Result)
		}
		heldUntouched(t, "a hand-back under a key this node does not hold", s, j, launch, epoch)
		tampered := handBackOf(launch, owner, epoch, said)
		sealed, err := caseWires().inputs.SealRequest(tampered)
		if err != nil {
			t.Fatal(err)
		}
		sealed[len(sealed)-1] ^= 0xff
		if rep, ok := answerInput(t, srv, sealed, tampered); ok {
			t.Errorf("a hand-back whose seal was changed was answered %s", rep.Result)
		}
		heldUntouched(t, "a hand-back whose seal was changed", s, j, launch, epoch)

		signed := handBackOf(launch, owner, epoch, said)
		once, err := caseWires().inputs.SealRequest(signed)
		if err != nil {
			t.Fatal(err)
		}
		if rep, ok := answerInput(t, srv, once, signed); !ok || rep.Result != InputDelivered ||
			rep.Holder != inputOwner || rep.Request != signed.ID {
			t.Fatalf("the signed hand-back was answered %v %+v, want %s by %s to %s", ok, rep, InputDelivered,
				inputOwner, signed.ID)
		}
		if rep, ok := answerInput(t, srv, bytes.Clone(once), signed); ok {
			t.Errorf("a replay of a hand-back already taken was answered %s", rep.Result)
		}
	})
}

// AN INPUT WHOSE ASKER'S WAIT WAS SPENT BEFORE IT WAS TAKEN CARRIES NOTHING
// OUT: a hand-back that arrived its whole wait ago is answered unavailable,
// nobody waiting for its answer, and neither ends the tenure nor queues a
// word; the same hand-back arriving now is carried out.
//
// Mutation: carry out a request whose wait is spent, and the tenure ends.
func TestAnInputWhoseAskersWaitWasSpentCarriesNothingOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		for _, tc := range []struct {
			ago  time.Duration
			want InputResult
		}{{browser.InputBudget, InputUnavailable}, {0, InputDelivered}} {
			req := handBackOf(launch, owner, epoch, HandBack{Result: browser.HandBackDone, Note: handedNote})
			sealed, err := caseWires().inputs.SealRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := srv.answer(queue.Arriving(t.Context(), time.Now().Add(-tc.ago)), sealed)
			if err != nil {
				t.Fatalf("the hand-back arriving %s ago was answered with nothing: %v", tc.ago, err)
			}
			rep, why, err := caseWires().inputs.OpenReply(raw, req.ID)
			if err != nil || why != "" || rep.Result != tc.want {
				t.Errorf("the hand-back arriving %s ago was answered %s %q (%v %s), want %s", tc.ago, rep.Result,
					rep.Why, err, why, tc.want)
			}
			if tc.want == InputUnavailable {
				heldUntouched(t, "a hand-back whose wait was spent", s, j, launch, epoch)
			}
		}
	})
}

// ONLY THE SEAT'S HOLDER ANSWERS AN INPUT, AND A MOVE IS ASKED AGAIN: a
// hand-back naming another process of this node is answered moved, as is one
// for a seat this node does not hold; one for a seat held here with no opening
// of the job, or an opening serving no control, not_running; and none of them
// carries anything out. Asked across the fleet, a holder answering moved is
// followed to the incarnation the seat's lease names next, which carries the
// hand-back out, all within the input's budget.
//
// Mutations, each red: carry out a hand-back whichever incarnation it names;
// answer a seat held elsewhere not_running, which no asker follows.
func TestOnlyTheSeatsHolderAnswersAnInputAndAMoveIsAskedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		said := HandBack{Result: browser.HandBackDone, Note: handedNote}
		for _, tc := range []struct {
			name    string
			holder  string
			verdict httprelay.Verdict
			job     *Job
			want    InputResult
		}{
			{"another process of this node", "node-b:another", httprelay.Serve, j.Job, InputMoved},
			{"a seat held elsewhere", inputOwner, httprelay.Elsewhere, j.Job, InputMoved},
			{"a seat held with no opening of the job", inputOwner, httprelay.Refuse, nil, InputNotRunning},
			{"an opening serving no control", inputOwner, httprelay.Serve, nil, InputNotRunning},
		} {
			srv := newInputServer(t, jobOpenings{verdict: tc.verdict, job: tc.job})
			req := handBackOf(launch, owner, epoch, said)
			req.Holder = tc.holder
			if rep, ok := askInput(t, srv, caseWires().inputs, req); !ok || rep.Result != tc.want ||
				rep.Holder != inputOwner {
				t.Errorf("%s: answered %v %s by %s, want %s by %s", tc.name, ok, rep.Result, rep.Holder, tc.want,
					inputOwner)
			}
			heldUntouched(t, tc.name, s, j, launch, epoch)
		}

		broker := memory.NewBroker()
		const moved = "node-a:7f3e9c1b-0000-4000-8000-0000000000a1"
		for _, holder := range []struct {
			owner    string
			openings Openings
		}{
			{moved, jobOpenings{verdict: httprelay.Elsewhere}},
			{inputOwner, jobOpenings{verdict: httprelay.Serve, job: j.Job}},
		} {
			stop, err := ServeInputs(t.Context(), InputServerOptions{Node: incarnation.Node(holder.owner),
				Owner: holder.owner, Broker: startedClient(t, broker), Wires: caseWires(), Openings: holder.openings,
				Held: signedasktest.Uncounted})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		}
		leases := &movingLease{owners: []string{moved, inputOwner}}
		inputs, err := NewInputs(InputsOptions{Node: inputAsker, Broker: startedClient(t, broker), Leases: leases,
			Wires: caseWires()})
		if err != nil {
			t.Fatal(err)
		}
		heard, err := inputs.Ask(t.Context(), Input{Seat: inputSeat, Turn: "run-1", Launch: launch, Owner: owner,
			Epoch: epoch, HandBack: said})
		if err != nil || !heard.Answered || heard.Result != InputDelivered || heard.Holder != inputOwner {
			t.Errorf("a hand-back whose holder moved was heard %+v (%v), want %s from %s, the lease's next",
				heard, err, InputDelivered, inputOwner)
		}
		if !tenureOf(t, s, launch, epoch).Ended() {
			t.Error("the hand-back the seat's next holder answered left the tenure live")
		}
	})
}

// movingLease is a stand-in for the coordination store's leases: each read
// names the next of owners as every seat's holder, then the last again.
type movingLease struct {
	mu     sync.Mutex
	owners []string
	read   int
}

func (l *movingLease) Get(_ context.Context, resource string) (*coord.Lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	owner := l.owners[min(l.read, len(l.owners)-1)]
	l.read++
	return &coord.Lease{Resource: resource, Owner: owner}, nil
}

// startedClient is a client of broker, started, stopped as t ends.
func startedClient(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}

// rawInput is a request sent as written, for a case that sets what this build
// does not declare.
type rawInput struct {
	id       string
	deadline time.Time
	body     map[string]any
}

func (r rawInput) Binding() (string, time.Time) { return r.id, r.deadline }
func (r rawInput) MarshalJSON() ([]byte, error) { return json.Marshal(r.body) }

// rawInputOf is req as a request sent as written, with edit's changes to its
// body.
func rawInputOf(t *testing.T, req inputRequest, edit func(body map[string]any)) rawInput {
	t.Helper()
	encoded, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatal(err)
	}
	edit(body)
	return rawInput{id: req.ID, deadline: req.Deadline, body: body}
}

// samplesOf is one latency sample, of batch 1, as an asker hands it on, with
// the members of more added.
func samplesOf(more map[string]any) []any {
	sample := map[string]any{"seq": 1, "key_to_paint_ms": 143}
	maps.Copy(sample, more)
	return []any{sample}
}

// AN INPUT NAMING A MEMBER THIS BUILD DOES NOT DECLARE RUNS NOTHING: one with
// an unknown member (a hand-back's top, its actor or hand-back, a batch's
// event, a latency sample) or of a later version is undeclared, naming it; one
// past a bound (an unknown kind, a batch or latency in a hand-back or the
// reverse, an event or a latency sample past its bound, no epoch, an actor
// owning no tenure, an unknown result, a note past browser.MaxNoteChars or
// holding a control but the line feed) is invalid; neither ends the tenure or
// queues a word. A note of browser.MaxNoteChars characters, lines and all, is
// carried out, and a batch beside its asker's samples of earlier batches is
// read whole, reaching the job.
// Mutations, each red: decode the request leniently, and the unknown members
// end the tenure; bound the note a character lower; declare no latency.
func TestAnInputNamingAMemberThisBuildDoesNotDeclareRunsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		raw, err := signedask.New[rawInput, inputReply](InputChannel,
			recordseal.OneKey("k1", "the input cases' fleet key material"), InputClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		longest := strings.Repeat("ab\n", browser.MaxNoteChars/3) + strings.Repeat("c", browser.MaxNoteChars%3)
		handBack := func(b map[string]any) map[string]any { return b["hand_back"].(map[string]any) }
		for _, tc := range []struct {
			name string
			edit func(body map[string]any)
			want InputResult
			why  string
		}{
			{"a member at the top", func(b map[string]any) { b["seq"] = 1 }, InputUndeclared, "/seq"},
			{"a member inside the actor", func(b map[string]any) {
				b["actor"].(map[string]any)["seat"] = "jane"
			}, InputUndeclared, "/actor/seat"},
			{"a member inside the hand-back", func(b map[string]any) { handBack(b)["outcome"] = "done" },
				InputUndeclared, "/hand_back/outcome"},
			{"a later version", func(b map[string]any) { b["v"] = 2 }, InputUndeclared, "v is 2"},
			{"a kind this build does not carry out", func(b map[string]any) { b["kind"] = "scroll" }, InputInvalid,
				"kind"},
			{"a batch inside a hand-back", func(b map[string]any) { b["batch"] = clickOf(1) }, InputInvalid,
				"no batch"},
			{"latency inside a hand-back", func(b map[string]any) { b["latency"] = samplesOf(nil) }, InputInvalid,
				"no batch or latency"},
			{"no epoch", func(b map[string]any) { b["epoch"] = 0 }, InputInvalid, "epoch"},
			{"an actor owning no tenure", func(b map[string]any) {
				b["actor"].(map[string]any)["take"] = uuid.Nil.String()
			}, InputInvalid, "actor"},
			{"a result neither done nor couldnt", func(b map[string]any) { handBack(b)["result"] = "maybe" },
				InputInvalid, "result"},
			{"a note a character past its bound", func(b map[string]any) { handBack(b)["note"] = longest + "d" },
				InputInvalid, "note"},
			{"a note carrying a control character", func(b map[string]any) { handBack(b)["note"] = "a\rb" },
				InputInvalid, "note"},
		} {
			req := handBackOf(launch, owner, epoch, HandBack{Result: browser.HandBackDone, Note: handedNote})
			rep, ok := askInput(t, srv, raw, rawInputOf(t, req, tc.edit))
			if !ok || rep.Result != tc.want || !strings.Contains(rep.Why, tc.why) {
				t.Errorf("%s: answered %v %s %q, want %s naming %q", tc.name, ok, rep.Result, rep.Why, tc.want,
					tc.why)
			}
			heldUntouched(t, tc.name, s, j, launch, epoch)
		}
		event := func(b map[string]any) map[string]any {
			return b["batch"].(map[string]any)["events"].([]any)[0].(map[string]any)
		}
		for _, tc := range []struct {
			name string
			edit func(body map[string]any)
			want InputResult
			why  string
		}{
			{"a member inside an event", func(b map[string]any) { event(b)["pressure"] = 0.5 }, InputUndeclared,
				"/batch/events/0/pressure"},
			{"a member inside a latency sample", func(b map[string]any) {
				b["latency"] = samplesOf(map[string]any{"box_ms": 9})
			}, InputUndeclared, "/latency/0/box_ms"},
			{"the latency its asker hands on", func(b map[string]any) { b["latency"] = samplesOf(nil) },
				InputArming, "holds the epoch"},
			{"a latency sample past its bound", func(b map[string]any) {
				b["latency"] = samplesOf(map[string]any{"key_to_paint_ms": browser.MaxLatencyMS + 1})
			}, InputInvalid, "latency"},
			{"an event past its bound", func(b map[string]any) { event(b)["clicks"] = 4 }, InputInvalid,
				"bounds"},
			{"a hand-back inside a batch", func(b map[string]any) { b["hand_back"] = map[string]any{"result": "done"} },
				InputInvalid, "no hand_back"},
		} {
			rep, ok := askInput(t, srv, raw, rawInputOf(t, batchRequestOf(launch, owner, epoch, clickOf(2)), tc.edit))
			if !ok || rep.Result != tc.want || !strings.Contains(rep.Why, tc.why) {
				t.Errorf("%s: answered %v %s %q, want %s naming %q", tc.name, ok, rep.Result, rep.Why, tc.want,
					tc.why)
			}
			heldUntouched(t, tc.name, s, j, launch, epoch)
		}
		req := handBackOf(launch, owner, epoch, HandBack{Result: browser.HandBackDone, Note: longest})
		if rep, ok := askInput(t, srv, caseWires().inputs, req); !ok || rep.Result != InputDelivered {
			t.Errorf("a hand-back with a note of %d characters was answered %v %s %q, want %s",
				browser.MaxNoteChars, ok, rep.Result, rep.Why, InputDelivered)
		}
	})
}
