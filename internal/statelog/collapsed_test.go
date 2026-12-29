package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A LOST ACKNOWLEDGEMENT THE LEDGER RESOLVES IS COLLAPSED: the row it names may
// be an earlier copy's, whose decision this call never took.
//
// A retry on a node that is behind decides on stale rows while an earlier copy
// of the operation, decided elsewhere, lands first; the retry's append is
// refused, its answer lost, and the ledger places the operation at the earlier
// copy. Answered as this call's own decision, a key mint hands back the number
// its stale counter implied, filing two tasks under one key.
func TestAnAmbiguousPublishTheLedgerResolvesIsCollapsed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	subject := probeSubject("counter")
	prior, err := h.write(subject, statelog.NewOpID(time.Now(), "prior"), "one")
	if err != nil || prior.Outcome != statelog.OutcomeApplied {
		t.Fatalf("the prior write = (%+v, %v)", prior, err)
	}
	if prior.Collapsed {
		t.Fatal("an acknowledged append whose own position the ledger names " +
			"reported itself collapsed — that one IS this call's record")
	}

	op := statelog.NewOpID(time.Now(), "retry")
	// THE EARLIER COPY WINS THE RACE, after this call's snapshot decided and
	// before its append arrives; this node then applies it.
	var once sync.Once
	h.rows.mu.Lock()
	h.rows.afterSnapshot = func() {
		once.Do(func() {
			seq, _, err := h.log.Append(t.Context(), probePrefix+".object.counter",
				op, nil, signedByPeer(t, h, probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-b"},
					subject, statelog.ScopeSet{Paths: []string{subject.String()}},
					op, "the earlier copy's")))
			if err != nil {
				t.Errorf("land the earlier copy: %v", err)
				return
			}
			h.applier.mu.Lock()
			at := statelog.Position{Stream: probeStream, Generation: h.gen.Load(), Seq: seq}
			h.applier.ops[op] = statelog.OpEntry{
				Position: at, Subject: probePrefix + ".object.counter"}
			h.applier.committed = at
			h.applier.mu.Unlock()
		})
	}
	h.rows.mu.Unlock()
	// ...AND THIS CALL'S APPEND NEVER LANDS, its answer lost.
	h.appends.fail(errors.New("nats: timeout"), true)

	res, err := h.write(subject, op, "this call's")
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("the retry answered %q, want applied at the earlier copy", res.Outcome)
	}
	if !res.Collapsed {
		t.Error("the retry was answered from the ledger at a copy it cannot " +
			"prove is its own and does not say so — a caller computing its " +
			"answer inside the decision builds on one nothing published")
	}
}

// AN ACKNOWLEDGED APPEND WHOSE LEDGER ROW NAMES ANOTHER POSITION IS COLLAPSED
// too: the broker stored this call's record, but the operation applied at an
// earlier copy, and this node's applier skipped the second. Past the duplicate
// window the broker acknowledges a second copy of an additive write cleanly,
// so its duplicate flag (false) must not overwrite the ledger's resolution.
func TestAnAcknowledgedCopyTheLedgerPlacesElsewhereIsCollapsed(t *testing.T) {
	t.Parallel()
	h := newHarnessFor(t, shortWindowDomain{})
	h.applier.mu.Lock()
	h.applier.auto = false
	h.applier.mu.Unlock()
	subject := probeSubject("note")
	op := statelog.NewOpID(time.Now(), "note")

	var once sync.Once
	h.rows.mu.Lock()
	h.rows.afterSnapshot = func() {
		once.Do(func() {
			seq, _, err := h.log.Append(t.Context(), probePrefix+".object.note", op,
				nil, signedByPeer(t, h, probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-b"},
					subject, statelog.ScopeSet{Paths: []string{subject.String()}},
					op, "the earlier copy's")))
			if err != nil {
				t.Errorf("land the earlier copy: %v", err)
				return
			}
			// THIS NODE APPLIES THE EARLIER COPY, and will be past
			// whatever this call appends next.
			h.applier.mu.Lock()
			h.applier.ops[op] = statelog.OpEntry{
				Position: statelog.Position{
					Stream: probeStream, Generation: h.gen.Load(), Seq: seq},
				Subject: probePrefix + ".object.note",
			}
			h.applier.committed = statelog.Position{
				Stream: probeStream, Generation: h.gen.Load(), Seq: seq + 100}
			h.applier.mu.Unlock()
			// PAST THE BROKER'S DUPLICATE WINDOW, so this call's append
			// is acknowledged as a record of its own.
			time.Sleep(2 * shortWindow)
		})
	}
	h.rows.mu.Unlock()

	res, err := h.pub.Publish(t.Context(), statelog.Request{
		Subject: subject,
		Scope:   statelog.ScopeSet{Paths: []string{subject.String()}},
		OpID:    op,
		Pattern: statelog.PatternAdditive,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return statelog.Decision{Payload: probeRecord(stamp, subject,
				statelog.ScopeSet{Paths: []string{subject.String()}}, op, "this call's"), Version: 1}, nil
		},
	})
	if err != nil {
		t.Fatalf("the write: %v", err)
	}
	if res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("the write answered %q, want applied at the earlier copy", res.Outcome)
	}
	if !res.Collapsed {
		t.Errorf("the write was acknowledged at a position the ledger does not "+
			"name (%s) and does not say it collapsed onto another copy", res.Position)
	}
}

// WHOSE RECORD A LOST ANSWER LEFT IS TOLD BY WHAT IT SAYS. The append landed and its answer didn't, so the
// publish finds a record of its operation on the log: its own, which says what this call decided, or an earlier
// try's. Only the second is collapsed. Taken for collapsed, a question that nobody else has is run by nobody;
// taken for this call's, an earlier try's answers with a number the log doesn't hold.
//
// Mutations: call every record found collapsed, or none; leave out any one of the answers; call one that can't be
// read this call's.
func TestWhatALostAnswerLeftIsCollapsedOnlyWhereAnEarlierTryWroteIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		domain         statelog.Domain
		applies, swept bool
		want           statelog.Outcome
	}{
		"pending":                {domain: probeDomain{}, want: statelog.OutcomePending},
		"pending, no ledger":     {domain: ledgerless{}, want: statelog.OutcomePending},
		"applied, no ledger":     {domain: ledgerless{}, applies: true, want: statelog.OutcomeApplied},
		"applied, by a ledger":   {domain: probeDomain{}, applies: true, want: statelog.OutcomeApplied},
		"applied, its row swept": {domain: probeDomain{}, applies: true, swept: true, want: statelog.OutcomeApplied},
	} {
		for _, earlier := range []bool{false, true} {
			whose := map[bool]string{false: "its own", true: "an earlier try's"}[earlier]
			t.Run(name+"/"+whose, func(t *testing.T) {
				t.Parallel()
				h := newHarnessFor(t, tc.domain)
				h.applier.mu.Lock()
				h.applier.auto = tc.applies
				h.applier.mu.Unlock()
				subject, op := probeSubject("a"), statelog.NewOpID(time.Now(), "write-a")
				h.appends.fail(errors.New("no response from stream"), earlier)
				if tc.swept {
					h.appends.beforeLastSeq = func() { h.sweep(time.Now().Add(time.Hour)) }
				}
				if earlier {
					h.appends.before = func() { h.lands(subject, op, "the earlier try's") }
				}
				res, err := h.write(subject, op, "this call's")
				if err != nil || res.Outcome != tc.want || res.Collapsed != earlier {
					t.Errorf("the write = %+v, %v, want it %s and collapsed %v", res, err, tc.want, earlier)
				}
			})
		}
	}
	t.Run("its own first round's, landing after the probe", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		subject, op, rounds := probeSubject("a"), statelog.NewOpID(time.Now(), "write-a"), 0
		h.appends.fail(errors.New("no response from stream"), true)
		h.rows.mu.Lock()
		h.rows.afterSnapshot = func() {
			if rounds++; rounds == 2 {
				// AS THE SECOND APPEND LEAVES: any earlier, and the publisher finds it on the log and never appends.
				h.appends.before = func() {
					h.lands(subject, op, "this call's")
					h.appends.inner = callsItADuplicate{h.appends.inner, h.applier.Committed().Seq}
				}
			}
		}
		h.rows.mu.Unlock()
		res, err := h.write(subject, op, "this call's")
		if err != nil || h.appends.appends.Load() != 2 || res.Rounds != 2 || res.Outcome != statelog.OutcomeApplied || !res.Collapsed {
			t.Errorf("the write = %+v, %v after %d appends, want it applied by the second and collapsed, since the "+
				"broker calls it a duplicate", res, err, h.appends.appends.Load())
		}
	})
	t.Run("one that can't be read", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.appends.fail(errors.New("no response from stream"), false)
		h.records.fail(errors.New("nats: timeout"))
		res, err := h.write(probeSubject("a"), statelog.NewOpID(time.Now(), "write-a"), "this call's")
		if err != nil || res.Outcome != statelog.OutcomeApplied || !res.Collapsed {
			t.Errorf("the write = %+v, %v, want it applied, and collapsed since nobody can tell whose it is", res, err)
		}
	})
}

// lands puts an earlier try of op by this node on the log, and in its rows where they follow.
func (h *harness) lands(subject statelog.Subject, op, body string) {
	h.t.Helper()
	on := probePrefix + ".object." + subject.ID
	seq, _, err := h.log.Append(h.t.Context(), on, op, nil, signedByPeer(h.t, h,
		probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-a"}, subject,
			statelog.ScopeSet{Paths: []string{subject.String()}}, op, body)))
	if err != nil {
		h.t.Errorf("land the earlier try: %v", err)
		return
	}
	h.applier.landed(op, on, statelog.Position{Stream: probeStream, Generation: h.gen.Load(), Seq: seq})
}

// callsItADuplicate is a log whose broker answers an append with the record it holds of that operation at seq, whatever the
// append expected, as the leader of a replicated stream does. One that runs alone checks the expectation first.
type callsItADuplicate struct {
	statelog.Appender
	seq uint64
}

func (d callsItADuplicate) Append(context.Context, string, string, *uint64, []byte) (uint64, bool, error) {
	return d.seq, true, nil
}
