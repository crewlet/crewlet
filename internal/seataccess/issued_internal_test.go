package seataccess

import (
	"encoding/json"
	"strings"
	"testing"
)

// issuedOnly is a catalog whose one lane's credential the engine issues at use
// and never seals, as a cloud's hour-long access token is.
var issuedOnly = Catalog{
	Kind:  robotsKind,
	Lanes: []LaneSpec{{Lane: robots, Issued: "ACCESS_TOKEN"}},
}

// AN ISSUED CREDENTIAL IS THE SEAT'S WHILE IT IS ON, named by its variable,
// with no mint time: each node issues its own, so a time would be the
// answering node's and no fleet fact. A seat off, a seat with no account, and
// a lane whose credential is sealed report none.
func TestAnIssuedLaneReportsItsVariableAndNoMintTime(t *testing.T) {
	t.Parallel()
	on, made := Desired{Enabled: true}, Observed{Exists: true, Enabled: true}
	got := issuedCredentialOf(issuedOnly, robots, "qa", on, made)
	if got == nil || got.Variable != "ROBOTS_ACCESS_TOKEN_QA" || got.Source != CredentialIssued {
		t.Fatalf("credential = %+v, want ROBOTS_ACCESS_TOKEN_QA, issued", got)
	}
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(wire), "minted_at") {
		t.Errorf("an issued credential is sent with a mint time: %s", wire)
	}
	for name, c := range map[string]struct {
		cat  Catalog
		want Desired
		have Observed
	}{
		"the seat off":    {issuedOnly, Desired{}, made},
		"no account yet":  {issuedOnly, on, Observed{}},
		"a sealed lane":   {Catalog{Kind: robotsKind, Credentials: []string{"APP_KEY"}, Lanes: []LaneSpec{{Lane: robots}}}, on, made},
		"a lane not held": {Catalog{Kind: robotsKind}, on, made},
	} {
		if got := issuedCredentialOf(c.cat, robots, "qa", c.want, c.have); got != nil {
			t.Errorf("%s: credential = %+v, want none", name, got)
		}
	}
}

// A CATALOG MAY SEAL NOTHING WHEN EVERY LANE'S CREDENTIAL IS ISSUED OR HELD BY
// THE ENGINE ALONE, and is refused where a lane holds no credential at all
// without saying the engine holds it, says so and names a field anyway, or
// issues a field it also seals, which would show one credential twice.
func TestACatalogHoldsACredentialOnEveryLane(t *testing.T) {
	t.Parallel()
	if problem := catalogProblem(robotsKind, issuedOnly); problem != "" {
		t.Fatalf("a catalog whose every lane is issued is refused: %s", problem)
	}
	held := Catalog{Kind: robotsKind, Lanes: []LaneSpec{{Lane: robots, EngineHeld: true}}}
	if problem := catalogProblem(robotsKind, held); problem != "" {
		t.Fatalf("a lane the engine alone holds the credential of is refused: %s", problem)
	}
	for name, c := range map[string]struct {
		cat  Catalog
		says string
	}{
		"no credential at all": {Catalog{Kind: robotsKind,
			Lanes: []LaneSpec{{Lane: robots}}}, "names no credential field"},
		"an issued field it also seals": {Catalog{Kind: robotsKind, Credentials: []string{"TOKEN"},
			Lanes: []LaneSpec{{Lane: robots, Issued: "TOKEN"}}}, "one of its sealed fields"},
		"a blank-padded issued field": {Catalog{Kind: robotsKind,
			Lanes: []LaneSpec{{Lane: robots, Issued: " TOKEN"}}}, "blank-padded"},
		"an engine-held lane naming a field": {Catalog{Kind: robotsKind,
			Lanes: []LaneSpec{{Lane: robots, Issued: "TOKEN", EngineHeld: true}}}, "the engine alone holds"},
	} {
		if problem := catalogProblem(robotsKind, c.cat); !strings.Contains(problem, c.says) {
			t.Errorf("%s: the problem is %q, want it to say %q", name, problem, c.says)
		}
	}
}

// ONLY THE FIRST SEALED FIELD IS THE CREDENTIAL, and a catalog that seals
// nothing has none, so a revoke or a forget on it never reads past its end.
func TestTheCredentialIsTheFirstSealedField(t *testing.T) {
	t.Parallel()
	sealed := Catalog{Credentials: []string{"BOT_TOKEN", "SIGNING_SECRET"}}
	if !sealed.isCredential("BOT_TOKEN") || sealed.isCredential("SIGNING_SECRET") {
		t.Error("the credential is not the first sealed field alone")
	}
	if issuedOnly.isCredential("ACCESS_TOKEN") {
		t.Error("a catalog that seals nothing named an issued field its sealed credential")
	}
}
