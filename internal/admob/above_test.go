package admob_test

import (
	"context"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
)

// A METHOD ABOVE THE SEAT'S LEVEL SAYS WHAT IT NEEDS: an ad unit created
// through the read tool by a seat at read is refused naming its class, the
// level that makes it and how the seat is raised, with the comment tool only
// where the seat is offered it, and never the operate tool it is not; one no
// catalog lists says no level reaches it.
//
// Mutation: answer every method outside a tool's list alike, and the ad unit
// reads as a method that exists nowhere; drop the call's offer on the way to
// the catalog, and the seat offered the comment tool is not told of it.
func TestAMethodAboveTheSeatsLevelSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "read")
	args := func(id string) map[string]any {
		return map[string]any{"operation": id, "path": map[string]any{"accountsId": mine}}
	}
	call := h.call("admob_read", args("admob.accounts.adUnits.create"))
	call.Offered = []string{"comment_on_work_item"}
	_, err := h.p.Run(context.Background(), call)
	if !refusedAs(err, growth.RefusedForbidden) {
		t.Fatalf("an ad unit created through the read tool answered %v, want it forbidden", err)
	}
	for _, want := range []string{"is operate-class", "An agent at Manage (operate) makes it",
		"at View (read)", "raise it to Manage", "in words with comment_on_work_item"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the ad unit answered %q, want it to say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "admob_operate") {
		t.Errorf("a seat at read is told of the operate tool it is not offered: %v", err)
	}
	call.Offered = nil
	if _, err = h.p.Run(context.Background(), call); !refusedAs(err, growth.RefusedForbidden) ||
		strings.Contains(err.Error(), "comment_on_work_item") || !strings.Contains(err.Error(), "raise it to Manage, in words:") {
		t.Errorf("a seat offered no comment tool answered %v, want the way up in words and no such tool", err)
	}
	_, err = h.p.Run(context.Background(), h.call("admob_read", args("admob.accounts.noSuchMethod")))
	if !refusedAs(err, growth.RefusedNotFound) || !strings.Contains(err.Error(), "at any level") {
		t.Errorf("a method no catalog lists answered %v", err)
	}
	if n := len(h.calls()); n != 0 {
		t.Errorf("a refused call reached Google %d times", n)
	}
}

// EACH CLASS TOOL SAYS WHAT LIES ABOVE IT, from the catalog: the read tool
// names the operate and admin tools, to a seat offered them, with what they
// change and their levels.
//
// Mutation: drop a class from Above, and the read tool names no admin tool.
func TestEachClassToolSaysWhatLiesAboveIt(t *testing.T) {
	t.Parallel()
	read := newHarness(t, "read").p.Catalog().Above("admob_read", []string{"admob_operate", "admob_admin"})
	for _, want := range []string{"admob_operate (operate: apps, ad units", "at Manage (operate)",
		"admob_admin (admin: ", "at Administer", "administrator's approval"} {
		if !strings.Contains(read, want) {
			t.Errorf("the read tool says %q of what lies above it, want %q", read, want)
		}
	}
}
