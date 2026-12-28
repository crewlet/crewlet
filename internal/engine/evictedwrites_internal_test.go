package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// AN EVICTED NODE'S OWN WRITES, MADE THROUGH ITS REAL WRITERS, ARE DROPPED BY
// THE APPLIER — on every identity-claiming log, on real streams. The eviction
// gate (clause (iii) of the floor theorem) reads only the log's order and the
// writer each record names, so the writes go through the production writers,
// never hand-built records that fill the writer in for them.
//
// The evictions land first, as a peer would publish them, while this node's
// appliers are halted (a node that has not noticed its own eviction); its
// writes land above them, and the appliers, once running, must drop them.
// Every log claiming identity is read off the running set, and one with no row
// in evictedWriters fails the case, so a new log is held to the gate the day
// it is added.
func TestAnEvictedNodesRealWritesAreDroppedByTheApplier(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	s := e.core.Load().log
	self := s.nodeID
	// THE HEARTBEAT IS WATCHED RATHER THAN OBEYED: halted appliers look
	// like a node below the log, and an adoption would race the writes.
	s.rejoinMu.Lock()
	s.rejoin = func(context.Context) error { return nil }
	s.rejoinMu.Unlock()

	var logs []*runningLog
	for _, running := range s.running() {
		if !running.domain.ClaimsIdentity() {
			continue
		}
		if _, written := evictedWriters[running.domain.Name()]; !written {
			t.Fatalf("%s claims identity and this case holds no write for it, so its "+
				"eviction gate is certified by nothing: add its row to evictedWriters",
				running.domain.Name())
		}
		logs = append(logs, running)
	}

	// THE CONTROL: the same writes, made before any eviction, apply; without
	// it a harness that applied nothing of this node's would pass.
	for _, running := range logs {
		w := evictedWriters[running.domain.Name()]
		if _, _, err := w.write(t.Context(), t, e, "before"); err != nil {
			t.Fatalf("the control write on %s: %v", running.domain.Name(), err)
		}
	}
	for _, running := range logs {
		waitApplied(t, running)
		if w := evictedWriters[running.domain.Name()]; !w.applied(t, back, "before") {
			t.Fatalf("the control write on %s left nothing in the estate",
				running.domain.Name())
		}
	}

	// THE NODE STOPS APPLYING, and the fleet evicts it on every log.
	s.haltAppliers()
	for _, running := range logs {
		w := evictedWriters[running.domain.Name()]
		appendRecord(t, running, w.evictionSubject(self), w.eviction(t, self))
	}

	// ITS OWN WRITES, THROUGH ITS REAL WRITERS: its fence reads its own
	// applied rows, which lack the eviction, so every one lands. With the
	// appliers halted none resolves, so a writer that reports an outcome
	// answers pending, after [haltedWriteBudget]. A NODE GATE IS ASKED OF
	// THE LOG, which holds the eviction: it is told its record is dropped.
	halted := statelog.WithResolveBudget(t.Context(), haltedWriteBudget)
	landed := map[string]statelog.Position{}
	for _, running := range logs {
		name := running.domain.Name()
		at, outcome, err := evictedWriters[name].write(halted, t, e, "evicted")
		if evictedWriters[name].gate {
			var refusal *statelog.Unavailable
			if !errors.As(err, &refusal) || refusal.Reason != statelog.ReasonEvicted ||
				!refusal.Dropped || refusal.CopyWriter != "" {
				t.Fatalf("the evicted node's %s gate answered %q (err %v), want its own "+
					"record refused as evicted, and landed", name, outcome, err)
			}
			at, outcome, err = refusal.Position, statelog.OutcomePending, nil
		}
		if err != nil || (outcome != "" && outcome != statelog.OutcomePending) {
			t.Fatalf("the evicted node's %s write answered %q (err %v), want "+
				"pending — it has to LAND for the gate to have anything to drop",
				name, outcome, err)
		}
		landed[name] = at
		// THE RECORD NAMES THIS NODE — the one fact the gate reads.
		requireWriter(t, running, at.Seq, self)
	}

	relaunch(t, s)
	for _, running := range logs {
		name := running.domain.Name()
		w := evictedWriters[name]
		waitApplied(t, running)

		// THE EVICTION APPLIED, so this applier read the peer's record
		// and the drop below is the gate's.
		requireRow(t, back, w.evictions, "node_id", self, true)
		if w.applied(t, back, "evicted") {
			t.Errorf("the evicted node's %s write applied", name)
		}

		// AND THE PUBLISHER'S OWN READING OF THE GATE AGREES, so a write
		// resolved later is told `evicted` rather than "somebody else won".
		at := landed[name]
		env := envelopeAt(t, running, at.Seq)
		reason, gated, err := w.gates(back.Store.Replicated().Reader()).GatedAt(t.Context(),
			env.Subject, self, env.OpID, at, nil)
		if err != nil || !gated || reason != statelog.ReasonEvicted {
			t.Errorf("the %s gate reads (%q, %v, %v) for the evicted node's "+
				"record, want evicted", name, reason, gated, err)
		}
	}
}

// evictedWriter is one identity-claiming log as the case above drives it: a
// real write of this node's, what it leaves in the estate, the record a peer
// evicts the node with, and the log's own reading of its gates.
type evictedWriter struct {
	// write makes one write through the node's own writer on ctx, named by
	// tag, and answers the position it landed at and the outcome the writer
	// reported — empty for a writer that reports none.
	write func(ctx context.Context, t *testing.T, e *Engine, tag string) (
		statelog.Position, statelog.Outcome, error)

	// gate is whether that write is a node gate: another node's eviction.
	gate bool

	// applied reports whether the write named tag is in the replicated
	// estate.
	applied func(t *testing.T, back *Backends, tag string) bool

	// evictionSubject and eviction are a peer's eviction of node, and
	// evictions the table its apply records it in.
	evictionSubject func(node string) string
	eviction        func(t *testing.T, node string) []byte
	evictions       string

	// gates is the log's gate reader over the replicated estate.
	gates func(db store.ReplicatedReader) statelog.Gates
}

// evictedWriters is every identity-claiming domain's row for the case above.
var evictedWriters = map[string]evictedWriter{
	worklet.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			n := e.native.Load()
			id := "v-" + tag
			prior, err := n.writer.ViewPrior(ctx, id)
			if err != nil {
				return statelog.Position{}, "", fmt.Errorf("read what saving view %s replaces: %w", id, err)
			}
			res, err := n.writer.WriteView(ctx, "op-view-"+tag, evictedView(id), prior)
			return res.Position, res.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "tracker_views", "id", "v-"+tag)
		},
		evictionSubject: func(node string) string { return worklet.EvictionSubject(node).String() },
		eviction:        trackerEviction,
		evictions:       "tracker_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return worklet.NewGates(db)
		},
	},
	doclet.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// THE CHART'S CONTAINER APPLY, which answers no outcome: the
			// record it landed is the log's last.
			if _, _, err := e.native.Load().pages.EnsureContainer(ctx,
				testActivation, strings.ToUpper(tag), tag, ""); err != nil {
				return statelog.Position{}, "", err
			}
			running := e.core.Load().log.Domain(doclet.Domain{}.Name())
			_, last, err := running.log.Bounds(ctx)
			return running.runner.Committed().At(last), "", err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "pages_containers", "key", strings.ToUpper(tag))
		},
		evictionSubject: func(node string) string { return doclet.EvictionSubject(node).String() },
		eviction:        pagesEviction,
		evictions:       "pages_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return doclet.NewGates(db)
		},
	},
	iamdomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			res, err := e.core.Load().iamWriter.InvalidateAll(ctx,
				statelog.NewOpID(time.Now(), "invalidate-"+tag), tag)
			return res.Position, res.Outcome, err
		},
		// EVERY INVALIDATION MOVES THE ONE GENERATION BY ONE, so the
		// control's is the first and the evicted node's would be the second.
		applied: func(t *testing.T, back *Backends, tag string) bool {
			want := map[string]int64{"before": 1, "evicted": 2}[tag]
			return sessionGeneration(t, back) >= want
		},
		evictionSubject: func(node string) string { return iamdomain.EvictionSubject(node).String() },
		eviction:        iamEviction,
		evictions:       "iam_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return iamdomain.NewGates(db)
		},
	},
	chatlet.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// THE COMPANY'S OWN SEAT, as a seat's tool would make it.
			written, err := e.native.Load().chat.CreateChannel(ctx,
				chatlet.Actor{Handle: "ceo", Kind: chatlet.AuthorAgent, WrittenFor: types.ForTurn(nil)},
				chatlet.NewChannel{Name: "room-" + tag, Kind: chatlet.KindPublic})
			return written.Outcome.Position, written.Outcome.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "chat_channels", "name", "room-"+tag)
		},
		evictionSubject: func(node string) string { return chatlet.EvictionSubject(node).String() },
		eviction:        chatEviction,
		evictions:       "chat_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return chatlet.NewGates(db)
		},
	},
	gitlet.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// THE CODE LOG'S OWN PUBLISHER, stamping this node's id, as
			// Gitlet's lifecycle store writes; built here because this company
			// hosts no code, yet the log and its gate run on every data node.
			// It evicts ANOTHER node, a record the gate drops like any other.
			s := e.core.Load().log
			store, err := gitlet.NewStore(gitlet.StoreOptions{
				Publisher: s.Domain(gitlet.Domain{}.Name()).publisher,
				DB:        s.estate().Reader(), NodeID: s.nodeID})
			if err != nil {
				t.Fatalf("build the code log's store: %v", err)
			}
			res, err := store.EvictNode(ctx,
				gitlet.Actor{ID: "ops-1", Kind: gitlet.ActorOperator, OperatorID: "ops-1"},
				statelog.NewOpID(time.Now(), "evict-"+tag), "node-other-"+tag)
			return res.Position, res.Outcome, err
		},
		gate: true,
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "code_evictions", "node_id", "node-other-"+tag)
		},
		evictionSubject: func(node string) string { return gitlet.EvictionSubject(node).String() },
		eviction:        codeEviction,
		evictions:       "code_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return gitlet.NewGates(db)
		},
	},
	artifactsdomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// THE NODE GATE'S OWN GESTURE: evicting a node nobody runs is
			// the artifacts writer's one write needing no artifact, object
			// or seat, and it leaves a row a case can look for.
			res, err := e.core.Load().artifactsWriter.EvictNode(ctx,
				iam.ActorFor(gateOperator), statelog.NewOpID(time.Now(), "evict-"+tag),
				"node-"+tag)
			return res.Position, res.Outcome, err
		},
		gate: true,
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "artifacts_evictions", "node_id", "node-"+tag)
		},
		evictionSubject: func(node string) string {
			return artifactsdomain.EvictionSubject(node).String()
		},
		eviction:  artifactsEviction,
		evictions: "artifacts_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return artifactsdomain.NewGates(db)
		},
	},
	artifactdata.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// THE SAME GESTURE through the datastore's writer, for the same
			// reason: a datastore write needs an artifact holding one.
			res, err := e.core.Load().artifactDataWriter.EvictNode(ctx,
				iam.ActorFor(gateOperator), statelog.NewOpID(time.Now(), "evict-"+tag),
				"node-"+tag)
			return res.Position, res.Outcome, err
		},
		gate: true,
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "artifactdata_evictions", "node_id", "node-"+tag)
		},
		evictionSubject: func(node string) string {
			return artifactdata.EvictionSubject(node).String()
		},
		eviction:  artifactDataEviction,
		evictions: "artifactdata_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return artifactdata.NewGates(db)
		},
	},
	assistantdomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// A PERSON STARTING A CONVERSATION, through the writer the
			// dashboard's assistant records with.
			res, err := createConversation(ctx, e.core.Load().assistantWriter, tag)
			return res.Position, res.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "assistant_conversations", "id",
				taggedConversation(tag).String())
		},
		evictionSubject: func(node string) string {
			return assistantdomain.EvictionSubject(node).String()
		},
		eviction:  assistantEviction,
		evictions: "assistant_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return assistantdomain.NewGates(db)
		},
	},
	executordomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// A TURN ENDING WITH NOTHING CAPTURED, through the writer every
			// turn's end is recorded with: the one write of this log that
			// needs no object uploaded first.
			res, err := e.core.Load().executorWriter.End(ctx, executordomain.Call{
				By:   iam.Actor{Name: "executor", Kind: iam.ActorSystem},
				OpID: statelog.NewOpID(time.Now(), "end-"+tag),
			}, executordomain.NewEnd{
				Handle: "ceo", Turn: uuid.NewSHA1(uuid.NameSpaceOID, []byte("turn-"+tag)).String(),
				ConversationKey: "chat:evicted-" + tag,
				Ending:          executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted},
			})
			return res.Position, res.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "executor_sessions", "conversation_key",
				"chat:evicted-"+tag)
		},
		evictionSubject: func(node string) string {
			return executordomain.EvictionSubject(node).String()
		},
		eviction:  executorEviction,
		evictions: "executor_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return executordomain.NewGates(db)
		},
	},
	accessdomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// A BASELINE TOLD TO A TURN, through the writer every told record
			// is written with: the one write of this log a turn makes.
			res, err := e.core.Load().accessWriter.Tell(ctx, accessdomain.Call{
				By:   iam.Actor{Name: "engine", Kind: iam.ActorSystem},
				OpID: statelog.NewOpID(time.Now(), "told-"+tag),
			}, accessdomain.NewTold{
				Handle: "ceo", Turn: uuid.NewSHA1(uuid.NameSpaceOID, []byte("turn-"+tag)).String(),
				Digest: evictedDigest, Snapshot: json.RawMessage(`{"v":1}`), Baseline: true,
				RevisionTo: "evicted-" + tag,
			})
			return res.Position, res.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "access_told", "revision_to", "evicted-"+tag)
		},
		evictionSubject: func(node string) string {
			return accessdomain.EvictionSubject(node).String()
		},
		eviction:  accessEviction,
		evictions: "access_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return accessdomain.NewGates(db)
		},
	},
	atlasdomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// A PERSON'S PURPOSE FOR A SERVICE, through the writer every
			// person's claim is written with.
			claim, err := atlas.Says(atlas.MustRef(atlas.KindService, "evicted"), atlas.FactPurpose,
				"evicted "+tag, atlas.PersonSource("ceo"), time.Now())
			if err != nil {
				t.Fatalf("build the claim: %v", err)
			}
			res, err := e.core.Load().atlasWriter.Record(ctx, atlasdomain.Call{
				By:   iam.Actor{Name: "ceo", Kind: iam.ActorHuman},
				OpID: statelog.NewOpID(time.Now(), "claim-"+tag),
			}, claim, atlasdomain.NoIfMatch)
			return res.Position, res.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "atlas_claims", "value_text", "evicted "+tag)
		},
		evictionSubject: func(node string) string {
			return atlasdomain.EvictionSubject(node).String()
		},
		eviction:  atlasEviction,
		evictions: "atlas_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return atlasdomain.NewGates(db)
		},
	},
	advisordomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// AN EPISODE OF A KEY NOBODY RECORDED, through the writer the
			// Advisor's duty opens every finding with.
			res, err := e.core.Load().advisorWriter.Open(ctx, advisordomain.Call{
				By:   iam.Actor{Name: "engine", Kind: iam.ActorSystem},
				OpID: statelog.NewOpID(time.Now(), "open-"+tag),
			}, advisorOpening("evicted.check:"+tag), advisordomain.NoIfMatch)
			return res.Position, res.Outcome, err
		},
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "advisor_findings", "key", "evicted.check:"+tag)
		},
		evictionSubject: func(node string) string {
			return advisordomain.EvictionSubject(node).String()
		},
		eviction:  advisorEviction,
		evictions: "advisor_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return advisordomain.NewGates(db)
		},
	},
	emaildomain.Domain{}.Name(): {
		write: func(ctx context.Context, t *testing.T, e *Engine, tag string) (
			statelog.Position, statelog.Outcome, error) {
			t.Helper()
			// THE NODE GATE'S OWN GESTURE, for the artifacts writer's reason: it
			// needs no company, no key and no email.
			w, err := emaildomain.NewGateWriter(e.core.Load().log.Domain(emaildomain.Domain{}.Name()).publisher)
			if err != nil {
				t.Fatalf("build the gate writer: %v", err)
			}
			res, err := w.EvictNode(ctx, iam.ActorFor(gateOperator),
				statelog.NewOpID(time.Now(), "evict-"+tag), "node-"+tag)
			return res.Position, res.Outcome, err
		},
		gate: true,
		applied: func(t *testing.T, back *Backends, tag string) bool {
			return rowExists(t, back, "email_evictions", "node_id", "node-"+tag)
		},
		evictionSubject: func(node string) string {
			return emaildomain.EvictionSubject(node).String()
		},
		eviction:  emailEviction,
		evictions: "email_evictions",
		gates: func(db store.ReplicatedReader) statelog.Gates {
			return emaildomain.NewGates(db)
		},
	},
}

// advisorOpening is an episode of key as the Advisor's duty opens one.
func advisorOpening(key string) advisordomain.Opening {
	class, subject, _ := strings.Cut(key, ":")
	digest := strings.Repeat("ab", 32)
	return advisordomain.Opening{Episode: advisordomain.EpisodeID(key, time.Now()), Key: key, Class: class,
		Source: advisordomain.SourceRule, Actor: advisordomain.ActorOwner, Area: "setup",
		Severity: advisordomain.SeverityNote, SubjectKind: "company", SubjectID: subject, Revision: 1,
		VerdictDigest: digest, FixDigest: digest, Body: json.RawMessage(`{"title":"checked"}`)}
}

// evictedDigest is a snapshot digest's spelling, for a told record whose
// snapshot is nobody's.
var evictedDigest = "sha256:" + strings.Repeat("0", 64)

// envelopeAt is the envelope of the record at seq on a domain's log.
func envelopeAt(t *testing.T, running *runningLog, seq uint64) statelog.Envelope {
	t.Helper()
	_, payload, _, ok, err := statelog.VerifiedLog{Log: running.log,
		Verifier: running.verifier}.At(t.Context(), seq)
	if err != nil || !ok {
		t.Fatalf("read %s at %d: ok %v, err %v", running.domain.Name(), seq, ok, err)
	}
	env, err := running.domain.Envelope(payload)
	if err != nil {
		t.Fatalf("decode %s at %d: %v", running.domain.Name(), seq, err)
	}
	return env
}

// sessionGeneration is the identity estate's fleet-wide session generation,
// which every invalidation moves by one.
func sessionGeneration(t *testing.T, back *Backends) int64 {
	t.Helper()
	var generation int64
	err := back.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT generation FROM iam_session_generation WHERE singleton = 0`).
			Scan(&generation)
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read the session generation: %v", err)
	}
	return generation
}

// haltedWriteBudget is the resolution budget ([statelog.WithResolveBudget])
// for the writes a case makes while one of this node's appliers is halted, and
// those alone.
//
// ONE SECOND: a write on a halted applier answers pending whatever the budget,
// so each spends all of it (the publisher's five-second default would dominate
// the run), yet one gesture writes every identity log at once, and a log whose
// applier is RUNNING must still resolve applied within it: milliseconds, and
// well under a second on a loaded race runner.
const haltedWriteBudget = time.Second

// evictedView is a shared workspace view, the smallest thing the tracker's
// writer publishes that leaves a row a case can look for.
func evictedView(id string) worklet.View {
	return worklet.View{
		ID: id, Name: "View " + id, Type: worklet.ViewList,
		Container: worklet.Container{Kind: worklet.ContainerWorkspace},
	}
}

// createConversation is a person starting the conversation tag names, through
// the assistant writer w: the one write a person makes there that needs
// nothing written before it (a fresh subject), and it leaves the
// conversation's row.
func createConversation(ctx context.Context, w *assistantdomain.Writer,
	tag string) (statelog.Result, error) {

	return w.CreateConversation(ctx, assistantdomain.Call{
		Owner: conversationOwner.ID, By: iam.ActorFor(conversationOwner),
		OpID: statelog.NewOpID(time.Now(), "create-"+tag),
	}, taggedConversation(tag), "")
}

// conversationOwner is the person createConversation writes as, signed in as
// themselves.
var conversationOwner = iam.Principal{
	ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("jane.doe")), Login: "jane.doe",
	Kind: iam.KindPerson, Seat: "jane",
}

// taggedConversation is the conversation createConversation starts for tag.
func taggedConversation(tag string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("conversation-"+tag))
}

// trackerEviction is the record a peer's writer publishes to evict node,
// written by that peer.
func trackerEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(worklet.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := worklet.MutationRecord{
		RecordEnvelope: worklet.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: worklet.EvictionSubject(node), Op: worklet.OpEviction,
			Writer: "node-peer", Scope: worklet.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "node-peer", ActorKind: worklet.AuthorSystem,
	}.Encode()
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// pagesEviction is the same for the knowledge base's log.
func pagesEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(doclet.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := doclet.Encode(doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: doclet.EvictionSubject(node), Op: doclet.OpEviction,
			Writer: "node-peer", Scope: doclet.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "node-peer", ActorKind: doclet.AuthorOperator,
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// iamEviction is the same for the identity estate's log.
func iamEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := iamdomain.EncodeEviction(iamdomain.Eviction{By: "operator"})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := iamdomain.Encode(iamdomain.MutationRecord{
		RecordEnvelope: iamdomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: iamdomain.EvictionSubject(node), Op: iamdomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: iamdomain.RootScope(),
		},
		Mutation: body, Actor: "node-peer", ActorKind: iamdomain.NodeKind,
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// chatEviction is the same for chat's log.
func chatEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(chatlet.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := chatlet.Encode(chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: chatlet.EvictionSubject(node), Op: chatlet.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: chatlet.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: chatlet.AuthorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// codeEviction is the same for the code log.
func codeEviction(t *testing.T, node string) []byte {
	t.Helper()
	at := time.Now().UTC()
	body, err := json.Marshal(gitlet.Eviction{
		NodeID: node, EvictedBy: "operator", EvictedAt: at,
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := gitlet.Encode(gitlet.MutationRecord{
		RecordEnvelope: gitlet.RecordEnvelope{
			OpID: "op-evict-" + node, Subject: gitlet.EvictionSubject(node),
			Op: gitlet.OpEviction, CreatedAt: at, Writer: "node-peer",
			Scope: gitlet.Scope{gitlet.DomainPath()},
		},
		Mutation: body, Actor: "operator", ActorKind: gitlet.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// artifactsEviction is the same for the artifacts log.
func artifactsEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(artifactsdomain.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := artifactsdomain.Encode(artifactsdomain.MutationRecord{
		RecordEnvelope: artifactsdomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: artifactsdomain.EvictionSubject(node), Op: artifactsdomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: artifactsdomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// artifactDataEviction is the same for the artifact datastore's log.
func artifactDataEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(artifactdata.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := artifactdata.Encode(artifactdata.MutationRecord{
		RecordEnvelope: artifactdata.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: artifactdata.EvictionSubject(node), Op: artifactdata.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: artifactdata.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// assistantEviction is the same for the Dashboard Assistant's log, stamped at
// the version every gate it installs carries.
func assistantEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(assistantdomain.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := assistantdomain.Encode(assistantdomain.MutationRecord{
		RecordEnvelope: assistantdomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: assistantdomain.EvictionSubject(node), Op: assistantdomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: assistantdomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// accessEviction is the same for the access log.
func accessEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(accessdomain.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := accessdomain.Encode(accessdomain.MutationRecord{
		RecordEnvelope: accessdomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: accessdomain.EvictionSubject(node), Op: accessdomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: accessdomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// advisorEviction is the same for the advisor log.
func advisorEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(advisordomain.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := advisordomain.Encode(advisordomain.MutationRecord{
		RecordEnvelope: advisordomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: advisordomain.EvictionSubject(node), Op: advisordomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: advisordomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// emailEviction is the same for the email log.
func emailEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(emaildomain.Eviction{NodeID: node, EvictedBy: "operator", EvictedAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := emaildomain.Encode(emaildomain.Record{Envelope: emaildomain.Envelope{OpID: "op-evict-" + node,
		Subject: emaildomain.EvictionSubject(node), Op: emaildomain.OpEviction, Writer: "node-peer"}, Mutation: body})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// atlasEviction is the same for the atlas log.
func atlasEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(atlasdomain.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := atlasdomain.Encode(atlasdomain.MutationRecord{
		RecordEnvelope: atlasdomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: atlasdomain.EvictionSubject(node), Op: atlasdomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: atlasdomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// executorEviction is the same for the executor log.
func executorEviction(t *testing.T, node string) []byte {
	t.Helper()
	body, err := json.Marshal(executordomain.Eviction{
		NodeID: node, EvictedBy: "operator",
		EvictedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the eviction: %v", err)
	}
	payload, err := executordomain.Encode(executordomain.MutationRecord{
		RecordEnvelope: executordomain.RecordEnvelope{
			OpID:    "op-evict-" + node,
			Subject: executordomain.EvictionSubject(node), Op: executordomain.OpEviction,
			Writer: "node-peer", CreatedAt: time.Now().UTC(),
			Scope: executordomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "operator", ActorKind: iam.ActorOperator,
		OperatorID: "operator",
	})
	if err != nil {
		t.Fatalf("encode the eviction record: %v", err)
	}
	return payload
}

// appendRecord puts one encoded record on a domain's log at its own subject,
// SIGNED as every record on the log is — an applier refuses a frame this
// deployment's keyring does not open, so an unsigned one would be a record it
// never applies rather than the peer's record the case means.
func appendRecord(t *testing.T, running *runningLog, subject string, payload []byte) uint64 {
	t.Helper()
	seq, _, err := running.log.Append(t.Context(),
		running.spec.SubjectPrefix+"."+subject, "", nil,
		running.signer.Seal(payload))
	if err != nil {
		t.Fatalf("append to %s: %v", running.domain.Name(), err)
	}
	return seq
}

// relaunch starts halted appliers again the way a runtime rejoin does: each
// consumer moved to its applier's own checkpoint first, because a pull the halt
// interrupted leaves records delivered and unacknowledged, and the broker would
// otherwise hand them over again only after its thirty-second ack window.
func relaunch(t *testing.T, s *stateLog) {
	t.Helper()
	for _, running := range s.running() {
		name := running.domain.Name()
		if err := running.consumer.Reset(t.Context(), running.runner.Committed().Seq); err != nil {
			t.Fatalf("move %s's consumer to its checkpoint: %v", name, err)
		}
	}
	s.launchAppliers(s.run)
}

// waitApplied waits for a domain's applier to commit its whole log.
func waitApplied(t *testing.T, running *runningLog) {
	t.Helper()
	_, last, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("read %s's end: %v", running.domain.Name(), err)
	}
	waitUntil(t, 20*time.Second, running.domain.Name()+" to apply its whole log",
		func() bool { return running.runner.Committed().Seq >= last })
}

// requireWriter asserts the record at seq names writer.
//
// THROUGH THE DOMAIN'S VERIFIER, because the log holds the signed frame and
// the envelope is inside it.
func requireWriter(t *testing.T, running *runningLog, seq uint64, writer string) {
	t.Helper()
	_, payload, _, ok, err := statelog.VerifiedLog{Log: running.log,
		Verifier: running.verifier}.At(t.Context(), seq)
	if err != nil || !ok {
		t.Fatalf("read %s at %d: ok %v, err %v", running.domain.Name(), seq, ok, err)
	}
	env, err := running.domain.Envelope(payload)
	if err != nil {
		t.Fatalf("decode %s at %d: %v", running.domain.Name(), seq, err)
	}
	if env.Writer != writer {
		t.Fatalf("the %s record at %d names writer %q, want %q — the eviction "+
			"gate compares exactly this", running.domain.Name(), seq, env.Writer, writer)
	}
}

// requireRow asserts whether one row exists in the replicated estate.
func requireRow(t *testing.T, back *Backends, table, column, key string, want bool) {
	t.Helper()
	if got := rowExists(t, back, table, column, key); got != want {
		t.Fatalf("%s holds a row for %s = %q: %v, want %v", table, column, key, got, want)
	}
}

// rowExists reports whether one row exists in the replicated estate.
func rowExists(t *testing.T, back *Backends, table, column, key string) bool {
	t.Helper()
	var n int
	if err := back.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM `+table+` WHERE `+column+` = ?`, key).Scan(&n)
	}); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read %s: %v", table, err)
	}
	return n > 0
}
