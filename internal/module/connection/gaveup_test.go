package connection_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// unreadableEdge is a memory that nothing can be read from.
type unreadableEdge struct{ *coordmemory.Fleet }

func (unreadableEdge) EdgeServing(context.Context) (coord.EdgeRecord, error) {
	return coord.EdgeRecord{}, errors.New("broker unreachable")
}

// AN ADDRESS THAT HEARD NOTHING SINCE NO NODE WAS THERE FOR AS LONG AS ITS APP BEARS IS TOLD,
// the company's and the agents' each by themselves, and nobody's whom the app has no events
// for: an agent that is off, or that can't sign in.
func TestWhoseEventsAnAppMayHaveStopped(t *testing.T) {
	t.Parallel()
	const missed = "  missed: {by: program, horizon: 72h}\n"
	giving := strings.Replace(moduletest.Apps(), missed, "  gives_up: {after: 5h, remedy: Open the robot and switch its webhook on.}\n", 1)
	left := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	now := left
	edge := coordmemory.NewFleet()
	edge.Clock = func() time.Time { return now }
	serve := func(at time.Time) {
		t.Helper()
		now = at
		if err := redeliver.Beat(t.Context(), edge); err != nil {
			t.Fatal(err)
		}
	}
	told := func(definition, roles string, held variables) (out []integration.Finding) {
		t.Helper()
		out, err := connected(t, definition, roles).GaveUp(t.Context(), held.read, edge)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	serve(left)
	serve(left.Add(4 * time.Hour))
	if got := told(giving, adaAndBob, everyHook); got != nil {
		t.Errorf("four hours away, and the app bears five: %+v", got)
	}
	back := now.Add(6 * time.Hour)
	serve(back)

	const detail = "No node took webhooks from 2026-03-14T04:00:00Z to 2026-03-14T10:00:00Z, and Acme Robots sent none"
	company := integration.Finding{Kind: integration.FindingDeliveriesMissed, Subject: "integrations.desk",
		Title: "Acme Robots may have stopped sending events", Detail: detail + " since. It stops sending them once they fail for that long",
		Remedy: "Open the robot and switch its webhook on"}
	agents := func(count string, who ...string) integration.Finding {
		f := company
		f.Subject, f.Subjects, f.Detail = "", who, strings.Replace(f.Detail, "none since", "none to "+count+" since", 1)
		return f
	}
	if got, want := told(giving, adaAndBob, everyHook), []integration.Finding{company, agents("2 agents", "ada", "bob")}; !integration.SameAll(got, want) {
		t.Errorf("with nothing since it says\n%+v, want\n%+v", got, want)
	}
	if got := told(moduletest.Apps(), adaAndBob, everyHook); got != nil {
		t.Errorf("an app that never gives up is told of: %+v", got)
	}
	accountless := maps.Clone(everyHook)
	delete(accountless, "MODULE_DESK__TOKEN__ADA")
	if got, want := told(giving, adaAndBob, accountless), []integration.Finding{company, agents("1 agent", "bob")}; !integration.SameAll(got, want) {
		t.Errorf("with no account of ada's it says\n%+v, want\n%+v", got, want)
	}
	off := strings.Replace(adaAndBob, "{name: Bob, integrations: {desk: {enabled: true}}}", "{name: Bob, integrations: {desk: {enabled: false}}}", 1)
	now = back.Add(time.Minute)
	if err := edge.RememberDelivery(t.Context(), redeliver.AppKey("desk", "")); err != nil {
		t.Fatal(err)
	}
	if got, want := told(giving, off, everyHook), []integration.Finding{agents("1 agent", "ada")}; !integration.SameAll(got, want) {
		t.Errorf("with one for the company since, and bob off, it says\n%+v, want\n%+v", got, want)
	}
	if err := edge.RememberDelivery(t.Context(), redeliver.AppKey("desk", "ada")); err != nil {
		t.Fatal(err)
	}
	if got := told(giving, off, everyHook); got != nil {
		t.Errorf("with one for each since it says %+v", got)
	}
	if got, err := connected(t, giving, adaAndBob).GaveUp(t.Context(), everyHook.read, unreadableEdge{edge}); err == nil || got != nil {
		t.Errorf("from a memory that can't be read it says %+v, %v", got, err)
	}
}
