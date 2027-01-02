package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fakeBackupRegister records the point the acknowledgement wrote.
type fakeBackupRegister struct {
	point coord.BackupPoint
	calls int
}

func (f *fakeBackupRegister) PutBackupPoint(_ context.Context, p coord.BackupPoint) error {
	f.calls++
	f.point = p
	return nil
}

// fakeStateLog answers for the domains one node is running, keyed by STREAM —
// which is the key space an acknowledgement is filed under, and the one
// neither the published floors nor the positions register has.
//
// PER-STREAM GENERATIONS: a reanchor names one stream, so a fleet that
// re-anchored its tracker and not its pages log stands at two generations.
//
// SAFE FOR CONCURRENT REQUESTS: parallel subtests share the app's fresh one
// (the posture matrix's rows reach the acknowledgement and the reanchor read at
// once). A case reads the fields after its own synchronous request answered.
type fakeStateLog struct {
	mu sync.Mutex

	generations map[string]uint32
	asked       string

	// unreadable is the broker's answer to a LIVE read of a stream's
	// instant, nil while it answers.
	unreadable error

	// view is the case the status reports, beside the generation above.
	view engine.ReanchorView

	// within is how long the last status was given to count.
	within time.Duration

	// reanchored is the last reanchor asked for, and plan what it answers.
	reanchored engine.ReanchorRequest
	plan       statelog.ReanchorPlan
	// emailStopped is what the reanchor says of the agents' email, also where it fails.
	emailStopped bool
	emailStood   bool
	stillEvicted *engine.StillEvicted

	// gestureErr, where set, is what a reanchor answers instead of its plan.
	gestureErr error

	// own is the snapshot an adoption goes back to, and adopted the last one asked for.
	own     engine.OwnSnapshot
	adopted engine.OwnSnapshotRequest
}

func (f *fakeStateLog) ReanchorStatusWithin(_ context.Context, stream string, within time.Duration) (
	engine.ReanchorView, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.within = within
	generation, err := f.generationOf(stream)
	if err != nil {
		return engine.ReanchorView{}, err
	}
	if f.unreadable != nil {
		return engine.ReanchorView{}, fmt.Errorf("engine: read %s's creation "+
			"instant: %w", stream, f.unreadable)
	}
	view := f.view
	view.CreatedAt, view.Generation = time.Unix(1700000000, 0).UTC(), generation
	return view, nil
}

func (f *fakeStateLog) OwnSnapshotStatus(_ context.Context, stream string) (engine.OwnSnapshot, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.generationOf(stream); err != nil {
		return engine.OwnSnapshot{}, time.Time{}, err
	}
	return f.own, time.Unix(1700000000, 0).UTC(), f.gestureErr
}

func (f *fakeStateLog) AdoptOwnSnapshot(_ context.Context, req engine.OwnSnapshotRequest) (engine.OwnSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adopted = req
	return f.own, f.gestureErr
}

func (f *fakeStateLog) StreamGeneration(stream string) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.generationOf(stream)
}

// generationOf is StreamGeneration with the lock already held, so the status
// read — which needs the generation too — takes the lock once.
func (f *fakeStateLog) generationOf(stream string) (uint32, error) {
	f.asked = stream
	generation, runs := f.generations[stream]
	if !runs {
		streams := slices.Sorted(maps.Keys(f.generations))
		return 0, &engine.UnknownStreamError{Stream: stream, Streams: streams}
	}
	return generation, nil
}

func (f *fakeStateLog) Reanchor(_ context.Context, req engine.ReanchorRequest) (
	engine.Reanchored, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.reanchored = req
	if f.gestureErr != nil {
		return engine.Reanchored{EmailStopped: f.emailStopped, EmailStoppedAlready: f.emailStood}, f.gestureErr
	}
	if f.plan.Case == "" { // one beside a node that serves the log opens no generation
		return engine.Reanchored{}, errors.New("not exercised here")
	}
	return engine.Reanchored{ReanchorPlan: f.plan, EmailStopped: f.emailStopped, EmailStoppedAlready: f.emailStood,
		StillEvicted: f.stillEvicted}, nil
}

// ackApp mounts the retention routes over the two seams the ack needs.
func ackApp(t *testing.T, register *fakeBackupRegister, log *fakeStateLog) *api.App {
	t.Helper()
	b := closedPosture()
	return newApp(t, api.Options{Bootstrap: &b, Retention: register, StateLogs: log})
}

// postAck runs one authenticated acknowledgement.
func postAck(t *testing.T, a *api.App, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.NewDecoder(rec.Result().Body).Decode(&body)
	return rec.Code, body
}

// THE FLEET'S CONTROLS RECORD WHO PRESSED THEM: the eviction gate is handed
// the caller whole, and a re-anchor names the caller's author and the credential
// beside it.
//
// The gate was handed nothing about its caller, so an eviction recorded this
// node's own writer. Mutation: hand either an empty party and the matching half
// fails.
func TestTheFleetControlsRecordWhoPressedThem(t *testing.T) {
	t.Parallel()
	gate := &fakeNodeGate{}
	log := &fakeStateLog{}
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, Retention: &fakeBackupRegister{},
		StateLogs: log, Nodes: gate})
	want := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator,
		OperatorID: "token:founder"}

	for _, path := range []string{"/worklet/retention/evict/n1?confirm=n1",
		"/worklet/retention/readmit/n1?confirm=n1"} {
		if code, body := postAck(t, a, path); code != http.StatusOK {
			t.Fatalf("%s answered %d: %v", path, code, body)
		}
	}
	if len(gate.asked) != 2 {
		t.Fatalf("the gate was asked %d times, want an eviction and a readmission",
			len(gate.asked))
	}
	for _, req := range gate.asked {
		// THE PRINCIPAL WHOLE, from which every log's writer takes the
		// author, the kind and the credential — and the grants the org
		// chart's and the identity estate's writers judge the record on.
		if got := iam.ActorFor(req.By); got != want {
			t.Errorf("the gate was written as %+v, want %+v", got, want)
		}
	}

	postAck(t, a, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
		"&confirm=2031-04-02T03:00:00Z")
	if log.reanchored.By != want {
		t.Errorf("the reanchor was handed %+v, want %+v", log.reanchored.By, want)
	}
}

// AN ACKNOWLEDGEMENT IS STAMPED WITH THE NAMED STREAM'S OWN GENERATION.
//
// The point is filed under a stream and the trim looks its reach up by stream,
// but the fleet's registers are keyed by DOMAIN and carry no stream name at
// all — so the route used to stamp the point with the first row of whichever
// register answered. On an estate where one domain has been re-anchored and
// another has not, that is a different log's number: the trim discards a point
// BELOW its generation and reads one at or above it as covering the log, so a
// neighbour's higher generation counts, at a sequence from a number space that
// is not this log's, and the trim deletes records the copy does not contain.
func TestAnAcknowledgementCarriesTheNamedStreamsOwnGeneration(t *testing.T) {
	t.Parallel()
	register := &fakeBackupRegister{}
	// The tracker log is listed first and stands one reanchor behind the
	// pages log, which is exactly the estate the old first-row read got
	// wrong.
	node := &fakeStateLog{generations: map[string]uint32{
		"CREWLET_TRACKER_LOG": 3,
		"CREWLET_PAGES_LOG":   7,
	}}

	code, body := postAck(t, ackApp(t, register, node),
		"/worklet/retention/ack?stream=CREWLET_PAGES_LOG&position=918100000&taken_at=2020-01-01T00:00:00Z")
	if code != http.StatusOK {
		t.Fatalf("the route answered %d: %v", code, body)
	}
	if node.asked != "CREWLET_PAGES_LOG" {
		t.Errorf("the generation was read for %q rather than the stream the "+
			"caller named", node.asked)
	}
	if body["generation"] != float64(7) {
		t.Errorf("the answer echoes generation %v, so an operator cannot see "+
			"which number space was acknowledged", body["generation"])
	}
	at, covers := register.point.Streams["CREWLET_PAGES_LOG"]
	if !covers {
		t.Fatalf("the point covers %v rather than the stream named",
			register.point.Streams)
	}
	if at.Generation != 7 {
		t.Errorf("the point was stamped at generation %d, which is another "+
			"log's number space — the trim reads a point at or above its own "+
			"generation as covering the log and would delete records this "+
			"backup does not contain", at.Generation)
	}
	if at.Seq != 918100000 || at.Stream != "CREWLET_PAGES_LOG" {
		t.Errorf("the point reaches %s@%d", at.Stream, at.Seq)
	}
	if !register.point.Verified || register.point.Owner != coord.OperatorBackupOwner {
		t.Errorf("the point is owned by %q (verified: %v), and under "+
			"backup_floor: operator only a verified operator point counts",
			register.point.Owner, register.point.Verified)
	}
}

// AN ACKNOWLEDGEMENT RECORDS WHEN ITS COPY WAS TAKEN, NEVER WHEN IT WAS GIVEN.
//
// The point's At ([coord.BackupPoint.At]) is what the backup-age alarm and
// the no-verified-backup notice age. Stamped with the call's time, a copy
// three days old cleared both as though just taken. The node's clock is
// pinned three days after the copy and runs three hours ahead of the fleet's,
// as its beat measured: the point carries the copy's instant on the fleet's
// time (stamped raw, it read three hours young on every other node), and the
// answer echoes it in UTC. An instant this node has not reached, a missing
// one or no RFC 3339 is refused, and nothing is written for any of them.
func TestAnAcknowledgementRecordsWhenItsCopyWasTaken(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	taken := now.Add(-3 * 24 * time.Hour)
	ahead := func() (time.Duration, time.Duration, bool) { return 3 * time.Hour, time.Second, true }
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 3}}
	app := func(register *fakeBackupRegister) *api.App {
		b := closedPosture()
		return newApp(t, api.Options{Bootstrap: &b, Retention: register, StateLogs: node,
			Now: func() time.Time { return now }, FleetTime: fleettime.New(func() time.Time { return now }, ahead)})
	}
	const path = "/worklet/retention/ack?stream=CREWLET_TRACKER_LOG&position=918100000"

	for _, tc := range []struct {
		name, takenAt string
		want          time.Time
	}{
		{"a copy three days old", "2026-11-14T09:00:00Z", taken},
		{"the same instant written at another offset", "2026-11-14T11:00:00%2B02:00", taken},
		{"a copy taken this very instant", "2026-11-17T09:00:00Z", now},
	} {
		register := &fakeBackupRegister{}
		code, body := postAck(t, app(register), path+"&taken_at="+tc.takenAt)
		if code != http.StatusOK {
			t.Fatalf("%s: the route answered %d: %v", tc.name, code, body)
		}
		want := fleettime.New(func() time.Time { return tc.want }, ahead).Proved()
		if !register.point.At.Equal(want) || register.point.At.Shown().Location() != time.UTC {
			t.Errorf("%s: the point records the copy as taken at %v, want %v in UTC, its "+
				"instant on the fleet's time: the backup's age is measured from it",
				tc.name, register.point.At.Shown(), want.Shown())
		}
		if body["taken_at"] != tc.want.Format(time.RFC3339) {
			t.Errorf("%s: the answer echoes taken_at %v, want %s", tc.name, body["taken_at"],
				tc.want.Format(time.RFC3339))
		}
	}

	for _, tc := range []struct {
		name, query string
		code        httpjson.Code
	}{
		{"no instant", "", httpjson.CodeTakenAtRequired},
		{"an instant that is no RFC 3339", "&taken_at=yesterday", httpjson.CodeTakenAtRequired},
		{"a date with no time", "&taken_at=2026-11-14", httpjson.CodeTakenAtRequired},
		{"the zero instant", "&taken_at=0001-01-01T00:00:00Z", httpjson.CodeTakenAtRequired},
		{"an offset's + sent unescaped", "&taken_at=2026-11-14T11:00:00+02:00", httpjson.CodeTakenAtRequired},
		{"an instant a second past the node's clock", "&taken_at=2026-11-17T09:00:01Z",
			httpjson.CodeTakenAtInFuture},
	} {
		register := &fakeBackupRegister{}
		code, body := postAck(t, app(register), path+tc.query)
		if code != http.StatusBadRequest || body["error"] != string(tc.code) {
			t.Errorf("%s: the route answered %d %v, want 400 %s", tc.name, code, body["error"], tc.code)
		}
		if register.calls != 0 {
			t.Errorf("%s: a point was written anyway: %+v", tc.name, register.point)
		}
	}
}

// EVERY LOG'S ACKNOWLEDGEMENT STANDS BESIDE THE OTHERS.
//
// Under `backup_floor: operator` the procedure is one acknowledgement per
// log, in turn. The route writes each one to the fleet's register, and
// the register kept ONE operator row: each acknowledgement replaced the last,
// so following the procedure left exactly one log covered — whichever was
// acknowledged last — and the trim blocked on the others. Here the route writes
// to the real register, and every log acknowledged must still be covered, at
// its own reach, after the last.
func TestEveryLogsAcknowledgementStandsBesideTheOthers(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	node := &fakeStateLog{generations: map[string]uint32{
		"CREWLET_TRACKER_LOG": 3,
		"CREWLET_PAGES_LOG":   7,
		"CREWLET_CODE_LOG":    1,
	}}
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, Retention: fleet, StateLogs: node})
	acks := []struct {
		stream     string
		seq        uint64
		generation uint32
	}{
		{"CREWLET_TRACKER_LOG", 918100000, 3},
		{"CREWLET_PAGES_LOG", 40400, 7},
		{"CREWLET_CODE_LOG", 77000, 1},
	}
	for _, ack := range acks {
		code, body := postAck(t, a, fmt.Sprintf("/worklet/retention/ack?stream=%s&position=%d&taken_at=2020-01-01T00:00:00Z",
			ack.stream, ack.seq))
		if code != http.StatusOK {
			t.Fatalf("acknowledging %s answered %d: %v", ack.stream, code, body)
		}
	}

	points, err := fleet.BackupPoints(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	counted := coord.CountedBackups(points, true)
	for _, ack := range acks {
		newest, ok := coord.NewestBackupOf(counted, ack.stream, ack.generation, false)
		if !ok {
			t.Errorf("%s is covered by no acknowledgement after all three were "+
				"given — a later one replaced it (register %+v)", ack.stream, points)
			continue
		}
		at := newest.Streams[ack.stream]
		if at.Seq != ack.seq || at.Generation != ack.generation {
			t.Errorf("%s is acknowledged at %d (generation %d), want its own %d "+
				"(generation %d)", ack.stream, at.Seq, at.Generation, ack.seq,
				ack.generation)
		}
		if len(newest.Streams) != 1 {
			t.Errorf("the acknowledgement covering %s reaches %v — each names the "+
				"one log it was given for", ack.stream, newest.Streams)
		}
	}
}

// A STREAM THIS NODE DOES NOT RUN IS REFUSED, rather than acknowledged at some
// other log's generation.
//
// The registers answered a mistyped stream name as confidently as a real one,
// so the acknowledgement came back 200 with a generation — and the point it
// wrote was one nothing would ever read.
func TestAnAcknowledgementNamingAnUnknownStreamIsRefused(t *testing.T) {
	t.Parallel()
	register := &fakeBackupRegister{}
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 3}}

	code, body := postAck(t, ackApp(t, register, node),
		"/worklet/retention/ack?stream=CREWLET_TRAKCER_LOG&position=918100000&taken_at=2020-01-01T00:00:00Z")
	// 404 rather than 503: nothing here is transient, and a 503 tells an
	// operator who typed the name wrong to send the identical request
	// again in a minute.
	if code != http.StatusNotFound {
		t.Fatalf("the route answered %d: %v", code, body)
	}
	if body["error"] != "unknown_stream" {
		t.Errorf("the refusal reads %q, and the CLI prints only this field",
			body["error"])
	}
	if register.calls != 0 {
		t.Errorf("a point was written anyway: %v", register.point)
	}
}

// A RETENTION ROUTE TELLS ITS OPERATOR THE REFUSAL AND KEEPS THE FAULT FOR ITS
// LOG.
//
// Every one of these routes answered `err.Error()` as its detail, so an
// operator's command line printed the package that wrote the refusal
// ("engine: ...", "statelog: reanchor refused: ...") and, where a read had
// failed underneath, the broker's own words. A refusal the engine tells
// ([statelog.Told]) is answered in its sentence alone; anything else is a
// fault, answered in the route's own words with a code of its own and never
// with the error's text. Mutation: answer `err.Error()` again at any one of
// these and its case fails.
func TestARetentionRouteTellsItsRefusalAndKeepsItsFaultForTheLog(t *testing.T) {
	t.Parallel()
	raw := errors.New("nats: timeout")
	reanchorTold := &statelog.Telling{Say: "the confirmation names \"x\"", Err: statelog.ErrReanchorRefused}
	unplaced := &statelog.Telling{Say: "this node's database can't say what its rows have of CREWLET_PAGES_LOG",
		Err: fmt.Errorf("%w: %w: %w", statelog.ErrReanchorRefused, statelog.ErrNoPlace, raw)}
	cases := []struct {
		name, method, path string
		err                error
		status             int
		code               httpjson.Code
		detail             string // the whole detail, or "" to check only that it is clean
	}{
		{"an unknown stream on an acknowledgement", http.MethodPost,
			"/worklet/retention/ack?stream=NOPE&position=9&taken_at=2020-01-01T00:00:00Z", nil,
			http.StatusNotFound, httpjson.CodeUnknownStream,
			`"NOPE" isn't a log this node keeps. Use "CREWLET_TRACKER_LOG".`},
		{"an unknown stream on a reanchor status", http.MethodGet,
			"/worklet/retention/reanchor?stream=NOPE", nil,
			http.StatusNotFound, httpjson.CodeUnknownStream,
			`"NOPE" isn't a log this node keeps. Use "CREWLET_TRACKER_LOG".`},
		{"a reanchor status nobody could read", http.MethodGet,
			"/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG", raw,
			http.StatusServiceUnavailable, httpjson.CodeStreamUnreadable,
			"Couldn't read CREWLET_TRACKER_LOG just now, so nothing was decided. Ask again in a moment."},
		// ASKING AGAIN READS THE SAME DAMAGED ROW, so nobody is told to, though the log that was asked about is fine.
		{"a reanchor status over rows without a place", http.MethodGet,
			"/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG", unplaced,
			http.StatusConflict, httpjson.CodeReanchorRefused,
			"This node's database can't say what its rows have of CREWLET_PAGES_LOG."},
		{"a reanchor refusal", http.MethodPost,
			"/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG&confirm=x", reanchorTold,
			http.StatusConflict, httpjson.CodeReanchorRefused,
			`The confirmation names "x".`},
		{"a reanchor fault", http.MethodPost,
			"/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG&confirm=x", raw,
			http.StatusInternalServerError, httpjson.CodeReanchorFailed, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 3},
				gestureErr: c.err, unreadable: c.err}
			b := closedPosture()
			a := newApp(t, api.Options{Bootstrap: &b, Retention: &fakeBackupRegister{},
				StateLogs: node})
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Header.Set("Authorization", "Bearer secret")
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("the answer is not JSON: %v (%s)", err, rec.Body)
			}
			if rec.Code != c.status || body["error"] != string(c.code) {
				t.Fatalf("answered %d %v, want %d %s: %v", rec.Code, body["error"],
					c.status, c.code, body)
			}
			detail, _ := body["detail"].(string)
			if c.detail != "" && detail != c.detail {
				t.Errorf("detail = %q, want %q", detail, c.detail)
			}
			// A READ A WAIT CLEARS SAYS WHEN TO ASK AGAIN.
			if c.status == http.StatusServiceUnavailable && rec.Header().Get("Retry-After") == "" {
				t.Error("a 503 answered no Retry-After")
			}
			for _, leak := range []string{"nats:", "engine:", "statelog:", "not exercised"} {
				if strings.Contains(detail, leak) {
					t.Errorf("detail %q carries %q, which only the log should", detail, leak)
				}
			}
			if detail == "" {
				t.Error("the answer carries no detail")
			}
		})
	}
}

// AN OPERATION ID THE GRAMMAR REFUSES IS TOLD BY WHAT IS WRONG WITH IT, naming
// the field it came in, and never in the framework's own text, which named the
// tool argument a model sends rather than the parameter this route reads.
// Mutation: answer the error's text again and this fails.
func TestAGateRefusalOfAnOperationIDSaysWhatIsWrongWithIt(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	code, body := postAck(t, newApp(t, api.Options{Bootstrap: &b, Nodes: &fakeNodeGate{}}),
		"/worklet/retention/evict/node-4?confirm=node-4&op_id=op-abc")
	if code != http.StatusBadRequest || body["field"] != "op_id" {
		t.Fatalf("an invented op_id answered %d %v, want 400 naming the field", code, body)
	}
	want := "The op_id is not an operation id this engine accepts, which is a " +
		"UUIDv7, optionally followed by a dot and a name. Send back the op_id an " +
		"earlier answer returned, unchanged, or leave it out to start the gesture afresh."
	if body["detail"] != want {
		t.Errorf("detail = %q, want %q", body["detail"], want)
	}
}

// A GATE THAT FAILED BEFORE ANYTHING WAS WRITTEN SAYS SO AND HANDS BACK ITS
// OPERATION, so the same request can be sent again: the detail is the route's
// words, the fault is the log's. Mutation: answer the error's text again, or
// drop the op_id, and this fails.
func TestAGateFaultSaysNothingWasWrittenAndHandsBackItsOperation(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	gate := &fakeNodeGate{readmit: errors.New("engine: read the floors: nats: timeout")}
	code, body := postAck(t, newApp(t, api.Options{Bootstrap: &b, Nodes: gate}),
		"/worklet/retention/readmit/node-4?confirm=node-4")
	if code != http.StatusInternalServerError || body["error"] != "gate_failed" {
		t.Fatalf("an untyped failure answered %d %v, want 500 gate_failed", code, body)
	}
	detail, _ := body["detail"].(string)
	if strings.Contains(detail, "nats") || strings.Contains(detail, "engine:") ||
		!strings.Contains(detail, "nothing was written") {
		t.Errorf("detail = %q, want the route's own words saying nothing was written", detail)
	}
	if op, _ := body["op_id"].(string); op == "" || body["node"] != "node-4" {
		t.Errorf("the answer carries op_id %v and node %v, want both", body["op_id"], body["node"])
	}
}

// THE DEPLOYMENT'S CONTROLS REFUSE IN THE ENVELOPE EVERY OTHER ROUTE USES.
//
// A backup, a budget reset and the retention gestures
// each wrote a bare `{"error": code}` of their own, so the surface an operator
// reaches for when something is already wrong was the one whose refusals
// carried no `message` — a screen rendering the envelope had nothing to show
// for it, and nothing held these codes to the vocabulary at all. Each case is
// a refusal the handler itself makes, past the grant, so what is asserted is
// the handler's answer rather than the guard's.
func TestTheDeploymentControlsRefuseInTheEnvelope(t *testing.T) {
	t.Parallel()
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 3}}
	b := closedPosture()
	a := newApp(t, api.Options{
		Bootstrap: &b,
		Backup:    &fakeBackup{err: errors.New("the disk went away")},
		Retention: &fakeBackupRegister{},
		StateLogs: node,
	})

	cases := []struct {
		method, path string
		status       int
		code         httpjson.Code
	}{
		{http.MethodPost, "/backup", http.StatusBadRequest, httpjson.CodeNoDestination},
		{http.MethodPost, "/backup?dir=/tmp/x", http.StatusInternalServerError, httpjson.CodeBackupFailed},
		{http.MethodPost, "/worklet/retention/ack?stream=CREWLET_TRACKER_LOG", http.StatusBadRequest, httpjson.CodePositionRequired},
		{http.MethodPost, "/worklet/retention/ack?stream=NOPE&position=9&taken_at=2020-01-01T00:00:00Z", http.StatusNotFound, httpjson.CodeUnknownStream},
		{http.MethodPost, "/worklet/retention/evict/node-2", http.StatusBadRequest, httpjson.CodeConfirmRequired},
		{http.MethodGet, "/worklet/retention/reanchor", http.StatusBadRequest, httpjson.CodeStreamRequired},
		{http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG", http.StatusBadRequest, httpjson.CodeConfirmRequired},
		{http.MethodGet, "/worklet/retention/adopt-snapshot", http.StatusBadRequest, httpjson.CodeStreamRequired},
		{http.MethodPost, "/worklet/retention/adopt-snapshot?stream=CREWLET_TRACKER_LOG", http.StatusBadRequest, httpjson.CodeConfirmRequired},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer secret")
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("the refusal is not JSON: %v (%s)", err, rec.Body)
			}
			if rec.Code != tc.status || body["error"] != string(tc.code) {
				t.Fatalf("answered %d %v, want %d %s", rec.Code, body["error"],
					tc.status, tc.code)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q", got)
			}
			if tc.code.Message() == "" || body["message"] != tc.code.Message() {
				t.Errorf("message = %v, want the vocabulary's sentence for %s — "+
					"a refusal a person is shown nothing for", body["message"], tc.code)
			}
		})
	}
}

// fakeNodeGate answers the two gestures with what it was built with and
// remembers what it was asked.
//
// SAFE FOR CONCURRENT CALLS, because the app every default test builds holds
// one and the posture matrix drives its routes from parallel subtests: an
// unguarded append raced there.
type fakeNodeGate struct {
	readmit error
	evict   error

	// result is what a gesture past the judgement answers; empty is every
	// log applied.
	result *engine.GateResult

	// checks is what an eviction comes to, its Node aside.
	checks engine.EvictionCheck

	mu      sync.Mutex
	asked   []engine.GateRequest
	checked []string // each node, and whether it was forced
}

func (f *fakeNodeGate) CheckEviction(_ context.Context, node string, force bool) (engine.EvictionCheck, error) {
	f.mu.Lock()
	f.checked = append(f.checked, fmt.Sprint(node, " ", force))
	f.mu.Unlock()
	found := f.checks
	found.Node = node
	return found, f.evict
}

func (f *fakeNodeGate) answer(req engine.GateRequest, verb string, refusal error) (engine.GateResult, error) {
	f.mu.Lock()
	f.asked = append(f.asked, req)
	f.mu.Unlock()
	if refusal != nil {
		return engine.GateResult{}, refusal
	}
	if f.result != nil {
		out := *f.result
		out.Node, out.OpID = req.Node, req.OpID
		return out, nil
	}
	// EVERY LOG A NODE'S GESTURE WRITES, applied ([gateLogs]).
	var domains []engine.DomainGate
	for i, domain := range gateLogs() {
		domains = append(domains, appliedOn(i, domain, req.OpID, verb, req.Node))
	}
	return engine.GateResult{Node: req.Node, OpID: req.OpID, Domains: domains}, nil
}

func (f *fakeNodeGate) Evict(_ context.Context, req engine.GateRequest) (engine.GateResult, error) {
	return f.answer(req, "evict", f.evict)
}

func (f *fakeNodeGate) Readmit(_ context.Context, req engine.GateRequest) (engine.GateResult, error) {
	return f.answer(req, "readmit", f.readmit)
}

// WHAT AN EVICTION COMES TO IS ASKED WITHOUT A CONFIRMATION AND EVICTS NOTHING, and is refused where the eviction would be, under no operation.
// A flag that says neither true nor false is refused before either is asked.
//
// Mutations: take the check for the eviction, or a misspelt one; ask for the confirmation; drop force; name an operation.
func TestAnEvictionIsCheckedWithoutBeingMade(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	gate := &fakeNodeGate{checks: evictionCheckScenarios()["lost"]}
	a := newApp(t, api.Options{Bootstrap: &b, Nodes: gate})
	const path = "/worklet/retention/evict/node-4?dry_run="
	code, body := postAck(t, a, path+"true&force=true")
	if code != http.StatusOK || body["all_read"] != true || body["node"] != "node-4" || body["op_id"] != nil {
		t.Errorf("the check answered %d %v, want what it comes to", code, body)
	}
	gate.evict = fmt.Errorf("engine: evict node node-4: %w", statelog.PermitEviction("node-4", statelog.NodeSeen{Live: true}, false))
	code, body = postAck(t, a, path+"true")
	if _, named := body["op_id"]; code != http.StatusConflict || body["error"] != "eviction_refused" || named {
		t.Errorf("the check of a node that runs answered %d %v, want the eviction's refusal, of no operation", code, body)
	}
	gate.evict = errors.New("the database is gone")
	if code, body = postAck(t, a, path+"true"); code != http.StatusInternalServerError || body["error"] != "gate_failed" {
		t.Errorf("a check that failed answered %d %v, want 500 gate_failed", code, body)
	}
	if code, body = postAck(t, a, path+"yes&confirm=node-4"); code != http.StatusBadRequest {
		t.Errorf("dry_run=yes answered %d %v, want it refused", code, body)
	}
	if want := []string{"node-4 true", "node-4 false", "node-4 false"}; !slices.Equal(gate.checked, want) || len(gate.asked) > 0 {
		t.Errorf("it checked %v and evicted %v, want %v and nothing", gate.checked, gate.asked, want)
	}
	gate.evict = nil
	if code, body = postAck(t, a, path+"false&confirm=node-4"); code != http.StatusOK || len(gate.asked) != 1 {
		t.Errorf("with dry_run=false it answered %d %v and evicted %v, want one eviction", code, body, gate.asked)
	}
}

// A READMISSION REFUSED BELOW THE FLOOR IS A 409 CARRYING BOTH NUMBERS, and a
// failure stays a failure.
//
// The refusal is the answer the operator documentation promises, and `crewlet
// retention readmit` prints the error, the detail and the hint beneath the
// status. Reported as the route's generic `500 gate_failed`, it read as an
// engine fault where there is a node still catching up — and the numbers that
// are the whole reason sat unlabelled in a wrapped error string.
func TestAReadmissionBelowTheFloorIsRefusedAsAnAnswer(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	refusal := &statelog.ReadmissionRefusal{
		NodeID: "node-4", Domain: "tracker", Published: true,
		Generation: 2, Seq: 1_200,
		Bound: statelog.ReadmissionBound{Domain: "tracker", Generation: 2,
			Floor: 9_000, First: 8_800},
	}
	gate := &fakeNodeGate{readmit: fmt.Errorf("engine: readmit node node-4: %w", refusal)}
	a := newApp(t, api.Options{Bootstrap: &b, Nodes: gate})

	code, body := postAck(t, a, "/worklet/retention/readmit/node-4?confirm=node-4")
	if code != http.StatusConflict {
		t.Fatalf("a refused readmission answered %d: %v", code, body)
	}
	if body["error"] != "readmission_refused" {
		t.Errorf("error = %v, want readmission_refused", body["error"])
	}
	detail, _ := body["detail"].(string)
	if detail != httpjson.Sentence(refusal.Tell()) {
		t.Errorf("detail = %q, want the refusal's own sentence %q", detail, refusal.Tell())
	}
	if hint, _ := body["hint"].(string); hint != httpjson.Sentence(refusal.Remedy().Detail) {
		t.Errorf("hint = %q, want the refusal's remedy", hint)
	}
	// WHAT TO DO, AS A VALUE A SURFACE SWITCHES ON: waiting for the node to
	// catch up — never forcing, which gets nothing back that a trim took.
	if got := actionsOf(body); len(got) != 1 || got[0] != string(statelog.GateWait) {
		t.Errorf("actions = %v, want only wait", got)
	}
	for field, want := range map[string]any{
		"node": "node-4", "domain": "tracker", "position": float64(1_200),
		"floor": float64(9_000), "first_seq": float64(8_800), "published": true,
	} {
		if body[field] != want {
			t.Errorf("%s = %v, want %v", field, body[field], want)
		}
	}

	if _, there := body["also"]; there {
		t.Errorf("a refusal over one log names others: %v", body["also"])
	}

	// EVERY LOG THAT THE FLAG WOULD GO PAST IS IN THE BODY, not only the one whose numbers it has.
	back := *refusal
	back.Generation = 1
	other := back
	other.Domain = "pages"
	back.Also = []*statelog.ReadmissionRefusal{&other}
	gate.readmit = fmt.Errorf("engine: readmit node node-4: %w", &back)
	_, body = postAck(t, a, "/worklet/retention/readmit/node-4?confirm=node-4")
	if also := fmt.Sprint(body["also"]); also != "[pages]" || body["domain"] != "tracker" ||
		!slices.Contains(actionsOf(body), string(statelog.GateForce)) || !strings.Contains(fmt.Sprint(body["detail"]), "The same holds for pages (") ||
		!strings.Contains(fmt.Sprint(body["hint"]), "pages") {
		t.Errorf("a refusal over two logs that the flag goes past = %v, want both named", body)
	}

	// WHO FORCES AT ONCE IS TOLD WHAT THAT WENT PAST, by the answer of the readmission. Mutation: leave it out there.
	forced := api.RenderGate(false, engine.GateResult{Node: "node-4", WentPast: &back})
	if forced.GivesUp != back.Forced() {
		t.Errorf("a readmission forced past two logs says %q, want %q", forced.GivesUp, back.Forced())
	}
	if plain := api.RenderGate(false, engine.GateResult{Node: "node-4"}); plain.GivesUp != "" {
		t.Errorf("a readmission that went past nothing says %q", plain.GivesUp)
	}

	// AND A JUDGEMENT NOBODY COULD MAKE IS NOT A REFUSAL OF THE NODE: it is
	// a 503 carrying what to do, as an unjudged eviction is — never a 500
	// an operator reads as an engine fault.
	gate.readmit = fmt.Errorf("engine: readmit node node-4: %w", &engine.ReadmissionUnjudged{
		Node: "node-4", Err: errors.New("read the positions register: unreachable")})
	code, body = postAck(t, a, "/worklet/retention/readmit/node-4?confirm=node-4")
	if code != http.StatusServiceUnavailable || body["error"] != "readmission_unjudged" {
		t.Fatalf("an unreadable register answered %d %v, want 503 readmission_unjudged", code, body)
	}
	if got := actionsOf(body); !slices.Equal(got, []string{string(statelog.GateRetrySameOp),
		string(statelog.GateOtherNode)}) {
		t.Errorf("actions = %v, want the same gesture again, here or through another node", got)
	}

	// OVER A DAMAGED ROW NOBODY IS SENT BACK HERE: it reads the same, and another node judges by its own.
	gate.readmit = fmt.Errorf("engine: readmit node node-4: %w", &engine.ReadmissionUnjudged{Node: "node-4", Log: "pages",
		Err: fmt.Errorf("read its readmission bound: %w: %w", statelog.ErrNoPlace, errors.New("sql: no such page"))})
	rendered, _ := api.RenderGateRefusal("node-4", "op", gate.readmit)
	code, body = postAck(t, a, "/worklet/retention/readmit/node-4?confirm=node-4")
	if code != http.StatusServiceUnavailable || rendered.RetryAfter != 0 || !slices.Equal(actionsOf(body), []string{string(statelog.GateOtherNode)}) {
		t.Errorf("a damaged row answered %d after %d s with %v, want another node named and no wait", code, rendered.RetryAfter, body)
	}
	if said := fmt.Sprint(body["detail"], body["hint"]); !strings.Contains(said, "what its rows have of that log") ||
		!strings.Contains(said, "`log_stopped`") || strings.Contains(said, "sql:") {
		t.Errorf("it is told %q, want the damaged row and where the way on is said", said)
	}

	// AND A FAILURE THE ENGINE DID NOT TYPE STAYS A FAILURE.
	gate.readmit = errors.New("engine: something nobody anticipated")
	if code, body := postAck(t, a, "/worklet/retention/readmit/node-4?confirm=node-4"); code !=
		http.StatusInternalServerError || body["error"] != "gate_failed" {
		t.Fatalf("an untyped failure answered %d %v, want 500 gate_failed", code, body)
	}
}

// AN EVICTION OF A NODE STILL HOLDING ITS PRESENCE LEASE IS A 409, and
// `force=true` is what the engine is asked to override it with — never
// assumed, and sent on a readmission alike.
//
// The judgement existed and nothing called it: the route evicted whatever node
// id it was given, so a mistyped id took a running machine out of the fleet.
func TestAnEvictionOfALiveNodeIsRefusedAsAnAnswer(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	refusal := &statelog.EvictionRefusal{NodeID: "node-4", Detail: "it holds a live presence lease"}
	gate := &fakeNodeGate{evict: fmt.Errorf("engine: evict node node-4: %w", refusal)}
	a := newApp(t, api.Options{Bootstrap: &b, Nodes: gate})

	code, body := postAck(t, a, "/worklet/retention/evict/node-4?confirm=node-4")
	if code != http.StatusConflict || body["error"] != "eviction_refused" {
		t.Fatalf("a refused eviction answered %d %v, want 409 eviction_refused", code, body)
	}
	if hint, _ := body["hint"].(string); hint != httpjson.Sentence(refusal.Remedy().Detail) {
		t.Errorf("hint = %q, want the refusal's remedy %q", hint, refusal.Remedy().Detail)
	}
	// FORCE IS OFFERED AS AN ACTION, which is what lets a surface with no
	// -force flag — the dashboard — show the control that sends force=true.
	if got := actionsOf(body); !slices.Contains(got, string(statelog.GateForce)) {
		t.Errorf("actions = %v, want force among them", got)
	}
	if len(gate.asked) != 1 || gate.asked[0].Force {
		t.Fatalf("the engine was asked %+v, want one unforced eviction", gate.asked)
	}

	gate.evict = nil
	if code, body := postAck(t, a,
		"/worklet/retention/evict/node-4?confirm=node-4&force=true"); code != http.StatusOK {
		t.Fatalf("a forced eviction answered %d %v", code, body)
	}
	if !gate.asked[1].Force {
		t.Fatal("force=true never reached the engine")
	}
	for i, query := range []string{"&force=true", ""} {
		if code, _ := postAck(t, a, "/worklet/retention/readmit/node-4?confirm=node-4"+query); code != http.StatusOK ||
			gate.asked[2+i].Force != (query != "") {
			t.Fatalf("a readmission sent with %q answered %d and reached the engine as %+v", query, code, gate.asked[2+i])
		}
	}
}

// EACH RECORD SOMEBODY NAMES REACHES THE ENGINE, on either gesture, and what is no position is refused before it.
//
// Mutation: read one `past`, or pass over what doesn't parse.
func TestTheRecordsToGoPastReachTheGate(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	gate := &fakeNodeGate{}
	a := newApp(t, api.Options{Bootstrap: &b, Nodes: gate})
	for i, verb := range []string{"evict", "readmit"} {
		path := "/worklet/retention/" + verb + "/node-4?confirm=node-4&past=CREWLET_CHAT_LOG@1:7"
		if code, body := postAck(t, a, path+"&past=CREWLET_CHAT_LOG@1:9"); code != http.StatusOK {
			t.Fatalf("%s: answered %d %v", verb, code, body)
		}
		want := []statelog.Position{{Stream: "CREWLET_CHAT_LOG", Generation: 1, Seq: 7}, {Stream: "CREWLET_CHAT_LOG", Generation: 1, Seq: 9}}
		if len(gate.asked) != i+1 || !slices.Equal(gate.asked[i].Past, want) {
			t.Fatalf("%s: the engine was asked %+v, want it told of %v", verb, gate.asked, want)
		}
		if code, body := postAck(t, a, path+"&past=7"); code != http.StatusBadRequest || body["error"] != "bad_params" || len(gate.asked) != i+1 {
			t.Errorf("%s: a record named as a bare number answered %d %v and the engine was asked %d times", verb, code, body, len(gate.asked))
		}
	}
}

// THE GESTURE ANSWERS PER LOG, NAMES WHO RAN IT, AND CARRIES THE OPERATION ID
// A RETRY FINISHES IT WITH.
//
// An eviction is a record on every identity-claiming log, and the logs answer
// independently — so the route reports each one's three-valued outcome, or the
// refusal that stopped it, and `complete` says whether every log holds the
// record. A gesture that reached the tracker's log and not the pages log is a
// 200 with `complete: false`, not a failure: the tracker's record stands, and
// the same request sent again with the `op_id` it answered with is what writes
// the rest.
func TestTheGateAnswersPerLogAndCarriesItsOperation(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	gate := &fakeNodeGate{result: &engine.GateResult{Domains: []engine.DomainGate{
		{Domain: "tracker", Stream: "CREWLET_TRACKER_LOG", OpID: "op-1.evict.tracker",
			Outcome:  statelog.OutcomePending,
			Position: statelog.Position{Stream: "CREWLET_TRACKER_LOG", Seq: 41}},
		{Domain: "pages", Stream: "CREWLET_PAGES_LOG", OpID: "op-1.evict.pages",
			Err: fmt.Errorf("pages: %w", &statelog.Unavailable{
				Reason: statelog.ReasonLogFull, Detail: "the broker refused"})},
	}}}
	a := newApp(t, api.Options{Bootstrap: &b, Nodes: gate})
	op := statelog.NewOpID(time.Now().Add(-time.Minute), "evict-node-4")

	code, body := postAck(t, a, "/worklet/retention/evict/node-4?confirm=node-4&op_id="+
		url.QueryEscape(op))
	if code != http.StatusOK {
		t.Fatalf("a partial gesture answered %d %v, want 200 — the logs that "+
			"answered hold their record", code, body)
	}
	if body["complete"] != false || body["op_id"] != op {
		t.Fatalf("complete = %v, op_id = %v, want false and the caller's own %s",
			body["complete"], body["op_id"], op)
	}
	if len(gate.asked) != 1 || gate.asked[0].OpID != op ||
		gate.asked[0].By.Login != "token:founder" {
		t.Fatalf("the engine was asked %+v, want %s run by the token's own "+
			"principal — every log's record names who ran it", gate.asked, op)
	}
	domains, _ := body["domains"].([]any)
	if len(domains) != 2 {
		t.Fatalf("domains = %v, want one entry per log", body["domains"])
	}
	tracker, _ := domains[0].(map[string]any)
	pages, _ := domains[1].(map[string]any)
	if tracker["outcome"] != "pending" || tracker["op_id"] != "op-1.evict.tracker" {
		t.Errorf("the tracker's entry is %v, want its pending outcome under its "+
			"own derived operation", tracker)
	}
	if position, _ := tracker["position"].(map[string]any); position["seq"] != float64(41) {
		t.Errorf("the tracker's entry carries position %v, want seq 41", tracker["position"])
	}
	if _, has := pages["outcome"]; has || pages["reason"] != "log_full" ||
		pages["error"] == nil {
		t.Errorf("the pages entry is %v, want no outcome, reason log_full and "+
			"the error — a refusal is not one of the three outcomes", pages)
	}
	// WHETHER THE SAME REQUEST AGAIN CAN FINISH A LOG, and what to do
	// otherwise — on the log the gesture did not finish, and on no other.
	if _, has := tracker["actions"]; has {
		t.Errorf("the tracker's entry, which holds its record, carries actions: %v", tracker)
	}
	if got := actionsOf(pages); len(got) != 1 || got[0] != string(statelog.GateMoreRoom) ||
		pages["hint"] == nil {
		t.Errorf("the full pages log answered actions=%v hint=%v, want only "+
			"more_room — the same request refuses the same way for ever",
			pages["actions"], pages["hint"])
	}

	// AND WITHOUT ONE, A FRESH OPERATION — which it answers with, because a
	// retry needs it.
	gate.result = nil
	code, body = postAck(t, a, "/worklet/retention/evict/node-4?confirm=node-4")
	if code != http.StatusOK || body["complete"] != true {
		t.Fatalf("a complete gesture answered %d %v", code, body)
	}
	if opID, _ := body["op_id"].(string); opID == "" || opID != gate.asked[1].OpID {
		t.Fatalf("the answer's op_id %v is not the one the engine ran, %q",
			body["op_id"], gate.asked[1].OpID)
	}
	if _, minted := statelog.OpMintedAt(gate.asked[1].OpID); !minted {
		t.Errorf("the route minted %q, which carries no mint instant — every "+
			"log's id derived from it would be refused on a swept ledger",
			gate.asked[1].OpID)
	}
}

// A GATE REQUEST NOBODY COULD CARRY OUT IS THE CALLER'S TO FIX, AND A LEASE
// LISTING THIS NODE COULD NOT READ IS THIS NODE'S — neither is an engine fault.
//
// Both answered `500 gate_failed`: a typo'd node id read as a broken engine,
// and a coordination blip read the same while the way past it — `-force` for a
// node the operator knows is gone — was nowhere in the answer.
func TestAGateTheEngineCouldNotJudgeSaysWhose(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	gate := &fakeNodeGate{evict: fmt.Errorf("%w: \"node*\" is not a node id",
		engine.ErrInvalidGate)}
	a := newApp(t, api.Options{Bootstrap: &b, Nodes: gate})
	if code, body := postAck(t, a, "/worklet/retention/evict/node*?confirm=node*"); code !=
		http.StatusBadRequest || body["error"] != "invalid_gate" {
		t.Fatalf("an invalid gate answered %d %v, want 400 invalid_gate", code, body)
	}

	unjudged := &engine.GateUnjudged{Node: "node-4", Err: errors.New("coordination is unreachable")}
	gate.evict = unjudged
	code, body := postAck(t, a, "/worklet/retention/evict/node-4?confirm=node-4")
	if code != http.StatusServiceUnavailable || body["error"] != "eviction_unjudged" {
		t.Fatalf("an unjudged eviction answered %d %v, want 503 eviction_unjudged", code, body)
	}
	if hint, _ := body["hint"].(string); hint != httpjson.Sentence(unjudged.Remedy().Detail) {
		t.Errorf("hint = %q, want the remedy %q", hint, unjudged.Remedy().Detail)
	}
	got := actionsOf(body)
	if !slices.Contains(got, string(statelog.GateForce)) ||
		!slices.Contains(got, string(statelog.GateRetrySameOp)) {
		t.Errorf("actions = %v, want asking again and forcing — the way past a "+
			"lease listing nobody could read", got)
	}
}

// actionsOf is a refusal's or a log's `actions`, as strings.
func actionsOf(body map[string]any) []string {
	raw, _ := body["actions"].([]any)
	out := make([]string, 0, len(raw))
	for _, a := range raw {
		s, _ := a.(string)
		out = append(out, s)
	}
	return out
}

// THE REANCHOR STATUS TELLS A NAME NOBODY RUNS FROM A LOG NOBODY COULD READ.
//
// The instant it answers is read LIVE from the broker — it is the one the
// confirmation is checked against — so a broker that did not answer is a
// failure of its own: worth retrying, and nothing to do with the name. Folded
// into `unknown_stream`, it sent an operator looking for a typo in a stream
// name that was right. And the acknowledgement route, which only needs the
// generation, must not depend on that broker read at all.
func TestTheReanchorStatusTellsAnUnknownStreamFromAnUnreadableOne(t *testing.T) {
	t.Parallel()
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_PAGES_LOG": 1}}
	register := &fakeBackupRegister{}
	a := ackApp(t, register, node)
	get := func(path string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.NewDecoder(rec.Result().Body).Decode(&body)
		return rec.Code, body
	}

	if code, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); code != http.StatusOK ||
		body["created_at"] == nil || body["generation"] != float64(1) {
		t.Fatalf("a readable stream answered %d: %v", code, body)
	}
	// THE CASE A REANCHOR WOULD ANSWER is in the same answer, so the
	// operator confirms knowing whether the log is followed from its first
	// record or from its end — and, with no case, why there is nothing to do.
	node.view = engine.ReanchorView{Case: statelog.ReanchorRestored, Cursor: 7_000}
	if code, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); code != http.StatusOK ||
		body["case"] != "restored" || body["cursor"] != float64(7_000) {
		t.Fatalf("a restored stream's status answered %d: %v, want the restored "+
			"case at 7000", code, body)
	}
	// AND WHY NONE IS TAKEN HERE while a peer re-anchored another log.
	node.view.Barred = "node-b already re-anchored CREWLET_TRACKER_LOG"
	if _, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); body["barred"] != node.view.Barred {
		t.Fatalf("a reanchor that would split the fleet answered %v, want why", body)
	}
	// WHAT THE FORCE FLAG GOES PAST, on a log each node keeps its own copy of.
	node.view.Forcing, node.view.OwnCopy = "it no longer holds records these rows lack", true
	if _, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); body["forcing"] != node.view.Forcing ||
		body["own_copy"] != true {
		t.Fatalf("a reanchor that goes on without records answered %v, want why", body)
	}
	// AND THAT WHAT BUILDS ON THE LOSS GOES WITH IT, before anybody accepts one.
	node.view.LeavesOut = "Records that build on it may be left out too"
	if _, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); body["leaves_out"] != node.view.LeavesOut {
		t.Fatalf("a reanchor that gives records up answered %v, want what goes with them", body)
	}
	// AND WHAT IT GIVES BACK to somebody it was taken from.
	node.view.GivesBack = "Go through who lost access lately"
	if _, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); body["gives_back"] != node.view.GivesBack {
		t.Fatalf("a reanchor that gives access back answered %v, want its word", body)
	}
	// AND THAT THE NODE IS EVICTED, before it evicts another.
	node.view.Evicted = "This node is evicted"
	if _, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); body["own_eviction"] != node.view.Evicted {
		t.Fatalf("a reanchor on an evicted node answered %v, want its word", body)
	}
	node.view = engine.ReanchorView{Refusal: "nothing to re-anchor: the applier follows it"}
	if code, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG"); code != http.StatusOK ||
		body["case"] != nil || body["nothing_to_reanchor"] != node.view.Refusal {
		t.Fatalf("a stream with nothing to re-anchor answered %d: %v, want no case "+
			"and the reason", code, body)
	}
	node.view = engine.ReanchorView{}
	if code, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGSE_LOG"); code != http.StatusNotFound ||
		body["error"] != "unknown_stream" {
		t.Fatalf("a stream this node does not run answered %d: %v", code, body)
	}

	node.unreadable = errors.New("nats: timeout")
	code, body := get("/worklet/retention/reanchor?stream=CREWLET_PAGES_LOG")
	if code != http.StatusServiceUnavailable || body["error"] != "stream_unreadable" {
		t.Fatalf("a stream the broker did not answer for answered %d: %v — "+
			"reported as unknown, the operator goes looking for a typo", code, body)
	}
	if detail, _ := body["detail"].(string); strings.Contains(detail, "nats") ||
		!strings.Contains(detail, "CREWLET_PAGES_LOG") {
		t.Errorf("detail = %q, want the stream named and the broker's words left "+
			"to the log", detail)
	}
	// THE ACKNOWLEDGEMENT DOES NOT ASK THE BROKER FOR AN INSTANT IT DOES NOT
	// USE: the generation is the node's own.
	if code, body := postAck(t, a,
		"/worklet/retention/ack?stream=CREWLET_PAGES_LOG&position=918100000&taken_at=2020-01-01T00:00:00Z"); code != http.StatusOK {
		t.Fatalf("an acknowledgement while the broker could not answer a status "+
			"read was refused %d: %v", code, body)
	}
	if register.calls != 1 {
		t.Fatalf("%d point(s) written, want one", register.calls)
	}
}

// A RESTORED REANCHOR THAT WOULD DISCARD SAYS SO, AND DISCARDS ONLY ON THE WORD.
//
// The status names the newest record written after the restore that this
// node's rows do not hold, beside the node's own refusal; the transition
// passes `discard=true` on as the operator's word and nothing else does — not
// `force=true`, which answers another question — and its answer names what it
// discarded.
func TestARestoredReanchorThatWouldDiscardSaysSoAndDiscardsOnlyOnTheWord(t *testing.T) {
	t.Parallel()
	written := &statelog.TailRecord{Seq: 7_100, Kind: "task", Subject: "task.t-1",
		Writer: "node-b", OpID: "op-b-1", StoredAt: time.Unix(1700000100, 0).UTC()}
	node := &fakeStateLog{
		generations: map[string]uint32{"CREWLET_TRACKER_LOG": 1},
		view: engine.ReanchorView{Case: statelog.ReanchorRestored, Cursor: 7_100,
			Discards: written, Discarding: "statelog: reanchor refused: re-run with the discard flag"},
	}
	a := ackApp(t, &fakeBackupRegister{}, node)
	call := func(method, path string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.NewDecoder(rec.Result().Body).Decode(&body)
		return rec.Code, body
	}

	code, body := call(http.MethodGet, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG")
	discards, _ := body["discards"].(map[string]any)
	if code != http.StatusOK || discards["seq"] != float64(7_100) ||
		discards["writer"] != "node-b" || discards["subject"] != "task.t-1" ||
		body["discarding"] != node.view.Discarding {
		t.Fatalf("the status answered %d: %v, want the record it would discard", code, body)
	}

	node.plan = statelog.ReanchorPlan{Generation: 2, Case: statelog.ReanchorRestored,
		Cursor: 7_100}
	if code, body := call(http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
		"&confirm=2023-11-14T22:13:20Z&force=true"); code != http.StatusOK || body["discarded"] != nil {
		t.Fatalf("a forced reanchor answered %d: %v", code, body)
	}
	if node.reanchored.Discard {
		t.Fatal("force=true reached the node as the word to discard")
	}

	node.plan.Discarded = written
	code, body = call(http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
		"&confirm=2023-11-14T22:13:20Z&discard=true")
	if code != http.StatusOK || !node.reanchored.Discard {
		t.Fatalf("discard=true answered %d and reached the node as %+v", code, node.reanchored)
	}
	if discarded, _ := body["discarded"].(map[string]any); discarded["op_id"] != "op-b-1" {
		t.Fatalf("the answer %v does not name what it discarded", body)
	}

	// WHAT THE TRIM TOOK has no record to name, so its range is said in both answers.
	node.view.Discards, node.view.Gone = nil, &statelog.GoneRecords{From: 31, To: 35}
	node.plan.Discarded, node.plan.Gone = nil, node.view.Gone
	for method, path := range map[string]string{
		http.MethodGet:  "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG",
		http.MethodPost: "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG&confirm=2023-11-14T22:13:20Z&discard=true",
	} {
		code, body = call(method, path)
		gone, _ := body["gone"].(map[string]any)
		if code != http.StatusOK || gone["from"] != float64(31) || gone["to"] != float64(35) ||
			method == http.MethodGet && body["discarding"] != node.view.Discarding {
			t.Errorf("%s answered %d: %v, want the records that are gone", method, code, body)
		}
	}
	if body["given_up"] != nil || body["void_of_evicted"] != nil || body["opener_gone"] != nil {
		t.Errorf("a reanchor past nobody names %v as gone past, %v records of evicted nodes and generation %v without its opener",
			body["given_up"], body["void_of_evicted"], body["opener_gone"])
	}

	// WHOM THE FORCE FLAG WENT PAST is said too: it can be another than the refusal named.
	// So is how much evicted nodes had written in the generations it skipped.
	node.plan.GivenUp, node.plan.VoidOfEvicted = []statelog.GivenUp{{Node: "node-c", Generation: 3, Seq: 12}}, 7
	node.plan.OpenerGone = 2
	node.plan.NewestVoid, node.plan.VoidWriters = &statelog.TailRecord{Seq: 9}, []string{"node-d"}
	_, body = call(http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
		"&confirm=2023-11-14T22:13:20Z&force=true")
	past, _ := body["given_up"].([]any)
	if len(past) != 1 || past[0].(map[string]any)["node"] != "node-c" {
		t.Errorf("a forced reanchor answers %v, want node-c named as gone past", body)
	}
	if body["rows_unread"] != nil {
		t.Errorf("a reanchor that read every row answers %v as unread", body["rows_unread"])
	}
	node.plan.Unread = []string{"node-x"}
	if _, unread := call(http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
		"&confirm=2023-11-14T22:13:20Z&force=true"); fmt.Sprint(unread["rows_unread"]) != "[node-x]" {
		t.Errorf("a reanchor past a node whose row can't be read answers %v, want it named", unread)
	}
	if body["void_of_evicted"] != float64(7) {
		t.Errorf("a reanchor that skipped 7 records of evicted nodes answers %v", body)
	}
	if writers, _ := body["void_writers"].([]any); len(writers) != 1 || writers[0] != "node-d" {
		t.Errorf("a reanchor that skipped records of node-d's answers %v, want it named", body["void_writers"])
	}
	if body["opener_gone"] != float64(2) {
		t.Errorf("a reanchor that gave up a generation whose opening record is trimmed answers %v, want its number", body)
	}
}

// A NODE'S OWN SNAPSHOT IS LOOKED AT BEFORE IT IS PUT BACK: the read says what it holds, what each other log does then
// and the instant that confirms it, and changes nothing; the write carries that instant and who asked.
func TestANodesOwnSnapshotIsReadBeforeItIsPutBack(t *testing.T) {
	t.Parallel()
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 0},
		own: engine.OwnSnapshot{Read: statelog.HeldRecord{Seq: 41}, Decide: []string{"CREWLET_TRACKER_LOG"},
			Again: []engine.ReadAgain{{Stream: "CREWLET_PAGES_LOG", After: 7, To: 9}}}}
	a := ackApp(t, &fakeBackupRegister{}, node)
	call := func(method, query string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, "/worklet/retention/adopt-snapshot?stream=CREWLET_TRACKER_LOG"+query, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.NewDecoder(rec.Result().Body).Decode(&body)
		return rec.Code, body
	}
	holds := func(body map[string]any) bool {
		own, _ := body["own_snapshot"].(map[string]any)
		read, _ := own["read"].(map[string]any)
		again, _ := own["again"].([]any)
		return read["seq"] == float64(41) && len(again) == 1 && fmt.Sprint(own["decide"]) == "[CREWLET_TRACKER_LOG]"
	}
	code, body := call(http.MethodGet, "")
	if code != http.StatusOK || body["created_at"] != "2023-11-14T22:13:20Z" || !holds(body) || node.adopted.Stream != "" {
		t.Fatalf("the read answers %d: %v, having asked for %+v", code, body, node.adopted)
	}
	code, body = call(http.MethodPost, "&confirm=2023-11-14T22:13:20Z")
	if code != http.StatusOK || !holds(body) || node.adopted.Confirm != "2023-11-14T22:13:20Z" || node.adopted.By.Name == "" {
		t.Fatalf("the write answers %d: %v, having asked for %+v", code, body, node.adopted)
	}
	node.gestureErr = errors.New("a disk that is full")
	if code, body = call(http.MethodPost, "&confirm=2023-11-14T22:13:20Z"); code < http.StatusInternalServerError ||
		!strings.Contains(fmt.Sprint(body), "adoption of this node's snapshot") {
		t.Fatalf("a failure is answered %d: %v, want what failed", code, body)
	}
}

// A STOPPED EMAIL IS SAID WHETHER THE REANCHOR CAME THROUGH OR NOT: the stop comes before it and outlives its failure, so
// an answer without it leaves an administrator wondering later why no agent answers.
//
// Mutation: leave it out of the answer, of what a refusal tells, or of a fault's words; or say it of every reanchor; or
// leave out that a stop stood before.
func TestAReanchorSaysThatEmailIsStopped(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		code int
	}{
		"done":    {code: http.StatusOK},
		"told":    {&statelog.Telling{Say: "Re-run it.", Err: statelog.ErrReanchorRefused}, http.StatusConflict},
		"a fault": {errors.New("the disk is gone"), http.StatusInternalServerError},
	} {
		for _, stood := range []struct{ stopped, already bool }{{}, {stopped: true}, {stopped: true, already: true}} {
			node := &fakeStateLog{generations: map[string]uint32{"CREWLET_EMAIL_LOG": 1}, gestureErr: tc.err,
				plan: statelog.ReanchorPlan{Generation: 2, Case: statelog.ReanchorRestored}, emailStopped: stood.stopped,
				emailStood: stood.already}
			req := httptest.NewRequest(http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_EMAIL_LOG"+
				"&confirm=2023-11-14T22:13:20Z&discard=true", nil)
			req.Header.Set("Authorization", "Bearer secret")
			rec := httptest.NewRecorder()
			ackApp(t, &fakeBackupRegister{}, node).ServeHTTP(rec, req)
			body := rec.Body.String()
			already := strings.Contains(body, `"email_stopped_already":true`) ||
				strings.Contains(body, ". The agents' email was stopped already, and has to be looked at anew")
			says := strings.Contains(body, `"email_stopped":true`) || already ||
				strings.Contains(body, ". The agents' email is stopped since")
			if rec.Code != tc.code || says != stood.stopped || already != stood.already || strings.Contains(body, "..") {
				t.Errorf("%s, with email stopped as %+v, answers %d: %s", name, stood, rec.Code, body)
			}
		}
	}
}

// A REANCHOR NAMES THE LOGS THAT GO ON REFUSING THE NODE and what ends that, or the node counts as back while every other node
// drops what it writes there. One that is evicted from none says nothing of it.
//
// Mutation: leave it out of the answer.
func TestAReanchorSaysWhereItsNodeIsStillEvicted(t *testing.T) {
	t.Parallel()
	for _, still := range []*engine.StillEvicted{nil, {Logs: []string{"pages"}, Unread: []string{"chat"}, Back: "Readmit it"}} {
		node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 1}, stillEvicted: still,
			plan: statelog.ReanchorPlan{Generation: 2, Case: statelog.ReanchorRestored}}
		code, body := postAck(t, ackApp(t, &fakeBackupRegister{}, node), "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
			"&confirm=2023-11-14T22:13:20Z")
		want := map[string]any{"logs": []any{"pages"}, "unread": []any{"chat"}, "back": "Readmit it"}
		if got, said := body["still_evicted"]; code != http.StatusOK || said != (still != nil) || said && !reflect.DeepEqual(got, any(want)) {
			t.Errorf("still evicted as %+v, it answers %d: %v", still, code, body)
		}
	}
}

// A REANCHOR THAT OPENS THE NEXT GENERATION OVER THE OPEN ONE NAMES BOTH, and whose rows may
// still hold what is lost by it. One that goes on in the open generation says neither.
//
// Mutations: leave out the holders, or what was lost; name the generation its rows came from in both; leave out who
// is evicted there, or why it opened another where nothing was lost.
func TestAReanchorOverAnOpenGenerationNamesItAndItsHolders(t *testing.T) {
	t.Parallel()
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 1}}
	a := ackApp(t, &fakeBackupRegister{}, node)
	reanchor := func(plan statelog.ReanchorPlan) map[string]any {
		t.Helper()
		node.plan = plan
		req := httptest.NewRequest(http.MethodPost, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+
			"&confirm=2023-11-14T22:13:20Z&force=true", nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var body map[string]any
		if err := json.NewDecoder(rec.Result().Body).Decode(&body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("the reanchor answered %d (%v)", rec.Code, err)
		}
		return body
	}
	plan := statelog.ReanchorPlan{Generation: 3, From: 2, Case: statelog.ReanchorReplaced, Opens: true,
		Holders: []string{"node-b", "node-c"},
		Lost: statelog.LostReadings{{HeldRecord: statelog.HeldRecord{StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC(), Generation: 1, Seq: 40},
			Opened: 2, Asked: true}},
		Gone: &statelog.GoneRecords{From: 3, To: 9}}
	body := reanchor(plan)
	lost, _ := body["lost"].([]any)
	if gone, _ := body["gone"].(map[string]any); len(lost) != 1 ||
		lost[0].(map[string]any)["seq"] != float64(40) || lost[0].(map[string]any)["opened"] != float64(2) ||
		lost[0].(map[string]any)["asked"] != true || lost[0].(map[string]any)["untold"] != false || gone["to"] != float64(9) {
		t.Errorf("it answers %v, want record 40 as lost and 3 to 9 as gone", body)
	}
	holders, _ := body["holders"].([]any)
	if body["over"] != float64(2) || !slices.Equal(holders, []any{"node-b", "node-c"}) {
		t.Errorf("it answers %v, want generation 2 and both its nodes named", body)
	}
	if body["holds_more"] != nil || body["evicted"] != nil {
		t.Errorf("it answers %v, where something was lost and nobody is kept out", body)
	}
	if plan.HoldsMore = true; reanchor(plan)["holds_more"] != true {
		t.Errorf("one that opened it because these rows hold more doesn't say so")
	}
	// WHERE OTHERS SERVE THE LOG, the answer says who, and whose rows still keep every node from writing to it.
	body = reanchor(statelog.ReanchorPlan{Case: statelog.ReanchorServed, ServedBy: []string{"node-b"}, WritesWaitOn: []string{"node-c"}})
	if serves, waits := body["served_by"], body["writes_wait_on"]; !reflect.DeepEqual(serves, []any{"node-b"}) ||
		!reflect.DeepEqual(waits, []any{"node-c"}) {
		t.Errorf("one beside node-b, past node-c, answers %v", body)
	}
	// WHO IS KEPT OUT of the one it goes on in is said there, never found out from an alarm.
	plan = statelog.ReanchorPlan{Generation: 2, Case: statelog.ReanchorReplaced,
		Evicted: []statelog.EvictedThere{{Node: "node-b", By: "node-a", Seq: 7}}}
	body = reanchor(plan)
	out, _ := body["evicted"].([]any)
	if body["over"] != nil || body["holders"] != nil || len(out) != 1 ||
		!maps.Equal(out[0].(map[string]any), map[string]any{"node": "node-b", "by": "node-a", "seq": float64(7)}) {
		t.Errorf("one that opens nothing answers %v, want node-b named as kept out by node-a", body)
	}
}

// A STATUS ANSWERS IN ITS TEN SECONDS and says when it didn't count to the end; only a caller
// that asks for the whole waits for it. A record the node can't open is no blip: the answer
// names it and what to do, and offers no retry.
//
// Mutations: count without a limit; drop `uncounted`; answer the record as an unreadable stream;
// say that nothing is to be re-anchored where not even the case is known.
func TestAReanchorStatusSaysWhatItCouldNotCount(t *testing.T) {
	t.Parallel()
	node := &fakeStateLog{generations: map[string]uint32{"CREWLET_TRACKER_LOG": 1}}
	node.view.Uncounted = "the time was up"
	a := ackApp(t, &fakeBackupRegister{}, node)
	get := func(query string) (int, http.Header, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/worklet/retention/reanchor?stream=CREWLET_TRACKER_LOG"+query, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.NewDecoder(rec.Result().Body).Decode(&body)
		return rec.Code, rec.Header(), body
	}
	if code, _, body := get(""); code != http.StatusOK || body["uncounted"] != "the time was up" ||
		node.within <= 0 || node.within >= 10*time.Second {
		t.Errorf("the status answers %d: %v after counting for %v at most, want it to say so within its ten seconds",
			code, body, node.within)
	} else if _, nothing := body["nothing_to_reanchor"]; nothing || body["case"] != nil {
		t.Errorf("a status that ran out of time before it knew the case answers %v, want neither a case nor that "+
			"nothing is to be done", body)
	}
	node.view.Uncounted = ""
	if code, _, body := get("&whole=true"); code != http.StatusOK || node.within != 0 || body["uncounted"] != nil {
		t.Errorf("whole=true answers %d: %v after counting for %v at most, want no limit", code, body, node.within)
	}
	node.unreadable = &statelog.Telling{Say: "the record at 7 is signed under the key \"k2\"",
		Err: &statelog.UnopenedRecord{Seq: 7, KeyID: "k2", Err: statelog.ErrRecordUnverified}}
	code, header, body := get("")
	if code != http.StatusConflict || body["error"] != "reanchor_refused" || header.Get("Retry-After") != "" ||
		!strings.Contains(fmt.Sprint(body["detail"]), `record at 7 is signed under the key "k2"`) {
		t.Errorf("over a record it can't open the status answers %d: %v, want the record, its key and no retry", code, body)
	}
}

// AN OPERATION ID THE ENGINE DID NOT MINT IS REFUSED BY THE NODE GATE, not
// passed on.
//
// It carries no instant, so the state log reads it as older than every loss
// its ledger has had — and on any deployment old enough to have swept its
// ledger once, that answers the gesture `unknown` without publishing it, on
// the first attempt as on every retry: a gesture that can never run and never
// says why.
func TestAGateRefusesAnOperationIDTheEngineDidNotMint(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"evict", "readmit"} {
		b := closedPosture()
		gate := &fakeNodeGate{}
		code, body := postAck(t, newApp(t, api.Options{Bootstrap: &b, Nodes: gate}),
			"/worklet/retention/"+verb+"/node-4?confirm=node-4&op_id=op-abc")
		if code != http.StatusBadRequest ||
			body["error"] != string(httpjson.CodeOpIDInvalid) ||
			body["message"] != httpjson.CodeOpIDInvalid.Message() {
			t.Fatalf("an invented %s op_id answered %d %v, want 400 op_id_invalid "+
				"with its sentence", verb, code, body)
		}
		if len(gate.asked) != 0 {
			t.Errorf("the invented %s op_id still reached the gate: %+v", verb,
				gate.asked)
		}
	}
}

// A GESTURE'S OPERATION NAMES ITS NODE IN ONE STEP OF THE GRAMMAR, whatever
// the node's id holds.
//
// A node id may hold dots, and in the grammar a dot begins a step, so an id
// the route minted for `node-a.b` read as the name `evict-node-a` with a step
// `b`. The node goes into the name through [statelog.OpNamePart], as the
// command line's and the dashboard's do.
//
// Mutation: compose the name from the bare node and the id the route mints is
// named another way.
func TestAGateNamesADottedNodeInOneStep(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	gate := &fakeNodeGate{}
	code, body := postAck(t, newApp(t, api.Options{Bootstrap: &b, Nodes: gate}),
		"/worklet/retention/evict/node-a.b?confirm=node-a.b")
	if code != http.StatusOK || len(gate.asked) != 1 {
		t.Fatalf("an eviction of a dotted node answered %d %v and ran as %+v",
			code, body, gate.asked)
	}
	if want := "evict-" + statelog.OpNamePart("node-a.b"); !statelog.OpNamed(gate.asked[0].OpID, want) {
		t.Errorf("the route minted %q, want an id named %q — the node's own dot "+
			"read as a step of the gesture", gate.asked[0].OpID, want)
	}
}

// AN OPERATION ID THE BROKER WOULD CARRY AS ANOTHER IS REFUSED BEFORE ANYTHING
// IS WRITTEN — minted by the engine or not.
//
// Only an id's first thirty-six bytes are the minted uuid; the rest is free
// text, and the whole id travels as the broker's message-id header, whose
// writer trims its ends and turns a line break into a space. So an engine id
// carrying either was deduplicated at the broker as another id than the one
// every ledger answers for, and the route's own trim answered with an id the
// caller never sent. The one an answer carried goes through byte for byte.
func TestAGateRefusesAnOperationIDTheBrokerWouldRewrite(t *testing.T) {
	t.Parallel()
	minted := statelog.NewOpID(time.Now().Add(-time.Minute), "evict-node-4")
	for name, opID := range map[string]string{
		"a leading space":       " " + minted,
		"a trailing space":      minted + " ",
		"an inner space":        minted + ".a b",
		"a line break":          minted + "\n",
		"a tab":                 minted + ".\ttab",
		"a byte past ASCII":     minted + ".é",
		"one byte over the cap": minted + "." + strings.Repeat("a", 128-len(minted)),
	} {
		b := closedPosture()
		gate := &fakeNodeGate{}
		code, body := postAck(t, newApp(t, api.Options{Bootstrap: &b, Nodes: gate}),
			"/worklet/retention/evict/node-4?confirm=node-4&"+
				url.Values{"op_id": {opID}}.Encode())
		if code != http.StatusBadRequest || body["error"] != string(httpjson.CodeOpIDInvalid) {
			t.Errorf("an eviction under an op_id with %s answered %d %v, want 400 "+
				"op_id_invalid", name, code, body)
		}
		if len(gate.asked) != 0 {
			t.Errorf("an eviction under an op_id with %s reached the gate", name)
		}
	}

	// THE CONTROL: a minted id at the cap, carrying punctuation from across
	// the visible range, is the caller's and goes through verbatim.
	good := minted + "." + strings.Repeat("a", 128-len(minted)-1-8) + "-_.:~!@9"
	if len(good) != 128 {
		t.Fatalf("the control is %d bytes, want exactly the cap", len(good))
	}
	b := closedPosture()
	gate := &fakeNodeGate{}
	code, body := postAck(t, newApp(t, api.Options{Bootstrap: &b, Nodes: gate}),
		"/worklet/retention/evict/node-4?confirm=node-4&"+
			url.Values{"op_id": {good}}.Encode())
	if code != http.StatusOK || len(gate.asked) != 1 || gate.asked[0].OpID != good {
		t.Fatalf("an eviction under a valid op_id answered %d %v and ran as %+v",
			code, body, gate.asked)
	}
}
