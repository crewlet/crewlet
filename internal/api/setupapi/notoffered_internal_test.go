package setupapi

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A SCOPE IS JUDGED ON WHAT WAS READ, and an empty one is refused where the lane
// requires one whatever was read. Mutation: judge an unread list, and every
// entry is "outside reach" while the vendor is down.
func TestAScopeIsJudgedOnWhatWasRead(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + "integrations: {desk: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Robots}); err != nil {
		t.Fatal(err)
	}
	unread := seataccess.Options{Lane: "desk", Scoped: true,
		Levels: []seataccess.Level{{ID: "build", Name: "Build"}}}
	read := unread
	read.ScopeLive, read.Scope = true, []string{"ENG"}
	if refusal := notOffered(company, "desk", "Acme Robots", read,
		seataccess.Desired{Enabled: true, Level: "build", Scope: []string{"web"}}); refusal == nil ||
		refusal.Field != seataccess.FieldScope || !slices.Equal(refusal.Offered, read.Scope) {
		t.Fatalf("an entry outside the list that was read = %v, want it refused", refusal)
	}
	if refusal := notOffered(company, "desk", "Acme Robots", unread,
		seataccess.Desired{Enabled: true, Level: "build", Scope: []string{"web"}}); refusal != nil {
		t.Fatalf("an entry was judged against a list nobody read: %v", refusal)
	}
	// TURNING AN AGENT OFF IS HELD TO NEITHER LIST, nor is taking one of two gone entries off it.
	if refusal := notOffered(company, "desk", "Acme Robots", read,
		seataccess.Desired{Level: "gone", Scope: []string{"web"}}); refusal != nil {
		t.Errorf("an agent that is off was held to what is there now: %v", refusal)
	}
	required := unread
	required.ScopeRequired = true
	refusal := notOffered(company, "desk", "Acme Robots", required,
		seataccess.Desired{Enabled: true, Level: "build"})
	if refusal == nil || refusal.Field != seataccess.FieldScope || !strings.Contains(refusal.Detail, "can reach nothing") {
		t.Fatalf("an agent on with no scope = %v, want it refused", refusal)
	}
	for name, want := range map[string]seataccess.Desired{
		"off":           {Level: "build"},
		"with an entry": {Enabled: true, Level: "build", Scope: []string{"ENG"}},
	} {
		if refusal := notOffered(company, "desk", "Acme Robots", required, want); refusal != nil {
			t.Errorf("%s: refused: %v", name, refusal)
		}
	}
}

// A REFUSAL'S FIELDS ON THE WIRE ARE THE TYPE THE DASHBOARD'S GATE HOLDS: every
// one under its JSON name, the optional ones only when set. Mutation: rename a
// key in refusalFields, and the body no longer matches the gated type.
func TestARefusalsFieldsAreTheGatedType(t *testing.T) {
	t.Parallel()
	full := seataccess.OfferRefusal{Seat: "sre", Lane: "desk", Field: seataccess.FieldScope,
		Detail: "d", Offered: []string{"ENG"}}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	got := refusalFields(full)
	if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Fatalf("fields %v, want the type's %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	bare := refusalFields(seataccess.OfferRefusal{Seat: "sre", Lane: "desk",
		Field: seataccess.FieldLevel, Detail: "d"})
	if _, ok := bare["offered"]; ok {
		t.Error("an unset offered list was written")
	}
}
