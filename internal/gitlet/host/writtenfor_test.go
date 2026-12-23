package host_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHOM AN ENGINE WRITE IS MADE FOR, THROUGH THE GITLET NODE (ADR-0109): the
// node bounds the write's carrier by its ceiling on its own chart before
// building anything, and lands the write carrying it as stated.

// carriers is a host's estate that records whom each push, merge and enqueue
// it is asked is made for (by push id, merge's push id, enqueue's entry id),
// then asks the estate it wraps.
type carriers struct {
	host.Estate

	mu    sync.Mutex
	asked map[string]types.WrittenFor
}

// wrap is a WrapEstate that records into e.
func (e *carriers) wrap(inner host.Estate) host.Estate {
	e.Estate = inner
	return e
}

func (e *carriers) note(id string, f types.WrittenFor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.asked == nil {
		e.asked = map[string]types.WrittenFor{}
	}
	e.asked[id] = f
}

// carrying reports whether any request e was asked was made for w.
func (e *carriers) carrying(w *types.WorkingFor) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, f := range e.asked {
		if reflect.DeepEqual(f.Carrier(), w) {
			return true
		}
	}
	return false
}

// of is whom the request under id was made for, and whether one was asked.
func (e *carriers) of(id string) (types.WrittenFor, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f, ok := e.asked[id]
	return f, ok
}

func (e *carriers) Propose(ctx context.Context, p gitlet.Proposal) (gitlet.ProposeResult, error) {
	e.note(p.PushID, p.WrittenFor)
	return e.Estate.Propose(ctx, p)
}

func (e *carriers) Merge(ctx context.Context, p gitlet.MergeProposal) (gitlet.MergeResult, error) {
	e.note(p.Merge.MergeID, p.WrittenFor)
	return e.Estate.Merge(ctx, p)
}

func (e *carriers) Queue(ctx context.Context, p gitlet.QueueProposal) (gitlet.QueueResult, error) {
	if p.Enqueue != nil {
		e.note(p.Enqueue.EntryID, p.WrittenFor)
	}
	return e.Estate.Queue(ctx, p)
}

// applied is a data node's applier that keeps each record it applies: what
// it needs, its payload, and for a merge its push row's working_for, read in
// the record's own transaction.
type applied struct {
	statelog.Applier

	mu      sync.Mutex
	records []appliedRecord
}

// appliedRecord is one record [applied] kept.
type appliedRecord struct {
	needs   []string
	payload any
	row     sql.NullString
}

// names reports whether r names field as a record carrying f under it does:
// where f is somebody, and needing nothing at all where it is nobody.
func (r appliedRecord) names(field string, f *types.WorkingFor) bool {
	if f == nil {
		return len(r.needs) == 0
	}
	return slices.Contains(r.needs, field)
}

// wrap is a WrapApplier that keeps into a.
func (a *applied) wrap(inner statelog.Applier) statelog.Applier {
	a.Applier = inner
	return a
}

func (a *applied) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record,
	opts statelog.ApplyOptions) (int, error) {

	rows, err := a.Applier.Apply(ctx, tx, rec, opts)
	if err != nil {
		return rows, err
	}
	record, err := gitlet.Decode(rec.Payload)
	if err != nil {
		return rows, nil
	}
	payload, err := gitlet.DecodeMutation(record)
	if err != nil || payload == nil {
		return rows, nil
	}
	kept := appliedRecord{needs: record.Needs, payload: payload}
	if m, ok := payload.(gitlet.Merge); ok {
		switch err := tx.QueryRowContext(ctx, `SELECT working_for FROM code_pushes WHERE push_id = ?`,
			m.MergeID).Scan(&kept.row); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return rows, err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records = append(a.records, kept)
	return rows, nil
}

// find is the first record a kept whose payload is what is asks after, and
// whom that payload says it was made for.
func (a *applied) find(is func(payload any) (*types.WorkingFor, bool)) (appliedRecord, *types.WorkingFor, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.records {
		if f, ok := is(r.payload); ok {
			return r, f, true
		}
	}
	return appliedRecord{}, nil, false
}

// AN ENGINE WRITE LANDS CARRYING WHOM IT WAS MADE FOR: the Gitlet node hands
// gitlet.EngineWrite.WrittenFor, as the write stated it, never stated anew, to
// the commit's push entry, the merge record and its push row, and the enqueue
// record. Made for pat's seat, each reaches the committer made for pat and
// lands carrying pat, its record naming that; made for nobody, it reaches it
// made for nobody and lands carrying and naming nothing. The estate's refusal
// catches a request stating nothing, and the committer a carrier its asker may
// not state; only this catches a node stating nobody in place of the carrier it
// was handed.
//
// Mutations: the landing's proposal, the merge's or the enqueue's stating
// nobody in place of the write's carrier, red.
func TestAnEngineWriteLandsCarryingWhomItWasMadeFor(t *testing.T) {
	t.Parallel()
	pat := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: gitlettest.FixturePat}
	for _, tc := range []struct {
		name       string
		writtenFor types.WrittenFor
	}{
		{"made for pat's seat", types.ForTurn(pat)},
		{"made for nobody", types.ForTurn(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.writtenFor.Carrier()
			// row is a push row's working_for: the carrier's JSON, or NULL.
			var row sql.NullString
			if want != nil {
				encoded, err := json.Marshal(want)
				if err != nil {
					t.Fatal(err)
				}
				row = sql.NullString{String: string(encoded), Valid: true}
			}
			carried := func(e *carriers, what, id string) {
				t.Helper()
				got, ok := e.of(id)
				if !ok || !got.Stated() || !reflect.DeepEqual(got.Carrier(), want) {
					t.Errorf("the %s reached its committer made for %+v (stated %v, asked %v), want %+v", what,
						got.Carrier(), got.Stated(), ok, want)
				}
			}
			// landedCarrying fails the case unless the record a kept that is
			// asks after carries whom the write was made for, and names that
			// under field.
			landedCarrying := func(a *applied, what, field string, is func(payload any) (*types.WorkingFor, bool)) {
				t.Helper()
				rec, got, ok := a.find(is)
				if !ok || !reflect.DeepEqual(got, want) || !rec.names(field, want) {
					t.Errorf("the %s landed carrying %+v and needing %v (applied %v), want %+v named by %s", what,
						got, rec.needs, ok, want, field)
				}
			}

			// A COMMIT, AND A MERGE onto a target whose gate builds its merges.
			built, kept := &carriers{}, &applied{}
			c := newMergeCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{WrapEstate: built.wrap},
				WrapApplier: kept.wrap}, gitlettest.Settings(), map[string]string{"README.md": "one\n"})
			commit := files(c.repo, alice(), gitlet.SeatNamespace(gitlettest.FixtureAlice)+"carried", "", c.head,
				text("carried.md", "carried\n"))
			commit.WrittenFor = tc.writtenFor
			landed := c.land(commit)
			carried(built, "commit's push", landed.PushID)
			landedCarrying(kept, "commit's push entry", "PushEntry.WorkingFor", func(payload any) (*types.WorkingFor, bool) {
				if b, ok := payload.(gitlet.PushBatch); ok {
					for _, e := range b.Pushes {
						if e.PushID == landed.PushID {
							return e.WorkingFor, true
						}
					}
				}
				return nil, false
			})
			n := c.open(featureRef, map[string]string{"x.md": "x\n"}, "Merge me")
			c.meetGate(n, lead())
			m := merge(c.repo, alice(), n, c.change(n).Head, gitlet.MergeMethodMerge)
			m.WrittenFor = tc.writtenFor
			res, err := c.write(m)
			c.requireMerged(n, res, err)
			carried(built, "merge", gitlet.WritePushID(m.OpID))
			isMerge := func(payload any) (*types.WorkingFor, bool) {
				merged, ok := payload.(gitlet.Merge)
				return merged.WorkingFor, ok && merged.MergeID == gitlet.WritePushID(m.OpID)
			}
			landedCarrying(kept, "merge record", "Mutation.WorkingFor", isMerge)
			if rec, _, _ := kept.find(isMerge); rec.row != row {
				t.Errorf("the merge's push row keeps %+v of whom it was made for, want %+v", rec.row, row)
			}

			// AN ENQUEUE, a merge onto a target whose gate requires a check.
			queued, keptQueued := &carriers{}, &applied{}
			settings := gitlettest.Settings()
			settings.Protections[0].Gate = &gitlet.MergeGate{MergeBy: gitlet.MergeByWriters,
				Approvals: gitlet.ApprovalsNone, Checks: []string{"unit"}, Landing: gitlet.Landing{Depth: 4, Batch: 4},
				DeleteSource: gitlet.DeleteNone}
			q := newMergeCase(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{WrapEstate: queued.wrap},
				WrapApplier: keptQueued.wrap}, settings, map[string]string{"README.md": "one\n"})
			n = q.open(featureRef, map[string]string{"y.md": "y\n"}, "Queue me")
			q.meetGate(n, lead())
			head := q.change(n).Head
			unit := gitlet.CheckKey{RepoID: q.repo, OID: head, Target: "refs/heads/main", Name: "unit", Attempt: 1}
			queueCheck(t, q.solo(), unit)
			endCheck(t, q.solo(), unit)
			e := merge(q.repo, alice(), n, head, gitlet.MergeMethodSquash)
			e.WrittenFor = tc.writtenFor
			res, err = q.write(e)
			if err != nil || res.Outcome != statelog.OutcomeApplied || res.Merge == nil || !res.Merge.Queued {
				t.Fatalf("the merge onto a queue target answered %+v %v, want it enqueued", res, err)
			}
			carried(queued, "enqueue", gitlet.QueueEntryID(e.OpID))
			landedCarrying(keptQueued, "enqueue record", "Mutation.WorkingFor", func(payload any) (*types.WorkingFor, bool) {
				enqueue, ok := payload.(gitlet.Enqueue)
				return enqueue.WorkingFor, ok && enqueue.EntryID == gitlet.QueueEntryID(e.OpID)
			})
		})
	}
}

// A GITLET NODE REFUSES A WRITE WHOSE CARRIER ITS CEILING DOES NOT BOUND, ON
// ITS OWN CHART, BEFORE ANYTHING IS BUILT (ADR-0109; gitlet.EngineWrite's
// WrittenForOn): only the chart tells a person's seat, which bounds nothing,
// from a colleague's (an agent's, like lead's), whose ceiling the write must
// carry. So a commit for lead with no ceiling, or for pat under pat's, is
// refused naming written_for, recording no push and storing no object; for
// pat with no ceiling, or lead under lead's, it lands. A node holding no chart
// judges no carrier: a merge made for somebody is answered unready (no chart),
// so a node holding one builds it; made for nobody, change_not_found as ever.
//
// Mutations, each red: skip the chart's half (the commits for lead with no
// ceiling and pat under pat's land); judge the carrier with no chart.
func TestAGitletNodeRefusesAWriteWhoseCarrierItsCeilingDoesNotBound(t *testing.T) {
	t.Parallel()
	c := newWriteCase(t, gitlettest.SoloOptions{}, map[string]string{"README.md": "one\n"})
	forSeat := func(handle string) types.WrittenFor {
		return types.ForTurn(&types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle})
	}
	seat := func(handle string) *gitlet.WriteCeiling {
		return &gitlet.WriteCeiling{Kind: gitlet.WriteCeilingSeat, Seat: handle}
	}
	for i, tc := range []struct {
		name       string
		ceiling    *gitlet.WriteCeiling
		writtenFor types.WrittenFor
		refused    bool
	}{
		{"for a colleague, with no ceiling", nil, forSeat(gitlettest.FixtureLead), true},
		{"for a person's seat, under its ceiling", seat(gitlettest.FixturePat), forSeat(gitlettest.FixturePat), true},
		{"for a person's seat, with no ceiling", nil, forSeat(gitlettest.FixturePat), false},
		{"for a colleague, under its ceiling", seat(gitlettest.FixtureLead), forSeat(gitlettest.FixtureLead), false},
	} {
		w := files(c.repo, alice(), gitlet.SeatNamespace(gitlettest.FixtureAlice)+fmt.Sprintf("made-for-%d", i), "",
			c.head, text("made-for.md", tc.name+"\n"))
		w.Ceiling, w.WrittenFor = tc.ceiling, tc.writtenFor
		if !tc.refused {
			c.land(w)
			continue
		}
		objects := len(c.objects())
		_, err := c.write(w)
		if !errors.Is(err, gitlet.ErrInvalid) || !strings.Contains(err.Error(), "written_for") {
			t.Errorf("alice's commit %s answered %v, want it refused, ErrInvalid naming written_for", tc.name, err)
		}
		if _, made := c.Rows().Refs[w.Ref]; made || len(c.objects()) != objects {
			t.Errorf("alice's refused commit %s made its branch (%v) and stored %d objects, want neither",
				tc.name, made, len(c.objects())-objects)
		}
	}

	// A GITLET NODE HOLDING NO CHART YET.
	chartless := newWriteCase(t, gitlettest.SoloOptions{Roster: func() gitlet.Roster { return nil }},
		map[string]string{"README.md": "one\n"})
	for _, tc := range []struct {
		name       string
		writtenFor types.WrittenFor
		unready    bool
	}{
		{"made for pat's seat", forSeat(gitlettest.FixturePat), true},
		{"made for nobody", types.ForTurn(nil), false},
	} {
		m := merge(chartless.repo, alice(), 99, chartless.head, gitlet.MergeMethodMerge)
		m.WrittenFor = tc.writtenFor
		res, err := chartless.write(m)
		var unready *gitlet.ErrGitUnready
		switch {
		case tc.unready && (!errors.As(err, &unready) || unready.Reason != gitlet.UnreadyNoChart):
			t.Errorf("a merge %s on a Gitlet node holding no chart answered %+v %v, want it unready there: "+
				"no chart", tc.name, res, err)
		case !tc.unready && (err != nil || res.Merge == nil || res.Merge.Refusal != gitlet.MergeRefusalChangeNotFound):
			t.Errorf("a merge %s on a Gitlet node holding no chart answered %+v %v, want it judged: "+
				"change_not_found", tc.name, res, err)
		}
	}
}
