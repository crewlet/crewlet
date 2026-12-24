package appstoreconnect_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/growth"
)

// A CALL WITHOUT A BODY SENDS NONE: neither a read nor a delete that Apple's
// document gives no body carries one, not even a JSON null.
//
// Mutation: send a nil body as JSON, and this fails.
func TestACallWithoutABodySendsNone(t *testing.T) {
	t.Parallel()
	s := &store{}
	p, _ := product(t, s, "administer", true)
	if _, err := p.Run(t.Context(), growth.Call{ID: "r1", Handle: "growth", Tool: appstoreconnect.ToolRead,
		Args: object{"operation": "users_getCollection"}}); err != nil {
		t.Fatal(err)
	}
	remove := growth.Call{ID: "a1", Handle: "growth", Tool: appstoreconnect.ToolAdmin, Args: object{
		"operation": "users_deleteInstance", "path": object{"id": "U1"}, "reason": "left the team"}}
	hold, err := p.Prepare(t.Context(), remove)
	if err != nil {
		t.Fatal(err)
	}
	remove.HeldCall, remove.Approver = "h1", "founder"
	if _, err := p.Apply(t.Context(), remove, hold.Binding); err != nil || len(s.writes) != 1 {
		t.Fatalf("the approved delete answered %v and wrote %v", err, s.writes)
	}
	if len(s.bodies) != 0 {
		t.Errorf("requests without a body sent %q", s.bodies)
	}
}

// EVERY DELETE UNDER A RELATIONSHIP LISTS WHAT IT REMOVES, and no other
// operation does: the table generated from Apple's document names just the
// deletes on such a path.
//
// Mutation: drop a row of the table, or add one for another operation, and this
// fails.
func TestEveryDeleteUnderARelationshipListsWhatItRemoves(t *testing.T) {
	t.Parallel()
	lists := 0
	for _, op := range appstoreconnect.Catalog().Operations {
		typ := appstoreconnect.Removes(op.ID)
		if under := op.Method == "DELETE" && strings.Contains(op.Path, "/relationships/"); under != (typ != "") {
			t.Errorf("%s (%s %s) lists %q to remove, want a type: %t", op.ID, op.Method, op.Path, typ, under)
		}
		if typ != "" {
			lists++
		}
	}
	if lists == 0 {
		t.Error("no operation lists what it removes")
	}
}

// groupRemoval asks to take testers off app 111's beta group G1.
func groupRemoval(body any) growth.Call {
	args := object{"operation": "betaGroups_betaTesters_deleteToManyRelationship", "path": object{"id": "G1"},
		"reason": "they left the beta"}
	if body != nil {
		args["body"] = body
	}
	return growth.Call{ID: "d1", Handle: "growth", Tool: appstoreconnect.ToolPublish, Args: args}
}

// testers is a list of that many beta testers, T1, T2 and on.
func testers(n int) object {
	var list []any
	for i := range n {
		list = append(list, named("betaTesters", fmt.Sprintf("T%d", i+1)))
	}
	return object{"data": list}
}

// A DELETE SENDS THE LIST OF WHAT IT REMOVES, as it was asked and allowed; one
// asked with another list than was allowed sends nothing.
//
// Mutation: leave the list out of the request, or out of what the approval
// binds, and this fails.
func TestADeleteSendsTheListItRemoves(t *testing.T) {
	t.Parallel()
	s := &store{}
	p, _ := product(t, s, "operate", true)
	hold, err := p.Prepare(t.Context(), groupRemoval(testers(2)))
	if err != nil {
		t.Fatal(err)
	}
	other := groupRemoval(testers(3))
	other.HeldCall, other.Approver = "h1", "founder"
	if _, err := p.Apply(t.Context(), other, hold.Binding); !errors.Is(err, growth.ErrMoved) || len(s.bodies) != 0 {
		t.Errorf("a longer list than was allowed answered %v and sent %q, want it asked again", err, s.bodies)
	}
	allowed := groupRemoval(testers(2))
	allowed.HeldCall, allowed.Approver = "h2", "founder"
	_, err = p.Apply(t.Context(), allowed, hold.Binding)
	want := `DELETE /v1/betaGroups/G1/relationships/betaTesters ` +
		`{"data":[{"id":"T1","type":"betaTesters"},{"id":"T2","type":"betaTesters"}]}`
	if err != nil || !slices.Equal(s.bodies, []string{want}) {
		t.Errorf("the allowed delete answered %v and sent %q, want %q", err, s.bodies, want)
	}
}

// A DELETE WITH NO LIST TO SEND IS REFUSED BEFORE A REQUEST IS MADE, naming the
// field, and so is a list that says anything but which resources of its type go:
// what the approval shows is then all that is sent. A delete that takes no list
// is refused one.
//
// Mutation: send a delete without its list, pass one empty list, member or ID
// below, or drop a body the operation takes none of, and this fails.
func TestADeleteWithoutItsListIsRefused(t *testing.T) {
	t.Parallel()
	list := func(items ...any) object { return object{"data": items} }
	tester := named("betaTesters", "T1")
	for name, c := range map[string]struct {
		body any
		at   string
	}{
		"no body":               {nil, "`body.data`"},
		"an empty body":         {object{}, "`body.data`"},
		"a body that is a text": {"T1", "`body.data`"},
		"null":                  {object{"data": nil}, "`body.data`"},
		"an empty list":         {list([]any{}...), "`body.data`"},
		"one resource":          {object{"data": tester}, "`body.data`"},
		"more beside the list":  {object{"data": []any{tester}, "included": []any{named("betaTesters", "T2")}}, "`body.data`"},
		"another type":          {list(tester, named("users", "U1")), "`body.data[1]`"},
		"no type":               {list(object{"id": "T1"}), "`body.data[0]`"},
		"no ID":                 {list(object{"type": "betaTesters"}), "`body.data[0]`"},
		"an empty ID":           {list(named("betaTesters", "")), "`body.data[0]`"},
		"a number for an ID":    {list(object{"type": "betaTesters", "id": 1.0}), "`body.data[0]`"},
		"a local ID":            {list(named("betaTesters", "${new}")), "`body.data[0]`"},
		"an ID alone":           {list("T1"), "`body.data[0]`"},
		"more in a resource": {list(object{"type": "betaTesters", "id": "T1", "attributes": object{"email": "a"}}),
			"`body.data[0]`"},
	} {
		s := &store{}
		p, _ := product(t, s, "operate", true)
		_, err := p.Prepare(t.Context(), groupRemoval(c.body))
		if refusal(err) != growth.RefusedInvalid || !strings.Contains(err.Error(), c.at) || len(s.kids) != 0 {
			t.Errorf("a delete with %s = %v after the requests %v, want it refused at %s before any", name, err, s.kids, c.at)
		}
	}
	for name, c := range map[string]struct {
		body any
		want growth.RefusalKind
	}{"a list": {testers(1), growth.RefusedInvalid}, "a text": {"T1", growth.RefusedInvalid}, "an empty body": {object{}, ""}} {
		p, _ := product(t, &store{}, "administer", true)
		_, err := p.Prepare(t.Context(), growth.Call{ID: "a1", Handle: "growth", Tool: appstoreconnect.ToolAdmin, Args: object{
			"operation": "users_deleteInstance", "path": object{"id": "U1"}, "body": c.body, "reason": "left the team"}})
		if refusal(err) != c.want || (err != nil) != (c.want != "") {
			t.Errorf("a delete that takes no list, given %s = %v, want refusal %q", name, err, c.want)
		}
	}
}

// WHAT A DELETE REMOVES IS HELD TO THE AGENT'S APPS, each resource on its list,
// and the refusal names the one it stops at: another app's, one Apple doesn't
// find, an app itself, and the team's own where the agent has no access to it.
//
// Mutation: place the path's resource alone, or the first of the list, and this
// fails.
func TestWhatADeleteRemovesIsHeldToTheAgentsApps(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		operation, id string
		tool          string
		team          bool
		list          []any
		at            string
	}{
		"its own group":       {"betaTesters_betaGroups_deleteToManyRelationship", "T1", "", true, []any{named("betaGroups", "G1")}, ""},
		"another app's group": {"betaTesters_betaGroups_deleteToManyRelationship", "T1", "", true, []any{named("betaGroups", "G1"), named("betaGroups", "G2")}, "data[1]"},
		"a group Apple doesn't find": {"betaTesters_betaGroups_deleteToManyRelationship", "T1", "", true,
			[]any{named("betaGroups", "G1"), named("betaGroups", "G9")}, "data[1]"},
		"another app": {"users_visibleApps_deleteToManyRelationship", "U1", appstoreconnect.ToolAdmin, true,
			[]any{named("apps", "111"), named("apps", "222")}, "data[1]"},
		"the team's testers": {"betaGroups_betaTesters_deleteToManyRelationship", "G1", "", false, []any{named("betaTesters", "T1")}, "data[0]"},
	} {
		s := &store{answers: map[string]string{"/v1/betaTesters/T1": `{"data": {"type": "betaTesters", "id": "T1"}}`}}
		tool, level := appstoreconnect.ToolPublish, "operate"
		if c.tool != "" {
			tool, level = c.tool, "administer"
		}
		p, _ := product(t, s, level, c.team)
		err := prepareWith(t, p, tool, c.operation, c.id, object{"data": c.list})
		switch {
		case c.at == "" && err != nil:
			t.Errorf("removing %s = %v, want it asked", name, err)
		case c.at != "" && (refusal(err) != growth.RefusedForbidden || !strings.Contains(err.Error(), "`body."+c.at+"`") ||
			!strings.HasSuffix(err.Error(), "No call was made.")):
			t.Errorf("removing %s = %v, want it refused at %s", name, err, c.at)
		}
	}
}

// AN APPROVAL SHOWS WHAT A DELETE REMOVES: how many of what in its question and
// on the card's title, each by its ID, an app by its name too. The card shows
// every one; the question's text shows twenty and counts the rest.
//
// Mutation: show the operation alone, cut the card's list, or drop the count,
// and this fails.
func TestAnApprovalShowsWhatADeleteRemoves(t *testing.T) {
	t.Parallel()
	p, _ := product(t, &store{}, "operate", true)
	ask := groupRemoval(testers(30))
	hold, err := p.Prepare(t.Context(), ask)
	if err != nil {
		t.Fatal(err)
	}
	if want := "May growth remove 30 betaTesters from BetaGroups on app 111?"; hold.Question != want {
		t.Errorf("the question is %q, want %q", hold.Question, want)
	}
	if !strings.Contains(hold.Context, "- T20\n- and 10 more") || strings.Contains(hold.Context, "T21") {
		t.Errorf("the question's text is %q, want T1 to T20 and 10 more", hold.Context)
	}
	card, err := p.Card(t.Context(), ask, hold.Binding)
	if err != nil || len(card.Acts) != 1 || len(card.Acts[0].Changes) != 1 {
		t.Fatalf("the card is %+v (%v), want one act removing one list", card, err)
	}
	all := make([]string, 30)
	for i := range all {
		all[i] = fmt.Sprintf("T%d", i+1)
	}
	act := card.Acts[0]
	if act.Summary != "remove 30 betaTesters from BetaGroups" || act.Changes[0].Label != "betaTesters" ||
		act.Changes[0].Before != strings.Join(all, ", ") || act.Changes[0].After != "" {
		t.Errorf("the card shows %+v, want all 30 testers removed", act)
	}
	admin, _ := product(t, &store{}, "administer", true)
	hold, err = admin.Prepare(t.Context(), growth.Call{ID: "a1", Handle: "growth", Tool: appstoreconnect.ToolAdmin,
		Args: object{"operation": "users_visibleApps_deleteToManyRelationship", "path": object{"id": "U1"},
			"body": object{"data": []any{named("apps", "111")}}, "reason": "moved to another app"}})
	if err != nil || !strings.Contains(hold.Context, `- Notes \(111\)`) {
		t.Errorf("removing an app = %q (%v), want it shown by its name and ID", hold.Context, err)
	}
}
