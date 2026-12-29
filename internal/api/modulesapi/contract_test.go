package modulesapi_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/storeindex"
)

// Mutation: drop `licence` from ModuleRow, `note` from ModuleSpend, or a word from
// ModuleCategory, ModuleAsking or ModuleJob, and this is red.
func TestThePageReadsWhatTheRoutesSend(t *testing.T) {
	t.Parallel()
	was := &packages{definition: tracker(t)}
	next := &packages{definition: tracker(t, "version: 1.4.0", "version: 1.5.0", "nickname", "alias", "Comment on an issue.", "Write a comment.")}
	suite, err := module.ParseAll(moduletest.Unbundled(moduletest.Suite()))
	if err != nil {
		t.Fatal(err)
	}
	next.listing = storeindex.Listing{ReadAt: time.Now(), Index: &storeindex.Index{Modules: []storeindex.Entry{{
		Name: "tracker", Title: "Tracker", Category: module.CategoryWork, Publisher: "acme",
		Versions: []storeindex.Version{{Version: "1.5.0", Source: "ghcr.io/acme/tracker", Digest: digest,
			Format: module.Format, Asks: asks.Of(next.definition)}}}, {
		Name: "suite", Title: "Suite", Category: module.CategoryCloud, Publisher: "acme",
		Versions: []storeindex.Version{{Version: "1.0.0", Source: "ghcr.io/acme/suite", Digest: digest,
			Format: module.Format, Asks: asks.Of(suite)}}}}}}
	company := running(t, was)

	var list, shelf, offer map[string]any
	ask(t, was, company, iam.AllGrants, "GET /modules", "", &list)
	ask(t, next, company, iam.AllGrants, "GET /modules/store", "", &shelf)
	ask(t, next, company, iam.AllGrants, "POST /modules/look", `{"address":"ghcr.io/acme/tracker"}`, &offer)

	held(t, "ModulesAnswer", list)
	held(t, "StoreAnswer", shelf)
	held(t, "ModuleOffer", offer)
	held(t, "ModuleRewording", first(t, offer["reworded"]))
	held(t, "ModuleAnswer", first(t, offer["stale"]))
	entry := called(t, "tracker", shelf["modules"])
	held(t, "StoreModule", entry)
	version := entry["newest"].(map[string]any)
	held(t, "StoreVersion", version)
	row := first(t, list["modules"])
	held(t, "ModuleRow", row)
	all := row["asks"].(map[string]any)
	held(t, "ModuleAsks", all)
	held(t, "ModuleAsks", version["asks"].(map[string]any))
	held(t, "ModuleSecret", first(t, all["secrets"]))
	held(t, "ModulePeople", all["people"].(map[string]any))
	held(t, "ModuleEvent", first(t, all["events"]))
	held(t, "ModuleTool", first(t, all["tools"]))
	var trip map[string]any // the tracker has none
	if sent, err := json.Marshal(asks.Trip{Name: "install", Label: "Install"}); err != nil || json.Unmarshal(sent, &trip) != nil {
		t.Fatal(err)
	}
	held(t, "ModuleTrip", trip)
	var signIn map[string]any // nor has it anybody sign in
	if sent, err := json.Marshal(asks.SignIn{Label: "Sign in", Scopes: []string{"read"}}); err != nil || json.Unmarshal(sent, &signIn) != nil {
		t.Fatal(err)
	}
	held(t, "ModuleSignIn", signIn)

	spending, err := module.Parse([]byte(moduletest.Budgets()))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(asks.Of(spending))
	if err != nil {
		t.Fatal(err)
	}
	var spends struct{ Spend map[string]any }
	if err := json.Unmarshal(encoded, &spends); err != nil {
		t.Fatal(err)
	}
	held(t, "ModuleSpend", spends.Spend)

	product := first(t, called(t, "suite", shelf["modules"])["newest"].(map[string]any)["asks"].(map[string]any)["products"])
	held(t, "ModuleProduct", product)
	held(t, "ModuleAsks", product["asks"].(map[string]any))

	oneOf(t, "ModuleCategory", module.Categories)
	oneOf(t, "ModuleAsking", asks.Askings)
	oneOf(t, "ModuleJob", asks.AllJobs)
}

// oneOf compares the words the page declares with the engine's.
func oneOf[T ~string](t *testing.T, declared string, words []T) {
	t.Helper()
	got, err := clientsource.Union(clientsource.Tree(t), declared)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, w := range words {
		want = append(want, string(w))
	}
	slices.Sort(got)
	if slices.Sort(want); !slices.Equal(got, want) {
		t.Errorf("the page has %v for %s, the engine %v", got, declared, want)
	}
}

// held compares what the page declares with one object the engine sent.
func held(t *testing.T, declared string, sent map[string]any) {
	t.Helper()
	members, err := clientsource.Interface(clientsource.Tree(t), declared)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, m := range members {
		if want = append(want, m.Name); m.Optional {
			t.Errorf("%s.%s is optional, and the engine always sends it", declared, m.Name)
		}
	}
	var got []string
	for key := range sent {
		got = append(got, key)
	}
	slices.Sort(got)
	if slices.Sort(want); !slices.Equal(got, want) {
		t.Errorf("%s declares %v, the engine sends %v", declared, want, got)
	}
}

// called is the entry of that name.
func called(t *testing.T, name string, list any) map[string]any {
	t.Helper()
	all, _ := list.([]any)
	i := slices.IndexFunc(all, func(v any) bool { return v.(map[string]any)["name"] == name })
	if i < 0 {
		t.Fatalf("the answer has no %s, so this proves nothing about it", name)
	}
	return all[i].(map[string]any)
}

func first(t *testing.T, list any) map[string]any {
	t.Helper()
	all, _ := list.([]any)
	if len(all) == 0 {
		t.Fatal("the answer has an empty list, so this proves nothing about what is in it")
	}
	return all[0].(map[string]any)
}
