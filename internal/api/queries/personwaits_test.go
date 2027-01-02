package queries_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// waitsCompany is Ada, who leads the unit the agent sits in, and Bo, who leads
// nobody.
const waitsCompany = `
name: Acme
providers:
  llm:
    zulu: {model: claude-sonnet-5}
  sandbox: {fake: true}
roles:
  - {name: Bo, handle: bo, kind: human}
units:
  - name: Platform
    id: platform
    lead: ada
    roles:
      - {name: Ada, handle: ada, kind: human}
      - {name: Software Engineer, handle: swe, llm: zulu, token_budget: {day: 5000000}}
      - {name: Release Manager, handle: release-manager, llm: zulu}
token_budget: {month: 90000000}
delegated_decisions:
  enabled: true
  rules:
    - {kinds: [pr_merge], delegates: [release-manager], escalate_to: [bo]}
`

// adasCompany is a company with one thing waiting on Ada in every place something
// can, and the doubles a case breaks, cuts short, or reads its asks back from.
type adasCompany struct {
	queries.Sources
	work  *stubWork
	host  *stubCode
	page  *adasPage
	rooms *stubChat
	spent *coordmemory.Fleet
}

// adasPage is an artifacts estate whose one page is Ada's own.
type adasPage struct {
	*artifactsEstate
	answer artifactsdomain.InboxPage
	err    error
}

func (p *adasPage) Inbox(_ context.Context, q artifactsdomain.InboxQuery) (artifactsdomain.InboxPage, error) {
	p.inboxes = append(p.inboxes, q)
	return p.answer, p.err
}

// readThrough is a chat read record holding exactly this.
type readThrough coord.ChatReadState

func (r readThrough) ChatRead(context.Context, string) (coord.ChatReadState, error) {
	return coord.ChatReadState(r), nil
}

// onlyOf is the chat read records where one seat alone has any.
type onlyOf struct {
	seat  string
	state coord.ChatReadState
}

func (r onlyOf) ChatRead(_ context.Context, seat string) (coord.ChatReadState, error) {
	if seat != r.seat {
		return coord.ChatReadState{}, nil
	}
	return r.state, nil
}

// everyWait stands the company up.
func everyWait(t *testing.T) adasCompany {
	t.Helper()
	company := parsed(t, waitsCompany)
	organization, err := company.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	waited := atlasNow.Add(-time.Hour)
	w := adasCompany{
		work: &stubWork{
			decisions: worklet.DecisionsAnswer{Complete: true, Total: worklet.ClaimTotal{Total: 1},
				Asks: []worklet.AskRow{{Comment: "ask-1", Key: "ENG-1", AskedBy: "swe", AskedAt: waited, Body: "Ship it?"}}},
			inbox: worklet.InboxAnswer{Complete: true, Notices: []worklet.InboxNotice{{RecordID: "work-1", At: waited,
				Reason: worklet.ReasonMention, Kind: worklet.ChangeComment, SubjectKey: "ENG-2", Actor: "swe",
				Excerpt: "@ada look", TaskNow: &worklet.NoticeTask{Title: "Fix the login page"}}}},
		},
		host: atlasCode(),
		page: &adasPage{artifactsEstate: &artifactsEstate{}, answer: artifactsdomain.InboxPage{Complete: true,
			Notices: []artifactsdomain.InboxNotice{{RecordID: "page-1", At: waited, Reason: artifactsdomain.NotifyMention,
				Artifact: qaPage.String(), Remark: "m-1", Excerpt: "@ada see", Actor: "swe", ActorKind: iam.ActorAgent,
				Title: "Prices"}},
			Heads: map[string]artifactsdomain.Head{qaPage.String(): {ID: qaPage, Kind: artifacts.KindHTML,
				Title: "Prices", Owner: "ada", OwnerKind: iam.ActorHuman, HeadNumber: 1,
				Status: artifactsdomain.StatusLive}}}},
		rooms: &stubChat{waits: chatlet.WaitingMessages{Places: []chatlet.WaitingMessage{{
			Waiting:     chatlet.Waiting{ChannelID: cEng, Count: 1},
			ChannelName: "eng", ChannelKind: chatlet.KindPublic, MessageID: "said-1", Author: "swe",
			AuthorKind: chatlet.AuthorKind(iam.ActorAgent), Excerpt: "@ada ready", At: waited}}}},
		spent: coordmemory.NewFleet(),
	}
	repos := w.host.answer
	w.host.answer = func(q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
		if q.Kind != gitlet.ReadInbox {
			return repos(q)
		}
		return gitlet.ReadAnswer{Level: q.Fresh.Level, Inbox: &gitlet.InboxPage{Handle: q.Inbox.Handle,
			Notices: []gitlet.InboxNotice{{RecordID: "code-1", At: waited, Reason: gitlet.ReasonReviewRequested,
				ChangeRef: "web!7", Change: &gitlet.NoticeChange{Title: "Retry once", State: gitlet.ChangeStateOpen}}}}}, nil
	}
	w.Sources = queries.Sources{
		FleetTime: fleettime.New(func() time.Time { return atlasNow }, nil),
		Now:       func() time.Time { return atlasNow },
		Company:   func() (*config.Company, *org.Organization) { return company, organization },
		Chart:     orgchart.Of(organization),
		Work:      w.work,
		Code:      w.host,
		Artifacts: artifactsSeam(w.page.artifactsEstate),
		Chat:      w.rooms,
		ChatReads: readThrough{Muted: []string{cOurs}, Every: []string{cEng}},
		Atlas:     waitingAtlas(t).Atlas,
		Budget:    w.spent,
		Advisor:   emptyAdvisor{},
		Coord:     fleetWith(t, coord.NodeStatus{AlarmsEvaluated: true, Alarms: alarmed}),
		AlarmRuns: func() *coord.AlarmRuns { return &coord.AlarmRuns{} },
		Audience:  sandboxtest.Audiences{},
	}
	w.Artifacts.Reads = w.page
	// THE SECOND IS PUT TO BO, and Ada's to answer as its agent's lead: listed
	// to her, and not waiting on her.
	w.Sandbox = fixedRuns{w.parked("t-1", "ada"), w.parked("t-2", "bo")}
	w.spend(t, "swe", 6000000, nil)
	return w
}

// agent is the id of the agent at handle.
func (w adasCompany) agent(handle string) string {
	_, roster := w.Company()
	id, _ := roster.AgentIDFor(roster.AgentSeatByHandle(handle))
	return id.String()
}

// parked is a run of the engineer's, turn, waiting on an answer put to handle.
func (w adasCompany) parked(turn, handle string) sandbox.PendingRun {
	run := parkedRun()
	run.TurnID, run.AgentID, run.Audience = turn, w.agent("swe"), handle
	return run
}

// alarmed is one alarm of the engine's, old enough to be told.
var alarmed = []coord.AlarmMark{{Kind: string(statelog.KindBackupAge), Since: atlasNow.Add(-6 * time.Hour),
	Settled: true}}

// fleetWith is a fleet of one node for each status, each saying it.
func fleetWith(t *testing.T, statuses ...coord.NodeStatus) coord.Backend {
	t.Helper()
	fleet := queries.StillLeases()
	for i, status := range statuses {
		node := fmt.Sprintf("node-%d", i)
		if _, _, err := fleet.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute, Meta: map[string]any{coord.StatusKey: status.Meta()}}); err != nil {
			t.Fatalf("claim %s: %v", node, err)
		}
	}
	return fleet
}

// spend charges the agent at handle tokens against its own limit and company's.
func (w adasCompany) spend(t *testing.T, handle string, tokens int, company coord.Caps) {
	t.Helper()
	_, roster := w.Company()
	if _, err := w.spent.Charge(t.Context(), coord.ChargeRequest{Seat: coord.AgentScope(w.agent(handle)),
		Tokens: tokens, Windows: coord.WindowsAt(w.FleetTime, time.UTC), OrgCaps: company,
		SeatCaps: coord.Caps(roster.AgentSeatByHandle(handle).TokenBudget)}); err != nil {
		t.Fatalf("charge: %v", err)
	}
}

// waitsAs is a signed-in person on seat holding grants, whose login is not
// their seat's handle, as nobody's has to be.
func waitsAs(t *testing.T, seat string, grants ...iam.Grant) context.Context {
	t.Helper()
	return iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: seat + ".person",
		Kind: iam.KindPerson, Seat: seat, Stage: iam.StageActive, Grants: grants})
}

// asAda is Ada holding every app, and the company's administration.
func asAda(t *testing.T) context.Context {
	t.Helper()
	return waitsAs(t, "ada", iam.AllGrants...)
}

// told is what waits on whoever ctx acts for: every title by the part it came
// from, and each part that did not answer whole, with whether it failed.
func told(ctx context.Context, t *testing.T, s queries.Sources) (map[personpush.Source][]string,
	map[personpush.Source]bool) {

	t.Helper()
	got, err := s.PersonWaits(ctx)
	if err != nil {
		t.Fatalf("what waits: %v", err)
	}
	titles, partial := map[personpush.Source][]string{}, map[personpush.Source]bool{}
	for _, item := range got.Items {
		titles[item.Source] = append(titles[item.Source], item.Title)
	}
	for _, p := range got.Partial {
		partial[p.Source] = p.Err != nil
	}
	return titles, partial
}

// adasWaits is what everyWait tells Ada, by the part it waits in.
var adasWaits = map[personpush.Source]string{
	personpush.SourceAsks:      "Software Engineer needs your answer on ENG-1",
	personpush.SourceRuns:      "Software Engineer needs your answer on ENG-1",
	personpush.SourceWork:      "Software Engineer mentioned you on ENG-2",
	personpush.SourceCode:      "web!7 needs your review",
	personpush.SourceArtifacts: "Software Engineer mentioned you on Prices",
	personpush.SourceChat:      "Software Engineer in #eng",
	personpush.SourceAtlas:     "Checkout: a newer report differs from what you set",
	personpush.SourceBudgets:   "Software Engineer has stopped",
	personpush.SourcePlatform:  "No recent backup",
}

// places is the parts a case names.
func places(named ...personpush.Source) []personpush.Source { return named }

// but is adasWaits less the parts named.
func but(without ...personpush.Source) map[personpush.Source][]string {
	out := map[personpush.Source][]string{}
	for source, title := range adasWaits {
		if !slices.Contains(without, source) {
			out[source] = []string{title}
		}
	}
	return out
}

// same fails unless ctx's person is told want, with partial as each part that
// did not answer whole, true for one that failed.
func same(ctx context.Context, t *testing.T, s queries.Sources, want map[personpush.Source][]string,
	partial map[personpush.Source]bool) {

	t.Helper()
	got, missed := told(ctx, t, s)
	for _, source := range personpush.Sources() {
		if !slices.Equal(got[source], want[source]) {
			t.Errorf("%s tells %q, want %q", source, got[source], want[source])
		}
		failed, short := missed[source]
		wantFailed, wantShort := partial[source]
		if short != wantShort || failed != wantFailed {
			t.Errorf("%s is short %t and failed %t, want %t and %t", source, short, failed, wantShort, wantFailed)
		}
	}
}

// WHAT WAITS ON A PERSON IS READ IN EVERY PLACE SOMETHING CAN, each part under
// its own name, and a run they could answer in somebody else's stead is not told
// them as theirs.
//
// Mutation: leave any one part out of the list, and it tells nothing; tell every
// run Ada may answer, and Bo's is told her too.
func TestWhatWaitsOnAPersonIsReadInEveryPlace(t *testing.T) {
	t.Parallel()
	if len(adasWaits) != len(personpush.Sources()) {
		t.Fatalf("the fixture waits in %d places, and there are %d", len(adasWaits), len(personpush.Sources()))
	}
	same(asAda(t), t, everyWait(t).Sources, but(), nil)
}

// A CALL ITS DELEGATES LET LAPSE WAITS ON WHOEVER MAY ANSWER IT IN THEIR PLACE:
// the agent's lead is told of it, whom nobody put it to, and not while its
// delegate still has time.
//
// Mutation: read only the runs put to the person, and it is told to nobody.
func TestACallItsDelegatesLetLapseWaitsOnTheLead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		held time.Duration
		want []string
	}{
		"in time": {held: time.Minute},
		"lapsed": {held: delegated.DefaultDeadline + time.Minute,
			want: []string{"Software Engineer asks for your approval on ENG-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := everyWait(t)
			// HELD BY THIS PROCESS, so its deadline is read on its own clock.
			w.Incarnation = "node-a:reader"
			run := w.parked("t-3", "bo")
			run.HeldCall = &sandbox.HeldCall{ID: "0190f3a8-0000-7000-8000-0000000000a1", LaunchID: run.LaunchID,
				Server: "crewlet", Tool: "ask_to_merge", Raw: "ask_to_merge", Fixed: true,
				Approvers: sandbox.HeldApproversRelease, Act: string(delegated.KindPRMerge),
				HeldAt: atlasNow.Add(-tc.held), HeldClock: w.Incarnation,
				Delegation: &sandbox.HeldDelegation{Rule: 1, Delegates: []string{"release-manager"}}}
			w.Sandbox = fixedRuns{run}
			titles, partial := told(waitsAs(t, "ada", iam.GrantWorklet), t, w.Sources)
			if got := titles[personpush.SourceRuns]; !slices.Equal(got, tc.want) || partial[personpush.SourceRuns] {
				t.Errorf("Ada is told %q, want %q, of a call held for %s", got, tc.want, tc.held)
			}
		})
	}
}

// AN ITEM IS DATED BY WHEN IT CAME TO WAIT ON ITS PERSON, never by when it began
// or was last written: somebody who looked in between has not seen it, and one
// told of it is not told again. A notice they put off waits again since it came
// back, a call its delegates were asked first since it was escalated, and what
// nothing dates says so.
//
// Mutation: date a call by when it was held, a question by its run's last write
// or a notice that came back by what it reports, and its case fails.
func TestWhatWaitsIsDatedByWhenItCameToWait(t *testing.T) {
	t.Parallel()
	waited, since := atlasNow.Add(-time.Hour), atlasNow.Add(-10*time.Minute)
	asked := func(edit func(*adasCompany, *sandbox.PendingRun)) func(*testing.T, *adasCompany) {
		return func(_ *testing.T, w *adasCompany) {
			run := w.parked("t-3", "ada")
			run.AskedAt, run.UpdatedAt = waited, since
			edit(w, &run)
			w.Sandbox = fixedRuns{run}
		}
	}
	held := func(delegation sandbox.HeldDelegation) func(*adasCompany, *sandbox.PendingRun) {
		return func(w *adasCompany, run *sandbox.PendingRun) {
			// HELD BY THIS PROCESS, so its deadline is read on its own clock.
			w.Incarnation = "node-a:reader"
			delegation.Rule, delegation.Delegates = 1, []string{"release-manager"}
			run.HeldCall = &sandbox.HeldCall{ID: "0190f3a8-0000-7000-8000-0000000000a1", LaunchID: run.LaunchID,
				Server: "crewlet", Tool: "ask_to_merge", Raw: "ask_to_merge", Fixed: true,
				Approvers: sandbox.HeldApproversRelease, Act: string(delegated.KindPRMerge),
				HeldAt: atlasNow.Add(-delegated.DefaultDeadline - time.Minute), HeldClock: w.Incarnation,
				Delegation: &delegation}
		}
	}
	for name, tc := range map[string]struct {
		source personpush.Source
		edit   func(*testing.T, *adasCompany)
		want   time.Time
	}{
		"a question":          {source: personpush.SourceAsks, want: waited},
		"an agent's question": {personpush.SourceRuns, asked(func(*adasCompany, *sandbox.PendingRun) {}), waited},
		"a call its delegates escalated": {personpush.SourceRuns,
			asked(held(sandbox.HeldDelegation{Escalated: &sandbox.HeldEscalation{At: since}})), since},
		"a call its delegates let lapse": {personpush.SourceRuns, asked(held(sandbox.HeldDelegation{})), time.Time{}},
		"a call nobody is a delegate for now": {personpush.SourceRuns, func(t *testing.T, w *adasCompany) {
			asked(held(sandbox.HeldDelegation{}))(t, w)
			company := parsed(t, strings.Replace(waitsCompany, "enabled: true", "enabled: false", 1))
			_, organization := w.Company()
			w.Company = func() (*config.Company, *org.Organization) { return company, organization }
		}, time.Time{}},
		"a notice": {source: personpush.SourceWork, want: waited},
		"a notice put off, and back": {personpush.SourceWork, func(_ *testing.T, w *adasCompany) {
			w.work.inbox.Notices[0].SnoozedUntil = &since
		}, since},
		"a notice of code put off, and back": {personpush.SourceCode, func(_ *testing.T, w *adasCompany) {
			read := w.host.answer
			w.host.answer = func(q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
				a, err := read(q)
				if q.Kind == gitlet.ReadInbox {
					a.Inbox.Notices[0].SnoozedUntil = &since
				}
				return a, err
			}
		}, since},
		"a comment put off, and back": {personpush.SourceArtifacts, func(_ *testing.T, w *adasCompany) {
			w.page.answer.Notices[0].SnoozedUntil = &since
		}, since},
		"a message":             {source: personpush.SourceChat, want: waited},
		"a report of the atlas": {source: personpush.SourceAtlas},
		"a spent limit":         {source: personpush.SourceBudgets},
		"an alarm":              {source: personpush.SourcePlatform},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := everyWait(t)
			if tc.edit != nil {
				tc.edit(t, &w)
			}
			got, err := w.PersonWaits(asAda(t))
			if err != nil {
				t.Fatalf("what waits: %v", err)
			}
			items := slices.DeleteFunc(got.Items, func(i personpush.Item) bool { return i.Source != tc.source })
			if len(items) != 1 || !items[0].At.Equal(tc.want) {
				t.Errorf("Ada is told %+v, want one thing dated %s", items, tc.want)
			}
		})
	}
}

// DO-NOT-DISTURB IS READ AS ITS PERSON SET IT, and nobody has one where the
// engine keeps no chat for them. A record that cannot be read is an error, never
// somebody who asked for no quiet.
//
// Mutation: answer an unreadable record with the zero instant, or ask a
// colleague's.
func TestDoNotDisturbIsReadAsItsPersonSetIt(t *testing.T) {
	t.Parallel()
	until := atlasNow.Add(time.Hour)
	for name, tc := range map[string]struct {
		as     context.Context
		edit   func(*adasCompany)
		want   time.Time
		failed bool
	}{
		"set":                     {as: asAda(t), want: until},
		"not set":                 {as: asAda(t), edit: func(w *adasCompany) { w.ChatReads = readThrough{} }},
		"no chat of the engine's": {as: asAda(t), edit: func(w *adasCompany) { w.Chat = notHere{} }},
		"no chat app":             {as: waitsAs(t, "ada")},
		"unreadable": {as: asAda(t), edit: func(w *adasCompany) { w.ChatReads = &unreadableReads{} },
			failed: true},
	} {
		w := everyWait(t)
		w.ChatReads = onlyOf{"ada", coord.ChatReadState{DNDUntil: until}}
		if tc.edit != nil {
			tc.edit(&w)
		}
		if got, err := w.PersonQuiet(tc.as); !got.Equal(tc.want) || (err != nil) != tc.failed {
			t.Errorf("%s: quiet until %s, %v; want %s, failed %t", name, got, err, tc.want, tc.failed)
		}
	}
}

// EVERY PART IS READ AS THE PERSON: their own record under their seat's handle,
// unread, without what they put off, at the level their own screens read at, a
// whole page at once, and chat by the marks they set.
//
// Mutation: read them under the login, or leave any one term of the query out.
func TestWhatWaitsIsReadAsThePersonItWaitsOn(t *testing.T) {
	t.Parallel()
	w := everyWait(t)
	told(asAda(t), t, w.Sources)
	stale := statelog.DefaultReadLevel(statelog.SurfaceDashboard)
	if q := w.work.decisionsQuery; q.Handle != "ada" || q.Level != stale {
		t.Errorf("the questions were asked as %+v, want ada's at %s", q, stale)
	}
	if q := w.work.inboxQuery; q.Handle != "ada" || !q.Unread || q.Snoozed != inbox.SnoozeExclude ||
		q.Limit != inbox.MaxRows || q.Level != stale {
		t.Errorf("the tracker's notices were asked as %+v", q)
	}
	i := slices.IndexFunc(w.host.asked, func(q gitlet.ReadQuery) bool { return q.Kind == gitlet.ReadInbox })
	if i < 0 {
		t.Fatal("Gitlet was asked for no inbox")
	}
	if q := w.host.asked[i]; q.Asker.Seat != "ada" || q.Limit != inbox.MaxRows || q.Fresh.Level != stale ||
		q.Inbox.Handle != "ada" || !q.Inbox.Unread || q.Inbox.Snoozed != inbox.SnoozeExclude {
		t.Errorf("Gitlet's notices were asked as %+v for %+v", q, *q.Inbox)
	}
	if q := w.page.lastInbox(); q.Handle != "ada" || !q.Unread || q.Snoozed != inbox.SnoozeExclude ||
		q.Limit != inbox.MaxRows || q.Fresh.Level != stale {
		t.Errorf("the artifacts' notices were asked as %+v", q)
	}
	marks := w.rooms.waiting.Marks
	if w.rooms.viewer != "ada" || w.rooms.fresh.Level != stale || !marks.Known || !marks.Muted[cOurs] ||
		!marks.Every[cEng] {

		t.Errorf("chat was asked as %q at %s with the marks %+v", w.rooms.viewer, w.rooms.fresh.Level, marks)
	}
}

// NOBODY IS TOLD OF WHAT IS NOT THEIRS TO READ, and it is no failure either:
// without an app its part holds nothing for them and is not read, and what no
// app keeps is told all the same.
//
// Mutation: read any one part whatever the person holds.
func TestWhatWaitsIsOnlyWhatThePersonMayRead(t *testing.T) {
	t.Parallel()
	w := everyWait(t)
	want := but(personpush.SourceWork, personpush.SourceCode, personpush.SourceChat, personpush.SourceAtlas,
		personpush.SourcePlatform)
	// THE WORK ITEM A RUN IS ABOUT is the tracker's, and is not named to her.
	want[personpush.SourceRuns] = []string{"Software Engineer needs your answer"}
	same(waitsAs(t, "ada"), t, w.Sources, want, nil)
	if w.work.inboxQuery.Handle != "" || len(w.host.asked) != 0 || w.rooms.reads != 0 {
		t.Errorf("the tracker was asked for %q, Gitlet %d times and chat %d times, for somebody without their apps",
			w.work.inboxQuery.Handle, len(w.host.asked), w.rooms.reads)
	}
	// WHOEVER HOLDS NO SEAT reads no room and set nothing in the atlas, apps or
	// none: its two parts hold nothing for them.
	w = everyWait(t)
	titles, partial := told(iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: "eve",
		Kind: iam.KindPerson, Stage: iam.StageActive, Grants: iam.AllGrants}), t, w.Sources)
	for _, source := range places(personpush.SourceChat, personpush.SourceAtlas) {
		if _, short := partial[source]; short || len(titles[source]) != 0 {
			t.Errorf("a person with no seat is told %q of %s, short %t", titles[source], source, short)
		}
	}
	// ANOTHER'S PAGE, whose access Ada has lost since the comment.
	w = everyWait(t)
	head := w.page.answer.Heads[qaPage.String()]
	head.Owner = "bo"
	w.page.answer.Heads[qaPage.String()] = head
	same(asAda(t), t, w.Sources, but(personpush.SourceArtifacts), nil)
}

// notHere is a chat kept somewhere else than the engine.
type notHere struct{ queries.ChatReader }

func (notHere) Kept() error { return errNotOurs }

// A PART THIS COMPANY OR THIS NODE DOES NOT HAVE holds nothing, and is no
// failure: a company whose chat is a vendor's is told of it there.
//
// Mutation: read a source without asking whether it is served, and the case
// panics on it or reports it failed.
func TestWhatIsNotServedHereHoldsNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		take    func(*adasCompany)
		without []personpush.Source
	}{
		"no tracker": {func(w *adasCompany) { w.Work = nil }, places(personpush.SourceAsks, personpush.SourceWork)},
		"a vendor's tracker": {func(w *adasCompany) { w.Work = absentWork{err: errNotOurs} },
			places(personpush.SourceAsks, personpush.SourceWork)},
		"no sandbox": {func(w *adasCompany) { w.Sandbox = nil }, places(personpush.SourceRuns)},
		"no code host": {func(w *adasCompany) { w.host.unserved = &queries.NotFound{Reason: "no_code"} },
			places(personpush.SourceCode)},
		"no artifacts":    {func(w *adasCompany) { w.Artifacts = nil }, places(personpush.SourceArtifacts)},
		"no chat":         {func(w *adasCompany) { w.Chat = nil }, places(personpush.SourceChat)},
		"a vendor's chat": {func(w *adasCompany) { w.Chat = notHere{} }, places(personpush.SourceChat)},
		"no atlas":        {func(w *adasCompany) { w.Atlas = nil }, places(personpush.SourceAtlas)},
		"no Advisor":      {func(w *adasCompany) { w.Advisor = nil }, places(personpush.SourcePlatform)},
		"a managed document": {func(w *adasCompany) { w.CompanyWriters = []string{"token:gitops"} },
			places(personpush.SourceBudgets)},
		"no seat's limit met": {func(w *adasCompany) { w.Budget = coordmemory.NewFleet() }, places(personpush.SourceBudgets)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := everyWait(t)
			tc.take(&w)
			same(asAda(t), t, w.Sources, but(tc.without...), nil)
		})
	}
}

// failingWork is a tracker one of whose reads fails.
type failingWork struct {
	*stubWork
	asks, notices error
}

func (f failingWork) Decisions(ctx context.Context, q worklet.DecisionsQuery, now time.Time,
	zone *time.Location) (worklet.DecisionsAnswer, error) {

	answer, err := f.stubWork.Decisions(ctx, q, now, zone)
	return answer, cmp.Or(f.asks, err)
}

func (f failingWork) Inbox(ctx context.Context, q worklet.InboxQuery, now time.Time) (worklet.InboxAnswer, error) {
	answer, err := f.stubWork.Inbox(ctx, q, now)
	return answer, cmp.Or(f.notices, err)
}

// uncounted is a company's token counters nobody can reach.
type uncounted struct{}

func (uncounted) Usage(context.Context, coord.Windows) ([]coord.Usage, error) {
	return nil, coord.ErrUnavailable
}

// ONE PART THAT CANNOT BE READ LEAVES THE REST TOLD, and is named with why: a
// person is told of a review while the chat store does not answer, and nobody
// takes the silence of what failed for nothing waiting.
//
// Mutation: answer any failure as a part that holds nothing, or let it end the
// whole read.
func TestAPartThatCannotBeReadIsNamedAndTheRestTold(t *testing.T) {
	t.Parallel()
	down := errors.New("the store did not answer")
	for name, tc := range map[string]struct {
		broken func(*adasCompany)
		failed []personpush.Source
	}{
		"the questions": {func(w *adasCompany) { w.Work = failingWork{stubWork: w.work, asks: down} },
			places(personpush.SourceAsks)},
		"the runs": {func(w *adasCompany) { w.Sandbox = unreachableRuns{} }, places(personpush.SourceRuns)},
		"the tracker's notices": {func(w *adasCompany) { w.Work = failingWork{stubWork: w.work, notices: down} },
			places(personpush.SourceWork)},
		"a tracker no node can say it keeps": {func(w *adasCompany) { w.Work = absentWork{err: errNotUpYet} },
			places(personpush.SourceAsks, personpush.SourceWork)},
		"Gitlet's notices": {func(w *adasCompany) {
			read := w.host.answer
			w.host.answer = func(q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
				if q.Kind == gitlet.ReadInbox {
					return gitlet.ReadAnswer{}, down
				}
				return read(q)
			}
		}, places(personpush.SourceCode)},
		"the artifacts' notices": {func(w *adasCompany) { w.page.err = down },
			places(personpush.SourceArtifacts)},
		"the rooms": {func(w *adasCompany) { w.rooms.err = down }, places(personpush.SourceChat)},
		"what they have read in chat": {func(w *adasCompany) { w.ChatReads = &unreadableReads{} },
			places(personpush.SourceChat)},
		"the atlas": {func(w *adasCompany) {
			w.Atlas.(*builtin.AtlasDeps).Settings = func(context.Context) (builtin.AtlasSettings, bool) {
				return builtin.AtlasSettings{}, false
			}
		}, places(personpush.SourceAtlas)},
		"the token counters": {func(w *adasCompany) { w.Budget = uncounted{} },
			places(personpush.SourceBudgets)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := everyWait(t)
			tc.broken(&w)
			partial := map[personpush.Source]bool{}
			for _, source := range tc.failed {
				partial[source] = true
			}
			same(asAda(t), t, w.Sources, but(tc.failed...), partial)
		})
	}
}

// halfRead is an atlas log this node has not decoded the whole of.
type halfRead struct{ gather.Log }

func (l halfRead) Live(ctx context.Context, fresh statelog.Freshness) (atlasdomain.Live, error) {
	live, err := l.Log.Live(ctx, fresh)
	live.Complete = false
	return live, err
}

// A PART THAT HOLDS MORE THAN IT ANSWERED IS SAID TO, and what it did answer is
// told: something missing from it still waits, for all anybody knows.
//
// Mutation: call any one of them whole.
func TestAPartReadShortIsSaidToHoldMore(t *testing.T) {
	t.Parallel()
	more := func(q gitlet.ReadQuery, a gitlet.ReadAnswer) gitlet.ReadAnswer {
		if q.Kind == gitlet.ReadInbox {
			a.Next = "older"
		}
		return a
	}
	for name, tc := range map[string]struct {
		cut    func(*adasCompany)
		source personpush.Source
	}{
		"questions past the page":   {func(w *adasCompany) { w.work.decisions.Total.Total = 2 }, personpush.SourceAsks},
		"questions past the count":  {func(w *adasCompany) { w.work.decisions.Total.Capped = true }, personpush.SourceAsks},
		"questions on a log behind": {func(w *adasCompany) { w.work.decisions.Complete = false }, personpush.SourceAsks},
		"older notices of work":     {func(w *adasCompany) { w.work.inbox.NextCursor = "older" }, personpush.SourceWork},
		"notices on a log behind":   {func(w *adasCompany) { w.work.inbox.Complete = false }, personpush.SourceWork},
		"older notices of a page":   {func(w *adasCompany) { w.page.answer.Next = "older" }, personpush.SourceArtifacts},
		"older notices of code": {func(w *adasCompany) {
			read := w.host.answer
			w.host.answer = func(q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
				a, err := read(q)
				return more(q, a), err
			}
		}, personpush.SourceCode},
		"more rooms": {func(w *adasCompany) { w.rooms.waits.Truncated = true }, personpush.SourceChat},
		"an atlas log half read": {func(w *adasCompany) {
			deps := w.Atlas.(*builtin.AtlasDeps)
			records := deps.Records
			deps.Records = func(ctx context.Context) gather.Sources {
				read := records(ctx)
				read.Log = halfRead{read.Log}
				return read
			}
		}, personpush.SourceAtlas},
		"a node that has not looked yet": {func(w *adasCompany) {
			w.Coord = fleetWith(t, coord.NodeStatus{AlarmsEvaluated: true, Alarms: alarmed}, coord.NodeStatus{})
		}, personpush.SourcePlatform},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := everyWait(t)
			tc.cut(&w)
			same(asAda(t), t, w.Sources, but(), map[personpush.Source]bool{tc.source: false})
		})
	}
}

// halfSeen is an Advisor whose latest run could not read one of its sources.
type halfSeen struct{ emptyAdvisor }

func (halfSeen) LatestRun(context.Context, statelog.Freshness) (advisordomain.RunRow, bool, error) {
	classes, err := json.Marshal([]duty.ScopeRecord{{Class: "work/" + advisor.UnreadFlow,
		Status: advisordomain.ClassUnread}})
	return advisordomain.RunRow{ID: "r", Status: advisordomain.RunDone, Classes: classes}, true, err
}

// WHAT THE ADVISOR'S LATEST RUN COULD NOT READ HIDES NO NOTICE, so the part is
// whole: one it no longer holds has cleared, on a company whose every run leaves
// something unread as on any other.
//
// Mutation: call the part whole only where the run read everything.
func TestAnAdvisorsRunThatReadLessHidesNoNotice(t *testing.T) {
	t.Parallel()
	w := everyWait(t)
	w.Advisor = halfSeen{}
	same(asAda(t), t, w.Sources, but(), nil)
}

// WHAT WAITS IS READ WITHOUT THE COMPANY'S EMAILS: no device is told of a
// budget of theirs, and while their book says nothing an administrator would
// hear of nothing else either, and whoever is told after them would wait.
//
// Mutation: read every notice that the Inbox shows.
func TestWhatWaitsIsReadWithoutTheEmails(t *testing.T) {
	t.Parallel()
	w := everyWait(t)
	w.Email = unreadStop{}
	same(asAda(t), t, w.Sources, but(), nil)
}

// A PART LEFT OUT IS NOT READ, and is said to be: nothing of it is told, and
// nobody takes that for nothing waiting there.
//
// Mutation: read it all the same, or leave it out without a word.
func TestAPartLeftOutIsNotRead(t *testing.T) {
	t.Parallel()
	w := everyWait(t)
	got, err := w.PersonWaits(asAda(t), personpush.SourceChat, personpush.SourceCode)
	if err != nil {
		t.Fatal(err)
	}
	inboxed := slices.ContainsFunc(w.host.asked, func(q gitlet.ReadQuery) bool { return q.Kind == gitlet.ReadInbox })
	if inboxed || w.rooms.reads != 0 {
		t.Errorf("Gitlet was asked for an inbox %t and chat %d times, both left out", inboxed, w.rooms.reads)
	}
	for _, source := range personpush.Sources() {
		out := source == personpush.SourceChat || source == personpush.SourceCode
		if got.Whole(source) == out || got.Answered(source) == out {
			t.Errorf("%s is whole %t and answered %t, left out %t", source, got.Whole(source), got.Answered(source), out)
		}
	}
	if len(got.Partial) != 2 || !errors.Is(got.Partial[0].Err, personpush.ErrLeftOut) ||
		len(got.Items) != len(adasWaits)-2 {
		t.Errorf("the read answered %d things and is short of %+v", len(got.Items), got.Partial)
	}
}

// A SPENT LIMIT IS TOLD TO WHOEVER MAY RAISE IT: a seat's to its lead and to
// the company's administrators, the company's own to those administrators alone.
// Who leads whom is asked only of a limit that stopped something, so a chart
// this node cannot read yet hides nothing where nothing stopped.
//
// Mutation: decide a seat's limit without the unit it sits in, and its lead is
// not told; leave the company's own out, and no administrator is.
func TestASpentLimitIsToldToWhoeverMayRaiseIt(t *testing.T) {
	t.Parallel()
	const seat, everyone = "Software Engineer has stopped", "Every agent has stopped"
	for name, tc := range map[string]struct {
		as     string
		grants []iam.Grant
		spend  func(*testing.T, *adasCompany)
		want   []string
		failed bool
	}{
		"the seat's lead":  {as: "ada", want: []string{seat}},
		"a colleague":      {as: "bo"},
		"an administrator": {as: "bo", grants: []iam.Grant{iam.GrantAdmin}, want: []string{seat}},
		"the company's, to an administrator": {as: "bo", grants: []iam.Grant{iam.GrantAdmin}, want: []string{everyone, seat},
			spend: func(t *testing.T, w *adasCompany) { w.spend(t, "swe", 90000000, coord.Caps{period.Month: 90000000}) }},
		"the company's, to a lead": {as: "ada", want: []string{seat},
			spend: func(t *testing.T, w *adasCompany) { w.spend(t, "swe", 90000000, coord.Caps{period.Month: 90000000}) }},
		"a chart nobody can read": {as: "ada", failed: true,
			spend: func(_ *testing.T, w *adasCompany) { w.Chart = authz.NoChart{} }},
		"a chart nobody can read, with nothing stopped": {as: "ada",
			spend: func(_ *testing.T, w *adasCompany) { w.Chart, w.Budget = authz.NoChart{}, coordmemory.NewFleet() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := everyWait(t)
			if tc.spend != nil {
				tc.spend(t, &w)
			}
			titles, partial := told(waitsAs(t, tc.as, tc.grants...), t, w.Sources)
			if got := titles[personpush.SourceBudgets]; !slices.Equal(got, tc.want) {
				t.Errorf("told %q, want %q", got, tc.want)
			}
			if failed := partial[personpush.SourceBudgets]; failed != tc.failed {
				t.Errorf("failed %t, want %t", failed, tc.failed)
			}
		})
	}
}

// WHOSE WAITS ARE ASKED FOR IS ALWAYS SOMEBODY: a caller nobody could check, and
// one with no record of their own for anything to wait on, are refused, never
// answered that nothing waits.
//
// Mutation: read on without a handle.
func TestWhatWaitsOnNobodyIsRefused(t *testing.T) {
	t.Parallel()
	w := everyWait(t)
	if got, err := w.PersonWaits(t.Context()); err == nil {
		t.Errorf("a caller nobody resolved was told %+v", got)
	}
	nobody := iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Stage: iam.StageActive})
	if got, err := w.PersonWaits(nobody); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("a person with no record was told %+v, %v", got, err)
	}
}
