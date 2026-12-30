package integration

import (
	"slices"
	"strings"
	"testing"
)

// knownKinds is every finding kind this build defines, in no particular
// order. Listed rather than derived, so adding a kind without deciding where
// it ranks fails a test rather than landing on the unknown-kind default.
// advisories are the kinds whose verdict is READY: a note on a working
// integration rather than something blocking it. They are listed rather than
// derived so a kind added without deciding whether it blocks fails a test.
var advisories = []FindingKind{
	FindingCredentialExpiring, FindingGrantExcess, FindingLevelUnavailable, FindingRegistrationOrphaned,
	FindingCoveragePartial, FindingDeliveriesMissed,
}

// isAdvisory reports a kind from the list above.
func isAdvisory(kind FindingKind) bool { return slices.Contains(advisories, kind) }

var knownKinds = []FindingKind{
	FindingCredentialMissing,
	FindingCredentialRejected,
	FindingCredentialExpiring,
	FindingApprovalRequired,
	FindingIngressBlocked,
	FindingIngressPending,
	FindingIdentityFailed,
	FindingIdentityPending,
	FindingUnknownTier,
	FindingGrantShort,
	FindingGrantExcess,
	FindingLevelUnavailable,
	FindingRegistrationOrphaned,
	FindingCoveragePartial,
	FindingDeliveriesMissed,
}

// A pass that found nothing is ready. This is the whole success path: a
// third-party app that converged reports an empty slice rather than having to remember
// to say it is fine.
func TestClassifyNoFindingsIsReady(t *testing.T) {
	got := Classify(nil)
	if got.Phase != PhaseReady || got.Actor != ActorNobody {
		t.Fatalf("no findings classified as %+v, want a ready report", got)
	}
	if got.Outcome() != OutcomeSettled {
		t.Fatalf("a ready report is %q, want %q", got.Outcome(), OutcomeSettled)
	}
}

// THE INVARIANT THIS PACKAGE EXISTS FOR.
//
// The excess-access advisory reports PhaseReady, so anything it outranks
// disappears from the report entirely. Three of the five hand-written
// classifiers this replaces returned it early and hid, variously, a
// short grant, a failed agent, and a webhook that reached nobody.
//
// Paired against every other kind, in both slice orders, the advisory must
// never win.
func TestAdvisoryNeverHidesAProblem(t *testing.T) {
	for _, advisory := range advisories {
		for _, other := range knownKinds {
			if isAdvisory(other) {
				continue
			}
			note := Finding{Kind: advisory, Subject: "ceo"}
			problem := Finding{Kind: other, Subject: "ceo"}

			for _, order := range []struct {
				name string
				in   []Finding
			}{
				{"advisory first", []Finding{note, problem}},
				{"advisory last", []Finding{problem, note}},
			} {
				got := Classify(order.in)
				if got.Phase == PhaseReady {
					t.Errorf("%s (%s) with %s: classified ready, so the %s "+
						"finding is invisible to an operator",
						order.name, advisory, other, other)
				}
				wantPhase, wantActor := other.Verdict()
				if got.Phase != wantPhase || got.Actor != wantActor {
					t.Errorf("%s (%s) with %s: got %s/%s, want %s/%s",
						order.name, advisory, other, got.Phase, got.Actor,
						wantPhase, wantActor)
				}
			}
		}
	}
}

// A kind a newer peer wrote outranks the advisory and nothing else. Ranking
// it worst would let an older node call a healthy company broken; ranking it
// below the advisory would let one spare permission hide a finding this
// binary cannot read.
func TestUnknownKindOutranksOnlyTheAdvisory(t *testing.T) {
	unknown := Finding{Kind: FindingKind("something_a_newer_build_found")}

	for _, advisory := range advisories {
		got := Classify([]Finding{{Kind: advisory}, unknown})
		if got.Phase == PhaseReady {
			t.Fatalf("an unknown kind beside %s classified ready (%+v)", advisory, got)
		}
	}

	for _, other := range knownKinds {
		if isAdvisory(other) {
			continue
		}
		got := Classify([]Finding{unknown, {Kind: other}})
		wantPhase, _ := other.Verdict()
		if got.Phase != wantPhase {
			t.Errorf("unknown kind beat %s: got %s, want %s", other, got.Phase, wantPhase)
		}
	}
}

// A kind no build defines reads as unknown, whatever it is spelled as — the
// empty kind a decoder produces from a row without one included.
func TestAKindThisBuildDoesNotDefineIsNotKnown(t *testing.T) {
	for _, kind := range []FindingKind{"", "a kind a newer build found", "Unknown_Tier"} {
		if kind.Known() {
			t.Errorf("%q reads as a kind this build defines", kind)
		}
	}
}

// The ranking is a STRICT total order over the known kinds. Two kinds sharing
// a rank would make Classify's answer depend on slice order, which is how a
// report starts changing between two passes that found the same things.
func TestSeverityIsAStrictOrder(t *testing.T) {
	seen := map[int]FindingKind{}
	for _, kind := range knownKinds {
		rank := kind.severity()
		if other, dup := seen[rank]; dup {
			t.Errorf("%s and %s share severity %d, so which one is reported "+
				"depends on the order a third-party app happened to emit them", kind, other, rank)
		}
		seen[rank] = kind
	}
	// The advisories are last, which is the property every other test here
	// depends on: a kind whose verdict is ready must not outrank one that
	// blocks, or it hides it.
	worstAdvisory := advisories[0].severity()
	for _, advisory := range advisories {
		worstAdvisory = min(worstAdvisory, advisory.severity())
	}
	for _, kind := range knownKinds {
		if isAdvisory(kind) {
			continue
		}
		if kind.severity() >= worstAdvisory {
			t.Errorf("%s ranks at or below the advisories (%d >= %d)",
				kind, kind.severity(), worstAdvisory)
		}
	}
}

// Every known kind is ranked and judged by a case of its own rather than
// falling through to the unknown-kind default, which would report a finding
// this build defines as one it cannot interpret.
//
// Checked on the RANK rather than on the phase and actor, because a known
// kind is allowed to share a verdict with the default (an unknown tier is
// genuinely degraded and genuinely the operator's, which is what the default
// says too). The rank is what proves the switch has a case for it: the
// default's rank sits between the last real problem and the advisory, and no known
// kind may land there.
func TestEveryKnownKindIsRankedAndJudged(t *testing.T) {
	unknownRank := FindingKind("a kind a newer build found").severity()
	for _, kind := range knownKinds {
		if kind.severity() == unknownRank {
			t.Errorf("%s falls through to the unknown-kind rank %d, so nothing "+
				"here decides how severe it is", kind, unknownRank)
		}
		// AND THE EXPORTED ANSWER AGREES, which is what the vendor
		// conformance suite asks: it once compared verdicts instead and
		// had to name every kind sharing the default's by hand.
		if !kind.Known() {
			t.Errorf("%s is defined here and reads as unknown to Known", kind)
		}
		phase, actor := kind.Verdict()
		if !phase.Valid() {
			t.Errorf("%s maps to phase %q, which is not a phase", kind, phase)
		}
		if !actor.Valid() {
			t.Errorf("%s maps to actor %q, which is not an actor", kind, actor)
		}
	}
}

// The count names how many MORE of the same thing there are, not how many
// findings the pass produced. A total that swept in an unrelated advisory
// would read as another seat needing the same grant.
func TestClassifyCountsOnlyTheWinningKind(t *testing.T) {
	got := Classify([]Finding{
		{Kind: FindingGrantShort, Subject: "ceo", Detail: "ceo needs maintainer"},
		{Kind: FindingGrantShort, Subject: "cto"},
		{Kind: FindingGrantExcess, Subject: "vp"},
	})
	if !strings.Contains(got.Detail, "and 1 more") {
		t.Fatalf("detail %q does not name the one other short grant", got.Detail)
	}
	if strings.Contains(got.Detail, "2 more") {
		t.Fatalf("detail %q counted the advisory as another short grant", got.Detail)
	}
}

// A single finding says what it found and nothing about a count. "an agent
// needs maintainer" and "an agent needs maintainer (and 0 more)" describe the
// same world, and only one of them reads like a sentence.
func TestClassifySingleFindingHasNoCount(t *testing.T) {
	got := Classify([]Finding{{Kind: FindingGrantShort, Detail: "ceo needs maintainer"}})
	if got.Detail != "ceo needs maintainer" {
		t.Fatalf("detail is %q, want the finding's own sentence unchanged", got.Detail)
	}
}

// A finding that carried no detail still produces a sentence. A report whose
// detail is empty sends an operator to the logs for the one thing this
// package exists to save them from.
func TestClassifyFallsBackToASentence(t *testing.T) {
	for _, kind := range knownKinds {
		got := Classify([]Finding{{Kind: kind, Subject: "api-gateway"}})
		if strings.TrimSpace(got.Detail) == "" {
			t.Errorf("%s with no detail produced an empty report detail", kind)
		}
		if !strings.Contains(got.Detail, "api-gateway") {
			t.Errorf("%s: detail %q does not name its subject", kind, got.Detail)
		}
		// A KIND THIS BUILD DEFINES HAS A SENTENCE OF ITS OWN. The default
		// is for a kind a newer peer wrote, and it can only repeat the
		// kind's name back.
		if strings.Contains(got.Detail, string(kind)) {
			t.Errorf("%s falls back to the unknown kind's sentence: %q", kind, got.Detail)
		}
	}
}

// dangling are the words a sentence cannot end on before its " for "
// subject: a preposition, or a "to" whose verb was left out.
var dangling = []string{"for", "to", "at", "of", "about", "with", "from", "in", "on", "by"}

// EVERY KIND'S SENTENCE NAMES ITS SUBJECT ONCE, reading on into it: a finding
// with no words of its own (a vendor that gives none, or a record that cut
// them) is titled by it, so "asks for for sre" reached a person's list.
//
// Mutation: end a kind's sentence on "for", and its subject follows a doubled
// word; end coverage_partial's on "as it was asked to", and its subject hangs
// on "to".
func TestEveryKindsSentenceNamesItsSubjectOnce(t *testing.T) {
	t.Parallel()
	for _, kind := range append(slices.Clone(knownKinds), "a kind a newer build found") {
		said := kind.sentence("sre")
		words := strings.Fields(said)
		for i := 1; i < len(words); i++ {
			if strings.EqualFold(words[i-1], words[i]) {
				t.Errorf("%s says %q, repeating %q", kind, said, words[i])
			}
		}
		if strings.Count(said, "sre") != 1 {
			t.Errorf("%s says %q, want its subject named once", kind, said)
		}
		if before := strings.Fields(strings.TrimSuffix(said, " for sre")); slices.Contains(dangling,
			strings.ToLower(before[len(before)-1])) {
			t.Errorf("%s says %q, its subject hanging on %q", kind, said, before[len(before)-1])
		}
	}
}

// An action URL is for a person. Handing an operator a settings link for
// "the third-party app is applying agent access" invites them to interfere with a
// grant that is landing on its own.
func TestClassifyDropsTheLinkWhenNobodyHasToAct(t *testing.T) {
	for _, kind := range knownKinds {
		got := Classify([]Finding{{Kind: kind, ActionURL: "https://example.com/settings"}})
		_, actor := kind.Verdict()
		switch {
		case actor.WaitsOnAPerson() && got.ActionURL == "":
			t.Errorf("%s is owed by %s but the report carries no link", kind, actor)
		case !actor.WaitsOnAPerson() && got.ActionURL != "":
			t.Errorf("%s is owed by %s but the report carries a link to %q",
				kind, actor, got.ActionURL)
		}
	}
}

// Ties keep the third-party app's own order, so a reconciler that walks its seats in a
// stable order reports a stable seat rather than a different one each pass.
func TestClassifyKeepsEmissionOrderOnATie(t *testing.T) {
	got := Classify([]Finding{
		{Kind: FindingGrantShort, Detail: "first"},
		{Kind: FindingGrantShort, Detail: "second"},
	})
	if !strings.HasPrefix(got.Detail, "first") {
		t.Fatalf("detail %q does not lead with the first finding emitted", got.Detail)
	}
}

// Degraded is blocked when a person owes something and waiting when the
// engine does. A table keyed on the phase alone would have to guess, and
// guessing wrong parks a repair the engine was about to make for an hour.
func TestOutcomeTurnsOnTheActorNotThePhase(t *testing.T) {
	cases := []struct {
		name string
		in   Report
		want Outcome
	}{
		{"ready", Ready(), OutcomeSettled},
		{"degraded on an admin", Report{Phase: PhaseDegraded, Actor: ActorAdmin}, OutcomeBlocked},
		{"degraded on the operator", Report{Phase: PhaseDegraded, Actor: ActorOperator}, OutcomeBlocked},
		{"degraded on the engine", Report{Phase: PhaseDegraded, Actor: ActorEngine}, OutcomeWaiting},
		{"activating", Report{Phase: PhaseActivating, Actor: ActorEngine}, OutcomeWaiting},
		{"awaiting an admin", Report{Phase: PhaseAwaitingAdmin, Actor: ActorAdmin}, OutcomeBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.Outcome(); got != tc.want {
				t.Fatalf("outcome is %q, want %q", got, tc.want)
			}
		})
	}
}

// THE ADVISORIES ARE THE ONLY READY VERDICTS, and the whole ordering rests on
// that staying true: a kind whose verdict is ready hides every finding it
// outranks, so one that is not on that list must never report ready.
//
// The list is checked in both directions. A kind that reports ready and is
// not an advisory is a hole; an advisory that does NOT report ready is a note
// ranked below every real problem while claiming to be one, which would make
// it invisible instead.
func TestTheAdvisoriesAreTheOnlyReadyVerdicts(t *testing.T) {
	for _, kind := range knownKinds {
		phase, _ := kind.Verdict()
		switch {
		case phase == PhaseReady && !isAdvisory(kind):
			t.Errorf("%s reports ready, so it hides every finding it outranks", kind)
		case phase != PhaseReady && isAdvisory(kind):
			t.Errorf("%s is listed as an advisory and reports %s, so it is "+
				"ranked below every real problem while claiming to be one",
				kind, phase)
		}
	}
}

// THE ORDER ITSELF, AS DATA: the actual sequence, so a change to it is a
// change to this list. Distinctness and advisory-last are necessary, not
// sufficient: the drifts this ranking ends sit in the MIDDLE and keep both.
//
//   - excess access before the short-grant check: a seat over in one
//     dimension and under in another reported ready.
//   - excess before the failed-agent count: an over-granted agent beside an
//     unprovisionable one reported ready.
//   - installation-level excess before the WEBHOOK check: healthy while
//     deliveries reached nobody.
//
// An unknown tier versus a broken delivery path drifted too.
func TestTheSeverityOrderIsPinned(t *testing.T) {
	// Worst first: how much of the integration is not working, from "the
	// pass could not authenticate" down to "it works, but somebody should
	// look". Within one level, engine-owned work before person-owned work,
	// because telling a person to fix something the engine is mid-way
	// through sends them to repair what is not broken.
	want := []FindingKind{
		FindingCredentialMissing,
		FindingCredentialRejected,
		FindingApprovalRequired,
		FindingIngressBlocked,
		FindingIngressPending,
		FindingIdentityFailed,
		FindingUnknownTier,
		FindingGrantShort,
		// THE ENGINE'S, and beneath what a person owes: it is of another
		// agent, so it settles nothing of theirs.
		FindingIdentityPending,
		// THE ADVISORIES, the expiring credential first because it is the
		// only note with a deadline on it.
		FindingCredentialExpiring,
		FindingDeliveriesMissed,
		FindingGrantExcess,
		FindingLevelUnavailable,
		FindingRegistrationOrphaned,
		FindingCoveragePartial,
	}
	if len(want) != len(knownKinds) {
		t.Fatalf("this list has %d kinds and the package defines %d: a kind was "+
			"added without deciding where it ranks", len(want), len(knownKinds))
	}
	for i := 1; i < len(want); i++ {
		worse, better := want[i-1], want[i]
		if worse.severity() >= better.severity() {
			t.Errorf("%s no longer outranks %s (%d >= %d)",
				worse, better, worse.severity(), better.severity())
		}
	}
	// AND THE UNKNOWN KIND SITS BETWEEN THE LAST REAL PROBLEM AND THE
	// ADVISORY, which is its own decision: ranked worst, an older node would
	// report a healthy company as broken; ranked below the advisory, one
	// spare permission would hide a finding this binary cannot read.
	unknown := FindingKind("a-kind-from-a-newer-build").severity()
	if unknown <= FindingIdentityPending.severity() || unknown >= FindingCredentialExpiring.severity() {
		t.Errorf("an unknown kind ranks %d, want between the last real problem %s (%d) "+
			"and the first advisory %s (%d)",
			unknown, FindingIdentityPending, FindingIdentityPending.severity(),
			FindingCredentialExpiring, FindingCredentialExpiring.severity())
	}
}

// WHAT A PERSON OWES FOR ONE AGENT IS NOT HIDDEN by another that Crewlet tries again, which
// is reported where nothing else is. Mutation: rank it beside the engine's other work.
func TestAnAgentTriedAgainHidesNoStepOfAnothers(t *testing.T) {
	t.Parallel()
	again := Finding{Kind: FindingIdentityPending, Subject: "ada", Detail: "ada waits"}
	for _, kind := range []FindingKind{FindingApprovalRequired, FindingIdentityFailed, FindingUnknownTier, FindingGrantShort} {
		got := Classify([]Finding{again, {Kind: kind, Subject: "bob", Detail: "bob's step"}})
		if got.Detail != "bob's step" || !got.Actor.WaitsOnAPerson() {
			t.Errorf("beside %s it reports %+v", kind, got)
		}
	}
	got := Classify([]Finding{{Kind: FindingGrantExcess, Subject: "bob"}, again})
	if got.Detail != "ada waits" || got.Actor != ActorEngine || got.Phase.Label() != "Trying again" {
		t.Errorf("beside a note it reports %+v", got)
	}
}

// THE REPORTED FINDING IS FIRST, so a reader wanting "what else is wrong"
// takes the tail.
//
// Without an order every reader had to re-derive which finding the report was
// about, and the dashboard instead assumed it — dropping element zero and
// rendering the rest — so whenever the worst finding was not already first, a
// real finding was hidden and the headline was re-printed as "1 more
// finding". Classify picks the winner from ANY index.
func TestTheReportedFindingIsPromotedToTheFront(t *testing.T) {
	t.Parallel()
	findings := []Finding{
		{Kind: FindingGrantExcess, Subject: "ceo"},
		{Kind: FindingCredentialRejected, Subject: "org"},
		{Kind: FindingGrantShort, Subject: "cto", Detail: "needs maintainer"},
	}
	got := Promote(findings)
	if len(got) != len(findings) {
		t.Fatalf("Promote returned %d findings, want %d", len(got), len(findings))
	}
	if got[0].Kind != FindingCredentialRejected {
		t.Fatalf("first = %q, want the kind Classify reports", got[0].Kind)
	}
	// AND THE REST KEEP THE PASS'S OWN ORDER. A vendor walks its seats in a
	// stable order, so an operator reading the list twice sees the same
	// seats in the same places; sorting by severity would shuffle equals
	// on every pass.
	if got[1].Subject != "ceo" || got[2].Subject != "cto" {
		t.Errorf("the tail was reordered: %+v", got[1:])
	}
	// The report is about the promoted one, which is the whole point.
	if report := Classify(got); report.Phase != Classify(findings).Phase {
		t.Error("promoting changed what the pass classifies as")
	}
}

// AND A LIST ALREADY IN ORDER IS UNTOUCHED, so nothing churns a stored row
// that was already right.
func TestPromoteLeavesAnOrderedListAlone(t *testing.T) {
	t.Parallel()
	findings := []Finding{
		{Kind: FindingCredentialMissing, Subject: "org"},
		{Kind: FindingGrantShort, Subject: "cto", Detail: "x"},
	}
	got := Promote(findings)
	if got[0].Subject != "org" || got[1].Subject != "cto" {
		t.Errorf("an ordered list was reordered: %+v", got)
	}
	if len(Promote(nil)) != 0 {
		t.Error("Promote invented a finding from nothing")
	}
}

// A FINDING'S LABEL IS ITS TITLE, OR ITS KIND'S OWN WORDS ABOUT ITS SUBJECT,
// so a list that gives each finding one line never shows an empty one, and two
// findings of a kind about two subjects read apart.
//
// Mutation: answer the title alone and an untitled finding's line is empty;
// leave the subject out and two agents' refusals read alike.
func TestEveryFindingHasALabel(t *testing.T) {
	t.Parallel()
	titled := Finding{Kind: FindingIngressBlocked, Title: "Acme Desk can't reach this engine"}
	if got := titled.Label(); got != titled.Title {
		t.Errorf("a titled finding is labelled %q, want its title", got)
	}
	if got, want := (Finding{Kind: FindingIdentityFailed, Subject: "sre"}).Label(),
		"An agent identity could not be created for sre"; got != want {
		t.Errorf("an untitled finding is labelled %q, want %q", got, want)
	}
	for _, kind := range append(slices.Clone(knownKinds), "a kind a newer build found") {
		pm, sre := Finding{Kind: kind, Subject: "pm"}.Label(), Finding{Kind: kind, Subject: "sre"}.Label()
		if pm == "" || pm == sre || pm[:1] != strings.ToUpper(pm[:1]) {
			t.Errorf("%s is labelled %q and %q", kind, pm, sre)
		}
	}
}
