package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// atLine runs do inside the write of the first line that holds a mark, so a case acts at that
// very point of what it drives.
type atLine struct {
	mark []byte
	once sync.Once
	do   func()
	next io.Writer
}

func (w *atLine) Write(p []byte) (int, error) {
	if bytes.Contains(p, w.mark) {
		w.once.Do(w.do)
	}
	return w.next.Write(p)
}

// onLine has do run as the process says line, and answers whether it has. The log is the
// process's, so no such case runs beside another.
func onLine(t *testing.T, line string, do func()) (said func() bool) {
	t.Helper()
	ran := false
	logging.Configure(slog.LevelInfo, logging.FormatJSON,
		&atLine{mark: []byte(`"` + line + `"`), do: func() { ran = true; do() }, next: &stopLineBuffer{}})
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	return func() bool { return ran }
}

// standWhereTheirRowsDo holds every log's runner to the file that is open now.
func standWhereTheirRowsDo(t *testing.T, s *stateLog) {
	t.Helper()
	for _, running := range s.running() {
		at, _, _, err := statelog.CursorFor(t.Context(), s.estate().Reader(), running.spec.Name)
		if err != nil || running.runner.Reached() != at {
			t.Errorf("%s: its runner says %s over rows at %s (%v)", running.spec.Name, running.runner.Reached(), at, err)
		}
	}
}

// swapRig is a node about to put a file in place that ends before the last page it wrote, on a
// log that asked for no such thing.
type swapRig struct {
	e     *Engine
	back  *Backends
	s     *stateLog
	older string // the copy, from before that page
	page  string
	first string // a page the copy has
	own   statelog.Position
}

func (n *swapRig) read(t *testing.T) error {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := n.e.Pages().Get(ctx, n.page, statelog.FloorAt(statelog.ReadSession, n.own))
	return err
}

// putsBack puts the copy in place as an install that didn't get to open it leaves it: the file
// closed, every applier halted.
func (n *swapRig) putsBack(t *testing.T) {
	t.Helper()
	if err := store.QuiesceCopy(t.Context(), n.older); err != nil {
		t.Fatal(err)
	}
	n.s.haltAppliers()
	if err := errors.Join(n.back.Store.CloseReplicated(),
		store.AdoptFile(t.Context(), n.back.Store.ReplicatedFile(), n.older)); err != nil {
		t.Fatal(err)
	}
}

// outAtOnce holds the copies of out, and no other, to be out of service over a verdict that has them
// all sound and isn't read again: for another node, for a search and for the seats alike.
func outAtOnce(t *testing.T, e *Engine, out ...string) {
	t.Helper()
	landed(e.local)
	sound := copyVerdict{domains: map[string]domainVerdict{}}
	running := e.core.Load().log.running()
	for _, on := range running {
		sound.domains[on.domain.Name()] = domainVerdict{answers: true, gates: on.domain.GatesSeatAdmission()}
	}
	e.local.mu.Lock()
	was := e.local.slot
	e.local.slot = verdictSlot{held: heldVerdict{at: time.Now().Add(time.Hour), copyVerdict: sound}, known: true}
	e.local.mu.Unlock()
	defer func() {
		e.local.mu.Lock()
		defer e.local.mu.Unlock()
		e.local.slot = was
	}()
	seats := true
	for _, on := range running {
		name := on.domain.Name()
		want := !slices.Contains(out, name)
		seats = seats && (want || !on.domain.GatesSeatAdmission())
		b, serves := e.local.For(t.Context(), name)
		_, unanswered := e.copyUnanswered(t.Context(), name)
		_, declined := e.copyOutOfService(t.Context(), name)
		watched := len(e.local.outOfService(t.Context(), name)) == 0
		if serves != want || unanswered == want || declined == want || watched != want || want && !b.Answers(t.Context()) {
			t.Errorf("%s: served %v, answered %v, a duty goes by it %v, a watch does %v; want %v of each",
				name, serves, !unanswered, !declined, watched, want)
		}
	}
	for src, domain := range sourceDomains {
		if got := e.copies().Serves(t.Context(), src); got == slices.Contains(out, domain) {
			t.Errorf("a search of %s is answered from this node's rows: %v", src, got)
		}
	}
	if got := e.local.servesUnasked(t.Context()); got != seats {
		t.Errorf("the seats are answered from this node's rows: %v, want %v", got, seats)
	}
	if held := e.local.slot.held.domains[out[0]]; held.wrong {
		t.Error("the verdict held was written to, which others read")
	}
}

// NO LOG CLAIMS MORE THAN THE ROWS IN PLACE, from the moment others can read them: a snapshot
// taken for one log puts a healthy one back too. Right as the file is in, before any reader's
// consumer is moved, a read naming the caller's own last write is `behind` and never answers
// that there is none; an operation sent again under its id is not called one that left no row;
// and a wait begun there ends once the rows hold what it is for, neither before nor never.
//
// Mutation: open the file without [statelog.TakePlaces], and in each case the page is missing.
func TestNoLogClaimsMoreThanTheRowsASwapPutInPlace(t *testing.T) {
	for way, line := range map[string]string{"an install": "statelog_adopted", "a reopen": "statelog_estate_restored"} {
		t.Run(way, func(t *testing.T) {
			e, back, q := bootRejoinNode(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
			quietHeartbeat(n.s)
			jane, kb := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}, e.PagesStore()
			n.first = createEventually(t, kb, jane, doclet.NewPage{Container: "HOME", Title: "Before the copy", Body: "a"})
			if _, err := storetest.ReplicatedDB(t, back.Store.Replicated()).Backup(t.Context(), n.older); err != nil {
				t.Fatalf("copy the replicated estate: %v", err)
			}
			jane.OpKey = statelog.NewOpID(time.Now(), "remark")
			remark, _, err := kb.Comment(t.Context(), jane, n.first, doclet.NewComment{Body: "said once"})
			if err != nil {
				t.Fatal(err)
			}
			n.page = createEventually(t, kb, doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman},
				doclet.NewPage{Container: "HOME", Title: "After the copy", Body: "b"})
			pages := n.s.Domain(doclet.Domain{}.Name())
			n.own = pages.runner.Reached()
			if err := n.read(t); err != nil {
				t.Fatalf("beforehand the page is %v", err)
			}

			waited := make(chan error, 1)
			in := onLine(t, line, func() {
				standWhereTheirRowsDo(t, n.s)
				if pages.runner.Reached().Packed() >= n.own.Packed() {
					t.Errorf("the rows in place reach %s, so nothing here is under test", pages.runner.Reached())
				}
				go func() {
					ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
					defer cancel()
					waited <- pages.runner.WaitReached(ctx, n.own)
				}()
				var refused *statelog.Refused
				if err := n.read(t); !errors.As(err, &refused) || refused.Code != statelog.RefuseBehind {
					t.Errorf("a read of the caller's own page = %v, want %s", err, statelog.RefuseBehind)
				}
				if _, _, err := kb.Comment(t.Context(), jane, n.first, doclet.NewComment{Body: "said once"}); err != nil &&
					strings.Contains(err.Error(), "wrote no") {
					t.Errorf("the remark sent again = %v", err)
				}
				select {
				case err := <-waited:
					t.Errorf("a wait for %s ended over rows at %s (%v)", n.own, pages.runner.Reached(), err)
					waited <- err // asked for again below
				default:
				}
			})
			if way == "an install" {
				running, at, last := pushBelowTheFloor(t, e, q)
				standUpDonor(t, e, q, n.older, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last},
					running.runner.KeyedTo())
				err = e.rejoin(n.s.run, n.s)
			} else {
				n.putsBack(t)
				err = n.s.restoreEstate(n.s.run)
			}
			if err != nil || !in() {
				t.Fatalf("%s = %v, and the line was said: %v", way, err, in())
			}
			if err := <-waited; err != nil {
				t.Errorf("a wait begun in between = %v, want it over once the rows are there", err)
			}
			if err := n.read(t); err != nil {
				t.Errorf("read again to the end of its log, the page is %v", err)
			}
			again, _, err := kb.Comment(t.Context(), jane, n.first, doclet.NewComment{Body: "said once"})
			if err != nil || again.ID != remark.ID {
				t.Errorf("the remark sent again afterwards = %+v (%v), want the one it was", again, err)
			}
		})
	}
}

// A NODE THAT GOES BACK TO ITS OWN SNAPSHOT is the third way: the log that had read further
// than the snapshot, and is asked nothing, stands where its rows do right as the file is in.
func TestNoLogClaimsMoreThanTheNodesOwnSnapshot(t *testing.T) {
	n := readsPastACopy(t, "before-the-snapshot")
	other, tracker, stream := iamdomain.Domain{}.Name(), worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	for _, op := range []string{"one", "two", "three"} {
		writesIdentity(t, e, op)
	}
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
	n.trackerBack(t)
	n.drops(t, false)
	e, _ = bootNode(t, &n.node, n.cfg)
	s := e.core.Load().log
	for _, domain := range []string{tracker, other} {
		waitUntil(t, 20*time.Second, "the loop to read "+domain+" to its end", s.Domain(domain).runner.Drained)
	}
	at := s.Domain(other).runner.Reached()
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	in := onLine(t, "statelog_adopted", func() {
		standWhereTheirRowsDo(t, s)
		if now := s.Domain(other).runner.Reached(); now.Packed() >= at.Packed() {
			t.Errorf("the other log stands at %s as at %s before, so nothing here is under test", now, at)
		}
	})
	if _, err = e.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: stream, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)}); err != nil || !in() {
		t.Fatalf("it went back = %v, and the line was said: %v", err, in())
	}
}

// damaged is a node whose replicated file, put in place anew, can't say where some logs stand.
func damaged(t *testing.T, n *swapRig, logs ...*runningLog) {
	t.Helper()
	if _, err := storetest.ReplicatedDB(t, n.back.Store.Replicated()).Backup(t.Context(), n.older); err != nil {
		t.Fatal(err)
	}
	setGenerations(t, n.older, unreadablePlace, logs)
	n.putsBack(t)
}

// setGenerations has the replicated file at path, which nobody has open, say to of where logs stand.
func setGenerations(t *testing.T, path, to string, logs []*runningLog) {
	t.Helper()
	db, err := store.OpenEstate(t.Context(), store.EstateReplicated, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.Tx(t.Context(), func(tx *sql.Tx) error {
		for _, on := range logs {
			if _, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = `+to+` WHERE stream = ?`, on.spec.Name); err != nil {
				return err
			}
		}
		return nil
	}), db.Close()); err != nil {
		t.Fatal(err)
	}
}

const (
	unreadablePlace = `'g' || generation`
	readablePlace   = `CAST(substr(generation, 2) AS INTEGER)`
)

// ONE DAMAGED ROW TAKES ONE LOG, not the database: on a node alone the others are read and written
// as before, while that log answers nothing and says why. NOR DOES ITS PLACE SPEAK FOR IT ANYWHERE:
// the register's row holds the trim at its beginning, the trim publishes nothing and purges nothing
// there, no snapshot is taken, and no other log is re-anchored and no node readmitted by it.
//
// Its copy is out of service AT ONCE, whatever the verdict held says, and a read begun on the file
// before knows that it is another.
//
// Mutation: open nothing over the damaged row, and the identity log takes no write; leave out any
// one look at [statelog.Stance.Unread], and its case names the log's beginning for the rows; go by
// the verdict held alone, and that copy serves.
func TestADamagedRowTakesOneLogAlone(t *testing.T) {
	node := openRejoinNode(t)
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(t.Context(), Options{Bootstrap: &node.boot, Company: node.company, Backends: node.back, Metrics: rec})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	presentAsDataNode(t, e, e.id)
	back := node.back
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
	quietHeartbeat(n.s)
	jane := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}
	for _, title := range []string{"First", "Second", "Kept"} {
		n.page = createEventually(t, e.PagesStore(), jane, doclet.NewPage{Container: "HOME", Title: title, Body: "a"})
	}
	writesIdentity(t, e, "before")
	pages, identity := n.s.Domain(doclet.Domain{}.Name()), n.s.Domain(iamdomain.Domain{}.Name())
	n.own = pages.runner.Reached()
	var begun estate.Backend
	waitUntil(t, 20*time.Second, "the pages to be served", func() (serves bool) {
		begun, serves = e.local.For(t.Context(), pages.domain.Name())
		return serves
	})
	if begun.Replaced() {
		t.Error("a file nobody replaced is said to be another")
	}
	damaged(t, n, pages)
	if err := n.s.restoreEstate(n.s.run); err != nil || !n.s.estateOpen() {
		t.Fatalf("over one damaged row = %v, open: %v; want it open", err, n.s.estateOpen())
	}
	outAtOnce(t, e, pages.domain.Name())
	if !begun.Replaced() {
		t.Error("a read begun on the file before isn't told that it was replaced")
	}
	writesIdentity(t, e, "after")
	if got := identityWrites(t, e); got["before"] != 1 || got["after"] != 1 {
		t.Errorf("the identity log holds %v, want both writes", got)
	}
	var refused *statelog.Refused
	if err := n.read(t); !errors.As(err, &refused) || refused.Code != statelog.RefuseStoreUnreadable {
		t.Errorf("a read of the damaged log = %v, want %s", err, statelog.RefuseStoreUnreadable)
	}
	waitUntil(t, 20*time.Second, "the alarm to name the damaged log, and why", func() bool {
		halt, stands := pages.runner.Halted(time.Now())
		return stands && halt.Cause == statelog.StopUnplaced && strings.Contains(halt.Why, pages.spec.Name)
	})
	// WHAT `crewlet retention status` AND A NODE'S PAGE SHOW: the log, what it costs the agents and the way on.
	report, _ := e.RetentionReport(t.Context())
	for _, on := range report.Domains {
		switch unready := on.NotReady; {
		case on.Domain != pages.domain.Name():
			if unready != nil && unready.Code == string(statelog.RefuseStoreUnreadable) {
				t.Errorf("the report says %s of %s too: %s", unready.Code, on.Domain, unready.Detail)
			}
		case unready == nil || unready.Code != string(statelog.RefuseStoreUnreadable):
			t.Errorf("the report says %+v of the damaged log, want %s", unready, statelog.RefuseStoreUnreadable)
		default:
			for _, want := range []string{pages.spec.Name, "takes on no more agents", "put the database"} {
				if !strings.Contains(unready.Detail, want) {
					t.Errorf("the report says %q of the damaged log, want %q in it", unready.Detail, want)
				}
			}
		}
	}
	var unwritten *statelog.Unavailable
	if _, err := e.PagesStore().Create(t.Context(), jane, doclet.NewPage{Container: "HOME", Title: "Refused", Body: "a"}); !errors.As(err, &unwritten) || unwritten.Reason != statelog.ReasonStoreUnreadable {
		t.Errorf("a write to the damaged log = %v, want %s", err, statelog.ReasonStoreUnreadable)
	}
	if upTo := e.LogGenerations(t.Context()); upTo[pages.spec.Name] != statelog.MaxGeneration || upTo[identity.spec.Name] == statelog.MaxGeneration {
		t.Errorf("a backup can be of generations up to %v, want any of the damaged log alone", upTo)
	}

	if _, err := e.Backups().Take(t.Context(), filepath.Join(t.TempDir(), "backup")); !errors.Is(err, statelog.ErrNoPlace) {
		t.Errorf("a backup over the damaged row = %v, want the refusal that names it", err)
	}

	// A peer past the beginning's generation, which says nothing of rows nobody can place.
	stats, err := pages.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	later := coord.NodePositions{NodeID: "node-later", Domains: map[string]coord.DomainPosition{pages.domain.Name(): {
		StreamCreatedAt: stats.CreatedAt, Generation: 1, Seq: stats.LastSeq, CheckpointStoredAt: time.Now().UTC()}}}
	if err := back.Fleet.PutPositions(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	gauges := []string{metrics.StatelogAppliedThrough, metrics.StatelogDeferredCount}
	for _, on := range []*runningLog{pages, identity} {
		for _, name := range gauges {
			rec.Unset(name, metrics.Attrs{"domain": on.domain.Name()})
		}
	}
	n.s.publishPositions(t.Context())
	gauged := map[string]int{}
	for _, g := range rec.Read() {
		if slices.Contains(gauges, g.Name) {
			gauged[g.Attrs["domain"]]++
		}
	}
	if gauged[pages.domain.Name()] != 0 || gauged[identity.domain.Name()] != len(gauges) {
		t.Errorf("of the damaged log %d gauges say how far it is, and of the other %d, want none and %d: a place nobody knows is no 0",
			gauged[pages.domain.Name()], gauged[identity.domain.Name()], len(gauges))
	}
	row, _, err := n.s.fleet.PositionsOf(t.Context(), n.s.nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if at := row.Domains[pages.domain.Name()]; !at.Unplaced || at.Asks != nil || at.Seq != 0 || at.Generation != 0 || !at.StreamCreatedAt.IsZero() ||
		row.Domains[identity.domain.Name()].Seq == 0 || row.Domains[identity.domain.Name()].Unplaced {
		t.Errorf("the register's row has the damaged log at %+v and the identity log at %+v, want the first alone to say no place, "+
			"no stream and not whether it asks", at, row.Domains[identity.domain.Name()])
	}
	if err := pages.runner.StreamIdentity(); err == nil || errors.Is(err, statelog.ErrGenerationPassed) ||
		errors.Is(err, statelog.ErrAheadOfLog) || errors.Is(err, statelog.ErrStreamRecreated) {
		t.Errorf("after a beat the log is %v, want what couldn't be read and no verdict", err)
	}
	later.Domains = nil
	if err := back.Fleet.PutPositions(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	// Nor is it passed by the floor it published itself, from the generation its rows were at.
	own := coord.TrimFloor{Domain: pages.domain.Name(), Generation: 1, RemovedFrom: stats.CreatedAt, At: time.Now().UTC(), By: n.s.nodeID}
	if err := coordtest.SetFloor(t.Context(), back.Fleet, own); err != nil {
		t.Fatal(err)
	}
	n.s.publishPositions(t.Context())
	if err := pages.runner.StreamIdentity(); err == nil || errors.Is(err, statelog.ErrGenerationPassed) {
		t.Errorf("after a beat over this node's own floor the log is %v, want what couldn't be read", err)
	}
	own.Generation = 0
	if err := coordtest.SetFloor(t.Context(), back.Fleet, own); err != nil {
		t.Fatal(err)
	}

	copies := n.s.judgeCopy(t.Context()).domains
	if at := copies[pages.domain.Name()]; !at.wrong || at.why != statelog.RefuseStoreUnreadable || copies[identity.domain.Name()].wrong {
		t.Errorf("the copies are judged %+v, want the damaged log's alone out of service, as unreadable", copies)
	}
	trim := e.retention.Load()
	// The verdict held may still be that of the closed file, which has every copy out.
	waitUntil(t, 20*time.Second, "the damaged log's copy alone to be out of service for the trim's duty", func() bool {
		_, out := trim.copies(t.Context(), pages.domain.Name())
		_, other := trim.copies(t.Context(), identity.domain.Name())
		return out && !other
	})
	published, _, err := back.Fleet.Floor(t.Context(), pages.domain.Name())
	if err != nil {
		t.Fatal(err)
	}
	shared, err := trim.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if at, err := trim.domain(t.Context(), pages, shared); err == nil {
		t.Errorf("the trim of the damaged log = %s, want none", at)
	}
	if after, _, err := back.Fleet.Floor(t.Context(), pages.domain.Name()); !after.At.Equal(published.At) || err != nil {
		t.Errorf("a floor was published for it: %+v after %+v (%v)", after, published, err)
	}
	if h := n.s.registered()[pages.domain.Name()].Health(); h.Drained || h.Healthy(time.Now(), statelog.DeferredSince{}) {
		t.Errorf("a snapshot goes by %+v, want nothing it can vouch for", h)
	}
	if _, err := e.reanchoredElsewhere(t.Context(), identity); err == nil || !strings.Contains(err.Error(), pages.spec.Name) {
		t.Errorf("what a reanchor of the identity log is judged by = %v, want the damaged log unread", err)
	}
	var unjudged *ReadmissionUnjudged
	for _, force := range []bool{false, true} { // which goes past a generation, never past not knowing it
		if _, err := n.s.Readmissible(t.Context(), "node-away", force); !errors.As(err, &unjudged) || unjudged.Log != pages.domain.Name() ||
			!errors.Is(err, statelog.ErrNoPlace) || !strings.Contains(err.Error(), pages.spec.Name) {
			t.Errorf("a readmission, force %v = %v, want it unjudged over the damaged log's row, and the log named", force, err)
		}
	}
	// NOR IS THIS NODE'S SNAPSHOT SAID TO HOLD NO MORE than rows nobody can place.
	if _, _, err := e.OwnSnapshotStatus(t.Context(), pages.spec.Name); !errors.Is(err, statelog.ErrNoPlace) {
		t.Errorf("a look at the way back to this node's snapshot = %v, want it refused over the damaged log's row", err)
	}
	// WHAT A REMOVAL SAYS OF IT names the log and where the way on is said, in no driver's words.
	for _, on := range n.s.Holders(t.Context(), nil) {
		said := removalSays(on.unread)
		if on.log == pages.domain.Name() && (!strings.Contains(said, pages.spec.Name) || !strings.Contains(said, "`log_stopped`") ||
			strings.Contains(said, "statelog:")) {
			t.Errorf("who has all of the damaged log is told as %q, want the log and the way on", said)
		}
	}

	if slices.ContainsFunc(trim.floorSubjects(), func(of floorSubject) bool { return of.domain == pages.domain }) {
		t.Error("its floor is looked for at a generation nobody knows")
	}
	n.s.lostEmail.looking.Lock()
	unlooked := n.s.lookAt(t.Context(), pages, nil, stats)
	n.s.lostEmail.looking.Unlock()
	if unlooked == nil || !strings.Contains(unlooked.Error(), pages.spec.Name) {
		t.Errorf("whether such a log lost what the node had read = %v, want it unread", unlooked)
	}
	// Two names a trim of the beginning's generation was licensed to remove, if the rows were of it.
	if err := storetest.ReplicatedDB(t, back.Store.Replicated()).Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT OR IGNORE INTO statelog_consumed (stream, position, stored_at)
			VALUES (?, 1, 1), (?, 2, 1)`, pages.spec.Name, pages.spec.Name)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: pages.domain.Name(), TrimTo: 3, Floor: 3,
		RemovedFrom: pages.runner.Stance().KeyedTo, At: time.Now().UTC(), By: n.s.nodeID}); err != nil {
		t.Fatal(err)
	}
	if swept, err := n.s.consumedNames()[pages.domain.Name()](t.Context()); swept != 0 || err != nil {
		t.Errorf("%d names of its records were removed (%v), want none", swept, err)
	}

	// READ AGAIN BY ITS LOOP, in place, once the row can be.
	n.s.haltAppliers()
	if err := back.Store.CloseReplicated(); err != nil {
		t.Fatal(err)
	}
	if _, err := statelog.CursorsInFile(t.Context(), back.Store.ReplicatedFile()); !errors.Is(err, statelog.ErrNoPlace) {
		t.Errorf("a copy with the damaged row was read as whole (%v), and a snapshot is one", err)
	}
	setGenerations(t, back.Store.ReplicatedFile(), readablePlace, []*runningLog{pages})
	if err := n.s.restoreEstate(n.s.run); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 20*time.Second, "the page to be read again", func() bool { return n.read(t) == nil })
}

// THE IDENTITY LOG IS NO EXCEPTION: rows nobody can place in it answer for no caller, a peer that is
// asked instead must hold what this node had, and the lag grows from the next beat on, so whatever
// goes by it alone ends too. A token bound to no seat goes on, since a node is mended through one.
// All of it is over once the row reads.
//
// Mutations: refuse that token too; read them as they are; ask a peer from the log's beginning; keep the last lag read;
// say of a log without a place that it asks nothing.
func TestAnIdentityLogOfNoKnownPlaceAnswersForNobody(t *testing.T) {
	e, back, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
	quietHeartbeat(n.s)
	writesIdentity(t, e, "before")
	identity := n.s.Domain(iamdomain.Domain{}.Name())
	ask := func() error {
		_, err := e.SessionRows().Resolve(t.Context(), callerLineage, callerPerson)
		return err
	}
	if err := ask(); err != nil {
		t.Fatalf("beforehand a caller's rows are %v", err)
	}
	before := e.core.Load().iamReader.Through()
	// The usage log at a generation of its own, which a place nobody can read isn't a return from.
	days := n.s.Domain(usage.Domain{}.Name())
	n.s.haltAppliers()
	at := days.runner.Committed()
	at.Generation = 3
	if err := days.runner.Rejoined(at, days.runner.KeyedTo(), days.runner.KeyedTo()); err != nil {
		t.Fatal(err)
	}
	seedCheckpoint(t, back, days) // nothing was written to it, so it has no row to damage
	damaged(t, n, identity, days)
	if err := n.s.restoreEstate(n.s.run); err != nil {
		t.Fatal(err)
	}
	outAtOnce(t, e, identity.domain.Name(), days.domain.Name())
	if err := ask(); !errors.Is(err, statelog.ErrStoreUnreadable) {
		t.Errorf("a caller's rows = %v, want nothing answered", err)
	}
	if bound, err := e.BoundSeat(t.Context(), "token:ops"); err != nil || bound.Found {
		t.Errorf("a token no row binds = %+v (%v), want it to act as itself", bound, err)
	}
	if at := e.core.Load().iamReader.Through(); at != before || before.At.Seq == 0 {
		t.Errorf("a peer is asked for rows through %s, want what this node had, %s", at.At, before.At)
	}
	n.s.observeUsageGenerations(nil)
	if seen := *n.s.usageSeen.Load(); seen[n.s.nodeID] != 3 {
		t.Errorf("this node's usage is seen at %v, want the generation it had, 3", seen)
	}
	n.s.publishPositions(t.Context())
	row, _, err := n.s.fleet.PositionsOf(t.Context(), n.s.nodeID)
	if at := row.Domains[days.domain.Name()]; err != nil || !at.Unplaced || at.Asks != nil {
		t.Errorf("the register's row has the usage log at %+v (%v), want no place, and not whether it asks", at, err)
	}
	if lag := identity.lagAt(time.Now().Add(2 * statelog.StallGrace)); lag <= statelog.StallGrace {
		t.Errorf("its lag two graces after a beat is %s, want it past one", lag)
	}

	n.s.haltAppliers()
	if err := back.Store.CloseReplicated(); err != nil {
		t.Fatal(err)
	}
	setGenerations(t, back.Store.ReplicatedFile(), readablePlace, []*runningLog{identity, days})
	if err := n.s.restoreEstate(n.s.run); err != nil {
		t.Fatal(err)
	}
	if err := ask(); err != nil {
		t.Errorf("once the row reads, a caller's rows are %v", err)
	}
}

// A FILE THAT CAN SPEAK FOR NO LOG STAYS CLOSED to everybody, and is opened by a later try, as
// one that couldn't be opened at all is.
//
// Mutation: open it all the same, and every log is said to stand at its beginning.
func TestAFileWithoutAReadablePlaceStaysClosed(t *testing.T) {
	e, back, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
	quietHeartbeat(n.s)
	jane := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}
	n.page = createEventually(t, e.PagesStore(), jane, doclet.NewPage{Container: "HOME", Title: "Kept", Body: "a"})
	n.own = n.s.Domain(doclet.Domain{}.Name()).runner.Reached()
	// Each has a row to damage, which a log that nothing was written to has not.
	for _, on := range n.s.running() {
		seedCheckpoint(t, back, on)
	}
	damaged(t, n, n.s.running()...)
	stood := map[string]statelog.Position{}
	for _, running := range n.s.running() {
		stood[running.spec.Name] = running.runner.Reached()
	}
	if err := n.s.restoreEstate(n.s.run); !errors.Is(err, statelog.ErrEstateNotRestored) || n.s.estateOpen() {
		t.Fatalf("= %v with the file open: %v, want %v and it closed", err, n.s.estateOpen(), statelog.ErrEstateNotRestored)
	}
	if err := n.read(t); err == nil {
		t.Fatal("a read was answered with no file open")
	}
	for _, running := range n.s.running() {
		if at := running.runner.Reached(); at != stood[running.spec.Name] {
			t.Errorf("%s went from %s to %s in a file that isn't open", running.spec.Name, stood[running.spec.Name], at)
		}
	}
	setGenerations(t, back.Store.ReplicatedFile(), readablePlace, n.s.running())
	if err := n.s.restoreEstate(n.s.run); err != nil {
		t.Fatalf("the next try = %v", err)
	}
	waitUntil(t, 20*time.Second, "the page to be read again", func() bool { return n.read(t) == nil })
}

// seedCheckpoint has on's rows say where they stand if they say nothing yet: at the beginning.
func seedCheckpoint(t *testing.T, back *Backends, on *runningLog) {
	t.Helper()
	if err := storetest.ReplicatedDB(t, back.Store.Replicated()).Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at)
			VALUES (?, 0, 0, ?, 0) ON CONFLICT (stream) DO NOTHING`, on.spec.Name, on.runner.StreamCreatedAt().UnixMicro())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A RESTART DOESN'T REPAIR SUCH A ROW, as `log_stopped` says. What it says to do instead does: the database is put aside,
// and the node reads its logs again.
//
// Mutation: put the database back rather than aside, and the page is never read.
func TestANodeStartsWithoutTheDamagedDatabase(t *testing.T) {
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	jane := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}
	page := createEventually(t, e.PagesStore(), jane, doclet.NewPage{Container: "HOME", Title: "Kept", Body: "a"})
	pages := e.core.Load().log.Domain(doclet.Domain{}.Name())
	file := n.back.Store.ReplicatedFile()
	e.StopInstead()
	e.Stop(context.Background())
	if err := n.back.Store.CloseReplicated(); err != nil && !errors.Is(err, store.ErrNoEstate) {
		t.Fatal(err)
	}
	setGenerations(t, file, unreadablePlace, []*runningLog{pages})
	e = n.start(t)
	if why := e.core.Load().log.Domain(pages.domain.Name()).runner.Lost(); why == nil {
		t.Fatal("the node started as if its row could be read")
	}
	e.StopInstead()
	e.Stop(context.Background())
	if err := n.back.Store.CloseReplicated(); err != nil && !errors.Is(err, store.ErrNoEstate) {
		t.Fatal(err)
	}
	for _, side := range []string{"", "-wal"} {
		if err := os.Rename(file+side, file+side+".aside"); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	e = n.start(t)
	waitUntil(t, 30*time.Second, "the page to be read from the log again", func() bool {
		_, err := e.Pages().Get(t.Context(), page, statelog.FloorAt(statelog.ReadSession, statelog.Position{}))
		return err == nil
	})
}
