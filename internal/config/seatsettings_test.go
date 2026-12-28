package config_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// everySeatSetting names a seat or a unit in every setting outside the chart that
// takes one.
const everySeatSetting = `integrations:
  stripe:
    settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true, owner: ada}
    approvers: [grace]
  meta_ads: {enabled: false, approvers: [grace]}
  google_play: {enabled: false, approvers: [grace]}
  ssh: {approvers: [grace]}
delegated_decisions:
  rules:
    - {kinds: [pr_merge], delegates: [ada, bob], escalate_to: [grace]}
mcp_servers:
  - {name: docs, transport: stdio, command: docs-server, access: {units: [web], seats: [ada], except: [bob]}}
email:
  postmaster: ada
  systems:
    - {name: Bills, from: billing.example.net, agent: bob, task: File this bill}
code:
  repos:
    - name: site
      owner: {unit: web}
      path_owners:
        - {seat: grace, paths: [docs/**]}
        - {unit: web, paths: [web/**]}
      mirror_to: {url: "https://git.example.com/site.git", credential: "${SITE_TOKEN}", as: ada}
    - {name: notes, owner: {seat: bob}}
roles:
  - {name: Ada, handle: ada}
  - {name: Grace, handle: grace, kind: human}
units:
  - name: Web
    id: web
    roles:
      - {name: Bob, handle: bob, integrations: {stripe: {enabled: true, settings: {deputy: ada}}}}
`

// saysWhom finds a refusal of a seat or a unit among those of any unknown word.
var saysWhom = regexp.MustCompile(`\b(seat|person|agent|unit)\b`)

// refusedNames is where the document names a seat or a unit the company has not. A
// module's setting says so in its module's words, with no kind of its own.
func refusedNames(t *testing.T, doc []byte) map[string]bool {
	t.Helper()
	c, err := config.ParseCompanyDocument(doc)
	if err != nil {
		t.Fatalf("decode %s: %v", doc, err)
	}
	if err := c.AttachModules(t.Context(), packages{stripeDigest: stripeDefinition()}); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range config.Problems(c.Validate()) {
		if (p.Kind == "unknown_value" && saysWhom.MatchString(p.Message)) ||
			strings.Contains(p.Message, "has no agent with that handle") {
			out[p.Path] = true
		}
	}
	return out
}

// valueAt is what stands at a path of a decoded document, nil where nothing does.
func valueAt(v any, path config.Path) any {
	for _, step := range path {
		switch at := v.(type) {
		case []any:
			i, ok := step.(int)
			if !ok || i >= len(at) {
				return nil
			}
			v = at[i]
		case map[string]any:
			key, _ := step.(string)
			v = at[key]
		default:
			return nil
		}
	}
	return v
}

// eachName calls visit with the path of every string of a decoded document, and a
// way to put another there.
func eachName(v any, path config.Path, set func(any), visit func(path config.Path, set func(any))) {
	switch v := v.(type) {
	case string:
		visit(path, set)
	case []any:
		for i := range v {
			eachName(v[i], append(slices.Clone(path), i), func(to any) { v[i] = to }, visit)
		}
	case map[string]any:
		for k := range v {
			eachName(v[k], append(slices.Clone(path), k), func(to any) { v[k] = to }, visit)
		}
	}
}

// NO CHECK REFUSES AN UNKNOWN SEAT OR UNIT WITHOUT A ROW, and no row names a
// setting that takes any name: a client that deletes a seat goes by the rows, and
// one that is missing is a save the engine refuses for a reason nobody was asked
// about. Every string outside the chart is given a name that nobody has, one at a
// time, and the engine's own refusals say which settings name somebody.
func TestEverySettingThatNamesASeatHasARow(t *testing.T) {
	t.Parallel()
	c := connected(t, everySeatSetting, true)
	plain, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var authored map[string]any
	if err := json.Unmarshal(plain, &authored); err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	for _, row := range config.Derive(c).SeatSettings {
		if !row.Holds.Valid() || row.Subject == "" || row.Label == "" {
			t.Errorf("the row of %s is incomplete: %+v", row.Path, row)
		}
		path := row.Path
		if row.PerSeat {
			path = append(config.Path{"units", 0, "roles", 0}, path...)
		}
		if !row.List {
			rows[path.String()] = true
			continue
		}
		names, _ := valueAt(authored, path).([]any)
		if len(names) == 0 {
			t.Errorf("everySeatSetting names nobody in %s", path)
		}
		for i := range names {
			rows[append(slices.Clone(path), i).String()] = true
		}
	}
	before := refusedNames(t, plain)
	refused := map[string]bool{}
	eachName(authored, nil, nil, func(path config.Path, set func(any)) {
		inChart := path[0] == "roles" || path[0] == "units"
		if (inChart && !slices.Contains(path, any("settings"))) || path[0] == "modules" {
			return
		}
		was := valueAt(authored, path)
		set("nobody-here")
		defer set(was)
		mutated, err := json.Marshal(authored)
		if err != nil {
			t.Fatal(err)
		}
		if at := path.String(); refusedNames(t, mutated)[at] && !before[at] {
			refused[at] = true
		}
	})
	for path := range refused {
		if !rows[path] {
			t.Errorf("%s refuses a seat or a unit the company has not, and has no row", path)
		}
	}
	for path := range rows {
		if !refused[path] {
			t.Errorf("%s has a row, and takes a name that nobody has", path)
		}
	}
}

// aboutSomebody are the settings whose description speaks of a handle and which
// hold none.
var aboutSomebody = map[string]string{
	"code.identity_domain": "a domain, which a seat's handle stands before",
	"email.domain":         "a domain, which an agent's handle stands before",
}

// A NEW SETTING CAN'T BE LEFT OUT OF THE DOCUMENT ABOVE: every field outside the
// chart whose description says that it takes a handle or a unit has a row there, or a
// reason here why it names none.
func TestEverySettingDescribedAsNamingASeatIsTried(t *testing.T) {
	t.Parallel()
	rows := map[string]bool{}
	index := regexp.MustCompile(`\[\d+\]`)
	for _, row := range config.Derive(connected(t, everySeatSetting, true)).SeatSettings {
		rows[strings.ReplaceAll(index.ReplaceAllString(row.Path.String(), ""), ".stripe.", ".*.")] = true
	}
	speaks := regexp.MustCompile(`(?i)\b(handles?|unit keys?|units? of the chart|agent seat that)\b`)
	seen := map[reflect.Type]bool{}
	found := map[string]bool{}
	var walk func(typ reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice:
			walk(typ.Elem(), path)
		case reflect.Map:
			walk(typ.Elem(), path+".*")
		case reflect.Struct:
			if seen[typ] {
				return
			}
			seen[typ] = true
			defer delete(seen, typ)
			for i := range typ.NumField() {
				f := typ.Field(i)
				name, options, _ := strings.Cut(f.Tag.Get("yaml"), ",")
				here := strings.TrimPrefix(path+"."+name, ".")
				if !f.IsExported() || name == "-" || here == "roles" || here == "units" {
					continue
				}
				if strings.Contains(options, "inline") {
					here = path
				}
				of := f.Type
				if of.Kind() == reflect.Slice {
					of = of.Elem()
				}
				if of.Kind() == reflect.String && speaks.MatchString(f.Tag.Get("desc")) {
					found[here] = true
				}
				walk(f.Type, here)
			}
		}
	}
	walk(reflect.TypeFor[config.Company](), "")
	for path := range found {
		if rows[path] == (aboutSomebody[path] != "") {
			t.Errorf("%s says that it takes a seat or a unit: give it a row in seatSettings and a place in everySeatSetting, "+
				"or say in aboutSomebody why it names none, and not both", path)
		}
	}
	for path := range aboutSomebody {
		if !found[path] {
			t.Errorf("aboutSomebody has %s, which no field is", path)
		}
	}
}

// A ROW SAYS HOW MANY NAMES ITS SETTING IS LEFT WITH before somebody is asked: a
// panel of two decides less strictly as one, so taking either out is a question.
func TestARowSaysWhatItsSettingNeeds(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	for _, row := range config.Derive(connected(t, everySeatSetting, true)).SeatSettings {
		got[row.Path.String()] = fmt.Sprint(row.Subject, ": ", row.Label, " / ", row.Holds, " ", row.Needs)
	}
	for path, want := range map[string]string{
		"integrations.stripe.approvers":            "Stripe: Who is asked first / human 0",
		"integrations.meta_ads.approvers":          "Meta Ads: Who is asked first / human 0",
		"delegated_decisions.rules[0].delegates":   "Delegated decisions, rule 1: Who decides / agent 2",
		"delegated_decisions.rules[0].escalate_to": "Delegated decisions, rule 1: Who gets an escalation / human 1",
		"mcp_servers[0].access.seats":              "Tool server docs: Agents that have it / agent 0",
		"mcp_servers[0].access.units":              "Tool server docs: Units that have it / unit 0",
		"code.repos[1].owner.seat":                 "Repository notes: Owner / seat 1",
	} {
		if got[path] != want {
			t.Errorf("%s is %q, want %q", path, got[path], want)
		}
	}
}

// A ROW STAYS WHEN ITS LIST IS EMPTIED: the org builder replays a removal over the
// rows of the check that followed it.
func TestAnEmptiedListKeepsItsRow(t *testing.T) {
	t.Parallel()
	full := config.Derive(connected(t, everySeatSetting, true)).SeatSettings
	emptied := regexp.MustCompile(`(approvers|delegates|escalate_to|units|seats|except): \[[a-z, ]*\]`).
		ReplaceAllString(everySeatSetting, "$1: []")
	if emptied == everySeatSetting {
		t.Fatal("no list was emptied")
	}
	if got := config.Derive(connected(t, emptied, true)).SeatSettings; !reflect.DeepEqual(got, full) {
		t.Errorf("with its lists empty the document has the rows %+v, want %+v", got, full)
	}
}
