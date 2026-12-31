package advisor_test

import (
	"encoding/json"
	"go/build"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

func company(t *testing.T, doc string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return c
}

// read is the advisor's answer about c alone, with every integration read
// and none reporting anything.
func read(c *config.Company, revision string) advisor.Answer {
	return advisor.Read(advisor.Inputs{Company: c, Revision: revision, Integrations: []integration.State{}})
}

// liveShape is a company shaped like one that ran two weeks: six agent seats and
// one person, every phase on one model, no agent holding the health grant, and
// three schedules that poll every one or two hours.
func liveShape(t *testing.T) *config.Company {
	t.Helper()
	doc, err := os.ReadFile("testdata/live-shape.company.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return company(t, string(doc))
}

// withForge is c with a code host connected, whose agents hold its permissions one by one.
func withForge(t *testing.T, c *config.Company) *config.Company {
	t.Helper()
	c.Modules = map[string]config.Module{"forge": {Source: "ghcr.io/acme/crewlet-forge", Version: "1.0.0", Digest: moduletest.Digest}}
	c.Integrations.Connections = map[string]config.Connection{"forge": {}}
	forge := strings.Replace(moduletest.Forge, "  check: {by: program}\n",
		"  access: {by: program, permissions: {contents: {label: Contents}}}\n", 1)
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: forge}); err != nil {
		t.Fatal(err)
	}
	return c
}

// owned is the findings of the classes a fix is built for, as class:subject.
func owned(a advisor.Answer) []string {
	var out []string
	for _, f := range a.Findings {
		if f.Fix.Kind != advisor.FixConfigChange {
			continue
		}
		subject := f.Subject.Seat + f.Subject.Unit
		if f.Subject.Schedule != "" {
			subject += "/" + f.Subject.Schedule
		}
		out = append(out, string(f.Class)+":"+subject)
	}
	slices.Sort(out)
	return out
}

func TestTheLiveShapeRaisesExactlyTheStaticClasses(t *testing.T) {
	t.Parallel()
	got := owned(read(liveShape(t), "r1"))
	// ONE FINDING PER CAUSE: every schedule running too often inside one
	// finding.
	want := []string{"grant.health_unheld:", "schedule.frequent:"}
	if !slices.Equal(got, want) {
		t.Errorf("findings with a change =\n  %v\nwant\n  %v", got, want)
	}
}

func TestFindingsAreListedTheMostCostlyFirst(t *testing.T) {
	t.Parallel()
	a := read(liveShape(t), "r1")
	if len(a.Findings) == 0 || a.Findings[0].Class != advisor.ClassHealthUnheld {
		t.Fatalf("first finding = %+v, want the costly health finding ahead of every note", a.Findings)
	}
	if a.Revision != "r1" {
		t.Errorf("revision = %q, want the one the findings were read at", a.Revision)
	}
}

// apply sends a change the way the dashboard does, in memory: the entity as
// the config surface reads it, Set's fields replaced, decoded back in place.
// decoded is v as JSON decodes it, the shape the dashboard reads a change in.
func decoded(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// mergeInto merges from into into as the dashboard does: nested objects key
// by key, anything else replaced.
func mergeInto(into, from map[string]any) map[string]any {
	out := maps.Clone(into)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range from {
		had, hadObject := out[k].(map[string]any)
		if next, isObject := v.(map[string]any); isObject && hadObject {
			out[k] = mergeInto(had, next)
			continue
		}
		out[k] = v
	}
	return out
}

func apply(t *testing.T, c *config.Company, ch advisor.Change) {
	t.Helper()
	replace := func(entity any) {
		raw, err := json.Marshal(entity)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		fields = mergeInto(fields, decoded(t, ch.Merge))
		for k, v := range decoded(t, ch.Set) {
			fields[k] = v
		}
		merged, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(merged, entity); err != nil {
			t.Fatalf("the change does not decode as its entity: %v", err)
		}
	}
	switch ch.Entity {
	case advisor.EntityRoles:
		for role := range c.EachRole() {
			if role.Seat().Handle() == ch.ID {
				replace(role)
				return
			}
		}
	case advisor.EntityUnits:
		var walk func(units []config.Unit) bool
		walk = func(units []config.Unit) bool {
			for i := range units {
				if units[i].ID == ch.ID {
					replace(&units[i])
					return true
				}
				if walk(units[i].Children) {
					return true
				}
			}
			return false
		}
		if walk(c.Units) {
			return
		}
	}
	t.Fatalf("change %+v names no entity", ch)
}

func TestEveryOptionOfEveryChangeClearsItsFindingAndBreaksNoRule(t *testing.T) {
	t.Parallel()
	for _, f := range read(liveShape(t), "r1").Findings {
		if f.Fix.Kind != advisor.FixConfigChange {
			continue
		}
		if len(f.Fix.Options) == 0 {
			t.Errorf("%s about %+v offers no option", f.Class, f.Subject)
		}
		for _, o := range f.Fix.Options {
			t.Run(string(f.Class)+"/"+o.Label, func(t *testing.T) {
				c := liveShape(t)
				before := len(config.Problems(c.ValidateAdmission()))
				// EVERY CHANGE THE OPTION MAKES, in its order.
				for _, ch := range o.Changes() {
					apply(t, c, ch)
				}
				if after := len(config.Problems(c.ValidateAdmission())); after > before {
					t.Errorf("the change breaks an admission rule: %v", c.ValidateAdmission())
				}
				for _, ch := range o.Changes() {
					if ch.Summary == "" {
						t.Error("a change carries no revision summary")
					}
				}
				for _, g := range read(c, "r2").Findings {
					if g.Class == f.Class && g.Subject == f.Subject {
						t.Errorf("after the change the finding is still raised: %+v", g)
					}
				}
			})
		}
	}
}

func TestEveryClassHasWordsAndAFix(t *testing.T) {
	t.Parallel()
	// THE LIVE SHAPE HOSTING CODE, its boxes in the `direct` cell by default,
	// so the one class it does not raise by itself is read too.
	doc, err := os.ReadFile("testdata/live-shape.company.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := company(t, strings.Replace(string(doc), "providers:\n",
		"providers:\n  sandbox:\n    local: {}\n    default_run_in: direct\n", 1)+"code:\n  backend: gitlet\n")
	c.Roles[0].Manages = []string{"ghost"}
	seen := map[advisor.Class]bool{}
	for _, f := range read(c, "r1").Findings {
		seen[f.Class] = true
		if f.Title == "" || f.Why == "" || f.Fix.Sentence == "" || f.Fix.Kind == "" {
			t.Errorf("%s: a finding without its words or fix: %+v", f.Class, f)
		}
		if f.Fix.Kind == advisor.FixOpenSetting && f.Fix.Setting == "" {
			t.Errorf("%s: opens no setting", f.Class)
		}
		for _, s := range []string{f.Title, f.Why, f.Fix.Sentence, f.Fix.Unchanged} {
			if strings.ContainsRune(s, '\u2014') {
				t.Errorf("%s: %q holds an em dash", f.Class, s)
			}
		}
		for _, long := range advisor.LongLines(f) {
			t.Error(long)
		}
	}
	for _, class := range config.AdvisoryClasses {
		if !seen[advisor.Class(class)] {
			t.Errorf("%s is never read into a finding", class)
		}
	}
	if !seen[advisor.ClassConfigReference] {
		t.Error("a dangling reference is not listed")
	}
}

// A FINDING FROM A WARNING IS LISTED IN ITS RULE'S WORDS, never the operator's
// sentence: the rule's title, its item, and an unclassed warning's person words.
// Mutation: list an unclassed warning over its message, or drop its item.
func TestAFindingFromAWarningIsListedInItsRulesWords(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("testdata/live-shape.company.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := company(t, string(doc)+"mcp_servers:\n  - {name: nobody, command: nobody-mcp, shared: false, access: {}}\n")
	c.Roles[0].Manages = []string{"ghost"}
	warnings := map[string]config.Warning{}
	for _, w := range c.Warnings() {
		warnings[w.Path] = w
	}
	seen := map[advisor.Class]bool{}
	for _, f := range read(c, "r1").Findings {
		// ONE FINDING PER CAUSE is in its rule's title too, its items the
		// warnings' items.
		if f.Subject.Kind == advisor.SubjectCompany && f.Path == "" {
			for _, w := range warnings {
				if advisor.Class(w.Class) == f.Class && f.Source == advisor.SourceStatic {
					seen[f.Class] = true
					if f.Title != w.Title+"." || (w.Item != "" && !strings.Contains(f.Item, w.Item)) &&
						!strings.Contains(f.Item, "more") {
						t.Errorf("%s: listed as %q (%q), want %q with its items", f.Class, f.Title, f.Item, w.Title+".")
					}
				}
			}
			continue
		}
		w, ok := warnings[f.Path]
		if !ok || f.Source != advisor.SourceStatic {
			continue
		}
		seen[f.Class] = true
		if w.Title == "" || f.Title != w.Title+"." || f.Item != w.Item {
			t.Errorf("%s at %s: listed as %q (%q), want %q (%q)", f.Class, f.Path, f.Title, f.Item,
				w.Title+".", w.Item)
		}
		unclassed := f.Class == advisor.ClassConfigAdvisory || f.Class == advisor.ClassConfigReference
		if unclassed && f.Why != w.Person {
			t.Errorf("%s at %s: why = %q, want its person words %q", f.Class, f.Path, f.Why, w.Person)
		}
	}
	for _, class := range []advisor.Class{advisor.ClassConfigAdvisory, advisor.ClassConfigReference,
		advisor.ClassScheduleFrequent, advisor.ClassHealthUnheld} {
		if !seen[class] {
			t.Errorf("%s is never listed here, so its words are not checked", class)
		}
	}
}

// FINDINGS OF ONE CLASS ABOUT DIFFERENT SUBJECTS SAY THE SAME; Subject, Item
// and Names tell them apart. Mutation: put a name, a model or a count back into
// one class's title or why.
func TestFindingsOfOneClassSayTheSameAboutEverySubject(t *testing.T) {
	t.Parallel()
	// Two schedules whose eight fires moved nothing (one of them PM's), and
	// SRE's other two frequent ones left to be said as frequent.
	fires := []advisor.ScheduleFire{{Seat: "sre", Name: "health-check", Runs: 8}, {Seat: "pm", Name: "standup", Runs: 8}}
	oom := types.ExecutorErrorOutOfMemory
	ev := advisor.Evidence{Fires: fires, Runs: []advisor.EndedRun{
		{Seat: "app", Kind: oom, MemoryBytes: 2 << 30}, {Seat: "app", Kind: oom, MemoryBytes: 2 << 30},
		{Seat: "qa", Kind: oom}, {Seat: "qa", Kind: oom}, {Seat: "qa", Kind: oom},
	}}
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: liveShape(t), Revision: "r1"}, ev)
	byClass := map[advisor.Class][]advisor.Finding{}
	for _, f := range answer.Findings {
		byClass[f.Class] = append(byClass[f.Class], f)
	}
	for _, class := range []advisor.Class{advisor.ClassScheduleUnproductive, advisor.ClassSandboxOutOfMemory} {
		found := byClass[class]
		if len(found) < 2 {
			t.Errorf("%s: %d findings, want two or more to compare", class, len(found))
			continue
		}
		subjects := map[string]bool{}
		for _, f := range found {
			subjects[f.Subject.Seat+"/"+f.Subject.Schedule+"/"+f.Item] = true
			if f.Title != found[0].Title || f.Why != found[0].Why {
				t.Errorf("%s says two things: %q / %q and %q / %q", class,
					found[0].Title, found[0].Why, f.Title, f.Why)
			}
		}
		if len(subjects) != len(found) {
			t.Errorf("%s: the findings do not name their subjects apart: %+v", class, found)
		}
	}
	// ONE FINDING PER CAUSE: the frequent schedules inside one, each named
	// with how often it runs.
	frequent := byClass[advisor.ClassScheduleFrequent]
	if len(frequent) != 1 || frequent[0].Subject.Kind != advisor.SubjectCompany {
		t.Fatalf("frequent schedules = %+v, want one finding about the company", frequent)
	}
	for _, item := range strings.Split(frequent[0].Item, "; ") {
		if !strings.HasSuffix(item, " a day)") {
			t.Errorf("a frequent schedule's item is %q, want its name and how often it runs", item)
		}
	}
}

func TestAHealthChangeIsOfferedForEveryAgentAndNoPerson(t *testing.T) {
	t.Parallel()
	for _, f := range read(liveShape(t), "r1").Findings {
		if f.Class != advisor.ClassHealthUnheld {
			continue
		}
		var ids []string
		for _, o := range f.Fix.Options {
			ids = append(ids, o.Change.ID)
		}
		if want := []string{"pm", "designer", "app", "backend", "qa", "sre"}; !slices.Equal(ids, want) {
			t.Errorf("options = %v, want every agent in the chart's order, %v", ids, want)
		}
		if f.Subject.Kind != advisor.SubjectCompany {
			t.Errorf("subject = %+v, want the company: no one seat is at fault", f.Subject)
		}
		return
	}
	t.Fatal("no health finding")
}

func TestAUnitsScheduleIsChangedOnItsUnit(t *testing.T) {
	t.Parallel()
	c := company(t, "name: Acme\nunits:\n  - name: Ops\n    id: ops\n    children:\n      - name: Night\n"+
		"        id: night\n        roles:\n          - name: SRE\n            health_tools: true\n"+
		"        schedules:\n          - name: poll\n            cron: \"0 * * * 1-5\"\n            task: Look.\n")
	for _, f := range read(c, "r1").Findings {
		if f.Class != advisor.ClassScheduleFrequent {
			continue
		}
		if f.Subject.Kind != advisor.SubjectCompany || !strings.Contains(f.Item, "poll") {
			t.Fatalf("finding = %+v, want one about the company naming the child unit's schedule", f)
		}
		daily := f.Fix.Options[0].Change
		if daily.Entity != advisor.EntityUnits || daily.ID != "night" {
			t.Errorf("change = %+v, want a write of the child unit", daily)
		}
		raw, _ := json.Marshal(daily.Set["schedules"])
		if !strings.Contains(string(raw), `"cron":"0 9 * * 1-5"`) {
			t.Errorf("daily change = %s, want the same weekdays at 09:00", raw)
		}
		return
	}
	t.Fatal("no schedule finding")
}

func TestTheChangeEntitiesAreTheConfigSurfacesOwn(t *testing.T) {
	t.Parallel()
	if advisor.EntityRoles != configapi.EntityRoles || advisor.EntityUnits != configapi.EntityUnits {
		t.Errorf("entities %q and %q, want the config surface's %q and %q",
			advisor.EntityRoles, advisor.EntityUnits, configapi.EntityRoles, configapi.EntityUnits)
	}
}

// THE ADVISOR WRITES NOTHING. A fix is data an administrator sends; a
// package that could reach a store, the coordination store, a state log or
// the config surface's writes could apply one itself.
func TestTheAdvisorImportsNoWritePath(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		for _, banned := range []string{"internal/api", "internal/store", "internal/statelog",
			"internal/coord", "internal/queue", "net/http"} {
			if strings.Contains(imp, banned) {
				t.Errorf("internal/advisor imports %s: a finding's fix is sent by a person, never by this package", imp)
			}
		}
	}
}

// A SCHEDULE WHOSE FIRES RARELY MOVE WORK IS THE OWNER'S COST, with
// schedule.frequent's fix; a frequent schedule counts what its fires did, and
// one that is also unproductive is said once, as the cost. An unread source
// adds nothing.
func TestAScheduleWhoseFiresRarelyMoveWorkIsTheOwnersCost(t *testing.T) {
	t.Parallel()
	c := liveShape(t)
	fires := func(name string, n, moved int) advisor.ScheduleFire {
		return advisor.ScheduleFire{Seat: "sre", Name: name, Runs: n, Moved: moved}
	}
	ev := advisor.Evidence{Fires: []advisor.ScheduleFire{fires("health-check", 12, 1), fires("post-release", 8, 2)}}
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: c, Revision: "r1"}, ev)
	of := func(class advisor.Class, schedule string) *advisor.Finding {
		for i, f := range answer.Findings {
			if f.Class == class && f.Subject.Seat == "sre" && f.Subject.Schedule == schedule {
				return &answer.Findings[i]
			}
		}
		return nil
	}
	cost := of(advisor.ClassScheduleUnproductive, "health-check")
	if cost == nil || cost.Severity != advisor.SeverityCosts || cost.Actor != advisor.ActorOwner ||
		cost.Item != "health-check (changed something once in 12 runs)" ||
		!slices.Equal(cost.Evidence, []advisor.Fact{{Key: "fires", Value: 12}, {Key: "moved", Value: 1}}) ||
		cost.Fix.Kind != advisor.FixConfigChange || len(cost.Fix.Options) != 2 {
		t.Errorf("the health check's cost = %+v, want the owner's, its fires counted, with the frequent fix", cost)
	}
	if f := grouped(answer, advisor.ClassScheduleFrequent, "health-check"); f != nil {
		t.Error("an unproductive schedule was said twice, as frequent too")
	}
	if of(advisor.ClassScheduleUnproductive, "post-release") != nil {
		t.Error("a schedule a quarter of whose fires moved work was called unproductive")
	}
	// THE WEEK'S TALLY IS EVIDENCE, never words: every frequent schedule's
	// finding says the same.
	tally := func(f *advisor.Finding) bool {
		return slices.ContainsFunc(f.Evidence, func(e advisor.Fact) bool { return e.Key == "fires" })
	}
	frequent := grouped(answer, advisor.ClassScheduleFrequent, "post-release")
	if frequent == nil || !slices.Contains(frequent.Evidence, advisor.Fact{Key: "fires", Value: 8}) ||
		!slices.Contains(frequent.Evidence, advisor.Fact{Key: "moved", Value: 2}) {
		t.Errorf("post-release's frequent note = %+v, want what its fires did as evidence", frequent)
	}
	// An agent that writes code, work or pages at a vendor does work the
	// engine keeps no per-turn record of, so its schedules are not judged; one
	// that only reads there is.
	for access, judged := range map[config.PermissionLevel]bool{config.PermissionWrite: false, config.PermissionRead: true} {
		vendor := withForge(t, liveShape(t))
		for role := range vendor.EachRole() {
			if role.Seat().Handle() == "sre" {
				role.Integrations.Connections = map[string]config.RoleConnection{"forge": {
					Permissions: map[string]config.PermissionLevel{"contents": access}}}
			}
		}
		answer = advisor.ReadWithEvidence(advisor.Inputs{Company: vendor, Revision: "r1"}, ev)
		if got := of(advisor.ClassScheduleUnproductive, "health-check") != nil; got != judged {
			t.Errorf("with the code host at %s, the health check judged = %v, want %v", access, got, judged)
		}
		if f := grouped(answer, advisor.ClassScheduleFrequent, "post-release"); f == nil || tally(f) != judged {
			t.Errorf("with the code host at %s, post-release's frequent note = %+v, want its fires counted only if judged", access, f)
		}
	}
	// SO DOES ONE THAT KEEPS WORK OR PAGES AT AN APP, which may hold it to no
	// permission; one that has only an app's tools is judged.
	for _, app := range []struct {
		name, file string
		judged     bool
	}{{"tracker", moduletest.Backlog(), false}, {"wiki", moduletest.Shelf, false}, {"desk", moduletest.Desk, true}} {
		vendor := liveShape(t)
		vendor.Modules = map[string]config.Module{"desk": {Source: "ghcr.io/acme/crewlet-desk", Version: "1.0.0", Digest: moduletest.Digest}}
		vendor.Integrations.Connections = map[string]config.Connection{"desk": {}}
		if err := vendor.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: app.file}); err != nil {
			t.Fatal(err)
		}
		for role := range vendor.EachRole() {
			if role.Seat().Handle() == "sre" {
				role.Integrations.Connections = map[string]config.RoleConnection{"desk": {}}
			}
		}
		answer = advisor.ReadWithEvidence(advisor.Inputs{Company: vendor, Revision: "r1"}, ev)
		if got := of(advisor.ClassScheduleUnproductive, "health-check") != nil; got != app.judged {
			t.Errorf("on at a %s, the health check judged = %v, want %v", app.name, got, app.judged)
		}
	}
	ev.FiresUnread = true
	unread := advisor.ReadWithEvidence(advisor.Inputs{Company: c, Revision: "r1"}, ev)
	for i, f := range unread.Findings {
		if f.Class == advisor.ClassScheduleUnproductive || tally(&unread.Findings[i]) {
			t.Errorf("an unread source raised %+v", f)
		}
	}
	if !slices.Contains(unread.Unread, advisor.UnreadFires) {
		t.Errorf("unread = %v, want the fires named", unread.Unread)
	}
}

// grouped is the one finding of class about the company whose items name
// schedule, nil where there is none.
func grouped(a advisor.Answer, class advisor.Class, schedule string) *advisor.Finding {
	for i, f := range a.Findings {
		if f.Class == class && f.Subject.Kind == advisor.SubjectCompany && strings.Contains(f.Item, schedule+" (") {
			return &a.Findings[i]
		}
	}
	return nil
}
