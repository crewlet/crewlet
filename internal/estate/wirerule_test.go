package estate

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/rendezvous"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// wireInner, wirePromoted and wireArgs hold every shape the cases below need:
// a nested struct, a list of them, a pointer to one, an embedded struct's
// promoted fields, a map whose keys are data, a raw document that is data, and
// a field the wire never carries.
type (
	wireInner struct {
		Note  string `json:"note"`
		Count int
	}
	wirePromoted struct{ Zone string }
	wireArgs     struct {
		wirePromoted
		Name   string
		Inner  wireInner
		List   []wireInner
		Ptr    *wireInner
		ByName map[string]wireInner
		Raw    json.RawMessage
		Hidden string `json:"-"`
	}
)

// AN INPUT CROSSES WITH EVERY FIELD AT ITS ZERO LEFT OFF, and is otherwise
// json.Marshal's, byte for byte: a field a later build adds reaches an older
// data node only where a write sets it, so a write that does not is served by
// either build.
//
// Mutation: drop OmitZeroStructFields from inputEncoding and the zero value
// goes on the wire as every one of its keys.
func TestAnInputLeavesEveryFieldAtItsZeroOffTheWire(t *testing.T) {
	t.Parallel()
	zero, err := encodeInput(wireArgs{})
	if err != nil || string(zero) != `{}` {
		t.Fatalf("a zero input crosses as (%s, %v), want {} — no key at all", zero, err)
	}
	set := wireArgs{wirePromoted: wirePromoted{Zone: "z"}, Name: "n", Inner: wireInner{Note: "<b>&"},
		List: []wireInner{{Count: 2}}, ByName: map[string]wireInner{"k": {}}, Raw: json.RawMessage(`[1]`)}
	got, err := encodeInput(set)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"Zone":"z","Name":"n","Inner":{"note":"\u003cb\u003e\u0026"},"List":[{"Count":2}],` +
		`"ByName":{"k":{}},"Raw":[1]}`
	if string(got) != want {
		t.Errorf("an input crosses as\n%s\nwant json.Marshal's encoding of every value it holds\n%s", got, want)
	}
}

// EVERY KEY A TYPE DOES NOT DECLARE IS NAMED, AT EVERY DEPTH, AND ONCE: in a
// nested struct, in a list's elements (once for the list), behind a pointer,
// and a `-` field's name; a promoted field, a name in another case, a map's
// keys and a raw document's inside are declared or data, as the standard
// library reads them.
//
// Mutation: decode with json.Unmarshal and no key is named; strike a member
// only from the element the decoder pointed at, and the list's is named twice.
func TestEveryKeyATypeDoesNotDeclareIsNamedAtEveryDepth(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"name":"another case","Zone":"promoted",` +
		`"Inner":{"note":"n","went_on":true},` +
		`"List":[{"note":"a"},{"note":"b","went_on":1},{"went_on":2}],` +
		`"Ptr":{"later":"x"},` +
		`"ByName":{"any key at all":{"note":"data"}},` +
		`"Raw":{"anything":{"nested":true}},` +
		`"Hidden":"h","top":1}`)
	var into wireArgs
	unknown, err := decodeInput(raw, &into)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []string{"Hidden", "Inner.went_on", "List[].went_on", "Ptr.later", "top"}
	if !slices.Equal(unknown, want) {
		t.Errorf("the keys named are %q, want %q", unknown, want)
	}

	whole := []byte(`{"name":"another case","Zone":"promoted","Inner":{"note":"n"},` +
		`"List":[{"note":"a"}],"ByName":{"any key at all":{"note":"data"}},"Raw":{"anything":1}}`)
	into = wireArgs{}
	if unknown, err = decodeInput(whole, &into); err != nil || len(unknown) != 0 {
		t.Fatalf("a document holding only what the type declares named (%q, %v), want nothing", unknown, err)
	}
	if into.Name != "another case" || into.Zone != "promoted" || into.ByName["any key at all"].Note != "data" ||
		string(into.Raw) != `{"anything":1}` {
		t.Errorf("a document read whole decoded as %+v", into)
	}
	if _, err = decodeInput([]byte(`{"Name":7}`), &into); err == nil {
		t.Error("a value of the wrong type decoded, want the decoder's own failure")
	}
}

// A BASELINE TOLD RECORD CROSSES THE WIRE AS ITSELF: a seat's first, it carries
// no changes, and validation refuses a baseline that tells one. A nil json.RawMessage
// marshalled as `null` arrives as those four bytes, so the baseline is refused
// and the seat told its whole access afresh every turn; left off at its zero,
// it arrives nil.
//
// Mutation: drop OmitZeroStructFields from inputEncoding and Changes arrives
// as "null".
func TestABaselineToldRecordCrossesTheWireAsItself(t *testing.T) {
	t.Parallel()
	told := accessdomain.NewTold{Handle: "swe", Turn: "019a0c2e-0000-7000-8000-000000000001",
		Digest: "sha256:" + strings.Repeat("0", 64), Snapshot: json.RawMessage(`{"v":1}`), Baseline: true}
	raw, err := encodeInput(accessTellArgs{Told: told})
	if err != nil {
		t.Fatal(err)
	}
	args, unknown, err := opAccessTell.spec.decode(raw)
	if err != nil || len(unknown) != 0 {
		t.Fatalf("the serving node read the told record as (%q, %v)", unknown, err)
	}
	if got := args.(accessTellArgs).Told; got.Changes != nil || !got.Baseline {
		t.Errorf("a baseline crossed carrying changes %q, want none — the serving node refuses a "+
			"baseline that tells one", got.Changes)
	}
}

// A TURN'S BASE HOLDING A KEY A BUILD DOES NOT DECLARE IS REFUSED, NAMING IT: an
// older data node reads no base entry short of what its writer kept beside the
// digest, so it runs nothing of the turn, and the capture is asked of the next
// node. The same turn this build declares reads whole.
//
// Mutation: decode the arguments leniently (RejectUnknownMembers off), or name
// only a request's own members, and the entry's key goes unnamed.
func TestATurnsBaseEntryHoldingAKeyABuildDoesNotDeclareIsRefused(t *testing.T) {
	t.Parallel()
	raw, err := encodeInput(executorHarnessTurnArgs{Turn: harnessTurnOf("qwen-code")})
	if err != nil {
		t.Fatal(err)
	}
	if _, unknown, err := opExecutorApplyHarnessTurn.spec.decode(raw); err != nil || len(unknown) != 0 {
		t.Fatalf("a turn this build declares was read as (%q, %v), want it whole", unknown, err)
	}
	newer := bytes.Replace(raw, []byte(`"text":`), []byte(`"kept_later":`), 1)
	if bytes.Equal(newer, raw) {
		t.Fatalf("the turn crosses without its base entry's text: %s", raw)
	}
	_, unknown, err := opExecutorApplyHarnessTurn.spec.decode(newer)
	if want := []string{"Turn.Files[].Base.entries[].kept_later"}; err != nil || !slices.Equal(unknown, want) {
		t.Errorf("a base entry holding a newer build's key was read as (%q, %v), want %q refused", unknown, err, want)
	}
}

// A DATA NODE RUNS NOTHING OF A REQUEST ITS BUILD CANNOT READ WHOLE: keys its
// types do not declare, in the arguments or the actor, are refused before the
// tracker is asked, as an ErrUnknownKeys naming each under its request member
// and the refusing node — not a decode failure, and never run without them.
// The same request read whole runs.
//
// Mutation: decode the inputs leniently (RejectUnknownMembers off) and the task
// is created without the keys it was sent.
func TestADataNodeRunsNothingOfARequestItsBuildCannotReadWhole(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a")
	node := f.nodes["data-a"]
	q := f.start(t)
	newer := request{Op: opCreateTask.spec.name,
		Actor: json.RawMessage(`{"handle":"swe","kind":"agent","provenance":{"Zone":"Europe/Paris"}}`),
		Args:  json.RawMessage(`{"OpID":"op-1","Task":{"Project":"ENG","went_on":true},"Shelved":1}`)}
	rep := askSigned(t, q, "data-a", newer)
	if rep.Err == nil || rep.Unserved != "" || rep.Result != nil {
		t.Fatalf("a request this build cannot read whole was answered %+v, want an error and nothing run", rep)
	}
	var refused *ErrUnknownKeys
	if err := decodeError(rep.Err); !errors.As(err, &refused) {
		t.Fatalf("the refusal crossed as %v, want an ErrUnknownKeys", err)
	}
	if want := []string{"actor.provenance.Zone", "args.Shelved", "args.Task.went_on"}; refused.Op !=
		opCreateTask.spec.name || !slices.Equal(refused.Keys, want) || !slices.Equal(refused.Nodes, []string{"data-a"}) {
		t.Errorf("the refusal names %s, %q and %q, want %s, %q and the node", refused.Op, refused.Keys,
			refused.Nodes, opCreateTask.spec.name, want)
	}
	if node.askedFor("create") || len(node.actors) != 0 {
		t.Fatal("the tracker was asked to run a request its build could not read whole")
	}

	whole := request{Op: newer.Op, Actor: mustInput(t, swe),
		Args: json.RawMessage(`{"OpID":"op-2","Task":{"Project":"ENG"}}`)}
	if rep = askSigned(t, q, "data-a", whole); rep.Err != nil || rep.Unserved != "" {
		t.Fatalf("the request read whole was answered %+v, want it run", rep)
	}
	if !node.askedFor("create") {
		t.Fatal("the request read whole did not run")
	}
}

// A REQUEST ONE DATA NODE'S BUILD CANNOT READ IS SERVED BY ANOTHER'S: the
// refusing node ran nothing, so the walk asks the next under the same
// operation, and the refusing node is not asked first next time.
//
// Mutation: drop the refusal's arm from Router.settle and the write fails with
// the first node's refusal.
func TestARequestOneBuildCannotReadIsServedByAnother(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a", "data-b")
	_, first := f.first(t, f.client)
	first.set(func(n *fakeNode) { n.olderBuild = declaresLess("went_on", "Task") })
	second := f.other(first)
	written, err := f.client.WriterAs(swe).CreateTask(t.Context(), "op-1", worklet.Task{Project: "ENG"}, nil)
	if err != nil || written.Key != "ENG-1" {
		t.Fatalf("create = (%+v, %v), want the second node's answer", written, err)
	}
	if first.askedFor("create") {
		t.Fatal("the node whose build could not read the write ran it")
	}
	if got := second.ops(); !slices.Equal(got, []string{"op-1"}) {
		t.Fatalf("the second node ran %v, want the write under its own operation", got)
	}
	if _, err = f.client.WriterAs(swe).CreateTask(t.Context(), "op-2", worklet.Task{Project: "ENG"},
		nil); err != nil {
		t.Fatal(err)
	}
	first.mu.Lock()
	asked := first.requests
	first.mu.Unlock()
	if asked != 1 {
		t.Errorf("the node that refused was asked %d requests, want only the first: the node that "+
			"served it is asked first after", asked)
	}
}

// A REQUEST NO DATA NODE CAN READ WHOLE SAYS WHAT WOULD SERVE IT: the operation,
// every key and every refusing node (a data node of the writer's build is
// needed), as an estate nobody served (nothing ran), never an unknown outcome.
//
// Mutation: end the walk with the bare ErrUnserved (drop walk.refusedOr) and
// errors.As finds no ErrUnknownKeys.
func TestARequestNoDataNodeCanReadWholeSaysWhatWouldServeIt(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a", "data-b")
	order := f.client.order(opCreateTask.spec, []string{"data-a", "data-b"})
	for _, node := range f.nodes {
		node.set(func(n *fakeNode) { n.olderBuild = declaresLess("went_on", "Task") })
	}
	_, err := f.client.WriterAs(swe).CreateTask(t.Context(), "op-1", worklet.Task{Project: "ENG"}, nil)
	var refused *ErrUnknownKeys
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if refused.Op != opCreateTask.spec.name || !slices.Equal(refused.Keys, []string{"args.Task.went_on"}) ||
		!slices.Equal(refused.Nodes, order) {
		t.Errorf("the refusal names %s, %q and %q, want %s, the key and %q", refused.Op, refused.Keys,
			refused.Nodes, opCreateTask.spec.name, order)
	}
	var unserved *ErrUnserved
	if !errors.As(err, &unserved) || unserved.Silent() || errors.Is(err, ErrOutcomeUnknown) {
		t.Errorf("err = %v, want an estate nobody served, in which nothing ran", err)
	}
	if !strings.Contains(err.Error(), "finish the upgrade") {
		t.Errorf("the refusal says %q, which does not tell an operator what serves it", err)
	}
	for _, node := range f.nodes {
		if node.askedFor("create") {
			t.Errorf("%s ran a write its build could not read whole", node.name)
		}
	}
}

// A REFUSAL NEVER HIDES A WRITE THAT MAY HAVE LANDED: a repeatable write one
// node refused and another never answered may have run on the second, so its
// outcome is unknown and the same operation is the retry — a refusal saying
// nothing ran would invite a second write under a fresh id.
//
// Mutation: put the walk's refusal ahead of its unanswered nodes in
// walk.unserved and the caller is told nothing ran.
func TestARefusalNeverHidesAWriteThatMayHaveLanded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		_, first := f.first(t, f.client)
		first.set(func(n *fakeNode) { n.olderBuild = declaresLess("went_on", "Task") })
		f.other(first).set(func(n *fakeNode) { n.silent = true })
		_, err := f.client.WriterAs(swe).CreateTask(t.Context(), "op-1", worklet.Task{Project: "ENG"}, nil)
		if !errors.Is(err, ErrOutcomeUnknown) || errors.As(err, new(*ErrUnknownKeys)) {
			t.Fatalf("err = %v, want the outcome unknown: the silent node may have run it", err)
		}
	})
}

// A ONCE-WRITE A NODE REFUSED UNREAD IS ASKED OF THE NEXT: a page comment with
// no caller's key is never asked twice where a node MAY have run it, and a node that refused its
// undeclared keys ran nothing of it.
//
// Mutation: drop the refusal's arm from Router.settle and the comment fails
// with the first node's refusal.
func TestAOnceWriteANodeRefusedUnreadIsAskedOfTheNext(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a", "data-b")
	_, first := f.first(t, f.client)
	first.set(func(n *fakeNode) { n.olderBuild = declaresLess("went_on") })
	if _, _, err := f.client.Pages().Comment(t.Context(), doclet.Actor{}, "p1",
		doclet.NewComment{Body: "hi"}); err != nil {
		t.Fatalf("a comment the first node refused unread failed: %v", err)
	}
	if first.askedFor("comment") || !f.other(first).askedFor("comment") {
		t.Fatal("the comment did not run on the node that could read it, and only there")
	}
}

// A KEYED WRITE MOVES OFF A COMMITTER WHOSE BUILD CANNOT READ IT: the push goes
// to the repository's runner-up with its push id, the refusing committer
// deciding nothing, and the next such push asks that committer last — a keyed
// order has no sticky node to move the walk off it, and a build outlasts a push.
//
// Mutation: drop markUnread from the refusal's arm and the second push is asked
// of the committer that refused again.
func TestAKeyedWriteMovesOffACommitterThatCannotReadIt(t *testing.T) {
	t.Parallel()
	holders := []string{"data-a", "data-b"}
	f := newFleet(t, holders...)
	const repo = "repo-newer-push"
	o := rendezvous.Order(repo, holders)
	committer := f.nodes[o[0]]
	committer.set(func(n *fakeNode) { n.undeclared = []string{"args.commands[].new"} })
	for _, push := range []string{"push-1", "push-2"} {
		got, err := f.client.Code().Propose(t.Context(), proposalTo(repo, push))
		if err != nil || got.OpID != o[1] {
			t.Fatalf("%s = (%+v, %v), want the runner-up %s's answer", push, got, err, o[1])
		}
	}
	committer.mu.Lock()
	asked, decided := committer.requests, len(committer.proposals)
	committer.mu.Unlock()
	if asked != 1 || decided != 0 {
		t.Fatalf("the committer that refused was asked %d pushes and decided %d, want asked once and "+
			"deciding none", asked, decided)
	}
}

// A GIT OPERATION NO GITLET NODE CAN READ WHOLE IS REFUSED SO TOO: the git walk
// ends in the refusal, carrying its own account, and no git half is asked.
//
// Mutation: end routeGit with the bare ErrUnserved and errors.As finds no
// ErrUnknownKeys.
func TestAGitOperationNoGitletNodeCanReadWholeIsRefused(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	halves := f.gitletNodes(t, []string{"git-a"})
	f.nodes["git-a"].set(func(n *fakeNode) { n.olderBuild = declaresLess("went_on", "tree") })
	_, err := f.client.Code().GitRead(t.Context(), treeOf(repoID(1)))
	var refused *ErrUnknownKeys
	if !errors.As(err, &refused) || !slices.Equal(refused.Keys, []string{"args.tree.went_on"}) ||
		refused.Unserved == nil || !refused.Unserved.Git {
		t.Fatalf("err = %v, want the refusal over the git walk's account", err)
	}
	if reads := halves["git-a"].reads(); len(reads) != 0 {
		t.Fatalf("the git half was asked %d reads it could not read whole", len(reads))
	}
}

// AN ANSWER A CALLER WRITES BACK IS READ WHOLE OR REFUSED: a newer node's answer
// holding an undeclared key is refused, naming it under the result and the
// node, since the caller would write the rest back without it; one read whole
// decodes, and is sent with its zero fields left off. An answer nobody writes
// back drops what this build does not declare: showing less loses nothing.
//
// Mutation: decode a carried answer with json.Unmarshal and the prior is
// handed to the save without the key; drop answeredWhole from opViewPrior and
// the same.
func TestAnAnswerACallerWritesBackIsReadWholeOrRefused(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a")
	x, err := exchangesOf(opViewPrior.spec, &swe, viewPriorArgs{ID: "v1"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, final, err := f.client.settle(t.Context(), opViewPrior.spec, x, "data-a",
		reply{Node: "data-a", Result: json.RawMessage(`{"Held":true,"Owner":"ana","Version":3}`)}, &walk{})
	var refused *ErrUnknownKeys
	if !final || !errors.As(err, &refused) || !refused.Answer ||
		!slices.Equal(refused.Keys, []string{"result.Version"}) || !slices.Equal(refused.Nodes, []string{"data-a"}) {
		t.Fatalf("a carried answer holding a key this build does not declare settled as (%v, %v), "+
			"want the answer refused, naming it", final, err)
	}
	value, final, err := f.client.settle(t.Context(), opViewPrior.spec, x, "data-a",
		reply{Node: "data-a", Result: json.RawMessage(`{"Held":true,"Owner":"ana"}`)}, &walk{})
	if !final || err != nil || value != (worklet.ViewPrior{Held: true, Owner: "ana"}) {
		t.Fatalf("a carried answer read whole settled as (%+v, %v, %v)", value, final, err)
	}
	if got, err := encodeResult(opViewPrior.spec, worklet.ViewPrior{Held: true}); err != nil ||
		string(got) != `{"Held":true}` {
		t.Errorf("a carried answer is sent as (%s, %v), want its fields at their zero left off", got, err)
	}

	shown, err := exchangesOf(opTasks.spec, nil, tasksArgs{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	answer := mustJSON(t, worklet.Answer{TotalHint: 7})
	answer = append(answer[:len(answer)-1], `,"later":true}`...)
	value, _, err = f.client.settle(t.Context(), opTasks.spec, shown, "data-a",
		reply{Node: "data-a", Result: answer}, &walk{})
	if err != nil || value.(worklet.Answer).TotalHint != 7 {
		t.Errorf("an answer nobody writes back settled as (%+v, %v), want what this build declares of it",
			value, err)
	}
}

// A CAVEAT ANOTHER NODE SAID REACHES THE CALLER AS THAT NODE SAID IT: no caveat
// decodes from JSON by itself, so a decoding that rebuilds none hands the caller
// one saying nothing, to its agent and its person alike.
//
// Mutation: leave [caveat.RebuildFromPeer] out of the answer's decoding.
func TestAPeersCaveatReachesTheCallerWithItsWords(t *testing.T) {
	t.Parallel()
	said := []caveat.Caveat{caveat.UnaddressedComment("ana", false)}
	sent, err := encodeResult(opCreateTask.spec, worklet.WriteResult{Key: "ENG-1", Caveats: said})
	if err != nil {
		t.Fatal(err)
	}
	f := newFleet(t, "data-a")
	x, err := exchangesOf(opCreateTask.spec, &swe, createTaskArgs{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	value, _, err := f.client.settle(t.Context(), opCreateTask.spec, x, "data-a",
		reply{Node: "data-a", Result: sent}, &walk{})
	if err != nil {
		t.Fatal(err)
	}
	if got := value.(worklet.WriteResult); got.Key != "ENG-1" || !slices.Equal(got.Caveats, said) {
		t.Errorf("the write's answer arrived as %+v, want its key and the caveat as data-a said it", got)
	}
}

// A HOME'S QUEUE READ IS READ WHOLE OR REFUSED: a due-queue page holding an
// undeclared member, on an entry or an owed close, is refused naming it under
// the result and the node, since the home acts on each entry as it read it; a
// page read whole decodes, sent with its zero fields left off; and an older
// home asking its queue as a kind of code.read, whose answer is only shown, is
// refused unread — so no home acts on less than a data node answered.
//
// Mutation: drop answeredWhole from opCodeQueueDue and the page reaches the
// home without the member; declare queue_due among code.read's arguments and
// the older home's read is answered.
func TestAHomesQueueReadIsReadWholeOrRefused(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a")
	x, err := exchangesOf(opCodeQueueDue.spec, nil, gitlet.QueueDueQuery{RepoID: repoID(1)}, nil,
		"")
	if err != nil {
		t.Fatal(err)
	}
	at := statelog.Position{Stream: codeStream, Generation: 1, Seq: 9}
	entry := gitlet.QueueWorkEntry{EntryID: "019a0c2e-0000-7000-8000-0000000000f1", State: gitlet.QueueWaiting,
		HeadOID: strings.Repeat("7", 40), Method: gitlet.MergeMethodMerge, CloseTask: true,
		EnqueuedBy: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev"},
		Change:     gitlet.ChainChange{ID: "019a0c2e-0000-7000-8000-0000000000d1", Number: 42}}
	newer := mustInput(t, entry)
	newer = append(newer[:len(newer)-1], `,"went_on":true}`...)
	for name, tc := range map[string]struct {
		result string
		key    string
	}{
		"an entry its home lands": {`{"due_queue":{"target_ref":"refs/heads/main","entries":[` + string(newer) +
			`]},"next":"refs/heads/main"}`, "result.due_queue.entries[].went_on"},
		"a close it owes": {`{"queue_owed_closes":[` + string(newer) + `]}`, "result.queue_owed_closes[].went_on"},
	} {
		_, final, err := f.client.settle(t.Context(), opCodeQueueDue.spec, x, "data-a",
			reply{Node: "data-a", Result: json.RawMessage(tc.result)}, &walk{})
		var refused *ErrUnknownKeys
		if !final || !errors.As(err, &refused) || !refused.Answer || !slices.Equal(refused.Keys, []string{tc.key}) ||
			!slices.Equal(refused.Nodes, []string{"data-a"}) {
			t.Fatalf("a page holding %s with a member this build does not declare settled as (%v, %v), want "+
				"the page refused, naming %s", name, final, err, tc.key)
		}
	}

	whole := gitlet.QueueDueAnswer{DueQueue: &gitlet.QueueDue{TargetRef: "refs/heads/main",
		Entries: []gitlet.QueueWorkEntry{entry}}, QueueOwedCloses: []gitlet.QueueWorkEntry{entry},
		Next: "refs/heads/main", Position: at}
	sent, err := encodeResult(opCodeQueueDue.spec, whole)
	if err != nil {
		t.Fatal(err)
	}
	value, final, err := f.client.settle(t.Context(), opCodeQueueDue.spec, x, "data-a",
		reply{Node: "data-a", Result: sent}, &walk{})
	if !final || err != nil || !reflect.DeepEqual(value, whole) {
		t.Fatalf("a page read whole settled as (%+v, %v, %v), want %+v", value, final, err, whole)
	}
	if got, err := encodeResult(opCodeQueueDue.spec, gitlet.QueueDueAnswer{Next: "refs/heads/main"}); err != nil ||
		string(got) != `{"next":"refs/heads/main"}` {
		t.Errorf("a page is sent as (%s, %v), want its fields at their zero left off", got, err)
	}

	// AN OLDER HOME'S READ, a kind of code.read: queue_due is no argument of
	// that operation in this build.
	node := f.nodes["data-a"]
	older := request{Op: opCodeRead.spec.name, Args: json.RawMessage(`{"kind":"queue_due","queue_due":{"repo_id":"` +
		repoID(1) + `"},"fresh":{"level":"stale"}}`)}
	rep := askSigned(t, f.start(t), "data-a", older)
	var refused *ErrUnknownKeys
	if err := decodeError(rep.Err); rep.Unserved != "" || rep.Result != nil || !errors.As(err, &refused) ||
		refused.Op != opCodeRead.spec.name || !slices.Equal(refused.Keys, []string{"args.queue_due"}) {
		t.Fatalf("an older home's queue read was answered %+v, want it refused naming args.queue_due", rep)
	}
	if node.askedFor(opCodeRead.spec.name) {
		t.Fatal("the code half was asked a queue read this build does not declare")
	}
}

// A COUNTS PART THIS BUILD DOES NOT DECLARE IS REFUSED UNREAD: it reaches the data node as a key
// it refuses by name, the code half never asked, so the walk asks another; without it, it is asked.
// Mutation: carry the parts as a list, and the unknown part is answered ErrInvalid, which ends the walk.
func TestACountsPartThisBuildDoesNotDeclareIsRefusedUnread(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a")
	node := f.nodes["data-a"]
	start := f.start(t)
	ask := func(parts string) reply {
		return askSigned(t, start, "data-a", request{Op: opCodeRead.spec.name, Args: json.RawMessage(
			`{"kind":"counts","asker":{"kind":"operator","operator_id":"token:founder"},"counts":{` + parts +
				`},"fresh":{"level":"stale"}}`)})
	}
	rep := ask(`"changes":true,"later":true`)
	var refused *ErrUnknownKeys
	if err := decodeError(rep.Err); rep.Unserved != "" || rep.Result != nil || !errors.As(err, &refused) ||
		refused.Op != opCodeRead.spec.name || !slices.Equal(refused.Keys, []string{"args.counts.later"}) {
		t.Fatalf("a counts read naming a part this build does not declare was answered %+v, want it refused "+
			"naming args.counts.later", rep)
	}
	if node.askedFor(opCodeRead.spec.name) {
		t.Fatal("the code half was asked a counts read naming a part this build does not declare")
	}
	if rep = ask(`"changes":true`); rep.Err != nil {
		t.Fatalf("a counts read of the parts this build declares was refused: %v", decodeError(rep.Err))
	}
	if !node.askedFor(opCodeRead.spec.name) {
		t.Fatal("the code half was never asked a counts read of the parts this build declares")
	}
}

// A VIEWED MARK THIS BUILD DOES NOT DECLARE IS REFUSED UNREAD: a code.mark whose files gesture
// carries an undeclared member is refused naming it, the code half never asked; the gesture whole
// is asked once.
// Mutation: decode the arguments without RejectUnknownMembers, and the code half is asked.
func TestAViewedMarkThisBuildDoesNotDeclareIsRefusedUnread(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a")
	node := f.nodes["data-a"]
	start := f.start(t)
	ask := func(extra string) reply {
		return askSigned(t, start, "data-a", request{Op: opCodeMark.spec.name, Args: json.RawMessage(
			`{"op_id":"op-viewed","asker":{"kind":"operator","operator_id":"pat:ada","seat":"founder"},` +
				`"handle":"founder","seen":{"stream":"` + codeStream + `","generation":1,"seq":3},` +
				`"files":{"repo_id":"` + repoID(1) + `","change_id":"` + repoID(2) + `",` +
				`"viewed":[{"path":"a.go","blob_oid":"` + strings.Repeat("a", 40) + `","mode":"100644"}]` + extra +
				`}}`)})
	}
	rep := ask(`,"later":true`)
	var refused *ErrUnknownKeys
	if err := decodeError(rep.Err); rep.Unserved != "" || rep.Result != nil || !errors.As(err, &refused) ||
		refused.Op != opCodeMark.spec.name || !slices.Equal(refused.Keys, []string{"args.files.later"}) {
		t.Fatalf("a viewed mark naming a member this build does not declare was answered %+v, want it refused "+
			"naming args.files.later", rep)
	}
	if node.askedFor(opCodeMark.spec.name) {
		t.Fatal("the code half was asked a viewed mark this build does not declare")
	}
	if rep = ask(""); rep.Err != nil {
		t.Fatalf("a viewed mark this build declares was refused: %v", decodeError(rep.Err))
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.marks) != 1 || node.marks[0].Files == nil || len(node.marks[0].Files.Viewed) != 1 {
		t.Fatalf("the code half was asked %+v, want the one gesture whole", node.marks)
	}
}

// A CHECKS READ ASKING WHERE CHECKS STAND IS ASKED OF A BUILD THAT READS IT: a data node whose build
// does not declare `standing` refuses the read by that key, its code half never asked, and the
// walk asks the next, which serves it.
// Mutation: send the order under another key and the first node runs the read, ending the walk there.
func TestAChecksReadAskingWhereChecksStandIsAskedOfABuildThatReadsIt(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a", "data-b")
	nodes := f.placement.names()
	order := f.client.order(opCodeRead.spec, nodes)
	older, newer := f.nodes[order[0]], f.nodes[order[1]]
	older.set(func(n *fakeNode) { n.undeclared = []string{"args.checks.standing"} })
	if _, err := f.client.Code().Read(t.Context(), gitlet.ReadQuery{Kind: gitlet.ReadChecks,
		Asker:  gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "token:founder"},
		Fresh:  statelog.Freshness{Level: statelog.ReadStale},
		Checks: &gitlet.CheckQuery{Standing: gitlet.StandingFailing}}); err != nil {
		t.Fatalf("a read asking where checks stand failed: %v, want the second node's answer", err)
	}
	if !older.askedFor("unread") || older.askedFor(opCodeRead.spec.name) {
		t.Fatal("the node whose build does not declare standing ran the read rather than refuse it unread")
	}
	if !newer.askedFor(opCodeRead.spec.name) {
		t.Fatal("the node whose build reads standing was never asked")
	}
}

// A QUEUE READ ASKING FOR TRAINS IS ASKED OF A BUILD THAT READS IT: the node whose build does
// not declare `trains` refuses the read unread, its code half never asked, and the walk asks the
// next, which answers; a read not asking for them is served by the first node asked.
// Mutation: carry trains under a key every build declares, and the older node serves both reads.
func TestAQueueReadAskingForTrainsIsAskedOfABuildThatReadsIt(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a", "data-b")
	nodes := f.placement.names()
	order := f.client.order(opCodeRead.spec, nodes)
	older, newer := f.nodes[order[0]], f.nodes[order[1]]
	older.set(func(n *fakeNode) { n.undeclared = []string{"args.trains"} })
	read := func(trains bool) error {
		_, err := f.client.Code().Read(t.Context(), gitlet.ReadQuery{Kind: gitlet.ReadQueue,
			Asker: gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "token:founder"}, Trains: trains,
			Fresh: statelog.Freshness{Level: statelog.ReadStale}})
		return err
	}
	if err := read(false); err != nil {
		t.Fatalf("a queue read asking for no trains: %v", err)
	}
	if !older.askedFor(opCodeRead.spec.name) || newer.askedFor(opCodeRead.spec.name) {
		t.Fatalf("a queue read asking for no trains was not served by %s, the first node asked", older.name)
	}
	if err := read(true); err != nil {
		t.Fatalf("a queue read asking for trains: %v, want the newer build's answer", err)
	}
	if !newer.askedFor(opCodeRead.spec.name) {
		t.Fatalf("%s, whose build reads trains, was never asked the read", newer.name)
	}
	older.mu.Lock()
	served, unread := 0, 0
	for _, op := range older.asked {
		switch op {
		case opCodeRead.spec.name:
			served++
		case "unread":
			unread++
		}
	}
	older.mu.Unlock()
	if served != 1 || unread != 1 {
		t.Errorf("%s served %d reads and refused %d unread, want the one asking for no trains served "+
			"and the one asking for them refused", older.name, served, unread)
	}
}

// A REQUEST NO BUILD COULD READ WHOLE CROSSES AS ITSELF, AND AS AN ESTATE NOBODY
// SERVED: a node answering on another's behalf (a Gitlet node proposing a push
// its data nodes refused) hands back the refusal with every field, so the
// asker's walk moves on as from any node that ran nothing.
//
// Mutation: drop ErrUnknownKeys from typedKinds and errors.As finds nothing on
// the far side.
func TestARefusalOfUnreadKeysCrossesAsItself(t *testing.T) {
	t.Parallel()
	original := fmt.Errorf("record the end: %w", &ErrUnknownKeys{Op: "executor.end",
		Keys: []string{"args.Ending.went_on"}, Nodes: []string{"data-a", "data-b"},
		Unserved: &ErrUnserved{Detail: "data-a: its build does not declare it"}})
	got := throughWire(t, original)
	var refused *ErrUnknownKeys
	if !errors.As(got, &refused) || refused.Op != "executor.end" ||
		!slices.Equal(refused.Keys, []string{"args.Ending.went_on"}) ||
		!slices.Equal(refused.Nodes, []string{"data-a", "data-b"}) || refused.Unserved == nil {
		t.Fatalf("the refusal crossed as %#v, want every field", refused)
	}
	if !errors.As(got, new(*ErrUnserved)) || got.Error() != original.Error() {
		t.Errorf("the refusal crossed as %q, want an estate nobody served saying %q", got, original)
	}
}

// declaresLess plays a data node of an older build: every request it is sent
// holds key, set, in the object at path of its arguments — a field the asker's
// build sets and this node's does not declare.
func declaresLess(key string, path ...string) func(request) request {
	return func(req request) request {
		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(req.Args))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			panic(fmt.Sprintf("the arguments of %s do not decode: %v", req.Op, err))
		}
		at := doc
		for _, member := range path {
			child, held := at[member].(map[string]any)
			if !held {
				child = map[string]any{}
				at[member] = child
			}
			at = child
		}
		at[key] = true
		raw, err := json.Marshal(doc)
		if err != nil {
			panic(err)
		}
		req.Args = raw
		return req
	}
}

// inputRoots is every type the wire's rule for an operation's inputs governs:
// each operation's arguments, the actor a write runs as, and the answer of
// every read a caller carries into a write ([op.answeredWhole]).
func inputRoots() map[reflect.Type]string {
	roots := map[reflect.Type]string{reflect.TypeFor[Actor](): "the actor a write runs as"}
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		spec := registry[name]
		if _, held := roots[spec.args]; !held {
			roots[spec.args] = name + "'s arguments"
		}
		if spec.whole {
			roots[spec.result] = name + "'s answer"
		}
	}
	return roots
}

// inputTypes is every type reachable from [inputRoots] as the encoder reaches
// one (pointers, slices, arrays, map values, every carried field), with its
// root. A type with its own encoding ([encodesItself]) is reached but not
// entered; the actors decode through the caller's decoder and have no encoder,
// so they cross plainly encoded ([plainlyEncoded]) and are entered as any
// struct.
func inputTypes() map[reflect.Type]string {
	found := map[reflect.Type]string{}
	var walk func(ty reflect.Type, from string)
	walk = func(ty reflect.Type, from string) {
		if _, seen := found[ty]; seen {
			return
		}
		found[ty] = from
		if encodesItself(ty) {
			return
		}
		switch ty.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(ty.Elem(), from)
		case reflect.Map:
			walk(ty.Elem(), from)
		case reflect.Struct:
			for field := range ty.Fields() {
				if (field.IsExported() || field.Anonymous) && field.Tag.Get("json") != "-" {
					walk(field.Type, from)
				}
			}
		}
	}
	roots := inputRoots()
	for _, root := range slices.SortedFunc(maps.Keys(roots), func(a, b reflect.Type) int {
		return strings.Compare(a.String(), b.String())
	}) {
		walk(root, roots[root])
	}
	return found
}

// EVERY FIELD AN OPERATION TAKES LEAVES THE WIRE AT ITS ZERO — every argument at
// every depth, the actor, and an answer a caller writes back — so an older data
// node refuses a later build's field only for a write that uses it. What a
// field's zero means is [define]'s rule.
//
// Mutation: drop OmitZeroStructFields from inputEncoding and every field of
// every type is named.
func TestEveryFieldAnOperationTakesLeavesTheWireAtItsZero(t *testing.T) {
	t.Parallel()
	types := inputTypes()
	structs := 0
	for _, ty := range slices.SortedFunc(maps.Keys(types), func(a, b reflect.Type) int {
		return strings.Compare(a.String(), b.String())
	}) {
		if ty.Kind() != reflect.Struct || encodesItself(ty) {
			continue
		}
		structs++
		raw, err := encodeInput(reflect.New(ty).Elem().Interface())
		if err != nil {
			t.Errorf("%s (from %s) does not encode at its zero: %v", ty, types[ty], err)
			continue
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil {
			t.Errorf("%s (from %s) encodes as %s, which is not an object", ty, types[ty], raw)
			continue
		}
		for _, member := range slices.Sorted(maps.Keys(members)) {
			t.Errorf("%s.%s (from %s) goes on the wire at its zero, as %s: an older data node "+
				"refuses every write that carries it", ty, member, types[ty], members[member])
		}
	}
	// A GATE THAT READ NOTHING PASSES — so it says what it read.
	if structs < 200 {
		t.Fatalf("the gate read %d struct types; it is not reading what the operations take", structs)
	}
}

// zeroByMethod is every type in an operation's inputs (or an answer written
// back) whose own IsZero decides when the wire leaves it out ([inputEncoding]),
// with why a reader decoding Go's zero in its place loses nothing; and, as
// "<type>.<field>", every field such a method calls zero while it holds
// something, with why no reader misses it.
//
// TWO-SIDED, like [carriedByServer]: a type or a field found and not listed
// fails, and one listed that nothing carries fails too.
var zeroByMethod = map[string]string{
	"time.Time": "the zero instant: a VALUE field's absence decodes as the same instant, which every " +
		"reader asks IsZero of or compares as an instant (a POINTER at it decodes as nil instead, " +
		"which zeroThroughPointer holds to a reason of its own)",
	"fleettime.Started": "the zero instant, as time.Time's: its IsZero is its time's, so a value " +
		"field's absence decodes as the zero Started, which every reader asks IsZero of or judges " +
		"through the package, where a zero Started is never older",
	"fleettime.Deadline": "the zero instant, as time.Time's: its IsZero is its time's, so a value " +
		"field's absence decodes as the zero Deadline, which every reader asks IsZero of before it " +
		"judges one (an advisor move's effect check, which its writer requires on an applied move)",
	"fleettime.Proved": "the zero instant, as time.Time's: its IsZero is its time's, so a value " +
		"field's absence decodes as the zero Proved, a session opened on no proof, which is never " +
		"fresh and which the session's record states as nothing",
	"statelog.Position": "a position that names nothing (statelog's own definition): its absence " +
		"decodes as Go's zero, which names nothing too",
	"statelog.Position.Stream": "a zero position names nothing, so no reader judges its stream: " +
		"every reader of a position an operation takes asks IsZero, Seq or statelog's On before " +
		"its stream (accessdomain's told check by On, gitlet's decides by IsZero, the executor log's " +
		"by Seq), and On takes a zero position on any log",
	"gitlet.RunProvenance": "Go's own zero: its method compares the value with RunProvenance{}",
	"executorkeep.EmailSight": "Go's own zero, no bound at all: a person's read leaves it off, and a turn's " +
		"that has none is refused before it is asked or where it is answered (executordomain's checkSight)",
	"gitlet.RevisionClasses": "no path classed and the revision not complete: the decide reads the " +
		"lists' lengths, so their absence is the same answer",
	"gitlet.RevisionClasses.CommentOnly": "an empty list and none are one answer to the decide, " +
		"which reads its length",
	"gitlet.RevisionClasses.WhitespaceOnly": "an empty list and none are one answer to the decide, " +
		"which reads its length",
	"gitlet.HumanPathMatch": "no place held or waived: the decide reads the lists' lengths, so " +
		"their absence is the same answer",
	"gitlet.HumanPathMatch.Held":   "an empty list and none are one answer to the decide, which reads its length",
	"gitlet.HumanPathMatch.Waived": "an empty list and none are one answer to the decide, which reads its length",
	"objstore.Key":                 "Go's own zero: its method compares the key with Key{}",
	"artifacts.ID":                 "Go's own zero: its method compares the id with ID{}",
	"mailtext.Address":             "Go's own zero: its method compares the address with Address{}",
	"session.IssuerCheck": "a session no issuer's sign-in opened: every reader asks IsZero of it or " +
		"looks for its ID, and a time without an ID is one nothing reads",
	"types.WrittenFor": "a carrier of nobody, stated or not: the asking node refuses an agent's " +
		"actor, or a code write's agent asker, that states nothing before anything is asked (estate's " +
		"actorWrites and codeWrites), and the serving node reads the absence as stated nobody (each " +
		"actor's and each code write's request's UnmarshalJSONFrom calls types.WrittenFor.Received), " +
		"which is what a build without the field sends",
}

// isZeroer is a type with an IsZero method of its own, which the encoder asks
// in place of comparing with Go's zero.
type isZeroer interface{ IsZero() bool }

// EVERY ZERO A TYPE'S OWN METHOD DECIDES DROPS NOTHING A READER MISSES: the
// wire leaves a field out where its IsZero says so and the reader decodes Go's
// zero, so a method calling a value that holds something zero drops it on every
// routed write. Every such type, and every field its method ignores (found by
// setting each alone), is named in zeroByMethod with why.
//
// Mutation: delete statelog.Position.Stream from zeroByMethod and the gate
// names the stream a zero position drops.
func TestEveryZeroAMethodDecidesDropsNothingAReaderMisses(t *testing.T) {
	t.Parallel()
	found := map[string]string{}
	for ty, from := range inputTypes() {
		if !ty.Implements(reflect.TypeFor[isZeroer]()) && !reflect.PointerTo(ty).Implements(reflect.TypeFor[isZeroer]()) {
			continue
		}
		if ty.Kind() == reflect.Pointer {
			// The type it points at is found by the walk itself.
			continue
		}
		found[ty.String()] = from
		if ty.Kind() != reflect.Struct {
			continue
		}
		for i, field := range slices.Collect(ty.Fields()) {
			if !field.IsExported() {
				continue
			}
			for _, sample := range samplesOf(field.Type) {
				v := reflect.New(ty).Elem()
				v.Field(i).Set(sample)
				if v.Addr().Interface().(isZeroer).IsZero() {
					found[ty.String()+"."+field.Name] = from
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, listed := zeroByMethod[name]; !listed {
			t.Errorf("%s (from %s) is left off the wire by its own IsZero while it may hold something: "+
				"name in zeroByMethod why its reader loses nothing, or give the type a zero that "+
				"holds nothing", name, found[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(zeroByMethod)) {
		if _, still := found[name]; !still {
			t.Errorf("zeroByMethod lists %s, which nothing an operation takes holds any more", name)
		}
	}
}

// zeroThroughPointer is every field, as "<struct type>.<field>", in an
// operation's inputs (or an answer carried on) that is a POINTER or interface
// at a type with its own IsZero, with why every reader reads a pointer at that
// zero as nil: encoding/json/v2 asks the method THROUGH the pointer
// ([inputEncoding]), so it crosses as nothing and decodes nil.
//
// EACH REASON NAMES EVERY READER, or how none meets the pointer at the zero. A
// field whose readers tell the two apart is reshaped, never listed: a clear as
// its own flag (worklet.TaskPatch.ClearDue), a bound whose zero means unset
// (worklet.ShowClosed.Since), a value refused before asking
// ([op.refusedBeforeAsking]). TWO-SIDED, like [zeroByMethod].
var zeroThroughPointer = map[string]string{
	"worklet.View.DeletedAt": "never set in a save: tracker.write_view's writer refuses a view " +
		"carrying it (worklet.checkView), and the one write that stamps it is the writer's own " +
		"DeleteView, from its own clock inside its decide, so the applier and every view read " +
		"meet nil or a real instant",
	"worklet.TaskPatch.StartAt": "a date a patch sets, never the zero instant: tracker.update_task " +
		"refuses one before it is asked (worklet.TaskPatch.CheckDates) and the writer's UpdateTask " +
		"where it runs, so the applier (applyPatch), its one reader, meets nil or a real instant; " +
		"taking the date off is ClearStart, a flag that crosses as itself",
	"worklet.TaskPatch.DueAt": "a date a patch sets, never the zero instant: tracker.update_task " +
		"refuses one before it is asked (worklet.TaskPatch.CheckDates) and the writer's UpdateTask " +
		"where it runs, so the applier (applyPatch), its one reader, meets nil or a real instant; " +
		"taking the date off is ClearDue, a flag that crosses as itself",
	"worklet.Task.StartAt": "never the zero instant in a create: tracker.create_task and " +
		"tracker.create_task_asking refuse one before they are asked (worklet.Task.CheckInstants) " +
		"and the writer's createTask where it runs, so the stored task and every schedule " +
		"predicate that reads it meet nil or a real instant",
	"worklet.Task.DueAt": "never the zero instant in a create: tracker.create_task and " +
		"tracker.create_task_asking refuse one before they are asked (worklet.Task.CheckInstants) " +
		"and the writer's createTask where it runs, so the stored task and every due and overdue " +
		"predicate that reads it meet nil or a real instant",
	"worklet.Task.DoneAt": "never the zero instant in a create: tracker.create_task and " +
		"tracker.create_task_asking refuse one before they are asked (worklet.Task.CheckInstants) " +
		"and the writer's createTask where it runs, so the stored task and every finished-work " +
		"predicate that reads it meet nil or a real instant",
	"worklet.Task.ClosedAt": "never the zero instant in a create: tracker.create_task and " +
		"tracker.create_task_asking refuse one before they are asked (worklet.Task.CheckInstants) " +
		"and the writer's createTask where it runs, so the stored task and every finished-work " +
		"predicate that reads it meet nil or a real instant",
	"worklet.Task.ArchivedAt": "never the zero instant in a create: tracker.create_task and " +
		"tracker.create_task_asking refuse one before they are asked (worklet.Task.CheckInstants) " +
		"and the writer's createTask where it runs, so the stored task and every archive " +
		"predicate that reads it meet nil or a real instant",
	"worklet.FlowNotice.Since": "read by the wake parser alone, as its flow metadata " +
		"(worklet.instantText), which writes nil and a pointer at the zero instant alike as " +
		"no instant; the flow duty's notice carries nil for an instant the facts do not give",
	"worklet.FlowNotice.Until": "read by the wake parser alone, as its flow metadata " +
		"(worklet.instantText), which writes nil and a pointer at the zero instant alike as " +
		"no instant; the flow duty's notice carries nil for an instant the facts do not give",
	"worklet.Comment.ResolvedAt": "never the zero instant on a comment a write posts: " +
		"tracker.create_task_asking (worklet.Comment.CheckInstants) and tracker.update_task " +
		"(worklet.TaskPatch.CheckDates, which checks its comment) refuse one before they are " +
		"asked, and the writer where it runs, so the stored comment and every reader of whether it " +
		"is resolved meet nil or a real instant",
	"inbox.Gesture[github.com/crewlet/crewlet/internal/worklet.Reason].ReadThrough": "a position " +
		"that names nothing is no position to every reader of a gesture — Gesture.Empty, " +
		"CheckGesture and Apply, in the tracker's MarkInbox decide — each asking IsZero first " +
		"(Gesture.readThrough), so nil, which is what crosses, reads the same",
	"gitlet.MarkGesture.ReadThrough": "read only as inbox's gesture (MarkGesture.Gesture), by " +
		"Gesture.Empty, CheckGesture and Apply in gitlet's mark decide and its marks record's apply, " +
		"each asking IsZero first (inbox's Gesture.readThrough): a position that names nothing is no " +
		"position, so nil, which is what crosses, reads the same",
	"artifactsdomain.MarkGesture.ReadThrough": "read only as inbox's gesture (MarkGesture.Gesture), by " +
		"Gesture.Empty, CheckGesture and Apply in the artifacts' MarkInbox decide and its marks record's " +
		"apply, each asking IsZero first (inbox's Gesture.readThrough): a position that names nothing is " +
		"no position, so nil, which is what crosses, reads the same",
}

// NO POINTER AT A ZERO CROSSES WHERE A READER WOULD MISS IT: the wire leaves off
// a pointer at what its type's IsZero calls zero, as it leaves nil, so a reader
// telling the two apart loses that only on routed requests, which the value
// gate above cannot see. Every such field, at every depth of every input and
// answer carried on, is named in zeroThroughPointer.
//
// Mutation: delete worklet.TaskPatch.DueAt from zeroThroughPointer and the gate
// names it.
func TestNoPointerAtAZeroCrossesWhereAReaderWouldMissIt(t *testing.T) {
	t.Parallel()
	found := map[string]string{}
	for ty, from := range inputTypes() {
		if ty.Kind() != reflect.Struct {
			continue
		}
		for field := range ty.Fields() {
			if (!field.IsExported() && !field.Anonymous) || field.Tag.Get("json") == "-" {
				continue
			}
			// THE ENCODER'S OWN TEST (encoding/json/v2's fields.go): a pointer
			// or an interface whose type has an IsZero is asked it through
			// what it holds.
			if kind := field.Type.Kind(); (kind == reflect.Pointer || kind == reflect.Interface) &&
				field.Type.Implements(reflect.TypeFor[isZeroer]()) {
				found[ty.String()+"."+field.Name] = from
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, listed := zeroThroughPointer[name]; !listed {
			t.Errorf("%s (from %s) points at a type whose own IsZero the wire asks through the pointer, "+
				"so a pointer at that zero crosses as nil: name in zeroThroughPointer why every reader "+
				"reads the two alike, or reshape it until none meets the pointer at the zero", name, found[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(zeroThroughPointer)) {
		if _, still := found[name]; !still {
			t.Errorf("zeroThroughPointer lists %s, which nothing an operation takes holds any more", name)
		}
	}
}

// samplesOf is values of ty that are not Go's zero — an empty list and a list
// of one for a slice, since a method may call either zero — or none for a type
// with nothing a field could be set to.
func samplesOf(ty reflect.Type) []reflect.Value {
	v := reflect.New(ty).Elem()
	switch ty.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Slice:
		return []reflect.Value{reflect.MakeSlice(ty, 0, 0), reflect.MakeSlice(ty, 1, 1)}
	case reflect.Map:
		v.Set(reflect.MakeMap(ty))
	case reflect.Pointer:
		v.Set(reflect.New(ty.Elem()))
	case reflect.Array:
		inner := samplesOf(ty.Elem())
		if ty.Len() == 0 || len(inner) == 0 {
			return nil
		}
		v.Index(0).Set(inner[len(inner)-1])
	case reflect.Struct:
		if ty == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(1, 0).UTC()))
			break
		}
		set := false
		for i, field := range slices.Collect(ty.Fields()) {
			if inner := samplesOf(field.Type); field.IsExported() && len(inner) > 0 {
				v.Field(i).Set(inner[len(inner)-1])
				set = true
				break
			}
		}
		if !set {
			return nil
		}
	default:
		return nil
	}
	return []reflect.Value{v}
}

// decodesItself is every type an operation takes that decodes its own JSON
// (json.Unmarshaler or jsonv2.UnmarshalerFrom), with why it drops no member a
// newer build added: its own json.Unmarshal would drop exactly the keys the
// wire's rule refuses, below where the rule can see.
//
// TWO-SIDED, like [carriedByServer].
var decodesItself = map[string]string{
	"time.Time": "an RFC 3339 string: it holds no member to drop",
	"fleettime.Started": "time.Time's RFC 3339 string, decoded by time.Time's own method and " +
		"made UTC: it holds no member to drop",
	"fleettime.Deadline": "time.Time's RFC 3339 string, decoded by time.Time's own method and " +
		"made UTC: it holds no member to drop",
	"fleettime.Proved": "time.Time's RFC 3339 string, decoded by time.Time's own method and " +
		"made UTC: it holds no member to drop",
	"jsontext.Value": "json.RawMessage: the bytes as their writer wrote them — a datastore " +
		"document, a canonical snapshot — which are data, and which nothing on the wire decodes",
	"estate.Actor": "refuses one there too: it decodes through the decoder it is handed " +
		"(jsonv2.UnmarshalDecode, with no options of its own) and returns the decoder's own error, " +
		"so the wire's rule refuses a member its build does not declare inside it, its provenance " +
		"or its carrier, as anywhere; all it adds is that whom its writes are for was stated " +
		"(types.WrittenFor.Received)",
	"doclet.Actor": "refuses one there too: it decodes through the decoder it is handed " +
		"(jsonv2.UnmarshalDecode, with no options of its own) and returns the decoder's own error, " +
		"so the wire's rule refuses a member its build does not declare inside it or its carrier, " +
		"as anywhere in a page write's arguments; all it adds is that whom its writes are for was " +
		"stated (types.WrittenFor.Received)",
	"chatlet.Actor": "refuses one there too: it decodes through the decoder it is handed " +
		"(jsonv2.UnmarshalDecode, with no options of its own) and returns the decoder's own error, " +
		"so the wire's rule refuses a member its build does not declare inside it or its carrier, " +
		"as anywhere in a chat gesture's arguments; all it adds is that whom its writes are for was " +
		"stated (types.WrittenFor.Received)",
	"types.WrittenFor": "refuses one there too: it decodes its carrier through the decoder it is " +
		"handed (jsonv2.UnmarshalDecode, with no options of its own) and returns the decoder's own " +
		"error, so the wire's rule refuses a member the carrier does not declare inside it, as " +
		"anywhere; all it adds is that the carrier was stated",
	"gitlet.ChangeProposal":    codeWriteDecodes,
	"gitlet.ConversationWrite": codeWriteDecodes,
	"gitlet.EngineWrite":       codeWriteDecodes,
	"gitlet.QueueProposal":     codeWriteDecodes,
	"gitlet.MergeProposal":     codeWriteDecodes,
	"gitlet.Proposal":          codeWriteDecodes,
}

// codeWriteDecodes is why each request a code write forms drops no member
// decoding itself (gitlet's writtenfor.go).
const codeWriteDecodes = "refuses one there too: it decodes through the decoder it is handed " +
	"(jsonv2.UnmarshalDecode, with no options of its own) and returns the decoder's own error, so " +
	"the wire's rule refuses a member its build does not declare anywhere inside it, as anywhere in " +
	"what an operation takes; all it adds is that whom the write is made for was stated " +
	"(types.WrittenFor.Received), and the same refusal of its carrier's kind, or an app a " +
	"credential's carrier names, that the build does not know (gitlet's unknownToThisBuild), which " +
	"drops nothing either"

// NO TYPE AN OPERATION TAKES DECODES A KEY AWAY BY ITSELF: the wire's rule does
// not reach inside a type's own UnmarshalJSON, so each is named with why it
// cannot drop a newer build's key — it decodes no object, it decodes through
// the caller's decoder, or it keeps what it does not know and writes it back.
//
// Mutation: delete time.Time from decodesItself and the gate names it.
func TestNoTypeAnOperationTakesDecodesAKeyAwayByItself(t *testing.T) {
	t.Parallel()
	found := map[string]string{}
	for ty, from := range inputTypes() {
		if ty.Kind() == reflect.Pointer {
			continue
		}
		for _, method := range []reflect.Type{reflect.TypeFor[json.Unmarshaler](),
			reflect.TypeFor[jsonv2.UnmarshalerFrom]()} {
			if ty.Implements(method) || reflect.PointerTo(ty).Implements(method) {
				found[ty.String()] = from
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, listed := decodesItself[name]; !listed {
			t.Errorf("%s (from %s) decodes its own JSON, below where the wire's rule refuses an "+
				"undeclared key: refuse one there too, or keep it and write it back — and name it "+
				"in decodesItself with which", name, found[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(decodesItself)) {
		if _, still := found[name]; !still {
			t.Errorf("decodesItself lists %s, which nothing an operation takes holds any more", name)
		}
	}
}

// answeredWholeBy is every read declared answered whole ([op.answeredWhole]),
// with the operation its answer is carried into and who carries it.
//
// TWO-SIDED: a read declared and not listed fails, and so does one listed and
// no longer declared — an unchecked claim about callers goes stale.
var answeredWholeBy = map[string]string{
	"artifacts.version_carried": "artifacts.publish: a patch keeps every file of its base version, " +
		"and a publish carries a file of a version it names, each as the entry it read here " +
		"(internal/artifactupload)",
	"tracker.view_prior": "tracker.write_view: a save hands back the prior it read, which its " +
		"decide judges the stored view against, and tracker.delete_view a delete alike " +
		"(internal/agent/builtin's save_work_view and delete_work_view)",
	"tracker.views_carried": "tracker.write_view: save_work_view replaces a view whole, by an id " +
		"list_work_views lists, with what its call re-sends of what the listing showed " +
		"(internal/agent/builtin)",
	"tracker.catalogue_carried": "tracker.write_types: write_work_catalogue replaces the types and " +
		"the fields (tracker.write_fields), each declaration whole, and tells a model to send back " +
		"what get_work_catalogue gave it (internal/agent/builtin)",
	"tracker.project_carried": "tracker.write_project: write_project replaces a project's field " +
		"declarations, each whole, and tells a model to read describe_project first and send the " +
		"whole set (internal/agent/builtin)",
	"artifactdata.schema_carried": "artifactdata.configure: set_artifact_schema replaces every " +
		"collection, and tells a model to read them with read_artifact_data and send them back with " +
		"its change (internal/agent/builtin)",
	"tracker.expanded_query": "tracker.tasks: the query a list's parameters expand to is the query " +
		"its read asks (internal/agent/builtin's list_work_items, internal/api/queries' work items)",
	"code.repo_state": "code.repo_state: a page's cursor (gitlet.RepoSnapshot.Next) is the next " +
		"page's request (internal/gitlet/cache)",
	"code.queue_due": "code.queue: a home's merge queue lands, ejects and settles each entry its page " +
		"answers as the entry it read, stating the page's position as what it saw (internal/gitlet/home)",
}

// EVERY ANSWER READ WHOLE IS ONE A CALLER CARRIES INTO ANOTHER REQUEST, which it
// names: refusing an answer the caller cannot read whole is right only where
// the caller sends it on, and wrong where it only shows it.
//
// Mutation: drop answeredWhole from opViewPrior and the gate names
// tracker.view_prior as listed and no longer read whole.
func TestEveryAnswerReadWholeIsOneACallerCarriesIntoAnotherRequest(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		_, listed := answeredWholeBy[name]
		if whole := registry[name].whole; whole != listed {
			t.Errorf("%s is read whole: %v, and listed in answeredWholeBy: %v — a read whose answer a "+
				"caller carries into another request is both", name, whole, listed)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(answeredWholeBy)) {
		into, _, _ := strings.Cut(answeredWholeBy[name], ":")
		if _, ok := registry[into]; !ok {
			t.Errorf("answeredWholeBy says %s's answer is carried into %q, which is no operation", name, into)
		}
	}
}

// A CHANGES LISTING NARROWED BY READINESS IS ASKED OF A BUILD THAT READS IT: a data node whose build
// declares no readiness refuses the member unread and the walk asks the next; unnarrowed, it serves.
// Mutation: keep the bucket off the wire (json:"-") and the older node answers the narrowed read.
func TestAChangesListingNarrowedByReadinessIsAskedOfABuildThatReadsIt(t *testing.T) {
	t.Parallel()
	f := newFleet(t, "data-a", "data-b")
	nodes := f.placement.names()
	order := f.client.order(opCodeRead.spec, nodes)
	older, newer := f.nodes[order[0]], f.nodes[order[1]]
	older.set(func(n *fakeNode) {
		// AN OLDER BUILD: the member reaches it under a name its build does not declare.
		n.olderBuild = func(req request) request {
			var args map[string]json.RawMessage
			if err := json.Unmarshal(req.Args, &args); err != nil {
				panic(fmt.Sprintf("the arguments of %s do not decode: %v", req.Op, err))
			}
			if bucket, held := args["readiness"]; held {
				delete(args, "readiness")
				args["readiness_of_a_later_build"] = bucket
				raw, err := json.Marshal(args)
				if err != nil {
					panic(err)
				}
				req.Args = raw
			}
			return req
		}
	})
	reads := func(n *fakeNode) int {
		n.mu.Lock()
		defer n.mu.Unlock()
		read := 0
		for _, op := range n.asked {
			if op == "code.read" {
				read++
			}
		}
		return read
	}
	asker := gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev"}
	q := gitlet.ReadQuery{Asker: asker, Kind: gitlet.ReadChanges, State: gitlet.ChangeStateOpen,
		Fresh: statelog.Freshness{Level: statelog.ReadStale}}
	if _, err := f.client.Code().Read(t.Context(), q); err != nil {
		t.Fatalf("the unnarrowed listing: %v", err)
	}
	if reads(older) != 1 || reads(newer) != 0 {
		t.Fatalf("the unnarrowed listing was read %d times by %s and %d by %s, want once by the first",
			reads(older), older.name, reads(newer), newer.name)
	}
	q.Readiness = gitlet.BucketChecks
	if _, err := f.client.Code().Read(t.Context(), q); err != nil {
		t.Fatalf("the listing narrowed to checks: %v", err)
	}
	if reads(older) != 1 || reads(newer) != 1 {
		t.Errorf("the narrowed listing was read by %s %d more times and by %s %d, want by %s alone",
			older.name, reads(older)-1, newer.name, reads(newer), newer.name)
	}
}

// WHAT ELSE A TURN'S BOX WAS GIVEN OF A SKILL CROSSES AS NIL OR AS EMPTY, as it
// was named: empty says there was nothing else, and the skill is judged whole;
// nil is a build that does not say, whose files are judged one by one. A turn
// of such a build, which holds no such key, reads as nil.
//
// Mutation: leave the field off the wire where it is empty (omitempty), and an
// apply reads this build's turn as an older one's.
func TestWhatElseATurnsBoxWasGivenCrossesNilOrEmptyAsItWas(t *testing.T) {
	t.Parallel()
	for name, given := range map[string]map[string]string{"nil": nil, "empty": {},
		"one": {"skills/deploy/SKILL.md": executorkeep.FileDigest("page")}} {
		turn := harnessTurnOf("qwen-code")
		turn.Beside = given
		raw, err := encodeInput(executorHarnessTurnArgs{Turn: turn})
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(`"Beside"`)) == (given == nil) {
			t.Errorf("%s crosses as %s: want the key wherever it is not nil", name, raw)
		}
		var into executorHarnessTurnArgs
		if unknown, err := decodeInput(raw, &into); err != nil || len(unknown) != 0 {
			t.Fatalf("%s was read as (%q, %v), want it whole", name, unknown, err)
		}
		if got := into.Turn.Beside; (got == nil) != (given == nil) || !maps.Equal(got, given) {
			t.Errorf("%s was read as %#v, want %#v", name, got, given)
		}
	}
}
