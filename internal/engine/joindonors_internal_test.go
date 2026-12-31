package engine

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A JOIN NAMES EVERY NODE THAT CAN DONATE, AND ONLY THOSE. The collection
// ends on the last donor named, so an unnamed node that can offer (a DRAINING
// one, which gives up its presence first but serves its donor until its state
// log stops) has its offer dropped whenever it lands second; a named node that
// cannot answer (this node at boot, its donor not started) costs the window.
// A row is judged by the instant the register took it, on the register's own
// clock, never by its writer's stamp nor the joiner's clock ([donorRowFresh]).
func TestAJoinNamesEveryNodeThatCanDonate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	stored := coord.StoredOn[coord.InPositions]
	// A row written and stored age ago, on clocks that agree.
	holds := func(id string, age time.Duration) coord.NodePositions {
		return coord.NodePositions{NodeID: id, At: now.Add(-age), StoredAt: stored(now.Add(-age)), SnapshotBytes: 4096}
	}
	empty := func(id string, age time.Duration) coord.NodePositions {
		return coord.NodePositions{NodeID: id, At: now.Add(-age), StoredAt: stored(now.Add(-age))}
	}
	cases := map[string]struct {
		ownServing bool
		live       []string
		rows       []coord.NodePositions
		unread     []coord.NodePositions
		want       []string
	}{
		"every live data node, whether or not its row names an artefact": {
			ownServing: true,
			live:       []string{"joiner", "peer"},
			rows:       []coord.NodePositions{empty("peer", 0)},
			want:       []string{"joiner", "peer"},
		},
		"a draining node, off its fresh row, with no presence": {
			ownServing: true,
			live:       []string{"joiner"},
			rows:       []coord.NodePositions{holds("draining", statelog.PositionHeartbeat)},
			want:       []string{"draining", "joiner"},
		},
		"a row naming an artefact by a log's snapshot instant alone": {
			ownServing: true,
			live:       []string{"joiner"},
			rows: []coord.NodePositions{{NodeID: "draining", At: now, StoredAt: stored(now),
				Domains: map[string]coord.DomainPosition{
					"tracker": {SnapshotAt: now.Add(-time.Hour)},
				}}},
			want: []string{"draining", "joiner"},
		},
		"a draining node whose clock stands behind, off a row the store took just now": {
			ownServing: true,
			live:       []string{"joiner"},
			rows: []coord.NodePositions{{NodeID: "behind", SnapshotBytes: 4096,
				At: now.Add(-90 * time.Second), StoredAt: stored(now.Add(-5 * time.Second))}},
			want: []string{"behind", "joiner"},
		},
		"not a row the register took past the fresh bound, however fresh its writer's stamp": {
			ownServing: true,
			live:       []string{"joiner"},
			rows: []coord.NodePositions{{NodeID: "gone", SnapshotBytes: 4096,
				At: now, StoredAt: stored(now.Add(-(donorRowFresh + time.Second)))}},
			want: []string{"joiner"},
		},
		"a row the register took inside the fresh bound, however old its writer's stamp": {
			ownServing: true,
			live:       []string{"joiner"},
			rows: []coord.NodePositions{{NodeID: "ahead", SnapshotBytes: 4096,
				At: now.Add(-3 * time.Hour), StoredAt: stored(now.Add(-(donorRowFresh - time.Second)))}},
			want: []string{"ahead", "joiner"},
		},
		"a row read with no stored instant": {
			ownServing: true,
			live:       []string{"joiner"},
			rows: []coord.NodePositions{{NodeID: "unstamped", SnapshotBytes: 4096,
				At: now.Add(-3 * time.Hour)}},
			want: []string{"joiner", "unstamped"},
		},
		// WHAT A ROW THAT CAN'T BE READ NAMES NOBODY KNOWS: a newer build that drains is waited for, a dead node isn't.
		"a row that can't be read and that the register took just now, not an old one": {
			ownServing: true,
			live:       []string{"joiner"},
			unread: []coord.NodePositions{{NodeID: "newer", StoredAt: stored(now.Add(-5 * time.Second))},
				{NodeID: "gone", StoredAt: stored(now.Add(-(donorRowFresh + time.Second)))}},
			want: []string{"joiner", "newer"},
		},
		"not a fresh row naming no artefact": {
			ownServing: true,
			live:       []string{"joiner"},
			rows:       []coord.NodePositions{empty("idle", 0)},
			want:       []string{"joiner"},
		},
		"not this node while its own donor is not serving, live or not": {
			live: []string{"joiner", "peer"},
			rows: []coord.NodePositions{holds("joiner", 0)},
			want: []string{"peer"},
		},
		"this node while its donor serves, with no presence and no row": {
			ownServing: true,
			want:       []string{"joiner"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			live := make([]statelog.Presence, 0, len(tc.live))
			for _, id := range tc.live {
				live = append(live, statelog.Presence{NodeID: id})
			}
			got := joinDonors(coord.StoreNowOn[coord.InPositions](now), "joiner", tc.ownServing, live, tc.rows, tc.unread)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("joinDonors = %v, want %v", got, tc.want)
			}
		})
	}
}

// A JOIN COLLECTS A DRAINING NODE'S OFFER, in a rolling upgrade's fleet: the
// joiner is the one live data node and its own donor declines at once, while
// the draining node, with no presence but a fresh row naming its artefact,
// answers a moment after the decline. Named from presence alone the
// collection ends on the decline and drops the only offer.
func TestAJoinCollectsADrainingNodesOffer(t *testing.T) {
	t.Parallel()
	broker := joinBroker(t)
	nc, err := nats.Connect("", nats.InProcessServer(broker))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	leases := coordmemory.New()
	claimPresences(t, leases, map[string][]string{"joiner": {"data"}})
	register := coordmemory.NewFleet()
	if err = register.PutPositions(t.Context(), coord.NodePositions{
		NodeID: "draining", At: time.Now().UTC(), SnapshotBytes: 4096,
	}); err != nil {
		t.Fatalf("PutPositions: %v", err)
	}
	e := &Engine{backends: &Backends{Coord: leases}}
	s := &stateLog{nodeID: "joiner", fleet: register}

	// THIS NODE'S OWN DONOR, serving and holding nothing.
	own, err := statelog.NewDonor(statelog.DonorDeps{
		NodeID: "joiner",
		Dial: func(context.Context) (*nats.Conn, error) {
			return nats.Connect("", nats.InProcessServer(broker))
		},
		Newest: func() (statelog.Manifest, bool) { return statelog.Manifest{}, false },
		Path:   func(statelog.Manifest) string { return "" },
		Holds:  holdsNothing,
	})
	if err != nil {
		t.Fatalf("NewDonor: %v", err)
	}
	serving, stopServing := context.WithCancel(t.Context())
	served := make(chan struct{})
	go func() { defer close(served); _ = own.Serve(serving) }()
	t.Cleanup(func() { stopServing(); <-served })
	s.donor.Store(own)
	deadline := time.Now().Add(10 * time.Second)
	for !own.Serving() {
		if time.Now().After(deadline) {
			t.Fatal("the premise: this node's own donor never began serving")
		}
		time.Sleep(time.Millisecond)
	}

	// THE DRAINING NODE, answering after the decline.
	const late = 200 * time.Millisecond
	offer, err := json.Marshal(statelog.Offer{
		Donor: "draining", Fetch: statelog.SubjectFetchPrefix + "draining",
		Manifest: statelog.Manifest{NodeID: "draining", Bytes: 4096},
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	sub, err := nc.Subscribe(statelog.SubjectOffer, func(msg *nats.Msg) {
		time.Sleep(late)
		_ = msg.Respond(offer)
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	named, err := e.joinExpectation(s)(t.Context())
	if err != nil {
		t.Fatalf("the join's expectation: %v", err)
	}
	if want := []string{"draining", "joiner"}; !slices.Equal(named, want) {
		t.Errorf("the join waits for %v, want %v: a draining node holding an "+
			"artefact is a donor whatever its presence says", named, want)
	}
	started := time.Now()
	offers, err := statelog.CollectOffers(t.Context(), nc,
		statelog.OfferRequest{NodeID: "joiner"}, statelog.OfferWindow, named...)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("CollectOffers: %v", err)
	}
	if len(offers) != 1 || offers[0].Donor != "draining" {
		t.Fatalf("offers = %+v, want the draining node's: the collection ended "+
			"on this node's own decline, before the only offer there was", offers)
	}
	// AND ON THAT OFFER rather than the window: half of it separates the two.
	if took >= statelog.OfferWindow/2 {
		t.Fatalf("the collection took %v: it waited out the %v window rather "+
			"than ending on the last donor it named", took, statelog.OfferWindow)
	}
}

// joinBroker is an in-process broker with no listener, shut down with the
// test.
func joinBroker(t *testing.T) *server.Server {
	t.Helper()
	ns, err := server.NewServer(&server.Options{
		ServerName: "engine-join",
		Port:       -1,
		DontListen: true,
	})
	if err != nil {
		t.Fatalf("configure the broker: %v", err)
	}
	go ns.Start()
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})
	if !ns.ReadyForConnections(30 * time.Second) {
		t.Fatal("the broker did not become ready")
	}
	return ns
}

// WHETHER SOMEBODY HAS TO ACT IS READ OFF WHAT THE DONORS ANSWERED: a peer that
// has just re-anchored has no usable artefact for as long as its copy takes, and
// one that never will has none either.
//
// Mutation: read every no-offer as nobody donating, and an ordinary reanchor
// raises an alarm on every other node; count any decline as a snapshot to come,
// and a node whose donor cannot take one waits in silence; or say of a snapshot that
// a log left that this node couldn't install it.
func TestAJoinWithNoSnapshotSaysWhetherOneIsComing(t *testing.T) {
	t.Parallel()
	const domain, other, days, untouched = "tracker", "knowledge_base", "usage", "chat"
	live := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	holds := func(generations map[string]uint32) coord.NodePositions {
		row := coord.NodePositions{NodeID: "holder", Domains: map[string]coord.DomainPosition{}}
		for name, generation := range generations {
			row.Domains[name] = coord.DomainPosition{Generation: generation, StreamCreatedAt: live}
		}
		return row
	}
	needed := map[string]uint32{domain: 2, other: 1, days: 3, untouched: 0}
	holder := func(skip statelog.SkipReason) coord.NodePositions {
		row := holds(needed)
		row.SnapshotSkip = string(skip)
		return row
	}
	passed := coord.NodePositions{NodeID: "passed-too",
		Domains: map[string]coord.DomainPosition{
			domain: {Generation: 1, StreamCreatedAt: live}, other: {Generation: 1, StreamCreatedAt: live},
			days: {Generation: 3, StreamCreatedAt: live}, untouched: {StreamCreatedAt: live}}}
	unready := func(nodes ...string) *statelog.NoOffer { return &statelog.NoOffer{Unready: nodes} }
	on := func(stream time.Time) coord.NodePositions {
		row := holder("")
		at := row.Domains[domain]
		at.StreamCreatedAt = stream
		row.Domains[domain] = at
		return row
	}
	for name, tc := range map[string]struct {
		none  *statelog.NoOffer
		rows  []coord.NodePositions
		waits statelog.StopCause
	}{
		"nobody answered": {&statelog.NoOffer{}, []coord.NodePositions{holder("")}, statelog.StopNoDonor},
		"only a node the reanchor passed as well": {unready("passed-too"),
			[]coord.NodePositions{holder(""), passed}, statelog.StopNoDonor},
		// AN ARTEFACT IS TAKEN WHOLE. Two nodes that each re-anchored a log refuse
		// each other's for good, and so does a node whose own copy of a log every
		// node re-anchors for itself is at another generation.
		"a holder behind on another log": {unready("holder"),
			[]coord.NodePositions{holds(map[string]uint32{domain: 2, other: 0, days: 3, untouched: 0})}, statelog.StopNoDonor},
		"a holder at another generation of the usage days": {unready("holder"),
			[]coord.NodePositions{holds(map[string]uint32{domain: 2, other: 1, days: 4, untouched: 0})}, statelog.StopNoDonor},
		// ONE NOBODY EVER RE-ANCHORED, whose missing entry reads as generation 0 too.
		"a holder that does not run one of the logs": {unready("holder"),
			[]coord.NodePositions{holds(map[string]uint32{domain: 2, other: 1, days: 3})}, statelog.StopNoDonor},
		// THE NUMBER ASKED FOR, of the stream the log had before it was built again.
		"a holder on a stream that was deleted": {unready("holder"),
			[]coord.NodePositions{on(live.Add(-time.Hour))}, statelog.StopNoDonor},
		"a holder on the live stream":       {unready("holder"), []coord.NodePositions{on(live)}, ""},
		"a node the register does not hold": {unready("holder"), nil, statelog.StopNoDonor},
		"a donor at its transfer limit":     {&statelog.NoOffer{Busy: true}, nil, ""},
		"an artefact that did not survive": {&statelog.NoOffer{Unfit: true},
			[]coord.NodePositions{holder("")}, statelog.StopNotInstalled},
		"one that did not, and a donor at its limit": {&statelog.NoOffer{Unfit: true, Busy: true}, nil, ""},
		// ITS DONOR'S ROWS HOLD ALL THIS NODE'S DO, so its next would do where another's never will.
		"one that did not, beside a donor that lacks this node's records": {
			&statelog.NoOffer{Unfit: true, NotHeld: []string{domain}}, nil, statelog.StopNotInstalled},
		// A SNAPSHOT THAT A LOG LEFT IS OFFERED TO NOBODY, so it hides neither that there is none nor what keeps this
		// node from another's.
		"one that a log left": {&statelog.NoOffer{Left: true}, nil, statelog.StopNoDonor},
		"one that a log left, beside a donor that lacks this node's records": {
			&statelog.NoOffer{Left: true, NotHeld: []string{domain}}, nil, statelog.StopUndecided},

		"the peer's loop has not said":      {unready("holder"), []coord.NodePositions{holder("")}, ""},
		"it is catching up":                 {unready("holder"), []coord.NodePositions{holder(statelog.SkipLagging)}, ""},
		"it is starting":                    {unready("holder"), []coord.NodePositions{holder(statelog.SkipUnhydrated)}, ""},
		"a beat hasn't judged its new rows": {unready("holder"), []coord.NodePositions{holder(statelog.SkipUnjudged)}, ""},
		"it counted nobody to donate to":    {unready("holder"), []coord.NodePositions{holder(statelog.SkipSoleNode)}, ""},
		"it holds one too young to retake":  {unready("holder"), []coord.NodePositions{holder(statelog.SkipRecent)}, ""},
		"a later reanchor passed it, and it adopts by itself": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipGenerationPassed)}, ""},
		// OF ANOTHER LOG: the reanchor that brought it here dropped the reason it
		// had before ([stateLog.forgetSkip]).
		"another of its logs ends below its rows": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipAheadOfLog)}, statelog.StopNoDonor},
		"another of its logs diverged": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipLogDiverged)}, statelog.StopNoDonor},
		"another of its logs ends before what it had read": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipReadBefore)}, statelog.StopNoDonor},
		"another of its logs was built again": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipRecreated)}, statelog.StopNoDonor},
		"its copies fail": {unready("holder"), []coord.NodePositions{holder(statelog.SkipFailed)}, statelog.StopNoDonor},
		"its volume is full": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipInsufficientSpace)}, statelog.StopNoDonor},
		"it holds records it cannot decode": {unready("holder"),
			[]coord.NodePositions{holder(statelog.SkipDeferred)}, statelog.StopNoDonor},
		"a reason from a newer build": {unready("holder"),
			[]coord.NodePositions{holder("licence_expired")}, statelog.StopNoDonor},
	} {
		need := joinNeed{passed: []string{domain}, rows: tc.rows,
			want: statelog.OfferRequest{Generations: needed, StreamCreatedAt: map[string]time.Time{domain: live}}}
		if got := need.unanswered(tc.none).waits(); got != tc.waits {
			t.Errorf("%s: the node waits over %q, want %q", name, got, tc.waits)
		}
	}
	// EVERY REASON IS JUDGED ABOVE, so a new one is decided rather than defaulted.
	if got := len(statelog.SkipReasons); got != 13 {
		t.Errorf("%d reasons a node takes no snapshot, want the 13 judged here", got)
	}
	if got := joinUnable.waits(); got != statelog.StopNotInstalled {
		t.Errorf("a fault of this node's own waits over %q, want %q", got, statelog.StopNotInstalled)
	}
	at40 := func(skip statelog.SkipReason) coord.NodePositions {
		row := holder(skip)
		at := row.Domains[domain]
		at.Seq = 40
		row.Domains[domain] = at
		return row
	}
	// A NODE BEHIND waits only for a peer whose rows cover all it lacks, and that takes
	// snapshots: what such a peer copies next is one to adopt.
	for name, tc := range map[string]struct {
		needs uint64
		row   coord.NodePositions
		want  joinOutcome
	}{
		"its rows cover it":              {needs: 40, row: at40(""), want: joinDonorUnready},
		"its rows stop short":            {needs: 41, row: at40(""), want: joinNoDonor},
		"they cover it, its copies fail": {needs: 40, row: at40(statelog.SkipFailed), want: joinNoDonor},
	} {
		below := joinNeed{behind: []string{domain}, rows: []coord.NodePositions{tc.row}, want: statelog.OfferRequest{
			Need: map[string]uint64{domain: tc.needs}, Generations: needed, StreamCreatedAt: map[string]time.Time{domain: live}}}
		if got := below.unanswered(unready("holder")); got != tc.want {
			t.Errorf("a node behind, %s: ended %q, want %q", name, got, tc.want)
		}
	}
	// THE USAGE LOG GIVES UP WHAT IT LOST once a few asks found no peer with a snapshot. One that a log left is one.
	behind := joinNeed{behind: []string{days}}
	for _, tc := range []struct {
		none *statelog.NoOffer
		want joinOutcome
	}{
		{&statelog.NoOffer{Left: true}, joinUnfit},
		{&statelog.NoOffer{Left: true, NotHeld: []string{days}}, joinKeptOut},
		{&statelog.NoOffer{}, joinNoDonor},
	} {
		if got := behind.unanswered(tc.none); got != tc.want {
			t.Errorf("a node behind, answered by %+v: ended %q, want %q", tc.none, got, tc.want)
		}
	}
}
