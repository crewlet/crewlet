package advisor_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/module"
	_ "github.com/crewlet/crewlet/internal/module/connection" // answers for a company's connections
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const accessDoc = "integrations: {hub: {}}\nroles:\n" +
	"  - {name: Founder, kind: human, contact: {atlassian_account_id: acc-founder}}\n" +
	"  - {name: PM, handle: pm, integrations: {hub: {enabled: true, permissions: {contents: write, issues: read}}}}\n" +
	"  - {name: Dev, handle: dev, integrations: {hub: {enabled: true, permissions: {contents: read}}}}\n" +
	"  - {name: SRE, handle: sre, health_tools: true}\n"

// hubCompany is a company at a code hub whose module gives its agents permissions one
// by one.
func hubCompany(t *testing.T) *config.Company {
	t.Helper()
	c := company(t, "name: Acme\n"+strings.ReplaceAll(moduletest.Installed, "desk", "hub")+accessDoc)
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Hub}); err != nil {
		t.Fatal(err)
	}
	return c
}

// issues is the grant of the hub's Issues at Read and write.
var issues = advisor.PermissionKey("hub", "issues", config.PermissionWrite)

// grants applies a fix's one change as the dashboard sends it, then reports
// whether the seat now holds the access.
func grants(t *testing.T, c *config.Company, handle string, k advisor.AccessKey, fix advisor.Fix) bool {
	t.Helper()
	if len(fix.Options) != 1 {
		t.Fatalf("fix offers %d options, want the one grant", len(fix.Options))
	}
	apply(t, c, fix.Options[0].Change)
	if err := c.ValidateAdmission(); err != nil {
		t.Fatalf("the grant breaks an admission rule: %v", err)
	}
	return errors.Is(advisor.CanAsk(c, handle, k), advisor.ErrAccessHeld)
}

// merged is a change that gives an agent these of the hub's permissions.
func merged(permissions map[string]any) map[string]any {
	return map[string]any{"integrations": map[string]any{"hub": map[string]any{"permissions": permissions}}}
}

// EVERY GRANT IS BUILT FOR THE SEAT THAT ASKED, AND DOES WHAT IT SAYS: applied,
// the seat holds the access and the company still admits; nothing else moves.
func TestEveryGrantChangesOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	c := hubCompany(t)
	fix, err := advisor.AccessFix(c, "pm", issues)
	if err != nil {
		t.Fatal(err)
	}
	if ch := fix.Options[0].Change; ch.Entity != advisor.EntityRoles || ch.ID != "pm" || ch.Summary == "" {
		t.Errorf("change = %+v, want a write of pm's own entity with a summary", ch)
	}
	// THE ONE FIELD, merged into the entity as the preview reads it: a
	// snapshot of the seat's integrations would revert any change made since.
	want := merged(map[string]any{"issues": "write"})
	if ch := fix.Options[0].Change; len(ch.Set) != 0 || !reflect.DeepEqual(ch.Merge, want) {
		t.Errorf("change sets %v and merges %v, want only %v merged", ch.Set, ch.Merge, want)
	}
	if want := "Allow PM to hold the Issues permission on Acme Hub at Read and write."; fix.Sentence != want {
		t.Errorf("the fix says %q, want %q", fix.Sentence, want)
	}
	if !grants(t, c, "pm", issues, fix) {
		t.Error("after the change pm still cannot write issues")
	}
	for role := range c.EachRole() {
		if held := role.Integrations.Connections["hub"].Permissions; role.Handle == "pm" &&
			held["contents"] != config.PermissionWrite {
			t.Errorf("the grant changed another permission: %v", held)
		}
	}
	health, err := advisor.AccessFix(hubCompany(t), "pm", advisor.AccessHealth)
	if err != nil || !grants(t, hubCompany(t), "pm", advisor.AccessHealth, health) {
		t.Errorf("the health grant = %+v, %v, want pm watching the engine's health", health, err)
	}
}

// A GRANT NOBODY COULD MAKE IS REFUSED, each in its own words.
func TestAGrantThatCannotBeMadeIsRefused(t *testing.T) {
	t.Parallel()
	c := hubCompany(t)
	for _, tc := range []struct {
		seat string
		key  advisor.AccessKey
		want error
	}{
		{"sre", advisor.AccessHealth, advisor.ErrAccessHeld},
		{"sre", issues, advisor.ErrAccessNotTakable},
		{"pm", "grant-everything", advisor.ErrAccessUnknown},
		{"pm", "grant-hub-secrets-write", advisor.ErrAccessUnknown},
		{"pm", "grant-hub-workflows-read", advisor.ErrAccessUnknown},
		{"pm", "grant-hub-issues-admin", advisor.ErrAccessUnknown},
		{"pm", "grant-other_hub-issues-write", advisor.ErrAccessUnknown},
		{"founder", advisor.AccessHealth, advisor.ErrAccessNoSeat},
		{"nobody", issues, advisor.ErrAccessNoSeat},
	} {
		if _, err := advisor.AccessFix(c, tc.seat, tc.key); !errors.Is(err, tc.want) {
			t.Errorf("AccessFix(%s, %s) = %v, want %v", tc.seat, tc.key, err, tc.want)
		}
		if known := tc.key.Known(c); known != !errors.Is(tc.want, advisor.ErrAccessUnknown) {
			t.Errorf("%s is known: %v", tc.key, known)
		}
	}
}

// EVERY KEY IS AN OPTION ID A DECISION TAKES, the longest names a module and a
// company may choose included, so no grant an agent may ask for is refused as posted.
func TestEveryAccessKeyIsAnOptionID(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("a", module.MaxName)
	for _, k := range []advisor.AccessKey{advisor.AccessHealth, issues,
		advisor.PermissionKey(seataccess.Lane(longest), longest, config.PermissionWrite)} {
		d := decision.Decision{Question: "Allow it?", Role: decision.RoleApprover, Recommended: string(k),
			Rationale: "It is needed.", Options: []decision.Option{{ID: string(k), Label: "Allow it"}, {ID: "decline", Label: "Not now"}}}
		if err := d.ValidateRecommendedAt(""); err != nil {
			t.Errorf("%q is no option id a decision takes: %v", k, err)
		}
		if !strings.HasPrefix(string(k), advisor.AccessPrefix) {
			t.Errorf("%q does not begin as a grant does", k)
		}
	}
}

// THE DASHBOARD TELLS A GRANT OPTION BY THE ENGINE'S OWN PREFIX: a choice it
// misread would be answered without the grant being previewed and saved.
func TestTheDashboardKnowsAGrantOptionByTheEnginesPrefix(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Scalar(clientsource.Tree(t), "ACCESS_OPTION_PREFIX")
	if err != nil {
		t.Fatal(err)
	}
	if got != advisor.AccessPrefix {
		t.Errorf("the dashboard's prefix is %q, the engine's %q", got, advisor.AccessPrefix)
	}
}

// EVERY PAGE A FIX OPENS IS ONE THE DASHBOARD TAKES IT ON, and the other way
// round: a page the engine names that the dashboard does not know is a
// finding whose row offers no way to take its step.
func TestTheDashboardTakesEveryPageAFixOpens(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "ADVISOR_PAGES")
	if err != nil {
		t.Fatal(err)
	}
	got := clientsource.Strings(body)
	var want []string
	for _, p := range advisor.Pages() {
		if !p.Valid() {
			t.Errorf("page %q is not valid", p)
		}
		want = append(want, string(p))
	}
	if !slices.Equal(got, want) {
		t.Errorf("the dashboard takes fixes on %v, the engine opens %v", got, want)
	}
}

// THE CATALOGUE IS WHAT A SEAT CAN HOLD: every level of every permission the Agents tab
// offers can be asked for, so an agent can ask for any gap in a form the engine applies.
func TestTheAccessCatalogueIsWhatASeatCanHold(t *testing.T) {
	t.Parallel()
	c := hubCompany(t)
	offered := 0
	for _, spec := range advisor.PermissionLanes(c) {
		for _, p := range spec.Permissions {
			for _, level := range []config.PermissionLevel{config.PermissionRead, config.PermissionWrite} {
				k := advisor.PermissionKey(spec.Lane, p.Key, level)
				if k.Known(c) != p.Offers(level) {
					t.Errorf("%s is known: %v, and a seat can hold it: %v", k, k.Known(c), p.Offers(level))
				}
				if spec.Lane == "hub" && p.Offers(level) {
					offered++
				}
			}
		}
	}
	if offered != 5 {
		t.Errorf("the hub offers %d grants, want both levels of two permissions and one of the third", offered)
	}
	if issues.Place(c) != "Settings, Integrations, Acme Hub, Agents" || advisor.AccessHealth.Place(c) != "" {
		t.Errorf("places = %q and %q, want the hub's Agents tab and none",
			issues.Place(c), advisor.AccessHealth.Place(c))
	}
}

// A LEVEL A SEAT ALREADY EXCEEDS IS HELD, and Workflows brings the Contents
// write it needs, so the grant is one the document admits. What it needs and the seat
// has is left as it is.
func TestAGrantHoldsAtItsLevelAndBringsWhatItNeeds(t *testing.T) {
	t.Parallel()
	read := advisor.PermissionKey("hub", "contents", config.PermissionRead)
	if _, err := advisor.AccessFix(hubCompany(t), "pm", read); !errors.Is(err, advisor.ErrAccessHeld) {
		t.Errorf("pm holds Contents write and was offered Contents read: %v", err)
	}
	workflows := advisor.PermissionKey("hub", "workflows", config.PermissionWrite)
	if does := workflows.Does(hubCompany(t)); !strings.Contains(does, "with Contents at Read and write, which it needs") {
		t.Errorf("the Workflows grant says %q, not that it brings Contents", does)
	}
	for handle, want := range map[string]map[string]any{
		"dev": {"workflows": "write", "contents": "write"}, "pm": {"workflows": "write"},
	} {
		c := hubCompany(t)
		fix, err := advisor.AccessFix(c, handle, workflows)
		if err != nil {
			t.Fatal(err)
		}
		if got := fix.Options[0].Change.Merge; !reflect.DeepEqual(got, merged(want)) {
			t.Errorf("%s's Workflows grant merges %v, want %v", handle, got, merged(want))
		}
		if !grants(t, c, handle, workflows, fix) {
			t.Errorf("after the change %s still cannot change workflows", handle)
		}
	}
}
