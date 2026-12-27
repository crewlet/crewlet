package authz_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// requester is the ceiling of a turn the principal p woke.
func requester(p iam.Principal) authz.Ceiling {
	return authz.Ceiling{Kind: authz.CeilingRequester, Principal: p}
}

// outsiders is the ceiling of a turn for somebody outside who wrote an email.
var outsiders = authz.Ceiling{Kind: authz.CeilingOutsider, Outsider: "email:7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"}

// AN AGENT NEVER DISCLOSES TO, OR WRITES FOR, A REQUESTER WHO COULD NOT.
//
// The confused deputy, as a table. The agent `ops-bot` may read and fill in a
// board shared with it; Mallory, who may not open it, messages the agent. Every
// verb the agent takes in her turn is decided again for her: a read of the
// board she cannot open is refused ([authz.ReasonCeiling], naming nothing),
// and so is a write into it. A requester who may take the verb is no ceiling
// at all, and a turn nobody woke is bounded by the agent alone. Mutation: skip
// the requester's decision and Mallory reads the board.
func TestAnAgentNeverDisclosesToOrWritesForARequesterWhoCouldNot(t *testing.T) {
	t.Parallel()
	bot := seat("ops-bot", iam.Apps...)
	mallory := personLeading("mallory", iam.Apps...)
	viewer := personLeading("sre")
	board := artifact("jane", seatShare("ops-bot", artifacts.RoleContributor),
		seatShare("sre", artifacts.RoleContributor))
	for _, c := range []struct {
		name    string
		ceiling authz.Ceiling
		action  authz.Action
		admit   bool
	}{
		{"nobody woke it, reading", authz.Ceiling{Kind: authz.CeilingNone},
			authz.ActionArtifactRead, true},
		{"Mallory woke it, reading", requester(mallory), authz.ActionArtifactRead, false},
		{"Mallory woke it, reading the data", requester(mallory),
			authz.ActionArtifactDataRead, false},
		{"Mallory woke it, writing the data", requester(mallory),
			authz.ActionArtifactDataWrite, false},
		{"a colleague it is shared with woke it, reading", requester(viewer),
			authz.ActionArtifactRead, true},
		{"and writing the data", requester(viewer), authz.ActionArtifactDataWrite, true},
		{"a stranger woke it, reading", authz.Ceiling{Kind: authz.CeilingStranger},
			authz.ActionArtifactRead, false},
		{"an outsider wrote it an email, reading", outsiders, authz.ActionArtifactRead, true},
		{"and writing the data", outsiders, authz.ActionArtifactDataWrite, true},
		{"a ceiling nobody filled in", authz.Ceiling{}, authz.ActionArtifactRead, false},
	} {
		d := authz.DecideWithin(t.Context(), bot, c.ceiling, c.action, board, nimbus(),
			decidedOn)
		if d.Unknown() || d.Allowed != c.admit {
			t.Errorf("%s: decided %+v, want admitted=%v", c.name, d, c.admit)
		}
		if !c.admit && (d.Reason != authz.ReasonCeiling || len(d.Grants) != 0) {
			t.Errorf("%s: refused %+v, want the ceiling naming nothing", c.name, d)
		}
	}
}

// ANYBODY WHO CAN MESSAGE AN AGENT STEERS ITS EDITS TO ITS OWN WORK, AND
// NOTHING ELSE OF IT — IN AN APP THEY USE.
//
// On the agent's own artifact, a requester who uses the artifacts app and
// cannot open it may still have the agent publish a fix, rename it, add an
// asset, reshape or fill in its data, and create a new one. They may NOT have
// it read the artifact back, nor share it with them (the same read one step
// removed). The app is asked before the spare (ADR-0109): a requester without
// the artifacts app, or a stranger, steers none of its edits except one no app
// gates, such as filling in the agent's own data. On somebody else's artifact
// nothing is steered. Mutation: spare every verb on the agent's own artifact,
// or none, or ask the spare before the app, and this goes red.
func TestAnAgentsOwnEditsAreSteeredAndItsReadsAreNot(t *testing.T) {
	t.Parallel()
	bot := seat("ops-bot", iam.Apps...)
	own := agentOwned("ops-bot")
	theirs := artifact("jane", seatShare("ops-bot", artifacts.RoleContributor))
	mallory := requester(personLeading("mallory", iam.GrantArtifacts))
	noApp := requester(personLeading("mallory"))
	stranger := authz.Ceiling{Kind: authz.CeilingStranger}
	for _, c := range []struct {
		name    string
		action  authz.Action
		object  authz.Object
		ceiling authz.Ceiling
		admit   bool
	}{
		{"publishing a fix", authz.ActionArtifactPublish, own, mallory, true},
		{"renaming it", authz.ActionArtifactUpdate, own, mallory, true},
		{"adding an asset", authz.ActionArtifactAsset, own, mallory, true},
		{"reshaping its data", authz.ActionArtifactSchema, own, mallory, true},
		{"filling in its data", authz.ActionArtifactDataWrite, own, mallory, true},
		{"creating one of its own", authz.ActionArtifactCreate,
			authz.Object{Kind: authz.KindArtifact, Owner: "ops-bot"}, mallory, true},
		{"publishing a fix for somebody who does not use artifacts", authz.ActionArtifactPublish, own,
			noApp, false},
		{"creating one for somebody who does not use artifacts", authz.ActionArtifactCreate,
			authz.Object{Kind: authz.KindArtifact, Owner: "ops-bot"}, noApp, false},
		{"filling in its data for somebody who does not use artifacts", authz.ActionArtifactDataWrite, own,
			noApp, true},
		{"a stranger steering an edit", authz.ActionArtifactPublish, own, stranger, false},
		{"a stranger filling in its data", authz.ActionArtifactDataWrite, own, stranger, true},
		{"reading it back", authz.ActionArtifactRead, own, mallory, false},
		{"reading its data back", authz.ActionArtifactDataQuery, own, mallory, false},
		{"sharing it", authz.ActionArtifactShare, own, mallory, false},
		{"unsharing it", authz.ActionArtifactUnshare, own, mallory, false},
		{"a stranger reading it", authz.ActionArtifactRead, own, stranger, false},
		{"writing somebody else's", authz.ActionArtifactDataWrite, theirs, mallory, false},
		{"a stranger writing somebody else's", authz.ActionArtifactDataWrite, theirs,
			stranger, false},
	} {
		d := authz.DecideWithin(t.Context(), bot, c.ceiling, c.action, c.object, nimbus(),
			decidedOn)
		if d.Unknown() || d.Allowed != c.admit {
			t.Errorf("%s: decided %+v, want admitted=%v", c.name, d, c.admit)
		}
	}
}

// THE AGENT'S OWN REFUSAL IS THE ANSWER, AND A REQUESTER NOBODY CAN DECIDE IS
// UNKNOWN.
//
// The ceiling only ever narrows: a verb the agent itself may not take is
// refused on the agent's own rule, whoever woke it, so the refusal names what
// the agent lacks. And a requester whose relation the chart cannot answer is
// "this node cannot tell", never a refusal. Mutation: decide the requester
// first and the agent's own refusal reads as the ceiling.
func TestTheCeilingOnlyNarrowsAndCannotTellIsNotNo(t *testing.T) {
	t.Parallel()
	bot := seat("ops-bot", iam.Apps...)
	lead := requester(personLeading("cto", iam.Apps...))
	for whom, c := range map[string]authz.Ceiling{"its lead": lead, "an outsider": outsiders} {
		d := authz.DecideWithin(t.Context(), bot, c, authz.ActionArtifactTrash,
			agentOwned("ops-bot"), nimbus(), decidedOn)
		if d.Allowed || d.Reason != authz.ReasonSeatRefused {
			t.Errorf("an agent trashing its own artifact for %s decided %+v, want "+
				"refused as a seat", whom, d)
		}
	}
	d := authz.DecideWithin(t.Context(), bot, lead, authz.ActionArtifactRead, artifact("jane"),
		nimbus(), decidedOn)
	if !d.NotFound() {
		t.Errorf("an agent reading what it holds no relation to decided %+v, want not "+
			"found on its own rule", d)
	}

	// THE SRE'S UNIT IS WHAT ADMITS THEM, and a chart that cannot answer
	// cannot say. The agent's own seat share needs no chart.
	board := artifact("jane", seatShare("ops-bot", artifacts.RoleViewer),
		unitShare("sre", artifacts.RoleViewer))
	behind := errors.New("behind")
	d = authz.DecideWithin(t.Context(), bot, requester(personLeading("sre")),
		authz.ActionArtifactRead, board, chart{err: behind}, decidedOn)
	if !errors.Is(d.Err, behind) {
		t.Errorf("a requester the chart cannot place decided %+v, want unknown", d)
	}
	if !authz.CeilingNone.Valid() || authz.CeilingKind("").Valid() {
		t.Error("the ceiling kinds do not validate as declared")
	}
}

// AN OUTSIDER WHOSE EMAIL PASSED THE COMPANY'S CHECKS BOUNDS NOTHING, so the agent works
// for them with all it holds, and with nothing it does not: over the whole table each
// verb is answered as the agent's own turn is. Of the kinds they and nobody are the
// only two, and a ceiling nobody filled in is neither.
//
// Mutation: hold the outsider to a stranger's apps, or read the zero as unbounded, and
// this goes red.
func TestAnOutsiderBoundsNothingOfWhatTheAgentHolds(t *testing.T) {
	t.Parallel()
	bot := seat("cto", iam.Apps...)
	admitted := 0
	for _, a := range authz.Actions() {
		object := objectFor(appsOf(a))
		own := authz.Decide(t.Context(), bot, a, object, nimbus(), decidedOn)
		if own.Allowed {
			admitted++
		}
		for half, decide := range map[string]func(authz.Ceiling) authz.Decision{
			"the relation": func(c authz.Ceiling) authz.Decision {
				return authz.DecideWithin(t.Context(), bot, c, a, object, nimbus(), decidedOn)
			},
			"the app": func(c authz.Ceiling) authz.Decision {
				return authz.DecideWithinApps(t.Context(), bot, c, a, object, nimbus(), decidedOn)
			},
		} {
			if got := decide(outsiders); got.Allowed != own.Allowed || got.Reason != own.Reason {
				t.Errorf("%s, as far as %s goes: decided %+v for an outsider and %+v for the agent itself", a, half,
					got, own)
			}
		}
	}
	if admitted == 0 {
		t.Error("the agent may take no verb, so the walk held nothing")
	}
	for kind, want := range map[authz.CeilingKind]bool{authz.CeilingNone: true, authz.CeilingOutsider: true,
		authz.CeilingRequester: false, authz.CeilingStranger: false, "": false, "guild": false} {
		if got := (authz.Ceiling{Kind: kind}).Unbounded(); got != want {
			t.Errorf("a ceiling of kind %q is unbounded: %v, want %v", kind, got, want)
		}
	}
	for _, kind := range authz.CeilingKinds {
		if !kind.Valid() {
			t.Errorf("the kind %q is not valid", kind)
		}
	}
}
