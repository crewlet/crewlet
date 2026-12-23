package appstoreconnect_test

import (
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
