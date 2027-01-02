// What waits on one person, said as their own devices are told it.

package queries

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// PersonWaits is what waits on the person ctx acts for, in the words their own
// devices are told it in ([personpush]). It reads each part of the engine
// something can wait in as that person, through the reads their Inbox and chat
// are drawn from, but for those named in without ([personpush.ErrLeftOut]): a
// reader that asks every few seconds asks for the dearer ones less often.
//
// ONE PART THAT CANNOT BE READ LEAVES THE REST TOLD, and is named beside them
// ([personpush.Waits.Partial]); a part that is not theirs to read holds nothing
// for them. An error is a caller nobody could check, or one with no record for
// anything to wait on.
//
// NO QUESTION OF THE API'S: a screen asks for the rows, not for these words.
func (s Sources) PersonWaits(ctx context.Context, without ...personpush.Source) (personpush.Waits, error) {
	principal, err := caller(ctx, "what waits on a person")
	if err != nil {
		return personpush.Waits{}, err
	}
	r := personReader{s: s, principal: principal, handle: iam.RecordOwner(principal), names: s.seatNames(),
		fresh: statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceDashboard)}}
	if r.handle == "" {
		return personpush.Waits{}, errNoRecord
	}
	var out personpush.Waits
	for _, part := range []struct {
		source personpush.Source
		read   func(context.Context) ([]personpush.Item, bool, error)
	}{
		{personpush.SourceAsks, r.asks},
		{personpush.SourceRuns, r.runs},
		{personpush.SourceWork, r.work},
		{personpush.SourceCode, r.code},
		{personpush.SourceArtifacts, r.artifacts},
		{personpush.SourceChat, r.chat},
		{personpush.SourceAtlas, r.atlas},
		{personpush.SourceBudgets, r.budgets},
		{personpush.SourcePlatform, r.platform},
	} {
		if slices.Contains(without, part.source) {
			out.Partial = append(out.Partial, personpush.Partial{Source: part.source, Err: personpush.ErrLeftOut})
			continue
		}
		items, whole, err := part.read(ctx)
		if err != nil || !whole {
			out.Partial = append(out.Partial, personpush.Partial{Source: part.source, Err: err})
		}
		out.Items = append(out.Items, items...)
	}
	return out, nil
}

// PersonQuiet is when the do-not-disturb the person ctx acts for set in chat
// ends, zero for one who set none and for one who reads no chat of the engine's.
func (s Sources) PersonQuiet(ctx context.Context) (time.Time, error) {
	who, err := s.chatOf(ctx)
	if err != nil || who == "" {
		return time.Time{}, err
	}
	state, measured := s.chatReadState(ctx, who)
	if !measured {
		return time.Time{}, errReadStateUnreadable("whether you are in do-not-disturb")
	}
	return state.DNDUntil, nil
}

// chatOf is who the caller is in the engine's chat, "" for one who reads none
// there: the company's chat is a vendor's, which tells its people itself, or
// chat is not theirs to read, whoever holds no seat included.
func (s Sources) chatOf(ctx context.Context) (string, error) {
	kept, err := keptHere(s.Chat)
	if err != nil || !kept {
		return "", err
	}
	who, err := s.chatViewer(ctx, authz.ActionChatRead)
	var refused *Refusal
	if errors.As(err, &refused) {
		return "", nil
	}
	return who, err
}

// seatNames is the running company's name for each of its seats.
func (s Sources) seatNames() personpush.Names {
	organization := s.organization()
	return func(handle string) string {
		if organization == nil {
			return ""
		}
		seat := organization.SeatByHandle(handle)
		if seat == nil {
			return ""
		}
		return seat.Name
	}
}

// personReader reads what waits on one person, a part at a time. Each part
// answers its items and whether they are all it holds.
type personReader struct {
	s         Sources
	principal iam.Principal
	handle    string
	names     personpush.Names
	fresh     statelog.Freshness
}

// asks is the tracker's open questions put to them, as `decisions` reads them.
func (r personReader) asks(ctx context.Context) ([]personpush.Item, bool, error) {
	kept, err := keptHere(r.s.Work)
	if err != nil || !kept {
		return nil, true, err
	}
	answer, err := r.s.Work.Decisions(ctx, worklet.DecisionsQuery{Handle: r.handle, Level: r.fresh.Level},
		r.s.trackerNow(), r.s.zone())
	if err != nil {
		return nil, false, err
	}
	items := make([]personpush.Item, len(answer.Asks))
	for i, ask := range answer.Asks {
		items[i] = personpush.Ask(r.names, ask)
	}
	return items, answer.Complete && !answer.Total.Capped && answer.Total.Total <= len(answer.Asks), nil
}

// runs is the agents' runs parked on their answer, as `decisions` lists the
// ones that wait on them.
func (r personReader) runs(ctx context.Context) ([]personpush.Item, bool, error) {
	waiting, err := r.s.waitingRuns(ctx, r.handle, true)
	if err != nil {
		return nil, false, err
	}
	var items []personpush.Item
	for _, w := range waiting {
		if w.waits() {
			items = append(items, personpush.Parked(r.names, personpush.Run{PendingRun: w.run,
				Since: cameToPeople(w.run), Asks: readsQuestion(w.run, w.waiting.Audience, w.reach), Names: w.reach.Tracker}))
		}
	}
	return items, true, nil
}

// cameToPeople is when run came to wait on the people who answer it: when it
// asked, or, for a call put to delegates first, when it was escalated to them.
//
// ZERO WHERE NOTHING SAYS WHEN, for a call that waits on people while its
// delegates still hold it: they are out of time, or delegation was turned off
// since. Dated by its asking, somebody who looked before it was theirs would be
// taken to have seen it.
func cameToPeople(run sandbox.PendingRun) time.Time {
	if held := run.HeldCall; held != nil && held.Delegation != nil {
		if held.Delegation.Escalated == nil {
			return time.Time{}
		}
		return held.Delegation.Escalated.At
	}
	return askedAt(run)
}

// work is the tracker's notices.
func (r personReader) work(ctx context.Context) ([]personpush.Item, bool, error) {
	source, err := r.s.trackerSource(ctx, r.principal, r.handle, r.fresh)
	if err != nil {
		return nil, false, err
	}
	return notices(ctx, r.handle, source, func(n worklet.InboxNotice) (personpush.Item, bool) {
		return personpush.Work(r.names, r.handle, n)
	})
}

// code is Gitlet's notices.
func (r personReader) code(ctx context.Context) ([]personpush.Item, bool, error) {
	source, err := r.s.codeSource(ctx, r.principal, r.fresh)
	if err != nil {
		return nil, false, err
	}
	return notices(ctx, r.handle, source, personpush.Code)
}

// artifacts is the notices of comments on artifacts.
func (r personReader) artifacts(ctx context.Context) ([]personpush.Item, bool, error) {
	return notices(ctx, r.handle, r.s.artifactsSource(r.principal, r.fresh),
		func(n artifactsdomain.InboxNotice) (personpush.Item, bool) {
			return personpush.Artifact(r.names, n)
		})
}

// notices reads one half of handle's inbox, nil for none: one page of its
// unread notices, newest first, each as say words it. What they put off is left
// out, as it is of the Inbox.
func notices[N worklet.InboxNotice | gitlet.InboxNotice | artifactsdomain.InboxNotice](ctx context.Context,
	handle string, source inbox.Source, say func(N) (personpush.Item, bool)) ([]personpush.Item, bool, error) {

	if source == nil {
		return nil, true, nil
	}
	page, err := source.Notices(ctx, inbox.SourceQuery{Handle: handle, Unread: true,
		Snoozed: inbox.SnoozeExclude, Limit: inbox.MaxRows})
	if err != nil {
		return nil, false, err
	}
	var items []personpush.Item
	for _, n := range page.Notices {
		// EACH SOURCE'S OWN ROW rides in Extra ([inbox.Notice]).
		row, ok := n.Extra.(N)
		if !ok {
			return nil, false, fmt.Errorf("queries: the %s half of an inbox answered a %T", source.Name(), n.Extra)
		}
		if item, told := say(row); told {
			// ONE THEY PUT OFF waits again since it came back.
			//fleettime:local a snooze only shapes what its person is told
			if back := n.SnoozedUntil; back != nil && back.After(item.At) {
				item.At = *back
			}
			items = append(items, item)
		}
	}
	return items, page.Complete && page.Next == "", nil
}

// chat is where the engine's chat waits on the seat they hold.
func (r personReader) chat(ctx context.Context) ([]personpush.Item, bool, error) {
	who, err := r.s.chatOf(ctx)
	if err != nil || who == "" {
		return nil, err == nil, err
	}
	state, measured := r.s.chatReadState(ctx, who)
	if !measured {
		return nil, false, errReadStateUnreadable("what waits on you in chat")
	}
	answer, err := r.s.Chat.Waiting(ctx, who, chatlet.WaitingQuery{Marks: readerMarks(state, measured)}, r.fresh)
	if err != nil {
		return nil, false, err
	}
	items := make([]personpush.Item, len(answer.Places))
	for i, place := range answer.Places {
		items[i] = personpush.Chat(r.names, who, place)
	}
	return items, !answer.Truncated, nil
}

// atlas is what a newer report contradicts of what they set in the atlas.
func (r personReader) atlas(ctx context.Context) ([]personpush.Item, bool, error) {
	// THE ATLAS IS ITS APP'S, and only a seat's holder sets anything in it.
	if r.s.Atlas == nil || r.principal.Seat == "" || !r.principal.Can(iam.GrantAtlas) {
		return nil, true, nil
	}
	view, read, err := r.s.atlasView(ctx, "what contradicts a person in the atlas")
	if err != nil {
		return nil, false, err
	}
	page, err := view.ReviewOf(atlas.ReviewQuery{Kind: atlas.ReviewDisagreement, Limit: atlas.PageMax,
		ContradictedFor: r.principal.Seat})
	if err != nil {
		return nil, false, err
	}
	items := make([]personpush.Item, len(page.Items))
	for i, waits := range page.Items {
		items[i] = personpush.Drift(waits)
	}
	// THEIR WORD IS ON THE ATLAS'S LOG, so one unread hides what differs from it.
	logRead := slices.ContainsFunc(read.Coverage, func(c gather.Coverage) bool {
		return c.Source == gather.SourceLog && c.Complete
	})
	return items, logRead && page.Next == "", nil
}

// budgets is the token limits that stopped somebody and that they can raise.
func (r personReader) budgets(ctx context.Context) ([]personpush.Item, bool, error) {
	if r.s.Company == nil {
		return nil, true, nil
	}
	// A DOCUMENT ANOTHER SYSTEM MANAGES is written by that system alone, so
	// nobody's press here raises a limit, a lead's included (ADR-0030).
	if !r.s.companyWriters().MayWriteCompany(iam.ActorFor(r.principal)) {
		return nil, true, nil
	}
	company, roster := r.s.Company()
	if company == nil || roster == nil {
		return nil, false, fmt.Errorf("%w: this node holds no company yet", ErrUnavailable)
	}
	read, err := r.s.spent(ctx, coord.WindowsAt(r.s.FleetTime, company.Location()))
	if err != nil {
		return nil, false, err
	}
	var items []personpush.Item
	// ASKED OF A LIMIT THAT STOPPED SOMETHING ALONE: whom a seat's lead is, is
	// read off the chart.
	tell := func(limit personpush.Stopped, unit string) error {
		item, told := personpush.Budget(limit)
		if !told {
			return nil
		}
		may, err := personpush.MayRaise(ctx, r.principal, limit.Handle, unit, r.s.Chart, r.s.FleetTime)
		if err != nil {
			return fmt.Errorf("%w: this node cannot decide yet who may raise a token limit: %w", ErrUnavailable, err)
		}
		if may {
			items = append(items, item)
		}
		return nil
	}
	if err := tell(personpush.Stopped{
		Windows: engine.BudgetWindows(coord.Caps(roster.TokenBudget), read(coord.OrgScope))}, ""); err != nil {
		return nil, false, err
	}
	for role := range roster.AllRoles() {
		id, agent := roster.AgentIDFor(role)
		if !agent {
			continue
		}
		if err := tell(personpush.Stopped{Handle: role.Handle(), Name: role.Name, Windows: engine.BudgetWindows(
			coord.Caps(role.TokenBudget), read(coord.AgentScope(id.String())))}, roster.UnitFor(role).Key()); err != nil {

			return nil, false, err
		}
	}
	return items, true, nil
}

// platform is what the engine tells its administrators.
func (r personReader) platform(ctx context.Context) ([]personpush.Item, bool, error) {
	if r.s.Advisor == nil || !r.principal.Can(iam.GrantAdmin) {
		return nil, true, nil
	}
	// WITHOUT THE COMPANY'S EMAILS: no device is told of a budget of theirs
	// ([personpush.Platform]), and a book that says nothing would have everybody
	// who is told after an administrator wait for it, at every look.
	s := r.s
	s.Email = nil
	answer, whole := s.platformNotices(ctx)
	var items []personpush.Item
	for _, n := range answer.Notices {
		if item, told := personpush.Platform(n); told {
			items = append(items, item)
		}
	}
	return items, whole, nil
}
