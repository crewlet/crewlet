package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// together serves the broker's store as it lies to both nodes at once, so that one goes on while the other starts.
func (n *lostRead) together(t *testing.T) {
	t.Helper()
	dir := n.node.Stream.StoreDir
	srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) {
		o.StoreDir, o.JetStreamMaxStore = dir, 3*brokertest.StoreMaxBytes // the account's limit beside the streams that lie there
	})
	for _, b := range []*config.Bootstrap{&n.node, &n.aged} {
		b.Stream.Type, b.Stream.URL, b.Stream.Token = config.StreamNATS, srv.URL(), externaltest.Token
		b.Stream.StoreDir, b.Stream.StoreMaxBytes = "", 0
		b.Coordination.Type, b.Coordination.LeaseTTLSeconds = config.CoordinationEmbeddedKV, time.Hour.Seconds()
	}
}

// bootPresent is [bootNodeWith] of a node that holds its presence and watches the others', as only a whole start does.
func bootPresent(t *testing.T, b *config.Bootstrap, cfg *config.Company) (*Engine, *Backends) {
	t.Helper()
	e, back := bootNodeWith(t, b, cfg, func(back *Backends) {
		claimPresences(t, back.Coord, map[string][]string{b.Node.ID: {"data"}})
	})
	e.startDataView(t.Context())
	return e, back
}

// leaves takes back what [bootPresent] claimed, as a node that stops does.
func leaves(t *testing.T, back *Backends, node string) {
	t.Helper()
	lease := askStore(t, "read "+node+"'s presence", func(ctx context.Context) (*coord.Lease, error) {
		lease, _, err := back.Coord.TryAcquire(ctx, coord.NodeResource(node), coord.AcquireOptions{Owner: node + ":1", TTL: time.Hour,
			Meta: map[string]any{"roles": []string{"data"}}})
		return lease, err
	})
	if gone, err := back.Coord.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil || !gone {
		t.Fatalf("%s's presence goes: %v, %v", node, gone, err)
	}
}

// answersNothing is each log that e answers nothing from, with why.
func answersNothing(t *testing.T, e *Engine) map[string]statelog.ReadRefusal {
	t.Helper()
	s, out := e.core.Load().log, map[string]statelog.ReadRefusal{}
	s.publishPositions(t.Context())
	floors := s.readFloors(t.Context())
	for _, running := range s.running() {
		health, err := s.health(t.Context(), running, floors)
		if err != nil {
			t.Fatalf("the health of %s: %v", running.spec.Name, err)
		}
		if why := health.Refusal(time.Now()); why != "" {
			out[running.spec.Name] = why
		}
	}
	return out
}

// readEarlier has the stopped node have read domain's log up to the same record, but by than it did: in its own database,
// in its snapshots' manifests, and in the register that runs, where the restore left it no row. The log lacks that record,
// so nothing else says when it was written.
func (n *lostRead) readEarlier(t *testing.T, runs *Engine, domain statelog.Domain, by time.Duration) {
	t.Helper()
	ctx, stream := t.Context(), domain.Stream().Name
	db, err := store.OpenNode(ctx, n.node.Store.Path, storeOptions(&n.node, 0))
	if err != nil {
		t.Fatal(err)
	}
	known, err := statelog.ReadTo(ctx, db)
	own := known[stream]
	if err != nil || own.Stood.Seq == 0 {
		t.Fatalf("the node's own database says %+v of %s (%v)", own, stream, err)
	}
	read := own.Stood.StoredAt
	own.Stood.StoredAt = read.Add(-by)
	if err := errors.Join(statelog.WriteReadTo(ctx, db, map[string]statelog.KnownRead{stream: own}), db.Close()); err != nil {
		t.Fatal(err)
	}
	for _, file := range n.manifests(t) {
		m, err := statelog.ReadManifest(file)
		if err != nil {
			t.Fatal(err)
		}
		if at := m.Domains[domain.Name()]; statelog.SameRecord(at.Holds.StoredAt, read) {
			at.Holds.StoredAt = own.Stood.StoredAt
			m.Domains[domain.Name()] = at
		}
		body, err := json.Marshal(m)
		if err == nil {
			err = os.WriteFile(file, body, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := runs.backends.Fleet.PutPositions(ctx, coord.NodePositions{NodeID: n.node.Node.ID, At: own.Stood.StoredAt,
		Domains: map[string]coord.DomainPosition{domain.Name(): {StreamCreatedAt: own.Stood.StreamCreatedAt,
			Generation: own.Stood.Generation, Seq: own.Stood.Seq, CheckpointStoredAt: own.Stood.StoredAt,
			Stood: own.Stood}}}); err != nil {
		t.Fatal(err)
	}
}

// servesEveryLog waits until e does.
func servesEveryLog(t *testing.T, who string, e *Engine) {
	t.Helper()
	var last map[string]statelog.ReadRefusal
	defer func() {
		if t.Failed() {
			t.Logf("%s refuses %v", who, last)
		}
	}()
	waitUntil(t, 30*time.Second, who+" to serve every log", func() bool {
		last = answersNothing(t, e)
		return len(last) == 0 && e.StateLogHydrated(t.Context())
	})
}

// generations is where e's rows stand on each log that keeps one.
func generations(e *Engine) map[string]uint32 {
	out := map[string]uint32{}
	for _, running := range e.core.Load().log.running() {
		if running.domain.ClaimsIdentity() {
			out[running.spec.Name] = running.runner.Committed().Generation
		}
	}
	return out
}

// answersBeside holds e, which lacks what it had read of stream, to asking once: its texts send nobody back to the
// database that was moved aside, the verb refuses without the flag, and with it opens nothing while other serves.
func answersBeside(t *testing.T, e *Engine, other, stream string) {
	t.Helper()
	var running *runningLog
	for _, one := range e.core.Load().log.running() {
		if one.spec.Name == stream {
			running = one
		}
	}
	var lost *statelog.LostRead
	defer func() {
		if t.Failed() {
			t.Logf("on %s the node asks %+v", stream, lost)
		}
	}()
	waitUntil(t, 20*time.Second, "the question to name who serves the log", func() bool {
		e.core.Load().log.publishPositions(t.Context())
		lost = running.runner.LostRead()
		return lost == nil || len(lost.ServedBy) > 0
	})
	if lost == nil || !slices.Equal(lost.ServedBy, []string{other}) {
		t.Fatalf("on %s the node asks %+v, want a question that names %s as serving it", stream, lost, other)
	}
	halt, stands := running.runner.Halted(time.Now())
	if !stands || halt.Cause != statelog.StopReadBefore || !strings.Contains(halt.Way, "`-discard`") {
		t.Fatalf("the log stands as %+v (%v), want the way on", halt, stands)
	}
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorServed || view.Splitting != "" {
		t.Fatalf("the status says %+v (%v), want case %s", view, err, statelog.ReanchorServed)
	}
	ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
	before := running.runner.Committed()
	_, err = e.Reanchor(t.Context(), ask)
	said, _ := statelog.Tell(err)
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, other+"\" serves the log as it is") ||
		!strings.Contains(said, lost.Read.String()) {
		t.Fatalf("with no flag it says %q (%v), want what is given up and who serves the log", said, err)
	}
	ask.Discard = true
	plan, err := e.Reanchor(t.Context(), ask)
	if err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != before.Generation || plan.ReadBefore == nil {
		t.Fatalf("the answer = %+v (%v), want case %s in generation %d", plan, err, statelog.ReanchorServed, before.Generation)
	}
	if again := running.runner.LostRead(); again != nil {
		t.Fatalf("answered, it asks %+v", again)
	}
}

// failsToAnswer gives e's answer about stream while its own database can't take it: nothing changed then, so the node asks
// on, and the same answer is given again. It answers what the failed one said was done.
func failsToAnswer(t *testing.T, e *Engine, stream string) Reanchored {
	t.Helper()
	s := e.core.Load().log
	do := func(statement string) {
		t.Helper()
		if err := s.db.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), statement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	stood := generations(e)
	do("ALTER TABLE statelog_read_to RENAME TO statelog_read_to_away")
	done, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	do("ALTER TABLE statelog_read_to_away RENAME TO statelog_read_to")
	if err == nil || !strings.Contains(err.Error(), "Nothing changed; re-run the reanchor") {
		t.Fatalf("an answer that its own database didn't take = case %s in generation %d (%v), want it to say that nothing changed",
			done.Case, done.Generation, err)
	}
	if now := generations(e); !maps.Equal(now, stood) {
		t.Fatalf("it stands at %v, want %v as before", now, stood)
	}
	return done
}

// A NODE TOLD TO MOVE ITS ROWS ASIDE GOES ON WITH ONE ANSWER, and the node that serves the log never stops: no
// generation is opened that nobody needs. Here the other node wrote on past what this one had read, so the log diverged.
//
// Mutations: open the next generation all the same; count a node that asks itself as serving; keep the word in the row
// or in the own database; let the older snapshot ask again.
func TestANodeWhoseRowsWereMovedAsideGoesOnBesideTheOthers(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	other := n.aged.Node.ID
	n.brokerBack(t)
	n.together(t)

	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	for i := range 12 {
		retitle(t, a, fmt.Sprintf("op-on-%d", i), "t-1", "written on by the other node")
	}
	a.core.Load().log.publishPositions(t.Context())

	b, back := bootPresent(t, &n.node, n.cfg)
	runner := b.core.Load().log.Domain(tracker).runner
	waitUntil(t, 20*time.Second, "the node to find another record at its checkpoint", func() bool {
		b.core.Load().log.publishPositions(t.Context())
		return errors.Is(runner.StreamIdentity(), statelog.ErrLogDiverged)
	})
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil || !strings.Contains(view.Discarding, statelog.MoveAside) || !strings.Contains(view.Discarding, statelog.AsksOnce) {
		t.Fatalf("the status says %q (%v), want how its rows are given up and that it then asks", view.Discarding, err)
	}
	stopNode(b, back)

	n.drops(t, false)
	a.core.Load().log.publishPositions(t.Context())
	b, back = bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	for _, running := range b.core.Load().log.running() {
		if running.runner.LostRead() != nil {
			answersBeside(t, b, other, running.spec.Name)
		}
	}
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the other node", a)
	retitle(t, b, "op-beside", "t-1", "written by the node that was asked")
	waitApplied(t, a.core.Load().log.Domain(tracker))
	if title := taskState(t, a, "t-1").title; title != "written by the node that was asked" {
		t.Fatalf("the other node reads %q, want what this one wrote", title)
	}
	for on, gen := range generations(a) {
		if gen != 0 {
			t.Errorf("the other node stands at generation %d of %s, want the one it was in", gen, on)
		}
	}
	stopNode(b, back)

	// THE NODE'S OWN SNAPSHOT STILL NAMES THE RECORD, and it was given up for good.
	n.manifests(t)
	b, _ = bootPresent(t, &n.node, n.cfg)
	asksNothing(t, b)
	servesEveryLog(t, "the node, started again,", b)
}

// ONE NODE CHOSEN FOR A WHOLE RESTORE stays the one that goes on: the other takes its snapshot, asks about a log that the
// chosen one had nothing to re-anchor on, and one answer there leaves the chosen one serving.
//
// Mutations: open the next generation all the same; refuse because another log was re-anchored elsewhere; go on where the
// node's own database didn't take the answer.
func TestOneNodeChosenForARestoreIsNeverStoppedByTheOther(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}.Stream().Name
	n, a, chosen := oneChosen(t)
	offersItsRows(t, a)
	s := a.core.Load().log
	defer func() {
		if t.Failed() {
			t.Logf("the chosen node refuses %v and stands at %v, on the identity log at %d", answersNothing(t, a), generations(a),
				s.Domain(iamdomain.Domain{}.Name()).runner.Committed().Seq)
		}
	}()

	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	takesTheRowsOf(t, b, a)
	failsToAnswer(t, b, identity)
	answersBeside(t, b, n.aged.Node.ID, identity)
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the chosen node, afterwards,", a)
	writesIdentity(t, b, "written-beside")
	s.publishPositions(t.Context())
	if now := generations(a); !maps.Equal(now, chosen) {
		t.Fatalf("the chosen node stands at %v, want %v as before", now, chosen)
	}
}

// AN ANSWER THAT GIVES EMAILS UP STOPS EMAIL FIRST, though nothing is re-anchored: this node had read that an answer went
// out, and neither its rows nor the log say so any more. The stop is there where the answer then fails, and the same answer
// given again finds it. An answer about another log stops nothing.
//
// Mutations: take the node's word back with no stop, or before it; leave EmailStopped out beside the error.
func TestAnAnswerBesideTheOthersStopsEmail(t *testing.T) {
	t.Parallel()
	stream := emaildomain.Domain{}.Stream().Name
	n := beforeACopy(t)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany + `
email:
  domain: agents.example.com
  budget: {received: {day: 9}}
`))
	if err != nil {
		t.Fatal(err)
	}
	n.cfg = cfg
	takes := func(e *Engine, i int) {
		t.Helper()
		mail := emailToSWE(t, i)
		mail.To = []email.Target{{Agent: "ceo"}}
		var last error
		defer func() {
			if t.Failed() {
				t.Logf("email %d: %v", i, last)
			}
		}()
		waitUntil(t, 20*time.Second, "an email to be accepted", func() bool {
			var s email.Standing
			s, last = emailBook(t, e).Take(t.Context(), mail)
			return last == nil && s.State == email.StateAccepted
		})
		waitApplied(t, e.core.Load().log.Domain(emaildomain.Domain{}.Name()))
	}

	// BOTH READ THE FIRST EMAIL, and the copy holds it. Only the node reads the second.
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	takes(e, 1)
	stopNode(e, back)
	n.aged.Stream = n.node.Stream
	a, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	for _, running := range a.core.Load().log.running() {
		waitApplied(t, running)
	}
	stopNode(a, back)
	n.copied = filepath.Join(brokertest.TempDir(t), "with-an-email")
	copyStoppedBroker(t, n.copied, n.node.Stream.StoreDir)
	e, back = bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats again", hydrated(t, e))
	takes(e, 2)
	stopNode(e, back)
	n.brokerBack(t)
	n.together(t)

	a, _ = bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	stands := func() coord.EmailStop {
		t.Helper()
		stop, _, err := a.backends.Fleet.EmailStop(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return stop
	}
	for _, running := range b.core.Load().log.running() {
		if running.spec.Name != stream && running.runner.LostRead() != nil {
			answersBeside(t, b, n.aged.Node.ID, running.spec.Name)
		}
	}
	if stop := stands(); stop.By != "" {
		t.Fatalf("an answer about another log stops email: %+v", stop)
	}
	if done := failsToAnswer(t, b, stream); !done.EmailStopped || done.EmailStoppedAlready || stands().By != reanchorStopsAs {
		t.Fatalf("an answer that failed says %+v, with the stop %+v; want email stopped before it", done, stands())
	}
	first := stands()
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	done, err := b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || done.Case != statelog.ReanchorServed || !done.EmailStopped || !done.EmailStoppedAlready {
		t.Fatalf("the answer = %+v (%v), want case %s and that email was stopped already", done, err, statelog.ReanchorServed)
	}
	if stop := stands(); !strings.HasPrefix(stop.Reason, first.Reason) || !stop.At.Equal(first.At) {
		t.Errorf("the stop stands as %+v, want it as the first answer left it, %+v", stop, first)
	}
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the other node, afterwards,", a)
}

// AN EVICTION GAVE THE NODE'S ROWS UP, so what they had read is given up with them: it takes the chosen node's snapshot
// over them, is taken back, and asks nothing, not after another start either. The snapshot is from before the eviction, so
// at first the log alone says it.
//
// Mutations: ask all the same; judge by the rows' word alone; keep the word in the own database; say nothing of it in the
// eviction's answer, or say it of a log that holds all the node had read.
func TestANodeThatWasEvictedComesBackAndAsksNothing(t *testing.T) {
	t.Parallel()
	identity := iamdomain.Domain{}.Stream().Name
	n, a, chosen := oneChosen(t)
	n.readEarlier(t, a, iamdomain.Domain{}, time.Minute)
	offersItsRows(t, a)
	res, err := a.core.Load().gate.Evict(t.Context(), GateRequest{Node: n.node.Node.ID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
	}
	givesUpWhatIsGone(t, a, n.node.Node.ID, res)

	b, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	takesTheRowsOf(t, b, a)
	asksNothing(t, b)
	known, err := statelog.ReadTo(t.Context(), b.core.Load().log.db)
	if err != nil || known[identity].GivenUp.Seq == 0 {
		t.Fatalf("its own database says %+v of the identity log (%v), want what was given up", known[identity], err)
	}
	if res, err := a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: n.node.Node.ID,
		OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("the readmission = %+v (%v), want every log to hold it", res, err)
	}
	servesEveryLog(t, "the node, taken back,", b)
	servesEveryLog(t, "the chosen node", a)
	if now := generations(a); !maps.Equal(now, chosen) {
		t.Fatalf("the chosen node stands at %v, want %v as before", now, chosen)
	}
	stopNode(b, back)
	b, _ = bootPresent(t, &n.node, n.cfg)
	asksNothing(t, b)
	servesEveryLog(t, "the node, started again,", b)
}

// givesUpWhatIsGone holds the answer of an eviction of node, asked of e, to node's row: on each log that lacks the record
// the row names, and on no other, it names that record. The identity log is one.
func givesUpWhatIsGone(t *testing.T, e *Engine, node string, res GateResult) {
	t.Helper()
	if res.ReadKnown == nil || res.ReadKnown.Unread || res.ReadKnown.Report.IsZero() {
		t.Errorf("the eviction goes by the report %+v, want the one that %s wrote", res.ReadKnown, node)
	}
	s := e.core.Load().log
	rows, err := s.fleet.Positions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stands := map[string]coord.DomainPosition{}
	for _, row := range rows {
		if row.NodeID == node {
			stands = row.Domains
		}
	}
	for _, d := range res.Domains {
		stood := stands[d.Domain].Stood
		on := s.Domain(d.Domain).log
		held, err := statelog.HoldsRecord(t.Context(), on, stood.Seq, stood.StoredAt)
		if err != nil {
			t.Fatal(err)
		}
		if gone := stood.Seq > 0 && !held; gone != (d.GivesUp != nil) || gone && d.GivesUp.Seq != stood.Seq {
			t.Errorf("the eviction gives up %v on %s, whose log holds what the node had read, %+v: %v", d.GivesUp, d.Domain,
				stood, held)
		}
		if d.Domain == (iamdomain.Domain{}).Name() && d.GivesUp == nil {
			t.Error("the eviction names nothing on the identity log, which lacks what only this node had read")
		}
	}
}

// AN EVICTION NAMES ONLY WHAT THE LOG LOST: not a record it holds, nor one that a trim took, which nobody lost.
//
// Mutations: name each record that isn't on the log; judge it by its number; pass over one of a deleted log; answer a report
// where there is none.
func TestAnEvictionNamesOnlyWhatTheLogLost(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	for i := range 4 {
		retitle(t, e, fmt.Sprintf("op-%d", i), "t-1", fmt.Sprintf("written %d", i))
	}
	at := tracker.runner.Committed().Seq
	live, stored := tracker.runner.KeyedTo(), func(seq uint64) time.Time {
		_, _, stored, ok, err := tracker.log.At(t.Context(), seq)
		if err != nil || !ok {
			t.Fatalf("the record at %d: %v (%v)", seq, ok, err)
		}
		return stored
	}
	first, last := stored(1), stored(at)
	stream, err := jetStreamOn(t, back).Stream(t.Context(), tracker.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context(), natsjs.WithPurgeSequence(3)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		stood coord.StoodIn
		gone  bool
	}{
		"it had read nothing":        {},
		"the log holds it":           {coord.StoodIn{StreamCreatedAt: live, Seq: at, StoredAt: last}, false},
		"the log holds another":      {coord.StoodIn{StreamCreatedAt: live, Seq: at, StoredAt: last.Add(-time.Minute)}, true},
		"it is past the log's end":   {coord.StoodIn{StreamCreatedAt: live, Seq: at + 9, StoredAt: last}, true},
		"a trim took it":             {coord.StoodIn{StreamCreatedAt: live, Seq: 1, StoredAt: first}, false},
		"it is of a log now deleted": {coord.StoodIn{StreamCreatedAt: live.Add(-time.Hour), Seq: 1, StoredAt: first}, true},
	} {
		if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-gone",
			Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {StreamCreatedAt: live, Seq: 1, Stood: c.stood}}}); err != nil {
			t.Fatal(err)
		}
		past, report, err := s.readPast(t.Context(), "node-gone")
		if read, gone := past[tracker.domain.Name()]; err != nil || report.IsZero() || gone != c.gone ||
			gone && read.Seq != c.stood.Seq || len(past) > 1 {
			t.Errorf("where %s its eviction gives up %+v by a report of %s (%v), want something: %v", name, past, report, err, c.gone)
		}
	}
	// NO ROW IS NO WORD, never that nothing was read.
	if past, report, err := s.readPast(t.Context(), "node-unheard-of"); err != nil || !report.IsZero() || len(past) > 0 {
		t.Errorf("a node with no row had read %+v by a report of %s (%v), want no report", past, report, err)
	}
}

// WHAT A NODE READ AFTER IT WAS EVICTED NOBODY GAVE UP: it was taken back since, or read on as an evicted node does. So it
// asks about that, and about what nobody can name.
//
// Mutations: take any eviction for the decision; take another node's.
func TestAnEvictionGivesUpOnlyWhatWasReadBeforeIt(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	e, _ := bootNode(t, &n.node, n.cfg)
	s, tracker := e.core.Load().log, e.core.Load().log.Domain(worklet.Domain{}.Name())
	gives := func(lost statelog.LostRead) bool {
		t.Helper()
		gone, err := s.gaveUpByEviction(t.Context(), tracker.domain, tracker.log, &lost)
		if err != nil {
			t.Fatal(err)
		}
		return gone
	}
	before := statelog.LostRead{Read: statelog.HeldRecord{Seq: 9, StoredAt: time.Now().Add(-time.Hour)}}
	after := statelog.LostRead{Read: statelog.HeldRecord{Seq: 9, StoredAt: time.Now().Add(time.Hour)}}
	appendEviction(t, tracker, "op-evict-other", "node-other")
	if waitApplied(t, tracker); gives(before) {
		t.Fatal("another node's eviction gives up what this one had read")
	}
	appendEviction(t, tracker, "op-evict", n.node.Node.ID)
	waitApplied(t, tracker)
	appendReadmission(t, tracker, "op-back", n.node.Node.ID)
	waitApplied(t, tracker)
	if !gives(before) || gives(after) || gives(statelog.LostRead{Unread: "unexpected end"}) || gives(statelog.LostRead{}) {
		t.Fatalf("it gives up what was read before: %v, after: %v, what can't be named: %v and %v; want the first alone",
			gives(before), gives(after), gives(statelog.LostRead{Unread: "unexpected end"}), gives(statelog.LostRead{}))
	}
}

// A HEALTHY NODE THAT IS ONLY STOPPED IS STARTED FIRST: opened past it, a new generation would keep it from its own log
// once it is back. The verb names it, and beside it once it runs opens nothing.
//
// Mutations: open the generation where nobody runs who serves the log, while this node's rows hold nothing of it yet, or on
// a log that never held a record.
func TestAHealthyNodeThatIsStoppedIsStartedFirst(t *testing.T) {
	t.Parallel()
	n := readsPastACopy(t, "only-this-node-read")
	other := n.aged.Node.ID
	n.brokerBack(t)
	n.together(t)
	a, back := bootPresent(t, &n.aged, n.cfg)
	servesEveryLog(t, "the other node", a)
	stood := generations(a)
	leaves(t, back, other)
	stopNode(a, back)

	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	tracker := b.core.Load().log.Domain(worklet.Domain{}.Name())
	waitApplied(t, tracker)
	named := func(running *runningLog, which statelog.ReanchorCase, holds bool, stopped string) {
		t.Helper()
		stream := running.spec.Name
		ends, err := running.log.Stats(t.Context())
		if err != nil || (ends.LastSeq > 0) != holds {
			t.Fatalf("%s ends at %d (%v), want records on it: %v", stream, ends.LastSeq, err, holds)
		}
		view, err := b.ReanchorStatus(t.Context(), stream)
		if err != nil || view.Case != which || !strings.Contains(view.ReadElsewhere, other) {
			t.Fatalf("the status says %+v (%v), want case %s and %s named", view, err, which, other)
		}
		_, err = b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
			Confirm: statelog.ConfirmationOf(view.CreatedAt)})
		if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.HasPrefix(said, stopped+" running, ") {
			t.Fatalf("with the flag it says %q (%v) in case %s, want %s running first", said, err, which, stopped)
		}
		if now, err := running.log.Stats(t.Context()); err != nil || now.LastSeq != ends.LastSeq {
			t.Fatalf("a refused answer left %s ending at %d (%v), and before it at %d", stream, now.LastSeq, err, ends.LastSeq)
		}
	}
	alone := `"` + other + `" isn't`
	named(tracker, statelog.ReanchorLost, true, alone)
	goesOn := beforeItsFirstRecord(t, b, tracker)
	named(tracker, statelog.ReanchorRecreated, true, alone)
	goesOn()
	// On a log without a record so does the first node of all, which never came back from the restore: its row reads nothing.
	named(b.core.Load().log.Domain(iamdomain.Domain{}.Name()), statelog.ReanchorRecreated, false,
		`"node-a" and "`+other+`" aren't`)

	a, _ = bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node, back,", a)
	for _, running := range b.core.Load().log.running() {
		if running.runner.LostRead() != nil {
			b.core.Load().log.publishPositions(t.Context())
			answersBeside(t, b, other, running.spec.Name)
		}
	}
	servesEveryLog(t, "the node", b)
	servesEveryLog(t, "the other node, afterwards,", a)
	if now := generations(a); !maps.Equal(now, stood) {
		t.Fatalf("the other node stands at %v, want %v as before it stopped", now, stood)
	}
}

// FORCED PAST A THIRD NODE'S OLD ROWS, an empty log goes on as it is: the node that serves it neither opens a generation nor
// stops, as after the eviction that the refusal names instead of a reanchor on the third.
//
// Mutation: judge who serves the log with the rows in that the force flag gives up.
func TestForcedPastAThirdNodeAnEmptyLogGoesOn(t *testing.T) {
	t.Parallel()
	identity, away := iamdomain.Domain{}, "node-away"
	stream := identity.Stream().Name
	n := readsPastACopy(t, "only-this-node-read")
	n.brokerBack(t)
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	stood := generations(a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	asks := b.core.Load().log.Domain(identity.Name())
	waitUntil(t, 20*time.Second, "the node to ask about the empty log", func() bool { return asks.runner.LostRead() != nil })
	read := asks.runner.LostRead().Read
	if err := a.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: away, Domains: map[string]coord.DomainPosition{
		identity.Name(): {StreamCreatedAt: read.StreamCreatedAt, Seq: read.Seq, CheckpointStoredAt: read.StoredAt,
			Stood: coord.StoodIn{StreamCreatedAt: read.StreamCreatedAt, Seq: read.Seq, StoredAt: read.StoredAt}},
	}}); err != nil {
		t.Fatal(err)
	}
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	answer := ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
	said := ""
	waitUntil(t, 20*time.Second, "the refusal to say who serves the log", func() bool {
		a.core.Load().log.publishPositions(t.Context())
		_, err = b.Reanchor(t.Context(), answer)
		said, _ = statelog.Tell(err)
		return !errors.Is(err, statelog.ErrReanchorRefused) || strings.Contains(said, n.aged.Node.ID+"\" serves "+stream)
	})
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, away) || strings.Contains(said, "re-anchor") {
		t.Fatalf("past %s it says %q (%v), want its eviction named and no reanchor there", away, said, err)
	}
	answer.Force = true
	done, err := b.Reanchor(t.Context(), answer)
	if err != nil || done.Case != statelog.ReanchorServed || done.Generation != 0 {
		t.Fatalf("with the force flag = case %s in generation %d (%v), want case %s in the open one", done.Case, done.Generation, err,
			statelog.ReanchorServed)
	}
	if ends, err := asks.log.Stats(t.Context()); err != nil || ends.LastSeq != 0 {
		t.Fatalf("the answer left the empty log ending at %d (%v)", ends.LastSeq, err)
	}
	// The rows it went past still hold up every write there: they hold a record that the log doesn't.
	if res, err := a.core.Load().gate.Evict(t.Context(), GateRequest{Node: away, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict-away"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("the eviction of %s = %+v (%v), want every log to hold it", away, res, err)
	}
	a.core.Load().log.publishPositions(t.Context())
	writesIdentity(t, a, "written-on")
	servesEveryLog(t, "the other node, afterwards,", a)
	if now := generations(a); !maps.Equal(now, stood) {
		t.Fatalf("the other node stands at %v, want %v as before the answer", now, stood)
	}
}

// beforeItsFirstRecord takes the checkpoint of running's log off e's rows, as right after they were moved aside, and answers
// what puts it back and lets them go on.
func beforeItsFirstRecord(t *testing.T, e *Engine, running *runningLog) (goesOn func()) {
	t.Helper()
	s, stream := e.core.Load().log, running.spec.Name
	names := func(from, to string) {
		t.Helper()
		if err := s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), "UPDATE statelog_cursor SET stream = ? WHERE stream = ?", to, from)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	s.haltApplier(running.domain.Name())
	names(stream, stream+"_AWAY")
	return func() {
		t.Helper()
		names(stream+"_AWAY", stream)
		s.launchApplier(running.domain.Name())
	}
}

// A LOG THAT WAS BUILT ANEW, BESIDE A NODE THAT LOST ITS DISK WITH THE BROKER'S: that one starts with nothing on an empty
// log and refuses none of it. The node that still has the rows is told to give none of them up for it, and goes on with all.
//
// Mutation: let a node that holds nothing of an empty log serve it beside rows.
func TestAnEmptyNodeBesideALogBuiltAnewDropsNobodysRows(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	n.node.Stream.StoreDir = brokertest.TempDir(t)
	if err := os.RemoveAll(filepath.Dir(n.aged.Store.Path)); err != nil {
		t.Fatal(err)
	}
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the node that starts with nothing", a)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	a.core.Load().log.publishPositions(t.Context())
	b.core.Load().log.publishPositions(t.Context())
	if stats, err := b.core.Load().log.Domain(tracker).log.Stats(t.Context()); err != nil || stats.LastSeq != 0 {
		t.Fatalf("the log that was built anew ends at %d (%v), so this stages nothing", stats.LastSeq, err)
	}
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorRecreated {
		t.Fatalf("the status says %+v (%v), want case %s", view, err, statelog.ReanchorRecreated)
	}
	plan, err := b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || plan.Case != statelog.ReanchorRecreated || plan.Generation == 0 {
		t.Fatalf("the answer = %+v (%v), want case %s in a new generation", plan, err, statelog.ReanchorRecreated)
	}
	if title := taskState(t, b, "t-1").title; title != n.last {
		t.Fatalf("the node reads %q, want %q, which its rows alone had", title, n.last)
	}
}

// AN ANSWER GIVEN BEFORE THE FIRST RECORD IS APPLIED OPENS NOTHING EITHER: a node whose rows were just moved aside has no
// checkpoint yet, which alone would read as a log that was deleted and made again.
//
// Mutation: ask who serves the log only once the rows have a checkpoint.
func TestAnAnswerBeforeTheFirstRecordOpensNothing(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	s, running := b.core.Load().log, b.core.Load().log.Domain(tracker)
	waitUntil(t, 20*time.Second, "the question to name who serves the log", func() bool {
		s.publishPositions(t.Context())
		lost := running.runner.LostRead()
		return lost != nil && len(lost.ServedBy) > 0
	})
	goesOn := beforeItsFirstRecord(t, b, running)
	stood := generations(a)
	before, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	plan, answered := b.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator, Discard: true,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	a.core.Load().log.publishPositions(t.Context())
	after, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if why := answersNothing(t, a); view.Case != statelog.ReanchorServed || answered != nil || plan.Case != statelog.ReanchorServed ||
		after.LastSeq != before.LastSeq || len(why) > 0 || !maps.Equal(generations(a), stood) {
		t.Fatalf("the status says case %s; the answer = case %s in generation %d (%v); the log ends at %d, before it at %d; "+
			"the other node stands at %v, before it at %v, and refuses %v, want case %s and nothing changed there", view.Case, plan.Case,
			plan.Generation, answered, after.LastSeq, before.LastSeq, generations(a), stood, why, statelog.ReanchorServed)
	}
	goesOn()
	retitle(t, a, "op-goes-on", "t-1", "written on by the other node")
	servesEveryLog(t, "the node that answered", b)
}

// A DATA NODE THAT WAS AWAY SINCE BEFORE THE RESTORE comes back once the others went on in the generation that was open. It
// refuses its rows, and while they stand the nodes that serve the log write nothing there and say why. With its rows moved
// aside they write again, and it asks once like any other.
//
// Mutations: serve from its rows by their sequence alone; write past them; leave the way out of the alarm.
func TestANodeFromBeforeTheRestoreStopsTheWritesUntilItsRowsAreMovedAside(t *testing.T) {
	t.Parallel()
	stream, tracker := worklet.Domain{}.Stream().Name, worklet.Domain{}.Name()
	n := readsPastACopy(t)
	away := *n
	away.node.Node.ID, away.node.Store.Path = "node-away", filepath.Join(t.TempDir(), "away", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(away.node.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
		t.Fatal(err)
	}
	n.brokerBack(t)
	n.together(t)
	away.node.Stream, away.node.Coordination = n.node.Stream, n.node.Coordination

	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	for _, running := range b.core.Load().log.running() {
		if running.runner.LostRead() != nil {
			answersBeside(t, b, n.aged.Node.ID, running.spec.Name)
		}
	}
	servesEveryLog(t, "the node that answered", b)

	c, back := bootPresent(t, &away.node, n.cfg)
	quietRetention(t, c)
	if why := answersNothing(t, c); why[stream] == "" || c.StateLogHydrated(t.Context()) {
		t.Fatalf("the node that was away refuses %v, want the tracker's log, whose history isn't its rows'", why)
	}
	for _, e := range []*Engine{a, b} {
		runner := e.core.Load().log.Domain(tracker).runner
		waitUntil(t, 20*time.Second, "a node that serves the log to see those rows", func() bool {
			e.core.Load().log.publishPositions(t.Context())
			return errors.Is(runner.Truncated(), statelog.ErrLogTruncated)
		})
		title := "refused"
		_, err := e.native.Load().writer.UpdateTask(t.Context(), "op-refused-"+e.core.Load().log.nodeID, "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
		requireTruncatedRefusal(t, err, away.node.Node.ID)
		past, stands := runner.Rewound(time.Now().Add(2 * statelog.StallGrace))
		fired := statelog.Evaluate(statelog.Reading{Rewound: &past})
		if !stands || len(fired) != 1 || fired[0].Kind != statelog.KindLogTruncated ||
			!strings.Contains(fired[0].Detail, away.node.Node.ID) || !strings.Contains(fired[0].Remedy, statelog.MoveAside) ||
			!strings.Contains(fired[0].Remedy, "`crewlet retention evict`") {
			t.Fatalf("it raises %+v (%v), want log_truncated with that node and both ways", fired, stands)
		}
	}
	stopNode(c, back)

	away.drops(t, false)
	c, _ = bootPresent(t, &away.node, n.cfg)
	quietRetention(t, c)
	lost := c.core.Load().log.Domain(tracker).runner.LostRead()
	if lost == nil || !slices.Equal(lost.ServedBy, []string{n.aged.Node.ID, n.node.Node.ID}) {
		t.Fatalf("with its rows moved aside it asks %+v, want one question that names both others", lost)
	}
	for i, e := range []*Engine{a, b} {
		runner := e.core.Load().log.Domain(tracker).runner
		waitUntil(t, 20*time.Second, "a node that serves the log to write again", func() bool {
			c.core.Load().log.publishPositions(t.Context())
			e.core.Load().log.publishPositions(t.Context())
			return runner.Truncated() == nil
		})
		retitle(t, e, fmt.Sprintf("op-again-%d", i), "t-1", "written again")
	}
	if now := generations(a)[stream]; now != 0 {
		t.Fatalf("the tracker's log stands at generation %d, want the one it was in", now)
	}
}

// offersItsRows waits until e has a snapshot of the rows it stands on now, so that a node that starts takes them then,
// before it says anything of its own.
func offersItsRows(t *testing.T, e *Engine) {
	t.Helper()
	s, want := e.core.Load().log, generations(e)
	waitUntil(t, 30*time.Second, "a snapshot of the rows the node stands on", func() bool {
		m, ok := newestSnapshot(s.snapshotDir)
		for _, running := range s.running() {
			ok = ok && (!running.domain.ClaimsIdentity() ||
				m.Domains[running.domain.Name()].Generation == want[running.spec.Name])
		}
		return ok
	})
}

// takesTheRowsOf waits until b stands where a does, by the snapshot that a itself takes and offers.
func takesTheRowsOf(t *testing.T, b, a *Engine) {
	t.Helper()
	s, bs, want := a.core.Load().log, b.core.Load().log, generations(a)
	waitUntil(t, 60*time.Second, "the node to take the chosen one's rows", func() bool {
		bs.rejoinMu.Lock()
		bs.rejoinAfter = time.Time{} // it asks the fleet at each beat
		bs.rejoinMu.Unlock()
		s.publishPositions(t.Context())
		bs.publishPositions(t.Context())
		return maps.Equal(generations(b), want)
	})
}

// oneChosen stages a restore under two nodes: a, which goes on, had read the tracker past the copy and re-anchored it, and
// nothing past it of the identity log, of which the other had. It answers where a stands on each log too.
func oneChosen(t *testing.T) (*lostRead, *Engine, map[string]uint32) {
	t.Helper()
	identity := iamdomain.Domain{}.Stream().Name
	n := beforeACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	retitle(t, e, "op-both", "t-1", "both read this")
	stopNode(e, back)
	n.aged.Stream = n.node.Stream
	a, back := bootNode(t, &n.aged, n.cfg)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, a))
	waitApplied(t, a.core.Load().log.Domain(worklet.Domain{}.Name()))
	stopNode(a, back)
	n.readsOn(t, "only-one-read-this")
	n.brokerBack(t)
	n.together(t)

	a, _ = bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	s := a.core.Load().log
	waitUntil(t, 20*time.Second, "the chosen node to find its tracker past the log", func() bool {
		s.publishPositions(t.Context())
		return s.Domain(worklet.Domain{}.Name()).runner.StreamIdentity() != nil
	})
	reanchorWhatItIsAheadOn(t, a)
	servesEveryLog(t, "the chosen node", a)
	chosen := generations(a)
	if chosen[identity] != 0 || chosen[worklet.Domain{}.Stream().Name] == 0 {
		t.Fatalf("the chosen node stands at %v, want the tracker re-anchored and not the identity log", chosen)
	}
	return n, a, chosen
}

// ONLY A NODE THAT RUNS AS THE ANSWER IS GIVEN, AND SAYS THAT IT ASKS NOTHING, is evidence that a log is served: a row from
// before it stopped still names a place on the log, and an older build's row says nothing of what it asks.
//
// Mutations: take the row's age alone, or the presence alone; take a row that doesn't say for one that asks nothing.
func TestARowIsEvidenceOnlyOfANodeThatRunsAndSaysSo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	at := coord.StoreNowOn[coord.InPositions](now)
	stored := func(age time.Duration) coord.Stored[coord.InPositions] {
		return coord.StoredOn[coord.InPositions](now.Add(-age))
	}
	for name, c := range map[string]struct {
		took   coord.Stored[coord.InPositions]
		live   []statelog.Presence
		asks   *bool
		runs   bool
		asksNo bool
	}{
		"it runs and asks nothing":    {stored(time.Second), []statelog.Presence{{NodeID: "node-b"}}, new(false), true, true},
		"it runs and asks":            {stored(time.Second), []statelog.Presence{{NodeID: "node-b"}}, new(true), true, false},
		"it runs and doesn't say":     {stored(time.Second), []statelog.Presence{{NodeID: "node-b"}}, nil, true, false},
		"its row is from before":      {stored(donorRowFresh), []statelog.Presence{{NodeID: "node-b"}}, new(false), false, true},
		"it gave its presence up":     {stored(time.Second), []statelog.Presence{{NodeID: "node-c"}}, new(false), false, true},
		"nobody knows when it was so": {coord.Stored[coord.InPositions]{}, []statelog.Presence{{NodeID: "node-b"}}, new(false), false, true},
	} {
		rows := []coord.NodePositions{{NodeID: "node-b", StoredAt: c.took, Domains: map[string]coord.DomainPosition{
			"tracker": {Seq: 5, StreamCreatedAt: now, CheckpointStoredAt: now, Asks: c.asks}}}}
		peers := standingPeers(rows, "tracker", "node-a", now,
			func(row coord.NodePositions) bool { return runsNow(row, at, c.live) }, nil)
		if len(peers) != 1 || peers[0].Runs != c.runs || peers[0].AsksNothing != c.asksNo {
			t.Errorf("%s: %+v, want runs %v and asks nothing %v", name, peers, c.runs, c.asksNo)
		}
	}
}
