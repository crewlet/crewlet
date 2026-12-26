package estate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// restartedFleet is a fleet whose one data node, data-a, restarted: it serves
// under data-a:boot-2, while the routers' placement names it under seen.
func restartedFleet(t *testing.T, seen string) (*fleet, *fakeNode) {
	t.Helper()
	f := newFleet(t)
	node := &fakeNode{name: "data-a", units: chartOf("data-a")}
	f.nodes["data-a"] = node
	f.placement.set(func(p *fakePlacement) { p.nodes = []string{"data-a"} })
	f.placement.boot("data-a", seen)
	stop, err := Serve(t.Context(), silencer{t: t, q: f.start(t), node: node}, ServerOptions{
		Held: signedasktest.Uncounted, Incarnation: "data-a:boot-2", Local: node, Seams: node.seams(),
		Envelopes: fleetEnvelopes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.Background()) })
	return f, node
}

// suspected is whether r asks node last for having gone silent.
func (r *Router) suspected(node string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, held := r.suspect[node]
	return held
}

// THE RESTART GAP: a write is asked of a data node that restarted. After a
// CRASH the old process's presence lease is live until it lapses, so the
// asker's placement still names the old boot: the node refuses the write with
// nothing run, naming the boot that answered, and the asker asks that boot at
// once, without its placement moving, where the write lands exactly once. After
// a GRACEFUL stop the presence was given back and claimed again, so the
// placement names the new boot and the first ask lands. The node is never
// suspected for a restart.
//
// Mutations, each red: the named boot not followed (the crash's write ends
// unserved); the boot ignored at the server, comparing the node only (the first
// ask runs it: one request, not two); the restart refusal marked suspect.
func TestAWriteAskedOfARestartedNodeLandsOnceAtTheBootItNames(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		seen     string
		requests int
	}{
		"a crash, the old presence still live":    {seen: bootOf("data-a"), requests: 2},
		"a graceful stop, presence claimed again": {seen: "data-a:boot-2", requests: 1},
	} {
		f, node := restartedFleet(t, tc.seen)
		if _, err := f.client.WriterAs(swe).CreateTask(t.Context(), "op-restart",
			worklet.Task{Project: "ENG"}, nil); err != nil {
			t.Fatalf("%s: the write = %v, want it landed at the new boot", name, err)
		}
		if got := node.ops(); !slices.Equal(got, []string{"op-restart"}) {
			t.Errorf("%s: data-a ran %v, want op-restart exactly once", name, got)
		}
		node.mu.Lock()
		requests := node.requests
		node.mu.Unlock()
		if requests != tc.requests {
			t.Errorf("%s: data-a was asked %d times, want %d", name, requests, tc.requests)
		}
		if f.client.suspected("data-a") || len(f.placement.unansweredSoFar()) != 0 {
			t.Errorf("%s: data-a was suspected for a restart (reported unanswered %v)",
				name, f.placement.unansweredSoFar())
		}
	}
}

// A RESTART REPLY IS FOLLOWED ONCE, AND ONLY TO THE NODE ASKED: only a reply
// the node addressed signed, for this request, naming another well-formed boot
// of its own. A second `restarted` (another live process answering as the
// node) and a follow not sent are not believed: a once-write ends unknown, a
// repeatable write too once no node is left, and the node is never suspected.
//
// Mutations, each red: the replying node or the request id unchecked
// (OpenReply's Answers check); another node's boot, a malformed one
// (incarnation.Split) or the one asked followed; followed again after a
// second restart; that restart, or the follow not sent, believed (unserved).
func TestARestartReplyIsFollowedOnceAndOnlyToTheNodeAsked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		from, answers string
		boot          string
		fresh         bool
		failFollow    error
		want          []string
	}{
		"signed by another node":   {from: "data-b", boot: "data-a:boot-2", want: []string{bootOf("data-a")}},
		"bound to another request": {answers: "r-earlier", boot: "data-a:boot-2", want: []string{bootOf("data-a")}},
		"another node's boot":      {boot: "data-b:boot-2", want: []string{bootOf("data-a")}},
		"a boot with no separator": {boot: "data-a", want: []string{bootOf("data-a")}},
		"an empty boot":            {boot: "data-a:", want: []string{bootOf("data-a")}},
		"no boot":                  {boot: "", want: []string{bootOf("data-a")}},
		"the boot already asked":   {boot: bootOf("data-a"), want: []string{bootOf("data-a")}},
		"restarted again":          {fresh: true, want: []string{bootOf("data-a"), "data-a:boot-2"}},
		"the follow not sent": {boot: "data-a:boot-2", failFollow: errors.New("the queue is not live"),
			want: []string{bootOf("data-a"), "data-a:boot-2"}},
		"the follow handed to nobody": {boot: "data-a:boot-2", failFollow: queue.ErrNobodyServes,
			want: []string{bootOf("data-a"), "data-a:boot-2"}},
	} {
		for _, write := range []string{"once", "repeatable"} {
			asker := &restartingAsker{from: tc.from, answers: tc.answers, boot: tc.boot, fresh: tc.fresh,
				failFollow: tc.failFollow}
			r, err := NewRouter(RouterOptions{Self: "agent-1", Queue: asker,
				Placement: &fakePlacement{nodes: []string{"data-a"}}, Git: &fakePlacement{},
				Session: NewSession(), Timing: Production(), Envelopes: fleetEnvelopes})
			if err != nil {
				t.Fatal(err)
			}
			if write == "once" {
				_, err = r.Pages().Create(t.Context(), doclet.Actor{}, doclet.NewPage{Container: "ENG", Title: "Runbook"})
			} else {
				_, err = r.WriterAs(swe).CreateTask(t.Context(), "op-follow", worklet.Task{Project: "ENG"}, nil)
			}
			if !errors.Is(err, ErrOutcomeUnknown) {
				t.Errorf("%s, a %s write: %v, want its outcome unknown", name, write, err)
			}
			if asked := asker.addressed(); !slices.Equal(asked, tc.want) {
				t.Errorf("%s, a %s write: asked %v, want %v", name, write, asked, tc.want)
			}
			if r.suspected("data-a") {
				t.Errorf("%s, a %s write: data-a was suspected for a restart", name, write)
			}
		}
	}
}

// A RESTART REPLY WITH NO TIME LEFT TO FOLLOW IT IS NOT BELIEVED: the caller's
// deadline passes while the first reply is on its way, so the boot it names is
// never asked, and the boot first asked may be alive and have run the write.
// A once-write ends unknown, never unserved. In a bubble, so the deadline
// passes when the asker has nothing left to do but wait for it.
//
// Mutation: the reply believed in ask's "no time left" branch, red.
func TestARestartReplyWithNoTimeLeftToFollowIsNotBelieved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asker := &restartingAsker{boot: "data-a:boot-2", stall: true}
		r, err := NewRouter(RouterOptions{Self: "agent-1", Queue: asker,
			Placement: &fakePlacement{nodes: []string{"data-a"}}, Git: &fakePlacement{},
			Session: NewSession(), Timing: Production(), Envelopes: fleetEnvelopes})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err = r.Pages().Create(ctx, doclet.Actor{}, doclet.NewPage{Container: "ENG", Title: "Runbook"})
		if !errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("the write = %v, want its outcome unknown", err)
		}
		if asked := asker.addressed(); !slices.Equal(asked, []string{bootOf("data-a")}) {
			t.Errorf("asked %v, want only the boot first asked", asked)
		}
	})
}

// restartingAsker is data-a answering every request `restarted`, naming boot,
// or, where fresh, a boot it has not named before: a node restarting again.
// Its validly signed reply comes from from and answers answers where set.
// failFollow, where set, is the error every request after the first meets;
// stall holds the first reply until the asker's context ends.
type restartingAsker struct {
	from, answers string
	boot          string
	fresh         bool
	failFollow    error
	stall         bool

	mu sync.Mutex
	to []string
}

func (a *restartingAsker) Ask(ctx context.Context, _ string, payload []byte, _ int) ([][]byte, error) {
	req := opened(payload)
	a.mu.Lock()
	a.to = append(a.to, req.To)
	boot, follow := a.boot, len(a.to) > 1
	if a.fresh {
		boot = fmt.Sprintf("data-a:boot-%d", len(a.to)+1)
	}
	a.mu.Unlock()
	if follow && a.failFollow != nil {
		return nil, a.failFollow
	}
	if !follow && a.stall {
		<-ctx.Done()
	}
	return [][]byte{fleetEnvelopes.sealReply(reply{Node: cmp.Or(a.from, "data-a"),
		Request: cmp.Or(a.answers, req.ID), Unserved: unservedRestarted, Boot: boot})}, nil
}

// addressed is the boot every request it was asked named, in order.
func (a *restartingAsker) addressed() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.to)
}

// A REQUEST IS ADMITTED ONLY BY THE NODE IT NAMES, AS IT RUNS NOW: a copy of a
// write delivered to a node it does not name, one naming that node's earlier
// boot, one naming no node and one naming no well-formed boot each run nothing
// there and take no id, each answering which it was:
// the earlier boot's naming the boot that answered.
//
// Mutations, each red: the server admits with Admit (the target ignored: the
// copy for data-b runs here); the target compared by node alone (the earlier
// boot's runs); a request naming no node admitted; a malformed boot read as
// this node's earlier boot (notAddressed's incarnation.Split check).
func TestARequestIsTakenOnlyByTheNodeItNamesAsItRunsNow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		to   string
		want unservedReason
	}{
		"another node's":           {to: bootOf("data-b"), want: unservedNotAddressed},
		"this node's earlier boot": {to: "data-a:boot-0", want: unservedRestarted},
		"no node":                  {to: "", want: unservedStale},
		"this node with no boot":   {to: "data-a", want: unservedStale},
		"this node, an empty boot": {to: "data-a:", want: unservedStale},
		"an empty node":            {to: ":boot-1", want: unservedStale},
	} {
		f := newFleet(t)
		node := &fakeNode{name: "data-a", units: chartOf("data-a")}
		held := &signedasktest.Held{}
		stop, err := Serve(t.Context(), silencer{t: t, q: f.start(t), node: node}, ServerOptions{
			Held: held.Meter, Incarnation: bootOf("data-a"), Local: node, Seams: node.seams(),
			Envelopes: fleetEnvelopes})
		if err != nil {
			t.Fatal(err)
		}
		req, sealed := signed(t, fleetEnvelopes, request{To: tc.to, Op: opCreateTask.spec.name,
			Actor: mustInput(t, swe), Args: json.RawMessage(`{"OpID":"op-elsewhere","Task":{"Project":"ENG"}}`),
			From: "agent-9"})
		replies, err := f.start(t).Ask(t.Context(), Subject("data-a"), sealed, 1)
		if err != nil || len(replies) != 1 {
			t.Fatalf("%s: ask = (%d replies, %v)", name, len(replies), err)
		}
		rep, why, err := fleetEnvelopes.openReply(replies[0], req.ID)
		if err != nil || why != "" || rep.Unserved != tc.want {
			t.Errorf("%s: answered (%+v, %q, %v), want %q bound to the request", name, rep, why, err, tc.want)
		}
		if wantBoot := map[bool]string{true: bootOf("data-a")}[tc.want == unservedRestarted]; rep.Boot != wantBoot {
			t.Errorf("%s: the reply names the boot %q, want %q", name, rep.Boot, wantBoot)
		}
		if rose := held.Taken(channelName); rose != 0 {
			t.Errorf("%s: data-a's guard took %d ids, want none", name, rose)
		}
		if node.askedFor("create") {
			t.Errorf("%s: data-a ran a write that did not name it as it runs", name)
		}
		_ = stop(context.Background())
	}
}

// EVERY REQUEST NAMES THE BOOT ITS PLACEMENT READ: a git operation's, asked of
// a Gitlet node, carries the owner the GIT placement names it under, as a data
// operation's carries the data placement's (TestAdmissionsPingIsTheOneTheEnvelopePins).
//
// Mutation: askFor sends the data placement's owners for a git operation, or
// none, red.
func TestAGitRequestNamesTheBootItsPlacementRead(t *testing.T) {
	t.Parallel()
	asker := &recordingAsker{answer: reply{Node: "git-a", Unserved: unservedNoBackend, Detail: "no git half"}}
	git := &fakePlacement{nodes: []string{"git-a"}, owners: map[string]string{"git-a": "git-a:boot-7"}}
	r, err := NewRouter(RouterOptions{Self: "agent-1", Queue: asker, Placement: &fakePlacement{},
		Git: git, Session: NewSession(), Timing: Production(), Envelopes: fleetEnvelopes})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = r.Code().GitRead(t.Context(), treeOf(repoID(3)))
	sent := asker.requests()
	if len(sent) == 0 {
		t.Fatal("the git read asked nobody")
	}
	for _, s := range sent {
		admitted := fleetEnvelopes.admit(s.payload, fleetEnvelopes.guard(), time.Now(), "git-a:boot-7")
		if admitted.Disposition != signedask.Admitted {
			t.Errorf("the git read asked of %s names %q, want git-a's boot as its placement read it",
				s.subject, admitted.Request.To)
		}
	}
}
