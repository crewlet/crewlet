package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fakeReanchorNode answers a reanchor, recording what it was asked for.
type fakeReanchorNode struct {
	server *httptest.Server

	reanchorConfirm string

	// reanchorCase is the case the node's status reports — "recreated" when
	// unset, none at all when it is "-", and "no case" where reanchorBarred comes first — with reanchorCursor the
	// sequence it would put the checkpoint at.
	reanchorCase   string
	reanchorCursor uint64

	// reanchorDiscards makes the status name a record written after a
	// restore that the node's rows do not hold, and reanchorDiscard is
	// whether the transition was asked to discard it.
	reanchorDiscards bool

	// reanchorEvicted is how many records of evicted nodes the answer says it skipped.
	reanchorEvicted int

	// reanchorOver is the open generation the answer says it opened the next one over, and
	// reanchorHolders who was seen there.
	reanchorOver    int
	reanchorHolders []string
	// reanchorMore is what else the answer holds of an open generation.
	reanchorMore map[string]any

	reanchorGone    bool
	reanchorDiscard bool

	// reanchorBarred is why the status says no reanchor is taken here, and
	// report the retention report it is printed beside, unanswered when nil.
	reanchorBarred string

	// reanchorForcing is why the status says a reanchor takes -force, and
	// reanchorOwnCopy whether each node keeps its own copy of the log.
	reanchorForcing string

	// reanchorLeavesOut is what it says of later records that build on a loss.
	reanchorLeavesOut string
	// reanchorGivesBack is what it says a loss gives back.
	reanchorGivesBack string
	// reanchorOut is what it says of a node that is evicted itself.
	reanchorOut     string
	reanchorOwnCopy bool

	// reanchorSnapshot is the node's own snapshot that holds more, where the status names one.
	reanchorSnapshot *engine.OwnSnapshot
	report           *statelog.Report

	// reanchorTakes is how long the transition takes to answer — a node
	// rebuilding its consumer on a slow metadata group.
	reanchorTakes time.Duration

	// statusTakes is how long its status does: a node counting a long log.
	statusTakes time.Duration
}

func newFakeReanchorNode(t *testing.T) *fakeReanchorNode {
	t.Helper()
	n := &fakeReanchorNode{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /query/retention", func(w http.ResponseWriter, r *http.Request) {
		if n.report == nil {
			http.NotFound(w, r)
			return
		}
		reply(w, n.report)
	})
	mux.HandleFunc("GET /worklet/retention/reanchor", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("whole") != "true" {
			t.Errorf("the command asks for %s, want the whole count", r.URL)
		}
		time.Sleep(n.statusTakes) //fixedwait:simulated a node that counts for longer than an ordinary call waits
		body := map[string]any{
			"stream": r.URL.Query().Get("stream"), "generation": 0,
			"created_at": "2031-04-02T03:00:00Z",
		}
		switch n.reanchorCase {
		case "-":
			body["nothing_to_reanchor"] = "it still holds every record the rows are missing"
		case "no case": // what bars it comes first
		case "":
			body["case"], body["cursor"] = "recreated", n.reanchorCursor
		default:
			body["case"], body["cursor"] = n.reanchorCase, n.reanchorCursor
		}
		if n.reanchorDiscards {
			body["discards"] = discardedRecord()
			body["discarding"] = "statelog: reanchor refused: it holds records this " +
				"node's rows do not; re-run with the discard flag"
		}
		if n.reanchorGone {
			body["gone"] = map[string]any{"from": 31, "to": 35}
			body["discarding"] = "its records from 31 to 35 are gone; re-run with the discard flag"
		}
		if n.reanchorBarred != "" {
			body["barred"] = n.reanchorBarred
		}
		if n.reanchorForcing != "" {
			body["forcing"] = n.reanchorForcing
		}
		if n.reanchorLeavesOut != "" {
			body["leaves_out"] = n.reanchorLeavesOut
		}
		if n.reanchorGivesBack != "" {
			body["gives_back"] = n.reanchorGivesBack
		}
		if n.reanchorOut != "" {
			body["own_eviction"] = n.reanchorOut
		}
		if n.reanchorOwnCopy {
			body["own_copy"] = true
		}
		if n.reanchorSnapshot != nil {
			body["own_snapshot"] = n.reanchorSnapshot
		}
		reply(w, body)
	})
	mux.HandleFunc("POST /worklet/retention/reanchor", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(n.reanchorTakes) //fixedwait:simulated a node that starts a log anew for longer than an ordinary call waits
		n.reanchorConfirm = r.URL.Query().Get("confirm")
		n.reanchorDiscard = r.URL.Query().Get("discard") == "true"
		which := n.reanchorCase
		if which == "" {
			which = "recreated"
		}
		answer := map[string]any{
			"stream": r.URL.Query().Get("stream"), "generation": 1,
			"case": which, "cursor": n.reanchorCursor,
		}
		switch {
		case n.reanchorDiscard && n.reanchorGone:
			answer["gone"] = map[string]any{"from": 31, "to": 35}
		case n.reanchorDiscard:
			answer["discarded"] = discardedRecord()
		}
		if n.reanchorEvicted > 0 {
			answer["void_of_evicted"], answer["newest_void"] = n.reanchorEvicted, discardedRecord()
			answer["void_writers"] = []string{"node-c", "node-d"}
		}
		maps.Copy(answer, n.reanchorMore)
		if n.reanchorOver > 0 {
			answer["over"], answer["holders"] = n.reanchorOver, n.reanchorHolders
		}
		if r.URL.Query().Get("force") == "true" {
			answer["given_up"] = []map[string]any{{"node": "node-b", "generation": 2}, {"node": "node-c", "generation": 3}}
		}
		reply(w, answer)
	})
	n.server = httptest.NewServer(mux)
	t.Cleanup(n.server.Close)
	return n
}

func reply(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// TestAReanchorPrintsTheValueItWillConfirmAgainst.
//
// The confirmation means "I looked at the thing I am re-anchoring", so the
// verb prints it and refuses, rather than reading it and feeding it straight
// back — which would be confirming against its own output.
func TestAReanchorPrintsTheValueItWillConfirmAgainst(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)

	stdout, _, err := cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG")
	if err == nil {
		t.Fatal("a reanchor with no confirmation was accepted")
	}
	if !strings.Contains(stdout, "2031-04-02T03:00:00Z") {
		t.Fatalf("the verb did not print the value to confirm against:\n%s", stdout)
	}
	if !strings.Contains(stdout, "does NOT recover records") {
		t.Errorf("the verb does not say what a reanchor loses:\n%s", stdout)
	}
	for _, want := range []string{"RECREATED", "first surviving record"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the recreated prompt never says %q:\n%s", want, stdout)
		}
	}
	if node.reanchorConfirm != "" {
		t.Fatalf("the node was asked to re-anchor anyway, confirming %q",
			node.reanchorConfirm)
	}

	stdout, _, err = cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z")
	if err != nil {
		t.Fatalf("reanchor: %v", err)
	}
	if node.reanchorConfirm != "2031-04-02T03:00:00Z" {
		t.Fatalf("the node was asked to re-anchor confirming %q", node.reanchorConfirm)
	}
	for _, want := range []string{"generation 1", "(recreated)", "first surviving record"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report never says %q:\n%s", want, stdout)
		}
	}
}

// TestAReanchorNamesTheCaseTheOperatorConfirms: a restored log is followed from
// its END and a recreated one from its first record, which is the one fact
// about the transition the operator has to agree with — so the prompt says
// which, before the confirmation, and the report says which again after.
func TestAReanchorNamesTheCaseTheOperatorConfirms(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.reanchorCase, node.reanchorCursor = "restored", 7000

	stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
	if err == nil {
		t.Fatal("a reanchor with no confirmation was accepted")
	}
	for _, want := range []string{"RESTORED", "7000", "END", "none of them is replayed",
		"-confirm 2031-04-02T03:00:00Z"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the restored prompt never says %q:\n%s", want, stdout)
		}
	}
	stdout, _, err = cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z")
	if err != nil {
		t.Fatalf("reanchor: %v", err)
	}
	for _, want := range []string{"(restored)", "from its end, after sequence 7000"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the restored report never says %q:\n%s", want, stdout)
		}
	}

}

// NOTHING IS TO BE DONE only where the node follows its log. Where something comes before a reanchor the prompt doesn't begin with that,
// though there is no case then either: whoever reads it stops there. No command is printed in any of them.
//
// Mutations: go by the case first; print that there is nothing to re-anchor before what bars it.
func TestTheVerbSaysThereIsNothingToDoOnlyWhereThereIsNot(t *testing.T) {
	t.Parallel()
	const nothing, barred = "There is nothing to re-anchor: ", "No flag lets this reanchor through: "
	for name, tc := range map[string]struct{ which, bars, begins string }{
		"the node follows its log":                {"-", "", nothing},
		"another node re-anchored it past this":   {"no case", `"node-b" has re-anchored it past this node. Adopt its snapshot instead`, barred},
		"its database was replaced by an old one": {"no case", "its database was replaced by an older copy. Put the replaced one back", barred},
		"each node stopped at the log":            {"no case", "none of them follows it", barred},
		"a case, and a node that runs":            {"restored", "node-b is running", barred},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := newFakeReanchorNode(t)
			node.reanchorCase, node.reanchorBarred = tc.which, tc.bars
			stdout, _, err := cli(t, "retention", "reanchor", bootstrapForURL(t, node.server.URL), "-stream", "CREWLET_TRACKER_LOG")
			other := map[string]string{nothing: barred, barred: nothing}[tc.begins]
			if err == nil || !strings.Contains(stdout, "\n\n"+tc.begins+tc.bars) || strings.Contains(stdout, other) {
				t.Errorf("it prints (%v)\n%s\nwant %q before %q, and no %q", err, stdout, tc.begins, tc.bars, other)
			}
			if strings.Contains(stdout, "-confirm") {
				t.Errorf("it prints a command:\n%s", stdout)
			}
		})
	}
}

// TestAReanchorShowsEveryLogThatLostRecords: the other nodes replace their whole
// database with the one the first reanchor runs on, so the prompt shows how far each
// node reaches on every log that lost records before it offers the command, and says
// so when it couldn't.
func TestAReanchorShowsEveryLogThatLostRecords(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)
	prompt := func() string {
		t.Helper()
		stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
		if err == nil {
			t.Fatal("a reanchor with no confirmation was accepted")
		}
		return stdout
	}
	if said := prompt(); !strings.Contains(said, "Couldn't read how far each node's rows reach") ||
		!strings.Contains(said, "-confirm 2031-04-02T03:00:00Z") {
		t.Fatalf("with the report unread the prompt says:\n%s", said)
	}
	node.report = &statelog.Report{Domains: []statelog.DomainReport{
		{Domain: "tracker", Stream: "CREWLET_TRACKER_LOG", LastSeq: 100, LostRecords: []statelog.RowsReach{
			{NodeID: "node-a", Seq: 107, Rows: statelog.RowsPastEnd, Furthest: true},
			{NodeID: "node-b", Seq: 99, Rows: statelog.RowsWithin}}},
		{Domain: "pages", Stream: "CREWLET_PAGES_LOG", LastSeq: 200, LostRecords: []statelog.RowsReach{
			{NodeID: "node-b", Seq: 198, Rows: statelog.RowsOtherHistory, Furthest: true}}},
		{Domain: "iam", Stream: "CREWLET_IAM_LOG", LastSeq: 5, LostRecords: []statelog.RowsReach{
			{NodeID: "node-c", Seq: 3, Rows: statelog.RowsOtherStream, Furthest: true}}},
		{Domain: "chat", Stream: "CREWLET_QUIET", LastSeq: 300},
	}}
	said := prompt()
	block, rest, _ := strings.Cut(said, "Re-anchor all of them on one node.")
	for _, want := range []string{"LOGS THAT LOST RECORDS", "past its end, the furthest", "another history",
		"within the log\n", "of the deleted stream", "107", "198", "CREWLET_PAGES_LOG"} {
		if !strings.Contains(block, want) {
			t.Errorf("the prompt never shows %q:\n%s", want, said)
		}
	}
	if strings.Contains(block, "CREWLET_QUIET") {
		t.Errorf("the prompt shows a log that lost nothing:\n%s", said)
	}
	if !strings.Contains(rest, "-confirm 2031-04-02T03:00:00Z") {
		t.Errorf("the command isn't offered after the logs:\n%s", said)
	}

	// ONE THAT HAD READ FURTHER COMES FIRST, in the table and before the command, which then says what it is for.
	node.report.Domains[0].LostRecords[1].Read, node.report.Domains[0].LostRecords[0].Furthest = 112, false
	node.reanchorForcing = "node-b had read CREWLET_TRACKER_LOG up to 112."
	node.reanchorLeavesOut = "Records that build on what is given up may be left out too"
	node.reanchorGivesBack = "Go through who lost access lately"
	node.reanchorOut = "This node is evicted, and node-b readmits it"
	said = prompt()
	at := -1
	for _, want := range []string{node.reanchorOut + ".\n", "within the log, had read 112\n", "says what it can put back", node.reanchorForcing,
		node.reanchorLeavesOut + ".\n", node.reanchorGivesBack + ".\n",
		"Only if you accept that, re-run with:\n", "-confirm 2031-04-02T03:00:00Z -force\n"} {
		next := strings.Index(said, want)
		if next <= at {
			t.Fatalf("the prompt doesn't show %q, or not in its place:\n%s", want, said)
		}
		at = next
	}

	// NOR IS ANYBODY THE FURTHEST BESIDE A ROW THAT CAN'T BE READ, and it says how that node's reads again.
	lost := node.report.Domains[0].LostRecords
	node.report.Domains[0].LostRecords = append(slices.Clone(lost), statelog.RowsReach{NodeID: "node-d", Rows: statelog.RowsUnread})
	said = prompt()
	if !regexp.MustCompile(`node-d +\? +unknown, its row can't be read\n`).MatchString(said) {
		t.Errorf("the prompt doesn't show that nobody knows how far node-d's rows reach:\n%s", said)
	}
	if !strings.Contains(said, "may reach further than every other here. Start it") || !strings.Contains(said, "gone for good, evict it") {
		t.Errorf("the prompt doesn't say how node-d's row reads again:\n%s", said)
	}
	node.report.Domains[0].LostRecords = lost

	// NO COMMAND WHERE NONE GETS THROUGH.
	node.reanchorBarred = "node-b already re-anchored CREWLET_PAGES_LOG past this node's rows."
	if said := prompt(); !strings.Contains(said, node.reanchorBarred) || strings.Contains(said, "-confirm") {
		t.Errorf("a reanchor that would split the fleet prints:\n%s", said)
	}
	// BUT WHAT ELSE GOES with the eviction that it asks for, and so where the case itself is refused.
	for _, refused := range []string{node.reanchorCase, "-"} {
		node.reanchorCase = refused
		if said := prompt(); !strings.Contains(said, "\n"+node.reanchorLeavesOut+".\n") || !strings.Contains(said, "\n"+node.reanchorGivesBack+".\n") ||
			!strings.HasPrefix(said[strings.Index(said, "\n\n")+2:], node.reanchorOut) {
			t.Errorf("a refusal that sends to evict leaves out what else goes, or first that this node is evicted:\n%s", said)
		}
	}
}

// A LOG EACH NODE KEEPS ITS OWN COPY OF is not followed from its end, and nobody adopts
// for its reanchor, so the prompt says neither. Where records of it are gone that these
// rows never held it says that, and offers the flag that goes on without them.
func TestAReanchorOfALogEachNodeKeepsSaysWhereItGoesOn(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	node.reanchorCase, node.reanchorCursor, node.reanchorOwnCopy = "restored", 41, true
	base := bootstrapForURL(t, node.server.URL)
	prompt := func() string {
		t.Helper()
		stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_USAGE_LOG")
		if err == nil {
			t.Fatal("a reanchor with no confirmation was accepted")
		}
		return stdout
	}
	said := prompt()
	if !strings.Contains(said, "FIRST RECORD WRITTEN SINCE THE RESTORE, after sequence 41") ||
		strings.Contains(said, "from its END") || strings.Contains(said, "adopts a snapshot from this one") ||
		strings.Contains(said, "-force") {
		t.Errorf("the prompt says:\n%s", said)
	}
	node.reanchorForcing = "CREWLET_USAGE_LOG no longer holds records this node's rows lack"
	if said = prompt(); !strings.Contains(said, node.reanchorForcing) ||
		!strings.Contains(said, "-confirm 2031-04-02T03:00:00Z -force") {
		t.Errorf("a reanchor that goes on without records prints:\n%s", said)
	}
	stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_USAGE_LOG",
		"-confirm", "2031-04-02T03:00:00Z", "-force")
	if err != nil || !strings.Contains(stdout, "from the first record written since the restore") {
		t.Errorf("the reanchor answered %v:\n%s", err, stdout)
	}
}

// discardedRecord is the record the fake node names as written after a restore.
func discardedRecord() map[string]any {
	return map[string]any{
		"seq": 7100, "kind": "task", "subject": "task.t-1",
		"writer": "node-b", "op_id": "op-b-1", "stored_at": "2031-04-02T04:00:00Z",
	}
}

// TestAReanchorThatWouldDiscardSaysSoAndOffersTheFlag: a restored log holding
// records written after the restore that this node's rows do not hold is one a
// reanchor would apply nowhere, so the prompt says so — naming the node's own
// refusal — and the command it offers carries -discard, which the transition
// then passes on and whose answer names what it discarded.
func TestAReanchorThatWouldDiscardSaysSoAndOffersTheFlag(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.reanchorCase, node.reanchorCursor, node.reanchorDiscards = "restored", 7100, true

	stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
	if err == nil {
		t.Fatal("a reanchor with no confirmation was accepted")
	}
	for _, want := range []string{"discard flag", "-confirm 2031-04-02T03:00:00Z -discard"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the prompt never says %q:\n%s", want, stdout)
		}
	}

	_, _, err = cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z")
	if err != nil {
		t.Fatalf("reanchor: %v", err)
	}
	if node.reanchorDiscard {
		t.Fatal("the node was asked to discard although the flag was not given")
	}

	stdout, _, err = cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z", "-discard")
	if err != nil {
		t.Fatalf("reanchor -discard: %v", err)
	}
	if !node.reanchorDiscard {
		t.Fatal("-discard never reached the node")
	}
	for _, want := range []string{"applied on no node", "sequence 7100", "node-b", "op-b-1"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report never says %q:\n%s", want, stdout)
		}
	}
}

// WHOM THE FORCE FLAG WENT PAST IS NAMED IN THE ANSWER: one can have re-anchored after the
// refusal the operator read, which named another.
//
// Mutation: answer without them.
func TestAForcedReanchorSaysWhomItWentPast(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	stdout, _, err := cli(t, "retention", "reanchor", bootstrapForURL(t, node.server.URL),
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z", "-force")
	if err != nil || !strings.Contains(stdout, "It went past node-b at generation 2 and node-c at generation 3") {
		t.Errorf("the reanchor answered %v:\n%s", err, stdout)
	}
}

// RECORDS THE LOG LOST TO THE TRIM ARE SAID WITH NO RECORD TO NAME: the prompt says which
// are gone and offers the flag, and the answer says what was gone on without.
//
// Mutation: offer the flag only where a record is named; answer without the range.
func TestAReanchorSaysWhichRecordsAreGone(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.reanchorCase, node.reanchorCursor, node.reanchorGone = "restored", 40, true
	stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
	if err == nil || !strings.Contains(stdout, "from 31 to 35 are gone") || !strings.Contains(stdout, " -discard\n") {
		t.Errorf("the prompt answered %v:\n%s", err, stdout)
	}
	stdout, _, err = cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z", "-discard")
	if err != nil || !strings.Contains(stdout, "from 31 to 35 were gone") {
		t.Errorf("the reanchor answered %v:\n%s", err, stdout)
	}
}

// A REANCHOR DONE AGAIN SAYS WHERE IT GOES ON AND WHOSE RECORDS IT LEAVES OUT: from the
// node's own checkpoint, so nothing is said of the log's end or of records its rows lack,
// which it applies.
//
// Mutation: print the recreated case's words, or the restored one's of what is discarded.
func TestAReanchorDoneAgainSaysWhereItGoesOn(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.reanchorCase, node.reanchorCursor, node.reanchorDiscards = "repeated", 30, true
	stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
	if err == nil {
		t.Fatal("a reanchor with no confirmation was accepted")
	}
	if !strings.Contains(stdout, "THIS NODE'S LAST REANCHOR") || !strings.Contains(stdout, "CHECKPOINT, after sequence 30") ||
		!strings.Contains(stdout, "-discard") || strings.Contains(stdout, "RECREATED") {
		t.Errorf("the prompt says:\n%s", stdout)
	}
	stdout, _, err = cli(t, "retention", "reanchor", base,
		"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z", "-discard")
	if err != nil || !strings.Contains(stdout, "own checkpoint again, after sequence 30") ||
		!strings.Contains(stdout, "op-b-1") || strings.Contains(stdout, "did not hold") {
		t.Errorf("the reanchor answered %v:\n%s", err, stdout)
	}
}

// WHERE ANOTHER NODE SERVES THE LOG, the command says that nothing is opened and that nobody else has to take a snapshot, or
// whoever runs it goes looking for the nodes that would have to take this one's snapshot.
//
// Mutations: answer with the words of the lost case; leave out who serves it, what was given up, that email is stopped,
// or where this node is still evicted.
func TestAReanchorBesideAServedLogSaysThatNothingIsOpened(t *testing.T) {
	t.Parallel()
	node := newFakeReanchorNode(t)
	base := bootstrapForURL(t, node.server.URL)
	node.reanchorCase, node.reanchorCursor = string(statelog.ReanchorServed), 30
	node.reanchorMore = map[string]any{"served_by": []string{"node-b", "node-c"}, "read_before": statelog.HeldRecord{
		StreamCreatedAt: time.Unix(1700000000, 0), Seq: 41, StoredAt: time.Unix(1700000041, 0)}}
	stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
	if err == nil || !strings.Contains(stdout, "ANOTHER NODE SERVES IT AS IT IS") || !strings.Contains(stdout, "after sequence 30") ||
		strings.Contains(stdout, "adopts a snapshot") {
		t.Errorf("unconfirmed it answers %v and says:\n%s", err, stdout)
	}
	confirmed := []string{"retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z", "-discard"}
	stdout, _, err = cli(t, confirmed...)
	if err != nil || !strings.Contains(stdout, "node-b and node-c serve it now") || !strings.Contains(stdout, "No generation was opened") ||
		!strings.Contains(stdout, "record 41") || strings.Contains(stdout, "adopts") || strings.Contains(stdout, "NO NODE CAN WRITE") {
		t.Errorf("confirmed it answers %v and says:\n%s", err, stdout)
	}
	if strings.Contains(stdout, "email") {
		t.Errorf("it speaks of email, which wasn't stopped:\n%s", stdout)
	}
	// Forced past a node's rows, it isn't done: the answer says who can write, and what is still to be run.
	node.reanchorMore["writes_wait_on"] = []string{"node-d"}
	if stdout, _, err = cli(t, append(confirmed, "-force")...); err != nil || !strings.Contains(stdout, "NO NODE CAN WRITE TO CREWLET_TRACKER_LOG YET") ||
		!strings.Contains(stdout, "on node-b, or stop it, "+statelog.MoveAside) || !strings.Contains(stdout, "crewlet retention evict node-d -confirm node-d\n") {
		t.Errorf("forced past node-d it answers %v and says:\n%s", err, stdout)
	}
	delete(node.reanchorMore, "writes_wait_on")
	const unread = "node-x's row in the positions register can't be read, so nobody can say how far it had read"
	if strings.Contains(stdout, unread) {
		t.Errorf("it speaks of a row that can't be read, and there is none:\n%s", stdout)
	}
	node.reanchorMore["rows_unread"] = []string{"node-x"}
	if stdout, _, err = cli(t, append(confirmed, "-force")...); err != nil || !strings.Contains(stdout, unread) {
		t.Errorf("past a row that can't be read it answers %v and says:\n%s", err, stdout)
	}
	delete(node.reanchorMore, "rows_unread")
	delete(node.reanchorMore, "read_before")
	node.reanchorMore["email_stopped"] = true
	if stdout, _, err = cli(t, confirmed...); err != nil || !strings.Contains(stdout, "which nobody could say") ||
		!strings.Contains(stdout, "take and send no email until") {
		t.Errorf("where nobody could say how far, it answers %v and says:\n%s", err, stdout)
	}
	node.reanchorMore["still_evicted"] = engine.StillEvicted{Logs: []string{"pages"}, Back: "Readmit it on another"}
	if stdout, _, err = cli(t, confirmed...); err != nil || !strings.Contains(stdout, "still evicted from pages") ||
		!strings.Contains(stdout, "Readmit it on another.\n") {
		t.Errorf("still evicted from another log it answers %v and says:\n%s", err, stdout)
	}
}

// A REANCHOR THAT SKIPS A GENERATION SAYS WHAT WENT WITH IT: what the operator gave up, in no
// words of a restore, and how much the evicted nodes had written there.
//
// Mutations: call it written after the restore; leave the evicted ones' count out, their names, or their newest.
func TestAReanchorSaysWhatItSkipped(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"abandoned", "recreated"} {
		node := newFakeReanchorNode(t)
		base := bootstrapForURL(t, node.server.URL)
		node.reanchorCase, node.reanchorCursor, node.reanchorDiscards, node.reanchorEvicted = which, 30, true, 3
		stdout, _, err := cli(t, "retention", "reanchor", base, "-stream", "CREWLET_TRACKER_LOG")
		if err == nil || !strings.Contains(stdout, "discard flag") || !strings.Contains(stdout, " -discard\n") {
			t.Errorf("%s: the prompt answered %v and says:\n%s", which, err, stdout)
		}
		stdout, _, err = cli(t, "retention", "reanchor", base,
			"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z", "-discard")
		if err != nil || !strings.Contains(stdout, "in the generations it skips are applied on no node, as you accepted") ||
			!strings.Contains(stdout, "op-b-1") ||
			!strings.Contains(stdout, `It also skips 3 records by evicted nodes ("node-c" and "node-d"). Evicting them gave up all `+
				"that only they had, what they wrote before the eviction too; the newest was ") ||
			strings.Contains(stdout, "after the restore") {
			t.Errorf("%s: the reanchor answered %v:\n%s", which, err, stdout)
		}
	}
}

// A REANCHOR OVER A REPLACED DATABASE SAYS WHICH GENERATION IT IS IN, and where it opened the
// next one, who loses by coming back afterwards.
//
// Mutations: say it goes on in the open generation in both; name nobody.
func TestAReanchorOfAReplacedDatabaseSaysWhoLosesByComingBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		over    int
		holders []string
		more    map[string]any
		says    []string
		not     string
	}{
		"in the open one": {says: []string{"in the generation that was open already"}, not: "email"},
		"in the next one": {over: 2, holders: []string{"node-b", "node-c"},
			says: []string{"through every record of generation 2",
				"If node-b or node-c comes back now, it takes this node's rows"}, not: "open already"},
		"in the next one, with nobody seen there": {over: 2,
			more: map[string]any{"gone": map[string]any{"from": 3, "to": 9}, "lost": statelog.LostReadings{{Opened: 2,
				Asked: true, HeldRecord: statelog.HeldRecord{StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC(), Generation: 1, Seq: 40}}}},
			says: []string{"generation 2 was opened over had read up to record 40 of generation 1. Neither the log nor this node's rows hold that",
				"Its records from 3 to 9 were gone from it", "If another node comes back from generation 2 now"}, not: "open already"},
		"in the next one, with nothing lost": {over: 2, more: map[string]any{"holds_more": true},
			says: []string{"hold records that the ones of generation 2 never had"}, not: "A trim had removed"},
		"in the next one, past one whose beginning is trimmed": {over: 2, more: map[string]any{"opener_gone": 3},
			says: []string{"A trim had removed the record that opened generation 3"}, not: "open already"},
		"in the open one, without what its last database had read": {more: map[string]any{"read_before": statelog.HeldRecord{
			StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC(), Seq: 40}},
			says: []string{"had read up to record 40 of generation 0 before its database was replaced"}, not: "comes back"},
		"in the open one, with email stopped": {more: map[string]any{"email_stopped": true},
			says: []string{"take and send no email until an administrator lifts the stop"}, not: "was stopped already"},
		"in the open one, with email stopped before": {more: map[string]any{"email_stopped": true, "email_stopped_already": true},
			says: []string{"was stopped already", "has to look anew before it is lifted"}, not: "comes back"},
		"in the open one, evicted from others still": {more: map[string]any{"still_evicted": engine.StillEvicted{
			Logs: []string{"iam", "pages"}, Unread: []string{"chat"}, Back: "Readmit it on another"}},
			says: []string{"still evicted from iam and pages, so every node drops what it writes there",
				"Whether it is still evicted from chat couldn't be read. Readmit it on another.\n"}, not: "comes back"},
		"in the open one, which keeps a node out": {
			more: map[string]any{"evicted": []statelog.EvictedThere{{Node: "node-b", By: "node-a", Seq: 7}},
				"discarded": statelog.TailRecord{Seq: 9, Kind: "task", Writer: "node-b"}},
			says: []string{"node-a evicted node-b at sequence 7 of the log", "crewlet retention readmit node-b -confirm node-b",
				"no node of that generation applies are given up"}, not: "comes back"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := newFakeReanchorNode(t)
			node.reanchorCase, node.reanchorCursor = "replaced", 30
			node.reanchorOver, node.reanchorHolders, node.reanchorMore = tc.over, tc.holders, tc.more
			stdout, _, err := cli(t, "retention", "reanchor", bootstrapForURL(t, node.server.URL),
				"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z")
			if err != nil || strings.Contains(stdout, tc.not) {
				t.Errorf("the reanchor answered %v:\n%s", err, stdout)
			}
			for _, says := range tc.says {
				if !strings.Contains(stdout, says) {
					t.Errorf("the answer doesn't say %q:\n%s", says, stdout)
				}
			}
		})
	}
}

// WHAT A GENERATION WAS OPENED OVER IS SAID AS IT WAS, in each case and from the answer that the node itself renders: which generation
// that was, whether this node's rows have it, and "you accepted" only of what somebody was asked about.
//
// Mutations: name the generation that is gone on over for each; say that it was accepted whoever had it.
func TestWhatAGenerationWasOpenedOverIsSaidAsItWas(t *testing.T) {
	t.Parallel()
	reading := func(seq uint64, opened uint32, asked, untold bool) statelog.LostReading {
		return statelog.LostReading{HeldRecord: statelog.HeldRecord{StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC(), Seq: seq},
			Opened: opened, Asked: asked, Untold: untold}
	}
	const accepted, unasked = "You accepted going on without it", "so nobody was asked"
	for name, tc := range map[string]struct {
		lost []statelog.LostReading
		says []string
		not  []string
	}{
		"asked about": {lost: []statelog.LostReading{reading(7, 1, true, false)}, says: []string{
			"The rows that generation 1 was opened over had read up to record 7 of generation 0. Neither the log nor this node's rows hold that. " +
				accepted}, not: []string{unasked}},
		"with evicted nodes alone": {lost: []statelog.LostReading{reading(7, 1, false, false)}, says: []string{
			"The rows that generation 1 was opened over had read up to record 7", unasked}, not: []string{accepted}},
		"where nobody can tell": {lost: []statelog.LostReading{reading(7, 1, true, true)}, says: []string{
			"nobody can tell any more whether this node's rows do. " + accepted}, not: []string{"Neither the log"}},
		"of two generations": {lost: []statelog.LostReading{reading(7, 1, true, false), reading(4, 3, false, false)}, says: []string{
			"generation 1 was opened over had read up to record 7", "generation 3 was opened over had read up to record 4", accepted, unasked},
			not: []string{"generation 2 was opened over"}},
		"with nothing lost": {not: []string{"was opened over had read", accepted, unasked}},
	} {
		for _, which := range []statelog.ReanchorCase{statelog.ReanchorAbandoned, statelog.ReanchorRestored, statelog.ReanchorPassed,
			statelog.ReanchorReplaced} {
			t.Run(name+", "+string(which), func(t *testing.T) {
				t.Parallel()
				node := newFakeReanchorNode(t)
				node.reanchorCase, node.reanchorCursor = string(which), 30
				node.reanchorMore = api.RenderReanchor("CREWLET_TRACKER_LOG", engine.Reanchored{ReanchorPlan: statelog.ReanchorPlan{
					Generation: 4, From: 2, Case: which, Cursor: 30, Opens: which == statelog.ReanchorReplaced, Lost: tc.lost}})
				stdout, _, err := cli(t, "retention", "reanchor", bootstrapForURL(t, node.server.URL),
					"-stream", "CREWLET_TRACKER_LOG", "-confirm", "2031-04-02T03:00:00Z")
				if err != nil {
					t.Fatalf("the reanchor answered %v:\n%s", err, stdout)
				}
				for _, says := range tc.says {
					if !strings.Contains(stdout, says) {
						t.Errorf("the answer doesn't say %q:\n%s", says, stdout)
					}
				}
				for _, not := range tc.not {
					if strings.Contains(stdout, not) {
						t.Errorf("the answer says %q:\n%s", not, stdout)
					}
				}
			})
		}
	}
}

// A REANCHOR IS WAITED FOR PAST THE ORDINARY TEN SECONDS.
//
// Once its generation record is on the log a reanchor rebuilds the node's
// consumer (a delete and a create of a replicated object), which on a slow
// metadata group outlasts the ten seconds every other call gets. The CLI gave
// up and reported a failure for a transition the node went on to finish.
//
// A client whose ORDINARY timeout is two seconds, against a node that answers
// the transition after four: the status read is answered at once, so only a
// transition sent through [nodeClient.patiently] can be waited for. Two
// seconds, not half of one: under the race detector on a shared runner half a
// second timed the status read out. Wiring is [TestAnOperatorCallIsGivenTenSeconds]'s.
func TestAReanchorIsWaitedForPastTheOrdinaryTimeout(t *testing.T) {
	t.Parallel()
	const ordinary = 2 * time.Second
	node := newFakeReanchorNode(t)
	node.reanchorCase, node.reanchorCursor = "restored", 7000
	node.reanchorTakes, node.statusTakes = 2*ordinary, 2*ordinary
	client := &nodeClient{base: node.server.URL, token: "t", http: httpx.Client(ordinary)}

	var stdout bytes.Buffer
	err := reanchor(t.Context(), client, reanchorAsk{
		stream: "CREWLET_TRACKER_LOG", confirm: "2031-04-02T03:00:00Z",
	}, &stdout)
	if err != nil {
		t.Fatalf("a reanchor the node answered after %s, past the client's own %s, was "+
			"reported as %v — the CLI gave up on a transition the node finished",
			node.reanchorTakes, ordinary, err)
	}
	if !strings.Contains(stdout.String(), "is re-anchored at generation") {
		t.Fatalf("the report does not say the log was re-anchored:\n%s", stdout.String())
	}
}

// AN OPERATOR CALL IS GIVEN TEN SECONDS, and a reanchor longer: the client
// every node-facing command builds waits nodeRequestTimeout, the figure that
// constant argues for, and the transition outlasts it. The case above proves
// the reanchor waits past whatever ordinary timeout its client has; this is
// what ties that to the ten seconds a real command gets.
func TestAnOperatorCallIsGivenTenSeconds(t *testing.T) {
	t.Parallel()
	if nodeRequestTimeout != 10*time.Second {
		t.Errorf("nodeRequestTimeout = %v, want 10s", nodeRequestTimeout)
	}
	if engine.GateCheckBudget >= nodeRequestTimeout {
		t.Errorf("a node takes up to %v to say what an eviction gives up, which the command doesn't wait for", engine.GateCheckBudget)
	}
	if reanchorRequestTimeout <= nodeRequestTimeout {
		t.Errorf("reanchorRequestTimeout = %v, which does not outlast the ordinary %v",
			reanchorRequestTimeout, nodeRequestTimeout)
	}
	client, err := nodeClientFor(noEnviron, []string{"-api", "http://127.0.0.1:1"},
		"retention reanchor", io.Discard, nil)
	if err != nil {
		t.Fatalf("nodeClientFor: %v", err)
	}
	if client.http.Timeout != nodeRequestTimeout {
		t.Errorf("a node-facing command waits %v, want nodeRequestTimeout (%v)",
			client.http.Timeout, nodeRequestTimeout)
	}
}
