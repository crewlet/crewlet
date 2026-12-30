package coordtest

import (
	"maps"
	"slices"
)

// ---- the integration reconcile status ---------------------------------- //

func (h *fleetHarness) putIntegration(kind, value string) {
	h.t.Helper()
	if wrote, err := h.f.PutIntegrationStatus(h.ctx, kind, []byte(value), h.integrationVersion(kind)); err != nil || !wrote {
		h.t.Fatalf("PutIntegrationStatus(%q): wrote %t, %v", kind, wrote, err)
	}
}

func (h *fleetHarness) recordPass(kind, status string, findings []byte) {
	h.t.Helper()
	if wrote, err := h.f.RecordIntegrationPass(h.ctx, kind, []byte(status), findings, h.integrationVersion(kind)); err != nil || !wrote {
		h.t.Fatalf("RecordIntegrationPass(%q): wrote %t, %v", kind, wrote, err)
	}
}

// integrationVersion is what a writer of kind's status has just read it as.
func (h *fleetHarness) integrationVersion(kind string) uint64 {
	h.t.Helper()
	_, version, err := h.f.IntegrationStatus(h.ctx, kind)
	if err != nil {
		h.t.Fatalf("IntegrationStatus(%q): %v", kind, err)
	}
	return version
}

func (h *fleetHarness) integrationStatus(kind string) (string, bool) {
	h.t.Helper()
	got, _, err := h.f.IntegrationStatus(h.ctx, kind)
	if err != nil {
		h.t.Fatalf("IntegrationStatus(%q): %v", kind, err)
	}
	return string(got), got != nil
}

func (h *fleetHarness) integrationFindingsOf(kind string) (string, bool) {
	h.t.Helper()
	got, found, err := h.f.IntegrationFindingsOf(h.ctx, kind)
	if err != nil {
		h.t.Fatalf("IntegrationFindingsOf(%q): %v", kind, err)
	}
	return string(got), found
}

func (h *fleetHarness) integrations() map[string][]byte {
	h.t.Helper()
	got, err := h.f.IntegrationStatuses(h.ctx)
	if err != nil {
		h.t.Fatalf("IntegrationStatuses: %v", err)
	}
	return got
}

func (h *fleetHarness) integrationNames() []string {
	h.t.Helper()
	names := slices.Collect(maps.Keys(h.integrations()))
	slices.Sort(names)
	return names
}

var integrationCases = []fleetCase{
	{name: "a recorded status reads back byte for byte", fn: func(h *fleetHarness) {
		// The value is OPAQUE to this store: internal/integration
		// marshals a phase, an actor, a sentence and a findings list into
		// it, and a backend that re-encoded on the way through would
		// hand the reader a document its producer never wrote.
		const status = `{"kind":"hub","report":{"phase":"degraded","actor":"admin"}}`
		h.putIntegration("hub", status)

		got := h.integrations()
		if string(got["hub"]) != status {
			t := h.t
			t.Fatalf("read back %q, want %q", got["hub"], status)
		}
	}},

	{name: "a surface with no status is absent rather than empty", fn: func(h *fleetHarness) {
		// The loop reads a missing key as "never reconciled, so due now".
		// A backend that answered with a zero-length value instead would
		// make that surface parse as a status whose phase is the empty
		// string, which is not a phase.
		h.putIntegration("slack", `{"kind":"slack"}`)
		if _, present := h.integrations()["hub"]; present {
			h.t.Fatal("a surface nothing recorded came back present")
		}
	}},

	{name: "every recorded surface is listed", fn: func(h *fleetHarness) {
		h.putIntegration("hub", `{}`)
		h.putIntegration("slack", `{}`)
		h.putIntegration("desk", `{}`)
		want := []string{"desk", "hub", "slack"}
		if got := h.integrationNames(); !slices.Equal(got, want) {
			h.t.Fatalf("listed %v, want %v", got, want)
		}
	}},

	{name: "a deleted status is gone and the rest survive", fn: func(h *fleetHarness) {
		h.putIntegration("hub", `{}`)
		h.putIntegration("slack", `{}`)
		if err := h.f.DeleteIntegrationStatus(h.ctx, "hub"); err != nil {
			h.t.Fatalf("DeleteIntegrationStatus: %v", err)
		}
		want := []string{"slack"}
		if got := h.integrationNames(); !slices.Equal(got, want) {
			h.t.Fatalf("listed %v, want %v", got, want)
		}
	}},

	{name: "deleting a status that is not there is the outcome asked for", fn: func(h *fleetHarness) {
		// The loop forgets every surface the company no longer declares,
		// on every tick, so this is the common path rather than an edge
		// case. Raising here would fill an operator's log with warnings
		// about work that was already done.
		if err := h.f.DeleteIntegrationStatus(h.ctx, "never-recorded"); err != nil {
			h.t.Fatalf("deleting an absent status: %v", err)
		}
	}},

	{name: "a surface name that is not a bare word survives the round trip", fn: func(h *fleetHarness) {
		// The KV backend escapes a key on the way in and unescapes it on
		// the way out, and the mapping has to be injective in both
		// directions. Nothing in integration.Kinds needs escaping today,
		// which is exactly why a backend that got this wrong would go
		// unnoticed until the first surface that did.
		const kind = "self-hosted:hub.example"
		h.putIntegration(kind, `{"kind":"hub"}`)
		if _, present := h.integrations()[kind]; !present {
			h.t.Fatalf("listed %v, want it to contain %q", h.integrationNames(), kind)
		}
	}},

	{name: "a pass's findings and status read back by key and apart", fn: func(h *fleetHarness) {
		// THE STATUS AND THE FINDINGS ARE TWO RECORDS: a hot reader lists
		// or reads statuses, and only a reader that needs them reads the
		// findings, by key or in a pass of their own.
		const status, findings = `{"report":{"phase":"degraded"}}`, `{"findings":[{"kind":"grant_short"}]}`
		h.recordPass("hub", status, []byte(findings))
		if got, found := h.integrationStatus("hub"); !found || got != status {
			h.t.Errorf("the status by key reads %q (found %t), want %q", got, found, status)
		}
		if got, found := h.integrationFindingsOf("hub"); !found || got != findings {
			h.t.Errorf("the findings by key read %q (found %t), want %q", got, found, findings)
		}
		all, err := h.f.IntegrationFindings(h.ctx)
		if err != nil || string(all["hub"]) != findings || len(all) != 1 {
			h.t.Errorf("the findings pass reads %q (%v), want hub's alone", all, err)
		}
		if got := h.integrations(); len(got) != 1 || string(got["hub"]) != status {
			h.t.Errorf("the status pass reads %q, want hub's status alone and never its findings", got)
		}
		if _, found := h.integrationStatus("slack"); found {
			h.t.Error("a surface nothing recorded reads as found by key")
		}
		if _, found := h.integrationFindingsOf("slack"); found {
			h.t.Error("findings nothing recorded read as found by key")
		}
	}},

	{name: "a pass that found nothing drops the findings and a status write keeps them", fn: func(h *fleetHarness) {
		h.recordPass("hub", `{"attempts":1}`, []byte(`{"findings":[]}`))
		h.putIntegration("hub", `{"attempts":2}`)
		if got, found := h.integrationFindingsOf("hub"); !found || got != `{"findings":[]}` {
			h.t.Errorf("a status write left the findings as %q (found %t), want them kept", got, found)
		}
		h.recordPass("hub", `{"attempts":3}`, nil)
		if got, found := h.integrationFindingsOf("hub"); found {
			h.t.Errorf("a pass that found nothing left the findings %q", got)
		}
		if got, _ := h.integrationStatus("hub"); got != `{"attempts":3}` {
			h.t.Errorf("the status reads %q, want the pass's", got)
		}
	}},

	{name: "a deleted status takes its findings with it", fn: func(h *fleetHarness) {
		h.recordPass("hub", `{}`, []byte(`{"findings":[]}`))
		h.recordPass("slack", `{}`, []byte(`{"findings":[]}`))
		if err := h.f.DeleteIntegrationStatus(h.ctx, "hub"); err != nil {
			h.t.Fatalf("DeleteIntegrationStatus: %v", err)
		}
		if _, found := h.integrationFindingsOf("hub"); found {
			h.t.Error("a deleted surface's findings are still recorded")
		}
		all, err := h.f.IntegrationFindings(h.ctx)
		if err != nil || len(all) != 1 || all["slack"] == nil {
			h.t.Errorf("the findings pass after the delete reads %q (%v), want slack's alone", all, err)
		}
	}},

	{name: "a status is written over the one read, or not at all", fn: func(h *fleetHarness) {
		// A PASS RUNS FOR MINUTES between its read and its write, and what
		// takes a status away waits for no pass: written back, the status of
		// a connection that ended would be the next one's.
		mine := []byte(`["mine"]`)
		refused := func(when string, version uint64, findings string) {
			h.t.Helper()
			before, _ := h.integrationStatus("hub")
			wrote, err := h.f.RecordIntegrationPass(h.ctx, "hub", []byte(`"mine"`), mine, version)
			if err != nil || wrote {
				h.t.Errorf("%s, a pass is recorded: %t, %v", when, wrote, err)
			}
			if wrote, err = h.f.PutIntegrationStatus(h.ctx, "hub", []byte(`"mine"`), version); err != nil || wrote {
				h.t.Errorf("%s, a status is written: %t, %v", when, wrote, err)
			}
			after, _ := h.integrationStatus("hub")
			kept, _, err := h.f.IntegrationFindingsOf(h.ctx, "hub")
			if err != nil || after != before || string(kept) != findings {
				h.t.Errorf("%s, the status went from %s to %s with the findings %s (%v), want %s", when, before, after, kept, err, findings)
			}
		}
		h.recordPass("hub", `"first"`, []byte(`["first"]`))
		read := h.integrationVersion("hub")
		h.recordPass("hub", `"second"`, []byte(`["second"]`))
		refused("over one written since", read, `["second"]`)
		refused("over one that is there, read as none", 0, `["second"]`)
		read = h.integrationVersion("hub")
		if err := h.f.DeleteIntegrationStatus(h.ctx, "hub"); err != nil {
			h.t.Fatal(err)
		}
		refused("over one taken away", read, "")
		h.recordPass("hub", `"third"`, nil)
		refused("over the one after it", read, "")
		// NOTHING READ TWICE IS NOT THE SAME NOTHING, where one was taken
		// away between.
		for _, kind := range []string{"desk", "hub"} {
			if err := h.f.DeleteIntegrationStatus(h.ctx, kind); err != nil {
				h.t.Fatal(err)
			}
		}
		read = h.integrationVersion("hub")
		if err := h.f.DeleteIntegrationStatus(h.ctx, "hub"); err != nil {
			h.t.Fatal(err)
		}
		refused("over nothing, taken away since", read, "")
		if wrote, err := h.f.PutIntegrationStatus(h.ctx, "desk", []byte(`{}`), 0); err != nil || wrote {
			h.t.Errorf("over nothing ever, taken away since, a status is written: %t, %v", wrote, err)
		}
		h.recordPass("hub", `"fourth"`, nil)
	}},

	{name: "a status the caller mutates afterwards does not change the store", fn: func(h *fleetHarness) {
		// A caller reusing its marshalling buffer is ordinary, and a
		// backend that kept the caller's slice would have the next
		// reader see whatever that buffer holds by then.
		value := []byte(`{"attempts":1}`)
		if wrote, err := h.f.PutIntegrationStatus(h.ctx, "hub", value, 0); err != nil || !wrote {
			h.t.Fatalf("PutIntegrationStatus: wrote %t, %v", wrote, err)
		}
		copy(value, []byte(`{"attempts":9}`))
		if got := string(h.integrations()["hub"]); got != `{"attempts":1}` {
			h.t.Fatalf("read back %q after the caller reused its buffer", got)
		}
	}},
}

// ---- the atlas sources' standings --------------------------------------- //

func (h *fleetHarness) putAtlasSource(kind, value string) {
	h.t.Helper()
	if err := h.f.PutAtlasSourceStatus(h.ctx, kind, []byte(value)); err != nil {
		h.t.Fatalf("PutAtlasSourceStatus(%q): %v", kind, err)
	}
}

func (h *fleetHarness) atlasSources() map[string][]byte {
	h.t.Helper()
	got, err := h.f.AtlasSourceStatuses(h.ctx)
	if err != nil {
		h.t.Fatalf("AtlasSourceStatuses: %v", err)
	}
	return got
}

func (h *fleetHarness) putAtlasMisses(kind, value string) {
	h.t.Helper()
	if err := h.f.PutAtlasSourceMisses(h.ctx, kind, []byte(value)); err != nil {
		h.t.Fatalf("PutAtlasSourceMisses(%q): %v", kind, err)
	}
}

func (h *fleetHarness) atlasMisses(kind string) (string, bool) {
	h.t.Helper()
	value, found, err := h.f.AtlasSourceMisses(h.ctx, kind)
	if err != nil {
		h.t.Fatalf("AtlasSourceMisses(%q): %v", kind, err)
	}
	return string(value), found
}

func (h *fleetHarness) atlasSourceNames() []string {
	h.t.Helper()
	names := slices.Collect(maps.Keys(h.atlasSources()))
	slices.Sort(names)
	return names
}

var atlasSourceCases = []fleetCase{
	{name: "a recorded standing reads back byte for byte", fn: func(h *fleetHarness) {
		// The value is OPAQUE to this store: internal/atlas/collect marshals
		// the last read, its digest and what it has stopped seeing into it.
		const standing = `{"kind":"acme","last_complete_at":"2026-11-12T07:00:00Z","digest":"ab12"}`
		h.putAtlasSource("acme", standing)
		if got := string(h.atlasSources()["acme"]); got != standing {
			h.t.Fatalf("read back %q, want %q", got, standing)
		}
	}},

	{name: "a source with no standing is absent rather than empty", fn: func(h *fleetHarness) {
		// The duty reads a missing key as "never read, so due now, with
		// nothing to retire"; an empty value would parse as a standing with
		// no read in it, which is not the same fact.
		h.putAtlasSource("desk", `{"kind":"desk"}`)
		if _, present := h.atlasSources()["acme"]; present {
			h.t.Fatal("a source nothing recorded came back present")
		}
	}},

	{name: "the last write wins", fn: func(h *fleetHarness) {
		// No compare-and-set: the collect duty is a fleet singleton that
		// re-claims its lease before every source it visits, so one writer
		// holds a key at a time. See [coord.AtlasSources].
		h.putAtlasSource("acme", `{"calls":1}`)
		h.putAtlasSource("acme", `{"calls":2}`)
		if got := string(h.atlasSources()["acme"]); got != `{"calls":2}` {
			h.t.Fatalf("read back %q, want the second write", got)
		}
	}},

	{name: "every recorded source is listed", fn: func(h *fleetHarness) {
		h.putAtlasSource("acme", `{}`)
		h.putAtlasSource("desk", `{}`)
		want := []string{"acme", "desk"}
		if got := h.atlasSourceNames(); !slices.Equal(got, want) {
			h.t.Fatalf("listed %v, want %v", got, want)
		}
	}},

	{name: "a deleted standing is gone and the rest survive", fn: func(h *fleetHarness) {
		h.putAtlasSource("acme", `{}`)
		h.putAtlasSource("desk", `{}`)
		if err := h.f.DeleteAtlasSourceStatus(h.ctx, "acme"); err != nil {
			h.t.Fatalf("DeleteAtlasSourceStatus: %v", err)
		}
		if got := h.atlasSourceNames(); !slices.Equal(got, []string{"desk"}) {
			h.t.Fatalf("listed %v, want desk alone", got)
		}
	}},

	{name: "deleting a standing that is not there is the outcome asked for", fn: func(h *fleetHarness) {
		// The duty forgets every source the company no longer connects, on
		// every tick, so this is the common path.
		if err := h.f.DeleteAtlasSourceStatus(h.ctx, "never-recorded"); err != nil {
			h.t.Fatalf("deleting an absent standing: %v", err)
		}
	}},

	{name: "a standing the caller mutates afterwards does not change the store", fn: func(h *fleetHarness) {
		value := []byte(`{"calls":1}`)
		if err := h.f.PutAtlasSourceStatus(h.ctx, "acme", value); err != nil {
			h.t.Fatalf("PutAtlasSourceStatus: %v", err)
		}
		copy(value, []byte(`{"calls":9}`))
		if got := string(h.atlasSources()["acme"]); got != `{"calls":1}` {
			h.t.Fatalf("read back %q after the caller reused its buffer", got)
		}
	}},

	{name: "a standing is kept apart from the integration statuses", fn: func(h *fleetHarness) {
		// The two are the same shape of record about the same vendors, and
		// a backend that kept them in one place would hand the reconcile
		// loop a row it forgets as a surface nothing declares.
		h.putAtlasSource("acme", `{"calls":1}`)
		h.putIntegration("acme", `{"phase":"ready"}`)
		if got := string(h.integrations()["acme"]); got != `{"phase":"ready"}` {
			h.t.Fatalf("the integration status reads %q", got)
		}
		if err := h.f.DeleteIntegrationStatus(h.ctx, "acme"); err != nil {
			h.t.Fatal(err)
		}
		if got := string(h.atlasSources()["acme"]); got != `{"calls":1}` {
			h.t.Fatalf("forgetting the integration status took the standing with it: %q", got)
		}
	}},

	{name: "a source's misses are read by its key and never listed beside the standings", fn: func(h *fleetHarness) {
		// The tick and every report list the standings, and a listing that
		// carried each source's misses would wait the crossing of them all.
		// Mutation: list the misses beside the standings, and desk is
		// listed.
		h.putAtlasSource("acme", `{"calls":1}`)
		h.putAtlasMisses("acme", `{"missing":[{"entries":["a"]}]}`)
		h.putAtlasMisses("desk", `{"missing":[]}`)
		if got := h.atlasSourceNames(); !slices.Equal(got, []string{"acme"}) {
			h.t.Fatalf("the standings listed %v, want acme's alone", got)
		}
		if got := string(h.atlasSources()["acme"]); got != `{"calls":1}` {
			h.t.Fatalf("the standing reads %q beside its misses", got)
		}
		if got, found := h.atlasMisses("acme"); !found || got != `{"missing":[{"entries":["a"]}]}` {
			h.t.Fatalf("the misses read back %q (%v)", got, found)
		}
		if _, found := h.atlasMisses("github"); found {
			h.t.Fatal("a source nothing recorded the misses of came back with some")
		}
	}},

	{name: "forgetting a source drops its misses with its standing", fn: func(h *fleetHarness) {
		// A source the company connects again starts its misses afresh
		// with its standing, never from an earlier connection's.
		// Mutation: purge the standing alone, and its misses survive.
		h.putAtlasSource("acme", `{}`)
		h.putAtlasMisses("acme", `{"missing":[]}`)
		h.putAtlasMisses("desk", `{"missing":[]}`)
		if err := h.f.DeleteAtlasSourceStatus(h.ctx, "acme"); err != nil {
			h.t.Fatalf("DeleteAtlasSourceStatus: %v", err)
		}
		if _, found := h.atlasMisses("acme"); found {
			h.t.Fatal("the forgotten source's misses survived it")
		}
		if _, found := h.atlasMisses("desk"); !found {
			h.t.Fatal("forgetting one source took another's misses")
		}
	}},
}

// ---- the atlas sources' refresh asks ------------------------------------ //

func (h *fleetHarness) putAtlasRefresh(kind, value string) {
	h.t.Helper()
	if err := h.f.PutAtlasSourceRefresh(h.ctx, kind, []byte(value)); err != nil {
		h.t.Fatalf("PutAtlasSourceRefresh(%q): %v", kind, err)
	}
}

func (h *fleetHarness) atlasRefreshes() map[string][]byte {
	h.t.Helper()
	got, err := h.f.AtlasSourceRefreshes(h.ctx)
	if err != nil {
		h.t.Fatalf("AtlasSourceRefreshes: %v", err)
	}
	return got
}

func (h *fleetHarness) atlasRefreshNames() []string {
	h.t.Helper()
	names := slices.Collect(maps.Keys(h.atlasRefreshes()))
	slices.Sort(names)
	return names
}

var atlasSourceRefreshCases = []fleetCase{
	{name: "a recorded ask reads back byte for byte", fn: func(h *fleetHarness) {
		const ask = `{"requested_at":"2026-01-02T03:04:05Z","by":"ada"}`
		h.putAtlasRefresh("acme", ask)
		if got := string(h.atlasRefreshes()["acme"]); got != ask {
			h.t.Fatalf("read back %q, want %q", got, ask)
		}
	}},

	{name: "a source nobody asked for is absent rather than empty", fn: func(h *fleetHarness) {
		h.putAtlasRefresh("desk", `{}`)
		if _, present := h.atlasRefreshes()["acme"]; present {
			h.t.Fatal("a source nobody asked for came back present")
		}
	}},

	{name: "the last ask wins", fn: func(h *fleetHarness) {
		h.putAtlasRefresh("acme", `{"by":"ada"}`)
		h.putAtlasRefresh("acme", `{"by":"grace"}`)
		if got := string(h.atlasRefreshes()["acme"]); got != `{"by":"grace"}` {
			h.t.Fatalf("read back %q, want the second ask", got)
		}
	}},

	{name: "a dropped ask is gone, the rest survive, and dropping it again is fine", fn: func(h *fleetHarness) {
		h.putAtlasRefresh("acme", `{}`)
		h.putAtlasRefresh("desk", `{}`)
		for range 2 {
			if err := h.f.DeleteAtlasSourceRefresh(h.ctx, "acme"); err != nil {
				h.t.Fatalf("DeleteAtlasSourceRefresh: %v", err)
			}
		}
		if got := h.atlasRefreshNames(); !slices.Equal(got, []string{"desk"}) {
			h.t.Fatalf("listed %v, want desk alone", got)
		}
	}},

	{name: "an ask the caller mutates afterwards does not change the store", fn: func(h *fleetHarness) {
		value := []byte(`{"by":"ada"}`)
		if err := h.f.PutAtlasSourceRefresh(h.ctx, "acme", value); err != nil {
			h.t.Fatalf("PutAtlasSourceRefresh: %v", err)
		}
		copy(value, []byte(`{"by":"eve"}`))
		if got := string(h.atlasRefreshes()["acme"]); got != `{"by":"ada"}` {
			h.t.Fatalf("read back %q after the caller reused its buffer", got)
		}
	}},

	{name: "an ask is kept apart from its source's standing", fn: func(h *fleetHarness) {
		// The duty replaces a standing whole on every visit: an ask stored
		// beside it would be lost to a visit in flight.
		h.putAtlasRefresh("acme", `{"by":"ada"}`)
		h.putAtlasSource("acme", `{"calls":1}`)
		if err := h.f.DeleteAtlasSourceStatus(h.ctx, "acme"); err != nil {
			h.t.Fatal(err)
		}
		if got := string(h.atlasRefreshes()["acme"]); got != `{"by":"ada"}` {
			h.t.Fatalf("forgetting the source's standing took its ask with it: %q", got)
		}
	}},
}
