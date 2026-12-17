package browserapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
)

// typed is a text event of words, as a person's panel sends what they typed.
func typed(words string) map[string]any {
	return map[string]any{"kind": "text", "text": words, "source": "typed"}
}

// act sends `as`'s batch seq of events under the tenure at epoch, answering
// its status, its header and its body.
func (s *surface) act(t *testing.T, as iam.Principal, turn, launch, take uuid.UUID, epoch, seq int64,
	events ...map[string]any) (int, http.Header, map[string]any) {

	t.Helper()
	return s.answerAt(t, as, http.MethodPost, turn.String(), "input", map[string]any{"launch_id": launch,
		"take": take, "epoch": epoch, "seq": seq, "boot": boot, "events": events})
}

// heardAs is a holder at node-b answering result, what the box played p.
func heardAs(result control.InputResult, p control.Played) control.InputHeard {
	return control.InputHeard{Holder: "node-b:incarnation", Node: "node-b", Answered: true, Result: result,
		Why: "as the case has it", Played: p}
}

// EACH HOLDER ANSWER IS ANSWERED AS THE CONTRACT SAYS: the package doc's
// "Acting in it", row by row, over a holder answering each result: what the
// box played is 200, a refusal of the tenure or the browser 409 naming why,
// too fast 429 at the bucket's wait of at least a second, and 503 where
// nothing can be said yet, an unknown outcome naming the batch where the
// holder may have queued it, a second on for a box's record or room, and two
// at the holder's pace where nothing was queued.
//
// Mutation: map busy to an unknown outcome.
func TestEachHolderAnswerIsAnsweredAsTheContractSays(t *testing.T) {
	t.Parallel()
	at, unknownField := 1, 0
	for _, c := range []struct {
		name   string
		heard  control.InputHeard
		end    coord.BrowserControlEnd
		status int
		after  string
		want   map[string]any
	}{
		{"applied", heardAs(control.InputApplied, control.Played{Applied: 2}), "", http.StatusOK, "",
			map[string]any{"result": "applied", "applied": 2.0, "copied_cut": false}},
		{"refused, past a copy cut", heardAs(control.InputRefused, control.Played{Applied: 1, Index: &at,
			Reason: browser.RefusedSensitiveField, Copied: "Ada <Lovelace>", CopiedCut: true}), "", http.StatusOK,
			"", map[string]any{"result": "refused", "applied": 1.0, "index": 1.0, "reason": "sensitive_field",
				"copied": "Ada <Lovelace>", "copied_cut": true}},
		{"refused at an unknown field", heardAs(control.InputRefused, control.Played{Index: &unknownField,
			Reason: browser.RefusedUnknownField, Field: "f3"}), "", http.StatusOK, "",
			map[string]any{"result": "refused", "applied": 0.0, "index": 0.0, "reason": "unknown_field",
				"field": "f3", "copied_cut": false}},
		{"a text refused part way", heardAs(control.InputRefused, control.Played{Index: &unknownField,
			Reason: browser.RefusedSensitiveField, Typed: 3}), "", http.StatusOK, "",
			map[string]any{"result": "refused", "applied": 0.0, "index": 0.0, "reason": "sensitive_field",
				"typed": 3.0, "copied_cut": false}},
		{"control_not_held, the tenure live", heardAs(control.InputControlNotHeld, control.Played{}), "",
			http.StatusConflict, "", map[string]any{"error": "control_not_held", "ended_by": ""}},
		{"control_not_held, the tenure released", heardAs(control.InputControlNotHeld, control.Played{}),
			coord.ControlReleased, http.StatusConflict, "",
			map[string]any{"error": "control_not_held", "ended_by": "released"}},
		{"control_arming", heardAs(control.InputArming, control.Played{}), "", http.StatusConflict, "",
			map[string]any{"error": "control_arming"}},
		{"out_of_order", heardAs(control.InputOutOfOrder, control.Played{Expected: 4}), "", http.StatusConflict,
			"", map[string]any{"error": "out_of_order", "expected": 4.0}},
		{"not_running", heardAs(control.InputNotRunning, control.Played{}), "", http.StatusConflict, "",
			map[string]any{"error": "not_running", "status": ""}},
		{"control_unavailable", heardAs(control.InputControlUnavailable, control.Played{}), "",
			http.StatusConflict, "", map[string]any{"error": "control_unavailable", "why": "box", "play": "batch"}},
		{"too_fast", func() control.InputHeard {
			h := heardAs(control.InputTooFast, control.Played{})
			h.RetryAfter = 300 * time.Millisecond
			return h
		}(), "", http.StatusTooManyRequests, "1", map[string]any{"error": "too_fast"}},
		{"pending", heardAs(control.InputPending, control.Played{}), "", http.StatusServiceUnavailable, "1",
			map[string]any{"error": "unavailable", "outcome": "unknown", "epoch": 1.0, "seq": 7.0}},
		{"the holder silent", control.InputHeard{Holder: "node-b:incarnation", Node: "node-b"}, "",
			http.StatusServiceUnavailable, "1",
			map[string]any{"error": "unavailable", "outcome": "unknown", "epoch": 1.0, "seq": 7.0}},
		{"busy", heardAs(control.InputBusy, control.Played{}), "", http.StatusServiceUnavailable, "1",
			map[string]any{"error": "unavailable"}},
		{"unavailable", heardAs(control.InputUnavailable, control.Played{}), "", http.StatusServiceUnavailable,
			"2", map[string]any{"error": "unavailable"}},
		{"undeclared, at an older holder", heardAs(control.InputUndeclared, control.Played{}), "",
			http.StatusServiceUnavailable, "2", map[string]any{"error": "unavailable"}},
		{"moved past the wait", heardAs(control.InputMoved, control.Played{}), "", http.StatusServiceUnavailable,
			"2", map[string]any{"error": "unavailable"}},
		{"invalid", heardAs(control.InputInvalid, control.Played{}), "", http.StatusServiceUnavailable, "2",
			map[string]any{"error": "unavailable"}},
		{"nobody holding the seat", control.InputHeard{}, "", http.StatusServiceUnavailable, "2",
			map[string]any{"error": "unavailable"}},
	} {
		s := newSurface(t, &watches{})
		turn, launch, take, epoch := s.taken(t)
		owner := s.owner(t, launch)
		s.holder.answering(func(ctx context.Context, h *holder, in control.Input) control.InputHeard {
			if c.end != "" {
				if _, _, err := h.controls.Backend.EndBrowserControl(ctx, in.Launch, in.Owner, in.Epoch,
					c.end); err != nil {
					panic(err)
				}
			}
			return c.heard
		})
		status, header, body := s.act(t, ana, turn, launch, take, epoch, 7, typed("hello"))
		delete(body, "message")
		if status != c.status || header.Get("Retry-After") != c.after || !reflect.DeepEqual(body, c.want) {
			t.Errorf("%s: answered %d, Retry-After %q, %v; want %d, %q, %v", c.name, status,
				header.Get("Retry-After"), body, c.status, c.after, c.want)
		}
		if asked := s.holder.questions(); len(asked) != 1 || asked[0].Owner != owner || asked[0].Batch == nil {
			t.Errorf("%s: the holder was asked %+v, want ana's batch once", c.name, asked)
		}
	}
}

// A BATCH HANDS ITS PANEL'S FIGURES ON TO THE SEAT'S HOLDER: the latency
// samples a batch carries, how fast the tenure's earlier batches showed on the
// person's panel, reach the holder beside the batch, as read, for the hold's
// trace.
//
// Mutation: ask the holder without the samples.
func TestABatchHandsItsPanelsFiguresOnToTheSeatsHolder(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	samples := []browser.LatencySample{{Seq: 1, KeyToPaintMS: 140}, {Seq: 2, KeyToPaintMS: 95}}
	status, _, body := s.answerAt(t, ana, http.MethodPost, turn.String(), "input", map[string]any{
		"launch_id": launch, "take": take, "epoch": epoch, "seq": 3, "boot": boot,
		"events": []map[string]any{typed("hello")}, "latency": samples})
	if status != http.StatusOK {
		t.Fatalf("a batch with its panel's figures answered %d %v, want 200", status, body)
	}
	if asked := s.holder.questions(); len(asked) != 1 || !reflect.DeepEqual(asked[0].Latency, samples) {
		t.Errorf("the holder was asked %+v, want the batch with the samples %+v", asked, samples)
	}
}

// owner is the owner of launch's live tenure as the store holds it.
func (s *surface) owner(t *testing.T, launch uuid.UUID) coord.BrowserControlOwner {
	t.Helper()
	c, _ := s.tenure(t, launch)
	held, live := c.Held()
	if !live {
		t.Fatalf("the store holds no live tenure of %s: %+v", launch, c)
	}
	return held.Owner
}

// A BATCH WHOSE OUTCOME IS UNKNOWN IS ANSWERED SO, AND ITS RETRY ONCE. A
// holder that queued a batch whose outcome is not in yet answers pending: 503
// with outcome unknown, naming the batch by its tenure and seq, never an
// operation id, since a batch is named by those and the route reads no
// Idempotency-Key, and Retry-After 1. The batch sent again under its seq
// reaches the holder as it was, and is answered what the box recorded, the
// box having played it once.
//
// Mutation: mint an operation id.
func TestABatchWhoseOutcomeIsUnknownIsAnsweredSoAndItsRetryOnce(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	played := map[int64]int{}
	s.holder.answering(func(_ context.Context, _ *holder, in control.Input) control.InputHeard {
		played[in.Batch.Seq]++
		if played[in.Batch.Seq] == 1 {
			return heardAs(control.InputPending, control.Played{})
		}
		return heardAs(control.InputApplied, control.Played{Applied: len(in.Batch.Events)})
	})
	status, header, body := s.act(t, ana, turn, launch, take, epoch, 3, typed("hello"), typed(" world"))
	if _, named := body["op_id"]; status != http.StatusServiceUnavailable || body["outcome"] != "unknown" ||
		named || body["epoch"] != float64(epoch) || body["seq"] != 3.0 || header.Get("Retry-After") != "1" {
		t.Fatalf("a batch whose outcome is not in answered %d, Retry-After %q, %v; want 503, 1, outcome "+
			"unknown naming epoch %d and seq 3, no op_id", status, header.Get("Retry-After"), body, epoch)
	}
	status, _, body = s.act(t, ana, turn, launch, take, epoch, 3, typed("hello"), typed(" world"))
	if status != http.StatusOK || body["result"] != "applied" || body["applied"] != 2.0 {
		t.Errorf("the batch sent again answered %d %v, want its outcome, applied whole", status, body)
	}
	asked := s.holder.questions()
	if len(asked) != 2 || !reflect.DeepEqual(asked[0].Batch, asked[1].Batch) || asked[1].Batch.Seq != 3 {
		t.Errorf("the holder was asked %+v, want the batch twice as it was sent", asked)
	}
}

// A BATCH PAST ITS BOUNDS IS REFUSED NAMING THE EVENT, NOT ITS WORDS. A body
// not declared JSON is 415; one past browser.MaxBatchBytes 413; every other
// fault 400 invalid_body naming the event at fault, where there is one, and
// why: an undeclared member keys; no JSON object, or a value its member cannot
// hold, body; a job or take left out, missing; an epoch below 1, bounds; and
// each of browser.CheckBatch's faults as it names them. No answer carries a
// byte of the body, which a decoder's message would quote; a session
// exchanged from a Tier A token is 403 whatever its size, its body unread.
// None reads a run's record or asks the holder.
//
// Mutations, each red: echo the decoder's error; read the body before
// iam.SignedInPerson.
func TestABatchPastItsBoundsIsRefusedNamingTheEventNotItsWords(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	const marker = "M4RK3R-of-the-persons-words"
	whole := func(events ...map[string]any) map[string]any {
		return map[string]any{"launch_id": launch, "take": take, "epoch": epoch, "seq": 1, "boot": boot,
			"events": events}
	}
	with := func(body map[string]any, key string, value any) map[string]any {
		b := maps.Clone(body)
		b[key] = value
		return b
	}
	raw := func(body any) sent {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return sent{"application/json", b}
	}
	events := []map[string]any{typed("one"), typed("two"), typed("three")}
	marked := maps.Clone(typed(marker))
	marked["marker"] = marker
	sixtyFive := make([]map[string]any, browser.MaxBatchEvents+1)
	for i := range sixtyFive {
		sixtyFive[i] = typed("x")
	}
	for _, c := range []struct {
		name   string
		body   any
		status int
		want   map[string]any
	}{
		{"a body not declared JSON", sent{"text/plain", raw(whole(events...)).body},
			http.StatusUnsupportedMediaType, map[string]any{"error": "unsupported_media_type",
				"detail": "The body must be declared Content-Type: application/json."}},
		{"a body past its bound", raw(whole(typed(strings.Repeat(marker, browser.MaxBatchBytes/len(marker))))),
			http.StatusRequestEntityTooLarge, map[string]any{"error": "body_too_large"}},
		{"a member undeclared in event 3", raw(whole(append(events, marked)...)), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "index": 3.0, "why": "keys"}},
		{"a member undeclared outside every event", raw(with(whole(events...), marker, marker)),
			http.StatusBadRequest, map[string]any{"error": "invalid_body", "why": "keys"}},
		{"no JSON object", sent{"application/json", []byte(`["` + marker + `"]`)}, http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "body"}},
		{"a job its member cannot hold", raw(with(whole(events...), "launch_id", marker)), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "body"}},
		{"no take", raw(with(whole(events...), "take", nil)), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "missing"}},
		{"an epoch of 0", raw(with(whole(events...), "epoch", 0)), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "bounds"}},
		{"no boot", raw(with(whole(events...), "boot", "")), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "missing"}},
		{"65 events", raw(whole(sixtyFive...)), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "count"}},
		{"text holding a control in event 2", raw(whole(typed("one"), typed("two"), typed(marker+"\x07"))),
			http.StatusBadRequest, map[string]any{"error": "invalid_body", "index": 2.0, "why": "value"}},
		{"an event of a kind this build does not read", raw(whole(typed("one"),
			map[string]any{"kind": marker})), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "index": 1.0, "why": "kind"}},
		{"a latency sample of the batch itself", raw(with(whole(events...), "latency",
			[]map[string]any{{"seq": 1, "key_to_paint_ms": 140}})), http.StatusBadRequest,
			map[string]any{"error": "invalid_body", "why": "latency"}},
	} {
		reads := s.runs.reads.Load()
		status, _, body := s.answerAt(t, ana, http.MethodPost, turn.String(), "input", c.body)
		said, _ := json.Marshal(body)
		delete(body, "message")
		if status != c.status || !reflect.DeepEqual(body, c.want) || s.runs.reads.Load() != reads {
			t.Errorf("%s: answered %d %v, read %d records; want %d %v, none read", c.name, status, body,
				s.runs.reads.Load()-reads, c.status, c.want)
		}
		if strings.Contains(string(said), "M4RK3R") {
			t.Errorf("%s: the answer %s carries the body's words", c.name, said)
		}
	}
	exchanged := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Login: iam.TokenLogin("ci"), Seat: "ana",
		Stage: iam.StageActive, Via: iam.SessionName(uuid.NewString())}
	if status, _, body := s.answerAt(t, exchanged, http.MethodPost, turn.String(), "input",
		raw(whole(typed(strings.Repeat("x", 20<<10))))); status != http.StatusForbidden ||
		body["error"] != "forbidden" {
		t.Errorf("a session exchanged from a Tier A token sending 20 KiB answered %d %v, want 403 forbidden, "+
			"its body never read", status, body)
	}
	if asked := s.holder.questions(); len(asked) != 0 {
		t.Errorf("a batch the route could not read reached the seat's holder: %+v", asked)
	}
}

// EVERY BATCH DECIDES THE VERB AGAIN, AND A REFUSAL REVOKES. A batch is
// decided on the run's seat as a renewal is, so a person whose lead the
// company took away between two batches is refused at the second: 403, their
// tenure ended `revoked` and recorded so, and nothing asked of the seat's
// holder; their next batch, their lead given back, is told the tenure ended.
//
// Mutation: keep the decision with the seat.
func TestEveryBatchDecidesTheVerbAgainAndARefusalRevokes(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	if status, _, body := s.act(t, ana, turn, launch, take, epoch, 1, typed("hello")); status != http.StatusOK ||
		body["result"] != "applied" {
		t.Fatalf("the first batch answered %d %v, want it applied", status, body)
	}
	s.chart.lead("ana", "ops")
	if status, _, body := s.act(t, ana, turn, launch, take, epoch, 2, typed("world")); status !=
		http.StatusForbidden || len(s.holder.questions()) != 1 {
		t.Errorf("a batch by a person who no longer leads the seat answered %d %v and asked the holder %d "+
			"times, want 403 and the holder asked only for the first", status, body, len(s.holder.questions()))
	}
	if c, _ := s.tenure(t, launch); c.Current == nil || c.Current.EndedBy != coord.ControlRevoked {
		t.Errorf("the refused batch left %+v, want the tenure revoked", c.Current)
	}
	if rows := s.audit.gestured(); len(rows) != 2 || rows[1].Phase != types.ControlPhaseRevoked {
		t.Errorf("the gestures were recorded %+v, want the take and its revocation", rows)
	}
	s.chart.lead("ana", "swe")
	status, _, body := s.act(t, ana, turn, launch, take, epoch, 2, typed("world"))
	if status != http.StatusConflict || body["error"] != "control_not_held" || body["ended_by"] != "revoked" {
		t.Errorf("a batch under the revoked tenure answered %d %v, want control_not_held, revoked", status, body)
	}
}

// A CALLER WHO LEADS NOBODY IS REFUSED A BATCH AS A TAKE. A batch is decided
// first on the run as named, as a take is, so a person who leads no seat is
// answered 403, as their take is, on a run that is gone as on one that runs:
// before the run's record is read, with no end asked of the store and nothing
// of the seat's holder.
//
// Mutation: decide a batch on the run's seat alone.
func TestACallerWhoLeadsNobodyIsRefusedABatchAsATake(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	s.chart.lead("bo", "")
	running, launch := s.run("swe")
	for _, c := range []struct {
		what string
		turn uuid.UUID
	}{{"a run that is gone", uuid.New()}, {"a run that runs", running}} {
		reads, ends := s.runs.reads.Load(), s.controls.ends.Load()
		take := uuid.New()
		took, _ := s.take(t, bo, c.turn, launch, take)
		status, _, body := s.act(t, bo, c.turn, launch, take, 1, 1, typed("hello"))
		if took != http.StatusForbidden || status != http.StatusForbidden {
			t.Errorf("%s: bo, who leads nobody, was answered %d for a take and %d %v for a batch, want 403 for "+
				"both", c.what, took, status, body)
		}
		if read, ended := s.runs.reads.Load()-reads, s.controls.ends.Load()-ends; read != 0 || ended != 0 {
			t.Errorf("%s: bo's take and batch read %d records and asked the store %d ends, want none", c.what,
				read, ended)
		}
	}
	if asked := s.holder.questions(); len(asked) != 0 {
		t.Errorf("bo's batches reached the seat's holder: %+v", asked)
	}
}

// THE RUN'S SEAT IS READ ONCE AND NEVER CACHED UNVERIFIED. A tenure this node
// did not take, its run's seat not kept, reads the run's record at its first
// batch and at none after; an anchor that names no seat anybody vouches for
// is 503 with no Retry-After and read again at every batch, as a record gone
// is 409 not_running; and 1,024 turns taken since send the oldest out, its
// next batch reading its record once more.
//
// Mutation: cache an unverified anchor.
func TestTheRunsSeatIsReadOnceAndNeverCachedUnverified(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	tenure := func(turn, launch uuid.UUID) (take uuid.UUID, epoch int64) {
		take = uuid.New()
		c, _, err := s.controls.Backend.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
			Turn: turn, Seat: uuid.MustParse(s.anchor(turn).Agent), Owner: coord.BrowserControlOwner{Person: ana.ID,
				Credential: s.credential(t), Take: take}, Holder: coord.BrowserControlHolder{Seat: "ana"}},
			coord.BrowserControlTTL)
		if err != nil || c.Current == nil {
			t.Fatalf("take the tenure on the store: %v", err)
		}
		return take, c.Current.Epoch
	}
	// batches sends three batches under the tenure, each to answer status,
	// and the three to read reads records.
	batches := func(what string, turn, launch, take uuid.UUID, epoch int64, status int, reads int64) {
		t.Helper()
		before := s.runs.reads.Load()
		for seq := range int64(3) {
			got, header, body := s.act(t, ana, turn, launch, take, epoch, seq+1, typed("hello"))
			if got != status {
				t.Errorf("%s: batch %d answered %d %v, want %d", what, seq+1, got, body, status)
			}
			if got == http.StatusServiceUnavailable && header.Get("Retry-After") != "" {
				t.Errorf("%s: batch %d answered Retry-After %q, want none: no wait opens it", what, seq+1,
					header.Get("Retry-After"))
			}
		}
		if read := s.runs.reads.Load() - before; read != reads {
			t.Errorf("%s: three batches read %d records, want %d", what, read, reads)
		}
	}
	turn, launch := s.run("swe")
	take, epoch := tenure(turn, launch)
	batches("a run whose seat is not kept", turn, launch, take, epoch, http.StatusOK, 1)
	unsealed, job := s.run("swe")
	unsealedTake, unsealedEpoch := tenure(unsealed, job)
	s.controls.mu.Lock()
	delete(s.controls.anchors, unsealed.String())
	s.controls.mu.Unlock()
	batches("an anchor that does not verify", unsealed, job, unsealedTake, unsealedEpoch,
		http.StatusServiceUnavailable, 3)
	gone, goneJob := s.run("swe")
	goneTake, goneEpoch := tenure(gone, goneJob)
	s.runs.mu.Lock()
	delete(s.runs.by, gone.String())
	s.runs.mu.Unlock()
	batches("a record gone", gone, goneJob, goneTake, goneEpoch, http.StatusConflict, 3)
	for range 1024 {
		other, job := s.run("swe")
		if status, body := s.take(t, ana, other, job, uuid.New()); status != http.StatusAccepted {
			t.Fatalf("a take answered %d %v", status, body)
		}
	}
	batches("the turn 1,024 others sent out", turn, launch, take, epoch, http.StatusOK, 1)
}

// anchor is turn's sealed anchor as the case wrote it.
func (s *surface) anchor(turn uuid.UUID) builtin.RunSeat {
	s.controls.mu.Lock()
	defer s.controls.mu.Unlock()
	return s.controls.anchors[turn.String()]
}

// credential is ana's session as a tenure's owner names it, read off a take.
func (s *surface) credential(t *testing.T) string {
	t.Helper()
	_, launch, _, _ := s.taken(t)
	return s.owner(t, launch).Credential
}

// ONLY A PERSON SIGNED IN THROUGH THEIR OWN BROWSER PLAYS INPUT. The router
// refuses a machine token and a Tier A token acting as itself token_refused,
// an agent seat as a seat, and the assistant, under an approved request's
// grant too, in the person's own words; the handler refuses a Tier A token
// bound to a person and a session exchanged from one 403 forbidden, saying
// why. Ana's own session reaches the seat's holder with the run's seat as its
// sealed anchor names it, the path's turn, the body's job and her tenure, and
// the batch as she sent it.
//
// Mutation: skip iam.SignedInPerson, and the bound token and its session
// reach the holder.
func TestOnlyAPersonSignedInThroughTheirOwnBrowserPlaysInput(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	bound := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Login: iam.TokenLogin("ci"), Seat: "ana",
		Stage: iam.StageActive}
	exchanged := bound
	exchanged.Via = iam.SessionName(uuid.NewString())
	approved := ana
	approved.Via, approved.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), iam.AssistScopeExec
	for _, c := range []struct {
		name   string
		as     iam.Principal
		reason authz.Reason
		detail string
	}{
		{"a machine token", token(ana), authz.ReasonTokenRefused, ""},
		{"a Tier A token acting as itself", iam.Principal{ID: uuid.New(), Kind: iam.KindMachine,
			Login: iam.TokenLogin("ci"), Stage: iam.StageActive}, authz.ReasonTokenRefused, ""},
		{"an agent seat", agent, authz.ReasonSeatRefused, ""},
		{"the assistant under an approved request's grant", approved, authz.ReasonAssistRefused,
			authz.AssistNeverSentence(authz.ActionBrowserControl)},
		{"a Tier A token bound to a person", bound, "", "the request acts through no browser session"},
		{"a session exchanged from a Tier A token", exchanged, "", "the session was exchanged from a Tier A token"},
	} {
		status, _, body := s.act(t, c.as, turn, launch, take, epoch, 1, typed("hello"))
		detail, _ := body["detail"].(string)
		switch {
		case status != http.StatusForbidden:
			t.Errorf("%s: answered %d %v, want 403", c.name, status, body)
		case c.reason != "" && body["reason"] != string(c.reason):
			t.Errorf("%s: refused %v, want the reason %s", c.name, body, c.reason)
		case c.reason == "" && (body["error"] != "forbidden" || !strings.Contains(detail, c.detail)):
			t.Errorf("%s: refused %v, want forbidden saying %q", c.name, body, c.detail)
		case c.reason == authz.ReasonAssistRefused && detail != c.detail:
			t.Errorf("%s: refused %v, want the person's sentence %q", c.name, body, c.detail)
		}
	}
	if asked := s.holder.questions(); len(asked) != 0 {
		t.Fatalf("a refused caller's batch reached the seat's holder: %+v", asked)
	}
	if status, _, body := s.act(t, ana, turn, launch, take, epoch, 1, typed("hello"),
		typed("world")); status != http.StatusOK {
		t.Fatalf("ana's own session answered %d %v, want 200", status, body)
	}
	want := control.Input{Seat: uuid.MustParse(s.anchor(turn).Agent), Turn: turn.String(), Launch: launch,
		Owner: s.owner(t, launch), Epoch: epoch, Batch: &browser.Batch{Seq: 1, Boot: boot, Events: []browser.Event{
			{Kind: browser.EventText, Text: "hello", Source: browser.SourceTyped},
			{Kind: browser.EventText, Text: "world", Source: browser.SourceTyped}}}}
	if asked := s.holder.questions(); len(asked) != 1 || !reflect.DeepEqual(asked[0], want) {
		t.Errorf("the seat's holder was asked %+v, want %+v", asked, want)
	}
}

// NOTHING A PERSON TYPES REACHES THE ROUTE'S LOG. Batches whose text, prompt
// answer and option value carry a marker, answered each way a holder answers
// one, the copy it hands back marked too, then refused at each fault that
// could quote a value, and one whose verb is refused, revoking the tenure:
// with every line logged at debug, no line, nothing audited and no refusal
// holds the marker. The engine's TestNothingAPersonTypesReachesALogOrAnEvent
// follows the batch past the route.
//
// Not parallel: it captures the process's logger. Mutations, each red: log
// the batch read; log what the holder said the box played.
func TestNothingAPersonTypesReachesTheRoutesLog(t *testing.T) {
	logs := &logged{}
	logging.Configure(slog.LevelDebug, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	mark := "M4RK3R-" + uuid.NewString()[:8]
	marked := []map[string]any{typed(mark), {"kind": "dialog", "dialog": "d1", "action": "accept", "text": mark},
		{"kind": "select", "select": "s1", "value": mark}, {"kind": "copy"}}
	var said []string
	saying := func(status int, body map[string]any) {
		raw, _ := json.Marshal(body)
		if status != http.StatusOK {
			said = append(said, string(raw))
		} else if !strings.Contains(string(raw), mark) {
			t.Errorf("a batch the box played answered %s, want the copy it read", raw)
		}
	}
	seq := int64(0)
	for _, result := range []control.InputResult{control.InputApplied, control.InputRefused, control.InputPending,
		control.InputOutOfOrder, control.InputArming, control.InputNotRunning, control.InputControlUnavailable,
		control.InputTooFast, control.InputBusy, control.InputUnavailable, control.InputUndeclared,
		control.InputMoved, control.InputInvalid, control.InputControlNotHeld} {
		s.holder.answering(func(context.Context, *holder, control.Input) control.InputHeard {
			at := 3
			p := control.Played{Applied: 3, Copied: mark}
			if result == control.InputRefused {
				p.Index, p.Reason = &at, browser.RefusedSensitiveField
			}
			return heardAs(result, p)
		})
		seq++
		status, _, body := s.act(t, ana, turn, launch, take, epoch, seq, marked...)
		saying(status, body)
	}
	for _, body := range []map[string]any{
		{"launch_id": launch, "take": take, "epoch": epoch, "seq": seq + 1, "boot": boot,
			"events": []map[string]any{{"kind": "text", "text": "x", "source": "typed", "note": mark}}},
		{"launch_id": mark, "take": take, "epoch": epoch, "seq": seq + 1, "boot": boot, "events": marked},
		{"launch_id": launch, "take": take, "epoch": epoch, "seq": seq + 1, "boot": boot,
			"events": []map[string]any{typed(mark + "\x07")}},
	} {
		status, _, answer := s.answerAt(t, ana, http.MethodPost, turn.String(), "input", body)
		saying(status, answer)
	}
	s.chart.lead("ana", "ops")
	status, _, body := s.act(t, ana, turn, launch, take, epoch, seq+1, marked...)
	if status != http.StatusForbidden {
		t.Errorf("a batch whose verb is refused answered %d %v, want 403", status, body)
	}
	saying(status, body)
	audited, _ := json.Marshal(s.audit.gestured())
	written := logs.String()
	for _, msg := range []string{"executor_browser_input_unavailable", "executor_browser_input_invalid"} {
		if !strings.Contains(written, `"msg":"`+msg+`"`) {
			t.Errorf("no line said %s, so the capture missed the route's lines", msg)
		}
	}
	for _, w := range append(said, written, string(audited)) {
		if strings.Contains(w, mark) {
			t.Errorf("the person's words were written: %s", w)
		}
	}
}

// logged is every line the process's logger writes while a case captures it.
type logged struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
