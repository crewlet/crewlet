package googleanalytics_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
)

// A METHOD ABOVE THE SEAT'S LEVEL SAYS WHAT IT NEEDS: data retention named on
// the operate tool by a seat at operate is refused with its class, the tool
// and level that make it, the approval it waits for and how the seat is
// raised, with the comment tool where the seat is offered it, never in the
// words of a method that exists nowhere; a seat that holds the level is
// pointed at its tool.
//
// Mutation: answer every method outside a tool's list alike, and the
// retention change reads as one no level reaches; drop the call's offer on
// the way to the catalog, and the comment tool goes unnamed.
func TestAMethodAboveTheSeatsLevelSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	const retention = "analyticsadmin.properties.updateDataRetentionSettings"
	args := func(id string) map[string]any {
		return map[string]any{"operation": id, "path": map[string]any{"propertiesId": "111"},
			"query": map[string]any{"updateMask": "eventDataRetention"},
			"body":  map[string]any{"eventDataRetention": "FOURTEEN_MONTHS"}}
	}
	said := func(err error, kind growth.RefusalKind) string {
		t.Helper()
		var r *growth.Refusal
		if !errors.As(err, &r) || r.Kind != kind {
			t.Fatalf("answered %v, want a %s refusal", err, kind)
		}
		return r.Said
	}
	w := newWorld(t, "operate")
	w.offered = []string{"comment_on_work_item"}
	_, err := w.call(t, "google_analytics_operate", args(retention))
	above := said(err, growth.RefusedForbidden)
	for _, want := range []string{retention + " is admin-class", "An agent at Administer makes it",
		"administrator's approval", "at Manage (operate)", "comment_on_work_item", "Settings, Integrations"} {
		if !strings.Contains(above, want) {
			t.Errorf("the retention change answered %q, want it to say %q", above, want)
		}
	}
	if strings.Contains(above, "google_analytics_admin") {
		t.Errorf("a seat at operate is told of the admin tool it is not offered: %q", above)
	}
	_, err = w.call(t, "google_analytics_operate", args("analyticsadmin.properties.noSuchMethod"))
	if none := said(err, growth.RefusedNotFound); !strings.Contains(none, "at any level") ||
		strings.Contains(none, "Administer") {
		t.Errorf("a method no catalog lists answered %q", none)
	}
	admin := newWorld(t, "administer")
	admin.offered = []string{"google_analytics_admin"}
	_, err = admin.call(t, "google_analytics_operate", args(retention))
	if wrong := said(err, growth.RefusedInvalid); !strings.Contains(wrong, "Call google_analytics_admin instead") ||
		strings.Contains(wrong, "raise") {
		t.Errorf("an administering seat on the wrong tool answered %q", wrong)
	}
	if w.f.writes+admin.f.writes != 0 {
		t.Errorf("a refused call reached Google %d times", w.f.writes+admin.f.writes)
	}
}

// EACH CLASS TOOL SAYS WHAT LIES ABOVE IT: the operate tool says what the admin
// class's methods change (data retention among them), its level and its
// approval, naming the admin tool to a seat offered it and the level to any
// other; the read tool says both. Marking a key event, whose undoing is
// admin-class, names the admin tool or its level the same way; the top tool
// and a curated tool with nothing past it say nothing.
//
// Mutation: drop a tool's Covers, or skip a class, and a seat at operate reads
// no word of data retention; name a tool whatever the offer, and a seat below
// it is told of it; leave a curated tool's Then unsaid, and the key event's
// undoing names no maker.
func TestEachClassToolSaysWhatLiesAboveIt(t *testing.T) {
	t.Parallel()
	c := newWorld(t, "operate").p.Catalog()
	all := []string{"google_analytics_read", "google_analytics_operate", "google_analytics_admin"}
	for _, tc := range []struct {
		tool    string
		offered []string
		want    []string
	}{
		{"google_analytics_operate", all, []string{"google_analytics_admin (admin: ", "data retention",
			"at Administer", "administrator's approval"}},
		{"google_analytics_operate", nil, []string{"an agent at Administer makes admin-class ones (",
			"data retention", "administrator's approval"}},
		{"google_analytics_read", all, []string{"google_analytics_operate (operate: ", "at Manage (operate)",
			"google_analytics_admin"}},
		{"google_analytics_read", nil, []string{"an agent at Manage (operate) makes operate-class ones (",
			"an agent at Administer makes admin-class ones ("}},
		{"google_analytics_mark_key_event", all, []string{"google_analytics_admin makes it."}},
		{"google_analytics_mark_key_event", nil, []string{"An agent at Administer makes it."}},
	} {
		above := c.Above(tc.tool, tc.offered)
		for _, want := range tc.want {
			if !strings.Contains(above, want) {
				t.Errorf("%s, offered %v, says %q of what lies above it, want %q", tc.tool, tc.offered, above, want)
			}
		}
		if tc.offered == nil && strings.Contains(above, "google_analytics_") {
			t.Errorf("%s names a tool to a reader offered none: %q", tc.tool, above)
		}
	}
	for _, tool := range []string{"google_analytics_admin", "google_analytics_run_report"} {
		if got := c.Above(tool, all); got != "" {
			t.Errorf("%s says %q of what lies above it, want nothing", tool, got)
		}
	}
}
