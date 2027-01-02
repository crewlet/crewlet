package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fakeRetentionNode answers the retention read and the two gate routes, recording
// what it was asked for.
type fakeRetentionNode struct {
	server *httptest.Server

	// report is served as the WRITER'S OWN TYPE, encoded as the node
	// encodes it, never as JSON typed here: a fixture spelling this
	// command's idea of the shape agrees with the command whatever the
	// node sends, and that is how `status` came to decode nothing from any
	// real node while every case here passed.
	report *statelog.Report

	acked    map[string]string
	gated    string
	confirm  string
	gateKind string

	// gateQuery is everything the last gate request carried, and
	// gateResult what the gate answers with — every log applied when nil.
	// gateErr, when it is one of the gate's refusals, is answered instead.
	gateQuery  url.Values
	gateResult *engine.GateResult
	gateErr    error

	// hangUp makes a gate request go unanswered: the connection is closed
	// with no response.
	hangUp bool

	// checked, when set, is what an eviction comes to here. Nil is one that no log loses anything by.
	checked *engine.EvictionCheck

	// gateReply, when set, writes the gate's whole response instead of the
	// route's renderer — what something in front of the node sends.
	gateReply func(w http.ResponseWriter)

	// mu guards the gate fields for a reader that no response synchronises
	// with — a request [fakeRetentionNode.hangUp] never answered.
	mu sync.Mutex
}

// lastGate is the query the last gate request carried, read under the lock.
func (n *fakeRetentionNode) lastGate() url.Values {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.gateQuery
}

func newFakeRetentionNode(t *testing.T) *fakeRetentionNode {
	t.Helper()
	n := &fakeRetentionNode{}
	logs := identityLogs(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /query/retention", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := n.report
		if body == nil {
			body = blockedReport()
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("POST /worklet/retention/ack", func(w http.ResponseWriter, r *http.Request) {
		n.acked = map[string]string{
			"stream":   r.URL.Query().Get("stream"),
			"position": r.URL.Query().Get("position"),
			"taken_at": r.URL.Query().Get("taken_at"),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stream": r.URL.Query().Get("stream"), "position": 918100000,
			"generation": 2, "taken_at": r.URL.Query().Get("taken_at"),
		})
	})
	for _, verb := range []string{"evict", "readmit"} {
		mux.HandleFunc("POST /worklet/retention/"+verb+"/{node}",
			func(w http.ResponseWriter, r *http.Request) {
				n.mu.Lock()
				n.gated, n.confirm = r.PathValue("node"), r.URL.Query().Get("confirm")
				n.gateKind = verb
				n.gateQuery = r.URL.Query()
				n.mu.Unlock()
				if n.gateReply != nil {
					n.gateReply(w)
					return
				}
				if r.URL.Query().Get(authz.DryRunQuery) == "true" && !n.hangUp && n.gateErr == nil {
					w.Header().Set("Content-Type", "application/json")
					found := engine.EvictionCheck{AllRead: true}
					if n.checked != nil {
						found = *n.checked
					}
					found.Node = r.PathValue("node")
					_ = json.NewEncoder(w).Encode(api.RenderEvictionCheck(found))
					return
				}
				if n.hangUp {
					// NO ANSWER AT ALL: the connection goes the way a
					// client timeout or a dropped link takes it.
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
						}
					}
					return
				}
				opID := r.URL.Query().Get("op_id")
				if opID == "" {
					opID = statelog.NewOpID(time.Now(), verb+"-"+r.PathValue("node"))
				}
				w.Header().Set("Content-Type", "application/json")
				// A REFUSAL, RENDERED BY THE ROUTE'S OWN RENDERER, so the
				// actions this command turns into flags are the ones a real
				// node sends.
				// Written through [api.GateRefusal.Write], as the route
				// writes it, so a 503 carries its Retry-After beside the
				// envelope rather than a body this fake encoded itself.
				if refusal, ok := api.RenderGateRefusal(r.PathValue("node"),
					opID, n.gateErr); ok {
					refusal.Write(w)
					return
				}
				result := engine.GateResult{Node: r.PathValue("node"), OpID: opID,
					Domains: everyLogApplied(logs, opID, verb, r.PathValue("node"))}
				if n.gateResult != nil {
					result.Domains, result.ReadKnown = n.gateResult.Domains, n.gateResult.ReadKnown
				}
				// THE ROUTE'S OWN RENDERER, never a copy of it here: the copy
				// this replaced claimed it "cannot drift" and already sent a
				// position for an unknown log that no node sends.
				_ = json.NewEncoder(w).Encode(api.RenderGate(verb == "evict", result))
			})
	}
	n.server = httptest.NewServer(asEngine(mux))
	t.Cleanup(n.server.Close)
	return n
}

// identityLogs is every log a node's gate gesture writes: each
// identity-claiming domain of the register, in its order.
//
// DERIVED FROM THE REGISTER rather than typed here: the fake answered for two
// logs while every node writes three, so the command was never shown the
// identity estate's line, and a domain the register gains would have stayed
// out of it too.
func identityLogs(t *testing.T) []statelog.Domain {
	t.Helper()
	var out []statelog.Domain
	for _, domain := range engine.Domains() {
		if domain.ClaimsIdentity() {
			out = append(out, domain)
		}
	}
	if len(out) < 9 {
		t.Fatalf("the register holds %d identity-claiming log(s), fewer than the "+
			"tracker's, the knowledge base's, the identity estate's, the "+
			"artifacts log's, the artifact datastore's, the assistant's, chat's, "+
			"the executor log's and the code log's", len(out))
	}
	return out
}

// everyLogApplied is a gesture applied on every one of logs, each under the
// operation id the engine derives for it and at a position of its own: the
// first log's at the fixtures' usual height, and every later one's a multiple
// of the knowledge base's.
func everyLogApplied(logs []statelog.Domain, opID, verb, node string) []engine.DomainGate {
	out := make([]engine.DomainGate, 0, len(logs))
	for i, domain := range logs {
		stream := domain.Stream().Name
		seq := uint64(918280002)
		if i > 0 {
			seq = uint64(4410 * i)
		}
		out = append(out, engine.DomainGate{Domain: domain.Name(), Stream: stream,
			OpID:     statelog.StepOpID(opID, verb, domain.Name()+":"+node),
			Outcome:  statelog.OutcomeApplied,
			Position: statelog.Position{Stream: stream, Seq: seq}})
	}
	return out
}

// blockedReport is a fleet whose trim is held by the backup term — the state a
// fresh company is in, and the one an operator most often runs this for.
func blockedReport() *statelog.Report {
	stamp := func(s string) time.Time {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			panic(err)
		}
		return at
	}
	headroom, caughtUp := 0.984, uint64(0)
	return &statelog.Report{
		V:                statelog.ReportVersion,
		NodeID:           "node-1",
		At:               stamp("2031-04-02T03:14:00Z"),
		ReadLevel:        statelog.ReadStale,
		BackupOwner:      "platform-oncall",
		RegisterReadable: true,
		PresenceReadable: true,
		Domains: []statelog.DomainReport{{
			Domain: "tracker", Stream: "CREWLET_TRACKER_LOG",
			Replay:   statelog.ReplayStrict,
			FirstSeq: 918100000, LastSeq: 918280001,
			Bytes: 67108864, MaxBytes: 4294967296, ReserveBytes: 268435456,
			HeadroomFraction: &headroom,
			TrimFloor:        918100000,
			TrimFloorState:   statelog.TrimFloorPublished,
			BlockedBy:        statelog.TermBackupFloor,
			BlockedSince:     stamp("2031-03-30T02:00:00Z"),
			Prose: "Nothing is being trimmed on tracker: the newest backup is " +
				"72h0m0s old, past the 24h0m0s this deployment accepts.",
			Terms: []statelog.TermReport{
				{Name: statelog.TermApplied, State: statelog.TermKnown, Seq: 918279004},
				{Name: statelog.TermBackupFloor, State: statelog.TermUnreadable,
					Detail: "no backup has been taken"},
				{Name: statelog.TermFeedAckFloor, State: statelog.TermAbsent},
			},
		}},
		Nodes: []statelog.NodeReport{{
			NodeID: "node-1", Counted: true, Live: true,
			At: stamp("2031-04-02T03:13:58Z"),
			Domains: map[string]statelog.NodeDomainReport{"tracker": {
				Generation: new(uint32(0)), Seq: new(uint64(918280001)), AppliedThrough: new(uint64(918280001)), Lag: &caughtUp,
			}},
		}, {
			NodeID: "node-4", Counted: false, Live: false,
			At: stamp("2031-03-28T09:00:00Z"),
			Domains: map[string]statelog.NodeDomainReport{"tracker": {
				Generation: new(uint32(0)), Seq: new(uint64(918000000)), AppliedThrough: new(uint64(918000000)),
			}},
			Evicted: &statelog.EvictionReport{
				By: "sre@example.com", At: stamp("2031-04-01T12:00:00Z"),
				EffectiveAt: stamp("2031-04-01T12:01:00Z"), Effective: true,
			},
		}, {
			NodeID: "node-7", Counted: true, Live: true,
		}},
		Snapshots: []statelog.SnapshotReport{
			{NodeID: "node-1", At: stamp("2031-04-02T01:00:00Z"), Bytes: 10415140864,
				Domains: map[string]uint64{"tracker": 918279900}},
			{NodeID: "node-4", Skip: statelog.SkipLagging},
		},
		Replica: statelog.ReplicaReport{
			StoreBytes: 10415140864, ProjectedJoinSeconds: 308,
			RejoinWindowSeconds: 1800,
		},
	}
}

// TestRetentionStatusLeadsWithTheBlockingTermInProse is the whole point of the
// verb: an operator runs it because the log is growing, and the answer to that
// question must not be a column they have to find.
func TestRetentionStatusLeadsWithTheBlockingTermInProse(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	stdout, _, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("retention status: %v", err)
	}
	first := strings.SplitN(strings.TrimSpace(stdout), "\n", 2)[0]
	if !strings.Contains(first, "Nothing is being trimmed on tracker") {
		t.Fatalf("the first line is %q — the blocking term is what this command "+
			"is run for, and a table an operator has to read a column out of "+
			"is a table they read second", first)
	}
	for _, want := range []string{
		"CREWLET_TRACKER_LOG", // the log this is about
		"backup_floor",        // the term holding it
		"2031-03-30",          // how long it has been holding
		"node-7",              // a counted node with no position still gets a row
		"no position yet",     // and says why it has no figures
		"platform-oncall",     // who owns the backup
		// AND THE FIGURES THE WRITER KEYS OR SPELLS DIFFERENTLY FROM A
		// GUESS: a node's progress is a map by domain, a readable term's
		// state is `ok`, and a tombstone is `evicted` — each of which
		// this command once declared otherwise, and then either failed
		// to decode or printed as nothing.
		"918280001",                  // node-1's own tracker position
		"918279004",                  // the applied term's sequence
		"evicted by sre@example.com", // node-4's tombstone
		// THE GATE RESERVE, beside the ceiling it is kept under: without
		// it a headroom of 0% reads as a log nothing can be written to,
		// when an eviction still lands there.
		"RESERVE", "256.0 MiB",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report never mentions %q:\n%s", want, stdout)
		}
	}
}

// A NODE WHOSE ROW CAN'T BE READ IS SAID SO in its last column, but for one that is evicted, which says that: "no position yet" would have
// somebody wait for it.
func TestANodesLastColumnSaysThatItsRowCantBeRead(t *testing.T) {
	t.Parallel()
	x := retentionNode{NodeID: "node-x", Counted: true, RowUnreadable: true}
	if got := noteOrStamp(x); got != "row can't be read" {
		t.Errorf("node-x's last column says %q", got)
	}
	x.EvictedOn = []string{"pages", "iam"}
	if got := noteOrStamp(x); got != "evicted on pages, iam" {
		t.Errorf("evicted on two logs, node-x's last column says %q", got)
	}
	x.Evicted = &retentionEviction{By: "ops", Effective: true}
	if got := noteOrStamp(x); !strings.HasPrefix(got, "evicted by ops") {
		t.Errorf("evicted, node-x's last column says %q", got)
	}
}

// A DOMAIN THE TRIM HAS CONCLUDED NOTHING ABOUT PRINTS NO FLOOR, AND SAYS SO.
//
// After every reanchor the report fills nothing from the old generation's
// floor row until the trim's first tick on the adopted stream. The command
// printed TRIM FLOOR 0 — indistinguishable from a published floor of zero —
// and an empty WATERMARKS block with no blocking term, which reads as a trim
// nothing is holding.
func TestAReanchoredDomainPrintsNoFloorAndSaysWhy(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	report := blockedReport()
	d := &report.Domains[0]
	d.Generation, d.TrimFloor, d.TrimTo = 1, 0, 0
	d.TrimFloorState = statelog.TrimFloorNoneAtGeneration
	d.BlockedBy, d.BlockedSince, d.Prose, d.Terms = "", time.Time{}, "", []statelog.TermReport{}
	node.report = report

	stdout, _, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("retention status: %v", err)
	}
	if !strings.Contains(stdout, "the trim has concluded nothing about generation 1 yet") {
		t.Errorf("the reanchored domain's watermarks never say nothing is concluded:\n%s",
			stdout)
	}
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "tracker" && fields[len(fields)-1] != "-" {
			t.Errorf("the domain row's TRIM FLOOR is %q, want - for no conclusion: %q",
				fields[len(fields)-1], line)
		}
	}

	// AND AN UNREADABLE REGISTER SAYS SO RATHER THAN NOTHING.
	d.TrimFloorState = statelog.TrimFloorUnreadable
	stdout, _, err = cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("retention status: %v", err)
	}
	if !strings.Contains(stdout, "could not be read") {
		t.Errorf("an unreadable floor register is not said:\n%s", stdout)
	}
}

// A DOMAIN THIS NODE REFUSES LEADS THE STATUS, NAMING THE FINDING — AND A NODE
// ON ANOTHER GENERATION OR WITH A DIVERGED LOG IS MARKED.
//
// The retention guide sends an operator here after a restore to find the
// not-ready domain and the diverged peer, and the report carried neither: the
// domain row looked ordinary, and a peer on a generation the log had left read
// lag 0 against a sequence space that no longer exists.
func TestRetentionStatusNamesARefusedDomainAndAStalePeer(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	report := blockedReport()
	report.Domains[0].Generation = 1
	report.Domains[0].NotReady = &statelog.DomainRefusal{
		Code:   string(statelog.RefuseWrongStream),
		Causes: []statelog.IdentityCause{statelog.CauseRecreated},
		Detail: "tracker's rows are keyed to the stream created at 2031-04-01",
	}
	report.Domains[0].WritesRefused = &statelog.DomainRefusal{
		Code:   string(statelog.ReasonLogTruncated),
		Detail: "peer node-4 stands at sequence 918000000",
	}
	report.Nodes[1].Domains["tracker"] = statelog.NodeDomainReport{
		Generation: new(uint32(0)), Seq: new(uint64(918000000)), AppliedThrough: new(uint64(918000000)),
		GenerationState: statelog.GenerationLeft, LogDiverged: true,
	}
	// A NODE THAT CAN'T SAY WHERE ITS ROWS ARE has dashes, and why: a 0 is the log's beginning.
	report.Nodes[1].Domains["pages"] = statelog.NodeDomainReport{GenerationState: statelog.GenerationUnknown}
	// AND A LOG WHOSE EVICTIONS IT COULD NOT READ, whose EVICTED column is
	// then not an answer — which the node block alone cannot say.
	report.Domains[0].EvictionsUnreadable = true
	node.report = report

	stdout, _, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("retention status: %v", err)
	}
	first := strings.SplitN(strings.TrimSpace(stdout), "\n", 2)[0]
	if first != "NOT READY tracker: wrong_stream (recreated): tracker's rows are "+
		"keyed to the stream created at 2031-04-01" {
		t.Errorf("the first line is %q, want the refusal naming its finding", first)
	}
	for _, want := range []string{
		"WRITES REFUSED tracker: log_truncated: peer node-4",
		"could not read tracker's evictions",
		"left gen 0",
		"LOG DIVERGED",
		"CAN'T SAY how far its rows have this log",
		"GEN",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the status never says %q:\n%s", want, stdout)
		}
	}
}

// TestRetentionStatusExitsNonZeroOnAnAlarm is the hook a cron watches. The
// rule is the REPORT's — a second rule here would be a second definition of
// "is something wrong", and the shell script would be watching the one nobody
// maintained.
func TestRetentionStatusExitsNonZeroOnAnAlarm(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	report := blockedReport()
	report.Alarms = []statelog.Alarm{{
		Kind:   statelog.KindBackupAge,
		Detail: "the newest verified backup is 3 days old",
		Remedy: "take a backup, or name the owner in retention.backup_owner",
	}}
	node.report = report

	_, stderr, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err == nil {
		t.Fatal("an active alarm exited zero — the cron watching this exit code " +
			"would never fire")
	}
	// ON STDERR, so a cron capturing stdout for a dashboard still puts the
	// reason in its own mail.
	for _, want := range []string{"backup_age", "3 days old", "retention.backup_owner"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr never mentions %q:\n%s", want, stderr)
		}
	}
}

// AN ALARM NAMES THE LOGS IT STANDS ON. One log is folded into the headline,
// since its measurement IS the headline's; several are a line each, with the
// term holding each one, under the alarm whose remedy covers them all.
func TestRetentionStatusPrintsTheLogsAnAlarmStandsOn(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	report := blockedReport()
	report.Alarms = []statelog.Alarm{
		{
			Kind:   statelog.KindBackupAge,
			Detail: "no verified backup has been recorded, and the policy asks for one every 24h",
			Remedy: "Run `crewlet backup` against any node.",
			Domains: []statelog.AlarmDomain{
				{Domains: []string{"tracker"}, Detail: "no verified backup has been recorded, and the " +
					"policy asks for one every 24h; the trim has not advanced for 46h, and the log is " +
					"keeping up to 1200 record(s) older than its 24h replay window", Term: statelog.TermBackupFloor},
				{Domains: []string{"pages"}, Detail: "the newest verified backup is 46h old, and the " +
					"policy asks for 24h; the trim has not advanced for 46h, and the log is " +
					"keeping up to 7 record(s) older than its 24h replay window", Term: statelog.TermBackupFloor},
			},
		},
		{
			Kind:    statelog.KindLogHeadroom,
			Detail:  "3% of the log's byte ceiling for ordinary writes is left",
			Remedy:  "Raise the log's ceiling.",
			Domains: []statelog.AlarmDomain{{Domains: []string{"usage"}, Detail: "3% of the log's byte ceiling for ordinary writes is left"}},
		},
	}
	node.report = report

	_, stderr, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err == nil {
		t.Fatal("two active alarms exited zero")
	}
	for _, want := range []string{
		"backup_age: no verified backup has been recorded",
		"  tracker (backup_floor): no verified backup has been recorded",
		"keeping up to 1200 record(s)",
		"  pages (backup_floor): the newest verified backup is 46h old",
		"keeping up to 7 record(s)",
		"log_headroom on usage: 3% of the log's byte ceiling for ordinary writes is left",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr never says %q:\n%s", want, stderr)
		}
	}
	if strings.Count(stderr, "3% of the log's byte ceiling") != 1 {
		t.Errorf("the single log's measurement is printed twice:\n%s", stderr)
	}
}

// AN ALARM NAMES EACH NODE IT IS ABOUT, and each model or MCP server alike: an operator told of
// one that is gone doesn't look for the second. One alone is the headline, and is said once.
//
// Mutations, each red: print the headline alone; give one alone a line of its own as well.
func TestRetentionStatusNamesEachThingAnAlarmIsAbout(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	silent := func(node string) statelog.NodeCondition {
		return statelog.NodeCondition{Node: node, Silent: time.Hour, Listened: time.Hour, Heard: at.Add(-time.Hour)}
	}
	for name, down := range map[string][]statelog.NodeCondition{
		"one":     {silent("node-b")},
		"several": {silent("node-b"), silent("node-c")},
	} {
		node := newFakeRetentionNode(t)
		report := blockedReport()
		report.Alarms = statelog.Evaluate(statelog.Reading{Nodes: down, NodesAt: at})
		node.report = report
		_, stderr, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
		if err == nil {
			t.Fatalf("%s: an active alarm exited zero", name)
		}
		if want := "node_gone: nothing has come from node-b since 2026-12-25T11:00:00Z\n"; !strings.Contains(stderr, want) {
			t.Errorf("%s: stderr never says %q:\n%s", name, want, stderr)
		}
		for _, n := range down {
			want := "  " + n.Node + ": nothing has come from " + n.Node + " since 2026-12-25T11:00:00Z\n"
			if strings.Contains(stderr, want) != (len(down) > 1) {
				t.Errorf("%s: %q is on a line of its own: %v:\n%s", name, want, len(down) <= 1, stderr)
			}
		}
	}
}

// A MEASUREMENT TAKEN ALIKE ON EVERY LOG IS PRINTED ONCE, naming them.
//
// A fleet that never backed itself up has no backup of any log, and the report
// measured that in the same sentence on each: printed as the headline and then
// once per log, it said one fact six times. The report carries it once, naming
// the logs, and this prints what it is given — read here off the engine's own
// rendering (internal/api/testdata/retention_alarms.json, `make
// retention-alarms`), so a report that went back to an entry per log fails
// this rather than a fixture typed to agree with the printer.
//
// Mutation: carry each log's entry on its own again in the report, regenerate
// the golden, and the sentence is printed six times.
func TestRetentionStatusPrintsAMissingBackupOnce(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "internal", "api",
		"testdata", "retention_alarms.json"))
	if err != nil {
		t.Fatalf("read the engine's retention alarms: %v", err)
	}
	var golden struct {
		Alarms map[string][]statelog.Alarm `json:"alarms"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the engine's retention alarms: %v", err)
	}
	missing := golden.Alarms["never_backed_up"]
	if len(missing) != 1 || missing[0].Kind != statelog.KindBackupAge || len(missing[0].Domains) == 0 {
		t.Fatalf("the unbacked fleet's alarms are %+v, want backup_age standing on its logs", missing)
	}
	var logs []string
	for _, d := range missing[0].Domains {
		logs = append(logs, d.Domains...)
	}
	if len(logs) < 2 {
		t.Fatalf("the unbacked fleet's backup_age stands on %v; this case needs several logs", logs)
	}
	node := newFakeRetentionNode(t)
	report := blockedReport()
	report.Alarms = missing
	node.report = report

	_, stderr, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err == nil {
		t.Fatal("an active alarm exited zero")
	}
	headline := "backup_age on " + strings.Join(logs, ", ") + ": " + missing[0].Detail
	if !strings.Contains(stderr, headline) {
		t.Errorf("stderr never says %q:\n%s", headline, stderr)
	}
	if n := strings.Count(stderr, missing[0].Detail); n != 1 {
		t.Errorf("the missing backup is printed %d times, want once naming every "+
			"log:\n%s", n, stderr)
	}
}

// TestRetentionStatusIsSilentAndZeroOnAHealthyFleet is the other half: an
// alarm that fires on a fleet doing exactly what it was asked to do is one
// nobody believes the second time.
func TestRetentionStatusIsSilentAndZeroOnAHealthyFleet(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	report := blockedReport()
	report.Domains[0].BlockedBy = ""
	report.Domains[0].Prose = ""
	report.Domains[0].TrimTo = 918279004
	node.report = report

	stdout, stderr, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("a healthy fleet exited non-zero: %v\n%s", err, stderr)
	}
	if strings.Contains(stdout, "Nothing is being trimmed") {
		t.Errorf("an advancing trim still printed a blocked sentence:\n%s", stdout)
	}
}

// TestRetentionSnapshotsNamesWhyANodeHoldsNone is what the verb exists for: a
// node with no artefact and no reason renders as a node nobody asked, and the
// absence is the answer to "why did the join fail".
func TestRetentionSnapshotsNamesWhyANodeHoldsNone(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	stdout, _, err := cli(t, "retention", "snapshots", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("retention snapshots: %v", err)
	}
	if !strings.Contains(stdout, "node-4") || !strings.Contains(stdout, "lagging") {
		t.Fatalf("a node holding no snapshot is not reported with its reason:\n%s",
			stdout)
	}
	if !strings.Contains(stdout, "tracker 918279900") {
		t.Errorf("the donor's own position per domain is missing:\n%s", stdout)
	}
}

// TestAnAcknowledgementNamesTheLogTheSequenceAndWhenTheCopyWasTaken: an
// acknowledgement moves the floor the trim deletes against, and the backup's
// age is measured from when its copy was taken, so none of the three is a
// value to guess, and the instant reaches the node as the copy's, in UTC.
func TestAnAcknowledgementNamesTheLogTheSequenceAndWhenTheCopyWasTaken(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no stream", []string{"-position", "918100000", "-taken-at", "2026-11-14T03:00:00Z"}},
		{"no position", []string{"-stream", "S", "-taken-at", "2026-11-14T03:00:00Z"}},
		{"no instant", []string{"-stream", "S", "-position", "918100000"}},
		{"an instant that is no RFC 3339", []string{"-stream", "S", "-position", "918100000",
			"-taken-at", "yesterday"}},
		{"a date with no time", []string{"-stream", "S", "-position", "918100000",
			"-taken-at", "2026-11-14"}},
	} {
		args := append([]string{"retention", "ack", bootstrapForURL(t, node.server.URL)}, tc.args...)
		if _, _, err := cli(t, args...); err == nil {
			t.Errorf("an acknowledgement with %s was accepted", tc.name)
		}
	}
	if node.acked != nil {
		t.Fatalf("the node was contacted anyway: %v", node.acked)
	}

	stdout, _, err := cli(t, "retention", "ack", bootstrapForURL(t, node.server.URL),
		"-stream", "CREWLET_TRACKER_LOG", "-position", "918100000",
		"-taken-at", "2026-11-14T05:30:00+02:00")
	if err != nil {
		t.Fatalf("ack: %v", err)
	}
	if node.acked["stream"] != "CREWLET_TRACKER_LOG" || node.acked["position"] != "918100000" {
		t.Fatalf("the node was asked for %v", node.acked)
	}
	if node.acked["taken_at"] != "2026-11-14T03:30:00Z" {
		t.Errorf("the node was told the copy was taken at %q, want the instant given, in UTC",
			node.acked["taken_at"])
	}
	if !strings.Contains(stdout, "a copy taken 2026-11-14T03:30:00Z") {
		t.Errorf("the answer does not say which copy was acknowledged:\n%s", stdout)
	}
}

// TestAGateGestureRequiresTheNodeIdTwice: an eviction stops a machine's
// records applying anywhere in the fleet, which is not a value to get from a
// shell history.
func TestAGateGestureRequiresTheNodeIdTwice(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)

	if _, stderr, err := cli(t, "retention", "readmit", "node-4", base); err == nil ||
		strings.Contains(stderr, rowsGivenUp) {
		t.Errorf("an unconfirmed readmission = %v, saying:\n%s", err, stderr)
	}
	if _, _, err := cli(t, "retention", "evict", "node-4", base,
		"-confirm", "node-5"); err == nil {
		t.Error("an eviction confirming a different node was accepted")
	}
	if node.gated != "" {
		t.Fatalf("the node was contacted anyway, for %q", node.gated)
	}

	stdout, _, err := cli(t, "retention", "evict", "node-4", base, "-confirm", "node-4")
	if err != nil {
		t.Fatalf("evict: %v", err)
	}
	if node.gated != "node-4" || node.confirm != "node-4" {
		t.Fatalf("the node was asked to evict %q confirming %q", node.gated, node.confirm)
	}
	// THE WINDOW IS SAID OUT LOUD, because an operator who does not know
	// the node stays counted reads the unchanged floor as a failed gesture.
	if !strings.Contains(stdout, "stays COUNTED") {
		t.Errorf("the eviction never says the node stays counted:\n%s", stdout)
	}
	if !strings.Contains(stdout, rowsGivenUp) {
		t.Errorf("the eviction never says whose rows it gave up:\n%s", stdout)
	}
	// AND THE WATERMARK IT PROMISES IS PRINTED — a read of the node's
	// answer that failed used to print nothing, silently.
	if !strings.Contains(stdout, "tracker trim floor 918100000 → 918100000") {
		t.Errorf("the eviction printed no watermark:\n%s", stdout)
	}
}

// WHAT AN EVICTION COMES TO IS SAID BEFORE IT'S CONFIRMED, each log's loss on a line of its own, what a later re-anchor costs on another, and
// that no log is known to lose anything ONLY WHERE ALL WAS READ. Nothing is confirmed by it, and where no answer comes, or not of every log, the
// way to confirm is given all the same, whole, and with it that a log can still refuse. Where the node may not be evicted this is refused as well:
// confirming it alone is no way on then.
//
// Mutations: send the confirmation with it, or ask for the eviction; say "no log" although one was unread or named something; end well; drop the
// way on where nothing answers; give it where nobody can tell whether the node runs; leave out -force, or a record that was named; put both prices on one line; promise that no log refuses.
func TestAnEvictionSaysWhatItComesToBeforeItIsConfirmed(t *testing.T) {
	t.Parallel()
	at := statelog.HeldRecord{StreamCreatedAt: time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC), Seq: 4630, StoredAt: time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)}
	known := &engine.ReadKnown{Report: time.Date(2026, 9, 21, 12, 0, 5, 0, time.UTC)}
	loses := engine.DomainGate{Domain: "tracker", Stream: "CREWLET_TRACKER_LOG", Lost: []statelog.GoesToo{{LostRecord: statelog.LostRecord{Records: 2, Held: at}}}}
	later := engine.DomainGate{Domain: "pages", Stream: "CREWLET_PAGES_LOG", Then: &statelog.ReanchorThen{Stream: "CREWLET_PAGES_LOG", Asks: "node-1",
		Evicts: []string{"node-4"}, Void: statelog.VoidedBy{Uncounted: true}}}
	const none, confirm = "No log is known to lose anything by it.", "run this again with -confirm node-4"
	const forced = "evict it with -confirm node-4 -force"
	refuses := func(status int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		comes  *engine.EvictionCheck // nil is one that no log loses anything by
		hangUp bool
		err    error
		reply  func(http.ResponseWriter)
		args   []string
		says   []string // on stdout, in this order
		not    string
		fails  string
		ways   []string // that its end names beside that. The way to confirm is there only where fails is that.
	}{
		"nothing is lost": {says: []string{none, rowsGivenUp}, fails: confirm},
		"one log loses something, and a re-anchor costs more": {
			comes: &engine.EvictionCheck{ReadKnown: known, AllRead: true, Domains: []engine.DomainGate{loses, later}},
			says:  []string{"is known by its report of 2026-09-21T12:00:05Z", "\n  tracker: The eviction of node-4 gives up ", "\n  pages: Once \"node-4\" is evicted, ", rowsGivenUp},
			not:   none,
			fails: confirm},
		"a re-anchor alone costs something": {comes: &engine.EvictionCheck{AllRead: true, Domains: []engine.DomainGate{later}},
			says: []string{"\n  pages: Once \"node-4\" is evicted, ", none}, fails: confirm},
		"a log that couldn't be read": {comes: &engine.EvictionCheck{Domains: []engine.DomainGate{{Domain: "pages", LostUnread: true}}},
			says: []string{"\n  pages: Whether ", rowsGivenUp}, not: none, fails: confirm},
		"not all was read": {comes: &engine.EvictionCheck{}, says: []string{rowsGivenUp}, not: none, fails: confirm},
		"no answer":        {hangUp: true, says: []string{"What that gives up couldn't be read: ", rowsGivenUp}, not: none, fails: confirm},
		"nobody can say where it is": {err: &engine.GateUnjudged{Node: "node-4", Err: errors.New("no answer")},
			not: rowsGivenUp, fails: "eviction_unjudged", ways: []string{"run it again in a moment", forced}},
		"it still runs": {err: statelog.PermitEviction("node-4", statelog.NodeSeen{Live: true}, false),
			not: rowsGivenUp, fails: "LIVE column", ways: []string{forced}},
		"the node is going down": {reply: refuses(http.StatusServiceUnavailable, `{"error":"draining"}`), not: rowsGivenUp, fails: "draining"},
		"it may not ask":         {reply: refuses(http.StatusUnauthorized, `{"error":"unauthorized"}`), not: rowsGivenUp, fails: apiTokenEnv},
		"forced":                 {args: []string{"-force"}, says: []string{none}, fails: confirm + " -force. A log can still refuse it"},
		"two records are named": {args: []string{"-past", "CREWLET_TRACKER_LOG@0:3", "-past", "CREWLET_PAGES_LOG@1:9"}, says: []string{none},
			fails: confirm + " -past CREWLET_TRACKER_LOG@0:3 -past CREWLET_PAGES_LOG@1:9. A log can still refuse it"},
		"it still runs, and a record is named": {args: []string{"-past", "CREWLET_TRACKER_LOG@0:3"},
			err: statelog.PermitEviction("node-4", statelog.NodeSeen{Live: true}, false), not: rowsGivenUp, fails: "LIVE column",
			ways: []string{forced + " -past CREWLET_TRACKER_LOG@0:3"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := newFakeRetentionNode(t)
			node.checked, node.hangUp, node.gateErr, node.gateReply = tc.comes, tc.hangUp, tc.err, tc.reply
			stdout, _, err := cli(t, append([]string{"retention", "evict", "node-4", bootstrapForURL(t, node.server.URL)}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.fails) {
				t.Fatalf("unconfirmed it ends with %v, want %q", err, tc.fails)
			}
			for _, way := range tc.ways {
				if !strings.Contains(err.Error(), way) {
					t.Errorf("it ends with %v, want %q", err, way)
				}
			}
			if strings.Contains(err.Error(), confirm) != strings.HasPrefix(tc.fails, confirm) {
				t.Errorf("it ends with %v, which is no way on where the eviction is refused too", err)
			}
			rest := stdout
			for _, part := range tc.says {
				_, after, found := strings.Cut(rest, part)
				if !found {
					t.Fatalf("it says, want %q next:\n%s", part, stdout)
				}
				rest = after
			}
			if tc.not != "" && strings.Contains(stdout, tc.not) {
				t.Errorf("it says %q:\n%s", tc.not, stdout)
			}
			if asked := node.lastGate(); asked.Get(authz.DryRunQuery) != "true" || asked.Has("confirm") || asked.Has("force") != slices.Contains(tc.args, "-force") {
				t.Errorf("it asked %v, want a check alone", asked)
			}
		})
	}
}

// AN -op-id THE ENGINE COULD NOT HAVE MINTED IS REFUSED BEFORE ANYTHING IS
// ASKED, naming the flag. The node refuses it `400 op_id_invalid` anyway — an
// id with no instant is one no log's ledger could vouch for — and refused
// there, the error named a query parameter this command composed.
func TestAGateUnderAnIDTheEngineNeverMintedIsRefusedBeforeItIsSent(t *testing.T) {
	node := newFakeRetentionNode(t)
	_, _, err := cli(t, "retention", "evict", "node-4",
		bootstrapForURL(t, node.server.URL), "-confirm", "node-4", "-op-id", "op-abc")
	if err == nil || !strings.Contains(err.Error(), "-op-id") {
		t.Fatalf("an eviction under a hand-made id = %v, want a refusal naming -op-id", err)
	}
	node.mu.Lock()
	gated := node.gated
	node.mu.Unlock()
	if gated != "" {
		t.Errorf("an eviction under a hand-made id still reached the node for %q", gated)
	}
}

// A GESTURE THAT DID NOT REACH EVERY LOG EXITS NON-ZERO, SAYS WHICH LOG, AND
// SAYS HOW TO FINISH IT — WHERE RUNNING IT AGAIN CAN.
//
// An eviction is a record on every identity-claiming log and each log answers
// on its own. A gesture that landed on the tracker's log and not the pages log
// has lifted one pin and left the other, and the only honest thing to print is
// both answers and what finishes the missing one. For an `unknown` outcome that
// is the same gesture under the operation id it answered with — carrying
// -force, or the retry is judged again against the lease the operator
// overrode. For a full log it is NOT: the same command is refused the same way
// for ever, and advising it anyway sent the operator round a loop.
func TestAGateGestureThatMissedALogSaysHowToFinishIt(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	gesture := statelog.NewOpID(time.Now().Add(-time.Minute), "evict-node-4")
	applied := engine.DomainGate{Domain: "tracker", Stream: "CREWLET_TRACKER_LOG",
		OpID: gesture + ".evict.tracker", Outcome: statelog.OutcomeApplied,
		Position: statelog.Position{Stream: "CREWLET_TRACKER_LOG", Seq: 918280002}}
	node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{applied,
		{Domain: "pages", Stream: "CREWLET_PAGES_LOG", OpID: gesture + ".evict.pages",
			Outcome: statelog.OutcomeUnknown}}}

	stdout, _, err := cli(t, "retention", "evict", "node-4", base,
		"-confirm", "node-4", "-op-id", gesture, "-force")
	if err == nil {
		t.Fatalf("a gesture that missed the pages log exited zero:\n%s", stdout)
	}
	if got := node.gateQuery.Get("op_id"); got != gesture {
		t.Errorf("the node was sent op_id %q, want the operator's own %s — a "+
			"retry under a fresh id is a second gesture", got, gesture)
	}
	if got := node.gateQuery.Get("force"); got != "true" {
		t.Errorf("the node was sent force=%q for an eviction run with -force", got)
	}
	again := "-op-id " + gesture + " -force"
	for _, want := range []string{
		"tracker: applied at CREWLET_TRACKER_LOG 918280002",
		"pages: unknown",
		again,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the output never says %q:\n%s", want, stdout)
		}
	}
	// NO POSITION FOR AN UNKNOWN LOG: the route sends none, and a line
	// printing one — "unknown at 0" — reads as a record at the log's origin.
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, "pages: unknown") && strings.Contains(line, " at ") {
			t.Errorf("the unknown log's line prints a position: %q", line)
		}
	}
	if !strings.Contains(err.Error(), again) {
		t.Errorf("the error never names the command that finishes it: %v", err)
	}
	// AND IT DOES NOT CLAIM THE NODE STOPS BEING COUNTED, which is only true
	// once every log holds the record.
	if strings.Contains(stdout, "stays COUNTED") {
		t.Errorf("an incomplete eviction printed the fence window as though it "+
			"had taken effect:\n%s", stdout)
	}

	// WHAT AN EVICTION GIVES UP IS SAID to whoever evicts. Mutation: leave the
	// node's sentence out of what the command prints.
	node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{{
		Domain: "tracker", Stream: "CREWLET_TRACKER_LOG", OpID: gesture + ".evict.tracker",
		Outcome: statelog.OutcomeApplied, Position: applied.Position,
		GivesUp: &statelog.HeldRecord{StreamCreatedAt: time.Now(), Generation: 1, Seq: 4633}}}}
	for want, known := range map[string]*engine.ReadKnown{
		"known by its report of 2026-09-21T12:00:00Z": {Report: time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)},
		"node-4 has no report of what it had read":    {},
		"What node-4 had read couldn't be looked up":  {Unread: true},
		"as much as this node knows of what that row last said, at 2026-09-21T12:00:00Z": {Unread: true,
			Report: time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)},
	} {
		node.gateResult.ReadKnown = known
		if stdout, _, err = cli(t, "retention", "evict", "node-4", base,
			"-confirm", "node-4", "-op-id", gesture); err != nil || !strings.Contains(stdout, want) ||
			!strings.Contains(stdout, "node-4 had read CREWLET_TRACKER_LOG up to record 4633 of generation 1") {
			t.Errorf("the eviction doesn't say what is given up with it, %q among it (%v):\n%s", want, err, stdout)
		}
	}

	// A FULL LOG IS NOT OFFERED THE SAME COMMAND AGAIN, and says what makes
	// room instead — as this command's own verb, which the node's sentence
	// no longer spells, because the dashboard renders it too.
	node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{applied,
		{Domain: "pages", Stream: "CREWLET_PAGES_LOG", OpID: gesture + ".evict.pages",
			Err: fmt.Errorf("pages: %w", &statelog.Unavailable{
				Reason: statelog.ReasonLogFull, Detail: "the broker refused to store it"})}}}
	stdout, _, err = cli(t, "retention", "evict", "node-4", base,
		"-confirm", "node-4", "-op-id", gesture)
	if err == nil {
		t.Fatalf("a gesture a full log refused exited zero:\n%s", stdout)
	}
	if !strings.Contains(stdout, "pages: not written (log_full)") ||
		!strings.Contains(stdout, "give CREWLET_PAGES_LOG more room with `crewlet fleet set`") {
		t.Errorf("a full log's refusal never names what gives it more room:\n%s", stdout)
	}
	// NOT THE SAME COMMAND NOW — it is refused the same way until the
	// ceiling moves — AND NOT A FRESH ONE AFTER: once there is room, this
	// gesture's own id is what finishes it, because a fresh one writes the
	// tracker's log again and re-dates the eviction there.
	if strings.Contains(stdout, "The gesture has not reached every log. Run it again") {
		t.Errorf("a full log was advised the retry it refuses until its ceiling "+
			"moves:\n%s", stdout)
	}
	if !strings.Contains(stdout, "`crewlet fleet set`, then run this again with -op-id "+gesture) ||
		!strings.Contains(err.Error(), "then run it again with -op-id "+gesture) {
		t.Errorf("a full log was not told to finish this gesture once it has "+
			"room:\n%s\n%v", stdout, err)
	}

	// A SUPERSEDED OPERATION IS ADVISED A NEW GESTURE, and not this one again.
	node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{applied,
		{Domain: "pages", Stream: "CREWLET_PAGES_LOG", OpID: gesture + ".evict.pages",
			Err: fmt.Errorf("pages: %w", &statelog.Unavailable{
				Reason: statelog.ReasonSuperseded, Detail: "undone since"})}}}
	stdout, _, err = cli(t, "retention", "evict", "node-4", base,
		"-confirm", "node-4", "-op-id", gesture)
	if err == nil || !strings.Contains(stdout, "run it again without -op-id") {
		t.Errorf("a superseded log was not advised a fresh gesture (%v):\n%s", err, stdout)
	}
	if strings.Contains(stdout, "-op-id "+gesture) {
		t.Errorf("a superseded log was advised the operation it can never finish:\n%s",
			stdout)
	}

	// AN UNKNOWN THIS NODE CANNOT SETTLE IS SENT TO ANOTHER NODE, and not
	// round the loop: its ledger may have lost the row the operation needs,
	// so the same command through it answers `unknown` again every time.
	node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{applied,
		{Domain: "pages", Stream: "CREWLET_PAGES_LOG", OpID: gesture + ".evict.pages",
			Outcome: statelog.OutcomeUnknown, Unvouched: true}}}
	stdout, _, err = cli(t, "retention", "evict", "node-4", base,
		"-confirm", "node-4", "-op-id", gesture)
	if err == nil {
		t.Fatalf("an unvouched gesture exited zero:\n%s", stdout)
	}
	for _, want := range []string{
		"pages: unknown (this node cannot tell",
		"run it through another node the fleet still counts: -api <that node> -op-id " + gesture,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the unvouched log's output never says %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "The gesture has not reached every log. Run it again") {
		t.Errorf("an unvouched log was advised the same command through the "+
			"node that cannot settle it:\n%s", stdout)
	}

	// A READMISSION HAS NO -force: it is refused as a flag rather than sent.
	if _, _, err := cli(t, "retention", "readmit", "node-4", base,
		"-confirm", "node-4", "-force"); err == nil {
		t.Error("readmit accepted -force, which it has no meaning for")
	}
}

// A GATE ON EVERY LOG IS SAID TO TAKE EFFECT BY ITSELF ONLY WHERE IT DOES: a node left behind
// by a log built again applies its record there once somebody re-anchors it, and never before.
//
// Mutation: close every pending gesture with the same line.
func TestAGateThatWaitsForAReanchorIsNotSaidToFinishByItself(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	const byItself, only = "yet: the gate takes effect as each data node reaches it", "this node applies it only after that"
	for _, waits := range []bool{false, true} {
		node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{{Domain: "pages",
			Stream: "CREWLET_PAGES_LOG", Outcome: statelog.OutcomePending, AfterReanchor: waits,
			Position: statelog.Position{Stream: "CREWLET_PAGES_LOG", Seq: 1}}}}
		stdout, _, err := cli(t, "retention", "evict", "node-4", base, "-confirm", "node-4")
		if err != nil {
			t.Fatalf("a gesture every log holds failed: %v\n%s", err, stdout)
		}
		if strings.Contains(stdout, byItself) == waits || strings.Contains(stdout, only) != waits {
			t.Errorf("waiting for a reanchor %v, the gesture closes with:\n%s", waits, stdout)
		}
	}
}

// A LOG THAT ASKS FOR A RECORD TO BE NAMED SAYS THE WHOLE COMMAND, which keeps what was named before, and the flag reaches the
// node.
//
// Mutation: leave -past out of the advice, or of the request.
func TestALogThatAsksForARecordSaysTheFlagThatNamesIt(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	at := func(seq uint64) statelog.Position { return statelog.Position{Stream: "CREWLET_PAGES_LOG", Seq: seq} }
	node.gateResult = &engine.GateResult{Domains: []engine.DomainGate{{Domain: "pages", Stream: "CREWLET_PAGES_LOG",
		Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord, Detail: "it can't be read", Name: []statelog.Position{at(8), at(9)}}}}}
	stdout, _, err := cli(t, "retention", "evict", "node-4", base, "-confirm", "node-4", "-past", "CREWLET_PAGES_LOG@0:7")
	if err == nil {
		t.Fatal("an eviction that a log refused exited zero")
	}
	if want := " -past CREWLET_PAGES_LOG@0:7 -past CREWLET_PAGES_LOG@0:8 -past CREWLET_PAGES_LOG@0:9"; !strings.Contains(stdout, want) ||
		!strings.Contains(stdout, "run this again with -op-id ") {
		t.Errorf("the line under the log doesn't say %q:\n%s", want, stdout)
	}
	if got := node.lastGate()["past"]; !slices.Equal(got, []string{at(7).String()}) {
		t.Errorf("the node was told of %v, want %v", got, at(7))
	}
	if _, _, err := cli(t, "retention", "evict", "node-4", base, "-confirm", "node-4", "-past", "7"); err == nil {
		t.Error("-past took a bare number")
	}
}

// A REFUSED EVICTION SAYS HOW TO GET PAST IT IN THIS COMMAND'S OWN FLAGS.
//
// The node names what to do as actions and a sentence spelling no flag, since
// the dashboard renders the same refusal; this command turns `force` into
// -force — and does not offer it to an operator who already passed it.
func TestARefusedEvictionNamesTheFlagThatForcesIt(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	for name, refusal := range map[string]error{
		"a live lease": fmt.Errorf("engine: evict node node-4: %w",
			statelog.PermitEviction("node-4", statelog.NodeSeen{Live: true}, false)),
		"a node that is away": fmt.Errorf("engine: evict node node-4: %w",
			statelog.PermitEviction("node-4", statelog.NodeSeen{Away: "is drained"}, false)),
		"an unreadable listing": &engine.GateUnjudged{Node: "node-4",
			Err: fmt.Errorf("list the live nodes: coordination is unreachable")},
	} {
		node.gateErr = refusal
		_, _, err := cli(t, "retention", "evict", "node-4", base, "-confirm", "node-4")
		if err == nil {
			t.Fatalf("%s: a refused eviction exited zero", name)
		}
		if !strings.Contains(err.Error(), "evict it with -force") {
			t.Errorf("%s: the refusal never names -force:\n%v", name, err)
		}
	}
	node.gateErr = fmt.Errorf("engine: evict node node-4: %w",
		statelog.PermitEviction("node-4", statelog.NodeSeen{Live: true}, false))
	_, _, err := cli(t, "retention", "evict", "node-4", base, "-confirm", "node-4")
	if err == nil || !strings.Contains(err.Error(), "LIVE column") {
		t.Errorf("a live node's refusal never says how to tell that it is gone: %v", err)
	}
}

// THE LIVE COLUMN READS `no` ONLY OF A NODE THAT IS GONE, which is what a refused eviction has
// somebody wait for: one that is only away says what it does, whatever the lease its killed
// process left, one that somebody removed says so, and one the node asked couldn't look for says neither.
//
// Mutation: print the lease alone; print it where nobody could read who is there; call a removed node stopped, or one
// whose removal isn't over removed.
func TestTheLiveColumnReadsNoOnlyOfANodeThatIsGone(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	report := blockedReport()
	drained := report.Nodes[0]
	drained.NodeID, drained.Live = "node-2", false
	drained.Away = &statelog.NodeAwayReport{Reason: coord.AwayDrain, State: coord.AwayDrained}
	starting := report.Nodes[2]
	starting.NodeID = "node-8"
	starting.Away = &statelog.NodeAwayReport{Reason: coord.AwayStart, State: coord.AwayStarting}
	failing := report.Nodes[2]
	failing.NodeID, failing.Live = "node-9", false
	failing.Away = &statelog.NodeAwayReport{Reason: coord.AwayRestart, State: coord.AwayFailed,
		Failed: &statelog.NodeFailedReport{Tries: 3, Since: report.At}}
	stopped := &statelog.NodeAwayReport{Reason: coord.AwayStop, State: coord.AwayStopped}
	removed, leaving := drained, drained
	removed.NodeID, removed.Away, removed.Removal = "node-3", stopped, coord.RemovalOut
	leaving.NodeID, leaving.Away, leaving.Removal = "node-5", stopped, coord.RemovalLeaves
	report.Nodes = append(report.Nodes, drained, starting, failing, removed, leaving)
	node.report = report
	const unread = "could not read which nodes are live or away"
	for _, tc := range []struct {
		unread bool
		lives  map[string]string
	}{
		{false, map[string]string{"node-1": "yes", "node-4": "no", "node-7": "yes",
			"node-2": "drained", "node-8": "starting", "node-9": "can't run its engine",
			"node-3": "removed", "node-5": "stopped"}},
		{true, map[string]string{"node-1": "?", "node-4": "?", "node-7": "?",
			"node-2": "?", "node-8": "?", "node-9": "?", "node-3": "removed", "node-5": "?"}},
	} {
		report.PresenceReadable = !tc.unread
		stdout, _, err := cli(t, "retention", "status", base)
		if err != nil {
			t.Fatalf("retention status: %v", err)
		}
		if strings.Contains(stdout, unread) != tc.unread {
			t.Errorf("unread %v, the status says:\n%s", tc.unread, stdout)
		}
		cells := regexp.MustCompile(` {2,}`)
		live := slices.Index(cells.Split(lineStarting(stdout, "NODE "), -1), "LIVE")
		for name, want := range tc.lives {
			if row := cells.Split(lineStarting(stdout, name+" "), -1); live < 0 || len(row) <= live || row[live] != want {
				t.Errorf("unread %v, the row of %s is %q, want %q under LIVE", tc.unread, name, row, want)
			}
		}
	}
}

// WHAT THE NODE COULDN'T READ IS NAMED WITH THE ALARMS JUDGED BY IT, so that one that isn't listed isn't taken for over; and a
// store nobody could measure is no empty one.
//
// Mutation: print the alarms alone.
func TestStatusNamesWhatTheNodeCouldNotRead(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	report := blockedReport()
	report.Unread = []statelog.UnreadReport{
		{Source: statelog.SourceBackups, Since: report.At, Alarms: []statelog.Kind{statelog.KindBackupAge}},
		{Source: statelog.SourceRuns, Kept: true, Alarms: []statelog.Kind{statelog.KindMCPApprovalWaiting}}}
	report.Replica = statelog.ReplicaReport{StoreUnmeasured: "stat crewlet-replicated.db: input/output error"}
	node.report = report
	stdout, _, _ := cli(t, "retention", "status", base)
	for _, want := range []string{
		"NOT READ since 2031-04-02T03:14:00Z: backup points. Its alarms stand as they stood: backup_age.",
		"NOT READ: waiting runs. Its alarms are judged on what it last said: mcp_approval_waiting.",
		"store couldn't be measured: stat crewlet-replicated.db: input/output error",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the status doesn't say %q:\n%s", want, stdout)
		}
	}
}

// A REFUSAL'S `wait` SAYS WHAT THAT REFUSAL WAITS ON, NOT WHAT ITS VERB USUALLY
// DOES.
//
// Each refusal that carries `wait` waits for something else. Each is rendered
// here by the route's own renderer from the engine's own error, so the codes this
// command switches on are the codes a node sends, and a refusal with no `wait`
// gets none of their lines.
//
// A 503 GATE REFUSAL IS THE NODE'S ANSWER, not "this node cannot serve that": a
// readmission whose register nobody could read is the judgement's own answer, and
// its hint says how to get past it.
func TestAGateRefusalsWaitNamesWhatItWaitsOn(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	// advice is each refusal's own line, which no other refusal's answer
	// may carry.
	advice := map[string]string{
		"eviction_refused":    "LIVE column in `crewlet retention status`",
		"readmission_refused": "says when it has caught up",
	}
	for _, c := range []struct {
		name, verb, code string
		err              error
	}{
		{"a live lease", "evict", "eviction_refused", fmt.Errorf("engine: evict node node-4: %w",
			statelog.PermitEviction("node-4", statelog.NodeSeen{Live: true}, false))},
		{"a node below a floor", "readmit", "readmission_refused",
			fmt.Errorf("engine: readmit node node-4: %w", &statelog.ReadmissionRefusal{
				NodeID: "node-4", Domain: "tracker", Published: true, Generation: 1, Seq: 1200,
				Bound: statelog.ReadmissionBound{Domain: "tracker", Generation: 1,
					Floor: 9000, First: 8800}})},
		{"a register nobody could read", "readmit", "readmission_unjudged",
			fmt.Errorf("engine: readmit node node-4: %w", &engine.ReadmissionUnjudged{
				Node: "node-4",
				Err:  errors.New("read the positions register: coordination is unreachable")})},
	} {
		t.Run(c.name, func(t *testing.T) {
			node.mu.Lock()
			node.gateErr = c.err
			node.mu.Unlock()
			_, _, err := cli(t, "retention", c.verb, "node-4", base, "-confirm", "node-4")
			if err == nil {
				t.Fatalf("a refused %s exited zero", c.verb)
			}
			said := err.Error()
			if !strings.HasPrefix(said, "the node answered ") ||
				!strings.Contains(strings.SplitN(said, "\n", 2)[0], c.code) {
				t.Errorf("the refusal is not introduced as the node's %s answer:\n%s",
					c.code, said)
			}
			for code, line := range advice {
				if got := strings.Contains(said, line); got != (code == c.code) {
					t.Errorf("a %s refusal carries %s's advice %q: %v\n%s", c.code,
						code, line, got, said)
				}
			}
			// The node capitalises the sentence, so it is matched from its
			// second letter.
			if told, ok := statelog.Tell(c.err); ok && !strings.Contains(said, told[1:]) {
				t.Errorf("the refusal never prints the engine's own sentence %q:\n%s",
					told, said)
			}
		})
	}
}

// A GESTURE THE NODE NEVER ANSWERED STILL NAMES THE OPERATION THAT FINISHES
// IT — WHICH THE COMMAND MINTED BEFORE ASKING.
//
// The node minted the id and sent it back in the answer, so a request that
// timed out or dropped — after the node had very likely written every log —
// left the operator no handle on the gesture but a second one under a fresh id.
// (How long the command waits is [engine.GateClientWait]'s, and held against
// the node's own bound in internal/engine.)
func TestAGateTheNodeNeverAnsweredNamesItsOperation(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.hangUp = true

	_, stderr, err := cli(t, "retention", "evict", "node-4", base,
		"-confirm", "node-4", "-force")
	if err == nil {
		t.Fatal("a gesture the node never answered exited zero")
	}
	sent := node.lastGate().Get("op_id")
	if sent == "" {
		t.Fatal("the request carried no op_id, so an unanswered gesture has no " +
			"operation to finish it under")
	}
	// MINTED THE STATE LOG'S WAY, carrying its instant: the node refuses an
	// id that carries none (`op_id_invalid`), since no ledger could vouch
	// for it, so an id minted any other way is one the retry cannot use.
	if _, minted := statelog.OpMintedAt(sent); !minted {
		t.Errorf("the command sent op_id %q, which carries no mint instant — "+
			"the node refuses it", sent)
	}
	if want := "-op-id " + sent + " -force"; !strings.Contains(stderr, want) {
		t.Errorf("the unanswered gesture never says %q:\n%s", want, stderr)
	}
}

// A GESTURE'S OPERATION NAMES ITS NODE IN ONE STEP OF THE GRAMMAR, whatever
// the node's id holds.
//
// A node id may hold dots, and in the grammar a dot begins a step, so the
// name `evict-node-a.b` read as the name `evict-node-a` with a step `b`. The
// node goes into the name the way the route's does ([statelog.OpNamePart]).
//
// Mutation: compose the name from the bare node and the id is named another
// way than the route's.
func TestAGestureNamesADottedNodeInOneStep(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.hangUp = true

	if _, _, err := cli(t, "retention", "evict", "node-a.b", base,
		"-confirm", "node-a.b", "-force"); err == nil {
		t.Fatal("a gesture the node never answered exited zero")
	}
	sent := node.lastGate().Get("op_id")
	if want := "evict-" + statelog.OpNamePart("node-a.b"); !statelog.OpNamed(sent, want) {
		t.Errorf("the command sent op_id %q, want one named %q — the node's own "+
			"dot read as a step of the gesture", sent, want)
	}
}

// AN ANSWER THE NODE DID NOT WRITE IS NOT A REFUSAL. A reverse proxy's read
// timeout — a 504 with an HTML page, from a proxy set shorter than the fifty
// seconds the node takes to answer a gesture — and a 200 cut off part way
// through both leave what the node did unknown, and the node finishes a gesture
// whatever happens to the connection. Read as a refusal, the eviction printed
// no -op-id, and the only way on was a second gesture over every log the first
// one reached.
func TestAGateAnswerTheNodeDidNotWriteNamesItsOperation(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]func(w http.ResponseWriter){
		"a gateway timeout's page": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte("<html><body><h1>504 Gateway Time-out</h1></body></html>"))
		},
		"a bad gateway with a JSON body of its own": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"upstream closed the connection"}`))
		},
		"a 200 cut off part way through": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"node":"node-4","op_id":"01a0`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			node := newFakeRetentionNode(t)
			base := bootstrapForURL(t, node.server.URL)
			node.gateReply = reply

			_, stderr, err := cli(t, "retention", "evict", "node-4", base,
				"-confirm", "node-4")
			if err == nil {
				t.Fatal("a gesture whose answer never came from the node exited zero")
			}
			sent := node.lastGate().Get("op_id")
			if want := "-op-id " + sent; sent == "" || !strings.Contains(stderr, want) {
				t.Errorf("the gesture never says %q, so the only way on is a "+
					"second gesture:\n%s\n%v", want, stderr, err)
			}
		})
	}
}

// ONLY AN ANSWER CARRYING AN ENGINE ERROR CODE IS THE NODE'S REFUSAL. Every
// refusal the engine writes is JSON with an `error` code, so one without is
// something in front of it — and a refusal read as "no answer" would tell an
// operator a 409 that wrote nothing might have done what it refused.
func TestOnlyAnAnswerWithAnEngineCodeIsTheNodesRefusal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int
		body   string
		// marked is whether the answer carries the engine's mark, as every
		// answer the engine writes does and nothing in front of it sets.
		marked bool
		node   bool
	}{
		"an engine refusal":           {http.StatusConflict, `{"error":"eviction_refused","detail":"live"}`, true, true},
		"a drain":                     {http.StatusServiceUnavailable, `{"error":"draining"}`, true, true},
		"a route the node lacks":      {http.StatusNotFound, `{"error":"no_route","detail":"this node serves nothing at POST /x"}`, true, true},
		"a method the route refuses":  {http.StatusMethodNotAllowed, `{"error":"method_not_allowed"}`, true, true},
		"a gateway page":              {http.StatusGatewayTimeout, "<html>504</html>", false, false},
		"a 503 carrying no code":      {http.StatusServiceUnavailable, `{}`, true, false},
		"an empty 502":                {http.StatusBadGateway, "", false, false},
		"a 200 whose JSON is cut off": {http.StatusOK, `{"node":`, true, false},
		// FORGED: the engine's envelope, from something that is not the engine.
		"a proxy's 403 in the engine's shape": {http.StatusForbidden, `{"error":"unauthorized"}`, false, false},
		"a proxy's 503 in the engine's shape": {http.StatusServiceUnavailable, `{"error":"draining"}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.marked {
					w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			client := &nodeClient{base: server.URL, token: "t", http: httpx.Client(nodeRequestTimeout)}
			var into map[string]any
			err := client.post(t.Context(), "/worklet/retention/evict/node-4", &into)
			var lost noAnswer
			if got := !errors.As(err, &lost); err == nil || got != tc.node {
				t.Errorf("%d %q = %v; the node's own answer %v, want %v", tc.status,
					tc.body, err, got, tc.node)
			}
		})
	}
}

// `crewlet retention readmit` IS REFUSED FOR A NODE BELOW THE TRIM FLOOR, and
// the refusal prints the node's position beside the floor — end to end, from
// the verb through the route and the writer to a real engine's register,
// floors and log.
//
// This is what the reference and the retention guide promised and what nothing
// did: the verb wrote the inverse record for any node and printed `applied`,
// so an operator readmitting a machine that was still offline put back the
// very pin the eviction had lifted and was told it had worked.
func TestReadmittingANodeBelowTheFloorIsRefused(t *testing.T) {
	t.Parallel()
	e := testEngine(t)
	boot := bootstrapFor(t, reservePort(t))
	surface, err := serveNode(t, boot, e)
	if err != nil {
		t.Fatalf("serveAPI: %v", err)
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	base := "http://127.0.0.1:" + strconv.Itoa(boot.API.Port)
	// THE FIXTURE'S OWN CREDENTIAL, through the environment [cli] sets:
	// the command takes one there and nowhere else.
	node := []string{"-api", base}
	deadline := time.Now().Add(20 * time.Second)
	for !e.StateLogHydrated(t.Context()) {
		if time.Now().After(deadline) {
			t.Fatal("the node never established its state log")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// TWO EVICTIONS, so the log is far enough along for a floor to pass a
	// node that has applied nothing.
	for _, away := range []string{"node-away", "node-spare"} {
		if _, _, err := cli(t, append([]string{"retention", "evict", away,
			"-confirm", away}, node...)...); err != nil {
			t.Fatalf("evict %s: %v", away, err)
		}
	}
	client := &nodeClient{base: base, token: cliFixtureToken, http: httpxtest.Pool(t)}
	var report retentionReport
	if err := client.get(t.Context(), "/query/retention", &report); err != nil {
		t.Fatalf("read the retention report: %v", err)
	}
	var tracker retentionDomain
	for _, d := range report.Domains {
		if d.Domain == "tracker" {
			tracker = d
		}
	}
	if tracker.LastSeq < 2 {
		t.Fatalf("the tracker log ends at %d, too near its start for a floor to "+
			"pass a node at zero", tracker.LastSeq)
	}

	// THE FLEET MOVED ON WITHOUT IT: the trim published a floor at the log's
	// end while node-away's last heartbeat said it had applied nothing.
	fleet := e.Backends().Fleet
	if err := coordtest.SetFloor(t.Context(), fleet, coord.TrimFloor{
		Domain: "tracker", Generation: tracker.Generation,
		TrimTo: tracker.LastSeq, Floor: tracker.LastSeq,
		At: time.Now().UTC(), By: "peer",
	}); err != nil {
		t.Fatalf("publish the floor: %v", err)
	}
	reportAt := func(seq uint64) {
		t.Helper()
		if err := fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: "node-away", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{"tracker": {
				Generation: tracker.Generation, Seq: seq, AppliedThrough: seq}},
		}); err != nil {
			t.Fatalf("publish node-away's position: %v", err)
		}
	}
	readmit := append([]string{"retention", "readmit", "node-away",
		"-confirm", "node-away"}, node...)

	reportAt(0)
	stdout, _, err := cli(t, readmit...)
	if err == nil {
		t.Fatalf("a node at 0 against a floor of %d was readmitted:\n%s",
			tracker.LastSeq, stdout)
	}
	floor := strconv.FormatUint(tracker.LastSeq, 10)
	for _, want := range []string{"409", "readmission_refused", "node-away",
		"is 0", "below " + floor, "crewlet retention snapshots",
		"crewlet retention status"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal never says %q:\n%v", want, err)
		}
	}
	if strings.Contains(stdout, "applied") {
		t.Errorf("a refused readmission printed an outcome:\n%s", stdout)
	}

	// AND ONCE IT HAS APPLIED EVERY RECORD UP TO THE ONE BEFORE THE FLOOR,
	// IT IS TAKEN BACK.
	reportAt(tracker.LastSeq - 1)
	stdout, _, err = cli(t, readmit...)
	if err != nil {
		t.Fatalf("a node one record short of the floor was refused: %v", err)
	}
	if !strings.Contains(stdout, "tracker: applied at CREWLET_TRACKER_LOG") ||
		!strings.Contains(stdout, "pages: applied at CREWLET_PAGES_LOG") {
		t.Errorf("the readmission did not report landing on both logs:\n%s", stdout)
	}
	// AND THE WATERMARK IS READ FROM A REAL NODE'S ANSWER, which is the
	// one encoding every fixture here can drift from.
	if want := "tracker trim floor " + floor; !strings.Contains(stdout, want) {
		t.Errorf("the readmission printed no watermark from the node's own "+
			"report, want %q:\n%s", want, stdout)
	}
	if stdout, _, err := cli(t, append([]string{"retention", "status"}, node...)...); err != nil &&
		!strings.Contains(err.Error(), "alarm") {
		t.Fatalf("retention status against a real node: %v\n%s", err, stdout)
	} else if !strings.Contains(stdout, "node-away") {
		t.Errorf("retention status against a real node never lists node-away:\n%s", stdout)
	}

	// ONE WHOSE ROWS ARE OF A DELETED LOG IS READMITTED WITH THE FLAG, and the refusal without it says both ways. Mutations: send
	// the flag for an eviction alone, in the verb or in the route; say the eviction's words.
	if _, _, err := cli(t, append([]string{"retention", "evict", "node-away", "-confirm", "node-away"}, node...)...); err != nil {
		t.Fatalf("evict node-away once more: %v", err)
	}
	if err := fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-away", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{"tracker": {Generation: tracker.Generation, Seq: tracker.LastSeq,
			StreamCreatedAt: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)}}}); err != nil {
		t.Fatalf("publish node-away's position on a deleted log: %v", err)
	}
	_, _, err = cli(t, readmit...)
	if err == nil {
		t.Fatal("a node with rows of a deleted log was readmitted without the flag")
	}
	for _, want := range []string{"readmission_refused", "of a stream that was deleted", "take the snapshot of a node",
		"readmit it with -force and re-anchor there"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal never says %q:\n%v", want, err)
		}
	}
	if stdout, _, err = cli(t, append(readmit, "-force")...); err != nil || !strings.Contains(stdout, "tracker: applied") {
		t.Errorf("the forced readmission answered %v:\n%s", err, stdout)
	}
}

// A LOG'S DAILY INTAKE PRINTS AS MEASURED, AND AN UNMEASURED ONE AS A DASH.
//
// The column is what `log_ceiling_short` holds a ceiling against, so an
// operator reading the alarm needs to see it beside the ceiling. A measured
// zero is a log that took in nothing; a dash is a log nobody could measure —
// compacted, younger than a day, or on a node that has not ticked — and
// printing the second as `0 B` would claim the first.
func TestRetentionStatusPrintsEachLogsDailyIntake(t *testing.T) {
	node := newFakeRetentionNode(t)
	report := blockedReport()
	measured, nothing := uint64(3<<20), uint64(0)
	tracked := report.Domains[0]
	tracked.BytesPerDay = &measured
	idle := tracked
	idle.Domain, idle.Stream, idle.BytesPerDay = "pages", "CREWLET_PAGES_LOG", &nothing
	unmeasured := tracked
	unmeasured.Domain, unmeasured.Stream, unmeasured.BytesPerDay =
		"usage", "CREWLET_USAGE_LOG", nil
	report.Domains = []statelog.DomainReport{tracked, idle, unmeasured}
	node.report = report

	stdout, _, _ := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
	if !strings.Contains(stdout, "PER DAY") {
		t.Fatalf("the domain table has no daily intake column:\n%s", stdout)
	}
	for domain, want := range map[string]string{
		"tracker": "3.0 MiB", "pages": "0 B", "usage": " - ",
	} {
		row := lineStarting(stdout, domain+" ")
		if !strings.Contains(row, want) {
			t.Errorf("%s's row reads %q, want %q in it", domain, row, want)
		}
	}
	// AND THE DASH IS THE ONLY THING THE UNMEASURED LOG SAYS: a row that
	// printed `0 B` beside another column's dash would still carry one.
	if row := lineStarting(stdout, "usage "); strings.Contains(row, "0 B") {
		t.Errorf("the unmeasured log's row claims a measured zero: %q", row)
	}
}

// lineStarting is the first line of out that begins with prefix.
func lineStarting(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// WHAT THE BROKER KEEPS AND COULDN'T COMPARE IS SAID AND IS NO ALARM: the old blocks with the day they go,
// and each copy nobody could tell of with the reason.
//
// Mutation: leave a table out, print an empty one, or exit non-zero for either.
func TestRetentionStatusSaysWhatTheBrokerKeepsAndCouldNotCompare(t *testing.T) {
	t.Parallel()
	node := newFakeRetentionNode(t)
	report := blockedReport()
	report.Alarms = nil
	node.report = report
	status := func() string {
		t.Helper()
		stdout, stderr, err := cli(t, "retention", "status", bootstrapForURL(t, node.server.URL))
		if err != nil {
			t.Fatalf("a node without an alarm exited non-zero: %v\n%s", err, stderr)
		}
		return stdout
	}
	if out := status(); strings.Contains(out, "OLD BLOCKS") || strings.Contains(out, "LAST WHOLE") || strings.Contains(out, "NOT COMPARED") {
		t.Errorf("a node that has nothing to say of its broker's copies says it:\n%s", out)
	}
	at := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	node.report.SetAside = []statelog.SetAsideReport{{Stream: "MAIL", Dir: "/data/set-aside/MAIL/1", KeptUntil: &at}, {Stream: "OLD", Dir: "/data/set-aside/OLD/1"}}
	node.report.Uncompared = []statelog.UncomparedReport{{Stream: "POST", Beside: "node-2", Since: at, Why: "member node-2 is stopped"}}
	node.report.LastWhole = &statelog.LastWholeReport{Streams: 2, Bytes: 3 << 30, Dirs: []string{"/data/last-whole", "/data/set-aside"}, KeptUntil: &at, GivenUp: 1}
	out := strings.Join(strings.Fields(status()), " ")
	for _, want := range []string{"KEPT AT LEAST UNTIL MAIL /data/set-aside/MAIL/1 2031-04-02T03:14:00Z OLD /data/set-aside/OLD/1 - LAST WHOLE",
		"WHY POST node-2 2031-04-02T03:14:00Z member node-2 is stopped",
		"KEPT AT LEAST UNTIL 2 stream(s) 3.0 GiB 1 /data/last-whole, /data/set-aside 2031-04-02T03:14:00Z"} {
		if !strings.Contains(out, want) {
			t.Errorf("it doesn't say %q:\n%s", want, out)
		}
	}
}
