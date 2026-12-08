package cards_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// ONE AGENT ON AN INTEGRATION'S AGENTS TAB IS ADDRESSABLE, and so is each of
// its row's actions a link may open: the address carries the seat's handle
// (`seat=`) and the action (`do=`), each held to its grammar, reads back as the
// screen that wrote it, and is named by the place, the seat by its read. A
// handle outside the seat grammar and an action the table does not hold (a
// removal among them) build no link. Mutation: drop `{action}`'s grammar, or let
// ScreenOf match by the path alone, and this fails.
func TestAnAgentOnTheAgentsTabIsAddressable(t *testing.T) {
	t.Parallel()
	row := map[string]string{"kind": "app_store_connect", "handle": "sre"}
	sheet := map[string]string{"kind": "app_store_connect", "handle": "sre", "action": "identity"}
	for _, tc := range []struct {
		screen, href, unnamed, named string
		params                       map[string]string
	}{
		{"integration-agent", "#/company/integrations/app_store_connect?seat=sre&tab=agents",
			"the agent on App Store Connect", "Site Reliability Engineer on App Store Connect", row},
		{"integration-agent-action",
			"#/company/integrations/app_store_connect?do=identity&seat=sre&tab=agents",
			"the agent's App Store Connect identity",
			"Site Reliability Engineer's App Store Connect identity", sheet},
	} {
		link, err := cards.Link(tc.screen, tc.params, "")
		if err != nil {
			t.Fatalf("%s: %v", tc.screen, err)
		}
		if link.Href != tc.href || link.Label != tc.unnamed {
			t.Errorf("%s = %q %q, want %q %q", tc.screen, link.Href, link.Label, tc.href, tc.unnamed)
		}
		if got := cards.RecordLabel(tc.screen, tc.params, "Site Reliability Engineer"); got != tc.named {
			t.Errorf("%s named by its seat reads %q, want %q", tc.screen, got, tc.named)
		}
		screen, params, ok := cards.ScreenOf(link.Href)
		if !ok || screen != tc.screen || !mapsEqual(params, tc.params) {
			t.Errorf("%s read back as %s %v (%v), want itself", link.Href, screen, params, ok)
		}
	}
	for name, params := range map[string]map[string]string{
		"a handle with capitals":   {"kind": "github", "handle": "SRE", "action": "identity"},
		"no seat's handle":         {"kind": "github", "handle": "site_reliability", "action": "identity"},
		"a path as a handle":       {"kind": "github", "handle": "../org", "action": "identity"},
		"no handle":                {"kind": "github", "handle": "", "action": "identity"},
		"an unknown action":        {"kind": "github", "handle": "sre", "action": "delete"},
		"a removal":                {"kind": "github", "handle": "sre", "action": "remove"},
		"an integration not known": {"kind": "gcp", "handle": "sre", "action": "identity"},
	} {
		if _, err := cards.Link("integration-agent-action", params, ""); !errors.Is(err, cards.ErrNoLink) {
			t.Errorf("%s: Link = %v, want ErrNoLink", name, err)
		}
	}
	for _, address := range []string{
		"#/company/integrations/github?do=remove&seat=sre&tab=agents",
		"#/company/integrations/github?do=identity&seat=SRE&tab=agents",
	} {
		if screen, _, ok := cards.ScreenOf(address); ok && strings.HasPrefix(screen, "integration-agent") {
			t.Errorf("%s reads back as %s, an address the table never writes", address, screen)
		}
	}
}

// A LINK'S TEXT NAMES THE PLACE AND SAYS NO VERB, for every screen of the
// table, unnamed and named by its record: whoever draws a link says its own
// verb ("Open", "Open in"), so a label that opened with one read "Open Open
// App Store Connect's agents" on a plan's step. Mutation: put "Open " back on
// an integration's title or a record's noun, and this fails.
func TestALinkNamesItsPlaceAndSaysNoVerb(t *testing.T) {
	t.Parallel()
	verbs := []string{"open", "show", "view", "see", "go", "set", "add", "edit", "rotate",
		"remove", "grant", "choose", "check", "find", "read"}
	samples := map[string]string{"id": "5f0c5c8e-1a2b-4c3d-8e9f-0a1b2c3d4e5f", "key": "ENG",
		"handle": "pm", "direction": "up", "kind": "google_cloud", "action": "identity"}
	walked := 0
	for _, screen := range cards.Screens() {
		params := map[string]string{}
		for _, p := range cards.ScreenParams(screen) {
			params[p] = samples[p]
		}
		if screen == "item" {
			params["id"] = "ENG-12"
		}
		link, err := cards.Link(screen, params, "")
		if err != nil {
			t.Fatalf("%s: %v", screen, err)
		}
		walked++
		for _, label := range []string{link.Label, cards.RecordLabel(screen, params, "Ada")} {
			first, _, _ := strings.Cut(strings.ToLower(label), " ")
			if label == "" || slices.Contains(verbs, first) {
				t.Errorf("%s reads %q: a link names the place, and its drawer says the verb", screen, label)
			}
		}
	}
	if walked < 40 {
		t.Fatalf("walked %d screens; the link table is not being read", walked)
	}
}

// THE AGENTS TAB OPENS EXACTLY THE ACTIONS THE LINK TABLE NAMES, in the row's
// order: the dashboard's SEAT_LINK_ACTIONS (`contract/access.ts`) is what the
// tab reads from `do=`, and [cards.SeatActions] is what a link may carry. An
// action one side lacks is a link that opens the row and nothing else, or one
// the engine refuses to build. Removing access is in neither: nothing
// destructive opens from a link. Mutation: add "remove" to either side, or drop
// an action from one, and this fails.
func TestTheAgentsTabOpensTheActionsTheLinkTableNames(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "SEAT_LINK_ACTIONS")
	if err != nil {
		t.Fatal(err)
	}
	got := clientsource.Strings(body)
	if len(got) == 0 {
		t.Fatal("SEAT_LINK_ACTIONS reads as empty, so this gate certifies nothing")
	}
	if want := cards.SeatActions(); !slices.Equal(got, want) {
		t.Errorf("the dashboard's SEAT_LINK_ACTIONS is %v, want the link table's, in order: %v", got, want)
	}
	if slices.Contains(cards.SeatActions(), "remove") {
		t.Error("a link may open a removal; nothing destructive opens from a link")
	}
}
