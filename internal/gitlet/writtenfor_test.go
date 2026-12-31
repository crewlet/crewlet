package gitlet_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHOM A SEAT'S CODE WRITE WAS MADE FOR, ON ITS RECORD (ADR-0109): beside the
// actor a routing names where the routing may wake a seat, and on an open, a
// reopen, a push's entry, a merge and an enqueue whatever they wake — each
// decided by the shipped committer or change writer, read back off the log.

// carriedRecord is the record at p on n's log: what it needs, its payload, and
// whom its routings carry, one entry a routing.
func carriedRecord(t *testing.T, n *node, p statelog.Position) ([]string, any, []*types.WorkingFor) {
	t.Helper()
	rec := n.recordAt(p)
	payload, err := gitlet.DecodeMutation(rec)
	if err != nil {
		t.Fatalf("decode the payload at %s: %v", p, err)
	}
	var carried []*types.WorkingFor
	for _, r := range gitlet.RoutingsOf(payload) {
		carried = append(carried, r.WorkingFor)
	}
	return rec.Needs, payload, carried
}

// audience is whom a case's write tells: an agent's seat, or persons alone.
type audience bool

const (
	toASeat   audience = true
	toPersons audience = false
)

// told is seat where a write's routing tells an agent's seat, and person where
// it tells persons alone.
func told[T any](to audience, seat, person T) T {
	if to == toASeat {
		return seat
	}
	return person
}

// A CODE RECORD CARRIES WHOM ITS AGENT WROTE IT FOR WHERE IT WAKES A SEAT
// (ADR-0109): each write below, by dev in a turn founder woke, carries founder
// on its routing beside dev, its record naming that (so a build that does not
// read it retains the record), when the routing tells an agent's seat; telling
// persons alone it carries nobody, since a person starts no turn to carry it. A turn
// nobody woke carries nobody, and names nothing. A merge's and a push's own payload
// carries founder whatever its routing tells
// (TestAnOpenAPushAMergeAndAnEnqueueCarryWhomTheyWereMadeForWhateverTheyWake),
// so they name that field even telling persons alone.
//
// Mutations: stamp every routing — the writes telling persons alone carry
// founder, red; never stamp — the writes waking a seat carry nobody, red.
func TestACodeRecordCarriesWhomItsAgentWroteItForWhereItWakesASeat(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	c, _ := committerOn(t, n, n.pub)
	w, _ := writerOn(t, n, n.pub)
	founder := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}
	repos := 0
	name := func() string {
		repos++
		return fmt.Sprintf("carried-%d", repos)
	}
	// fresh is a fresh repository and a change on it from feature into main,
	// opened by owner.
	fresh := func(owner gitlet.Principal) (repo, change string) {
		t.Helper()
		repo = changeRepo(t, n, name())
		opened, err := c.ProposeChange(t.Context(), opening(repo, featureRef, mainRef, owner))
		requireChanged(t, opened, err)
		return repo, opened.ChangeID
	}
	for _, write := range []struct {
		name string
		// make is the write, made for f and telling to, whose record's
		// position it answers.
		make func(f types.WrittenFor, to audience) statelog.Position
		// routing is the versioned field its routing carries somebody under,
		// and own the one its own payload does whatever its routing carries,
		// "" for a payload that carries nobody.
		routing, own string
	}{
		{"a comment naming somebody", func(f types.WrittenFor, to audience) statelog.Position {
			repo, change := fresh(dev)
			said := saying(repo, change, dev, "", "Look at the retry loop.")
			said.Comment.Mentions, said.WrittenFor = []string{told(to, "cto", "founder")}, f
			return converse(t, w, said).Position
		}, "ChangeRouting.WorkingFor", ""},
		{"a review of somebody's change", func(f types.WrittenFor, to audience) statelog.Position {
			repo, change := fresh(told(to, cto, ada))
			review := reviewing(repo, change, dev, 1, gitlet.VerdictComment, nil)
			review.WrittenFor = f
			return converse(t, w, review).Position
		}, "ChangeRouting.WorkingFor", ""},
		{"an ask to review", func(f types.WrittenFor, to audience) statelog.Position {
			repo, change := fresh(dev)
			ask := asking(repo, change, dev, told(to, "plat-lead", "founder"))
			ask.WrittenFor = f
			return converse(t, w, ask).Position
		}, "ChangeRouting.WorkingFor", ""},
		{"a close told to the change's watchers", func(f types.WrittenFor, to audience) statelog.Position {
			repo, change := fresh(dev)
			converse(t, w, asking(repo, change, dev, told(to, "plat-lead", "founder")))
			closed := closing(repo, change, dev, n.change(change).version)
			closed.WrittenFor = f
			res, err := c.ProposeChange(t.Context(), closed)
			requireChanged(t, res, err)
			return res.Position
		}, "ChangeRouting.WorkingFor", ""},
		{"a dequeue of somebody's enqueue", func(f types.WrittenFor, to audience) statelog.Position {
			repo, change := queueRepo(t, n, c, name())
			ready(t, n, w, repo, change)
			enqueue := enqueueing(repo, change, told(to, cto, ada), oidOf("B"))
			queued, err := c.ProposeQueue(t.Context(), enqueue)
			requireQueued(t, queued, err, gitlet.QueueWaiting, 1)
			out := dequeueing(repo, enqueue.Enqueue.EntryID, dev)
			out.WrittenFor = f
			res, err := c.ProposeQueue(t.Context(), out)
			if err != nil || res.Outcome != statelog.OutcomeApplied || res.Refusal != "" {
				t.Fatalf("dev's dequeue answered %+v %v, want applied", res, err)
			}
			return res.Position
		}, "ChangeRouting.WorkingFor", ""},
		{"a merge of somebody's change", func(f types.WrittenFor, to audience) statelog.Position {
			repo, change := fresh(told(to, cto, ada))
			approved(t, n, w, repo, change)
			merge := merging(repo, change, dev, gitlet.MergeMethodFastForward, oidOf("A"), oidOf("B"), oidOf("B"))
			merge.WrittenFor = f
			res, err := c.ProposeMerge(t.Context(), merge)
			requireMerged(t, res, err, oidOf("B"))
			return res.Position
		}, "ChangeRouting.WorkingFor", "Mutation.WorkingFor"},
		{"a push merging somebody's change", func(f types.WrittenFor, to audience) statelog.Position {
			repo := changeRepo(t, n, name())
			opened, err := c.ProposeChange(t.Context(), opening(repo, featureRef, releaseRef, told(to, cto, ada)))
			requireChanged(t, opened, err)
			push := proposal(repo, update(releaseRef, oidOf("R"), oidOf("B")))
			push.Principal = gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev",
				Run: gitlet.RunProvenance{TurnID: uuid.Must(uuid.NewV7()).String()}}
			push.Via, push.WrittenFor = gitlet.ViaEngine, f
			res, err := c.Propose(t.Context(), push)
			requireOK(t, answer{res, err})
			return res.Position
		}, "PushEntry.Routing.WorkingFor", "PushEntry.WorkingFor"},
	} {
		for _, tc := range []struct {
			name    string
			f       types.WrittenFor
			to      audience
			routing *types.WorkingFor
		}{
			{"made for founder, waking a seat", types.ForTurn(founder), toASeat, founder},
			{"made for founder, telling persons alone", types.ForTurn(founder), toPersons, nil},
			{"in a turn nobody woke", types.ForTurn(nil), toASeat, nil},
		} {
			needs, _, carried := carriedRecord(t, n, write.make(tc.f, tc.to))
			var want []string
			if tc.routing != nil {
				want = append(want, write.routing)
			}
			if write.own != "" && tc.f.Carrier() != nil {
				want = append(want, write.own)
			}
			switch {
			case len(carried) != 1:
				t.Errorf("%s %s carries %d routings, want the one the case reads", write.name, tc.name,
					len(carried))
			case !reflect.DeepEqual(carried[0], tc.routing):
				t.Errorf("%s %s: its routing carries %+v, want %+v", write.name, tc.name, carried[0], tc.routing)
			}
			if !slices.Equal(needs, want) {
				t.Errorf("%s %s needs %v, want %v", write.name, tc.name, needs, want)
			}
		}
	}
}

// AN OPEN, A REOPEN, A PUSH, A MERGE AND AN ENQUEUE CARRY WHOM THEY WERE MADE
// FOR WHATEVER THEY WAKE (ADR-0109): later records read each back (a
// revision's facts its open or push, the home's landing the merging push, a
// queue's landing and close the enqueue), so each of dev's made for founder
// carries founder on its own payload, and names it, with no routing or one
// telling nobody (dev merging dev's own change). Made for nobody, the seat's
// own work, each carries and names nothing.
//
// Mutation: an open's payload left without its carrier — the open made for
// founder carries nobody, red.
func TestAnOpenAPushAMergeAndAnEnqueueCarryWhomTheyWereMadeForWhateverTheyWake(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	c, _ := committerOn(t, n, n.pub)
	w, _ := writerOn(t, n, n.pub)
	founder := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}
	repos := 0
	name := func() string {
		repos++
		return fmt.Sprintf("made-for-%d", repos)
	}
	for _, write := range []struct {
		name string
		// make is the write made for f, and the position of its record.
		make func(f types.WrittenFor) statelog.Position
		// carrier is whom the record's own payload carries, under the
		// versioned field field.
		carrier func(payload any) *types.WorkingFor
		field   string
	}{
		{"an open naming nobody", func(f types.WrittenFor) statelog.Position {
			open := opening(changeRepo(t, n, name()), featureRef, mainRef, dev)
			open.WrittenFor = f
			res, err := c.ProposeChange(t.Context(), open)
			requireChanged(t, res, err)
			return res.Position
		}, func(payload any) *types.WorkingFor {
			p, ok := payload.(gitlet.ChangeOpen)
			if !ok || p.Routing != nil {
				t.Fatalf("the open's record carries %T, want an open naming nobody", payload)
			}
			return p.WorkingFor
		}, "Mutation.WorkingFor"},
		{"a reopen nobody watches", func(f types.WrittenFor) statelog.Position {
			repo := changeRepo(t, n, name())
			opened, err := c.ProposeChange(t.Context(), opening(repo, featureRef, mainRef, dev))
			requireChanged(t, opened, err)
			closed, err := c.ProposeChange(t.Context(), closing(repo, opened.ChangeID, dev, opened.Version))
			requireChanged(t, closed, err)
			reopen := reopening(repo, opened.ChangeID, dev, closed.Version)
			reopen.WrittenFor = f
			res, err := c.ProposeChange(t.Context(), reopen)
			requireChanged(t, res, err)
			return res.Position
		}, func(payload any) *types.WorkingFor {
			p, ok := payload.(gitlet.ChangeReopen)
			if !ok || p.Routing != nil {
				t.Fatalf("the reopen's record carries %T, want a reopen telling nobody", payload)
			}
			return p.WorkingFor
		}, "Mutation.WorkingFor"},
		{"a push moving a change's head", func(f types.WrittenFor) statelog.Position {
			repo, _ := mergeRepo(t, n, c, name(), gitlet.DirectPersons, mergeGate())
			push := proposal(repo, update(seatRef, oidOf("B"), oidOf("C")))
			push.Principal = gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev",
				Run: gitlet.RunProvenance{TurnID: uuid.Must(uuid.NewV7()).String()}}
			push.Via, push.WrittenFor = gitlet.ViaEngine, f
			res, err := c.Propose(t.Context(), push)
			requireOK(t, answer{res, err})
			return res.Position
		}, func(payload any) *types.WorkingFor {
			p, ok := payload.(gitlet.PushBatch)
			if !ok || len(p.Pushes) != 1 || len(p.Pushes[0].Routing) != 0 {
				t.Fatalf("the push's record carries %+v, want one entry moving a head, which routes nobody",
					payload)
			}
			return p.Pushes[0].WorkingFor
		}, "PushEntry.WorkingFor"},
		{"a merge of dev's own change", func(f types.WrittenFor) statelog.Position {
			repo, change := mergeRepo(t, n, c, name(), gitlet.DirectPersons, mergeGate())
			approved(t, n, w, repo, change)
			merge := merging(repo, change, dev, gitlet.MergeMethodFastForward, oidOf("A"), oidOf("B"), oidOf("B"))
			merge.WrittenFor = f
			res, err := c.ProposeMerge(t.Context(), merge)
			requireMerged(t, res, err, oidOf("B"))
			return res.Position
		}, func(payload any) *types.WorkingFor {
			// ITS ROUTING TELLS NOBODY: its one author is who merged it.
			p, ok := payload.(gitlet.Merge)
			if !ok || p.Routing == nil || p.Routing.WorkingFor != nil {
				t.Fatalf("the merge's record carries %+v, want a merge whose routing tells nobody, and so "+
					"carries nobody", payload)
			}
			return p.WorkingFor
		}, "Mutation.WorkingFor"},
		{"an enqueue", func(f types.WrittenFor) statelog.Position {
			repo, change := queueRepo(t, n, c, name())
			ready(t, n, w, repo, change)
			enqueue := enqueueing(repo, change, dev, oidOf("B"))
			enqueue.WrittenFor = f
			res, err := c.ProposeQueue(t.Context(), enqueue)
			requireQueued(t, res, err, gitlet.QueueWaiting, 1)
			return res.Position
		}, func(payload any) *types.WorkingFor {
			p, ok := payload.(gitlet.Enqueue)
			if !ok {
				t.Fatalf("the enqueue's record carries %T, want an enqueue", payload)
			}
			return p.WorkingFor
		}, "Mutation.WorkingFor"},
	} {
		for _, tc := range []struct {
			name string
			f    types.WrittenFor
			want *types.WorkingFor
		}{
			{"made for founder", types.ForTurn(founder), founder},
			{"the seat's own work", types.ForTurn(nil), nil},
		} {
			needs, payload, _ := carriedRecord(t, n, write.make(tc.f))
			var named []string
			if tc.want != nil {
				named = []string{write.field}
			}
			if got := write.carrier(payload); !reflect.DeepEqual(got, tc.want) || !slices.Equal(needs, named) {
				t.Errorf("%s %s carries %+v and its record needs %v, want %+v and %v", write.name, tc.name, got,
					needs, tc.want, named)
			}
		}
	}
}

// A CODE RECORD SAYS WHOSE WORDS ITS CHANGE'S TITLE IS (ADR-0109), whoever makes the record: an agent's at work
// that came with an outsider's words, whether it opened the change, pushed it open or retitled it, until
// somebody gives it another title. So a seat that ada's comment wakes takes the title for something it read.
//
// Mutations, each red: say it of who writes the record; keep it off the open's row, the push's or the edit's;
// keep it when somebody else gives the change its title; or leave it off the notice.
func TestACodeRecordSaysWhoseWordsItsChangesTitleIs(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	c, _ := committerOn(t, n, n.pub)
	w, _ := writerOn(t, n, n.pub)
	theirs := types.ForTurn(types.WithWords(nil, "dev", types.OutsiderOf(uuid.New()).Login))
	says := func(what, repo, change string, want bool) {
		t.Helper()
		said := saying(repo, change, ada, "", "Look at the retry loop.")
		said.Comment.Mentions = []string{"cto"}
		_, _, routed := wakesOf(t, feedRecord(t, n, converse(t, w, said).Position))
		if len(routed) == 0 {
			t.Fatalf("%s: ada's comment wakes nobody, want whom she names", what)
		}
		for _, r := range routed {
			if r.SubjectFromOutside != want {
				t.Errorf("%s: %s hears of ada's comment that an outsider's words are in the title: %v, want %v", what, r.To.Handle,
					r.SubjectFromOutside, want)
			}
		}
	}
	repo := changeRepo(t, n, "titled")
	open := opening(repo, featureRef, mainRef, dev)
	open.WrittenFor = theirs
	opened, err := c.ProposeChange(t.Context(), open)
	requireChanged(t, opened, err)
	says("a change that dev opens at such work", repo, opened.ChangeID, true)
	for _, by := range []struct {
		what, title string
		asker       gitlet.Principal
		f           types.WrittenFor
		want        bool
	}{
		{"ada's title", "Retry the upload once", ada, types.ForNobody(), false},
		{"dev's next at such work", "Retry it, as Tom asks", dev, theirs, true},
		{"dev's own, at clean work", "Retry the upload twice", dev, types.ForNobody(), false},
	} {
		edit := writing(by.asker, n.change(opened.ChangeID).version, func(p *gitlet.ChangeProposal) {
			p.Edit = &gitlet.ChangeEdit{RepoID: repo, ChangeID: opened.ChangeID, Title: &by.title}
		})
		edit.WrittenFor = by.f
		res, err := c.ProposeChange(t.Context(), edit)
		requireChanged(t, res, err)
		says(by.what, repo, opened.ChangeID, by.want)
	}

	pushed := changeRepo(t, n, "pushed")
	push := proposal(pushed, update("refs/heads/ladder", gitlet.ZeroOID, oidOf("B")))
	push.Principal = gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "dev", Run: gitlet.RunProvenance{TurnID: uuid.NewString()}}
	push.Via, push.WrittenFor = gitlet.ViaEngine, theirs
	push.Change = &gitlet.ChangeOption{Title: "The ladder, as Tom asks"}
	res, err := c.Propose(t.Context(), push)
	requireOK(t, answer{res, err})
	says("a change that dev's push opens at such work", pushed, gitlet.PushChangeID(push.PushID), true)
}
