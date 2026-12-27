package assistant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
)

// playPlaces is the places route's answer for a company with two Google Play
// developer accounts.
func playPlaces() exec.Response {
	return evals.JSON(map[string]any{"kind": "google_play",
		"values": map[string]any{"developer_account": []string{"5678901234567890123", "1111"}},
		"places": []any{}})
}

// outsideRig asks question, the model calling open_outside once with each of
// calls, and returns the rig and every open outside card the turn drew.
func outsideRig(t *testing.T, person iam.Principal, answers map[string]exec.Response,
	calls ...map[string]any) (*assistanttest.Rig, []*wire.OpenOutsideCard) {
	t.Helper()
	var rounds []evals.Round
	for i, args := range calls {
		rounds = append(rounds, evals.Call(fmt.Sprintf("c%d", i+1), catalog.OpenOutsideTool, args))
	}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.OpenOutsideTool)},
		Handler: assistanttest.Routes(answers), Person: &person,
		Rounds: append(rounds, evals.Say("There."))})
	accepted, err := f.Ask("outside", "Give me the Google Play link to open", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []*wire.OpenOutsideCard
	for _, c := range cardsOf(f.Follow(accepted.TurnID, 0)) {
		if c.Type == wire.CardOpenOutside {
			out = append(out, c.OpenOutside)
		}
	}
	return f, out
}

// A VENDOR'S HOME IS OFFERED WITH NOTHING READ, and the model reads its words
// and host, never its address. Mutation: hand the model the URL.
func TestAVendorsHomeIsOfferedAndTheModelNeverReadsItsAddress(t *testing.T) {
	t.Parallel()
	f, got := outsideRig(t, evals.Person("grace", "grace", iam.GrantWorklet), nil,
		map[string]any{"integration": "google_play", "root": "home"})
	if len(got) != 1 || got[0].URL != "https://play.google.com/console" || got[0].Host != "play.google.com" ||
		strings.Join(got[0].Label, " › ") != "Play Console" {
		t.Fatalf("cards = %+v, want Play Console's home", got)
	}
	answer, ok := lastToolAnswer(f, "c1")
	if !ok || !strings.Contains(answer.Content, "Play Console (play.google.com)") ||
		strings.Contains(answer.Content, "https://") {
		t.Errorf("the model read %q, want the words and host and never the address", answer.Content)
	}
}

// A PLACE IS BUILT ONLY FROM THE PLACES ROUTE READ AS THE PERSON: a pick from a
// task's text is refused, and a refused person gets the vendor's home.
// Mutation: write the pick into the address, or skip the route's answer.
func TestAPlaceIsBuiltOnlyFromTheValuesThePersonMayRead(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	answers := map[string]exec.Response{"GET /setup/integrations/google_play/places": playPlaces()}
	_, got := outsideRig(t, admin, answers,
		map[string]any{"integration": "google_play", "place": "app_list", "which": "1111"})
	if len(got) != 1 || got[0].URL != "https://play.google.com/console/developers/1111/app-list" {
		t.Fatalf("cards = %+v, want the app list of the picked developer account", got)
	}

	injected := "https://play.google.com.evil.example/console?d=secret"
	f, got := outsideRig(t, admin, answers,
		map[string]any{"integration": "google_play", "place": "app_list", "which": injected})
	if len(got) != 0 {
		t.Fatalf("a pick from a task's text drew %+v, want nothing", got)
	}
	answer, ok := lastToolAnswer(f, "c1")
	if !ok || !strings.Contains(answer.Content, "5678901234567890123") {
		t.Errorf("the refusal read %q, want the company's developer accounts named", answer.Content)
	}

	refused := map[string]exec.Response{"GET /setup/integrations/google_play/places": {Status: 403,
		Body: []byte(`{"error": "forbidden"}`)}}
	f, got = outsideRig(t, evals.Person("grace", "grace", iam.GrantWorklet), refused,
		map[string]any{"integration": "google_play", "place": "app_list", "which": "1111"})
	if len(got) != 1 || got[0].Root != "home" || strings.Contains(got[0].URL, "1111") {
		t.Fatalf("a person who may not read the settings got %+v, want the vendor's home", got)
	}
	if answer, ok := lastToolAnswer(f, "c1"); !ok || !strings.Contains(answer.Content, "in place of") {
		t.Errorf("the model read %q, want told the home stands in for the place", answer.Content)
	}
}

// A PLACE NAMED OUTSIDE THE CLOSED SET IS REFUSED BEFORE ANYTHING IS READ.
// Mutation: accept any place id, and this fails.
func TestAPlaceOutsideTheClosedSetIsRefused(t *testing.T) {
	t.Parallel()
	f, got := outsideRig(t, evals.Person("ada", "ada", iam.GrantAdmin), nil,
		map[string]any{"integration": "google_play", "place": "monitors"})
	if len(got) != 0 {
		t.Fatalf("an unknown place drew %+v", got)
	}
	if answer, ok := lastToolAnswer(f, "c1"); !ok || !strings.Contains(answer.Content, "app_list") {
		t.Errorf("the refusal read %q, want Google Play's places listed", answer.Content)
	}
}

// A PLACE WITH A VENDOR DEFAULT READS THE COMPANY'S OWN VALUE: Datadog's
// monitors open at the company's site, and never at the default one.
// Mutation: build a place but the home from the vendor's defaults.
func TestAPlaceWithADefaultReadsTheCompanysValue(t *testing.T) {
	t.Parallel()
	answers := map[string]exec.Response{"GET /setup/integrations/datadog/places": evals.JSON(map[string]any{
		"kind": "datadog", "values": map[string]any{"site": []string{"app.datadoghq.eu"}}, "places": []any{}})}
	_, got := outsideRig(t, evals.Person("ada", "ada", iam.GrantAdmin), answers,
		map[string]any{"integration": "datadog", "place": "monitors"})
	if len(got) != 1 || got[0].URL != "https://app.datadoghq.eu/monitors/manage" {
		t.Fatalf("cards = %+v, want the monitors at the company's own site", got)
	}
	refused := map[string]exec.Response{"GET /setup/integrations/datadog/places": {Status: 403,
		Body: []byte(`{"error": "forbidden"}`)}}
	_, got = outsideRig(t, evals.Person("grace", "grace", iam.GrantWorklet), refused,
		map[string]any{"integration": "datadog", "place": "monitors"})
	if len(got) != 1 || got[0].Root != "home" {
		t.Fatalf("a person who may not read the site got %+v, want the vendor's home", got)
	}
}

// AN EXPO PROJECT'S BUILDS OPEN ONLY FOR A PIPELINE THE ATLAS HOLDS, at the
// project as its entry spells it; any other entry under that key opens the
// home. Mutation: write the model's own word, or match an entry of any kind.
func TestAnExpoProjectsBuildsAreTheAtlasEntrysOwn(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin, iam.GrantAtlas)
	expo := evals.JSON(map[string]any{"kind": "expo",
		"values": map[string]any{"account_name": []string{"acme"}}, "places": []any{}})
	atlasOf := func(kind, key string) exec.Response {
		return evals.JSON(map[string]any{"rows": []any{map[string]any{
			"id": "0b0a6a7e-6a39-4d0e-9a51-0e0f9d6f2a10", "name": "mobile", "kind": kind, "key": key}}})
	}
	_, got := outsideRig(t, admin, map[string]exec.Response{"GET /setup/integrations/expo/places": expo,
		"GET /atlas": atlasOf("pipeline", "expo.dev/acme/mobile#android")},
		map[string]any{"integration": "expo", "place": "builds", "which": "MOBILE"})
	if len(got) != 1 || got[0].URL != "https://expo.dev/accounts/acme/projects/mobile/builds" {
		t.Fatalf("cards = %+v, want the builds of the project as the atlas spells it", got)
	}
	_, got = outsideRig(t, admin, map[string]exec.Response{"GET /setup/integrations/expo/places": expo,
		"GET /atlas": atlasOf("host", "expo.dev/acme/mobile")},
		map[string]any{"integration": "expo", "place": "builds", "which": "mobile"})
	if len(got) != 1 || got[0].Root != "home" {
		t.Fatalf("an entry that is no pipeline drew %+v, want the vendor's home", got)
	}
}

// ghPlaces is the places route's answer for a company whose GitHub org is acme
// with one configured repository.
func ghPlaces() exec.Response {
	return evals.JSON(map[string]any{"kind": "github", "values": map[string]any{
		"host": []string{"github.com"}, "org": []string{"acme"}, "repo": []string{"acme/web"}}, "places": []any{}})
}

// A REPOSITORY'S PAGE OPENS FROM ITS ROOT AND A PATH: a path equal to a
// shortcut reads in that shortcut's words, any other is labelled by its
// segments and marked composed. Mutation: refuse a path, or label it with the
// model's words.
func TestARepositoryPageOpensFromItsRootAndAPath(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	answers := map[string]exec.Response{"GET /setup/integrations/github/places": ghPlaces()}
	f, got := outsideRig(t, admin, answers,
		map[string]any{"integration": "github", "root": "repo", "which": "acme/web",
			"path": "settings/variables/actions/new"},
		map[string]any{"integration": "github", "root": "repo", "which": "acme/web", "path": "settings/hooks"})
	if len(got) != 2 || got[0].URL != "https://github.com/acme/web/settings/variables/actions/new" ||
		!got[0].Declared || got[0].Place != "repo_new_variable" || got[0].Root != "repo" ||
		strings.Join(got[0].Label, " › ") !=
			"GitHub › acme/web › Settings › Secrets and variables › Actions › New variable" {
		t.Fatalf("cards = %+v, want the new variable page in its shortcut's words", got)
	}
	if got[1].URL != "https://github.com/acme/web/settings/hooks" || got[1].Declared || got[1].Place != "" ||
		got[1].Path != "settings/hooks" {
		t.Fatalf("composed card = %+v, want the hooks page marked composed", got[1])
	}
	if answer, ok := lastToolAnswer(f, "c2"); !ok || strings.Contains(answer.Content, "https://") ||
		!strings.Contains(answer.Content, "GitHub › acme/web › settings › hooks (github.com)") {
		t.Errorf("the model read %q, want the label and host only", answer.Content)
	}
}

// AN INJECTED OWNER OR PATH IS REFUSED: a repository the company does not hold,
// a traversal or a query never builds a card, and the refusal names what the
// company holds. Mutation: write the pick or the raw path into the address.
func TestAnInjectedRepositoryOrPathIsRefused(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	answers := map[string]exec.Response{"GET /setup/integrations/github/places": ghPlaces()}
	for _, args := range []map[string]any{
		{"integration": "github", "root": "repo", "which": "evil/x", "path": "settings/hooks"},
		{"integration": "github", "root": "repo", "which": "acme/web", "path": "../../evil/x"},
		{"integration": "github", "root": "repo", "which": "acme/web", "path": "settings?next=https://evil.example"},
		{"integration": "github", "root": "repo", "which": "acme/web", "path": "raw/main/secrets.txt"},
		{"integration": "github", "root": "home", "path": "evil/x"},
	} {
		f, got := outsideRig(t, admin, answers, args)
		if len(got) != 0 {
			t.Errorf("%v drew %+v, want nothing", args, got)
		}
		if answer, ok := lastToolAnswer(f, "c1"); !ok || answer.Content == "" {
			t.Errorf("%v: the model read no refusal", args)
		}
	}
}

// deskCompany is the rig's company with the made-up desk connected twice, whose file
// names pages.
func deskCompany(t *testing.T) assistant.Company {
	t.Helper()
	c, o := assistanttest.Company(t, true, "grace", "ada")()
	c.Modules = map[string]config.Module{"desk": {Version: "1.0.0", Digest: moduletest.Digest}}
	c.Integrations.Connections = map[string]config.Connection{"desk": {}, "desk_eu": {Module: "desk"}}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Desk + `
pages:
  home: {label: Overview, url: "https://app.desk.example.com/"}
  tag:
    label: [Tags, "{args.tag}"]
    url: "https://app.desk.example.com/t/{args.tag}"
    args: {tag: {from: {setting: tags}}}
    paths: true
`}); err != nil {
		t.Fatal(err)
	}
	return func() (*config.Company, *org.Organization) { return c, o }
}

// A CONNECTION'S PAGE IS OFFERED LIKE A BUILT-IN ONE: by the connection's name, from the
// values the places route answers the person, and one it names in no way is refused with
// the names there are. Mutation: look the integration up among this build's own alone.
func TestAPageOfAModulesIsOffered(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Company: deskCompany(t),
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.OpenOutsideTool)},
		Handler: assistanttest.Routes(map[string]exec.Response{"GET /setup/integrations/desk_eu/places": evals.JSON(map[string]any{
			"kind": "desk_eu", "values": map[string]any{"args.tag": []string{"billing", "vip"}}, "places": []any{}})}),
		Person: &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.OpenOutsideTool, map[string]any{"integration": "desk_eu", "root": "tag", "which": "vip", "path": "rules"}),
			evals.Call("c2", catalog.OpenOutsideTool, map[string]any{"integration": "desk_eu", "root": "tag", "which": "theirs"}),
			evals.Call("c3", catalog.OpenOutsideTool, map[string]any{"integration": "desk_us", "root": "home"}),
			evals.Call("c4", catalog.OpenOutsideTool, map[string]any{"integration": "desk", "place": "tag"}),
			evals.Say("In Acme Desk, click New rule."),
		}})
	accepted, err := f.Ask("outside", "Where do I add a rule at our desk?", nil)
	if err != nil {
		t.Fatal(err)
	}
	var urls, labels []string
	for _, c := range cardsOf(f.Follow(accepted.TurnID, 0)) {
		if c.Type == wire.CardOpenOutside {
			urls = append(urls, c.OpenOutside.URL)
			labels = append(labels, strings.Join(c.OpenOutside.Label, " › "))
		}
	}
	if want := []string{"https://app.desk.example.com/t/vip/rules", "https://app.desk.example.com/"}; !slices.Equal(urls, want) {
		t.Errorf("the cards open %q, want %q", urls, want)
	}
	if want := []string{"Acme Desk (desk_eu) › Tags › vip › rules", "Acme Desk › Overview"}; !slices.Equal(labels, want) {
		t.Errorf("the cards read %q, want %q", labels, want)
	}
	for call, want := range map[string]string{"c2": `"theirs" is not one of "billing" or "vip"`, "c3": `"desk" or "desk_eu"`, "c4": "could not be read just now"} {
		if answer, ok := lastToolAnswer(f, call); !ok || !strings.Contains(answer.Content, want) {
			t.Errorf("%s: the model read %q, want %q", call, answer.Content, want)
		}
	}
}

// A LINK TO ONE OF AN APP'S CONNECTIONS ANSWERS FOR THE APP, whose name in prose says
// nothing of which. Mutation: ask for a link to the connection that comes first.
func TestALinkToEitherConnectionIsALinkToTheApp(t *testing.T) {
	t.Parallel()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Company: deskCompany(t),
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.OpenOutsideTool)},
		Handler: assistanttest.Routes(nil),
		Person:  &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.OpenOutsideTool, map[string]any{"integration": "desk_eu", "root": "home"}),
			evals.Say("In Acme Desk, click New rule."),
		}})
	accepted, err := f.Ask("outside", "Where do I add a rule at our desk?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cardsOf(f.Follow(accepted.TurnID, 0))); n != 1 {
		t.Fatalf("%d cards, want the page's", n)
	}
	for _, r := range f.Model.Requests() {
		for _, m := range r.Messages {
			if strings.Contains(m.Content, "without a link") {
				t.Error("an answer about the app of two connections, with a card of one, was handed back")
			}
		}
	}
}
