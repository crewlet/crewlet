package atlas_test

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/coord"
)

var now = time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)

func must(t *testing.T) func(atlas.Claim, error) atlas.Claim {
	return func(c atlas.Claim, err error) atlas.Claim {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
}

func entry(t *testing.T, v atlas.View, r atlas.Ref) atlas.Entry {
	t.Helper()
	e, ok := v.Find(r.ID())
	if !ok {
		t.Fatalf("%s is not in the atlas", r)
	}
	return e
}

func fact(e atlas.Entry, f atlas.Fact) (atlas.FactView, bool) {
	for _, v := range e.Facts {
		if v.Fact == f {
			return v, true
		}
	}
	return atlas.FactView{}, false
}

var (
	settings = atlas.SettingsSource("r7")
	gitlet   = atlas.RecordSource(atlas.RecordGitlet)
	aws      = atlas.IntegrationSource("aws")
	ada      = atlas.PersonSource("ada")
	sre      = atlas.AgentSource("sre", "turn-1", atlas.EvidenceCall)
)

// THE FOLD IS A PURE FUNCTION OF ITS CLAIMS: the same claims in any order give
// the same view, so every node answers alike.
func TestTheFoldIsAPureFunctionOfItsClaims(t *testing.T) {
	t.Parallel()
	m := must(t)
	gh := atlas.MustRef(atlas.KindRepository, "github.com/acme/api")
	mirror := atlas.MustRef(atlas.KindRepository, "gitlet/api")
	web := atlas.MustRef(atlas.KindHost, "ssh/web-1")
	cloud := atlas.MustRef(atlas.KindHost, "aws/123456789012/eu-west-1/i-0abc")
	claims := []atlas.Claim{
		m(atlas.Exists(gh, settings, now)),
		m(atlas.Exists(mirror, gitlet, now)),
		m(atlas.Says(mirror, atlas.FactPullMirrorOf, "https://github.com/acme/api.git", settings, now)),
		m(atlas.Says(mirror, atlas.FactDefaultBranch, "main", gitlet, now)),
		m(atlas.Says(mirror, atlas.FactDefaultBranch, "trunk", settings, now)),
		m(atlas.Exists(web, settings, now)),
		m(atlas.Says(web, atlas.FactAddress, "9.9.9.9", settings, now)),
		m(atlas.Exists(cloud, aws, now.Add(-time.Hour))),
		m(atlas.Says(cloud, atlas.FactAddress, "9.9.9.9", aws, now.Add(-time.Hour))),
		m(atlas.Says(cloud, atlas.FactEnvironment, "production", aws, now.Add(-time.Hour))),
		m(atlas.Says(web, atlas.FactName, "Web one", ada, now.Add(-2*time.Hour))),
		m(atlas.Says(web, atlas.FactName, "web-1", sre, now.Add(-time.Minute))),
	}
	want, _ := json.Marshal(atlas.Fold(claims, coord.LogAt(now)))
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		rng.Shuffle(len(claims), func(i, j int) { claims[i], claims[j] = claims[j], claims[i] })
		if got, _ := json.Marshal(atlas.Fold(claims, coord.LogAt(now))); string(got) != string(want) {
			t.Fatalf("the order of the claims changed the atlas:\n%s\nwant\n%s", got, want)
		}
	}
}

// A PERSON OUTRANKS EVERY INFERENCE, and a newer report that contradicts them
// is shown beside their value, never over it.
func TestAPersonOutranksEveryInference(t *testing.T) {
	t.Parallel()
	m := must(t)
	db := atlas.MustRef(atlas.KindDatastore, "on/ssh/db-1/postgres/5432")
	base := []atlas.Claim{
		m(atlas.Exists(db, ada, now.Add(-48*time.Hour))),
		m(atlas.Says(db, atlas.FactEngineVersion, "16", ada, now.Add(-24*time.Hour))),
		m(atlas.Says(db, atlas.FactEngineVersion, "15", sre, now.Add(-48*time.Hour))),
	}
	got, _ := fact(entry(t, atlas.Fold(base, coord.LogAt(now)), db), atlas.FactEngineVersion)
	if got.Value.Text != "16" || got.Standing != atlas.StandingSettled || len(got.Others) != 1 {
		t.Fatalf("a person's value over an older observation: %+v", got)
	}
	newer := append(base, m(atlas.Says(db, atlas.FactEngineVersion, "17", sre, now.Add(-time.Hour))))
	e := entry(t, atlas.Fold(newer, coord.LogAt(now)), db)
	got, _ = fact(e, atlas.FactEngineVersion)
	if got.Value.Text != "16" || got.Source.Kind != atlas.SourcePerson {
		t.Errorf("a newer observation overwrote a person's value: %+v", got)
	}
	if got.Standing != atlas.StandingContested || !e.Review {
		t.Errorf("a newer observation that contradicts a person is %s, review %v; want contested", got.Standing, e.Review)
	}
	if len(got.Others) != 1 || got.Others[0].Value.Text != "17" {
		t.Errorf("the contradicting value is not shown beside the person's: %+v", got.Others)
	}
}

// TWO SOURCES THE ENGINE TRUSTS ALIKE THAT DISAGREE ARE SHOWN, NOT SETTLED.
func TestTwoSourcesThatDisagreeAreShownNotSettled(t *testing.T) {
	t.Parallel()
	m := must(t)
	repo := atlas.MustRef(atlas.KindRepository, "gitlet/api")
	e := entry(t, atlas.Fold([]atlas.Claim{
		m(atlas.Exists(repo, gitlet, now)),
		m(atlas.Says(repo, atlas.FactDefaultBranch, "main", gitlet, now)),
		m(atlas.Says(repo, atlas.FactDefaultBranch, "trunk", settings, now)),
	}, coord.LogAt(now)), repo)
	got, _ := fact(e, atlas.FactDefaultBranch)
	if got.Standing != atlas.StandingDisputed || !e.Review || len(got.Others) != 1 {
		t.Errorf("a disagreement between the settings and Gitlet: %+v, review %v", got, e.Review)
	}
}

// AN EXACT KEY MAKES TWO ENTRIES ONE: a Gitlet mirror and the forge repository
// it mirrors are one repository, found by either id.
func TestAnExactKeyMergesTwoEntries(t *testing.T) {
	t.Parallel()
	m := must(t)
	gh := atlas.MustRef(atlas.KindRepository, "github.com/acme/api")
	mirror := atlas.MustRef(atlas.KindRepository, "gitlet/api")
	v := atlas.Fold([]atlas.Claim{
		m(atlas.Exists(gh, settings, now)),
		m(atlas.Exists(mirror, gitlet, now)),
		m(atlas.Says(mirror, atlas.FactPullMirrorOf, "https://github.com/acme/api.git", settings, now)),
		m(atlas.Says(mirror, atlas.FactDefaultBranch, "main", gitlet, now)),
	}, coord.LogAt(now))
	if len(v.Entries) != 1 {
		t.Fatalf("%d entries, want the mirror and its source as one", len(v.Entries))
	}
	a, b := entry(t, v, gh), entry(t, v, mirror)
	if a.ID != b.ID || len(a.Members) != 2 {
		t.Errorf("the merged entry: %+v", a)
	}
	if _, ok := fact(a, atlas.FactDefaultBranch); !ok {
		t.Error("the merged entry lost a member's fact")
	}
}

// A SHARED PUBLIC ADDRESS NEVER MERGES: one source naming two servers at one
// address is a load balancer or a NAT, so the address is no identity, for
// those two or for any other source's server at it.
func TestASharedPublicAddressNeverMerges(t *testing.T) {
	t.Parallel()
	m := must(t)
	web1 := atlas.MustRef(atlas.KindHost, "ssh/web-1")
	web2 := atlas.MustRef(atlas.KindHost, "ssh/web-2")
	cloud := atlas.MustRef(atlas.KindHost, "aws/123456789012/eu-west-1/i-0abc")
	claims := []atlas.Claim{
		m(atlas.Exists(web1, settings, now)), m(atlas.Says(web1, atlas.FactAddress, "9.9.9.9", settings, now)),
		m(atlas.Exists(web2, settings, now)), m(atlas.Says(web2, atlas.FactAddress, "9.9.9.9", settings, now)),
		m(atlas.Exists(cloud, aws, now)), m(atlas.Says(cloud, atlas.FactAddress, "9.9.9.9", aws, now)),
	}
	if v := atlas.Fold(claims, coord.LogAt(now)); len(v.Entries) != 3 {
		t.Errorf("%d entries from three servers behind one shared address, want 3", len(v.Entries))
	}
	if v := atlas.Fold(claims[2:], coord.LogAt(now)); len(v.Entries) != 1 {
		t.Errorf("%d entries from one server seen by two sources at its own address, want 1", len(v.Entries))
	}
	private := []atlas.Claim{
		m(atlas.Exists(web1, settings, now)), m(atlas.Says(web1, atlas.FactAddress, "10.0.0.5", settings, now)),
		m(atlas.Exists(cloud, aws, now)), m(atlas.Says(cloud, atlas.FactAddress, "10.0.0.5", aws, now)),
	}
	if v := atlas.Fold(private, coord.LogAt(now)); len(v.Entries) != 2 {
		t.Errorf("a private address merged two servers, which may sit on two networks")
	}
}

// A PERSON'S "NOT THE SAME" ALWAYS WINS over a shared key, and taking it back
// merges the two again.
func TestAPersonsNotTheSameAlwaysWins(t *testing.T) {
	t.Parallel()
	m := must(t)
	web := atlas.MustRef(atlas.KindHost, "ssh/web-1")
	cloud := atlas.MustRef(atlas.KindHost, "aws/123456789012/eu-west-1/i-0abc")
	claims := []atlas.Claim{
		m(atlas.Exists(web, settings, now)), m(atlas.Says(web, atlas.FactAddress, "9.9.9.9", settings, now)),
		m(atlas.Exists(cloud, aws, now)), m(atlas.Says(cloud, atlas.FactAddress, "9.9.9.9", aws, now)),
	}
	apart := m(atlas.Distinct(cloud, web, ada, now.Add(-time.Hour)))
	if v := atlas.Fold(append(claims, apart), coord.LogAt(now)); len(v.Entries) != 2 {
		t.Errorf("%d entries after a person said they are not the same, want 2", len(v.Entries))
	}
	undo := m(atlas.Denial(apart, ada, now.Add(-time.Minute)))
	if v := atlas.Fold(append(claims, apart, undo), coord.LogAt(now)); len(v.Entries) != 1 {
		t.Errorf("%d entries after the person took it back, want 1", len(v.Entries))
	}
}

// AN AGENT'S CLAIM NEVER MERGES ENTRIES: a key it reports could be a value a
// prompt put in its mouth.
func TestAnAgentsClaimNeverMergesEntries(t *testing.T) {
	t.Parallel()
	m := must(t)
	web := atlas.MustRef(atlas.KindHost, "ssh/web-1")
	other := atlas.MustRef(atlas.KindHost, "addr/203.0.113.10")
	v := atlas.Fold([]atlas.Claim{
		m(atlas.Exists(web, settings, now)), m(atlas.Says(web, atlas.FactAddress, "9.9.9.9", settings, now)),
		m(atlas.Exists(other, sre, now)), m(atlas.Says(other, atlas.FactAddress, "9.9.9.9", sre, now)),
	}, coord.LogAt(now))
	if len(v.Entries) != 2 {
		t.Errorf("an agent's address merged its entry into a declared server")
	}
}

// A FACT OF MEANING IS A SUGGESTION UNTIL A PERSON SETS IT.
func TestAFactOfMeaningIsOnlySuggestedByAnIntegration(t *testing.T) {
	t.Parallel()
	m := must(t)
	host := atlas.MustRef(atlas.KindHost, "aws/123456789012/eu-west-1/i-0abc")
	claims := []atlas.Claim{
		m(atlas.Exists(host, aws, now)),
		m(atlas.Says(host, atlas.FactEnvironment, "staging", aws, now)),
	}
	got, _ := fact(entry(t, atlas.Fold(claims, coord.LogAt(now)), host), atlas.FactEnvironment)
	if !got.Suggested || got.Value.Text != "staging" {
		t.Errorf("an integration's environment: %+v, want a suggestion", got)
	}
	claims = append(claims, m(atlas.Says(host, atlas.FactEnvironment, "production", ada, now.Add(-time.Hour))))
	got, _ = fact(entry(t, atlas.Fold(claims, coord.LogAt(now)), host), atlas.FactEnvironment)
	if got.Suggested || got.Value.Text != "production" || got.Standing != atlas.StandingSettled {
		t.Errorf("a person's environment over an integration's suggestion: %+v", got)
	}
}

// A RETIRED ENTRY STAYS, RETIRED: it leaves the map and stays in history, and
// its state says so.
func TestARetiredEntryIsKeptAsRetired(t *testing.T) {
	t.Parallel()
	m := must(t)
	svc := atlas.MustRef(atlas.KindService, "legacy-api")
	exists := m(atlas.Exists(svc, sre, now.Add(-time.Hour)))
	v := atlas.Fold([]atlas.Claim{exists, m(atlas.Denial(exists, ada, now))}, coord.LogAt(now))
	if e := entry(t, v, svc); e.State != atlas.StateRetired {
		t.Errorf("a service a person retired is %s", e.State)
	}
}

// AN AGENT'S CLAIM NOBODY ELSE SUPPORTS GOES STALE, THEN LAPSES.
func TestAnAgentsClaimGoesStaleThenLapses(t *testing.T) {
	t.Parallel()
	m := must(t)
	svc := atlas.MustRef(atlas.KindService, "checkout-api")
	for age, want := range map[time.Duration]atlas.State{
		10 * 24 * time.Hour:  atlas.StateDiscovered,
		40 * 24 * time.Hour:  atlas.StateStale,
		200 * 24 * time.Hour: "",
	} {
		v := atlas.Fold([]atlas.Claim{m(atlas.Exists(svc, sre, now.Add(-age)))}, coord.LogAt(now))
		var got atlas.State
		if e, ok := v.Find(svc.ID()); ok {
			got = e.State
		}
		if got != want {
			t.Errorf("an agent's service seen %s ago is %q, want %q", age, got, want)
		}
	}
}

// AN AGENT'S CLAIM PASSES A WINDOW ON THE ATLAS LOG'S CLOCK ONLY STRICTLY PAST
// IT, IN THE LOG'S MICROSECONDS, and on a clock that could not be read passes
// none: nothing goes stale or lapses early (ADR-0210).
//
// Mutation: judge at the edge (>=), drop the truncation, or take an unread
// clock as passed, and a claim goes stale or lapses early.
func TestAnAgentsClaimPassesAWindowStrictlyOnTheLogsMicroseconds(t *testing.T) {
	t.Parallel()
	svc := atlas.MustRef(atlas.KindService, "checkout-api")
	stamped := now.Add(-time.Hour)
	claims := []atlas.Claim{must(t)(atlas.Exists(svc, sre, stamped))}
	state := func(log atlas.LogClock) atlas.State {
		if e, ok := atlas.Fold(claims, log).Find(svc.ID()); ok {
			return e.State
		}
		return ""
	}
	for _, w := range []struct {
		window        time.Duration
		within, after atlas.State
	}{{atlas.StaleAfter, atlas.StateDiscovered, atlas.StateStale}, {atlas.LapseAfter, atlas.StateStale, ""}} {
		edge := stamped.Add(w.window)
		for _, tc := range []struct {
			past time.Duration
			want atlas.State
		}{{0, w.within}, {500 * time.Nanosecond, w.within}, {time.Microsecond, w.after}} {
			if got := state(coord.LogAt(edge.Add(tc.past))); got != tc.want {
				t.Errorf("read %v past its %s edge on the log, the claim is %q, want %q",
					tc.past, w.window, got, tc.want)
			}
		}
	}
	if got := state(coord.LogReading{}); got != atlas.StateDiscovered {
		t.Errorf("on an unread clock the claim is %q, want it %q: nothing passes on a clock that did not read",
			got, atlas.StateDiscovered)
	}
}

// A CLAIM NO WRITER MAY MAKE IS SKIPPED AND NAMED, never folded and never
// echoed: a hand-built claim carrying a credential in a label is refused at
// the fold as at the writer.
func TestAClaimNoWriterMayMakeIsSkippedAndNamed(t *testing.T) {
	t.Parallel()
	svc := atlas.MustRef(atlas.KindService, "checkout-api")
	secret := tokens()[0]
	bad := atlas.Claim{Subject: svc, Facet: atlas.Facet{Kind: atlas.FacetFact, Fact: atlas.FactName},
		Value: atlas.Value{Type: atlas.TypeLabel, Text: secret}, Source: ada, ObservedAt: now}
	v := atlas.Fold([]atlas.Claim{bad}, coord.LogAt(now))
	if len(v.Entries) != 0 || len(v.Skipped) != 1 || v.Skipped[0].Subject != svc {
		t.Fatalf("the refused claim: %+v", v)
	}
	if out, _ := json.Marshal(v); strings.Contains(string(out), secret) {
		t.Error("the refused value reached the view")
	}
	keyed := atlas.Claim{Subject: atlas.Ref{Kind: atlas.KindService, Key: secret},
		Facet: atlas.Facet{Kind: atlas.FacetExists}, Source: ada, ObservedAt: now}
	v = atlas.Fold([]atlas.Claim{keyed}, coord.LogAt(now))
	if out, _ := json.Marshal(v); len(v.Skipped) != 1 || strings.Contains(string(out), secret) {
		t.Errorf("a refused key was repeated in the view: %s", out)
	}
}

// AN EDGE TO AN ENTRY NOTHING CLAIMS IS DROPPED, never drawn to nowhere.
func TestAnEdgeToAnEntryNothingClaimsIsDropped(t *testing.T) {
	t.Parallel()
	m := must(t)
	host := atlas.MustRef(atlas.KindHostname, "api.acme.example")
	zone := atlas.MustRef(atlas.KindDomain, "acme.example")
	v := atlas.Fold([]atlas.Claim{
		m(atlas.Exists(host, settings, now)),
		m(atlas.Relates(host, atlas.RelationInZone, zone, settings, now)),
	}, coord.LogAt(now))
	if e := entry(t, v, host); len(e.Relations) != 0 {
		t.Errorf("an edge to a zone nothing claims: %+v", e.Relations)
	}
}

// AN INTEGRATION'S RETIREMENT LEAVES THE ENTRY RETIRED UNLESS SOMEBODY STANDS
// BEHIND IT: an entry only its read reported goes to retired when the read
// denies it, and one a person asserted stays confirmed, contested, for a person
// to settle.
func TestAnIntegrationsRetirementIsContestedByAPerson(t *testing.T) {
	t.Parallel()
	m := must(t)
	host := atlas.MustRef(atlas.KindHostname, "old.acme.example")
	cloudflare := atlas.IntegrationSource("cloudflare")
	seen := m(atlas.Exists(host, cloudflare, now.Add(-48*time.Hour)))
	gone := seen
	gone.Denied, gone.ObservedAt = true, now
	v := atlas.Fold([]atlas.Claim{seen, gone}, coord.LogAt(now))
	if e := entry(t, v, host); e.State != atlas.StateRetired || e.Review {
		t.Errorf("an entry only a read reported and then stopped seeing is %s, review %v", e.State, e.Review)
	}
	v = atlas.Fold([]atlas.Claim{seen, gone, m(atlas.Exists(host, ada, now.Add(-24*time.Hour)))}, coord.LogAt(now))
	if e := entry(t, v, host); e.State != atlas.StateConfirmed || !e.Review {
		t.Errorf("an entry a person asserted that a read stopped seeing is %s, review %v", e.State, e.Review)
	}
}

// AN AGENT'S DISPUTE NEVER WINS: an agent removes nothing and retires nothing
// (ADR-0132). Its dispute of an entry, a fact or a relation stands beside what
// the atlas holds, whoever holds it, an agent included, and where the engine
// checked evidence behind it the entry goes to review. A facet only disputes
// speak on is no fact at all.
//
// Mutation: let resolve take voices[0] as the winner whatever it is, and an
// agent's dispute retires an entry only agents reported and removes its facts.
func TestAnAgentsDisputeNeverWins(t *testing.T) {
	t.Parallel()
	m := must(t)
	db := atlas.MustRef(atlas.KindDatastore, "web-1/orders-db")
	later := now.Add(time.Hour)
	dev := atlas.AgentSource("dev", "turn-2", atlas.EvidenceCall)
	exists := m(atlas.Exists(db, sre, now))
	engine := m(atlas.Says(db, atlas.FactEngine, "postgres", sre, now))
	v := atlas.Fold([]atlas.Claim{exists, engine,
		m(atlas.Dispute(exists, dev, later)), m(atlas.Dispute(engine, dev, later))}, coord.LogAt(later))
	e := entry(t, v, db)
	if e.State == atlas.StateRetired {
		t.Fatal("an agent's dispute retired an entry")
	}
	f, ok := fact(e, atlas.FactEngine)
	if !ok || f.Value.Text != "postgres" || f.Source.Name != "sre" {
		t.Fatalf("after a dispute the engine fact reads %+v (found %v), want sre's postgres", f, ok)
	}
	if f.Standing != atlas.StandingDisputed || !e.Review || len(f.Others) != 1 || !f.Others[0].Denied {
		t.Errorf("a dispute backed by a call reads standing %s, review %v, others %+v; want it disputed, in review, "+
			"shown beside the value", f.Standing, e.Review, f.Others)
	}

	// A PERSON'S ENTRY, DISPUTED: contested, never retired.
	svc := atlas.MustRef(atlas.KindService, "checkout-api")
	said := m(atlas.Exists(svc, ada, now))
	v = atlas.Fold([]atlas.Claim{said, m(atlas.Dispute(said, dev, later))}, coord.LogAt(later))
	if e := entry(t, v, svc); e.State != atlas.StateConfirmed || !e.Review {
		t.Errorf("a person's entry an agent disputes reads state %s, review %v; want confirmed and in review",
			e.State, e.Review)
	}

	// A DISPUTE NOTHING CHECKED sends nothing to review.
	unbacked := atlas.AgentSource("dev", "turn-2", atlas.EvidenceNone)
	v = atlas.Fold([]atlas.Claim{said, m(atlas.Dispute(said, unbacked, later))}, coord.LogAt(later))
	if e := entry(t, v, svc); e.Review {
		t.Error("a dispute with nothing the engine checked behind it sent an entry to review")
	}

	// ONLY DISPUTES ON A FACET: no fact, and nothing folds to an entry.
	v = atlas.Fold([]atlas.Claim{m(atlas.Dispute(engine, dev, later))}, coord.LogAt(later))
	if _, found := v.Find(db.ID()); found {
		t.Error("a dispute alone made an entry")
	}
}

// AN UNBACKED RECORD STAYS HIDDEN UNTIL A PERSON CONFIRMS IT: an entry, a fact
// or a relation only an agent reported, with nothing the engine could check
// behind it, is left out of what anybody is shown by default and of everything
// an agent reads, and a person's claim of the same thing shows it.
//
// Mutation: make Vouched return its view unchanged, and the unbacked fact on a
// confirmed entry, and the relation to an unbacked entry, are shown.
func TestAnUnbackedRecordStaysHiddenUntilAPersonConfirmsIt(t *testing.T) {
	t.Parallel()
	m := must(t)
	heard := atlas.AgentSource("dev", "turn-3", atlas.EvidenceNone)
	svc := atlas.MustRef(atlas.KindService, "checkout-api")
	host := atlas.MustRef(atlas.KindHost, "aws/123456789012/eu-west-1/i-0abc")
	rumoured := atlas.MustRef(atlas.KindHost, "rumour/web-9")
	claims := []atlas.Claim{
		m(atlas.Exists(svc, ada, now)),
		m(atlas.Exists(host, aws, now)),
		m(atlas.Says(svc, atlas.FactName, "Checkout", heard, now)),
		m(atlas.Relates(svc, atlas.RelationRunsOn, host, heard, now)),
		m(atlas.Exists(rumoured, heard, now)),
		m(atlas.Relates(svc, atlas.RelationRunsOn, rumoured, sre, now)),
	}
	full := atlas.Fold(claims, coord.LogAt(now))
	if e := entry(t, full, rumoured); e.Word != atlas.WordUnconfirmed {
		t.Fatalf("an entry only an unbacked report names reads %s, want unconfirmed", e.Word)
	}
	for name, shown := range map[string]atlas.View{
		"vouched":        atlas.Vouched(full),
		"a default read": {Entries: full.Select(atlas.Query{})},
	} {
		if _, found := shown.Find(rumoured.ID()); found {
			t.Errorf("%s shows an entry nothing backs", name)
		}
		e := entry(t, shown, svc)
		if e.Name != "checkout-api" || len(e.Facts) != 0 {
			t.Errorf("%s shows an unbacked name: %q, facts %+v", name, e.Name, e.Facts)
		}
		if len(e.Relations) != 0 {
			t.Errorf("%s shows relations %+v, want none: one is unbacked, one points at an unbacked entry",
				name, e.Relations)
		}
		for _, src := range e.Sources {
			if src.Kind == atlas.SourceAgent && src.Evidence == atlas.EvidenceNone {
				t.Errorf("%s names the unbacked voice among the entry's sources", name)
			}
		}
	}
	asked := full.Select(atlas.Query{Unconfirmed: true})
	if got := entry(t, atlas.View{Entries: asked}, svc); got.Name != "Checkout" {
		t.Errorf("a read that asks for the unconfirmed shows the name as %q", got.Name)
	}
	confirmed := atlas.Fold(append(claims, m(atlas.Says(svc, atlas.FactName, "Checkout", ada, now.Add(time.Minute)))),
		coord.LogAt(now.Add(time.Minute)))
	if got := entry(t, atlas.Vouched(confirmed), svc); got.Name != "Checkout" {
		t.Errorf("after a person confirmed it the name reads %q, want it shown", got.Name)
	}
}

// AN ENTRY IS MET BY ITS IDENTIFIERS, AND A VALUE IS SHOWN ONLY AS A WHOLE
// WORD: the two rules an agent's record is held to the cited answer by.
func TestAValueIsShownOnlyAsAWholeWord(t *testing.T) {
	t.Parallel()
	answer := "CONTAINER orders-db  image postgres:16.2  0.0.0.0:5432->5432/tcp  host WEB-10"
	for value, want := range map[string]bool{
		"orders-db": true, "postgres": true, "16.2": true, "5432": true, "web-10": true,
		"web-1": false, "543": false, "orders": false, "16.20": false, "": false, "mysql": false,
	} {
		if got := atlas.Mentions(answer, value); got != want {
			t.Errorf("the answer shows %q = %v, want %v", value, got, want)
		}
	}
	for ref, want := range map[atlas.Ref][]string{
		atlas.MustRef(atlas.KindService, "checkout-api"):                 {"checkout-api"},
		atlas.MustRef(atlas.KindDatastore, "web-1/orders-db"):            {"web-1/orders-db", "orders-db"},
		atlas.MustRef(atlas.KindRepository, "github.com/acme/api"):       {"github.com/acme/api", "acme/api"},
		atlas.MustRef(atlas.KindEndpoint, "https://api.acme.example/v1"): {"https://api.acme.example/v1", "api.acme.example/v1"},
		atlas.MustRef(atlas.KindHost, "ssh/web-1"):                       {"ssh/web-1", "web-1"},
	} {
		if got := ref.Identifiers(); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s is met by %v, want %v", ref, got, want)
		}
	}
}

// A REPOSITORY'S VISIBILITY IS A FACT OF EACH HOST IT LIVES ON: a repository
// GitHub holds privately and Gitlet mirrors for the whole company is one
// entry with two visibilities, each of its own member, and it never waits in
// Review for them, since both are true. Two voices on ONE host that disagree
// are still a disagreement, and each host takes only its own words.
//
// Mutation: drop the member from a facet's identity, and every mirrored
// repository is disputed between two hosts that were never asked the same
// question.
func TestAVisibilityIsAFactOfEachHost(t *testing.T) {
	t.Parallel()
	m := must(t)
	github := atlas.IntegrationSource("github")
	forge := atlas.MustRef(atlas.KindRepository, "github.com/acme/api")
	mirror := atlas.MustRef(atlas.KindRepository, "gitlet/api")
	base := []atlas.Claim{
		m(atlas.Exists(forge, github, now)),
		m(atlas.Exists(mirror, gitlet, now)),
		m(atlas.Says(mirror, atlas.FactPullMirrorOf, "https://github.com/acme/api.git", gitlet, now)),
		m(atlas.Says(forge, atlas.FactVisibility, "private", github, now)),
		m(atlas.Says(mirror, atlas.FactVisibility, "company", gitlet, now)),
	}
	visibilities := func(e atlas.Entry) map[atlas.Ref]atlas.FactView {
		out := map[atlas.Ref]atlas.FactView{}
		for _, f := range e.Facts {
			if f.Fact == atlas.FactVisibility {
				out[f.Of] = f
			}
		}
		return out
	}
	e := entry(t, atlas.Fold(base, coord.LogAt(now)), forge)
	got := visibilities(e)
	if len(e.Members) != 2 || len(got) != 2 || got[forge].Value.Text != "private" || got[mirror].Value.Text != "company" {
		t.Fatalf("the mirrored repository's visibilities: %+v", got)
	}
	if e.Review || got[forge].Standing != atlas.StandingSettled || got[mirror].Standing != atlas.StandingSettled ||
		len(got[forge].Others) != 0 || len(got[mirror].Others) != 0 {
		t.Errorf("two hosts' visibilities are held against each other: review %v, %+v", e.Review, got)
	}
	// A fact of the entry itself carries no member.
	for _, f := range e.Facts {
		if f.Fact != atlas.FactVisibility && f.Of != (atlas.Ref{}) {
			t.Errorf("%s, a fact of the entry, is said to be of %s", f.Fact, f.Of)
		}
	}
	// One host, two voices: a person said public, and GitHub has since read
	// private. That is a disagreement, on that host alone.
	disputed := append(slices.Clone(base[:3]),
		m(atlas.Says(forge, atlas.FactVisibility, "public", ada, now)),
		m(atlas.Says(forge, atlas.FactVisibility, "private", github, now.Add(time.Minute))),
		m(atlas.Says(mirror, atlas.FactVisibility, "company", gitlet, now)))
	e = entry(t, atlas.Fold(disputed, coord.LogAt(now.Add(time.Minute))), forge)
	got = visibilities(e)
	if !e.Review || got[forge].Standing == atlas.StandingSettled || got[mirror].Standing != atlas.StandingSettled {
		t.Errorf("one host's voices disagree: review %v, %+v", e.Review, got)
	}
	// Each host takes its own words and no other host's.
	for ref, word := range map[atlas.Ref]string{forge: "company", mirror: "private"} {
		if _, err := atlas.Says(ref, atlas.FactVisibility, word, ada, now); !errors.Is(err, atlas.ErrInvalid) {
			t.Errorf("%s took %q, another host's word: %v", ref, word, err)
		}
	}
}
