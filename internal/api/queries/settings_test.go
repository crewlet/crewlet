package queries_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// askSettings is `settings` as a caller holding grants reads it.
func askSettings(t *testing.T, c *config.Company, grants ...iam.Grant) (queries.SettingsAnswer, error) {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, c)})
	got, err := r.Answer(asGrants(t, "", grants...), "settings", nil)
	if err != nil {
		return queries.SettingsAnswer{}, err
	}
	return got.(queries.SettingsAnswer), nil
}

// settingsOf is the rows of the company doc parses to, by key.
func settingsOf(t *testing.T, doc string) map[string]queries.SettingRow {
	t.Helper()
	c, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse:\n%s\n%v", doc, err)
	}
	got, err := askSettings(t, c, iam.GrantAdmin)
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	out := map[string]queries.SettingRow{}
	for _, row := range got.Settings {
		out[row.Key] = row
	}
	return out
}

// hosted is a company Gitlet hosts code for, which every code setting needs.
const hosted = "name: Acme\ncode:\n  backend: gitlet\n"

// EVERY ROW'S KEY IS THE DOCUMENT PATH ITS VALUE IS READ FROM, and a written
// key says Set.
//
// A document writes a value no default holds at every key the answer names,
// and each row must answer exactly that value: a getter reading another
// field would put the wrong value under a correct-looking label.
//
// Mutation: swap two getters in `settings`, or answer Set from the value
// rather than the document, and a row here fails.
func TestEverySettingIsReadFromTheKeyItNames(t *testing.T) {
	t.Parallel()
	rows := settingsOf(t, `name: Acme
timezone: Europe/Berlin
advisor:
  acts_alone: false
tracker:
  backend: none
chat:
  backend: none
knowledge:
  backend: doclet
  root_space: ORG
  skills_container: SKL
  scope: [ENG, PROD]
code:
  backend: gitlet
  identity_domain: commits.example.com
`)
	want := map[string]any{
		"timezone":                   "Europe/Berlin",
		"advisor.acts_alone":         false,
		"tracker.backend":            "none",
		"chat.backend":               "none",
		"knowledge.backend":          "doclet",
		"code.identity_domain":       "commits.example.com",
		"knowledge.root_space":       "ORG",
		"knowledge.skills_container": "SKL",
		"knowledge.scope":            []string{"ENG", "PROD"},
	}
	for key, value := range want {
		row, ok := rows[key]
		if !ok {
			t.Errorf("the answer has no row for %s", key)
			continue
		}
		if !reflect.DeepEqual(row.Value, value) {
			t.Errorf("%s answers %#v, and the document writes %#v", key, row.Value, value)
		}
		if !row.Set {
			t.Errorf("%s is written and answered unset", key)
		}
		if row.Off {
			t.Errorf("%s = %v is answered off", key, row.Value)
		}
	}
	for key := range rows {
		if _, ok := want[key]; !ok {
			t.Errorf("the answer names %q, which this case does not write: add it", key)
		}
	}
}

// A DOCUMENT THAT SAYS NOTHING IS HELD TO THE ENGINE'S DEFAULTS, said as the
// values the engine applies (UTC, seats.invalid, HOME, TS, every space) and never
// as an empty string a screen would have to fill from a copy of its own.
//
// Mutation: read a default from anywhere but the accessor the engine runs
// on, or answer Set where nothing is written, and a row here disagrees.
func TestADocumentThatSaysNothingIsHeldToTheSettingsDefaults(t *testing.T) {
	t.Parallel()
	rows := settingsOf(t, hosted)
	want := map[string]any{
		"timezone":                   "UTC",
		"advisor.acts_alone":         true,
		"tracker.backend":            "worklet",
		"chat.backend":               "chatlet",
		"knowledge.backend":          "doclet",
		"code.identity_domain":       config.DefaultCodeIdentityDomain,
		"knowledge.root_space":       config.DefaultRootSpace,
		"knowledge.skills_container": config.DefaultSkillsContainer,
		"knowledge.scope":            []string{},
	}
	if len(rows) != len(want) {
		t.Errorf("the answer has %d rows, want %d: %v", len(rows), len(want), rows)
	}
	for key, value := range want {
		row := rows[key]
		if !reflect.DeepEqual(row.Value, value) || !reflect.DeepEqual(row.Default, value) {
			t.Errorf("%s answers %#v against a default of %#v, want both %#v",
				key, row.Value, row.Default, value)
		}
		if row.Set || row.Off {
			t.Errorf("%s is answered set = %v, off = %v on a document that writes nothing",
				key, row.Set, row.Off)
		}
		// AN OFF OF ITS OWN is the two containers' alone: their empty value
		// is a setting, where the others' empty value is the default.
		wantOff := key == "knowledge.root_space" || key == "knowledge.skills_container"
		if row.HasOff != wantOff {
			t.Errorf("%s has_off = %v, want %v", key, row.HasOff, wantOff)
		}
	}
}

// AN EMPTY SKILLS CONTAINER IS TOOL SKILLS OFF, a setting written, never the
// default: the row says Off and Set, beside the default it replaced.
func TestAnEmptySkillsContainerIsAnsweredOff(t *testing.T) {
	t.Parallel()
	row := settingsOf(t, "name: Acme\nknowledge:\n  skills_container: \"\"\n")["knowledge.skills_container"]
	if row.Value != "" || !row.Off || !row.Set || row.Default != config.DefaultSkillsContainer {
		t.Errorf("an empty skills container answers %+v, want off and set against %s",
			row, config.DefaultSkillsContainer)
	}
}

// A ROW IS ANSWERED WHERE THE COMPANY RUNS WHAT IT CONFIGURES, and nowhere
// else: the validator refuses a code setting on a company Gitlet does not
// host, and a knowledge setting on one with no knowledge base, so a screen
// offering either there offers a write that cannot land.
func TestASettingIsAnsweredOnlyWhereItConfiguresSomething(t *testing.T) {
	t.Parallel()
	rows := settingsOf(t, "name: Acme\nknowledge:\n  backend: none\n")
	for key := range rows {
		// WHICH KNOWLEDGE BASE is a choice of every company's, and none is one of its values.
		if strings.HasPrefix(key, "code.") || strings.HasPrefix(key, "knowledge.") && key != "knowledge.backend" {
			t.Errorf("%s is answered on a company with no Gitlet and no knowledge base", key)
		}
	}
	if _, ok := rows["timezone"]; !ok {
		t.Error("the company's clock is not answered, and every company has one")
	}
}

// THE SETTINGS ARE AN ADMINISTRATOR'S, as the company document they are read
// from is, and a node running no company answers none.
func TestTheSettingsAreAnAdministratorsAndNeedACompany(t *testing.T) {
	t.Parallel()
	c, err := config.ParseCompany([]byte("name: Acme\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := askSettings(t, c, iam.Apps...); !errors.Is(err, queries.ErrUnauthorized) {
		t.Errorf("a caller holding every app and not admin = %v, want unauthorized", err)
	}
	got, err := askSettings(t, nil, iam.GrantAdmin)
	if err != nil {
		t.Fatalf("settings with no company: %v", err)
	}
	if got.Settings == nil || len(got.Settings) != 0 {
		t.Errorf("a node running no company answers %+v, want an empty list", got.Settings)
	}
}

// EVERY SETTING'S REFUSAL IS SAID IN A PERSON'S WORDS, at its own key.
//
// A screen changing one of these sends it for the engine's check before it
// saves (`PATCH /config?dry_run=true`) and says the refusal as the rule wrote
// it for a person ([config.Fault.Said]), copying no rule of its own. So a
// value each validator refuses must be refused at the row's key, or at an
// entry of it, carrying words that name no document key.
//
// Mutation: drop a Said from one of these validators and its row fails.
func TestEverySettingsRefusalIsSaidInAPersonsWords(t *testing.T) {
	t.Parallel()
	refused := map[string]string{
		"timezone":                   "timezone: Mars/Olympus\n",
		"code.identity_domain":       "code:\n  backend: gitlet\n  identity_domain: Not_A_Domain\n",
		"knowledge.root_space":       "knowledge:\n  root_space: \"1ORG\"\n",
		"knowledge.skills_container": "knowledge:\n  skills_container: \"S-K\"\n",
		"knowledge.scope":            "knowledge:\n  scope: [\"9X\"]\n",
		"tracker.backend":            "tracker:\n  backend: linear\n",
		"chat.backend":               "chat:\n  backend: lounge\n",
		"knowledge.backend":          "knowledge:\n  backend: wiki\n",
	}
	rows := settingsOf(t, hosted)
	for key := range rows {
		// NO RULE OF THE DOCUMENT REFUSES EITHER STATE of this switch.
		if key == "advisor.acts_alone" {
			continue
		}
		if _, ok := refused[key]; !ok {
			t.Errorf("%s is answered and this case refuses no value of it: add one", key)
		}
	}
	for key, body := range refused {
		_, err := config.ParseCompany([]byte("name: Acme\n" + body))
		var said []string
		for _, p := range config.Problems(err) {
			if p.Path == key || strings.HasPrefix(p.Path, key+".") || strings.HasPrefix(p.Path, key+"[") {
				said = append(said, p.Said)
			}
		}
		if len(said) == 0 {
			t.Errorf("%s: %q is admitted, or refused at another key: %v", key, body, err)
			continue
		}
		// NO DOCUMENT KEY, whole or by its last segment (root_space).
		segment := key[strings.LastIndex(key, ".")+1:]
		for _, s := range said {
			if s == "" || strings.Contains(s, key) || strings.Contains(s, segment) {
				t.Errorf("%s is refused in %q, which is no person's sentence", key, s)
			}
		}
	}
}

// THE TWO CLOSED SETS ARE EVERY ONE OF THEIR CONSTANTS, so a row whose group
// or kind the client has no case for cannot be added unnoticed.
func TestEverySettingRowNamesAKnownGroupAndKind(t *testing.T) {
	t.Parallel()
	for key, row := range settingsOf(t, hosted) {
		if !slices.Contains(queries.SettingGroups, row.Group) {
			t.Errorf("%s is in group %q, which SettingGroups does not list", key, row.Group)
		}
		if !slices.Contains(queries.SettingKinds, row.Kind) {
			t.Errorf("%s is of kind %q, which SettingKinds does not list", key, row.Kind)
		}
		if fmt.Sprintf("%T", row.Value) != fmt.Sprintf("%T", row.Default) {
			t.Errorf("%s answers a %T beside a default of %T", key, row.Value, row.Default)
		}
		if (row.Kind == queries.SettingChoice) != (len(row.Choices) > 0) {
			t.Errorf("%s is a %s with the choices %v", key, row.Kind, row.Choices)
		}
	}
}

// A TRACKER IS CHOSEN AMONG THOSE THE COMPANY HAS: Worklet, each connection to an app that
// keeps work by the name a person knows it by, Jira once it is connected, and none.
//
// Mutation: offer every connection, or Jira to a company that is not connected to it.
func TestTheTrackersToChooseFromAreTheCompanysOwn(t *testing.T) {
	t.Parallel()
	worklet, none := queries.ChoiceOption{Value: "worklet", Title: "Worklet"}, queries.ChoiceOption{Value: "none", Title: "None"}
	for name, tc := range map[string]struct {
		file, rest string
		want       []queries.ChoiceOption
	}{
		"nothing connected": {moduletest.Backlog(), "", []queries.ChoiceOption{worklet, none}},
		"two that keep work": {moduletest.Backlog(), "integrations: {desk: {}, desk_eu: {module: desk}}\n", []queries.ChoiceOption{worklet,
			{Value: "desk", Title: "Acme Desk"}, {Value: "desk_eu", Title: "Acme Desk (desk_eu)"}, none}},
		"one that does not": {moduletest.Desk, "integrations: {desk: {}}\n", []queries.ChoiceOption{worklet, none}},
		"Jira": {moduletest.Desk, "integrations: {jira: {url: \"https://jira.example.com\", token: \"${T}\", webhook_secret: \"${S}\"}}\n",
			[]queries.ChoiceOption{worklet, {Value: "jira", Title: "Jira"}, none}},
	} {
		got, err := askSettings(t, moduleCompany(t, tc.file, tc.rest), iam.GrantAdmin)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(got.Settings, func(row queries.SettingRow) bool { return row.Key == "tracker.backend" })
		if at < 0 || !slices.Equal(got.Settings[at].Choices, tc.want) {
			t.Errorf("%s: the choices are %+v, want %+v", name, got.Settings, tc.want)
		}
	}
}

// THE KNOWLEDGE BASES TO CHOOSE FROM are the company's own wikis, beside Doclet and none.
func TestTheKnowledgeBasesToChooseFromAreTheCompanysOwn(t *testing.T) {
	t.Parallel()
	doclet, none := queries.ChoiceOption{Value: "doclet", Title: "Doclet"}, queries.ChoiceOption{Value: "none", Title: "None"}
	const site = "settings: {site: acme, key: k}"
	for name, tc := range map[string]struct {
		file, rest string
		want       []queries.ChoiceOption
	}{
		"nothing connected": {moduletest.Shelf, "", []queries.ChoiceOption{doclet, none}},
		"two that keep pages": {moduletest.Shelf, "integrations: {desk: {" + site + "}, desk_eu: {module: desk, " + site + "}}\n", []queries.ChoiceOption{doclet,
			{Value: "desk", Title: "Acme Shelf"}, {Value: "desk_eu", Title: "Acme Shelf (desk_eu)"}, none}},
		"one that keeps work": {moduletest.Backlog(), "integrations: {desk: {}}\n", []queries.ChoiceOption{doclet, none}},
	} {
		got, err := askSettings(t, moduleCompany(t, tc.file, tc.rest), iam.GrantAdmin)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(got.Settings, func(row queries.SettingRow) bool { return row.Key == "knowledge.backend" })
		if at < 0 || !slices.Equal(got.Settings[at].Choices, tc.want) {
			t.Errorf("%s: the choices are %+v, want %+v", name, got.Settings, tc.want)
		}
	}
}

// THE CHATS TO CHOOSE FROM are the company's own that people talk on, beside Chatlet and none.
func TestTheChatsToChooseFromAreTheCompanysOwn(t *testing.T) {
	t.Parallel()
	chatlet, none := queries.ChoiceOption{Value: "chatlet", Title: "Chatlet"}, queries.ChoiceOption{Value: "none", Title: "None"}
	for name, tc := range map[string]struct {
		file, rest string
		want       []queries.ChoiceOption
	}{
		"nothing connected": {moduletest.Lounge, "", []queries.ChoiceOption{chatlet, none}},
		"two chats": {moduletest.Lounge, "integrations: {desk: {}, desk_eu: {module: desk}}\n", []queries.ChoiceOption{chatlet,
			{Value: "desk", Title: "Acme Lounge"}, {Value: "desk_eu", Title: "Acme Lounge (desk_eu)"}, none}},
		"one that keeps work": {moduletest.Backlog(), "integrations: {desk: {}}\n", []queries.ChoiceOption{chatlet, none}},
	} {
		got, err := askSettings(t, moduleCompany(t, tc.file, tc.rest), iam.GrantAdmin)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(got.Settings, func(row queries.SettingRow) bool { return row.Key == "chat.backend" })
		if at < 0 || !slices.Equal(got.Settings[at].Choices, tc.want) {
			t.Errorf("%s: the choices are %+v, want %+v", name, got.Settings, tc.want)
		}
	}
}

// THE APP THE COMPANY KEEPS ITS WORK IN IS NAMED TO WHOEVER HOLDS WORKLET, whose place it
// has, and to nobody else.
//
// Mutation: name it to every reader, or name a connection that is not the tracker.
func TestTheViewerIsToldWhichAppKeepsTheWork(t *testing.T) {
	t.Parallel()
	const connected = "integrations: {desk: {}}\n"
	for name, tc := range map[string]struct {
		rest  string
		grant iam.Grant
		want  any
	}{
		"the tracker":                   {connected + "tracker: {backend: desk}\n", iam.GrantWorklet, map[string]any{"name": "desk", "title": "Acme Desk"}},
		"the tracker, to somebody else": {connected + "tracker: {backend: desk}\n", iam.GrantChatlet, nil},
		"an app connected beside it":    {connected, iam.GrantWorklet, nil},
		"nothing at all is the tracker": {connected + "tracker: {backend: none}\n", iam.GrantWorklet, nil},
	} {
		s := viewerSources(t, &stubWork{})
		s.Company = companySource(t, moduleCompany(t, moduletest.Backlog(), "roles: [{name: Ana, handle: ana, kind: human}]\n"+tc.rest))
		r := queries.NewRegistry()
		queries.Register(r, s)
		answered, err := r.Answer(asSeat(t, "ana", tc.grant), "viewer", nil)
		got := chatJSON(t, answered, err)
		if vendor, present := got["tracker_vendor"]; !present || !reflect.DeepEqual(vendor, tc.want) {
			t.Errorf("%s: tracker_vendor = %v (present: %v), want %v", name, vendor, present, tc.want)
		}
	}
}

// THE APP THE COMPANY KEEPS ITS PAGES IN IS NAMED TO WHOEVER HOLDS DOCLET, as the tracker is
// to a holder of Worklet.
//
// Mutation: name it to every reader, or name a connection that is not the knowledge base.
func TestTheViewerIsToldWhichAppKeepsThePages(t *testing.T) {
	t.Parallel()
	const connected = "integrations: {desk: {settings: {site: acme, key: k}}}\n"
	for name, tc := range map[string]struct {
		rest  string
		grant iam.Grant
		want  any
	}{
		"the wiki":                   {connected + "knowledge: {backend: desk}\n", iam.GrantDoclet, map[string]any{"name": "desk", "title": "Acme Shelf"}},
		"the wiki, to somebody else": {connected + "knowledge: {backend: desk}\n", iam.GrantWorklet, nil},
		"an app connected beside it": {connected, iam.GrantDoclet, nil},
	} {
		s := viewerSources(t, &stubWork{})
		s.Company = companySource(t, moduleCompany(t, moduletest.Shelf, "roles: [{name: Ana, handle: ana, kind: human}]\n"+tc.rest))
		r := queries.NewRegistry()
		queries.Register(r, s)
		answered, err := r.Answer(asSeat(t, "ana", tc.grant), "viewer", nil)
		got := chatJSON(t, answered, err)
		if vendor, present := got["knowledge_vendor"]; !present || !reflect.DeepEqual(vendor, tc.want) {
			t.Errorf("%s: knowledge_vendor = %v (present: %v), want %v", name, vendor, present, tc.want)
		}
	}
}

// moduleCompany is a company that has the module desk installed, which file defines.
func moduleCompany(t *testing.T, file, rest string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + rest))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
		t.Fatal(err)
	}
	return c
}
