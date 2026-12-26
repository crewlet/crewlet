package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A CREDENTIAL IS PLACED BY ITS LOGIN'S NAMESPACE, AND ONLY THERE (ADR-0109).
//
// A turn a credential acting as no seat woke is worked for it as THIS node
// resolves it: a `token:` login by this node's Tier A alone (another node's
// token is nobody here, whatever the directory holds), any other login by the
// directory alone, as an active service account bound to no seat. A token
// bound to a seat is the person's. Every principal placed holds apps, never
// admin; a directory this node cannot vouch for is unknown, never a stranger.
//
// Mutation: consult the directory for an undeclared `token:` login — another
// node's token is placed with the directory's admin row; drop the seat check
// on a service account — the bound account is placed.
func TestACredentialIsPlacedByItsLoginsNamespaceAlone(t *testing.T) {
	t.Parallel()
	machineRow := func(id, login, seat string, stage iam.Stage, grants ...iam.Grant) iamdomain.Sighting {
		return iamdomain.Sighting{ID: id, Kind: iam.KindMachine, Stage: stage, Login: login, Seat: seat,
			Grants: grants}
	}
	dir := fakeBindings{rows: map[string]iamdomain.Sighting{
		"deploy-bot": machineRow("018f3a9c-0000-7000-8000-0000000000d1", "deploy-bot", "",
			iam.StageActive, iam.GrantDoclet, iam.GrantAdmin),
		"paused-bot": machineRow("018f3a9c-0000-7000-8000-0000000000d2", "paused-bot", "",
			iam.StageSuspended, iam.GrantWorklet),
		"seated-bot": machineRow("018f3a9c-0000-7000-8000-0000000000d3", "seated-bot", "platform-lead",
			iam.StageActive, iam.GrantWorklet),
		"ana": {ID: "018f3a9c-0000-7000-8000-0000000000d4", Kind: iam.KindPerson, Stage: iam.StageActive,
			Login: "ana", Seat: "ana", Grants: []iam.Grant{iam.GrantWorklet}},
		// A ROW UNDER A TOKEN'S LOGIN this node's Tier A does not declare,
		// carrying admin: never a credential here.
		"token:elsewhere": machineRow("018f3a9c-0000-7000-8000-0000000000d5", "token:elsewhere", "",
			iam.StageActive, iam.GrantAdmin),
		// A TIER A TOKEN BOUND TO A SEAT, whose writes are the person's.
		"token:ops": boundMachine(),
	}}
	tokens := map[string][]iam.Grant{
		"ci":  {iam.GrantWorklet},
		"ops": {iam.GrantAdmin},
		"all": {iam.GrantAdmin},
	}
	for _, c := range []struct {
		login  string
		placed bool
		apps   []iam.Grant
	}{
		{"token:ci", true, []iam.Grant{iam.GrantWorklet}},
		{"token:all", true, iam.Apps},
		{"token:ops", false, nil},
		{"token:elsewhere", false, nil},
		{"token:unknown", false, nil},
		{"deploy-bot", true, []iam.Grant{iam.GrantDoclet, iam.GrantWorklet, iam.GrantArtifacts, iam.GrantChatlet,
			iam.GrantGitlet, iam.GrantAtlas}},
		{"paused-bot", false, nil},
		{"seated-bot", false, nil},
		{"ana", false, nil},
		{"nobody", false, nil},
	} {
		p, placed, err := credentialOf(t.Context(), dir, tokens, c.login)
		if err != nil {
			t.Errorf("%s: %v", c.login, err)
			continue
		}
		if placed != c.placed {
			t.Errorf("%s placed: %v, want %v", c.login, placed, c.placed)
			continue
		}
		if !placed {
			continue
		}
		if p.Kind != iam.KindMachine || p.Login != c.login || !p.Stage.MayAct() ||
			!slices.Equal(p.Grants, c.apps) || slices.Contains(p.Grants, iam.GrantAdmin) {
			t.Errorf("%s placed as %+v, want an active machine using %v and never admin",
				c.login, p, c.apps)
		}
	}

	// A DIRECTORY THIS NODE CANNOT VOUCH FOR is unknown: a lagging copy may
	// not have applied the account's removal yet.
	lagging := dir
	lagging.lag = statelog.StallGrace + time.Second
	if _, _, err := credentialOf(t.Context(), lagging, tokens, "deploy-bot"); err == nil {
		t.Error("a service account read off a lagging directory was placed")
	}
	unread := dir
	unread.err = errors.New("the store blinked")
	if _, placed, err := credentialOf(t.Context(), unread, tokens, "deploy-bot"); err == nil || placed {
		t.Errorf("an unreadable directory answered placed=%v, err=%v; want unknown", placed, err)
	}
}

// releaseBot is a directory holding one service account at stage, on seat, with
// Doclet's permission, its rows current through at.
func releaseBot(at uint64, stage iam.Stage, seat string) tokenDirectory {
	return rowsAt(at, tokenDirectory{bound: iamdomain.Sighting{ID: "018f3a9c-0000-7000-8000-0000000000d1",
		Kind: iam.KindMachine, Stage: stage, Login: "ci:release", Seat: seat,
		Grants: []iam.Grant{iam.GrantDoclet}}})
}

// A TURN IS WORKED FOR A SERVICE ACCOUNT WITH ITS APPS ON EVERY NODE: one holding
// no data, and a data node whose own copy is out of service, read them through
// another, as a data node reads its own. There as here a suspended account and a
// bound one are strangers, and so is a person. What this node's copy had reached
// holds: a node behind it is passed over, and the copy's own rows answer. An
// account that copy lacks is unknown, never a stranger.
//
// Mutations: place the account by the binding, and it uses no app off a data
// node's answer; ask with no position, and the suspended account acts again;
// answer the absent row, and an account not applied here is a stranger.
func TestAServiceAccountsAppsAreReadThroughAnotherNode(t *testing.T) {
	t.Parallel()
	shut := func(at uint64) *tokenDirectory {
		d := rowsAt(at, tokenDirectory{err: errors.New("shut")})
		return &d
	}
	held := func(d tokenDirectory) *tokenDirectory { return &d }
	person := releaseBot(50, iam.StageActive, "")
	person.bound.Kind = iam.KindPerson
	lagging := releaseBot(50, iam.StageActive, "")
	lagging.vouch.Lag = statelog.StallGrace + time.Second
	for name, tc := range map[string]struct {
		own, peer *tokenDirectory
		placed    bool
		unknown   bool
	}{
		"no data here":                        {peer: held(releaseBot(50, iam.StageActive, "")), placed: true},
		"no data here, suspended":             {peer: held(releaseBot(50, iam.StageSuspended, ""))},
		"no data here, bound to a seat":       {peer: held(releaseBot(50, iam.StageActive, "platform-lead"))},
		"no data here, a person's login":      {peer: &person},
		"no data here, nobody's":              {peer: held(rowsAt(50, tokenDirectory{}))},
		"no data here, a node can't vouch":    {peer: &lagging, unknown: true},
		"no data here, nobody answers":        {unknown: true},
		"the copy is out":                     {own: shut(40), peer: held(releaseBot(50, iam.StageActive, "")), placed: true},
		"out, suspended since":                {own: held(releaseBot(40, iam.StageActive, "")), peer: held(releaseBot(50, iam.StageSuspended, ""))},
		"out, suspended here, a node behind":  {own: held(releaseBot(40, iam.StageSuspended, "")), peer: held(releaseBot(39, iam.StageActive, ""))},
		"out and shut, a node behind":         {own: shut(40), peer: held(releaseBot(39, iam.StageActive, "")), unknown: true},
		"out, nobody answers, held here":      {own: held(releaseBot(40, iam.StageActive, "")), placed: true},
		"out, nobody answers, too far behind": {own: &lagging, unknown: true},
		"out, nobody answers, not held here":  {own: held(rowsAt(40, tokenDirectory{})), unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				if tc.peer != nil {
					served.set(*tc.peer)
				}
				rows := callerRows{peers: statelessWithDirectory(t, served).router}
				if tc.own != nil {
					rows.own = &ownRows{tokenDirectory: *tc.own}
				}
				p, placed, err := credentialOf(t.Context(), rows, nil, "ci:release")
				if placed != tc.placed || (err != nil) != tc.unknown {
					t.Fatalf("placed = %v (%v), want %v, unknown = %v", placed, err, tc.placed, tc.unknown)
				}
				if placed && (p.Kind != iam.KindMachine || !slices.Equal(p.Grants, []iam.Grant{iam.GrantDoclet})) {
					t.Errorf("placed as %+v, want a machine using Doclet", p)
				}
			})
		})
	}
}

// AN ACCOUNT TAKEN AWAY THROUGH ANOTHER NODE IS A STRANGER HERE AT ONCE, whatever
// this node's own rows go on saying. Mutation: leave the ends held here out of
// callerRows.serviceAccount.
func TestAServiceAccountTakenAwayElsewhereActsForNobodyHere(t *testing.T) {
	t.Parallel()
	own := releaseBot(40, iam.StageActive, "")
	rows := callerRows{own: &ownRows{tokenDirectory: own}, over: &endedThrough{}}
	if _, placed, err := credentialOf(t.Context(), rows, nil, "ci:release"); err != nil || !placed {
		t.Fatalf("the account is placed = %v (%v), want it placed while it stands", placed, err)
	}
	at := own.through.At
	at.Seq = 41
	rows.over.gone(own.bound.ID, 3, iamdomain.Through{At: at})
	if p, placed, err := credentialOf(t.Context(), rows, nil, "ci:release"); err != nil || placed {
		t.Errorf("the account is placed = %v as %+v (%v), want a stranger", placed, p, err)
	}
}

// engineWhoseCopyIsOut is a data node whose identity copy is judged out of service,
// its file never opened and its rows known to reach at, and whose router asks one
// data node serving served.
func engineWhoseCopyIsOut(t *testing.T, served *directoryCopy, at uint64) *Engine {
	t.Helper()
	e := &Engine{router: statelessWithDirectory(t, served).router}
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: new(store.DB).Replicated().Reader(),
		ReachedOn: func() (statelog.Position, time.Time) {
			reached := rowsAt(at, tokenDirectory{}).through
			return reached.At, reached.KeyedTo
		}})
	if err != nil {
		t.Fatal(err)
	}
	withCore(e).iamReader = reader
	e.local = localWith(e, time.Now, func(context.Context, *core) copyVerdict { return copyVerdict{shut: true} })
	e.callerRows(t.Context())
	landed(e.local)
	return e
}

// THE CREDENTIAL A TURN IS WORKED FOR IS PLACED FROM THE ROWS A REQUEST'S CALLER
// IS: on a data node whose own copy is out of service, another's, for a service
// account and for whether a Tier A token is a person's alike.
//
// Mutation: read this node's own rows in turnRequesters.Credential, and neither
// can be placed for as long as the copy is out.
func TestATurnsCredentialIsPlacedWhileTheOwnCopyIsOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		e := engineWhoseCopyIsOut(t, served, 40)
		e.tierATokens = map[string][]iam.Grant{"ops": {iam.GrantWorklet}}
		r := turnRequesters{engine: e}

		served.set(releaseBot(50, iam.StageActive, ""))
		for login, app := range map[string]iam.Grant{"ci:release": iam.GrantDoclet, "token:ops": iam.GrantWorklet} {
			p, placed, err := r.Credential(t.Context(), login)
			if err != nil || !placed || !slices.Equal(p.Grants, []iam.Grant{app}) {
				t.Errorf("%s = (%+v, %v, %v), want it placed using %s", login, p, placed, err, app)
			}
		}
		served.set(rowsAt(50, tokenDirectory{bound: boundMachine()}))
		if p, placed, err := r.Credential(t.Context(), "token:ops"); err != nil || placed {
			t.Errorf("a token bound to a seat = (%+v, %v, %v), want it a person's", p, placed, err)
		}
	})
}

// A CREDENTIAL'S TURN USES ONLY WHAT EVERY ONE OF ITS WRITES CARRIED.
//
// A burst of one token's writes merged into one trigger can span a narrowing:
// the first write carried what the token held then, a later one what it holds
// now. A merge must not launder a constraint, so the turn is worked for the
// token with the apps EVERY write carried — and the requester is read as
// requesterOf reads it, past the seat's own voice and never past a person who
// spoke first.
//
// Mutation: take the first write's apps — the burst uses Doclet, which its
// later write no longer carried.
func TestACredentialsTurnUsesOnlyWhatEveryOneOfItsWritesCarried(t *testing.T) {
	t.Parallel()
	token := func(apps ...iam.Grant) *types.NotificationWriter {
		return notify.FirstPartyWriter(iam.ActorOperator, "token:ci", apps, nil)
	}
	burst := []*events.Event{events.New(types.ExternalNotification{
		NotificationSource: worklet.Source, Sender: "token:ci", Writer: token(iam.GrantWorklet),
		Messages: []types.CoalescedMessage{
			{Sender: "token:ci", Writer: token(iam.GrantWorklet, iam.GrantDoclet)},
			{Sender: "token:ci", Writer: token(iam.GrantWorklet)},
		},
	}, events.TraceContext{})}
	credential := types.InboundInteraction{Sender: types.CanonicalIdentity{
		ExternalID: "token:ci", Platform: worklet.Source, Login: "token:ci"}}
	itself := types.InboundInteraction{Sender: types.CanonicalIdentity{Handle: "swe"}}
	person := types.InboundInteraction{Sender: types.CanonicalIdentity{Handle: "ada"}}

	login, apps := credentialRequesterOf(burst, burst, []types.InboundInteraction{credential, credential}, "swe")
	if login != "token:ci" || !slices.Equal(apps, []iam.Grant{iam.GrantWorklet}) {
		t.Errorf("the burst is worked for %q using %v, want token:ci using Worklet alone", login, apps)
	}
	login, _ = credentialRequesterOf(burst, burst, []types.InboundInteraction{itself, credential}, "swe")
	if login != "token:ci" {
		t.Errorf("past the seat's own voice the turn is worked for %q, want token:ci", login)
	}
	if login, apps := credentialRequesterOf(burst, burst,
		[]types.InboundInteraction{person, credential}, "swe"); login != "" || apps != nil {
		t.Errorf("a turn a person spoke first in is worked for the credential %q (%v); requesterOf "+
			"names the person", login, apps)
	}
	call := []*events.Event{events.New(types.MeetStart{Seat: "swe", Caller: "cto",
		Message: types.MeetMessage{Seq: 1, From: "cto", Text: "can you look"}}, events.TraceContext{})}
	if login, _ := credentialRequesterOf(call, call, []types.InboundInteraction{credential}, "swe"); login != "" {
		t.Errorf("a colleague's call is worked for the credential %q; a call names its calling seat", login)
	}
}

// A CREDENTIAL'S TURN IS STILL ITS TURN WHEN IT RESUMES (ADR-0109). The
// credential and the apps its write carried reach the turn's context at
// dispatch, the launch that records the run's row, and the context a resumed
// segment rebuilds from that row — so every call the turn makes after its
// executor parks, and every call its box makes through the bridge after a
// takeover, is bounded by the token, never by nobody.
//
// Mutation: leave RequesterLogin off describeResume — the resumed turn is
// worked for nobody; off sandboxTurnRef — the launch records no credential.
func TestACredentialsTurnIsStillItsTurnWhenItResumes(t *testing.T) {
	t.Parallel()
	e, _ := starting(t, refusingModels(t))
	company := e.Company()
	body := "the nightly build failed on main"
	wake := events.New(types.ExternalNotification{
		NotificationSource: worklet.Source, SourceEventType: "comment", Sender: "token:ci",
		Body: body, SalientBody: &body,
		Writer:   notify.FirstPartyWriter(iam.ActorOperator, "token:ci", []iam.Grant{iam.GrantWorklet}, nil),
		Metadata: map[string]string{notify.ActorField: "token:ci"},
	}, events.TraceContext{})
	tel, err := e.describeTurn(t.Context(), company, Request{
		RunID: "run-1", Handle: "swe", Events: []*events.Event{wake},
	})
	if err != nil {
		t.Fatalf("describeTurn: %v", err)
	}
	worklets := []iam.Grant{iam.GrantWorklet}
	dispatched := tel.runnerTurn(company, 0, nil, "task", turn.Reply{}, nil).Context
	if dispatched.Requester != "" || dispatched.RequesterLogin != "token:ci" ||
		!slices.Equal(dispatched.RequesterApps, worklets) {
		t.Fatalf("the dispatched turn is worked for seat %q, credential %q using %v; want token:ci "+
			"using Worklet", dispatched.Requester, dispatched.RequesterLogin, dispatched.RequesterApps)
	}
	ref := sandboxTurnRef(t.Context(), dispatched, "SWE")
	if ref.RequesterLogin != "token:ci" || !slices.Equal(ref.RequesterApps, worklets) {
		t.Errorf("the launch records credential %q using %v, want token:ci using Worklet",
			ref.RequesterLogin, ref.RequesterApps)
	}
	// THE RESUMED TURN AS THE COORDINATOR BUILDS IT ([resumedTurn]), off the
	// row the launch wrote.
	run := sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe",
		RequesterLogin: ref.RequesterLogin, RequesterApps: ref.RequesterApps}
	resumed, err := e.describeResume(t.Context(), company, resumeInput{
		Run:  run,
		Turn: resumedTurn(run, company.Org.AgentSeatByHandle("swe"), company.Org, turnctx.NewHolds(run.CodeHolds)),
	})
	if err != nil {
		t.Fatalf("describeResume: %v", err)
	}
	again := resumed.runnerTurn(company, 0, nil, "task", turn.Reply{}, nil).Context
	if again.RequesterLogin != "token:ci" || !slices.Equal(again.RequesterApps, worklets) {
		t.Errorf("the resumed turn is worked for %q using %v, want the credential its row recorded",
			again.RequesterLogin, again.RequesterApps)
	}
}
