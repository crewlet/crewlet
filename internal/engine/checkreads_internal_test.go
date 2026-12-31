package engine

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A PLAN'S CHECKS READ WHAT A WATCH'S DO: the same values and hosts, so a check
// a plan bound runs as a watch. Mutation: build a plan's reads anywhere else, and
// this fails.
func TestAPlansChecksReadWhatAWatchsDo(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	runs(t, e, "integrations:\n  desk: {settings: {url: \"https://desk.example.com\", key: \"${DESK_KEY}\", tags: [vip]}}\n",
		moduletest.Desk+queueCheck)
	e.runningConfig().PublicHosts = []string{"docs.acme-site.example"}
	plan, _, err := AssistantCheckReads(e)(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	watch, err := e.watchRunReads()(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]string{"desk": {"queue": {"vip"}}}
	if !reflect.DeepEqual(plan.Values, want) || !reflect.DeepEqual(watch.Bounds.Values, want) {
		t.Errorf("a plan binds %v and a watch %v, want the company's values %v", plan.Values, watch.Bounds.Values, want)
	}
	if !reflect.DeepEqual(plan.Hosts, watch.Bounds.Hosts) || !plan.Hosts.Holds("docs.acme-site.example") {
		t.Errorf("a plan's hosts %+v, a watch's %+v: want the same company hosts", plan.Hosts, watch.Bounds.Hosts)
	}
}
