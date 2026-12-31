package statelog_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// reanchorCreated is the live stream's creation instant, WITH a fraction of a
// second, as the broker reports it: a confirmation checked only to the second
// would refuse the value the CLI tells the operator to paste back.
var reanchorCreated = time.Date(2023, 11, 14, 22, 13, 20, 123_456_789, time.UTC)

// keyedCreated is the instant the probe domain's rows were keyed to before the
// stream was rebuilt.
var keyedCreated = time.Date(2023, 11, 1, 9, 0, 0, 500_000_000, time.UTC)

func reanchorInputs() statelog.ReanchorInputs {
	return statelog.ReanchorInputs{
		Stream:           probeStream,
		StreamCreatedAt:  reanchorCreated,
		KeyedTo:          keyedCreated,
		FirstSeq:         0,
		ReanchoredPeers:  nil,
		Position:         9_000,
		Highest:          9_000,
		RegisterReadable: true,
		Generation:       1,
		ClaimsIdentity:   true,
	}
}

// errNoAnswer is a floor whose store didn't answer.
var errNoAnswer = fmt.Errorf("read the floor: %w", coord.ErrUnavailable)

func confirmed() statelog.ReanchorGuard {
	return statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(reanchorCreated)}
}

// A PEER PAST ROWS THAT CAN EVICT NOBODY IS LEFT BY THE FORCE FLAG, and one past rows that can by its eviction alone.
// What says which is the floor a trim published in the rows' own generation, though the log holds their next record.
// One that can't be read says neither, and the answer says so, also where nothing needs a reanchor. Of a peer that the log
// holds a word on it doesn't: that eviction asks for no floor. Rows that parted from the log write no eviction either.
//
// Mutations: go by the log's first record alone; say nothing of a floor that wasn't read; say it of every peer; take
// parted rows for rows that can evict.
func TestAPeerIsPassedByForceOnlyBelowTheTrimsFloor(t *testing.T) {
	t.Parallel()
	forced := confirmed()
	forced.Force = true
	damaged := fmt.Errorf("read the floor: %w", coord.ErrFloorUnreadable)
	for name, tc := range map[string]struct {
		trim   statelog.TrimmedAt
		unread error
		idle   bool     // nothing needs a reanchor
		gated  []string // whom the log holds a word on
		parted bool     // these rows went apart from the log's, so every write of theirs is refused
		guard  statelog.ReanchorGuard
		says   string // "" where it goes on
	}{
		"below the floor":            {trim: statelog.TrimmedAt{Known: true, Generation: 1, Floor: 9}, guard: confirmed(), says: "a trim may take what is below 9"},
		"below it, by force":         {trim: statelog.TrimmedAt{Known: true, Generation: 1, Floor: 9}, guard: forced},
		"above it, by force":         {trim: statelog.TrimmedAt{Known: true, Generation: 1, Floor: 6}, guard: forced, says: "retention evict node-2"},
		"another one's, by force":    {trim: statelog.TrimmedAt{Known: true, Floor: 9}, guard: forced, says: "retention evict node-2"},
		"none that could be read":    {unread: errNoAnswer, guard: confirmed(), says: "Ask again in a minute, before you evict one"},
		"none that could, by force ": {unread: errNoAnswer, guard: forced, says: "Ask again in a minute, before you evict one"},
		"none, and nothing to do":    {unread: errNoAnswer, idle: true, guard: confirmed(), says: "Ask again in a minute, before you evict one"},
		"below it, with a word on it": {trim: statelog.TrimmedAt{Known: true, Generation: 1, Floor: 9},
			gated: []string{"node-2"}, guard: forced, says: "retention evict node-2"},
		"below it, with a word on it, by parted rows": {trim: statelog.TrimmedAt{Known: true, Generation: 1, Floor: 9},
			gated: []string{"node-2"}, parted: true, guard: forced},
		"a damaged one": {unread: damaged, guard: confirmed(),
			says: "The trim's row for " + probeStream + " is damaged and stays so until its key is removed"},
		"a damaged one, and nothing to do": {unread: damaged, idle: true, guard: confirmed(),
			says: "Ask again after that, before you evict one"},
		"none, with a word on it": {unread: errNoAnswer, gated: []string{"node-2"}, guard: confirmed(), says: "retention evict node-2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := reanchorInputs()
			in.KeyedTo, in.FirstSeq, in.Position, in.Highest, in.LastSeq = in.StreamCreatedAt, 1, 5, 5, 12
			in.Abandoned, in.ReanchoredPeers = 2, []string{"node-2"}
			in.Trim, in.FloorUnread, in.Gated = tc.trim, tc.unread, tc.gated
			if tc.idle {
				in.Abandoned = 0
			}
			if tc.parted {
				in.Followed = &statelog.Followed{Parted: true, Generation: 2, Writer: "node-3", Cursor: 5}
			}
			_, err := statelog.PermitReanchor(in, tc.guard)
			if tc.says == "" {
				if err != nil {
					t.Fatalf("PermitReanchor = %v, want it to go on", err)
				}
				return
			}
			if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("PermitReanchor = %v, want a refusal that says %q", err, tc.says)
			}
			if errors.Is(tc.unread, coord.ErrFloorUnreadable) && strings.Contains(err.Error(), "in a minute") {
				t.Fatalf("PermitReanchor = %v, want no promise that a damaged row reads again by itself", err)
			}
			if known := len(tc.gated) > 0; known && strings.Contains(err.Error(), "Ask again") {
				t.Fatalf("PermitReanchor = %v, want no word of a floor that this eviction doesn't ask for", err)
			}
		})
	}
}

// WHERE NOTHING NEEDS A REANCHOR BELOW THE TRIM'S FLOOR, the answer names an eviction of just the peers that the log
// still holds a word on.
//
// Mutation: ask the case itself who can be evicted, which never answers.
func TestBelowTheFloorTheAnswerNamesWhoCanBeEvicted(t *testing.T) {
	t.Parallel()
	const evict = "retention evict node-2 -confirm node-2"
	for name, tc := range map[string]struct {
		gated []string
		names bool
	}{
		"no word on it": {},
		"a word on it":  {gated: []string{"node-2"}, names: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := reanchorInputs()
			in.KeyedTo, in.FirstSeq, in.Position, in.Highest, in.LastSeq = in.StreamCreatedAt, 1, 5, 5, 12
			in.ReanchoredPeers, in.Gated = []string{"node-2"}, tc.gated
			in.Trim = statelog.TrimmedAt{Known: true, Generation: 1, Floor: 9}
			_, _, err := in.Case()
			if !errors.Is(err, statelog.ErrReanchorRefused) || strings.Contains(err.Error(), evict) != tc.names {
				t.Fatalf("Case = %v, want a refusal that names the eviction: %v", err, tc.names)
			}
		})
	}
}

// EVERY GUARD REFUSES FOR ITS OWN REASON, and each one names a mistake that
// cannot be undone.
func TestAReanchorRefusesEveryWayItCanBeWrong(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in    statelog.ReanchorInputs
		guard statelog.ReanchorGuard
		names string
	}{
		"no confirmation at all": {
			in: reanchorInputs(), guard: statelog.ReanchorGuard{},
			names: "no undo",
		},
		"a confirmation for another estate": {
			in:    reanchorInputs(),
			guard: statelog.ReanchorGuard{Confirm: "2020-01-01T00:00:00Z"},
			names: "wrong estate",
		},
		// THE RIGHT SECOND IS NOT THE RIGHT STREAM. Two streams rebuilt in
		// the same second are two streams, and the identity is compared at
		// the microsecond — so is the confirmation.
		"the right second of the wrong instant": {
			in:    reanchorInputs(),
			guard: statelog.ReanchorGuard{Confirm: reanchorCreated.Truncate(time.Second).Format(time.RFC3339)},
			names: statelog.ConfirmationOf(reanchorCreated),
		},
		"a stream whose instant is unknown": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.StreamCreatedAt = time.Time{}
				return in
			}(),
			guard: statelog.ReanchorGuard{Confirm: "0001-01-01T00:00:00Z"},
			names: "unknown",
		},
		"a peer has already re-anchored the stream": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.ReanchoredPeers = []string{"node-2"}
				return in
			}(),
			guard: confirmed(),
			names: "already re-anchored",
		},
		// THE REFUSAL NAMES WHO IS AHEAD, and sends the operator there, or past one that never comes back.
		"a named peer holds history the log does not": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.Position = 4_000
				in.Ahead = []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-ahead", Generation: 1, Seq: 9_000}}}
				return in
			}(),
			guard: confirmed(),
			names: "node-ahead reached 9000 holding history the log doesn't. Only " +
				"the most caught-up node may reanchor, because everything above its " +
				"own position is what the reanchor discards; re-anchor on node-ahead instead. If a " +
				"peer named here is gone for good, evict it on a node this log takes an eviction from",
		},
		"the register could not be read": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.RegisterReadable = false
				return in
			}(),
			guard: confirmed(),
			names: "Nor is it known what this node had read, if its database was replaced since, nor which generation " +
				"numbers other nodes have used. Re-run with the force flag",
		},
		"the trim's floor could not be read": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.FloorUnread = errNoAnswer
				return in
			}(),
			guard: confirmed(),
			names: "could open that number a second time, over other rows. Ask again in a minute. If the floor stays",
		},
		"the trim's floor row is damaged": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.FloorUnread = coord.ErrFloorUnreadable
				return in
			}(),
			guard: confirmed(),
			names: "over other rows. The trim's row for " + probeStream + " is damaged and stays so until its key is removed",
		},
		"the last generation the packed form can carry": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.Generation = statelog.MaxGeneration
				return in
			}(),
			guard: confirmed(),
			names: "last the packed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := statelog.PermitReanchor(tc.in, tc.guard)
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				t.Fatalf("PermitReanchor = %v, want a refusal", err)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Errorf("the refusal does not say %q: %v", tc.names, err)
			}
			// TOLD TO THE OPERATOR IN ITS OWN SENTENCE, without the
			// package that wrote it: the retention route answers the
			// sentence and logs the error ([statelog.Told]).
			said, told := statelog.Tell(err)
			if !told || !strings.Contains(said, tc.names) ||
				strings.Contains(said, "statelog:") || strings.Contains(said, "—") {
				t.Errorf("the refusal tells %q (told %v), want its sentence alone", said, told)
			}
		})
	}

	// A CLEAN ONE PROCEEDS, to one past the domain's own generation.
	plan, err := statelog.PermitReanchor(reanchorInputs(), confirmed())
	gen := plan.Generation
	if err != nil {
		t.Fatalf("a clean reanchor was refused: %v", err)
	}
	if gen != 2 {
		t.Fatalf("the new generation is %d, want 2 — it is DERIVED LOCALLY from "+
			"the domain's own checkpoint, because this verb runs when the "+
			"broker estate is exactly what was lost", gen)
	}
	// THE SAME INSTANT, SPELLED ANOTHER WAY, is the same confirmation: it is
	// parsed, never compared as text.
	elsewhere := reanchorCreated.In(time.FixedZone("UTC+2", 2*60*60)).Format(time.RFC3339Nano)
	if _, err := statelog.PermitReanchor(reanchorInputs(),
		statelog.ReanchorGuard{Confirm: elsewhere}); err != nil {
		t.Fatalf("the live instant written in another zone (%s) was refused: %v",
			elsewhere, err)
	}

	// AND A FORCE OVERRIDES THE POSITION RULE and nothing else: an
	// operator can know something the register does not say, and cannot
	// make a second reanchor of one stream keep the first one's rows.
	behind := reanchorInputs()
	behind.Position = 4_000
	if _, err := statelog.PermitReanchor(behind, statelog.ReanchorGuard{
		Confirm: confirmed().Confirm, Force: true,
	}); err != nil {
		t.Fatalf("a forced reanchor was refused: %v", err)
	}
	reanchored := reanchorInputs()
	reanchored.ReanchoredPeers = []string{"node-2"}
	if _, err := statelog.PermitReanchor(reanchored, statelog.ReanchorGuard{
		Confirm: confirmed().Confirm, Force: true,
	}); err == nil {
		t.Fatal("a forced reanchor ran over a peer that already re-anchored the " +
			"stream — that is not a judgement an operator can make, because the " +
			"divergence it produces is silent and there is no log left to " +
			"reconcile from")
	}
}

// A REANCHOR REFUSED OVER A RE-ANCHORED PEER NAMES IT, AND HOW TO EVICT IT.
//
// The refusal sends the operator to that peer, to adopt its snapshot or evict
// it if it is gone, and both need its name in the sentence the operator is
// told, not only in the log. Mutation: refuse with the count, or without the
// evict command, and this fails.
func TestARefusalOverAReanchoredPeerNamesIt(t *testing.T) {
	t.Parallel()
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated // restored, where the log ends below the rows
	in.FirstSeq, in.LastSeq = 1, in.Position-50
	in.ReanchoredPeers = []string{"node-2"}
	_, err := statelog.PermitReanchor(in, confirmed())
	said, told := statelog.Tell(err)
	if !told {
		t.Fatalf("the refusal tells the operator nothing: %v", err)
	}
	// WHOEVER HOLDS ROWS PAST THE LOG'S END CAN EVICT NOBODY THERE, so it is told both ways
	// round what is given up. Mutation: advise the eviction here, as on any other log.
	for _, want := range []string{`"node-2" has already re-anchored`,
		"Adopt its snapshot", "That gives up what only this node's rows hold, and an eviction among it has to be made again",
		"another node that counts is up, evict it there (`crewlet retention evict node-2 -confirm node-2`)",
		`stop "node-2" and re-run here with the force flag`,
		"That gives up what only its rows hold, and what was answered from them as applied"} {
		if !strings.Contains(said, want) {
			t.Errorf("the refusal %q doesn't say %q", said, want)
		}
	}
	in.ReanchoredPeers = []string{"node-2", "node-3"}
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	for _, want := range []string{`"node-2" and "node-3" have already re-anchored`,
		"Adopt a snapshot from one of them instead"} {
		if !strings.Contains(said, want) {
			t.Errorf("two peers are not named as two: %q doesn't say %q", said, want)
		}
	}

	// ROWS KEYED TO THE STREAM THAT WAS DELETED may be the ones worth keeping, so the refusal
	// says how: this node evicts the peer over them.
	in = reanchorInputs()
	in.ReanchoredPeers = []string{"node-2"}
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	if !strings.Contains(said, "Adopt its snapshot") ||
		!strings.Contains(said, "evict it here (`crewlet retention evict <peer> -confirm <peer>`)") {
		t.Errorf("over a rebuilt log the refusal says %q, want the snapshot, and the peer's eviction here", said)
	}
	// WHERE THE TRIM TOOK THE FIRST RECORDS the flag is the way, and what it gives up on this
	// node is said beside what it gives up on the other.
	in.Trimmed = true
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	for _, want := range []string{"That gives up what only their rows hold", "It gives up something here too"} {
		if !strings.Contains(said, want) {
			t.Errorf("over a trimmed log the refusal says %q, want %q", said, want)
		}
	}
	in.Trimmed = false
	// EVICTED ITSELF THERE it can evict nobody, so it isn't told to: another node readmits it first.
	in.Out = "node-9 evicted this node from the log at sequence 3"
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	for _, want := range []string{in.Out, "under another id with an empty database", "readmit this node on it",
		"gives up what only this node's rows hold", "gives up what only its rows hold"} {
		if !strings.Contains(said, want) {
			t.Errorf("of a node evicted itself the refusal says %q, want %q", said, want)
		}
	}
	if strings.Contains(said, "`crewlet retention evict") {
		t.Errorf("of a node evicted itself the refusal says %q, want no eviction it can't make named", said)
	}
	in.Out = ""
	in.KeyedTo = time.Time{}
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	if !strings.Contains(said, "`crewlet retention evict node-2 -confirm node-2`") {
		t.Errorf("over rows keyed to no stream the refusal says %q, want the eviction", said)
	}

	// A PEER FURTHER ON THE DELETED LOG re-anchored nothing on this one: it has no snapshot
	// to adopt yet, and is evicted only if it never comes back.
	// Mutation: count it among those that re-anchored the log and this fails.
	in = reanchorInputs()
	one, two := []statelog.FurtherPeer{{Node: "node-2"}}, []statelog.FurtherPeer{{Node: "node-3"}, {Node: "node-2"}}
	for want, peers := range map[string][]statelog.FurtherPeer{
		`"node-2" holds rows from a later reanchor of ` + probeStream + " than this node's": one,
		"Re-anchor " + probeStream + " on node-2 first. This node then adopts":              one,
		`"node-3" and "node-2" hold rows from a later reanchor`:                             two,
		"on node-3, the furthest of them, first. This node then adopts":                     two,
		"Only if node-3 is gone for good, evict it":                                         two,
	} {
		in.FurtherOnDeleted = peers
		_, err = statelog.PermitReanchor(in, confirmed())
		said, _ = statelog.Tell(err)
		if !strings.Contains(said, want) || !strings.Contains(said, string(statelog.StopUndecidedRebuilt)) ||
			!strings.Contains(said, "gone for good, evict it (`crewlet retention evict ") {
			t.Errorf("over %v further on the deleted log the refusal says %q, want %q", peers, said, want)
		}
	}

	// WHERE THIS NODE CAN EVICT NOBODY the last one left is told of the flag as well.
	// Mutation: name the eviction alone and this fails.
	in.Trimmed, in.FurtherOnDeleted = true, two
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	if !strings.Contains(said, `stop "node-3" and "node-2" and re-run with the force flag`) {
		t.Errorf("over a trimmed log and peers further on the deleted one the refusal says %q, want the flag", said)
	}
	guard := confirmed()
	guard.Force = true
	if _, err = statelog.PermitReanchor(in, guard); err != nil {
		t.Errorf("with the flag it says %v, want it to go on", err)
	}
	in.Trimmed = false

	// ONE WHOSE REANCHOR OPENS NO HIGHER A NUMBER is adopted from by nobody unasked.
	// Mutation: say it adopts by itself and this fails.
	in.FurtherOnDeleted = []statelog.FurtherPeer{{Node: "node-2", Level: true}}
	_, err = statelog.PermitReanchor(in, confirmed())
	if said, _ = statelog.Tell(err); strings.Contains(said, "by itself") ||
		!strings.Contains(said, "Then stop this node, "+statelog.MoveAside+" and start it, and it adopts node-2's snapshot") {
		t.Errorf("over a further peer at no higher a number the refusal says %q, want this node's rows moved aside", said)
	}

	// WHAT NO FLAG WAIVES IS SAID BEFORE ANYBODY CONFIRMS, in the transition's words and
	// its order: who re-anchored this log comes before who is only further.
	// Mutations: leave either out of the status, or name the further one first.
	for says, peers := range map[string][]string{"node-2\" holds rows from a later": nil, "node-4\" has already re-anchored": {"node-4"}} {
		in.ReanchoredPeers = peers
		_, err = statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt),
			Force: true, Discard: true})
		status := in.Splitting()
		if status == nil || err == nil || status.Error() != err.Error() {
			t.Errorf("the status says %v and the refusal %v, want one sentence", status, err)
			continue
		}
		if !strings.Contains(status.Error(), says) {
			t.Errorf("the status says %q, want %q first", status, says)
		}
	}

	// AND A LOG THAT STILL HOLDS WHAT THE ROWS ARE MISSING names them too:
	// it is what a node a peer re-anchored past reads, stopped on the
	// peer's generation, and the case is decided before the fleet is.
	// Mutation: drop the peers from that refusal and this fails.
	in = reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.FirstSeq, in.LastSeq = 1, in.Position+50
	in.ReanchoredPeers = []string{"node-2"}
	_, err = statelog.PermitReanchor(in, confirmed())
	said, _ = statelog.Tell(err)
	for _, want := range []string{"nothing to re-anchor",
		`"node-2" has re-anchored it past this node. Adopt its snapshot instead`,
		"`crewlet retention evict node-2 -confirm node-2`"} {
		if !strings.Contains(said, want) {
			t.Errorf("the refusal %q doesn't say %q", said, want)
		}
	}
}

// A REANCHOR OPENS NO NUMBER BELOW ONE IT ALREADY OPENED on the same log, whatever its rows say:
// its first record stands there, and a second lower one would be read as from before it.
//
// Mutation: count from the rows' generation alone.
func TestTheNextGenerationIsPastEveryOneThatCounts(t *testing.T) {
	t.Parallel()
	for want, in := range map[uint32]statelog.ReanchorInputs{
		3: {Generation: 2},
		5: {Generation: 2, Abandoned: 4},
		6: {Generation: 2, Abandoned: 4, PassedAt: 5},
		7: {Generation: 2, Abandoned: 4, PassedAt: 5, OwnOpened: 7}, // finished, not opened again
	} {
		if got := in.Next(); got != want {
			t.Errorf("after %+v the next generation is %d, want %d", in, got, want)
		}
	}
}

// A LOG THAT STARTS PAST THE NEXT RECORD IS NOT SAID TO HOLD WHAT THE ROWS ARE MISSING: a node
// away while it was trimmed is told which records are gone, and what goes on without them.
//
// Mutation: promise it to every node, or to none.
func TestTheRefusalPromisesNoRecordTheLogMayHaveRemoved(t *testing.T) {
	t.Parallel()
	const all = "nothing to re-anchor"
	some := fmt.Sprintf("records %d to %[1]d are gone from it", reanchorInputs().Position+1)
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.LastSeq = in.Position + 50
	for name, tc := range map[string]struct {
		first     uint64
		says, not string
	}{
		"it starts at the next record": {first: in.Position + 1, says: all, not: some},
		"it starts one further on":     {first: in.Position + 2, says: some, not: all},
	} {
		in.FirstSeq = tc.first
		_, err := statelog.PermitReanchor(in, confirmed())
		said, _ := statelog.Tell(err)
		if !strings.Contains(said, tc.says) || strings.Contains(said, tc.not) {
			t.Errorf("%s: the refusal says %q, want %q and not %q", name, said, tc.says, tc.not)
		}
	}
}

// A REANCHOR THAT WOULD SPLIT THE FLEET IS REFUSED, FORCED OR NOT, and says what to
// do instead by whether the peer has this log to re-anchor.
//
// Mutation: let the force flag waive it, or advise the same either way.
func TestAReanchorThatWouldSplitTheFleetIsRefused(t *testing.T) {
	t.Parallel()
	restored := func(elsewhere ...statelog.ReanchoredElsewhere) statelog.ReanchorInputs {
		in := reanchorInputs()
		in.KeyedTo = reanchorCreated
		in.FirstSeq, in.LastSeq, in.Elsewhere = 1, in.Position-50, elsewhere
		return in
	}
	force := confirmed()
	force.Force, force.Discard = true, true
	says := func(in statelog.ReanchorInputs) string {
		t.Helper()
		_, err := statelog.PermitReanchor(in, force)
		said, told := statelog.Tell(err)
		if !errors.Is(err, statelog.ErrReanchorRefused) || !told {
			t.Fatalf("a forced reanchor beside a peer's = %v, want it refused", err)
		}
		return said
	}
	needs := says(restored(statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2", Needs: true},
		statelog.ReanchoredElsewhere{Stream: "THIRD", Peer: "node-2", Needs: true}))
	for _, want := range []string{"node-2 already re-anchored OTHER and THIRD", "Re-anchor " + probeStream + " on node-2 too",
		"with `-force`", "`crewlet retention evict node-2 -confirm node-2`"} {
		if !strings.Contains(needs, want) {
			t.Errorf("the refusal %q doesn't say %q", needs, want)
		}
	}
	within := says(restored(statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2"}))
	if !strings.Contains(within, "nothing to re-anchor there") || !strings.Contains(within, statelog.MoveAside) ||
		strings.Contains(within, "-force") {
		t.Errorf("where the peer's rows end within the log the refusal says %q, want this node's rows given up", within)
	}
	// A PEER AT NO HIGHER A NUMBER, on a log built again, is adopted from by nobody unasked.
	level := says(restored(statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2", Needs: true, Level: true}))
	if !strings.Contains(level, statelog.MoveAside) || strings.Contains(level, "by itself") {
		t.Errorf("where the peer's number is none above this node's the refusal says %q, want its rows moved aside", level)
	}
	// AND OVER ROWS KEYED TO A DELETED STREAM the peer is evicted from here as well.
	rebuilt := reanchorInputs()
	rebuilt.Elsewhere = []statelog.ReanchoredElsewhere{{Stream: "OTHER", Peer: "node-2", Needs: true}}
	if said := says(rebuilt); !strings.Contains(said, "`crewlet retention evict node-2 -confirm node-2`") {
		t.Errorf("over a rebuilt log the refusal says %q, want the peer's eviction", said)
	}
	// WHERE THIS NODE RE-ANCHORED ONE PAST THE PEER TOO, sending it to the peer would
	// send it round: the peer refuses in the same words, and neither can adopt.
	both := statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2", Needs: true, Behind: true}
	// The one that goes on evicts the other, over a rebuilt log too.
	const here = "stop node-2, evict it here (`crewlet retention evict node-2 -confirm node-2`)"
	const there = "stop this node, evict it there (`crewlet retention evict node-1 -confirm node-1`)"
	split := restored(both)
	split.Node = "node-1"
	rebuilt.Elsewhere, rebuilt.Node = []statelog.ReanchoredElsewhere{both}, "node-1"
	for what, in := range map[string]statelog.ReanchorInputs{"a restored log": split, "a rebuilt one": rebuilt} {
		if said := says(in); !strings.Contains(said, "neither can adopt from the other any more") ||
			!strings.Contains(said, here) || !strings.Contains(said, there) ||
			!strings.Contains(said, "what only its rows hold is given up") || strings.Contains(said, "adopts its snapshot") {
			t.Errorf("where each re-anchored a log the refusal over %s says %q, want either evicted by the other", what, said)
		}
	}
	// WHERE THE PEER'S ROWS OF THAT LOG ARE OF A DELETED STREAM it re-anchors first, or, each
	// past the other, one of the two is emptied.
	gone := statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2", Needs: true, Deleted: true}
	rebuilt.Elsewhere = []statelog.ReanchoredElsewhere{gone}
	if said := says(rebuilt); !strings.Contains(said, "Re-anchor OTHER and every other log it names on node-2 first") ||
		!strings.Contains(said, "evict it (`crewlet retention evict node-2 ") {
		t.Errorf("over a peer's rows of a deleted log the refusal says %q, want it to re-anchor first", said)
	}
	gone.Level = true
	rebuilt.Elsewhere = []statelog.ReanchoredElsewhere{gone}
	if said := says(rebuilt); strings.Contains(said, "by itself") || !strings.Contains(said, "it adopts node-2's snapshot") {
		t.Errorf("where that reanchor opens no higher a number the refusal says %q, want this node's rows moved aside", said)
	}
	gone.Behind = true
	rebuilt.Elsewhere = []statelog.ReanchoredElsewhere{gone}
	if said := says(rebuilt); !strings.Contains(said, "one of the two has to give up what only its rows hold") ||
		strings.Contains(said, " -force`") {
		t.Errorf("where each is past the other on deleted logs the refusal says %q, want one emptied", said)
	}
	// AN EVICTION THAT NOBODY CAN TELL ABOUT, that log's floor being unread, is named with that doubt.
	doubt := func(streams string) string {
		return "The floor that the trim published of " + streams + " couldn't be read"
	}
	unread := statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2", Needs: true, FloorUnread: errNoAnswer}
	blind := restored(unread, statelog.ReanchoredElsewhere{Stream: "THIRD", Peer: "node-2", Needs: true})
	if said := says(blind); !strings.Contains(said, doubt("OTHER")) || !strings.Contains(said, "Ask again in a minute") {
		t.Errorf("with the other log's floor unread the refusal says %q, want that said", said)
	}
	blind.Diverged, blind.LastSeq, blind.FloorUnread, blind.Abandoned = false, blind.Position+5, errNoAnswer, 2
	if said := says(blind); !strings.Contains(said, doubt(probeStream+" and OTHER")) {
		t.Errorf("with both floors unread the refusal says %q, want both logs named", said)
	}
	blind.Elsewhere[0].FloorUnread = coord.ErrFloorUnreadable
	if said := says(blind); !strings.Contains(said, doubt(probeStream+" and OTHER")) ||
		!strings.Contains(said, "The trim's row for OTHER is damaged") {
		t.Errorf("with one unread and the other's row damaged the refusal says %q, want only that row to be removed", said)
	}
	if strings.Contains(needs, "couldn't be read") {
		t.Errorf("with every floor read the refusal says %q", needs)
	}
	// WHERE THIS NODE CAN EVICT NOBODY on either log the force flag goes on, never where it can on one.
	stuck := statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2", Needs: true, OffLog: true}
	if _, err := statelog.PermitReanchor(restored(stuck), force); err != nil {
		t.Errorf("over two logs a restore left behind these rows: %v, want it permitted", err)
	}
	says(restored(stuck, statelog.ReanchoredElsewhere{Stream: "THIRD", Peer: "node-2", Needs: true}))
	// EACH NODE'S OWN COPY splits nothing, and nor does a fleet where nobody did.
	own := restored(statelog.ReanchoredElsewhere{Stream: "OTHER", Peer: "node-2"})
	own.ClaimsIdentity = false
	for name, in := range map[string]statelog.ReanchorInputs{"a log each node keeps": own, "no peer": restored()} {
		if _, err := statelog.PermitReanchor(in, force); err != nil {
			t.Errorf("%s: %v, want it permitted", name, err)
		}
	}
}

// BESIDE A ROW THAT CAN'T BE READ ONE REFUSAL NAMES EVERYBODY THE FORCE FLAG GOES PAST: the nodes of such rows, and whoever is
// further on by a row that reads. Forced, the plan names both, and of the former only that nobody can say how far they had read.
//
// Mutations: stop at the row that can't be read; stop at the node further on; leave either out of the plan.
func TestARefusalBesideAnUnreadRowNamesEverybodyTheForceFlagPasses(t *testing.T) {
	t.Parallel()
	in := reanchorInputs()
	in.Position, in.RegisterReadable, in.UnreadRows = 4_000, false, []string{"node-x"}
	ahead := []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-c", Generation: 1, Seq: 9_000}}}
	const (
		unread = "node-x's row in the positions register can't be read, so nobody can say how far it had read this log"
		starts = "Start node-x, which writes it again. If it runs already, it is a newer build than this node: upgrade this one"
	)
	for name, tc := range map[string]struct {
		in   func(in *statelog.ReanchorInputs)
		want []string
	}{
		"nobody is further on": {func(*statelog.ReanchorInputs) {}, []string{unread, starts, "force flag"}},
		"another node is":      {func(in *statelog.ReanchorInputs) { in.Ahead = ahead }, []string{"node-c reached 9000", unread, starts}},
		"two rows can't be read": {func(in *statelog.ReanchorInputs) { in.UnreadRows = []string{"node-x", "node-y"} }, []string{"the rows of", "node-y",
			"how far each of them had read", "Start each of", "what only they hold is lost"}},
		"the floor can't be read": {func(in *statelog.ReanchorInputs) { in.FloorUnread, in.Ahead = errNoAnswer, ahead }, []string{"node-c reached 9000", "could open that number a second time", unread}},
	} {
		in := in
		tc.in(&in)
		_, err := statelog.PermitReanchor(in, confirmed())
		said, _ := statelog.Tell(err)
		for _, want := range tc.want {
			if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, want) {
				t.Errorf("%s: the refusal says %q (%v), want %q in it", name, said, err, want)
			}
		}
		if strings.Contains(said, "couldn't be read, so whether this is the most caught-up") {
			t.Errorf("%s: the refusal says %q, as though no row could be read", name, said)
		}
		forced := confirmed()
		forced.Force = true
		plan, err := statelog.PermitReanchor(in, forced)
		if err != nil || !slices.Equal(plan.Unread, in.UnreadRows) || len(plan.GivenUp) != len(in.Ahead) {
			t.Errorf("%s: forced the plan is %+v (%v), want %v unread and %d given up", name, plan, err, in.UnreadRows, len(in.Ahead))
		}
	}
}

// WHERE A NODE WHOSE ROW CAN'T BE READ HOLDS THE LOG UP BY WHAT IT LAST SAID, a reanchor with nothing to do says that, and how the row
// reads again. Of one whose row reads it says neither.
//
// Mutations: leave it out; say it of every node that re-anchored the log.
func TestAReanchorWithNothingToDoSaysWhoseUnreadRowHoldsTheLogUp(t *testing.T) {
	t.Parallel()
	const goesBy = "That goes by an earlier reading of the register: node-x's row in the positions register can't be read. Start node-x, which writes it again"
	for name, tc := range map[string]struct {
		peers, unread []string
		said          bool
	}{
		"its row can't be read":     {[]string{"node-x"}, []string{"node-x"}, true},
		"another's reads beside it": {[]string{"node-c", "node-x"}, []string{"node-x"}, true},
		"only another's can't":      {[]string{"node-x"}, []string{"node-c"}, false},
	} {
		in := reanchorInputs()
		in.KeyedTo, in.FirstSeq, in.LastSeq = in.StreamCreatedAt, 1, in.Position+1
		in.ReanchoredPeers, in.UnreadRows, in.RegisterReadable = tc.peers, tc.unread, false
		which, _, err := in.Case()
		said, _ := statelog.Tell(err)
		if which != "" || !strings.Contains(said, "nothing to re-anchor") || strings.Contains(said, goesBy) != tc.said {
			t.Errorf("%s: it is case %q and says %q, want that it goes by a row that can't be read: %v", name, which, said, tc.said)
		}
	}
}

// A DOMAIN THAT CLAIMS NO IDENTITY IS NOT HELD TO THE FLEET GUARDS.
//
// Both guards protect the claim that two nodes at one checkpoint hold the same
// rows, and the usage log makes no such claim: every node re-anchoring its own
// copy is the recovery, and refusing the second one would strand it on a
// stream it can neither read nor write. The confirmation still binds — running
// the verb on the wrong estate is a mistake whatever the domain claims.
func TestADomainClaimingNoIdentityIsNotHeldToTheFleetGuards(t *testing.T) {
	t.Parallel()
	in := reanchorInputs()
	in.ClaimsIdentity = false
	in.ReanchoredPeers = []string{"node-2", "node-3"}
	in.Position = 10
	in.RegisterReadable = false
	plan, err := statelog.PermitReanchor(in, confirmed())
	gen := plan.Generation
	if err != nil {
		t.Fatalf("a reanchor of a domain claiming no identity was refused by a "+
			"guard that protects an identity claim: %v", err)
	}
	if gen != 2 {
		t.Fatalf("the new generation is %d, want 2", gen)
	}
	if _, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{
		Confirm: "2020-01-01T00:00:00Z",
	}); !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Fatalf("a wrong confirmation was accepted for a domain claiming no "+
			"identity: %v", err)
	}
}

// WHAT KEEPS THE RECORDS A REANCHOR WOULD DISCARD IS SAID ONLY WHERE IT CAN HAPPEN. A node that starts without its rows
// reads a log that still begins at its first record, and stands empty over any other until somebody gives a snapshot.
// The writer's rows hold what it wrote, so where it stands evicted it is to be back before anybody gives that up.
//
// Mutations: promise the replay of every log; name no evicted writer, or one that isn't.
func TestTheWayThatKeepsWhatAReanchorDiscardsIsOneThatWorks(t *testing.T) {
	t.Parallel()
	const replays, given = "replays the log", "the log starts at 40 and can't be replayed"
	readmit := "is evicted. Its rows hold that record, so if its database still exists, start it FIRST, wait a minute, so that this node has seen it, and readmit it (`crewlet retention readmit node-c"
	newest := &statelog.TailRecord{Seq: 45, Kind: "edit", Subject: "object.c", Writer: "node-c", OpID: "op-lost"}
	restored := func(in *statelog.ReanchorInputs) { in.LastSeq, in.Position, in.Unheld = 50, 60, newest }
	below := func(in *statelog.ReanchorInputs) {
		in.LastSeq, in.Position = 50, 60
		in.Followed = &statelog.Followed{Off: true, Generation: 2, Lacks: 41, Cursor: 50}
		in.Skipped = statelog.SkippedRecords{Newest: newest, Records: 1, Writers: []string{"node-c"}}
	}
	for name, tc := range map[string]struct {
		of      func(*statelog.ReanchorInputs)
		first   uint64
		evicted []string
	}{
		"a restored log from its first record":   {of: restored, first: 1},
		"one that a trim shortened":              {of: restored, first: 40},
		"what its evicted writer still holds":    {of: restored, first: 40, evicted: []string{"node-c"}},
		"what another evicted node didn't write": {of: restored, first: 1, evicted: []string{"node-d"}},
		"what the open generation's rows read":   {of: below, first: 1},
		"the same, once a trim shortened it":     {of: below, first: 40},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := reanchorInputs()
			in.KeyedTo, in.FirstSeq, in.GonePeers = in.StreamCreatedAt, tc.first, tc.evicted
			tc.of(&in)
			err := in.Discarding()
			if err == nil || !strings.Contains(err.Error(), "discard flag") {
				t.Fatalf("Discarding = %v, want it to ask", err)
			}
			if said := err.Error(); strings.Contains(said, replays) != (tc.first == 1) || strings.Contains(said, given) != (tc.first > 1) {
				t.Errorf("over a log from %d the refusal says %q, want a replay offered only from the first record", tc.first, said)
			}
			if said := err.Error(); strings.Contains(said, readmit) != slices.Equal(tc.evicted, []string{"node-c"}) {
				t.Errorf("with %v evicted the refusal says %q, want the writer readmitted first, and only that one", tc.evicted, said)
			}
		})
	}
}

// ROWS THAT END RIGHT BELOW THE LOG ARE PROMISED NOTHING ABOUT THE RECORD THEY END AT, which only the trim's row can
// tell, though there's nothing to re-anchor. Those the log still holds, and those that end further down, are told as before.
//
// Mutation: say that the log holds all these rows miss.
func TestRowsRightBelowTheLogArePromisedNothing(t *testing.T) {
	t.Parallel()
	const all, open = "It still holds every record the rows are missing", "no longer shows whether the two agree up to there"
	for first, want := range map[uint64]string{1: all, 60: all, 61: open, 62: "may no longer hold every record"} {
		in := reanchorInputs()
		in.KeyedTo, in.FirstSeq, in.Position, in.LastSeq = in.StreamCreatedAt, first, 60, 70
		in.ClaimsIdentity = first <= 61 // where it does, rows further down are the passed case
		_, _, err := in.Case()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("over a log from %d rows that end at 60 are told %v, want %q", first, err, want)
			continue
		}
		if said := err.Error(); strings.Contains(said, all) != (want == all) ||
			strings.Contains(said, "logs `statelog_checkpoint_unverified` where it doesn't say") != (want == open) {
			t.Errorf("over a log from %d rows that end at 60 are told %q", first, said)
		}
	}
}

// NO NODE STARTS BESIDE A DAMAGED TRIM ROW, of whichever log, and nearly every refusal has somebody start one. So each says it, once:
// as the reanchor is decided, before that over the confirmation, and after it over what the log holds by then. One without a
// sentinel of its own can't be listed, so this has one of every place that refuses.
//
// Mutations: say it of what [statelog.PermitReanchor] refuses alone; of the asked log alone; say it twice; say it where every row reads;
// say it of a fault; lose what the refusal stands on.
func TestEveryRefusalSaysThatNoNodeStartsBesideADamagedRow(t *testing.T) {
	t.Parallel()
	names := regexp.MustCompile(`The trim's row for (.*?) is damaged, and no data node starts while it's there`)
	type run struct {
		f     *reanchorFixture
		deps  statelog.ReanchorDeps
		in    statelog.ReanchorInputs
		guard statelog.ReanchorGuard
	}
	gated := func(r *run, evicted string) {
		r.deps = r.f.deps(evictingProbe{})
		r.deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
		if evicted != "" {
			r.f.log.put(probePrefix+".eviction."+evicted, "evict-it", []byte(`{"gen":1,"writer":"node-c","evicts":true}`))
		}
	}
	reads := func(r *run, readers statelog.LogReaders) {
		r.deps = r.f.deps(needingDomain{})
		r.deps.Readers = func(context.Context) (statelog.LogReaders, error) { return readers, nil }
	}
	refusals := map[string]struct {
		on   func(*run)
		says string
	}{
		"it isn't confirmed":           {func(r *run) { r.guard.Confirm = "" }, "confirm the live stream's creation instant"},
		"another instant is confirmed": {func(r *run) { r.guard.Confirm = "2001-01-01T00:00:00Z" }, "the confirmation names"},
		"a peer is further on": {func(r *run) {
			r.in.Ahead = []statelog.AheadPeer{{GivenUp: statelog.GivenUp{Node: "node-b", Generation: 1, Seq: 9}}}
		}, "node-b"},
		"a peer re-anchored it": {func(r *run) { r.in.ReanchoredPeers = []string{"node-b"} }, "node-b"},
		"its rows hold its own eviction": {func(r *run) { r.deps.Evicted = func(context.Context) (bool, error) { return true, nil } },
			"this node is evicted by its own rows of " + probeStream + ", so every node would drop what this one writes there. Readmit it first"},
		"whether its rows do can't be read": {func(r *run) { r.deps.Evicted = func(context.Context) (bool, error) { return false, errNoAnswer } },
			"whether this node is evicted couldn't be read from its rows of " + probeStream},
		"the log holds its own eviction": {func(r *run) { gated(r, "node-a"); r.in.LastSeq = 1 }, "node-c evicted this node"},
		"another build can't read it":    {func(r *run) { reads(r, statelog.LogReaders{"node-b": {}}) }, "node-b runs an older build"},
		"another build hasn't said":      {func(r *run) { reads(r, statelog.LogReaders{"node-b": nil}) }, "node-b hasn't said"},
		"the log is built again meanwhile": {func(r *run) {
			r.f.log = newReanchorLog(&r.f.order, reanchorCreated.Add(time.Minute))
			r.deps = r.f.deps(probeDomain{})
		}, "rebuilt again while the reanchor ran"},
		"an eviction may be lost": {func(r *run) {
			gated(r, "node-y")
			r.f.log.put(probePrefix+".eviction.node-x", "gone", []byte(`{"gen":0,"writer":"node-b","evicts":true}`))
			r.f.log.forget(1)
			r.in.Trimmed, r.in.FirstSeq, r.in.LastSeq = true, 2, 2
		}, "let this one take its snapshot"},
		"another node opened one meanwhile": {func(r *run) {
			r.in.Abandoned = 2
			openedBy(t, r.f, 2, "node-b")
		}, "opened generation 2 of " + probeStream + " while this node re-anchored it"},
		"it was evicted as its record opened": {func(r *run) {
			gated(r, "")
			gate := func(evicts bool) func() {
				return func() {
					r.f.log.put(probePrefix+".eviction.node-a", fmt.Sprintf("gate-%t", evicts),
						[]byte(fmt.Sprintf(`{"writer":"node-c","evicts":%t}`, evicts)))
				}
			}
			r.in.Through = []uint32{0}
			r.deps.Stream = landsBefore{landsAfter{r.f.log, gate(false)}, sync.OnceFunc(gate(true))}
		}, "readmitted since"},
		"a fault": {func(r *run) { r.f.log.refuse = errNoAnswer }, ""},
	}
	for name, tc := range refusals {
		for rows, damaged := range map[string][]string{"every row reads": nil, "another log's": {"OTHER"}, "both": {"OTHER", probeStream}} {
			t.Run(name+", "+rows, func(t *testing.T) {
				t.Parallel()
				r := &run{f: newReanchorFixture(t), in: reanchorInputs(), guard: confirmed()}
				seedCursor(t, r.f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
				r.in.Position, r.in.Highest = 4, 4
				r.deps = r.f.deps(probeDomain{})
				tc.on(r)
				if r.in.Damaged = damaged; slices.Contains(damaged, probeStream) {
					r.in.FloorUnread, r.guard.Force = coord.ErrFloorUnreadable, name != "a peer is further on" && name != "a peer re-anchored it"
				}
				_, err := statelog.Reanchor(t.Context(), r.deps, r.in, r.guard)
				if err == nil && r.guard.Force {
					return // the flag accepts that
				}
				told, _ := statelog.Tell(err)
				if tc.says == "" {
					if err == nil || errors.Is(err, statelog.ErrReanchorRefused) || !errors.Is(err, errNoAnswer) || names.MatchString(told) {
						t.Fatalf("a fault = %v, want it as it was", err)
					}
					return
				}
				if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(told, tc.says) {
					t.Fatalf("Reanchor = %v, want a refusal that says %q", err, tc.says)
				}
				named := ""
				for _, row := range names.FindAllStringSubmatch(told, -1) {
					named += row[1] + "\n"
				}
				for _, stream := range []string{probeStream, "OTHER"} {
					if want := slices.Contains(damaged, stream); strings.Count(named, stream) != map[bool]int{true: 1}[want] {
						t.Errorf("it says %q, want %s named as damaged once: %v", told, stream, want)
					}
				}
			})
		}
	}
}

// A DAMAGED ROW IS NAMED BESIDE WHATEVER ELSE IS SHOWN, unless that names it: by its whole name, also in a list, since one log's name can
// be part of another's.
//
// Mutations: compare parts of names; take a log for named that the rest mentions in another matter; leave out one of a list.
func TestADamagedRowIsNamedUnlessWhatIsShownNamesIt(t *testing.T) {
	t.Parallel()
	in := statelog.ReanchorInputs{Stream: "A_LOG", Damaged: []string{"A_LOG", "A_LOG_OLD", "OTHER"}, FloorUnread: coord.ErrFloorUnreadable}
	const row = "The trim's row for "
	for shown, want := range map[string]string{
		"": "A_LOG, A_LOG_OLD and OTHER",
		"Start node-b. A_LOG_OLD holds more, and OTHER too":        "A_LOG, A_LOG_OLD and OTHER",
		row + "A_LOG_OLD is damaged and stays so":                  "A_LOG and OTHER",
		row + "A_LOG is damaged and stays so":                      "A_LOG_OLD and OTHER",
		row + "A_LOG, A_LOG_OLD and OTHER is damaged and stays so": "",
	} {
		said := in.DamagedRows("Something else", shown)
		if want == "" && said != "" || want != "" && !strings.HasPrefix(said, row+want+" is damaged, and no data node starts while it's there") {
			t.Errorf("beside %q it says %q, want %q named", shown, said, want)
		}
	}
	if said := (statelog.ReanchorInputs{Stream: "A_LOG", FloorUnread: errNoAnswer}).DamagedRows(); said != "" {
		t.Errorf("where the store didn't answer it says %q, want nothing", said)
	}
}

// WAITING IS SAID ONLY WHERE IT HELPS, on a log each node re-anchors for itself too: a damaged row of the trim's stays.
//
// Mutation: ask for another try whatever kept it from being read.
func TestWhatATrimRemovedIsWaitedForOnlyWhereThatHelps(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unread   error
		says, no string
	}{
		"the store didn't answer": {errNoAnswer, "couldn't be read. Ask again in a minute, or re-run with the force flag", "damaged"},
		"a damaged row": {coord.ErrFloorUnreadable, "is damaged and stays so until its key is removed, and no data node starts while it's there: see " +
			"\"An unreadable trim floor\" in docs/guides/retention.md. Ask again after that, or re-run with the force flag", "in a minute"},
	} {
		in := reanchorInputs()
		in.ClaimsIdentity, in.LacksUnread = false, tc.unread
		if err := in.Lacking(); err == nil || !strings.Contains(err.Error(), tc.says) || strings.Contains(err.Error(), tc.no) {
			t.Errorf("%s: the refusal says %v, want %q", name, err, tc.says)
		}
	}
}

// A REANCHOR NAMES THE CASE IT ANSWERS, AND EACH CASE PUTS THE CHECKPOINT IN
// ITS OWN PLACE.
//
// Recreated — the live stream is another stream than the rows are keyed to —
// goes one below its first surviving sequence, because the rows hold none of
// it. Restored — the SAME stream, ending below the checkpoint — goes at the
// log's end, because the rows hold every record the copy kept: one below the
// first record would replay that whole prefix into a generation that outranks
// every row, rolling every object back to the copy. A same-stream log that
// reaches the checkpoint is neither, and there is nothing to re-anchor.
func TestAReanchorNamesTheCaseItAnswers(t *testing.T) {
	t.Parallel()
	restored := func() statelog.ReanchorInputs {
		in := reanchorInputs()
		// THE SAME INSTANT AS THE ROW KEEPS IT — microseconds — which is
		// the same stream as the broker's nanoseconds.
		in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
		in.FirstSeq, in.LastSeq, in.Position = 1, 7_000, 9_000
		return in
	}
	for name, tc := range map[string]struct {
		in     statelog.ReanchorInputs
		want   statelog.ReanchorCase
		cursor uint64
		refuse string
		// skip is how many generations past the next one the plan opens:
		// the ones an evicted node abandoned.
		skip uint32
	}{
		"a recreated stream still holding its first records": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.FirstSeq, in.LastSeq = 1, 30
				return in
			}(),
			want: statelog.ReanchorRecreated, cursor: 0,
		},
		"a recreated stream already trimmed": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.FirstSeq, in.LastSeq = 42, 60
				return in
			}(),
			want: statelog.ReanchorRecreated, cursor: 41,
		},
		"a recreated stream nobody has written": {
			in: reanchorInputs(), want: statelog.ReanchorRecreated, cursor: 0,
		},
		"rows keyed to no stream at all": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.KeyedTo = time.Time{}
				in.FirstSeq, in.LastSeq = 5, 9
				return in
			}(),
			want: statelog.ReanchorRecreated, cursor: 4,
		},
		"a restored copy ending below the checkpoint": {
			in: restored(), want: statelog.ReanchorRestored, cursor: 7_000,
		},
		"a restored copy the trim has since shortened": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.FirstSeq = 6_500
				return in
			}(),
			want: statelog.ReanchorRestored, cursor: 7_000,
		},
		"the same stream ending exactly at the checkpoint": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq = in.Position
				return in
			}(),
			refuse: "nothing to re-anchor",
		},
		"the same stream past the checkpoint": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq = in.Position + 50
				return in
			}(),
			refuse: "nothing to re-anchor",
		},
		// A RESTORED COPY WRITTEN PAST THE CHECKPOINT no longer ends below
		// it, and holds another record at its sequence: still the restored
		// case, followed from where the log now ends.
		"a restored copy written past the checkpoint in another history": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq, in.Diverged = in.Position+50, true
				return in
			}(),
			want: statelog.ReanchorRestored, cursor: 9_050,
		},
		"a restored copy written exactly to the checkpoint in another history": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq, in.Diverged = in.Position, true
				return in
			}(),
			want: statelog.ReanchorRestored, cursor: 9_000,
		},
		// WHERE EACH NODE FOLLOWS ITS OWN ROWS, from the first record written
		// since the restore, and never past the log's end.
		"a restored log each node follows from its own rows": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq, in.Diverged, in.ClaimsIdentity = in.Position+50, true, false
				in.Start = 8_970
				return in
			}(),
			want: statelog.ReanchorRestored, cursor: 8_969,
		},
		"such a log over rows that name no record": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq, in.ClaimsIdentity, in.Start = in.Position-50, false, in.Position+1
				return in
			}(),
			want: statelog.ReanchorRestored, cursor: 8_950,
		},
		// A REBUILT STREAM holds another record at every sequence, and it is
		// the instant that says so first.
		"a recreated stream is never read as a divergence": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.FirstSeq, in.LastSeq, in.Diverged = 42, 60, true
				return in
			}(),
			want: statelog.ReanchorRecreated, cursor: 41,
		},
		"the same stream continuing in a generation only an evicted node held": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq = in.Position + 50
				in.Abandoned = in.Generation + 1
				return in
			}(),
			want: statelog.ReanchorAbandoned, cursor: 9_000, skip: 1,
		},
		"a restored copy an evicted node had already re-anchored": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.Abandoned = in.Generation + 3
				return in
			}(),
			want: statelog.ReanchorRestored, cursor: 7_000, skip: 3,
		},
		"a recreated stream an evicted node had already re-anchored": {
			in: func() statelog.ReanchorInputs {
				in := reanchorInputs()
				in.FirstSeq, in.LastSeq = 42, 60
				in.Abandoned = in.Generation + 1
				return in
			}(),
			want: statelog.ReanchorRecreated, cursor: 41, skip: 1,
		},
		"an evicted node at this node's own generation abandoned nothing": {
			in: func() statelog.ReanchorInputs {
				in := restored()
				in.LastSeq = in.Position + 50
				in.Abandoned = in.Generation
				return in
			}(),
			refuse: "nothing to re-anchor",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			which, cursor, err := tc.in.Case()
			plan, permitErr := statelog.PermitReanchor(tc.in, confirmed())
			if tc.refuse != "" {
				for _, e := range []error{err, permitErr} {
					if !errors.Is(e, statelog.ErrReanchorRefused) ||
						!strings.Contains(e.Error(), tc.refuse) {
						t.Fatalf("= %v, want a refusal saying %q", e, tc.refuse)
					}
				}
				return
			}
			if err != nil || permitErr != nil {
				t.Fatalf("Case = %v, PermitReanchor = %v, want %s", err, permitErr, tc.want)
			}
			if which != tc.want || cursor != tc.cursor {
				t.Fatalf("Case = %s at %d, want %s at %d", which, cursor, tc.want, tc.cursor)
			}
			if !which.Valid() {
				t.Fatalf("%q is not a valid case", which)
			}
			from := tc.in.Generation
			if tc.want == statelog.ReanchorRecreated && tc.in.ClaimsIdentity {
				from = 0
			}
			var gone *statelog.GoneRecords // what the new log lost before anybody here read it
			if from == 0 && tc.want == statelog.ReanchorRecreated && tc.cursor > 0 {
				gone = &statelog.GoneRecords{From: 1, To: tc.cursor}
			}
			if want := (statelog.ReanchorPlan{
				Generation: tc.in.Generation + 1 + tc.skip, Case: tc.want,
				Cursor: tc.cursor, From: from, Gone: gone,
			}); !reflect.DeepEqual(plan, want) {
				t.Fatalf("PermitReanchor = %+v, want %+v — the plan is the case the "+
					"status names", plan, want)
			}
		})
	}
	for _, bad := range []statelog.ReanchorCase{"", "rebuilt", "Restored"} {
		if bad.Valid() {
			t.Errorf("%q reads as a valid case", bad)
		}
	}
}

// ---- the transition's fakes ------------------------------------------ //

// reanchorLog is a live log as the transition sees it: create-only appends per
// subject, the per-subject probe, a read of one record back by its sequence,
// and a creation instant read on every call.
type reanchorLog struct {
	// THE STREAM AS THE ENGINE HANDS IT OVER: its append frames a record and
	// its reads open one, so what goes in and comes out here is the body.
	// The embedded VerifiedLog states that contract to the type system
	// ([statelog.VerifiedReader]); its own At is shadowed by this fake's,
	// which holds bodies because signing is not what these cases measure.
	statelog.VerifiedLog

	mu      sync.Mutex
	bySeq   map[uint64]reanchorRecord
	last    map[string]uint64 // subject → its last sequence
	ids     map[string]uint64 // message id → the sequence it landed at
	seq     uint64
	appends int
	created []time.Time // one per CreatedAt call; the last one repeats
	reads   int
	order   *[]string
	// lose makes the next append go unanswered, having landed or not.
	lose, loseLanded bool
	// refuse is what the broker answers every append with, nil while it
	// stores them.
	refuse error
	// dedupeFirst is the CLUSTERED broker's order: a message id already in
	// the duplicate window is acknowledged as a duplicate of the record it
	// landed as before any expectation is checked. The solo broker — the
	// default here — checks the expectation first and refuses instead.
	dedupeFirst bool
	// late is how long after its usual instant the broker stores what lands from now on.
	late time.Duration
	// landed runs once after the next append that lands — a caller giving
	// up the moment the record is on the log.
	landed func()
}

// reanchorRecord is one record on the fake log.
type reanchorRecord struct {
	subject string
	body    []byte
	late    time.Duration
}

func newReanchorLog(order *[]string, created ...time.Time) *reanchorLog {
	if len(created) == 0 {
		created = []time.Time{reanchorCreated}
	}
	return &reanchorLog{
		bySeq: map[uint64]reanchorRecord{}, last: map[string]uint64{},
		ids: map[string]uint64{}, created: created, order: order,
	}
}

func (l *reanchorLog) Append(_ context.Context, subject, msgID string, expect *uint64,
	body []byte) (uint64, bool, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	l.appends++
	if l.order != nil {
		*l.order = append(*l.order, "append")
	}
	if l.refuse != nil {
		return 0, false, l.refuse
	}
	if l.lose {
		l.lose = false
		if l.loseLanded {
			l.landLocked(subject, msgID, body)
		}
		return 0, false, errors.New("the broker did not answer")
	}
	if seq, seen := l.ids[msgID]; seen && l.dedupeFirst {
		return seq, true, nil
	}
	if _, held := l.last[subject]; held && expect != nil && *expect == 0 {
		return 0, false, &natsjs.APIError{
			ErrorCode: natsjs.JSErrCodeStreamWrongLastSequence,
			Code:      400, Description: "wrong last sequence",
		}
	}
	seq := l.landLocked(subject, msgID, body)
	if l.landed != nil {
		landed := l.landed
		l.landed = nil
		landed()
	}
	return seq, false, nil
}

// AppendAfter is Append at zero where the log ends at end, and lands nothing elsewhere.
func (l *reanchorLog) AppendAfter(ctx context.Context, subject, msgID string, end uint64, body []byte) (uint64, bool, error) {
	l.mu.Lock()
	moved := l.refuse == nil && !l.lose && l.seq != end
	l.mu.Unlock()
	if moved {
		l.mu.Lock()
		l.appends++
		l.mu.Unlock()
		return 0, false, &natsjs.APIError{ErrorCode: natsjs.JSErrCodeStreamWrongLastSequence, Code: 400,
			Description: "wrong last sequence"}
	}
	first := uint64(0)
	return l.Append(ctx, subject, msgID, &first, body)
}

// landLocked stores one record. The caller holds mu.
func (l *reanchorLog) landLocked(subject, msgID string, body []byte) uint64 {
	l.seq++
	l.bySeq[l.seq] = reanchorRecord{subject: subject, body: body, late: l.late}
	l.last[subject] = l.seq
	l.ids[msgID] = l.seq
	return l.seq
}

// put lands a record as a PEER'S append would, outside the transition.
func (l *reanchorLog) put(subject, msgID string, body []byte) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.landLocked(subject, msgID, body)
}

// forget drops the records at seqs, as a broker that lost them, or a trim, leaves the log.
func (l *reanchorLog) forget(seqs ...uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, seq := range seqs {
		delete(l.bySeq, seq)
	}
}

func (l *reanchorLog) LastSeq(_ context.Context, subject string) (uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq, held := l.last[subject]
	return seq, held, nil
}

// Next is the first record at or after from on a subject filter matches.
func (l *reanchorLog) Next(_ context.Context, filter string, from uint64) (uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for seq := max(from, 1); seq <= l.seq; seq++ {
		if rec, held := l.bySeq[seq]; held && server.SubjectMatchesFilter(rec.subject, filter) {
			return seq, true, nil
		}
	}
	return 0, false, nil
}

// Span is the stream's instant and both ends of what is left of it.
func (l *reanchorLog) Span(context.Context) (created time.Time, first, last uint64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	first = l.seq + 1
	for seq := range l.bySeq {
		first = min(first, seq)
	}
	return l.created[len(l.created)-1], first, l.seq, nil
}

func (l *reanchorLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, held := l.bySeq[seq]
	if !held {
		return "", nil, time.Time{}, false, nil
	}
	return rec.subject, rec.body, reanchorCreated.Add(time.Duration(seq)*time.Second + rec.late), true, nil
}

func (l *reanchorLog) CreatedAt(context.Context) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.order != nil {
		*l.order = append(*l.order, "identity")
	}
	i := min(l.reads, len(l.created)-1)
	l.reads++
	return l.created[i], nil
}

func (l *reanchorLog) records() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.bySeq)
}

// probeGeneration is the probe domain's generation record: its own subject, and a
// body that names the generation.
type probeGeneration struct{ keeps bool }

func (p probeGeneration) GenerationSubject(gen uint32) (statelog.Subject, bool) {
	return statelog.Subject{Kind: "generation", ID: fmt.Sprint(gen)}, p.keeps
}

func (p probeGeneration) GenerationRecord(f statelog.GenerationFacts) (statelog.GenerationRecord, bool, error) {
	if !p.keeps {
		return statelog.GenerationRecord{}, false, nil
	}
	decided, err := json.Marshal(map[string]any{"from": f.Inputs.Through, "evicted": f.Gates.Evicted, "through": f.Gates.Through,
		"since": f.Gates.Since})
	return statelog.GenerationRecord{
		Subject: statelog.Subject{Kind: "generation", ID: fmt.Sprint(f.Generation)},
		OpID:    f.OpID(),
		Payload: []byte(fmt.Sprintf(
			`{"gen":%d,"by":%q,"by_kind":%q,"operator_id":%q,"writer":%q,%s`,
			f.Generation, f.By, f.ByKind, f.OperatorID, f.Writer, decided[1:])),
	}, true, err
}

func (probeGeneration) GenerationDecided(payload []byte) (statelog.Decided, error) {
	var body struct {
		From    []uint32                   `json:"from"`
		Evicted []statelog.CarriedEviction `json:"evicted"`
		Through []uint32                   `json:"through"`
		Since   uint64                     `json:"since"`
	}
	err := json.Unmarshal(payload, &body)
	return statelog.Decided{From: body.From, Gates: statelog.DecidedGates{Evicted: body.Evicted, Through: body.Through,
		Since: body.Since}}, err
}

// reanchorConsumer records where it was moved to, and can refuse.
type reanchorConsumer struct {
	mu     sync.Mutex
	after  []uint64
	fail   error
	order  *[]string
	during func()
	// ctxErr is what the context each reset ran under said about itself.
	ctxErr []error
}

func (c *reanchorConsumer) Reset(ctx context.Context, after uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ctxErr = append(c.ctxErr, ctx.Err())
	if c.order != nil {
		*c.order = append(*c.order, "consumer")
	}
	if c.during != nil {
		c.during()
	}
	if c.fail != nil {
		return c.fail
	}
	c.after = append(c.after, after)
	return nil
}

// reanchorRunner records what the runner was re-keyed to.
type reanchorRunner struct {
	mu      sync.Mutex
	at      []statelog.Position
	created []time.Time
	names   []time.Time
	newest  []time.Time
	openers []statelog.Opener
	order   *[]string
	during  func()
}

func (r *reanchorRunner) Reanchored(cp statelog.Checkpoint) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.order != nil {
		*r.order = append(*r.order, "runner")
	}
	if r.during != nil {
		r.during()
	}
	r.at = append(r.at, cp.At)
	r.created = append(r.created, cp.KeyedTo)
	r.names = append(r.names, cp.StoredAt)
	r.newest = append(r.newest, cp.NewestAt)
	r.openers = append(r.openers, cp.Opener)
	return nil
}

// reanchorFixture is one domain's transition over a real store.
type reanchorFixture struct {
	db       *store.DB
	estate   store.ReplicatedHandle
	log      *reanchorLog
	consumer *reanchorConsumer
	runner   *reanchorRunner
	order    []string
}

func newReanchorFixture(t *testing.T) *reanchorFixture {
	t.Helper()
	f := &reanchorFixture{}
	f.db, f.estate = reanchorStore(t)
	f.log = newReanchorLog(&f.order)
	f.consumer = &reanchorConsumer{order: &f.order}
	f.runner = &reanchorRunner{order: &f.order}
	return f
}

func (f *reanchorFixture) deps(domain statelog.Domain) statelog.ReanchorDeps {
	return statelog.ReanchorDeps{
		Domain: domain, Spec: specOf(domain), Stream: f.log, Record: probeGeneration{keeps: true},
		Consumer: f.consumer, Runner: f.runner, DB: f.estate,
		By: "ops-1", ByKind: iam.ActorHuman, OperatorID: "session:ops-1", NodeID: "node-a",
	}
}

// reanchorStore is a node with a replicated estate and no cursor yet.
func reanchorStore(t *testing.T) (*store.DB, store.ReplicatedHandle) {
	t.Helper()
	db, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	return db, estate
}

// seedCursor writes a domain's committed checkpoint, which is what a node that
// has been running holds.
func seedCursor(t *testing.T, db store.ReplicatedHandle, stream string, at statelog.Position,
	created time.Time) {

	t.Helper()
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, ?, ?, ?, ?, '[]')
			ON CONFLICT (stream) DO UPDATE SET
				generation = excluded.generation, seq = excluded.seq,
				stream_created_at = excluded.stream_created_at`,
			stream, at.Generation, at.Seq, store.EncodeTime(created),
			store.EncodeTime(created))
		return err
	}); err != nil {
		t.Fatalf("seed %s's cursor: %v", stream, err)
	}
}

// cursorOf reads a stream's committed checkpoint back, whole.
func cursorOf(t *testing.T, db store.ReplicatedHandle, stream string) (statelog.Position, time.Time) {
	t.Helper()
	at, created, found, err := statelog.CursorFor(t.Context(), db, stream)
	if err != nil {
		t.Fatalf("read %s's cursor: %v", stream, err)
	}
	if !found {
		t.Fatalf("%s has no cursor", stream)
	}
	return at, created
}

// secondProbeDomain is a second domain on its own log, for the one case a
// single registered domain cannot show: which of several streams a reanchor
// moves.
type secondProbeDomain struct{ probeDomain }

const (
	secondProbeStream = "CREWLET_SECOND_PROBE_LOG"
	secondProbePrefix = "crewlet.secondprobe.log"
)

func (secondProbeDomain) Name() string { return "second_probe" }

func (secondProbeDomain) Stream() statelog.StreamSpec {
	s := probeDomain{}.Stream()
	s.Name, s.SubjectPrefix = secondProbeStream, secondProbePrefix
	s.Subjects = []string{secondProbePrefix + ".>"}
	return s
}

// ---- the cases ------------------------------------------------------- //

// A GENERATION RECORD NAMES ITS OPERATOR WHOLE: who, what kind of party, and
// the credential they acted through, the three columns every other write
// carries.
//
// Mutation: drop ByKind or OperatorID from the facts Reanchor builds and this
// fails.
func TestAGenerationRecordCarriesItsOperatorWhole(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), reanchorInputs(),
		confirmed())
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	seq, found, err := f.log.LastSeq(t.Context(),
		probePrefix+".generation."+fmt.Sprint(plan.Generation))
	if err != nil || !found {
		t.Fatalf("the generation record is not on the log: found %v, %v", found, err)
	}
	_, body, _, _, err := f.log.At(t.Context(), seq)
	if err != nil {
		t.Fatalf("read the generation record: %v", err)
	}
	var got struct {
		By         string `json:"by"`
		ByKind     string `json:"by_kind"`
		OperatorID string `json:"operator_id"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode the generation record %s: %v", body, err)
	}
	if got.By != "ops-1" || got.ByKind != "human" || got.OperatorID != "session:ops-1" {
		t.Fatalf("the generation record names %+v, want ops-1, human, "+
			"session:ops-1", got)
	}
}

// A REANCHOR ACCOUNTS FOR WHAT THE TRIM REMOVED of a log each node follows for itself: the
// operator accepted going on without it, and rows older than it would read as another
// history's again.
//
// Mutation: name the checkpoint's own record alone, and neither the row nor the runner
// knows of it.
func TestAReanchorAccountsForTheNewestRecordRemoved(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	in := reanchorInputs()
	in.FirstSeq, in.Lacks, in.RemovedAt = 42, true, reanchorCreated.Add(time.Hour)
	guard := confirmed()
	guard.Force = true
	deps := f.deps(anonymousProbe{})
	deps.Record = probeGeneration{} // such a log keeps no record of its generations
	if _, err := statelog.Reanchor(t.Context(), deps, in, guard); err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	cp, _, err := statelog.CheckpointOf(t.Context(), f.estate, probeStream)
	if err != nil || !statelog.SameRecord(cp.NewestAt, in.RemovedAt) {
		t.Errorf("the row accounts for records up to %s (%v), want %s", cp.NewestAt, err, in.RemovedAt)
	}
	if len(f.runner.newest) != 1 || !statelog.SameRecord(f.runner.newest[0], in.RemovedAt) {
		t.Errorf("the runner accounts for records up to %v, want %s", f.runner.newest, in.RemovedAt)
	}
}

// A REANCHOR MOVES THE ONE DOMAIN IT NAMED, and every other domain's
// checkpoint stays exactly where it was: keyed to another stream's instant and
// positioned in its sequence space, another domain's next boot would find its
// own stream "recreated" and stop its applier. Two domains on two streams,
// because one domain hides exactly that.
func TestAReanchorMovesOnlyTheDomainItNamed(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	if err := f.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), probeDDL)
		return err
	}); err != nil {
		t.Fatalf("create the probe tables: %v", err)
	}
	secondCreated := time.Date(2023, 10, 2, 8, 30, 0, 250_000_000, time.UTC)
	secondAt := statelog.Position{Stream: secondProbeStream, Generation: 1, Seq: 5_000}
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	seedCursor(t, f.estate, secondProbeStream, secondAt, secondCreated)

	in := reanchorInputs()
	in.FirstSeq = 42
	plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed())
	gen := plan.Generation
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	if gen != 2 {
		t.Fatalf("reanchored to generation %d, want 2", gen)
	}

	// THE NAMED DOMAIN: the next generation, one below the live stream's
	// first surviving sequence, keyed to the live instant.
	at, created := cursorOf(t, f.estate, probeStream)
	if want := (statelog.Position{Stream: probeStream, Generation: 2, Seq: 41}); at != want {
		t.Fatalf("the re-anchored checkpoint is %s, want %s", at, want)
	}
	if statelog.IdentityOf(created, reanchorCreated, true) != statelog.StreamSame {
		t.Fatalf("the re-anchored checkpoint is keyed to %s, want the live %s — "+
			"the next boot would find this domain recreated again", created, reanchorCreated)
	}

	// THE OTHER DOMAIN: its generation, its sequence and its instant, untouched.
	other, otherCreated := cursorOf(t, f.estate, secondProbeStream)
	if other != secondAt {
		t.Fatalf("the other domain's checkpoint moved to %s, want %s — a reanchor "+
			"of one stream positioned another in its sequence space", other, secondAt)
	}
	if !otherCreated.Equal(secondCreated.Truncate(time.Microsecond)) {
		t.Fatalf("the other domain's checkpoint is keyed to %s, want its own %s",
			otherCreated, secondCreated)
	}
	if state := statelog.IdentityOf(otherCreated, secondCreated, true); state != statelog.StreamSame {
		t.Fatalf("the other domain's own stream now reads as %s against its "+
			"checkpoint — its next boot would stop its applier", state)
	}

	// AND ITS APPLIER RUNS: a runner built over the other domain's own live
	// instant loads the untouched checkpoint and does not stop.
	secondFetch := newProbeFetch()
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: secondProbeDomain{}, Spec: specOf(secondProbeDomain{}),
		Verifier: testVerifier(t, secondProbeDomain{}), Applier: newProbeApplier(),
		Fetch: secondFetch, Log: secondFetch, Node: f.db, DB: f.estate,
		Checkpoint:      statelog.Position{Generation: 1},
		StreamCreatedAt: secondCreated,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	errs := make(chan error, 1)
	go func() { errs <- runner.Run(ctx) }()
	for runner.Committed() != secondAt && runner.Stopped() == nil && ctx.Err() == nil {
		time.Sleep(2 * time.Millisecond)
	}
	// AND GOES ON RUNNING across two more fetches it has answered and
	// handled: a sleep would watch nothing if no fetch happened during it.
	if runner.Stopped() == nil {
		secondFetch.awaitAnswered(t, 2, "two fetches past the other domain's checkpoint")
	}
	cancel()
	<-errs
	if err := runner.Stopped(); err != nil {
		t.Fatalf("the other domain's applier stopped after a reanchor it was not "+
			"part of: %v", err)
	}
	if err := runner.StreamIdentity(); err != nil {
		t.Fatalf("the other domain's writes would refuse after a reanchor it was "+
			"not part of: %v", err)
	}
	if got := runner.Committed(); got != secondAt {
		t.Fatalf("the other domain's applier stands at %s, want %s", got, secondAt)
	}
}

// A RESTORED LOG IS RE-ANCHORED AT ITS END: the consumer, the checkpoint and
// the runner all go to the last sequence the copy holds, and the completion
// line names the case.
//
// The rows already hold every record the copy kept, so nothing below its end
// is applied again — and the generation record, appended after the end was
// read, is the first thing the resumed applier reads.
func TestARestoredLogIsReanchoredAtItsEnd(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, reanchorCreated)
	deps := f.deps(probeDomain{})
	deps.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.FirstSeq, in.LastSeq = 1, 7_000
	// THE RESTORED COPY'S LAST RECORD, at the sequence the new checkpoint
	// goes to — one below the generation record the append puts after it —
	// and one these rows applied, as they did every record the copy kept.
	f.log.seq = 6_999
	f.log.put("probe.object.last", "op-last", probeBody(t, 7_000, "op-last"))
	holdRecord(t, f.estate, 7_000, "op-last")

	plan, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	want := statelog.Position{Stream: probeStream, Generation: 2, Seq: 7_000}
	if plan.Case != statelog.ReanchorRestored || plan.Cursor != want.Seq {
		t.Fatalf("the plan is %+v, want the restored case at %d", plan, want.Seq)
	}
	// THE NEW CHECKPOINT NAMES THE LOG'S OWN RECORD there — in the row and
	// in the runner — so what the applier verifies the log against from here
	// on is the history it now follows, not the one the rows were derived
	// from.
	_, _, named, _, _ := f.log.At(t.Context(), want.Seq)
	cp, _, err := statelog.CheckpointOf(t.Context(), f.estate, probeStream)
	if err != nil {
		t.Fatalf("read the checkpoint: %v", err)
	}
	if named.IsZero() || !cp.StoredAt.Equal(named.Truncate(time.Microsecond)) {
		t.Fatalf("the reanchored checkpoint names %s, want the log's record at "+
			"%d, stored at %s", cp.StoredAt, want.Seq, named)
	}
	// AND THE RUNNER IS TOLD IT IN THE STORE'S ENCODING, as a commit and a
	// restart hand it over, so its stance says the instant in one shape
	// whichever set it last.
	if applied := statelog.AppliedInstant(named); len(f.runner.names) != 1 ||
		!f.runner.names[0].Equal(applied) || f.runner.names[0].Location() != time.UTC {
		t.Fatalf("the runner was told its checkpoint names %v, want %s",
			f.runner.names, applied)
	}
	if at, created := cursorOf(t, f.estate, probeStream); at != want ||
		statelog.IdentityOf(created, reanchorCreated, true) != statelog.StreamSame {
		t.Fatalf("the checkpoint is %s keyed to %s, want %s keyed to the same "+
			"stream — one below the first record would replay the whole copy", at,
			created, want)
	}
	if len(f.consumer.after) != 1 || f.consumer.after[0] != want.Seq {
		t.Fatalf("the consumer was moved to %v, want [%d]", f.consumer.after, want.Seq)
	}
	if len(f.runner.at) != 1 || f.runner.at[0] != want {
		t.Fatalf("the runner was re-keyed to %v, want %s", f.runner.at, want)
	}
	for _, event := range []string{"statelog_reanchor_started", "statelog_reanchored"} {
		lines := logRecords(t, buf.Bytes(), event)
		if len(lines) != 1 || lines[0]["case"] != string(statelog.ReanchorRestored) {
			t.Fatalf("%s = %v, want one line naming the restored case", event, lines)
		}
	}
	done := logRecords(t, buf.Bytes(), "statelog_reanchored")
	if detail, _ := done[0]["detail"].(string); !strings.Contains(detail, "restored") ||
		!strings.Contains(detail, "replays none") {
		t.Errorf("statelog_reanchored does not say the copy was replayed from its "+
			"end: %q", detail)
	}
}

// THE STEPS RUN IN THE ORDER THE CRASH MATRIX ASSUMES.
//
// The record goes out before anything is committed, so a crash after it is
// repaired by re-running; the instant is read again AFTER it, so the record's
// stream is established rather than hoped for; the consumer moves before the
// checkpoint, so a consumer that cannot be moved leaves nothing committed; and
// the runner is re-keyed only to a checkpoint that has committed.
func TestTheReanchorsStepsRunInTheOrderItsCrashMatrixAssumes(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	generationNow := func() uint32 {
		at, _ := cursorOf(t, f.estate, probeStream)
		return at.Generation
	}
	f.consumer.during = func() {
		if got := generationNow(); got != 1 {
			t.Errorf("the consumer was moved after the checkpoint (generation %d) — "+
				"a consumer that then failed to move would leave a committed "+
				"checkpoint over a consumer at the old stream's position", got)
		}
	}
	f.runner.during = func() {
		if got := generationNow(); got != 2 {
			t.Errorf("the runner was re-keyed with the checkpoint at generation %d, "+
				"want the committed 2", got)
		}
	}
	if _, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}),
		reanchorInputs(), confirmed()); err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	want := []string{"append", "identity", "consumer", "runner"}
	if strings.Join(f.order, ",") != strings.Join(want, ",") {
		t.Fatalf("the steps ran as %v, want %v — the order IS the crash matrix",
			f.order, want)
	}
	if len(f.consumer.after) != 1 || f.consumer.after[0] != 0 {
		t.Fatalf("the consumer was moved to %v, want [0] — one below a fresh "+
			"stream's first sequence", f.consumer.after)
	}
	if len(f.runner.created) != 1 || !f.runner.created[0].Equal(reanchorCreated) {
		t.Fatalf("the runner was re-keyed to %v, want the confirmed %s",
			f.runner.created, reanchorCreated)
	}
}

// A GENERATION RECORD THE BROKER REFUSES IS TOLD WITH ITS OWN REMEDY.
//
// A full log is cleared by raising its ceiling and re-running; a record too
// large and any other refusal are not cleared by re-running at all. Mutation:
// fold the arms into one sentence and every row fails.
func TestARefusedGenerationRecordIsToldWithItsRemedy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse error
		want   []string
		never  string
	}{
		{"a full log", &natsjs.APIError{ErrorCode: 10077, Code: 503,
			Description: "maximum bytes exceeded"},
			[]string{"at its ceiling", "`crewlet fleet set`", "re-run the reanchor"},
			"won't change"},
		{"a record too large", &natsjs.APIError{ErrorCode: 10054, Code: 400,
			Description: "message size exceeds maximum allowed"},
			[]string{"larger than", "re-running the reanchor won't change that"},
			"fleet set"},
		{"any other refusal", &natsjs.APIError{ErrorCode: 10999, Code: 400,
			Description: "something the server named"},
			[]string{"refused to store", "re-running the reanchor won't change that"},
			"fleet set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			f.log.refuse = tc.refuse
			_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}),
				reanchorInputs(), confirmed())
			said, told := statelog.Tell(err)
			if !told {
				t.Fatalf("the refusal tells the operator nothing: %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(said, want) {
					t.Errorf("%q doesn't say %q", said, want)
				}
			}
			if strings.Contains(said, tc.never) {
				t.Errorf("%q says %q, which is another refusal's remedy", said, tc.never)
			}
		})
	}
}

// A CONSUMER THAT CANNOT BE MOVED LEAVES NOTHING COMMITTED.
//
// The broker will not move a consumer's start on its own, and one left at the
// old checkpoint on a rebuilt stream starts past every record the applier then
// waits for. Committed over it, the domain would resume into a hole.
func TestAReanchorWhoseConsumerCannotMoveCommitsNothing(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	before := statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}
	seedCursor(t, f.estate, probeStream, before, keyedCreated)
	f.consumer.fail = errors.New("the metadata group did not answer")

	_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), reanchorInputs(), confirmed())
	if err == nil || !strings.Contains(err.Error(), "re-running") {
		t.Fatalf("Reanchor = %v, want a failure saying a re-run repeats it", err)
	}
	if at, created := cursorOf(t, f.estate, probeStream); at != before ||
		statelog.IdentityOf(created, keyedCreated, true) != statelog.StreamSame {
		t.Fatalf("the checkpoint moved to %s keyed to %s over a consumer that was "+
			"never moved", at, created)
	}
	if len(f.runner.at) != 0 {
		t.Fatalf("the runner was re-keyed to %v by a transition that committed nothing",
			f.runner.at)
	}
}

// A STREAM REBUILT AGAIN WHILE THE REANCHOR RAN COMMITS NOTHING, and the
// refusal names the instant to confirm instead.
func TestAStreamRebuiltAgainDuringAReanchorCommitsNothing(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	before := statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}
	seedCursor(t, f.estate, probeStream, before, keyedCreated)
	again := reanchorCreated.Add(time.Minute)
	f.log = newReanchorLog(&f.order, again)

	_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), reanchorInputs(), confirmed())
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Fatalf("Reanchor = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), statelog.ConfirmationOf(again)) {
		t.Fatalf("the refusal does not name the instant to confirm now: %v", err)
	}
	if at, _ := cursorOf(t, f.estate, probeStream); at != before {
		t.Fatalf("the checkpoint moved to %s, keyed to a stream the broker no "+
			"longer serves", at)
	}
	if len(f.consumer.after) != 0 || len(f.runner.at) != 0 {
		t.Fatalf("the consumer (%v) or the runner (%v) moved for a transition that "+
			"committed nothing", f.consumer.after, f.runner.at)
	}
}

// A REANCHOR INTERRUPTED AFTER ITS RECORD IS FINISHED BY RE-RUNNING IT.
//
// The re-run derives the SAME generation — nothing committed moved the
// checkpoint it derives from — races its own earlier record at an expectation
// of zero, is refused, finds the record there and carries on. One record on
// the subject, one transition.
func TestAReanchorInterruptedAfterItsRecordIsFinishedByRerunningIt(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	f.consumer.fail = errors.New("the process died here")
	if _, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}),
		reanchorInputs(), confirmed()); err == nil {
		t.Fatal("the interrupted attempt reported success")
	}
	if f.log.records() != 1 {
		t.Fatalf("the interrupted attempt left %d record(s), want its one", f.log.records())
	}

	f.consumer.fail = nil
	plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), reanchorInputs(), confirmed())
	gen := plan.Generation
	if err != nil {
		t.Fatalf("the re-run failed: %v — a record already on the subject is the "+
			"re-run racing itself, which first-writer-wins exists to settle", err)
	}
	if gen != 2 {
		t.Fatalf("the re-run moved to generation %d, want the same 2", gen)
	}
	if f.log.records() != 1 || f.log.appends != 2 {
		t.Fatalf("%d record(s) after %d append(s), want one record from two "+
			"attempts", f.log.records(), f.log.appends)
	}
	if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != 2 {
		t.Fatalf("the checkpoint is at %s after the re-run", at)
	}

	// AND AN APPEND NOBODY ANSWERED IS RESOLVED BY ASKING THE SUBJECT: one
	// that did not land fails the attempt rather than committing a
	// transition whose record nobody can find.
	g := newReanchorFixture(t)
	seedCursor(t, g.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	g.log.lose = true
	if _, err := statelog.Reanchor(t.Context(), g.deps(probeDomain{}),
		reanchorInputs(), confirmed()); err == nil || !strings.Contains(err.Error(), "nothing landed") {
		t.Fatalf("an unanswered append that never landed = %v, want a failure "+
			"saying nothing landed", err)
	}
	if at, _ := cursorOf(t, g.estate, probeStream); at.Generation != 1 {
		t.Fatalf("the checkpoint moved to %s with no record behind it", at)
	}
	h := newReanchorFixture(t)
	seedCursor(t, h.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	h.log.lose, h.log.loseLanded = true, true
	if _, err := statelog.Reanchor(t.Context(), h.deps(probeDomain{}),
		reanchorInputs(), confirmed()); err != nil {
		t.Fatalf("an unanswered append that DID land failed the transition: %v", err)
	}
}

// AN EVICTED NODE CANNOT REANCHOR: the record it would append is dropped by
// every applier, and so is everything it writes after.
func TestAnEvictedNodeCannotReanchor(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	deps := f.deps(probeDomain{})
	deps.Evicted = func(context.Context) (bool, error) { return true, nil }
	_, err := statelog.Reanchor(t.Context(), deps, reanchorInputs(), confirmed())
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Fatalf("Reanchor on an evicted node = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "readmits") {
		t.Errorf("the refusal does not name the readmission: %v", err)
	}
	if f.log.appends != 0 {
		t.Fatalf("an evicted node appended %d record(s)", f.log.appends)
	}
}

// A DOMAIN THAT KEEPS NO GENERATION RECORD STILL MOVES: the usage log declares
// none, and is recovered by the same checkpoint move once recreated.
func TestADomainKeepingNoGenerationRecordStillMoves(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	deps := f.deps(probeDomain{})
	deps.Record = probeGeneration{keeps: false}
	plan, err := statelog.Reanchor(t.Context(), deps, reanchorInputs(), confirmed())
	gen := plan.Generation
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	if f.log.appends != 0 {
		t.Fatalf("a domain keeping no record appended %d", f.log.appends)
	}
	if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != gen {
		t.Fatalf("the checkpoint is at %s, want generation %d", at, gen)
	}
}

// A REANCHOR IS REPORTED ONCE, AND THE COMPLETION NAMES WHAT IT DISCARDED —
// and which ONE domain and stream it moved.
//
// `prev_last_seq_seen` is the high-water mark of the history the reanchor
// walked away from, which is the one fact nothing after it can reconstruct.
func TestAReanchorIsReportedOnceNamingWhatItDiscarded(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	f := newReanchorFixture(t)
	deps := f.deps(probeDomain{})
	deps.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	in := reanchorInputs()
	in.Highest = 9_000

	if _, err := statelog.Reanchor(t.Context(), deps, in, confirmed()); err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	started := logRecords(t, buf.Bytes(), "statelog_reanchor_started")
	if len(started) != 1 {
		t.Fatalf("%d statelog_reanchor_started lines, want one", len(started))
	}
	done := logRecords(t, buf.Bytes(), "statelog_reanchored")
	if len(done) != 1 {
		t.Fatalf("%d statelog_reanchored lines, want one: %s", len(done), buf.String())
	}
	for key, want := range map[string]any{
		"domain":             probeDomain{}.Name(),
		"generation":         float64(2),
		"cursor":             float64(0),
		"prev_last_seq_seen": float64(9_000),
		"stream":             probeStream,
		"case":               string(statelog.ReanchorRecreated),
	} {
		if done[0][key] != want {
			t.Errorf("statelog_reanchored %s = %v, want %v", key, done[0][key], want)
		}
	}
	if _, listed := done[0]["streams"]; listed {
		t.Errorf("statelog_reanchored still lists `streams` — a reanchor moves one "+
			"stream, and a list reads as though it moved several: %v", done[0])
	}
	domain := probeDomain{}.Name()
	if started[0]["stream"] != probeStream || started[0]["domain"] != domain {
		t.Errorf("statelog_reanchor_started names %v/%v, want %s/%s",
			started[0]["domain"], started[0]["stream"], domain, probeStream)
	}
	detail, _ := done[0]["detail"].(string)
	for _, want := range []string{"not recovered", "no other domain", "without a restart"} {
		if !strings.Contains(detail, want) {
			t.Errorf("statelog_reanchored does not say %q: %q", want, detail)
		}
	}
}

// AN ANCHOR BELOW THE NEW GENERATION WRITES AT AN EXPECTATION OF ZERO.
//
// This is why a reanchor rewrites no object's version and no anchor: an anchor
// from before the transition is "no anchor at this generation" to the
// publisher, which asks the broker and publishes at zero against a subject the
// adopted stream has never held.
func TestAnAnchorBelowTheNewGenerationWritesAtZero(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	subject := statelog.Subject{Kind: "task", ID: "left-behind"}
	h.rows.stage(subject, statelog.Position{
		Stream: probeStream, Generation: 1, Seq: 500,
	})
	h.gen.Store(2)

	if _, err := h.write(subject, "op-after-reanchor", "hello"); err != nil {
		t.Fatalf("a write on a row from before the reanchor failed: %v", err)
	}
	expects := h.appends.expectations()
	if len(expects) != 1 {
		t.Fatalf("the write took %d append(s), want one", len(expects))
	}
	if expects[0] == nil {
		t.Fatal("an arbitrated write formed no expectation at all")
	}
	if *expects[0] != 0 {
		t.Fatalf("the write formed an expectation of %d against a subject the "+
			"new stream has never held: an anchor below the current generation "+
			"names a sequence in a dead number space, and publishing at it is "+
			"refused for ever", *expects[0])
	}
}

// A WRITE AFTER A RESTORED LOG'S REANCHOR ARBITRATES ON THE RECORD ITS ROWS
// ALREADY HOLD.
//
// The restored case puts the new generation's checkpoint at the log's END, so
// the subject's anchor is still the one from the generation before, and the
// checkpoint covers it. Read by the publisher as "a peer wrote this and I have
// not applied it", the wait returns at once, the fresh snapshot reads the same anchor, and every
// write to an object the copy kept spends its rounds on a conflict nobody
// causes.
func TestAWriteAfterARestoredReanchorArbitratesOnTheRecordItsRowsHold(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	subject := probeSubject("kept")

	// THE RESTORED COPY: the subject's own record, and another object's
	// after it, so the log ends past the subject.
	kept, _, err := h.log.Append(t.Context(), probePrefix+".object.kept", "op-old",
		nil, signedByPeer(t, h, probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-b"}, probeSubject("kept"), statelog.ScopeSet{Paths: []string{"object.kept"}},
			"op-old", "old")))
	if err != nil {
		t.Fatalf("the copy's record for the subject: %v", err)
	}
	end, _, err := h.log.Append(t.Context(), probePrefix+".object.other", "op-other",
		nil, signedByPeer(t, h, probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-b"}, probeSubject("other"), statelog.ScopeSet{Paths: []string{"object.other"}},
			"op-other", "other")))
	if err != nil {
		t.Fatalf("the copy's later record: %v", err)
	}

	// THE REANCHOR: generation 2, its checkpoint at the log's end, and the
	// row's anchor left where the generation before put it.
	h.gen.Store(2)
	h.applier.advance(statelog.Position{Stream: probeStream, Generation: 2, Seq: end})
	h.rows.pin(subject, statelog.Position{Stream: probeStream, Generation: 1, Seq: kept})

	res, err := h.write(subject, "op-after-restore", "new")
	if err != nil {
		t.Fatalf("a write to an object the restored copy kept = %v — the rows hold "+
			"its last record, so it is the expectation, not a position to wait for", err)
	}
	if res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	expects := h.appends.expectations()
	if len(expects) != 1 || expects[0] == nil || *expects[0] != kept {
		t.Fatalf("the write appended with expectations %v, want one at %d — the "+
			"subject's last record, which the checkpoint covers", derefAll(expects), kept)
	}
	if got := h.rows.snapshots(); got != 1 {
		t.Fatalf("the write took %d snapshots, want one: nothing was behind", got)
	}
}

// A RECORD THE SNAPSHOT'S CHECKPOINT DOES NOT COVER IS WAITED FOR, never
// taken as the expectation — whatever the generation of the anchor below it.
//
// The rule above is sound only because the rows the decision read hold the
// record it expects against. A subject whose last record is past the snapshot's
// checkpoint, or a checkpoint in another generation's number space, is a
// record those rows have not seen: expecting it would publish a decision
// taken without it, and the broker would accept it.
func TestARecordTheCheckpointDoesNotCoverIsWaitedFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// committed is where this node's checkpoint stands when the write
		// takes its first snapshot, given the peer's record at seq.
		committed func(seq uint64) statelog.Position
	}{
		"a peer's record past the checkpoint": {
			committed: func(seq uint64) statelog.Position {
				return statelog.Position{Stream: probeStream, Generation: 2, Seq: seq - 1}
			},
		},
		"a checkpoint still in the generation before": {
			committed: func(seq uint64) statelog.Position {
				return statelog.Position{Stream: probeStream, Generation: 1, Seq: seq + 10}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			subject := probeSubject("a")
			peer, _, err := h.log.Append(t.Context(), probePrefix+".object.a", "peer-op",
				nil, signedByPeer(t, h, probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-b"}, probeSubject("a"), statelog.ScopeSet{Paths: []string{"object.a"}}, "peer-op", "peer")))
			if err != nil {
				t.Fatalf("the peer's write: %v", err)
			}
			h.gen.Store(2)
			h.applier.advance(tc.committed(peer))
			h.rows.stage(subject, statelog.Position{Stream: probeStream, Generation: 1, Seq: 500})

			if _, err := h.write(subject, "op-1", "mine"); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := h.rows.snapshots(); got != 2 {
				t.Fatalf("the write took %d snapshot(s), want two — it must wait for "+
					"the peer's record at %d and decide again, because the first "+
					"snapshot's rows had not seen it", got, peer)
			}
		})
	}
}

// runOnce runs a runner's loop to its end and answers why it ended, with a
// budget that is its own verdict: a loop still running when it expires is one
// that did not stop.
//
// SYNCHRONOUS, rather than [applyHarness.run]'s poll of Stopped, because a
// re-run resets that field only once its goroutine is scheduled — a poll can
// read the PREVIOUS run's stop and report a re-run that never stopped as one
// that did.
func runOnce(t *testing.T, runner *statelog.Runner) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := runner.Run(ctx)
	if ctx.Err() != nil {
		t.Fatalf("the loop was still running after 3s (then %v) — it did not stop", err)
	}
	return err
}

// derefAll renders a list of expectations for a failure message.
func derefAll(expects []*uint64) []string {
	out := make([]string, len(expects))
	for i, e := range expects {
		if e == nil {
			out[i] = "none"
			continue
		}
		out[i] = fmt.Sprint(*e)
	}
	return out
}

// A RE-ANCHORED RUNNER FOLLOWS THE ADOPTED STREAM, WITH NO RESTART.
//
// The reanchor re-keys THE runner every subsystem on the node holds and starts
// its loop again: it loads the committed checkpoint and applies the adopted
// stream from its head in the new generation, not the one it just left.
//
// TWO WAYS TO MEET A REBUILT STREAM: a runner built at a boot AFTER the rebuild
// already carries the live instant, while one running when a live reading
// found the rebuild carries the instant it was built with, which the re-key
// has to replace or its next run compares the new checkpoint against the old
// stream and stops again.
func TestAReanchoredRunnerFollowsTheAdoptedStream(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 123_456_789, time.UTC)
	rebuilt := born.Add(time.Hour)
	for name, meet := range map[string]func(t *testing.T, h *applyHarness){
		"rebuilt between two boots": func(t *testing.T, h *applyHarness) {
			h.rebuild(probeDomain{}, rebuilt)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := h.runner.Run(ctx); !errors.Is(err, statelog.ErrStreamRecreated) {
				t.Fatalf("Run on the rebuilt stream = %v, want the recreation stop", err)
			}
		},
		"rebuilt under the running loop": func(t *testing.T, h *applyHarness) {
			if h.runner.ObserveStream(rebuilt) == nil {
				t.Fatal("a live reading of the rebuilt stream established nothing")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newApplyHarness(t, probeDomain{})
			h.rebuild(probeDomain{}, born)
			h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
			h.fetch.offer(2, env(2, "edit", "b", "op-2", nil))
			if err := h.run(2); err != nil {
				t.Fatalf("run: %v", err)
			}
			meet(t, h)
			reanchorTheRunner(t, h, born, rebuilt)
		})
	}
}

// reanchorTheRunner re-anchors the harness's runner onto the stream rebuilt at
// rebuilt, and asserts the loop follows it.
func reanchorTheRunner(t *testing.T, h *applyHarness, born, rebuilt time.Time) {
	t.Helper()
	old := h.runner.Committed()
	stance := h.runner.Stance()
	if !errors.Is(h.runner.StreamIdentity(), statelog.ErrStreamRecreated) {
		t.Fatalf("before the reanchor the identity is %v, want the rebuild",
			h.runner.StreamIdentity())
	}
	// THE ROWS ARE STILL THE LOST STREAM'S, whichever way the rebuild was met
	// and whichever instant the runner carries as its own — and that is the
	// instant a position published to the fleet has to name, or a peer
	// compares this node's sequences with the new stream's.
	if got := h.runner.KeyedTo(); statelog.IdentityOf(born, got, true) != statelog.StreamSame {
		t.Fatalf("before the reanchor the rows read as keyed to %s, want the lost "+
			"stream's %s", got, born)
	}

	// THE REANCHOR, through the real runner.
	var order []string
	in := reanchorInputs()
	in.StreamCreatedAt, in.KeyedTo, in.Generation, in.Position, in.Highest =
		rebuilt, born, old.Generation, old.Seq, old.Seq
	plan, err := statelog.Reanchor(t.Context(), statelog.ReanchorDeps{
		Domain: probeDomain{}, Spec: specOf(probeDomain{}), Stream: newReanchorLog(&order, rebuilt),
		Record: probeGeneration{keeps: true}, Consumer: &reanchorConsumer{},
		Runner: h.runner, DB: h.estate, NodeID: "node-a",
	}, in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(rebuilt)})
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	gen := plan.Generation
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("the re-anchored runner still refuses its writes: %v", err)
	}
	if got := h.runner.Committed(); got.Generation != gen || got.Seq != 0 {
		t.Fatalf("the re-anchored runner stands at %s, want generation %d "+
			"sequence 0", got, gen)
	}
	if !h.runner.StreamCreatedAt().Equal(rebuilt) || !h.runner.KeyedTo().Equal(rebuilt) {
		t.Fatalf("the runner is keyed to %s (rows %s), want the adopted %s",
			h.runner.StreamCreatedAt(), h.runner.KeyedTo(), rebuilt)
	}

	// A READING OF THE END TAKEN AGAINST THE OLD CHECKPOINT says nothing
	// about the new one: the heartbeat that read the runner before the
	// reanchor and the log after it must not refuse the adopted stream.
	if established, _ := h.runner.ObserveEnd(stance, 0); established {
		t.Fatal("a reading paired with the pre-reanchor checkpoint established " +
			"a verdict, which would refuse every write until the adopted log " +
			"reached a sequence the node will never stand at again")
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("after a pre-reanchor reading the identity is %v", err)
	}

	// THE LOOP RESUMES on the adopted stream, from its head, in the new
	// generation — the same runner, with no rebuild.
	// Its first record is the one the reanchor appended, by the instant that log gives it,
	// and the next one's writer started on that log with no rows, in no generation.
	opened, next := env(1, "edit", "c", "op-3", nil), env(2, "edit", "d", "op-4", nil)
	opened.Gen, next.Gen = gen, 0
	h.fetch.offerStored(1, reanchorCreated.Add(time.Second), opened)
	h.fetch.offer(2, next)
	if err := h.run(2); err != nil {
		t.Fatalf("the re-anchored loop: %v", err)
	}
	if err := h.runner.Stopped(); err != nil {
		t.Fatalf("the re-anchored loop stopped: %v", err)
	}
	var adopted []statelog.Position
	for _, at := range h.applier.seen() {
		if at.Generation > old.Generation || at.Seq > old.Seq {
			adopted = append(adopted, at)
		}
	}
	if len(adopted) != 2 {
		t.Fatalf("applied %v from the adopted stream, want its two records", adopted)
	}
	for _, at := range adopted {
		if at.Generation != gen {
			t.Fatalf("an adopted record applied at %s, want generation %d — in the "+
				"old generation it sorts below every row it should supersede", at, gen)
		}
	}
	if at, created := cursorOf(t, h.estate, probeStream); at.Generation != gen || at.Seq != 2 ||
		statelog.IdentityOf(created, rebuilt, true) != statelog.StreamSame {
		t.Fatalf("the committed checkpoint is %s keyed to %s, want generation %d "+
			"sequence 2 on the adopted stream", at, created, gen)
	}
}

// anonymousProbe is the probe domain claiming no identity, which is what the
// usage log is: its nodes re-anchor their own copies one at a time.
type anonymousProbe struct{ probeDomain }

func (anonymousProbe) ClaimsIdentity() bool { return false }

// A PEER THAT RE-ANCHORED THE LOG PAST THIS NODE'S GENERATION IS ESTABLISHED
// FROM THE FLEET'S NUMBER, and refuses the domain's reads and writes.
//
// A generation moves only by a reanchor, so a peer at a later one holds the
// rows the log now continues from, and a node left behind whose own readings
// see nothing wrong (below a restored broker's end, or past it once something
// wrote beyond its checkpoint) would go on serving and arbitrating from rows
// the fleet has left. Never for a domain claiming no identity, where a peer
// ahead is a per-node recovery in progress.
func TestAPeerReanchoringPastThisNodeIsEstablishedFromTheFleet(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	at := h.runner.Committed()
	if h.runner.ObserveFleetGeneration(at.Generation) {
		t.Fatal("the fleet at this node's own generation established a verdict")
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("the control refuses: %v", err)
	}
	if !h.runner.ObserveFleetGeneration(at.Generation + 1) {
		t.Fatal("a fleet one generation ahead established nothing")
	}
	if h.runner.ObserveFleetGeneration(at.Generation + 2) {
		t.Fatal("a second reading established the verdict a second time — the " +
			"engine's line about it would repeat every heartbeat")
	}
	err := h.runner.StreamIdentity()
	if !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("StreamIdentity = %v, want the passed generation", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("generation %d", at.Generation+2)) {
		t.Errorf("the refusal does not name the fleet's newest generation: %v", err)
	}
	// A RUN OVER ROWS THE FLEET HAS LEFT STOPS BEFORE IT FETCHES — which is
	// what a rejoin that found no donor starts again.
	if err := runOnce(t, h.runner); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("a run after the verdict = %v, want a stop over the passed generation", err)
	}

	// AND A LOOP ALREADY RUNNING WHEN THE VERDICT LANDS APPLIES NOTHING MORE,
	// whatever generation the next record says: a node ahead of a restored
	// broker's end never sees the reanchor's own record, and a record need
	// not carry its writer's generation.
	m := newApplyHarness(t, probeDomain{})
	m.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.runner.Run(ctx) }()
	for m.runner.Committed().Seq < 1 && ctx.Err() == nil {
		time.Sleep(2 * time.Millisecond)
	}
	if !m.runner.ObserveFleetGeneration(m.runner.Committed().Generation + 1) {
		t.Fatal("the fleet ahead of a running loop established nothing")
	}
	m.fetch.offer(2, env(2, "edit", "b", "op-b", nil))
	select {
	case err := <-done:
		if !errors.Is(err, statelog.ErrGenerationPassed) {
			t.Fatalf("the running loop ended with %v, want a stop over the passed "+
				"generation", err)
		}
	case <-ctx.Done():
		t.Fatal("the running loop never stopped after the verdict landed")
	}
	if got := m.runner.Committed(); got.Seq != 1 {
		t.Fatalf("the loop stands at %s, want sequence 1 — it applied a record into "+
			"rows the fleet has left", got)
	}

	anon := newApplyHarness(t, anonymousProbe{})
	if anon.runner.ObserveFleetGeneration(anon.runner.Committed().Generation + 1) {
		t.Fatal("a domain claiming no identity took a peer's generation as a " +
			"history it had lost — its nodes re-anchor their own copies")
	}
	if err := anon.runner.StreamIdentity(); err != nil {
		t.Fatalf("a domain claiming no identity refuses over a peer ahead: %v", err)
	}
}

// A RECORD FROM A GENERATION THIS NODE NEVER ENTERED STOPS THE APPLIER BEFORE
// IT IS APPLIED.
//
// Its writer stood in that generation, so a peer re-anchored the log and this
// node did not — and the reanchor's own record is the first thing the new
// generation puts on the log, so this reading sees the move the moment it
// reaches the node, where the positions register is a heartbeat away. Applied,
// the new generation's records would land on rows missing whatever the
// re-anchoring node held past the log. A domain claiming no identity applies it.
func TestARecordFromALaterGenerationStopsTheApplier(t *testing.T) {
	t.Parallel()
	later := func(seq uint64, id string) statelog.Envelope {
		e := env(seq, "edit", id, "op-"+id, nil)
		e.Gen = 2
		return e
	}
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
	if err := h.run(1); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.fetch.offer(2, later(2, "b"))
	err := h.run(2)
	if !errors.Is(err, statelog.ErrStopped) || !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("run = %v, want a stop over the passed generation", err)
	}
	if got := h.runner.Committed(); got.Seq != 1 {
		t.Fatalf("the applier stands at %s, want sequence 1 — the record from "+
			"generation 2 was applied into rows from generation 1", got)
	}
	if err := h.runner.StreamIdentity(); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("StreamIdentity = %v, want the passed generation: the stop ends "+
			"the loop, and the reads and writes refuse on this", err)
	}
	// AND A RE-RUN STOPS AGAIN, which is what keeps a rejoin that found no
	// donor from resuming it into the old rows.
	if err := runOnce(t, h.runner); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("a re-run = %v, want the same stop", err)
	}

	anon := newApplyHarness(t, anonymousProbe{})
	anon.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
	anon.fetch.offer(2, later(2, "b"))
	if err := anon.run(2); err != nil {
		t.Fatalf("a domain claiming no identity refused a record from a later "+
			"generation: %v", err)
	}
}

// A PASSED GENERATION NAMES THE REMEDY THAT EXISTS.
//
// Adopting a peer's snapshot is not always one: a generation only an evicted
// node opened has no snapshot to adopt (the join never asks), and a record
// this node's own failed reanchor appended has no peer behind it. Each names
// its own remedy, and the one that moves while the verdict holds (the peer
// evicted, or readmitted) is judged again on every beat.
func TestAPassedGenerationNamesTheRemedyThatExists(t *testing.T) {
	t.Parallel()
	const self = "node-self"
	passedBy := func(t *testing.T, writer string, evicted func(string) bool) *applyHarness {
		t.Helper()
		h := newApplyHarness(t, probeDomain{})
		runner, err := statelog.NewRunner(statelog.RunnerDeps{
			Domain: probeDomain{}, Spec: specOf(probeDomain{}),
			Verifier: testVerifier(t, probeDomain{}),
			Applier:  h.applier, Fetch: h.fetch, Log: h.fetch,
			Node: h.db, DB: h.estate, Metrics: h.metrics,
			Checkpoint: statelog.Position{Generation: 1},
			NodeID:     self,
			Evicted: func(_ context.Context, node string) (bool, error) {
				return evicted(node), nil
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		h.runner = runner
		h.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
		opened := env(2, "edit", "b", "op-b", nil)
		opened.Gen, opened.Writer = 2, writer
		h.fetch.offer(2, opened)
		if err := h.run(2); !errors.Is(err, statelog.ErrGenerationPassed) {
			t.Fatalf("run = %v, want the stop over the passed generation", err)
		}
		return h
	}
	says := func(t *testing.T, err error, want []string, not []string) {
		t.Helper()
		if !errors.Is(err, statelog.ErrGenerationPassed) {
			t.Fatalf("the refusal is %v, want the passed generation", err)
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the refusal does not say %q: %v", w, err)
			}
		}
		for _, n := range not {
			if strings.Contains(err.Error(), n) {
				t.Errorf("the refusal says %q, which is false here: %v", n, err)
			}
		}
	}
	adopt := []string{"adopts a snapshot", "evicts that peer", "re-anchors this stream"}
	nothingToAdopt := []string{"only nodes the fleet has evicted", "re-anchors this stream"}
	nobody := func(string) bool { return false }

	t.Run("a live peer's record is adopted from", func(t *testing.T) {
		t.Parallel()
		h := passedBy(t, "node-peer", nobody)
		says(t, h.runner.StreamIdentity(), append(adopt, "node-peer"), []string{"re-runs"})
	})

	t.Run("an evicted node's record is re-anchored past", func(t *testing.T) {
		t.Parallel()
		h := passedBy(t, "node-gone", func(n string) bool { return n == "node-gone" })
		says(t, h.runner.Stopped(), nothingToAdopt, []string{"adopts a snapshot"})
		says(t, h.runner.StreamIdentity(), nothingToAdopt, []string{"adopts a snapshot"})
	})

	t.Run("this node's own failed attempt is run again", func(t *testing.T) {
		t.Parallel()
		h := passedBy(t, self, nobody)
		own := []string{"this node's own record", "re-runs the reanchor"}
		says(t, h.runner.Stopped(), own, []string{"adopts a snapshot", "peer"})
		// AND NO READING OF THE REGISTER makes this node's own record somebody
		// else's while the log holds it. Mutation: judge it by the register alone.
		now, openers := holds(5, everyNodeRuns), map[uint32]string{2: self}
		now.Openers = func(context.Context, uint32) (map[uint32]string, error) { return openers, nil }
		if changed, _, err := h.runner.RecheckPassed(t.Context(), now); err != nil || changed {
			t.Fatalf("RecheckPassed on this node's own attempt = (%v, %v), want nothing", changed, err)
		}
		says(t, h.runner.StreamIdentity(), own, []string{"adopts a snapshot"})
		// A RESTORE THAT TOOK THE RECORD takes the attempt with it. Mutation: keep it.
		openers, now.Fleet, now.Evicted, now.Log = nil, 1, 0, newReanchorLog(new([]string))
		if _, lifted, err := h.runner.RecheckPassed(t.Context(), now); err != nil || !lifted || !h.runner.StopLifted() {
			t.Fatalf("RecheckPassed once the log lost that record = lifted %v (%v), want it gone", lifted, err)
		}
	})

	t.Run("an eviction after the verdict moves the remedy, and a readmission back", func(t *testing.T) {
		t.Parallel()
		gone := false
		h := passedBy(t, "node-peer", func(string) bool { return gone })
		says(t, h.runner.StreamIdentity(), adopt, nil)
		gone = true
		if changed, _, err := h.runner.RecheckPassed(t.Context(), holds(1, everyNodeRuns)); err != nil || !changed {
			t.Fatalf("RecheckPassed after the peer's eviction = (%v, %v), want the remedy moved",
				changed, err)
		}
		says(t, h.runner.StreamIdentity(), nothingToAdopt, []string{"adopts a snapshot"})
		gone = false
		if changed, _, err := h.runner.RecheckPassed(t.Context(), holds(1, everyNodeRuns)); err != nil || !changed {
			t.Fatalf("RecheckPassed after the readmission = (%v, %v), want it moved back",
				changed, err)
		}
		says(t, h.runner.StreamIdentity(), adopt, nil)
	})

	t.Run("the register's verdict follows its holders", func(t *testing.T) {
		t.Parallel()
		h := newApplyHarness(t, probeDomain{})
		h.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
		if err := h.run(1); err != nil {
			t.Fatalf("run: %v", err)
		}
		if !h.runner.ObserveFleetGeneration(2) {
			t.Fatal("the register's generation 2 established nothing")
		}
		says(t, h.runner.StreamIdentity(), adopt, nil)
		// EVERY UN-EVICTED PEER NOW STANDS BELOW IT: the ones that held it
		// were evicted, since a published row is withdrawn by nothing else.
		if changed, _, err := h.runner.RecheckPassed(t.Context(), holds(1, everyNodeRuns)); err != nil || !changed {
			t.Fatalf("RecheckPassed with no live holder = (%v, %v), want the remedy moved",
				changed, err)
		}
		says(t, h.runner.StreamIdentity(), nothingToAdopt, []string{"adopts a snapshot"})
		if changed, _, err := h.runner.RecheckPassed(t.Context(), holds(2, everyNodeRuns)); err != nil || !changed {
			t.Fatalf("RecheckPassed with a live peer at 2 = (%v, %v), want an adoption again",
				changed, err)
		}
		says(t, h.runner.StreamIdentity(), adopt, nil)
	})
}

// holds is a beat that read an evicted node at 2, whatever else stands there.
func holds(fleet uint32, runs func(context.Context, string) (bool, error)) statelog.GenerationHolders {
	return statelog.GenerationHolders{Fleet: fleet, Evicted: 2, Runs: runs}
}

// A VERDICT NOTHING STATES ANY MORE GOES. The register's row was the one thing that showed
// a later generation, and it's gone: no snapshot is coming, and the reanchor an evicted
// holder's verdict asks for would find nothing to do. It falls to the newest generation a
// row or a record still states, and to who that is: this node's own attempt included.
//
// Mutations: call it evicted; lift it without asking the log, or over an unread one; lift
// one an evicted node still holds; lift it past a lower generation that stands.
func TestARegisterVerdictNothingStatesAnyMoreGoes(t *testing.T) {
	t.Parallel()
	unread := errors.New("no answer")
	for name, tc := range map[string]struct {
		fleet, evicted uint32
		openers        map[uint32]string
		says           []string
		err            error
	}{
		"neither row nor record":           {},
		"rows at this node's own alone":    {fleet: 1, evicted: 1},
		"a peer's record":                  {openers: map[uint32]string{3: "node-peer"}, says: []string{"generation 3", "node-peer"}},
		"this node's own record":           {openers: map[uint32]string{3: "node-a"}, says: []string{"this node's own record"}},
		"an evicted node's row":            {evicted: 3, err: nil, says: []string{"generation 3", "only nodes the fleet has evicted"}},
		"a peer's row at a lower one":      {fleet: 2, says: []string{"generation 2", "adopts a snapshot"}},
		"an evicted node's at a lower one": {evicted: 2, says: []string{"generation 2", "only nodes the fleet has evicted"}},
		"a peer's record of a lower one":   {fleet: 1, openers: map[uint32]string{2: "node-peer"}, says: []string{"generation 2", "node-peer"}},
		"the log unread":                   {err: unread, says: []string{"generation 3", "adopts a snapshot"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newApplyHarnessWith(t, probeDomain{}, func(d *statelog.RunnerDeps) { d.NodeID = "node-a" })
			h.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
			if err := h.run(1); err != nil {
				t.Fatalf("run: %v", err)
			}
			if !h.runner.ObserveFleetGeneration(3) {
				t.Fatal("a later generation in the register is no verdict")
			}
			_, lifted, err := h.runner.RecheckPassed(t.Context(), statelog.GenerationHolders{
				Fleet: tc.fleet, Evicted: tc.evicted, Runs: everyNodeRuns,
				Openers: func(_ context.Context, above uint32) (map[uint32]string, error) {
					if tc.evicted >= 3 || above != 1 {
						t.Errorf("asked who opened those past %d", above)
					}
					return tc.openers, tc.err
				}})
			if !errors.Is(err, tc.err) || lifted != (tc.says == nil) {
				t.Fatalf("RecheckPassed = lifted %v (%v), want %v (%v)", lifted, err, tc.says == nil, tc.err)
			}
			verdict := h.runner.StreamIdentity()
			if lifted != (verdict == nil) {
				t.Fatalf("the verdict left is %v, lifted: %v", verdict, lifted)
			}
			for _, want := range tc.says {
				if !strings.Contains(verdict.Error(), want) {
					t.Errorf("the verdict says %q, want %q in it", verdict, want)
				}
			}
		})
	}
}

// A STOP OVER A RECORD IS LIFTED WITH ITS VERDICT, where a restore took the record and no
// row says it: started again, the loop applies what the log holds instead.
//
// Mutations: keep a verdict that names a writer; call the stop lifted while one stands; lift it
// while the log holds the record.
func TestAStopOverAGenerationTheLogNoLongerHoldsIsLifted(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
	opened := env(2, "edit", "b", "op-b", nil)
	opened.Gen, opened.Writer = 2, "node-gone"
	h.fetch.offer(2, opened)
	if err := h.run(2); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("run = %v, want the stop over the passed generation", err)
	}
	if h.runner.StopLifted() {
		t.Fatal("a stop its verdict still stands over reads as lifted")
	}
	holders := statelog.GenerationHolders{Runs: everyNodeRuns, Log: h.fetch,
		Openers: func(context.Context, uint32) (map[uint32]string, error) { return nil, nil }}
	// A RESTORE CAN HAVE TAKEN THE ONE THAT OPENED IT ALONE, and the loop would stop there again.
	if _, lifted, err := h.runner.RecheckPassed(t.Context(), holders); err != nil || lifted {
		t.Fatalf("RecheckPassed = lifted %v (%v) with the record still on the log, want the verdict kept", lifted, err)
	}
	h.fetch.forget(2)
	_, lifted, err := h.runner.RecheckPassed(t.Context(), holders)
	if err != nil || !lifted || !h.runner.StopLifted() || h.runner.StreamIdentity() != nil {
		t.Fatalf("RecheckPassed = lifted %v (%v), stop lifted %v, verdict %v: want both gone", lifted, err,
			h.runner.StopLifted(), h.runner.StreamIdentity())
	}
}

// ANOTHER NODE OPENS A LOWER NUMBER MEANWHILE. On a log built again both start from their
// own rows' number, so neither's record refuses the other's: the later one says so and
// leaves none of its own, and an evicted node's, or one that landed after its own, holds
// nobody back.
//
// Mutations: look only before the append; at higher numbers alone; count an evicted node's.
func TestAReanchorOfARebuiltLogLooksAgainWhereTheLogMoved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, with, after string
		refused             string
	}{
		"a peer's before its own":         {before: "node-b", refused: "Nothing was committed"},
		"a peer's with its own":           {with: "node-b", refused: "Nothing was committed"},
		"a peer's after its own":          {after: "node-b"},
		"an evicted node's before":        {before: "node-x"},
		"this node's own, from a restore": {before: "node-a"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
			in := reanchorInputs()
			in.Position, in.Highest = 4, 4
			if tc.before != "" {
				openedBy(t, f, 1, tc.before)
			}
			deps := f.deps(probeDomain{})
			deps.PeerGone = func(_ context.Context, node string, _ uint32, _ uint64) (bool, error) { return node == "node-x", nil }
			if tc.after != "" {
				deps.Stream = landsAfter{f.log, func() { openedBy(t, f, 1, tc.after) }}
			}
			if tc.with != "" {
				deps.Stream = landsWith{f.log, sync.OnceFunc(func() { openedBy(t, f, 1, tc.with) })}
			}
			plan, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
			if tc.refused != "" {
				if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), `"node-b" opened generation 1`) ||
					!strings.Contains(err.Error(), tc.refused) || !strings.Contains(err.Error(), "retention evict node-b") {
					t.Fatalf("over a peer's record landed since = %v, want a refusal naming it", err)
				}
				if own := f.log.records() - 1; own != 0 {
					t.Fatalf("%d records of this node's are on the log", own)
				}
				if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != 1 || len(f.consumer.after) != 0 {
					t.Fatalf("a refused reanchor moved the checkpoint to %s and the consumer to %v", at, f.consumer.after)
				}
				return
			}
			if err != nil || plan.Generation != 2 {
				t.Fatalf("Reanchor = %+v (%v), want it done, into 2", plan, err)
			}
		})
	}
}

// landsWith is a log on which with happens right before each record lands.
type landsWith struct {
	*reanchorLog
	with func()
}

func (l landsWith) AppendAfter(ctx context.Context, subject, msgID string, end uint64, body []byte) (uint64, bool, error) {
	l.with()
	return l.reanchorLog.AppendAfter(ctx, subject, msgID, end, body)
}

// A PEER'S OWN WORD THAT IT IS GONE LETS NOBODY PAST IT where it wrote that in the generation it
// opened: this node's record makes both void, and the peer would count again beside this node.
// This node's own eviction of it outlasts that record, so it goes on.
//
// Mutations: weigh an eviction the reanchor makes void; weigh none.
func TestAReanchorGoesPastAPeerOnlyByAnEvictionThatOutlastsIt(t *testing.T) {
	t.Parallel()
	const byPeer = `{"gen":1,"writer":"node-b","evicts":true,"stands":{}}`
	const byThis = `{"gen":0,"writer":"node-a","evicts":true,"stands":{}}`
	for name, c := range map[string]struct {
		gates []string
		past  bool
	}{
		"the peer's own, in what it opened": {gates: []string{byPeer}},
		"this node's":                       {gates: []string{byThis}, past: true},
		"the peer's, then this node's":      {gates: []string{byPeer, byThis}, past: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
			openedBy(t, f, 1, "node-b")
			for i, gate := range c.gates {
				if _, _, err := f.log.Append(t.Context(), probePrefix+".eviction.node-b", fmt.Sprint("evict-", i), nil,
					[]byte(gate)); err != nil {
					t.Fatal(err)
				}
			}
			before := f.log.records()
			in := reanchorInputs()
			in.Position, in.Highest, in.Through = 4, 4, []uint32{0}
			deps := f.deps(evictingProbe{})
			deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
			deps.PeerGone = func(ctx context.Context, node string, over uint32, below uint64) (bool, error) {
				//nolint:contextcheck // The rows' read is the fixture's, under the test's context.
				return standingsOn(t, evictingProbe{}, f.log, f.estate.Reader()).Gone(ctx, node,
					statelog.Register{Stands: noPeers, Passing: true, Over: over}, below)
			}
			plan, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
			if c.past {
				if err != nil || plan.Generation != 2 {
					t.Fatalf("Reanchor = %+v (%v), want it done, into 2", plan, err)
				}
				return
			}
			if after := f.log.records(); err == nil || after != before {
				t.Fatalf("Reanchor = %+v (%v) with %d records on the log, want it refused with the %d it had",
					plan, err, after, before)
			}
		})
	}
}

// A GENERATION THAT OPENED NOTHING STAYS THAT, though this node's record makes void the eviction
// that dropped it: node-c opened one while node-b, which this node goes past, had it evicted.
//
// Mutation: judge the records of others with this node's own on the log.
func TestAReanchorGoesPastAGenerationThatOpenedNothing(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
	openedBy(t, f, 1, "node-b")
	f.log.put(probePrefix+".eviction.node-c", "evict-c", []byte(`{"gen":1,"writer":"node-b","evicts":true,"stands":{}}`))
	openedBy(t, f, 2, "node-c")
	f.log.put(probePrefix+".eviction.node-b", "evict-b", []byte(`{"gen":0,"writer":"node-a","evicts":true,"stands":{}}`))
	in := reanchorInputs()
	in.Position, in.Highest, in.Abandoned, in.Through = 4, 4, 2, []uint32{0}
	in.LastSeq, in.Skipped.Through = 4, 4 // counted, and the operator was asked about node-c's
	deps := f.deps(evictingProbe{})
	deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
	deps.PeerGone = func(ctx context.Context, node string, over uint32, below uint64) (bool, error) {
		//nolint:contextcheck // The rows' read is the fixture's, under the test's context.
		return standingsOn(t, evictingProbe{}, f.log, f.estate.Reader()).Gone(ctx, node,
			statelog.Register{Stands: noPeers, Passing: true, Over: over}, below)
	}
	// RUN AGAIN with its own record on the log, which makes void the eviction that dropped node-c's.
	f.consumer.fail = errors.New("the metadata group did not answer")
	if _, err := statelog.Reanchor(t.Context(), deps, in, confirmed()); err == nil || !strings.Contains(err.Error(), "re-running") {
		t.Fatalf("Reanchor = %v, want it stopped with its record on the log", err)
	}
	f.consumer.fail = nil
	plan, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
	if err != nil || plan.Generation != 3 {
		t.Fatalf("Reanchor = %+v (%v), want it done, into 3", plan, err)
	}
}

// A NODE EVICTED AS ITS RECORD OPENED AND TAKEN BACK SINCE counts, and its record still applies
// nowhere: it was dropped where it stands. So it opens the next one, never commits at this one.
//
// Mutation: go on because this node counts.
func TestAReanchorWhoseRecordWasDroppedIsRunAgain(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
	in := reanchorInputs()
	in.Position, in.Highest, in.Through = 4, 4, []uint32{0}
	deps := f.deps(evictingProbe{})
	deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
	gate := func(evicts bool) func() {
		return func() {
			f.log.put(probePrefix+".eviction."+deps.NodeID, fmt.Sprintf("gate-%t", evicts),
				[]byte(fmt.Sprintf(`{"writer":"node-c","evicts":%t}`, evicts)))
		}
	}
	deps.Stream = landsBefore{landsAfter{f.log, gate(false)}, sync.OnceFunc(gate(true))}
	_, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "readmitted since") {
		t.Fatalf("over a record every node dropped = %v, want it run again", err)
	}
	if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != 1 {
		t.Fatalf("a refused reanchor moved the checkpoint to %s", at)
	}
}

// landsBefore is a log another node's record lands on right before the next append.
type landsBefore struct {
	landsAfter
	first func()
}

func (l landsBefore) AppendAfter(ctx context.Context, subject, msgID string, end uint64, body []byte) (uint64, bool, error) {
	l.first()
	return l.landsAfter.AppendAfter(ctx, subject, msgID, end, body)
}

// AN EVICTION PAST THE ROWS IS SEEN BEFORE THE CHECKPOINT MOVES PAST A PEER: this node would
// apply it next and stop, with its record on the log.
//
// Mutation: ask the rows alone.
func TestAReanchorPastAPeerReadsTheGatesItsRowsHavent(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 0}, reanchorCreated)
	in := reanchorInputs()
	in.KeyedTo, in.Position, in.Highest = reanchorCreated.Truncate(time.Microsecond), 0, 0
	in.Abandoned, in.LastSeq, in.Through = 2, 1, []uint32{0, 1}
	deps := f.deps(evictingProbe{})
	f.log.put(probePrefix+".eviction."+deps.NodeID, "evict-self", []byte(`{"gen":1,"writer":"node-c","evicts":true}`))
	deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
	_, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "node-c evicted this node") {
		t.Fatalf("over an eviction its rows have yet to read = %v, want it refused", err)
	}
}

// needingDomain is the probe domain whose every record states it needs a field.
type needingDomain struct{ probeDomain }

func (d needingDomain) Envelope(payload []byte) (statelog.Envelope, error) {
	env, err := d.probeDomain.Envelope(payload)
	env.Needs = []string{"Generation.Gates"}
	return env, err
}

// A REANCHOR WHOSE RECORD NEEDS A FIELD WAITS FOR EVERY NODE TO READ IT: one of an older build
// stops at that record. Nothing is appended before, and force goes on.
//
// Mutations: take a node that hasn't said for one that reads it; ask nobody; refuse a forced one.
func TestAReanchorAsksWhoReadsItsRecord(t *testing.T) {
	t.Parallel()
	reads := []string{"Generation.Gates"}
	const evictFirst, forceFirst = "or evict it if it's gone for good. Then re-run",
		"If it's gone for good, re-run with the force flag, which goes on without it, and evict it afterwards"
	for name, tc := range map[string]struct {
		readers statelog.LogReaders
		unread  error
		force   bool
		on      func(in *statelog.ReanchorInputs)
		refused string
		gone    string
	}{
		"every node reads it": {readers: statelog.LogReaders{"node-b": reads}},
		"no other node":       {},
		"an older build": {readers: statelog.LogReaders{"node-b": {}}, refused: "node-b runs an older build",
			gone: evictFirst},
		"a node that hasn't said": {readers: statelog.LogReaders{"node-b": nil}, refused: "node-b hasn't said",
			gone: evictFirst},
		// WHERE THIS NODE CAN EVICT NOBODY YET, the eviction it advises comes after the reanchor.
		"an older build, on a trimmed log": {readers: statelog.LogReaders{"node-b": {}}, gone: forceFirst,
			on: func(in *statelog.ReanchorInputs) { in.Trimmed = true }, refused: "node-b runs an older build"},
		"a node that hasn't said, past a restored log": {readers: statelog.LogReaders{"node-b": nil}, gone: forceFirst,
			on: func(in *statelog.ReanchorInputs) {
				in.KeyedTo, in.FirstSeq, in.LastSeq = reanchorCreated, 1, in.Position-1
			}, refused: "node-b hasn't said"},
		"who reads it unknown":   {unread: errors.New("no store"), refused: "no store"},
		"an older build, forced": {readers: statelog.LogReaders{"node-b": {}}, force: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
			in := reanchorInputs()
			in.Position, in.Highest = 4, 4
			if tc.on != nil {
				tc.on(&in)
			}
			for seq := uint64(1); in.LastSeq == in.Position-1 && seq <= in.LastSeq; seq++ {
				op := fmt.Sprintf("op-%d", seq) // a restored log's, which these rows applied
				f.log.put("probe.object."+op, op, probeBody(t, seq, op))
				holdRecord(t, f.estate, seq, op)
			}
			_, _, before, err := f.log.Span(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			deps := f.deps(needingDomain{})
			deps.Readers = func(context.Context) (statelog.LogReaders, error) { return tc.readers, tc.unread }
			guard := confirmed()
			guard.Force = tc.force
			_, err = statelog.Reanchor(t.Context(), deps, in, guard)
			if tc.refused == "" {
				if err != nil {
					t.Fatalf("Reanchor = %v, want it done", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refused) || !strings.Contains(err.Error(), tc.gone) {
				t.Fatalf("Reanchor = %v, want a refusal saying %q and %q", err, tc.refused, tc.gone)
			}
			if _, _, after, _ := f.log.Span(t.Context()); after != before {
				t.Errorf("a refused reanchor moved the log's end from %d to %d", before, after)
			}
		})
	}
}

// A LOG THAT LOST ITS FIRST RECORDS holds this node back until its operator says that no other
// node is left: an eviction of this one can be among them, or stand on it by a writer nobody can
// place, who may go on writing beside it.
//
// Mutations: re-anchor past an eviction there unasked; ask only where the log still holds one.
func TestAReanchorPastAnEvictionNobodyCanPlaceIsAskedFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		node string
		says []string
	}{
		"it holds one": {"node-a", []string{"holds an eviction of this node, and lost its first records",
			"`crewlet retention readmit node-a -confirm node-a`"}},
		"it can have lost one": {"node-y", []string{"lost its first records, which this node's rows never had",
			"let this one take its snapshot"}},
	} {
		for _, force := range []bool{false, true} {
			f := newReanchorFixture(t)
			seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
			f.log.put(probePrefix+".eviction.node-x", "gone", []byte(`{"gen":0,"writer":"node-b","evicts":true}`))
			f.log.put(probePrefix+".eviction."+tc.node, "evict-it", []byte(`{"gen":0,"writer":"node-b","evicts":true}`))
			f.log.forget(1)
			before := f.log.records()
			in := reanchorInputs()
			in.Position, in.Highest, in.Trimmed, in.FirstSeq, in.LastSeq = 4, 4, true, 2, 2
			deps := f.deps(evictingProbe{})
			deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
			guard := confirmed()
			guard.Force = force
			_, err := statelog.Reanchor(t.Context(), deps, in, guard)
			if force {
				if err != nil {
					t.Errorf("%s: forced, Reanchor = %v, want it done", name, err)
				}
				continue
			}
			said, _ := statelog.Tell(err)
			for _, want := range append(tc.says, "anything but `left gen`", "re-run with the force flag") {
				if !strings.Contains(said, want) {
					t.Errorf("%s: Reanchor = %v, want a refusal saying %q", name, err, want)
				}
			}
			if after := f.log.records(); after != before {
				t.Errorf("%s: a refused reanchor left %d records on a log of %d", name, after, before)
			}
		}
	}
}

// A PEER THAT WAS EVICTED AND COUNTS AGAIN is told as that: the operator evicted it once, and
// the refusal has to say why that isn't enough.
//
// Mutation: refuse with the plain words.
func TestARefusalSaysWhichEvictionsNoLongerCount(t *testing.T) {
	t.Parallel()
	in := reanchorInputs()
	in.ReanchoredPeers = []string{"node-2", "node-3"}
	for _, tc := range []struct {
		back []string
		says string
	}{
		{nil, ""},
		{[]string{"node-2"}, `The eviction of "node-2" on the log doesn't let this node past it: it went on since`},
		{[]string{"node-2", "node-3"},
			`The eviction of "node-2" and "node-3" on the log doesn't let this node past them: they went on since`},
	} {
		in.CameBack = tc.back
		_, err := statelog.PermitReanchor(in, confirmed())
		said, _ := statelog.Tell(err)
		if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, "already re-anchored") ||
			!strings.Contains(said, tc.says) || (tc.back == nil) == strings.Contains(said, "The eviction of") {
			t.Errorf("with %v back the refusal is %q (%v), want it saying %q", tc.back, said, err, tc.says)
		}
	}
}

// landsAfter is a log another node's record lands on right after the next append.
type landsAfter struct {
	*reanchorLog
	then func()
}

func (l landsAfter) AppendAfter(ctx context.Context, subject, msgID string, end uint64, body []byte) (uint64, bool, error) {
	seq, duplicate, err := l.reanchorLog.AppendAfter(ctx, subject, msgID, end, body)
	if err == nil {
		l.then()
	}
	return seq, duplicate, err
}

// A JOIN RE-KEYS THE RUNNER TO THE FLEET'S HISTORY, AND ONLY TO IT.
//
// Both verdicts end with the adoption that answers them, or the runner stops
// again on the checkpoint the join installed and the node has no way back but
// deleting its database. They are re-derived from the file as the join left
// it rather than cleared, because a join that replaced nothing must change
// nothing: rows still keyed to another stream keep the recreation, and rows
// still below the fleet's generation keep the passed one.
func TestAJoinReKeysTheRunnerOnlyToTheFleetsHistory(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 123_456_789, time.UTC)
	rebuilt := born.Add(time.Hour)
	fresh := func(t *testing.T) *applyHarness {
		t.Helper()
		h := newApplyHarness(t, probeDomain{})
		h.rebuild(probeDomain{}, born)
		h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
		if err := h.run(1); err != nil {
			t.Fatalf("run: %v", err)
		}
		if h.runner.ObserveStream(rebuilt) == nil || !h.runner.ObserveFleetGeneration(2) {
			t.Fatal("the rebuild and the peer's generation established nothing")
		}
		return h
	}
	old := func(h *applyHarness) statelog.Position { return h.runner.Committed() }

	// NOTHING REPLACED: the rows are the lost stream's, in the old generation.
	h := fresh(t)
	if err := h.runner.Rejoined(old(h), born, rebuilt); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if err := h.runner.StreamIdentity(); !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("after a join that replaced nothing the identity is %v, want the "+
			"rebuild still", err)
	}

	// THE LIVE STREAM, STILL IN THE OLD GENERATION: the recreation clears and
	// the passed generation does not.
	h = fresh(t)
	if err := h.runner.Rejoined(old(h), rebuilt, rebuilt); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if err := h.runner.StreamIdentity(); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("rows on the live stream below the fleet's generation read %v, "+
			"want the passed generation still", err)
	}

	// THE FLEET'S HISTORY: the live stream at the fleet's generation. Both
	// clear, the runner is keyed to the live stream, and its loop runs on.
	h = fresh(t)
	adopted := statelog.Position{Stream: probeStream, Generation: 2, Seq: 1}
	seedCursor(t, h.estate, probeStream, adopted, rebuilt)
	if err := h.runner.Rejoined(adopted, rebuilt.Truncate(time.Microsecond), rebuilt); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("a runner re-keyed to the fleet's history still refuses: %v", err)
	}
	if got := h.runner.StreamCreatedAt(); !got.Equal(rebuilt) {
		t.Fatalf("the runner is keyed to %s, want the live %s", got, rebuilt)
	}
	h.fetch.offer(2, func() statelog.Envelope {
		e := env(2, "edit", "b", "op-2", nil)
		e.Gen = 2
		return e
	}())
	if err := h.run(2); err != nil {
		t.Fatalf("the loop over the adopted checkpoint: %v", err)
	}
	if got := h.runner.Committed(); got != (statelog.Position{Stream: probeStream, Generation: 2, Seq: 2}) {
		t.Fatalf("the loop stands at %s, want generation 2 sequence 2", got)
	}
}

// A RE-RUN JUDGES ITS VERDICTS AGAINST THE CHECKPOINT IT LOADS.
//
// The join's re-key after an adoption can fail to happen (restoring an estate
// a failed join left closed judges the file against a live instant it may be
// unable to read), so a loop trusting the verdicts it holds would stop on
// every re-run over rows that are the fleet's history, until the database was
// deleted. A row that still bears a verdict out keeps it.
func TestARerunJudgesItsVerdictsAgainstTheCheckpointItLoads(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 123_456_789, time.UTC)
	rebuilt := born.Add(time.Hour)
	fresh := func(t *testing.T) *applyHarness {
		t.Helper()
		h := newApplyHarness(t, probeDomain{})
		h.rebuild(probeDomain{}, born)
		h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
		if err := h.run(1); err != nil {
			t.Fatalf("run: %v", err)
		}
		return h
	}
	own := statelog.Position{Stream: probeStream, Generation: 1, Seq: 1}
	adopted := statelog.Position{Stream: probeStream, Generation: 2, Seq: 1}

	// THE PASSED GENERATION: rows still below it keep it, and rows at it — a
	// file an adoption replaced — clear it.
	h := fresh(t)
	if !h.runner.ObserveFleetGeneration(2) {
		t.Fatal("the peer's generation established nothing")
	}
	if err := runOnce(t, h.runner); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("a re-run over rows still in generation 1 = %v, want the passed "+
			"generation", err)
	}
	seedCursor(t, h.estate, probeStream, adopted, born)
	h.fetch.offer(2, func() statelog.Envelope {
		e := env(2, "edit", "b", "op-2", nil)
		e.Gen = 2
		return e
	}())
	if err := rerun(t, h, 2); err != nil {
		t.Fatalf("a re-run over rows the fleet's generation replaced = %v — it "+
			"stopped on a verdict about rows the file no longer holds", err)
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("after the re-run the identity is %v, want none", err)
	}

	// THE RECREATION, established while the loop ran: rows still keyed to the
	// lost stream keep it, and rows keyed to the live one clear it and re-key
	// the runner to that stream.
	h = fresh(t)
	if h.runner.ObserveStream(rebuilt) == nil {
		t.Fatal("the rebuild established nothing")
	}
	if err := runOnce(t, h.runner); !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("a re-run over rows keyed to the lost stream = %v, want the "+
			"rebuild", err)
	}
	seedCursor(t, h.estate, probeStream, own, rebuilt)
	h.fetch.offer(2, env(2, "edit", "b", "op-2", nil))
	if err := rerun(t, h, 2); err != nil {
		t.Fatalf("a re-run over rows keyed to the live stream = %v", err)
	}
	if got := h.runner.StreamCreatedAt(); !got.Equal(rebuilt) {
		t.Fatalf("the runner is keyed to %s after the re-run, want the live %s — "+
			"the next reading would find the stream recreated again", got, rebuilt)
	}
	if got := h.runner.KeyedTo(); !got.Equal(rebuilt) {
		t.Fatalf("the runner publishes its rows as keyed to %s, want %s", got, rebuilt)
	}
}

// A RECREATION VERDICT THE LIVE INSTANT CONTRADICTS IS NAMED, AND ONLY THEN.
//
// A runner that never read the live instant — its re-key after an adoption did
// not happen — judges rows keyed to that stream as another stream's, because
// the only instant it has is the one it was built with. The loop then stops as
// recreated and a reanchor refuses those rows, so the heartbeat has to be told
// the verdict is wrong for the join that re-keys it to be asked for.
func TestARecreationVerdictTheLiveInstantContradictsIsNamed(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 123_456_789, time.UTC)
	live := born.Add(time.Hour)
	other := live.Add(time.Hour)
	h := newApplyHarness(t, probeDomain{})
	h.rebuild(probeDomain{}, born)
	if h.runner.RecreationStale(live) {
		t.Fatal("a runner holding no verdict reads as holding a stale one")
	}
	// THE DONOR'S FILE: rows keyed to the live stream, which this runner has
	// never read.
	at := statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}
	seedCursor(t, h.estate, probeStream, at, live)
	if err := runOnce(t, h.runner); !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("the loop over rows keyed to a stream it never read = %v, want "+
			"the recreation it judges them by", err)
	}
	switch {
	case !h.runner.RecreationStale(live):
		t.Fatal("the live instant the rows are keyed to does not contradict the verdict")
	case h.runner.RecreationStale(born):
		t.Fatal("the instant the runner was built with reads as contradicting it")
	case h.runner.RecreationStale(other):
		t.Fatal("a third stream reads as contradicting it — the rows are not its")
	}
	// AND THE JOIN'S RE-KEY, which is what the heartbeat asks for, clears it.
	if err := h.runner.Rejoined(at, live.Truncate(time.Microsecond), live); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("after the re-key the identity is %v, want none", err)
	}
	if h.runner.RecreationStale(live) {
		t.Fatal("a cleared verdict still reads as stale")
	}
}

// rerun runs a loop that STOPPED before and waits for it to reach want, or
// returns what ended it.
//
// NOT [applyHarness.run], which polls [statelog.Runner.Stopped] from the moment
// it starts the loop: the previous run's stop is still recorded until the new
// run clears it, so that poll can read the old stop as this run's.
func rerun(t *testing.T, h *applyHarness, want uint64) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	errs := make(chan error, 1)
	go func() { errs <- h.runner.Run(ctx) }()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if h.runner.Committed().Seq >= want {
			cancel()
			<-errs
			return nil
		}
		select {
		case err := <-errs:
			return err
		case <-time.After(2 * time.Millisecond):
		}
	}
	cancel()
	<-errs
	return fmt.Errorf("the applier reached %s, want sequence %d",
		h.runner.Committed(), want)
}

// A GENERATION ANOTHER NODE OPENED IS NEVER OPENED AGAIN, FORCE OR NO FORCE.
//
// Two nodes re-anchoring independently derive the same next generation from
// their own checkpoints (the register unreadable and both forced, or each read
// before the other's row said anything), and exactly one generation record
// lands. Taking "the subject is taken" as its own earlier attempt would commit
// two histories under one number, which nothing on the log can reconcile. So
// the landed record is read back, and one this node did not write refuses,
// however the loss was reported: refused outright, unanswered and found by the
// probe, or acknowledged as a duplicate by a clustered broker whose window
// matched the message id before it checked the expectation.
func TestAGenerationAnotherNodeOpenedIsNeverOpenedAgain(t *testing.T) {
	t.Parallel()
	peer := func(t *testing.T, writer string) statelog.GenerationRecord {
		t.Helper()
		rec, _, err := probeGeneration{keeps: true}.GenerationRecord(statelog.GenerationFacts{
			Generation: 2, By: "ops-2", Writer: writer,
		})
		if err != nil {
			t.Fatalf("encode the peer's generation record: %v", err)
		}
		return rec
	}
	subject := func(rec statelog.GenerationRecord) string {
		return specOf(probeDomain{}).SubjectPrefix + "." + rec.Subject.String()
	}
	// THE MOST PERMISSIVE THE GUARD CAN BE: the register unreadable and the
	// operator forcing it, so nothing but the read-back stands in the way.
	forced := func() (statelog.ReanchorInputs, statelog.ReanchorGuard) {
		in := reanchorInputs()
		in.RegisterReadable = false
		guard := confirmed()
		guard.Force = true
		return in, guard
	}
	for _, c := range []struct {
		name  string
		stage func(t *testing.T, f *reanchorFixture)
	}{
		{"refused outright", func(t *testing.T, f *reanchorFixture) {
			rec := peer(t, "node-b")
			f.log.put(subject(rec), rec.OpID, rec.Payload)
		}},
		{"unanswered, and found by the probe", func(t *testing.T, f *reanchorFixture) {
			rec := peer(t, "node-b")
			f.log.put(subject(rec), rec.OpID, rec.Payload)
			f.log.lose = true
		}},
		{"acknowledged as a duplicate of the peer's", func(t *testing.T, f *reanchorFixture) {
			// A MESSAGE ID BOTH NODES USE: the clustered broker matches it
			// in its window and never reaches the expectation.
			rec := peer(t, "node-b")
			own, _, err := probeGeneration{keeps: true}.GenerationRecord(statelog.GenerationFacts{
				Generation: 2, Writer: "node-a",
			})
			if err != nil {
				t.Fatalf("encode this node's record: %v", err)
			}
			f.log.put(subject(rec), own.OpID, rec.Payload)
			f.log.dedupeFirst = true
		}},
		{"written by a node that did not say who it was", func(t *testing.T, f *reanchorFixture) {
			rec := peer(t, "")
			f.log.put(subject(rec), rec.OpID, rec.Payload)
		}},
		{"a record whose envelope does not decode", func(t *testing.T, f *reanchorFixture) {
			rec := peer(t, "node-b")
			f.log.put(subject(rec), rec.OpID, []byte("not an envelope"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			before := statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}
			seedCursor(t, f.estate, probeStream, before, keyedCreated)
			c.stage(t, f)
			in, guard := forced()
			_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				t.Fatalf("a reanchor onto a generation another node opened = %v, "+
					"want a refusal", err)
			}
			if strings.Contains(c.name, "refused outright") && !strings.Contains(err.Error(), "node-b") {
				t.Errorf("the refusal does not name the node that opened it: %v", err)
			}
			if at, _ := cursorOf(t, f.estate, probeStream); at != before {
				t.Fatalf("the checkpoint moved to %s over another node's generation", at)
			}
			if len(f.consumer.after) != 0 || len(f.runner.at) != 0 {
				t.Fatalf("the consumer was moved to %v and the runner re-keyed to %v "+
					"over another node's generation", f.consumer.after, f.runner.at)
			}
		})
	}

	// AND THIS NODE'S OWN EARLIER RECORD IS STILL CARRIED ON FROM, whichever
	// way the broker reports it: the re-run of an interrupted transition.
	for _, dedupe := range []bool{false, true} {
		f := newReanchorFixture(t)
		seedCursor(t, f.estate, probeStream,
			statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
		own := peer(t, "node-a")
		f.log.put(subject(own), own.OpID, own.Payload)
		f.log.dedupeFirst = dedupe
		in, guard := forced()
		plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
		if err != nil {
			t.Fatalf("a re-run finding its own record (duplicate window first: %v) "+
				"= %v", dedupe, err)
		}
		if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != plan.Generation {
			t.Fatalf("the re-run left the checkpoint at %s", at)
		}
	}
}

// AN ABANDONED GENERATION'S RECORDS ARE VOID WHEREVER ITS REANCHOR IS FOLLOWED.
//
// A node that re-anchored and was evicted before anybody adopted from it left
// records on the log in a generation whose history is on no disk the fleet
// still has. The reanchor that skips past it follows the log from the rows'
// own checkpoint, so those records are ahead of it — and applied into these
// rows they would mix two histories. The transition says which generations it
// abandoned on the checkpoint, and the applier drops their records: consumed,
// the anchor moved to them (they are the subject's last messages on the
// broker), and applied into no row. Records in every other generation apply.
func TestAnAbandonedGenerationsRecordsAreVoidWhereItsReanchorIsFollowed(t *testing.T) {
	t.Parallel()

	// THE TRANSITION WRITES THE RANGE: rows at generation 1, a log that
	// holds everything past their checkpoint, and an evicted node that
	// opened generation 2.
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 10}, reanchorCreated)
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.Position, in.FirstSeq, in.LastSeq, in.Highest = 10, 1, 20, 10
	in.Abandoned, in.Skipped.Through, f.log.seq = 2, 20, 20
	plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed())
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	if plan.Case != statelog.ReanchorAbandoned || plan.Generation != 3 ||
		plan.Cursor != 10 || plan.From != 1 {
		t.Fatalf("the plan is %+v, want the abandoned case into generation 3 at the "+
			"rows' own checkpoint, 10, abandoning what lies between 1 and 3", plan)
	}
	if got, want := reanchorsOf(t, f.estate), []string{"1 to 3"}; !slices.Equal(got, want) {
		t.Fatalf("the rows stand after the reanchors %v, want %v", got, want)
	}

	// THE APPLIER DROPS THE ABANDONED GENERATION'S RECORDS, over a checkpoint
	// carrying that range — and only those.
	h := newApplyHarness(t, probeDomain{})
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, 3, 0, ?, ?, '[]')`,
			probeStream, store.EncodeTime(reanchorCreated), store.EncodeTime(reanchorCreated))
		return err
	}); err != nil {
		t.Fatalf("seed the checkpoint: %v", err)
	}
	placeReanchor(t, h.estate, 3, 1, 0, statelog.Opener{})
	stamped := func(seq uint64, id string, gen uint32) statelog.Envelope {
		e := env(seq, "edit", id, "op-"+id, nil)
		e.Gen = gen
		return e
	}
	h.fetch.offer(1, stamped(1, "abandoned", 2))
	h.fetch.offer(2, stamped(2, "older", 1))
	h.fetch.offer(3, stamped(3, "current", 3))
	if err := h.run(3); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.applier.mu.Lock()
	applied := slices.Clone(h.applier.applied)
	h.applier.mu.Unlock()
	want := []statelog.Position{
		{Stream: probeStream, Generation: 3, Seq: 2},
		{Stream: probeStream, Generation: 3, Seq: 3},
	}
	if !slices.Equal(applied, want) {
		t.Fatalf("applied %v, want %v — a record written in the abandoned "+
			"generation was applied into these rows, or a record in another was not",
			applied, want)
	}
	var anchor int64
	if err := h.estate.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT anchor FROM statelog_anchor WHERE subject = ?`,
			probePrefix+".object.abandoned").Scan(&anchor)
	}); err != nil {
		t.Fatalf("read the void record's anchor: %v", err)
	}
	if want := (statelog.Position{Stream: probeStream, Generation: 3, Seq: 1}); anchor != want.Packed() {
		t.Fatalf("the void record's subject is anchored at packed %d, want %d — it "+
			"is still that subject's last message on the broker, and a writer "+
			"expecting anything else is refused for ever", anchor, want.Packed())
	}
}

// A NODE'S STANDING ON A LOG IS READ OFF THE LOG, whether or not its applier
// has reached it.
//
// A node a peer re-anchored past stops before the first record of the new
// generation, so the eviction of that peer never reaches its rows — and that
// eviction is exactly what it must see for the peer's generation to stop
// being the fleet's. The last record on the node's eviction subject is its
// standing: an eviction, or the readmission that inverted one.
func TestANodesStandingIsReadOffTheLog(t *testing.T) {
	t.Parallel()
	log := newReanchorLog(nil)
	subject := probePrefix + ".eviction.node-x"
	put := func(evicts bool) {
		log.put(subject, fmt.Sprintf("op-%d", log.records()),
			[]byte(fmt.Sprintf(`{"evicts":%t}`, evicts)))
	}
	ask := func() (bool, bool) {
		t.Helper()
		evicted, found, err := standingsOn(t, evictingProbe{}, log, store.ReplicatedReader{}).Evicted(t.Context(), "node-x")
		if err != nil {
			t.Fatalf("Evicted: %v", err)
		}
		return evicted, found
	}
	if _, found := ask(); found {
		t.Fatal("a node never gated reads as having a standing")
	}
	put(true)
	if evicted, found := ask(); !found || !evicted {
		t.Fatalf("after its eviction the node reads evicted=%v found=%v", evicted, found)
	}
	put(false)
	if evicted, found := ask(); !found || evicted {
		t.Fatalf("after its readmission the node reads evicted=%v found=%v — the "+
			"LAST record is its standing", evicted, found)
	}
	// A DOMAIN WITH NO GATE has nothing to read.
	if _, found, err := standingsOn(t, probeDomain{}, log, store.ReplicatedReader{}).Evicted(t.Context(), "node-x"); err != nil || found {
		t.Fatalf("a domain with no eviction gate answered found=%v, %v", found, err)
	}
}

// standingsOn is nodes' standing on d's log beside the rows of db, nil for none.
func standingsOn(t *testing.T, d statelog.Domain, log statelog.StandingLog, db store.ReplicatedReader) *statelog.Standings {
	t.Helper()
	s, err := statelog.NewStandings(t.Context(), d, specOf(d), log, db)
	if err != nil {
		t.Fatalf("NewStandings: %v", err)
	}
	return s
}

// evictingProbe is the probe domain with an eviction gate on its log.
type evictingProbe struct {
	probeDomain
	probeGates
}

func (evictingProbe) EvictionSubject(node string) statelog.Subject {
	return statelog.Subject{Kind: "eviction", ID: node}
}

func (evictingProbe) Evicts(payload []byte) (statelog.NodeGate, error) {
	var body struct {
		Evicts bool                 `json:"evicts"`
		Stands *statelog.PeerStands `json:"stands"`
	}
	err := json.Unmarshal(payload, &body)
	return statelog.NodeGate{By: "ops", Evicts: body.Evicts, Stands: body.Stands}, err
}

// WHO OPENED EACH GENERATION IS READ OFF THE LOG, past what the register knows.
//
// A reanchor appends its record before it commits and before it publishes its
// position, so a node that died in between opened a generation no row names,
// and a later reanchor deriving that number from the register alone would lose
// to its record on every attempt. A trim takes the lowest numbers' records first, so a
// number with none says nothing of those above it.
//
// Mutation: stop at the first number no record opened.
func TestWhoOpenedEachGenerationIsReadOffTheLog(t *testing.T) {
	t.Parallel()
	log := newReanchorLog(nil)
	open := func(gen uint32, writer string) {
		rec, _, err := probeGeneration{keeps: true}.GenerationRecord(statelog.GenerationFacts{
			Generation: gen, Writer: writer,
		})
		if err != nil {
			t.Fatalf("encode generation %d: %v", gen, err)
		}
		log.put(probePrefix+"."+rec.Subject.String(), rec.OpID, rec.Payload)
	}
	open(2, "node-b")
	open(3, "node-c")
	open(5, "node-e")
	read := func(above uint32) map[uint32]string {
		t.Helper()
		got, err := statelog.GenerationOpeners(t.Context(), probeDomain{}, specOf(probeDomain{}),
			probeGeneration{keeps: true}, log, above)
		if err != nil {
			t.Fatalf("GenerationOpeners: %v", err)
		}
		return got
	}
	if got, want := read(1), map[uint32]string{2: "node-b", 3: "node-c", 5: "node-e"}; !maps.Equal(got, want) {
		t.Fatalf("above 1 = %v, want %v, across the numbers whose records are gone", got, want)
	}
	if got, want := read(2), map[uint32]string{3: "node-c", 5: "node-e"}; !maps.Equal(got, want) {
		t.Fatalf("above 2 = %v, want %v", got, want)
	}
	if got := read(5); len(got) != 0 {
		t.Fatalf("above 5 = %v, want nothing", got)
	}
	if got, err := statelog.GenerationOpeners(t.Context(), probeDomain{}, specOf(probeDomain{}),
		probeGeneration{keeps: false}, log, 1); err != nil || len(got) != 0 {
		t.Fatalf("a domain keeping no generation record = %v, %v, want nothing", got, err)
	}
}

// WHO DECIDED ABOUT A NODE'S ROWS IS FOUND PAST A NUMBER WITH NO RECORD: the reanchor that kept
// them can be two numbers on, the one between gone from the log.
//
// Mutation: stop at the first number no record opened.
func TestWhoDecidedAboutRowsIsFoundPastANumberWithNoRecord(t *testing.T) {
	t.Parallel()
	log := newReanchorLog(nil)
	open := func(gen uint32, writer string, through ...uint32) {
		rec, _, err := probeGeneration{keeps: true}.GenerationRecord(statelog.GenerationFacts{Generation: gen, Writer: writer,
			Inputs: statelog.ReanchorInputs{Through: through}})
		if err != nil {
			t.Fatalf("encode generation %d: %v", gen, err)
		}
		log.put(probePrefix+"."+rec.Subject.String(), rec.OpID, rec.Payload)
	}
	open(1, "node-b")
	seq := log.put(probePrefix+".edit.a", "op-a", []byte("{}"))
	open(3, "node-c", 1)
	_, _, stored, _, err := log.At(t.Context(), seq)
	if err != nil {
		t.Fatalf("read the record the rows stand at: %v", err)
	}
	spec := specOf(probeDomain{})
	writers, err := statelog.DecidedBy(t.Context(), probeDomain{}, spec, probeGeneration{keeps: true}, log, "node-d",
		statelog.Checkpoint{At: statelog.Position{Stream: spec.Name, Generation: 1, Seq: seq}, StoredAt: stored},
		statelog.ConsumedRecord{Generation: 1, Seq: seq, StoredAt: stored})
	if err != nil || !slices.Equal(writers, []string{"node-c"}) {
		t.Fatalf("DecidedBy = %v, %v, want node-c, whose reanchor went through generation 1", writers, err)
	}
}

// WHICH GENERATIONS A NODE'S ROWS WENT THROUGH is each whose opener on this log they
// consumed at that opener's own generation. A number alone is another history's too: two
// recoveries can each open generation 1. Rows that replayed a rebuilt log at 3 consumed the
// opener of its 2 there, and hold none of what it kept. One that is gone from the log hides
// none before it.
//
// Mutations: list every generation the rows name; take a record at the opener's sequence for
// it; look for the opener at the rows' later generations; stop at the first one missing.
func TestTheGenerationsRowsWentThroughAreThoseWhoseOpenersTheyConsumed(t *testing.T) {
	t.Parallel()
	log, h := newReanchorLog(nil), newApplyHarness(t, probeDomain{})
	open := func(gen uint32) statelog.ConsumedRecord {
		t.Helper()
		rec, _, err := probeGeneration{keeps: true}.GenerationRecord(statelog.GenerationFacts{Generation: gen, Writer: "node-b"})
		if err != nil {
			t.Fatalf("encode generation %d: %v", gen, err)
		}
		seq := log.put(probePrefix+"."+rec.Subject.String(), rec.OpID, rec.Payload)
		_, _, stored, _, err := log.At(t.Context(), seq)
		if err != nil {
			t.Fatalf("read generation %d's record: %v", gen, err)
		}
		return statelog.ConsumedRecord{Generation: gen, Seq: seq, StoredAt: stored}
	}
	first, replayed, another, last := open(1), open(2), open(4), open(6)
	replayed.Generation = 3
	another.StoredAt = another.StoredAt.Add(-time.Hour)
	gone := statelog.ConsumedRecord{Generation: 5, Seq: 40, StoredAt: reanchorCreated}
	for _, held := range []statelog.ConsumedRecord{first, replayed, another, gone, last} {
		if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`,
				probeStream, statelog.Position{Stream: probeStream, Generation: held.Generation, Seq: held.Seq}.Packed(),
				store.EncodeTime(held.StoredAt))
			return err
		}); err != nil {
			t.Fatalf("name %+v: %v", held, err)
		}
	}
	for upTo, want := range map[uint32][]uint32{6: {0, 1, 6}, 5: {0, 1}, 1: {0, 1}, 0: {0}, 9: {0, 1, 6}} {
		got, err := statelog.WentThrough(t.Context(), h.estate, probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, log, upTo)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("up to %d the rows went through %v (%v), want %v", upTo, got, err, want)
		}
	}
}

// probeBody is the probe domain's record at seq, as the fake log holds it.
func probeBody(t *testing.T, seq uint64, opID string) []byte {
	t.Helper()
	body, err := json.Marshal(env(seq, "edit", fmt.Sprint(seq), opID, nil))
	if err != nil {
		t.Fatalf("encode the record at %d: %v", seq, err)
	}
	return body
}

// holdRecord seeds the fixture's rows with the record the fake log holds at
// seq, applied under opID at generation 1 — what a node that applied it holds
// in its operation ledger.
func holdRecord(t *testing.T, db store.ReplicatedHandle, seq uint64, opID string) {
	t.Helper()
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `SELECT 1 FROM probe_ops LIMIT 1`); err != nil {
			if _, err := tx.ExecContext(t.Context(), probeDDL); err != nil {
				return err
			}
		}
		at := statelog.Position{Stream: probeStream, Generation: 1, Seq: seq}
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO probe_ops (op_id, subject, position, applied_at, stored_at)
			VALUES (?, 'object.x', ?, 0, ?)`, opID, at.Packed(),
			store.EncodeTime(reanchorCreated.Add(time.Duration(seq)*time.Second)))
		return err
	}); err != nil {
		t.Fatalf("hold the record at %d: %v", seq, err)
	}
}

// A RESTORED REANCHOR FOLLOWS THE LOG FROM ONE BELOW ITS OWN RECORD, AND
// WALKS WHAT LANDED BEFORE IT.
//
// A copy-age node whose fence is not yet established can write between the
// reading of the end and the append. At the end as read, the checkpoint would
// put that record at the new generation on top of these rows. So nothing lands
// before it is named, whatever the operator's word: that was given before it.
// Once it is, the checkpoint goes one below the generation record.
func TestARestoredReanchorFollowsFromOneBelowItsOwnRecord(t *testing.T) {
	t.Parallel()
	stage := func(t *testing.T) (*reanchorFixture, statelog.ReanchorInputs) {
		t.Helper()
		f := newReanchorFixture(t)
		seedCursor(t, f.estate, probeStream,
			statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, reanchorCreated)
		in := reanchorInputs()
		in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
		in.FirstSeq, in.LastSeq = 1, 7_000
		f.log.seq = 6_999
		f.log.put("probe.object.last", "op-last", probeBody(t, 7_000, "op-last"))
		holdRecord(t, f.estate, 7_000, "op-last")
		// THE WRITE BETWEEN THE READING AND THE APPEND, by a copy-age node.
		f.log.put("probe.object.late", "op-late", probeBody(t, 7_001, "op-late"))
		return f, in
	}

	t.Run("without the operator's word", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed())
		if !errors.Is(err, statelog.ErrReanchorRefused) ||
			!strings.Contains(err.Error(), "op-late") || !strings.Contains(err.Error(), "discard") {
			t.Fatalf("Reanchor over a record landed before its own = %v, want a "+
				"refusal naming it", err)
		}
		if f.log.seq != 7_001 {
			t.Fatalf("a refused reanchor left the log at %d, want none of its records on it", f.log.seq)
		}
		if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != 1 {
			t.Fatalf("a refused reanchor moved the checkpoint to %s", at)
		}
		if len(f.consumer.after) != 0 {
			t.Fatalf("a refused reanchor moved the consumer to %v", f.consumer.after)
		}
	})

	// THE BROKER LOST IT: what it wrote is named by nobody, so the word does not cover it.
	t.Run("over a record lost since, with it", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		f.log.forget(7_001)
		guard := confirmed()
		guard.Discard = true
		_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
		if said, _ := statelog.Tell(err); !strings.Contains(said, "holds no record at 7001") || !strings.Contains(said, "Nothing was committed") {
			t.Fatalf("Reanchor over a record lost before its own = %v, want what works for it said", err)
		}
		if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != 1 || len(f.consumer.after) != 0 {
			t.Fatalf("a stopped reanchor moved the checkpoint to %s and the consumer to %v", at, f.consumer.after)
		}
	})

	t.Run("with it", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		guard := confirmed()
		guard.Discard = true
		if _, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard); !errors.Is(err, statelog.ErrReanchorRefused) ||
			!strings.Contains(err.Error(), "op-late") || f.log.seq != 7_001 {
			t.Fatalf("on a word from before the record = %v with the log at %d, want it named and nothing landed", err, f.log.seq)
		}
		in.LastSeq, in.Unheld = 7_001, &statelog.TailRecord{Seq: 7_001, Kind: "edit", Subject: "object.late", OpID: "op-late"}
		plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
		if err != nil {
			t.Fatalf("Reanchor with the discard flag: %v", err)
		}
		// The generation record landed at 7002, above the late write.
		if plan.Cursor != 7_001 || plan.Discarded == nil || plan.Discarded.Seq != 7_001 {
			t.Fatalf("the plan is %+v, want the checkpoint at 7001, one below the "+
				"generation record, discarding the record there", plan)
		}
		if at, _ := cursorOf(t, f.estate, probeStream); at.Seq != 7_001 || at.Generation != 2 {
			t.Fatalf("the checkpoint is at %s, want generation 2 at 7001", at)
		}
		if len(f.consumer.after) != 1 || f.consumer.after[0] != 7_001 {
			t.Fatalf("the consumer resumes after %v, want 7001 — the late write "+
				"would be applied at the new generation", f.consumer.after)
		}
	})
}

// A RE-RUN OF AN INTERRUPTED RESTORED REANCHOR FINISHES BELOW ITS OWN RECORD.
//
// The first attempt appended its generation record and failed before its
// checkpoint committed. The re-run reads the log's end after that record, and
// its inputs name the record as its own (ReanchorInputs.Opened): the
// transition races its own record, finds it, and puts the checkpoint one below
// it, where the resumed applier applies it first. At the end as read, the
// record would sit below the checkpoint and be applied nowhere.
func TestARerunOfAnInterruptedRestoredReanchorFinishesBelowItsOwnRecord(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, reanchorCreated)
	f.log.seq = 6_999
	f.log.put("probe.object.last", "op-last", probeBody(t, 7_000, "op-last"))
	holdRecord(t, f.estate, 7_000, "op-last")
	// THE FIRST ATTEMPT: its record at 7001, and its consumer reset failed.
	deps := f.deps(probeDomain{})
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.FirstSeq, in.LastSeq = 1, 7_000
	f.consumer.fail = errors.New("the caller gave up")
	if _, err := statelog.Reanchor(t.Context(), deps, in, confirmed()); err == nil {
		t.Fatal("the first attempt succeeded, so nothing here is a re-run")
	}
	f.consumer.fail = nil
	// AND A RECORD AFTER IT — the log moved on before the re-run read it.
	f.log.put("probe.barrier.b", "op-barrier", []byte(`{"kind":"barrier"}`))

	in.LastSeq, in.Opened = 7_002, 7_001
	if which, cursor, err := in.Case(); err != nil || which != statelog.ReanchorRestored ||
		cursor != 7_000 {
		t.Fatalf("the re-run's case is (%q, %d, %v), want restored at 7000, one "+
			"below its own record", which, cursor, err)
	}
	plan, err := statelog.Reanchor(t.Context(), deps, in, confirmed())
	if err != nil {
		t.Fatalf("the re-run: %v", err)
	}
	if plan.Cursor != 7_000 || plan.Discarded != nil {
		t.Fatalf("the re-run's plan is %+v, want the checkpoint at 7000 discarding "+
			"nothing — its own record is not a record written after the restore", plan)
	}
	if at, _ := cursorOf(t, f.estate, probeStream); at.Seq != 7_000 || at.Generation != 2 {
		t.Fatalf("the checkpoint is at %s, want generation 2 at 7000", at)
	}
}

// A REANCHOR FINISHES AFTER ITS CALLER HAS GONE.
//
// Once the generation record is on the log the generation is open, and every
// later step is what makes this node the one the fleet continues from. The
// operator's CLI waits a bounded time and the API runs this on the request's
// context, so on the caller's context a client giving up would cancel the
// consumer's rebuild halfway and leave the generation open with nothing
// committed. The steps after the append run on a context of their own.
func TestAReanchorFinishesAfterItsCallerHasGone(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	in := reanchorInputs()
	in.FirstSeq = 42
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.log.landed = cancel
	plan, err := statelog.Reanchor(ctx, f.deps(probeDomain{}), in, confirmed())
	if err != nil {
		t.Fatalf("a reanchor whose caller gave up after the append = %v, want it "+
			"finished", err)
	}
	if ctx.Err() == nil {
		t.Fatal("the caller's context was never cancelled, so nothing here was checked")
	}
	if len(f.consumer.ctxErr) != 1 || f.consumer.ctxErr[0] != nil {
		t.Fatalf("the consumer was rebuilt under a context reporting %v, want a "+
			"live one", f.consumer.ctxErr)
	}
	if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != plan.Generation {
		t.Fatalf("the checkpoint is at %s, want generation %d committed", at, plan.Generation)
	}
}

// A RESTORED REANCHOR'S LOWER GENERATIONS AFTER ITS RECORD ARE VOID, AND THE
// RULE TRAVELS WITH THE CHECKPOINT.
//
// Until its applier reaches the generation record or its heartbeat reads the
// fleet's generation, a copy-age node goes on writing in its old generation,
// from rows the reanchor did not keep. The applier stops only on a HIGHER
// generation and the abandoned range excludes the rows' own, so those records
// would apply on the kept rows. The checkpoint says where the reanchor's record
// is, and every lower-generation record after it is void: consumed, applied
// into no row. New-generation records, the generation record included, apply.
// The rule is on the checkpoint row, so a peer adopting the snapshot before
// the re-anchoring node got past them voids them too.
func TestARestoredReanchorsLowerGenerationsAfterItsRecordAreVoid(t *testing.T) {
	t.Parallel()

	// THE TRANSITION WRITES THE RULE: the restored case, its record at 7001.
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream,
		statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, reanchorCreated)
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.FirstSeq, in.LastSeq = 1, 7_000
	f.log.seq = 6_999
	f.log.put("probe.object.last", "op-last", probeBody(t, 7_000, "op-last"))
	holdRecord(t, f.estate, 7_000, "op-last")
	plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed())
	if err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	if plan.StaleAfter != 7_001 {
		t.Fatalf("the plan voids old-generation records after %d, want 7001 — its generation record", plan.StaleAfter)
	}
	if got, want := reanchorsOf(t, f.estate), []string{"1 to 2, stale after 7001"}; !slices.Equal(got, want) {
		t.Fatalf("the rows stand after the reanchors %v, want %v", got, want)
	}

	// THE APPLIER VOIDS THEM, over a checkpoint carrying the rule.
	h := newApplyHarness(t, probeDomain{})
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, 2, 10, ?, ?, '[]')`,
			probeStream, store.EncodeTime(reanchorCreated), store.EncodeTime(reanchorCreated))
		return err
	}); err != nil {
		t.Fatalf("seed the checkpoint: %v", err)
	}
	placeReanchor(t, h.estate, 2, 1, 11, statelog.Opener{})
	stamped := func(seq uint64, id string, gen uint32) statelog.Envelope {
		e := env(seq, "edit", id, "op-"+id, nil)
		e.Gen = gen
		return e
	}
	h.fetch.offer(11, stamped(11, "generation", 2))
	h.fetch.offer(12, stamped(12, "copy-age", 1))
	h.fetch.offer(13, stamped(13, "current", 2))
	if err := h.run(13); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.applier.mu.Lock()
	applied := slices.Clone(h.applier.applied)
	h.applier.mu.Unlock()
	want := []statelog.Position{
		{Stream: probeStream, Generation: 2, Seq: 11},
		{Stream: probeStream, Generation: 2, Seq: 13},
	}
	if !slices.Equal(applied, want) {
		t.Fatalf("applied %v, want %v — a record a copy-age node wrote in the old "+
			"generation after the reanchor's record was applied on top of the "+
			"rows it kept, or a record of the new generation was not", applied, want)
	}
}

// A RESTORED CHECKPOINT'S RULE TRAVELS IN A SNAPSHOT.
//
// A peer that adopts the re-anchoring node's snapshot before either got past the
// records a copy-age node wrote in the old generation follows the log from the
// same checkpoint, and must void them too, so every artefact carries the
// reanchor's row beside the checkpoint's.
func TestARestoredCheckpointsRuleTravelsInASnapshot(t *testing.T) {
	t.Parallel()
	h := newJoinHarnessFrom(t, joinDonor{seed: func(t *testing.T, db store.ReplicatedHandle) {
		placeReanchor(t, db, 1, 0, 4201, statelog.Opener{})
	}})
	if _, err := h.adopter(t).Join(t.Context()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if got, want := reanchorsOf(t, h.joinEstate), []string{"0 to 1, stale after 4201"}; !slices.Equal(got, want) {
		t.Fatalf("the adopted rows stand after the reanchors %v, want the donor's %v", got, want)
	}
}

// A GENERATION'S AUTHOR IS READ ONE WAY FOR EVERY DOMAIN.
//
// Every domain's generation record names the party a reanchor's facts name,
// and the audit feed reads them side by side, so one rule
// ([statelog.GenerationFacts.Author]) reads them all and each domain's own
// test holds its record to it. A kind outside the actor vocabulary (a
// principal's word among them) is an operator; an operator with no credential
// acts under its own login, so its name is its credential, and nobody else's
// is; a name of only spaces names nobody, which is the node, as an empty one.
//
// Mutations: read `person` as an actor kind, give every kind its name as its
// credential, or test the name untrimmed, and a case fails.
func TestAGenerationsAuthorIsReadOneWayForEveryDomain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		facts statelog.GenerationFacts
		want  iam.Actor
		named bool
	}{
		"a person acting as their seat, through a token": {
			facts: statelog.GenerationFacts{By: "eng", ByKind: iam.ActorHuman,
				OperatorID: "pat:founder"},
			want:  iam.Actor{Name: "eng", Kind: iam.ActorHuman, OperatorID: "pat:founder"},
			named: true,
		},
		"a seat acting as itself": {
			facts: statelog.GenerationFacts{By: "eng", ByKind: iam.ActorAgent},
			want:  iam.Actor{Name: "eng", Kind: iam.ActorAgent},
			named: true,
		},
		"the engine": {
			facts: statelog.GenerationFacts{By: "engine", ByKind: iam.ActorSystem},
			want:  iam.Actor{Name: "engine", Kind: iam.ActorSystem},
			named: true,
		},
		"a principal's word is no actor kind": {
			facts: statelog.GenerationFacts{By: "eng", ByKind: iam.ActorKind(iam.KindPerson)},
			want:  iam.Actor{Name: "eng", Kind: iam.ActorOperator, OperatorID: "eng"},
			named: true,
		},
		"a service account acting as itself": {
			facts: statelog.GenerationFacts{By: "ci:release", ByKind: iam.ActorOperator},
			want: iam.Actor{Name: "ci:release", Kind: iam.ActorOperator,
				OperatorID: "ci:release"},
			named: true,
		},
		"a Tier A token, recorded as the operator it is": {
			facts: statelog.GenerationFacts{By: "token:ops", ByKind: iam.ActorOperator},
			want: iam.Actor{Name: "token:ops", Kind: iam.ActorOperator,
				OperatorID: "token:ops"},
			named: true,
		},
		"an operator beside the credential it acted through": {
			facts: statelog.GenerationFacts{By: "jane.doe", ByKind: iam.ActorOperator,
				OperatorID: "session:abc"},
			want: iam.Actor{Name: "jane.doe", Kind: iam.ActorOperator,
				OperatorID: "session:abc"},
			named: true,
		},
		"a kind this build does not know": {
			facts: statelog.GenerationFacts{By: "jane.doe", ByKind: "daemon"},
			want: iam.Actor{Name: "jane.doe", Kind: iam.ActorOperator,
				OperatorID: "jane.doe"},
			named: true,
		},
		"nobody named":             {facts: statelog.GenerationFacts{}},
		"a name of spaces":         {facts: statelog.GenerationFacts{By: "  ", ByKind: iam.ActorHuman}},
		"nobody named, but a kind": {facts: statelog.GenerationFacts{ByKind: iam.ActorOperator}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.facts.Writer = "node-a"
			got, named := tc.facts.Author()
			if named != tc.named || got != tc.want {
				t.Errorf("Author() = (%+v, %v), want (%+v, %v)", got, named,
					tc.want, tc.named)
			}
		})
	}
}
