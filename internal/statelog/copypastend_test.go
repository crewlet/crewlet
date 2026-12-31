package statelog_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A COPY PAST ITS LOG'S END IS TOLD APART from one the log goes on from, whether or not it says
// which record it stands on: whoever installed it would apply nothing that is written up to there.
//
// Mutations: take it for one nothing can be compared with; take a copy AT the end for past it.
func TestACopyPastItsLogsEndIsToldApart(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	log := &timedLog{first: 1, last: 9, stored: map[uint64]time.Time{9: base}}
	for name, c := range map[string]struct {
		at   statelog.DomainPosition
		want statelog.CopyStanding
	}{
		"at the end":                      {statelog.DomainPosition{Seq: 9, CheckpointStoredAt: base}, statelog.CopyFollows},
		"at the end, of another record":   {statelog.DomainPosition{Seq: 9, CheckpointStoredAt: base.Add(time.Hour)}, statelog.CopyDiverged},
		"past the end":                    {statelog.DomainPosition{Seq: 10, CheckpointStoredAt: base}, statelog.CopyPastEnd},
		"past the end, naming no record":  {statelog.DomainPosition{Seq: 10}, statelog.CopyPastEnd},
		"before the first record of all":  {statelog.DomainPosition{}, statelog.CopyFollows},
		"below the end, naming no record": {statelog.DomainPosition{Seq: 9}, statelog.CopyFollows},
	} {
		got, err := statelog.StandingOfCopy(t.Context(), log, c.at, statelog.LogEnds{First: log.first, Last: log.last}, nil)
		if err != nil || got != c.want || !got.Valid() {
			t.Errorf("a copy %s stands %q (%v), want %q", name, got, err, c.want)
		}
	}
	if statelog.CopyStanding("").Valid() {
		t.Error("no answer at all passes for one")
	}
}

// AN ARTEFACT A LOG WENT ON WITHOUT IS DECLINED, like one there isn't: a joiner that waits for
// this donor stops waiting, and none is told of an ask it is too old for. The answer names the
// logs, or a joiner takes this donor for one that holds nothing.
//
// Mutations: offer it all the same; decline without a word.
func TestADonorDeclinesAnArtefactItsLogWentOnWithout(t *testing.T) {
	t.Parallel()
	h := newTransferHarness(t, 1)
	h.left = func(context.Context) bool { return true }
	ask, err := json.Marshal(statelog.OfferRequest{Need: map[string]uint64{"probe": 9_000},
		Generations: map[string]uint32{"probe": 1}})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := h.nc.Request(statelog.SubjectOffer, ask, 30*time.Second)
	if err != nil {
		t.Fatalf("the donor says nothing, so a joiner waits for it: %v", err)
	}
	var answer statelog.Offer
	if err = json.Unmarshal(reply.Data, &answer); err != nil || answer.Donor != harnessDonor || answer.Fetch != "" ||
		len(answer.Manifest.Domains) != 0 || !slices.Equal(answer.Left, []string{"probe"}) {
		t.Errorf("the donor offers %+v (%v), want nothing, and the log that left it named", answer, err)
	}
	if told := h.short.Load(); told != 0 {
		t.Errorf("the donor was told %d time(s) that it is too old, want none", told)
	}
}

// ONE ASK DOESN'T WAIT FOR ANOTHER'S LOGS: joiners ask together, as after a restart of the
// fleet, and a donor that judged its artefact for one after the other would answer the last of
// them once its window is over.
//
// Mutation: answer in the subscription's own callback.
func TestADonorAnswersAsksThatComeTogether(t *testing.T) {
	t.Parallel()
	h := newTransferHarness(t, 1)
	arrived := make(chan struct{}, 2)
	both := make(chan struct{})
	h.left = func(ctx context.Context) bool {
		arrived <- struct{}{}
		select {
		case <-both:
		case <-ctx.Done():
		}
		return false
	}
	type answer struct {
		offers []statelog.Offer
		err    error
	}
	answers := make(chan answer, 2)
	asking, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	for range 2 {
		go func() {
			offers, err := statelog.CollectOffers(t.Context(), h.nc, statelog.OfferRequest{}, time.Minute, harnessDonor)
			answers <- answer{offers, err}
		}()
	}
	for range 2 {
		select {
		case <-arrived:
		case <-asking.Done():
			t.Fatal("the second ask isn't looked at while the first one waits for a log")
		}
	}
	close(both)
	for range 2 {
		if got := <-answers; got.err != nil || len(got.offers) != 1 {
			t.Errorf("an ask is answered with %+v (%v), want the one offer", got.offers, got.err)
		}
	}
}

// ONE DONOR'S COPY PAST THE LOG HIDES NO OTHER'S: the joiner refuses it and takes the good one in
// the same round, whichever came first, though the bad one is the further on.
//
// Mutation: end the round at the first refusal.
func TestAGoodSnapshotIsTakenBesideOnePastTheLog(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][]string{
		"the good one answers first": {"good", "restored"},
		"the good one answers last":  {"restored", "good"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newJoinHarness(t)
			// The harness's donor declines and streams, so the order of the two offers is this case's.
			h.withheld, h.donors = true, []string{"donor", "good", "restored"}
			good := h.manifest
			past := h.manifest
			at := past.Domains["probe"]
			at.Seq += 1_000
			past.NodeID, past.Domains = "restored", map[string]statelog.DomainPosition{"probe": at}
			offers := map[string]statelog.Manifest{"good": good, "restored": past}
			sub, err := h.nc.Subscribe(statelog.SubjectOffer, func(msg *nats.Msg) {
				for _, donor := range order {
					body, err := json.Marshal(statelog.Offer{Donor: donor, Manifest: offers[donor],
						Fetch: statelog.SubjectFetchPrefix + "donor"})
					if err = errors.Join(err, msg.Respond(body)); err != nil {
						t.Errorf("answer for %s: %v", donor, err)
					}
				}
			})
			if err != nil {
				t.Fatalf("listen for asks: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if err = h.nc.Flush(); err != nil {
				t.Fatalf("have the server know of it: %v", err)
			}
			var weighed []uint64
			seen := make(chan uint64, 4)
			h.weigh = func(_ context.Context, m statelog.Manifest) (map[string]statelog.Placement, error) {
				seen <- m.Domains["probe"].Seq
				if m.Domains["probe"].Seq > good.Domains["probe"].Seq {
					return nil, errors.New("the log ends below it")
				}
				return nil, nil
			}
			adopted, err := h.adopter(t).Join(t.Context())
			if err != nil || adopted.Manifest.Domains["probe"].Seq != good.Domains["probe"].Seq {
				t.Fatalf("the joiner adopts %+v (%v), want the good one", adopted.Manifest.Domains, err)
			}
			t.Cleanup(adopted.Release)
			close(seen)
			for seq := range seen {
				weighed = append(weighed, seq)
			}
			if !slices.Contains(weighed, at.Seq) {
				t.Errorf("it weighed %v, so the one past the log never reached it", weighed)
			}
		})
	}
}

// A DECLINE SAYS WHY: of a peer that holds a snapshot its log went on without, the joiner says so and doesn't count the fleet
// as one that has none, after which it would give up usage records. One that holds none, or whose build doesn't say, stays
// what it was. NONE OF IT IS AN OFFER, which this node could have failed to install, and what its own donor answers says
// nothing of its peers: neither a decline nor a snapshot whose log didn't answer that donor in time.
//
// Mutations: say of either that it holds none; count both alike; count the decline as an artefact that didn't survive; count
// this node's own, declined or offered.
func TestAJoinerTellsADonorWhoseSnapshotItsLogLeftFromOneWithNone(t *testing.T) {
	t.Parallel()
	const left = "donor: it offers no snapshot, since \"probe\" no longer goes on from the one it holds"
	for name, c := range map[string]struct {
		withheld, empty, offered, own bool
		says                          string
		left                          bool
	}{
		"its log left it":                      {withheld: true, says: left, left: true},
		"it holds none":                        {empty: true, says: "donor: it holds no snapshot"},
		"none, whatever left":                  {withheld: true, empty: true, says: "donor: it holds no snapshot"},
		"this node's own that its log left":    {own: true, withheld: true, says: left},
		"this node's own that it still offers": {own: true, offered: true, says: "donor: another record"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newJoinHarness(t)
			h.withheld, h.empty, h.donors = c.withheld, c.empty, []string{"donor"}
			if c.own {
				h.self = "donor"
			}
			if c.offered {
				h.weigh = func(context.Context, statelog.Manifest) (map[string]statelog.Placement, error) {
					return nil, errors.New("another record")
				}
			}
			_, err := h.adopter(t).Join(t.Context())
			var none *statelog.NoOffer
			if !errors.As(err, &none) {
				t.Fatalf("the join ends as %v, want no offer", err)
			}
			if none.Left != c.left || none.Unfit || !slices.Equal(none.Unready, []string{"donor"}) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("it says %q, %+v; want %q, left %v, nothing unfit and the donor unready", err, none, c.says, c.left)
			}
		})
	}
}
