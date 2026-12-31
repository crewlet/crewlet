package main

import (
	"bytes"
	"context"
	"database/sql"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// evictionLog is one identity-claiming log's eviction table, as its domain
// reads it: through the node's replicated estate, which every log applies to.
type evictionLog interface {
	Name() string
	Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error)
}

// AN EVICTION IS WRITTEN AS WHOEVER PRESSED IT, ON EVERY LOG THE TRIM COUNTS
// NODES ON — through the gate this binary hands the API ([nodeGate]).
//
// Two failures. The route gave the gate nothing about its caller, so every
// record, and the row `crewlet retention` prints as "evicted by", named THIS
// NODE's writer. And the gate was the TRACKER's writer, writing the tracker's
// log alone, so every other log counted the evicted node for ever. Mutation:
// hand the API the tracker's writer again, or drop the caller from the
// request, and a log either holds no row or names the node; drop the
// credential from the party a log's writer acts as, and that log's record
// does not carry it.
func TestAnEvictionIsWrittenAsWhoPressedItOnEveryLog(t *testing.T) {
	t.Parallel()
	e := bootedEngine(t)
	gate := nodeGate(e)
	if gate == nil {
		t.Fatal("the engine holds no node gate, so the case would certify nothing")
	}

	// A PERSON THROUGH A MACHINE TOKEN, so the author a log records and the
	// credential they pressed it through are two different values, and a
	// wiring that put one where the other goes is caught.
	by := iam.Principal{ID: uuid.New(), Login: "jane.doe", Kind: iam.KindPerson,
		Stage: iam.StageActive, Via: "pat:0192f00d-0000-7000-8000-00000000000a",
		Grants: []iam.Grant{iam.GrantAdmin}}
	res, err := gate.Evict(t.Context(), engine.GateRequest{
		Node: "node-9", OpID: statelog.NewOpID(time.Now(), "evict-node-9"), By: by,
	})
	if err != nil || !res.Complete() {
		t.Fatalf("evict: %v (%+v)", err, res)
	}

	// EVERY IDENTITY-CLAIMING LOG, read off the register rather than named:
	// a log this build adds is checked here from the change that registers
	// it, where a list written again here answered for the logs it named and
	// left the newest unchecked.
	var logs []evictionLog
	for _, domain := range identityLogs(t) {
		log, lists := domain.(evictionLog)
		if !lists {
			t.Fatalf("the %s log claims identity and cannot list who is evicted "+
				"on it", domain.Name())
		}
		logs = append(logs, log)
	}
	var answered, want []string
	for _, d := range res.Domains {
		answered = append(answered, d.Domain)
	}
	for _, log := range logs {
		want = append(want, log.Name())
	}
	slices.Sort(answered)
	slices.Sort(want)
	if !slices.Equal(answered, want) {
		t.Fatalf("the gesture answered for %v, want every identity-claiming log %v",
			answered, want)
	}

	// THE RECORD ITSELF, which is what every other node applies: the author
	// and the credential they acted through, on every log.
	author := iam.ActorFor(by).Name
	for _, d := range res.Domains {
		record := gateRecord(t, e, d.Stream, d.OpID)
		for _, want := range []string{
			`"actor":"` + author + `"`, `"operator_id":"` + by.Via + `"`,
		} {
			if !bytes.Contains(record, []byte(want)) {
				t.Errorf("%s's eviction record does not carry %s: %s", d.Domain,
					want, record)
			}
		}
	}
	for _, log := range logs {
		for deadline := time.Now().Add(10 * time.Second); ; {
			rows, err := log.Evictions(t.Context(), e.Backends().Store.Replicated().Reader())
			if err != nil {
				t.Fatalf("read %s's evictions: %v", log.Name(), err)
			}
			if len(rows) == 1 {
				if rows[0].NodeID != "node-9" || rows[0].By != author {
					t.Errorf("%s records the eviction of %s by %q, want %q — the "+
						"person who pressed it", log.Name(), rows[0].NodeID,
						rows[0].By, author)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the eviction never applied on %s: %+v", log.Name(), rows)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// A REANCHOR IS PUBLISHED AS WHOEVER RAN IT.
//
// The generation record is what every OTHER node applies into its audit row
// of the reanchor, and it was published through this node's own writer — so
// every peer recorded the node as having declared the log's history
// unreachable, while the node that ran it recorded the person. It is published
// as the operator now: the author in the field the record always had, and
// their credential as the operator id every tracker record carries. Read off
// the log itself, because what a peer applies is the record and not this
// node's row. Mutation: publish through the node's own writer, or drop the
// credential from the facts, and the record names the node.
func TestAReanchorIsPublishedAsWhoRanIt(t *testing.T) {
	t.Parallel()
	e := bootedEngineAt(t, reanchorCompanyYAML, time.Now())
	stream := worklet.Domain{}.Stream().Name
	before := cursorGenerations(t, e)
	view := rebuiltLog(t, e, worklet.Domain{}.Stream())

	by := iam.Actor{Name: "jane.doe", Kind: iam.ActorOperator,
		OperatorID: "pat:0192f00d-0000-7000-8000-00000000000a"}
	if _, err := e.Reanchor(t.Context(), engine.ReanchorRequest{
		Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: by,
	}); err != nil {
		t.Fatalf("reanchor: %v", err)
	}

	// ONLY THIS LOG'S CURSOR MOVED. Every other domain's is in a number
	// space none of this log's positions belongs to.
	after := cursorGenerations(t, e)
	for log, generation := range before {
		switch {
		case log == stream && after[log] != generation+1:
			t.Errorf("the re-anchored log is at generation %d, want %d",
				after[log], generation+1)
		case log != stream && after[log] != generation:
			t.Errorf("re-anchoring %s moved %s from generation %d to %d",
				stream, log, generation, after[log])
		}
	}

	broker, ok := e.Backends().Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the engine's queue is %T, not the embedded broker", e.Backends().Queue)
	}
	log, err := broker.DomainLog(t.Context(), stream)
	if err != nil {
		t.Fatalf("open the tracker log: %v", err)
	}
	last, err := log.End(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	for seq := last; seq > 0; seq-- {
		_, payload, _, present, err := log.At(t.Context(), seq)
		if err != nil {
			t.Fatalf("read record %d: %v", seq, err)
		}
		if !present || !bytes.Contains(payload, []byte(`"op":"generation"`)) {
			continue
		}
		// THE BODY, past the frame's signature, which is binary.
		body := payload[max(bytes.IndexByte(payload, '{'), 0):]
		for _, want := range []string{`"reanchored_by":"jane.doe"`,
			`"actor":"jane.doe"`, `"actor_kind":"operator"`,
			`"operator_id":"pat:0192f00d-0000-7000-8000-00000000000a"`} {
			if !bytes.Contains(body, []byte(want)) {
				t.Errorf("the generation record does not carry %s: %s", want, body)
			}
		}
		return
	}
	t.Fatal("the reanchor published no generation record")
}

// AND A REANCHOR THAT NAMES NOBODY IS REFUSED before it touches anything: it
// is the one gesture that declares a log's history unreachable, and an audit
// row naming nobody is the one it would leave on every data node.
//
// ON A LOG THERE IS SOMETHING TO RE-ANCHOR, so the refusal is about the name
// and nothing else: the same request naming somebody then runs.
func TestAReanchorNamingNobodyIsRefused(t *testing.T) {
	t.Parallel()
	e := bootedEngine(t)
	stream := worklet.Domain{}.Stream().Name
	view := rebuiltLog(t, e, worklet.Domain{}.Stream())
	confirm := statelog.ConfirmationOf(view.CreatedAt)

	_, err := e.Reanchor(t.Context(), engine.ReanchorRequest{Stream: stream, Confirm: confirm})
	if err == nil || !strings.Contains(err.Error(), "who ran it") {
		t.Fatalf("a reanchor naming nobody answered %v, want a refusal saying "+
			"who has to be named", err)
	}
	if again, err := e.ReanchorStatus(t.Context(), stream); err != nil ||
		again.Generation != view.Generation || again.Case != statelog.ReanchorRecreated {
		t.Fatalf("after the refusal the log stands at generation %d with case %q "+
			"(%v), want %d and still %q — the refusal touched it",
			again.Generation, again.Case, err, view.Generation, statelog.ReanchorRecreated)
	}
	if _, err := e.Reanchor(t.Context(), engine.ReanchorRequest{
		Stream: stream, Confirm: confirm,
		By: iam.Actor{Name: "jane.doe", Kind: iam.ActorOperator, OperatorID: "token:ops"},
	}); err != nil {
		t.Fatalf("the same reanchor naming somebody was refused too, so the "+
			"first refusal was not about the name: %v", err)
	}
}

// THE OPERATOR'S OWN WAY BESIDE A DAMAGED TRIM ROW OF ANOTHER LOG, against a real node: the command first without a confirmation, then
// with the one it printed. BOTH ANSWERS SAY ONCE THAT NO NODE STARTS NOW, the first above all, since it's read before anybody stops one.
//
// Mutations: leave it out of the status; leave it out of what the command prints; say it only for the asked log's own row.
func TestTheReanchorCommandSaysThatNoNodeStartsBesideADamagedRow(t *testing.T) {
	t.Parallel()
	boot := bootstrapFor(t, reservePort(t))
	company, err := config.ParseCompany([]byte(companyYAML))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	e, err := engine.New(t.Context(), engine.Options{Bootstrap: boot, Company: company})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	surface, err := serveNode(t, boot, e)
	if err != nil {
		t.Fatalf("serveAPI: %v", err)
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	base := bootstrapForURL(t, "http://127.0.0.1:"+strconv.Itoa(boot.API.Port))

	conn, ok := e.Backends().Queue.(interface{ Conn() *nats.Conn })
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend", e.Backends().Queue)
	}
	js, err := natsjs.New(conn.Conn())
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rows, err := js.KeyValue(t.Context(), "crewlet_statelog_positions")
	if err != nil {
		t.Fatalf("open the bucket of the trim's rows: %v", err)
	}
	if _, err = rows.Put(t.Context(), coord.FloorKey(doclet.Domain{}.Name()), []byte("not a floor")); err != nil {
		t.Fatalf("damage the trim's row: %v", err)
	}

	tracker := worklet.Domain{}.Stream()
	created := regexp.MustCompile(`was created at (\S+)\.\n`)
	says := "The trim's row for " + doclet.Domain{}.Stream().Name + " is damaged, and no data node starts while it's there"
	asks := func(state, answers string) {
		t.Helper()
		confirm := ""
		for _, asked := range []string{"without a confirmation", "with the one it printed"} {
			args := []string{"retention", "reanchor", base, "-stream", tracker.Name}
			if confirm != "" {
				args = append(args, "-confirm", confirm)
			}
			stdout, stderr, err := cli(t, args...)
			if err == nil {
				t.Fatalf("%s, %s: the node goes on:\n%s", state, asked, stdout)
			}
			said := stdout + stderr + err.Error()
			if !strings.Contains(said, answers) {
				t.Fatalf("the premise: %s, %s, it answers\n%s\nwant %q in it", state, asked, said, answers)
			}
			if n := strings.Count(said, says); n != 1 {
				t.Errorf("%s, %s: it says %d times that no node starts, want once:\n%s", state, asked, n, said)
			}
			if at := created.FindStringSubmatch(stdout); at != nil {
				confirm = at[1]
			} else if confirm == "" {
				t.Fatalf("%s: the command prints no instant to confirm:\n%s", state, stdout)
			}
		}
	}
	if res, err := nodeGate(e).Evict(t.Context(), engine.GateRequest{Node: "node-9", OpID: statelog.NewOpID(time.Now(), "evict-node-9"),
		By: iam.Principal{ID: uuid.New(), Login: "jane.doe", Kind: iam.KindPerson, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}},
	}); err != nil { // the damaged row's own log refuses it, and the wait below is for this one
		t.Fatalf("write a record that the rows follow the log from: %+v, %v", res, err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) { //fixedwait:liveness
		view, err := e.ReanchorStatus(t.Context(), tracker.Name)
		if err == nil && view.Refusal != "" {
			break
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline: the case fails on it
			t.Fatalf("the premise: the node never read as following its log: %+v, %v", view, err)
		}
	}
	asks("a log that is whole", "nothing to re-anchor")

	view := rebuiltLog(t, e, tracker)
	if err = e.Backends().Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): {Seq: 5, AppliedThrough: 5, Generation: view.Generation + 1,
			StreamCreatedAt: view.CreatedAt}}}); err != nil {
		t.Fatalf("publish node-b's row: %v", err)
	}
	asks("one that another node re-anchored", `"node-b" has already re-anchored`)
}

// gateRecord is the record one log holds under a gate's operation id, as the
// broker stores it — its signed frame, whose JSON body is carried verbatim.
func gateRecord(t *testing.T, e *engine.Engine, stream, opID string) []byte {
	t.Helper()
	broker, ok := e.Backends().Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the engine's queue is %T, not the embedded broker", e.Backends().Queue)
	}
	log, err := broker.DomainLog(t.Context(), stream)
	if err != nil {
		t.Fatalf("open %s: %v", stream, err)
	}
	last, err := log.End(t.Context())
	if err != nil {
		t.Fatalf("read %s's end: %v", stream, err)
	}
	for seq := last; seq > 0; seq-- {
		_, payload, _, present, err := log.At(t.Context(), seq)
		if err != nil {
			t.Fatalf("read %s record %d: %v", stream, seq, err)
		}
		if present && bytes.Contains(payload, []byte(`"op_id":"`+opID+`"`)) {
			return payload
		}
	}
	t.Fatalf("%s holds no record under the gate's operation %s", stream, opID)
	return nil
}

// bootedEngine is one node running the fixture company on its own store and
// embedded broker.
func bootedEngine(t *testing.T) *engine.Engine {
	t.Helper()
	return bootedEngineAt(t, companyYAML, time.Time{})
}

// reanchorCompanyYAML is companyYAML with a unit whose project and knowledge
// space a boot at an activation files on the tracker's and the knowledge
// base's logs — so more than one log holds a cursor before anything else
// writes, and a reanchor moving a log it did not name could be seen.
const reanchorCompanyYAML = companyYAML + `units:
  - name: Engineering
    id: engineering
    project: ENG
    space: ENG
`

// bootedEngineAt is [bootedEngine] over doc, booted at the activation instant
// activatedAt — zero for a company no activation has named.
func bootedEngineAt(t *testing.T, doc string, activatedAt time.Time) *engine.Engine {
	t.Helper()
	company, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	e, err := engine.New(t.Context(), engine.Options{Bootstrap: bootstrapFor(t, 0),
		Company: company, ActivatedAt: activatedAt})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	return e
}

// rebuiltLog deletes one domain's log under the running node and creates it
// again empty — the log a reanchor exists for — and waits until the node says
// a reanchor would follow it, answering what it says.
func rebuiltLog(t *testing.T, e *engine.Engine, spec statelog.StreamSpec) engine.ReanchorView {
	t.Helper()
	q, ok := e.Backends().Queue.(interface{ Conn() *nats.Conn })
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend — there is no "+
			"broker to rebuild a log on", e.Backends().Queue)
	}
	js, err := natsjs.New(q.Conn())
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteStream(t.Context(), spec.Name); err != nil {
		t.Fatalf("delete %s: %v", spec.Name, err)
	}
	// The broker keeps creation instants at nanosecond precision and the
	// identity compares microseconds; a rebuild inside the same microsecond
	// as the create would compare equal, so it waits one out.
	time.Sleep(2 * time.Millisecond)
	if _, err := js.CreateStream(t.Context(), natsjs.StreamConfig{
		Name: spec.Name, Subjects: spec.Subjects,
		MaxBytes: 16 << 20, Duplicates: spec.Duplicates,
	}); err != nil {
		t.Fatalf("rebuild %s: %v", spec.Name, err)
	}
	var view engine.ReanchorView
	for deadline := time.Now().Add(20 * time.Second); ; {
		view, err = e.ReanchorStatus(t.Context(), spec.Name)
		if err == nil && view.Case == statelog.ReanchorRecreated {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("the rebuilt %s never read as recreated: %+v, %v", spec.Name, view, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// cursorGenerations is every log's applied generation on one node.
func cursorGenerations(t *testing.T, e *engine.Engine) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	if err := e.Backends().Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(),
			`SELECT stream, generation FROM statelog_cursor`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var stream string
			var generation int64
			if err := rows.Scan(&stream, &generation); err != nil {
				return err
			}
			out[stream] = generation
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	if len(out) < 2 {
		t.Fatalf("precondition: the node holds %d cursor(s), so a reanchor "+
			"moving more than its own log could not be seen", len(out))
	}
	return out
}
