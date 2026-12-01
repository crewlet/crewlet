package appstoreconnect_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const agreementBody = `{"errors": [{"status": "403", "code": "FORBIDDEN.REQUIRED_AGREEMENTS_MISSING_OR_EXPIRED",
	"title": "A required agreement is missing or has expired.",
	"detail": "This request requires an in-effect agreement that has not been signed or has expired."}]}`

// APPLE'S DEFINITE ANSWER IS A REFUSAL A PERSON ACTS ON, never Crewlet's own
// fault: each code it tells apart says who does what, an unknown 4xx shows
// Apple's own words, and a 5xx or a rate limit stays Apple not answering.
//
// Mutation: answer nil for a 4xx, and the identity sheet says Crewlet could
// not finish the check for a team whose agreement lapsed.
func TestApplesRefusalsSayWhoActsAndWhere(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		err          appstoreconnect.APIError
		said, remedy string
	}{
		{"an unsigned agreement", appstoreconnect.APIError{Status: 403,
			Code: "FORBIDDEN.REQUIRED_AGREEMENTS_MISSING_OR_EXPIRED", Title: "A required agreement is missing"},
			"Apple refuses every API call for this team until its Account Holder accepts the latest agreement.",
			"Sign in to App Store Connect as the Account Holder, accept the agreement shown on the home page or " +
				"under Business, then check again."},
		{"a key Apple does not accept", appstoreconnect.APIError{Status: 401, Code: "NOT_AUTHORIZED"},
			"Apple does not accept the key: it was revoked, or its Key ID or the team's Issuer ID is wrong.",
			"Team Keys"},
		{"a role that may not", appstoreconnect.APIError{Status: 403, Code: "FORBIDDEN_ERROR"},
			"Apple refuses the call: the key's role does not allow it.", "cannot change a key's role"},
		{"a code Crewlet does not know", appstoreconnect.APIError{Status: 409, Code: "ENTITY_ERROR.NEW",
			Title: "The request cannot be completed.", Detail: "Something is missing"},
			"App Store Connect refused the call: The request cannot be completed. Something is missing.",
			"Do what Apple's answer asks"},
		{"no words at all", appstoreconnect.APIError{Status: 404},
			"App Store Connect refused the call (HTTP 404).", "Do what Apple's answer asks"},
	} {
		r := c.err.VendorRefusal()
		if r == nil {
			t.Fatalf("%s: no refusal", c.name)
		}
		if r.Said != c.said || !strings.Contains(r.Remedy, c.remedy) || r.Actor != seataccess.ByYou {
			t.Errorf("%s: said %q remedy %q actor %q", c.name, r.Said, r.Remedy, r.Actor)
		}
	}
	for _, status := range []int{500, 503, http.StatusTooManyRequests} {
		if r := (&appstoreconnect.APIError{Status: status}).VendorRefusal(); r != nil {
			t.Errorf("Apple not serving the call (%d) read as a refusal: %+v", status, r)
		}
	}
}

// A TEAM WITH AN UNSIGNED AGREEMENT FAILS THE FIRST STEP in Apple's plain
// terms: the check answers a verdict rather than a fault, its one read is
// the sign-in, failed with the reason, and nothing after it ran.
//
// Mutation: take the team's 403 as an accepted sign-in, and the check fails
// later at the apps, or as a fault the sheet calls unfinished.
func TestAnUnsignedAgreementFailsTheFirstStep(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t, "operate")
	rig.apple.roles["7KQ4M2ZX9P"] = appstoreconnect.RoleAppManager
	rig.apple.fixed = map[string]answer{"*": {http.StatusForbidden, agreementBody}}
	kept, err := rig.keep(t, p8(t), "AuthKey_7KQ4M2ZX9P.p8", nil, "operate")
	if err != nil {
		t.Fatalf("Apple's refusal came back as a fault: %v", err)
	}
	c := kept.Check
	if c.Status != seataccess.IdentityRefused || !strings.Contains(c.Said, "Account Holder accepts") ||
		!strings.Contains(c.Remedy, "accept the agreement") {
		t.Fatalf("check %+v", c)
	}
	if len(c.Reads) != 1 || c.Reads[0].OK || !strings.HasPrefix(c.Reads[0].Label, "Sign in") || c.Reads[0].Said != c.Said {
		t.Fatalf("reads %+v, want the sign-in alone, failed with Apple's reason", c.Reads)
	}
}

// ONLY APPLE'S ROLE DENIAL SAYS A ROLE MAY NOT: a probe Apple answers 404 or a
// 403 that is not FORBIDDEN_ERROR says nothing of the role, so an App Manager
// key still reads as App Manager, and the role read says in words what Apple
// allowed, refused and left unknown.
//
// Mutation: count any 403 as "may not" or a 404 as "may", and the App
// Manager key fits no role, which the sheet calls a role Crewlet cannot tell.
func TestAnAnswerThatSaysNothingOfTheRoleIsLeftOut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fixed answer
	}{
		{"a 404", answer{http.StatusNotFound, `{"errors": [{"status": "404", "code": "NOT_FOUND"}]}`}},
		{"another 403's code", answer{http.StatusForbidden, agreementBody}},
		{"a 409", answer{http.StatusConflict, `{"errors": [{"status": "409", "code": "ENTITY_ERROR"}]}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdentityRig(t, "operate")
			rig.apple.roles["7KQ4M2ZX9P"] = appstoreconnect.RoleAppManager
			rig.apple.fixed = map[string]answer{"/v1/apps/111/accessibilityDeclarations": c.fixed}
			kept, err := rig.keep(t, p8(t), "AuthKey_7KQ4M2ZX9P.p8", nil, "operate")
			if err != nil || kept.Check.Status != seataccess.IdentityReady || kept.Check.Role != "App Manager" {
				t.Fatalf("check %+v, %v", kept.Check, err)
			}
			role := kept.Check.Reads[len(kept.Check.Reads)-1]
			if want := "Allowed: webhooks, background assets and performance metrics. Refused: app analytics. " +
				"Unknown: accessibility support and finance reports."; role.Detail != want {
				t.Fatalf("the role read says %q, want %q", role.Detail, want)
			}
			if strings.Contains(role.Detail, "eyJ") || strings.Contains(role.Detail, "PRIVATE") {
				t.Fatalf("the role read carries a credential: %q", role.Detail)
			}
		})
	}
}

// SEVERAL ROLES THE ANSWERS LEAVE ARE ACCEPTED ONLY WHERE EACH FITS: with the
// one probe that tells App Manager from Developer unanswered, a read agent's
// key is kept and named as either, and an operate agent's is refused, naming
// both as what Crewlet cannot tell apart and where to check the key's Access.
//
// Mutation: accept any several, and a Marketing key runs an operate agent.
func TestSeveralRolesAreKeptOnlyWhereEachFits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		level  string
		status seataccess.IdentityStatus
		said   string
	}{
		{"read", seataccess.IdentityReady, "holds the App Manager or Developer role"},
		{"operate", seataccess.IdentityWrongRole, "Apple's answers leave key 7KQ4M2ZX9P's role as one of App " +
			"Manager or Developer, which Crewlet cannot tell apart, and not every one of them fits this agent's level."},
	} {
		t.Run(c.level, func(t *testing.T) {
			t.Parallel()
			rig := newIdentityRig(t, c.level)
			rig.apple.roles["7KQ4M2ZX9P"] = appstoreconnect.RoleAppManager
			rig.apple.fixed = map[string]answer{"/v1/apps/111/webhooks": {http.StatusNotFound,
				`{"errors": [{"status": "404", "code": "NOT_FOUND"}]}`}}
			kept, err := rig.keep(t, p8(t), "AuthKey_7KQ4M2ZX9P.p8", nil, c.level)
			if err != nil || kept.Check.Status != c.status || !strings.Contains(kept.Check.Said, c.said) {
				t.Fatalf("check %+v, %v", kept.Check, err)
			}
			if c.status != seataccess.IdentityReady && !strings.Contains(kept.Check.Remedy, "Team Keys") {
				t.Fatalf("remedy %q does not say where to check the key's Access", kept.Check.Remedy)
			}
		})
	}
}

// ANSWERS THAT FIT NO ROLE SAY IN WORDS WHAT CREWLET COULD NOT TELL: where
// Apple's answers disagree with the role the agent needs, the role it needs
// and the one place to check the key, never an operation ID or a status, and
// the role read is the failed one: the apps read before it passed.
//
// Mutation: list each role's disagreeing operations, and the sheet shows the
// person Apple's operation IDs.
func TestAnswersThatFitNoRoleSayWhatCrewletCouldNotTell(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t, "operate")
	rig.apple.roles["7KQ4M2ZX9P"] = appstoreconnect.RoleAppManager
	rig.apple.fixed = map[string]answer{"/v1/apps/111/backgroundAssets": {http.StatusForbidden,
		`{"errors": [{"status": "403", "code": "FORBIDDEN_ERROR"}]}`}}
	kept, err := rig.keep(t, p8(t), "AuthKey_7KQ4M2ZX9P.p8", nil, "operate")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	c := kept.Check
	reads := c.Reads
	if c.Status != seataccess.IdentityWrongRole || len(reads) != 4 || !reads[2].OK || reads[3].OK ||
		!strings.HasPrefix(reads[3].Label, "Read its role") {
		t.Fatalf("check %+v, want the role read last and failed, after the apps read passed", c)
	}
	for got, want := range map[string]string{
		c.Said: "Apple's answers about key 7KQ4M2ZX9P match no single role, so Crewlet cannot tell which role it " +
			"holds. Apple refused it background assets, which App Manager may read.",
		c.Remedy: "Check the key's Access in Users and Access, Integrations, Team Keys: this agent needs the App " +
			"Manager role. Apple cannot change a key's role, so if it shows another, make a key with App Manager.",
		reads[3].Said: "Apple's answers match no single role.",
		reads[3].Detail: "Allowed: webhooks, accessibility support and performance metrics. Refused: background " +
			"assets and app analytics. Unknown: finance reports.",
	} {
		if got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	}
	assertNoWireWords(t, c)
}

// A SALES OR FINANCE KEY HANDED IN WITHOUT THE VENDOR NUMBER IS ONE OF THE
// TWO, which only the vendor number tells apart: a read agent's is refused,
// saying so and asking for the number.
//
// Mutation: read finance reports without the vendor number, and Apple's
// refusal of the request decides the role.
func TestSalesAndFinanceAreToldApartByTheVendorNumber(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t, "read")
	rig.apple.roles["7KQ4M2ZX9P"] = appstoreconnect.RoleSales
	kept, err := rig.keep(t, p8(t), "AuthKey_7KQ4M2ZX9P.p8", nil, "read")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	c := kept.Check
	if c.Status != seataccess.IdentityWrongRole || c.Said != "Apple's answers leave key 7KQ4M2ZX9P's role as one "+
		"of Finance or Sales, which Crewlet cannot tell apart, and not every one of them fits this agent's level." ||
		!strings.HasSuffix(c.Remedy, "If it is Sales, hand it in again with the team's vendor number, which tells "+
			"Sales from Finance.") {
		t.Fatalf("check %+v", c)
	}
	assertNoWireWords(t, c)
	for _, call := range rig.apple.calls {
		if strings.Contains(call, "financeReports") {
			t.Fatalf("finance reports were read without a vendor number: %v", rig.apple.calls)
		}
	}
}

// wire is an operation ID or an HTTP status, which no sentence a person reads holds.
var wire = regexp.MustCompile(`_get|_create|\b[1-5][0-9]{2}\b`)

// assertNoWireWords fails where c's person-facing text names an operation ID or a status.
func assertNoWireWords(t *testing.T, c seataccess.IdentityCheck) {
	t.Helper()
	texts := []string{c.Said, c.Remedy, c.Role}
	for _, r := range c.Reads {
		texts = append(texts, r.Said, r.Detail)
	}
	for _, text := range texts {
		if wire.MatchString(text) {
			t.Errorf("a person reads %q", text)
		}
	}
}

// THE CHECK READS IN THE ORDER THE SHEET LISTS: a key whose team lacks the
// agent's apps fails at the apps read, and no role read follows it.
//
// Mutation: probe the role before the apps, and the sheet draws a role step
// done that the verdict never reports.
func TestTheAppsReadComesBeforeTheRole(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t, "operate")
	rig.apple.roles["7KQ4M2ZX9P"] = appstoreconnect.RoleAppManager
	rig.apple.fixed = map[string]answer{"/v1/apps": {http.StatusOK, `{"data": []}`}}
	kept, err := rig.keep(t, p8(t), "AuthKey_7KQ4M2ZX9P.p8", nil, "operate")
	if err != nil || kept.Check.Status != seataccess.IdentityWrongTeam {
		t.Fatalf("check %+v, %v", kept.Check, err)
	}
	reads := kept.Check.Reads
	if len(reads) != 3 || reads[2].OK || !strings.HasPrefix(reads[2].Label, "Find the agent's apps") {
		t.Fatalf("reads %+v, want the apps read last and failed", reads)
	}
	for _, call := range rig.apple.calls {
		if strings.Contains(call, "/webhooks") {
			t.Fatalf("the role was probed after the apps read failed: %v", rig.apple.calls)
		}
	}
}
