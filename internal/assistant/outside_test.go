package assistant_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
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
		map[string]any{"integration": "google_play", "place": "home"})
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
	if len(got) != 1 || got[0].Place != "home" || strings.Contains(got[0].URL, "1111") {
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

// A PLACE WITH A VENDOR DEFAULT STILL READS THE COMPANY'S OWN VALUE: Datadog's
// monitors open at the company's site, not the default one. Mutation: build
// a place from the vendor's defaults whenever they fill it.
func TestAPlaceWithADefaultReadsTheCompanysValue(t *testing.T) {
	t.Parallel()
	answers := map[string]exec.Response{"GET /setup/integrations/datadog/places": evals.JSON(map[string]any{
		"kind": "datadog", "values": map[string]any{"site": []string{"app.datadoghq.eu"}}, "places": []any{}})}
	_, got := outsideRig(t, evals.Person("ada", "ada", iam.GrantAdmin), answers,
		map[string]any{"integration": "datadog", "place": "monitors"})
	if len(got) != 1 || got[0].URL != "https://app.datadoghq.eu/monitors/manage" {
		t.Fatalf("cards = %+v, want the monitors at the company's own site", got)
	}
}
