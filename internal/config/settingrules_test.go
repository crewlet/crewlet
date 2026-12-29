package config

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// placesOf is every field of Tier A down to its settings, by path, and whether it is a setting: a value that
// is no struct.
func placesOf(t reflect.Type, above string) map[string]bool {
	out := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		path := strings.TrimPrefix(above+"."+name, ".")
		into := indirect(f.Type)
		out[path] = into.Kind() != reflect.Struct
		if into.Kind() == reflect.Struct {
			for under, setting := range placesOf(into, path) {
				out[under] = setting
			}
		}
	}
	return out
}

// EVERY SETTING OF A NODE'S FILE HAS A RULE, and every rule is for a setting there is: a new one is held to a
// person until somebody decides, and this says that nobody has.
//
// An open rule names no block, which would open whatever is added to it later.
//
// Mutations: take a setting out of a list; name one that isn't there; open a block; name one twice.
func TestEverySettingHasARule(t *testing.T) {
	t.Parallel()
	places := placesOf(reflect.TypeFor[Bootstrap](), "")
	if len(places) < 100 {
		t.Fatalf("control: only %d places found in Tier A", len(places))
	}
	for path, setting := range places {
		if !setting {
			continue
		}
		ruled := false
		for at := path; at != "" && !ruled; at = at[:max(0, strings.LastIndexByte(at, '.'))] {
			_, ruled = settingRules[at]
		}
		if !ruled {
			t.Errorf("%s has no rule: say in settingrules.go whether Ask Crewlet may ask to change it, only a "+
				"person may, or it takes a procedure of its own", path)
		}
	}
	for path, rule := range SettingRules() {
		setting, there := places[path]
		if path == dataRole {
			setting, there = true, places["node.roles"]
		}
		if !there {
			t.Errorf("the rule for %s is for nothing in Tier A", path)
		}
		if rule.Class == SettingOpen && !setting {
			t.Errorf("%s is a block, so its open rule opens whatever is added to it", path)
		}
		if told := rule.Class == SettingProcedure || rule.Class == SettingFleet; !rule.Class.Valid() || told != (rule.How != "") {
			t.Errorf("%s has the rule %+v: one that no change of a node's file is for says where to read how it is changed, "+
				"and no other does", path, rule)
		}
		if person := rule.Class == SettingPerson || OfFiles(path); rule.Person != person {
			t.Errorf("%s has the rule %+v: only a person changes it, or not, by what it says (%v)", path, rule, person)
		}
	}
	named := slices.Concat(openSettings, personSettings, fleetSettings)
	for _, paths := range procedureSettings {
		named = append(named, paths...)
	}
	slices.Sort(named)
	for i := 1; i < len(named); i++ {
		if named[i] == named[i-1] {
			t.Errorf("%s has two rules", named[i])
		}
	}
}

// A SETTING IS HELD TO THE NEAREST RULE ABOVE IT, and a name this build doesn't know to a person.
func TestASettingIsHeldToTheNearestRule(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]SettingClass{
		"node.max_concurrent":     SettingOpen,
		"backup.offsite.s3":       SettingPerson,
		"backup.offsite.s3.token": SettingPerson,
		"api.auth.oidc.issuer":    SettingPerson,
		"secrets.keys":            SettingProcedure,
		"secrets.vault.address":   SettingProcedure,
		"node.new_one":            SettingPerson,
		"nothing":                 SettingPerson,
	} {
		if got := RuleOf(path); got.Class != want || got.Person != (want == SettingPerson) {
			t.Errorf("%s is held to %+v, want %s", path, got, want)
		}
	}
	if under, above := RuleOf("secrets.vault.address").How, RuleOf("secrets.keys").How; under == above {
		t.Errorf("the vault's settings point to %s, the keyring's own page, and not to their own", under)
	}
}

// WHAT THE WHOLE FLEET IS TO HAVE ALIKE IS IN THE GUIDE, name by name, and is in the file. What a procedure is for isn't
// among it: its steps say what else of the fleet changes.
//
// Mutations: add a setting that isn't there, one that a procedure is for, or one that the guide doesn't name; take one out
// that it does.
func TestTheGuideNamesWhatTheFleetHasAlike(t *testing.T) {
	t.Parallel()
	guideNames(t, "**The whole fleet should have some settings alike**", fleetWide)
}

// A SETTING THAT A PAGE CHANGES OR SHOWS IS ONE: somebody types it as it stands there, and one that no file has is refused.
//
// Mutation: name another in the guide, in what the API is sent or in what it answers.
func TestThePagesNameSettingsThatAreThere(t *testing.T) {
	t.Parallel()
	named := map[string][]string{}
	const guide, sent, answered = "the guide", "what the API is sent", "what the API answers"
	for _, found := range regexp.MustCompile(`([a-z_]+(?:\.\w+)+)=`).FindAllStringSubmatch(
		string(readRepoFile(t, "docs", "guides", "node-settings.md")), -1) {
		named[guide] = append(named[guide], found[1])
	}
	_, page, _ := strings.Cut(string(readRepoFile(t, "docs", "reference", "api-endpoints.md")), "\n### A node's settings\n")
	page, _, _ = strings.Cut(page, "\n### Keeping a change of a node's settings\n")
	for _, found := range regexp.MustCompile(`"path": "([^"]+)"`).FindAllStringSubmatch(page, -1) {
		named[answered] = append(named[answered], found[1])
	}
	var leaves func(above string, held map[string]any)
	leaves = func(above string, held map[string]any) {
		for name, value := range held {
			path := strings.TrimPrefix(above+"."+name, ".")
			if under, block := value.(map[string]any); block {
				leaves(path, under)
				continue
			}
			named[sent] = append(named[sent], path)
		}
	}
	for _, body := range regexp.MustCompile(`(?m)^\{"settings": .*\}$`).FindAllString(page, -1) {
		var change struct {
			Settings map[string]any `json:"settings"`
		}
		if err := json.Unmarshal([]byte(body), &change); err != nil {
			t.Fatalf("the API's page sends %s: %v", body, err)
		}
		leaves("", change.Settings)
	}
	places := placesOf(reflect.TypeFor[Bootstrap](), "")
	for _, where := range []string{guide, sent, answered} {
		if len(named[where]) == 0 {
			t.Errorf("control: %s names no setting", where)
		}
		for _, path := range named[where] {
			setting, there := places[path]
			for above := path; !there && strings.Contains(above, "."); { // One key of a map is under the setting that the map is.
				above = above[:strings.LastIndexByte(above, '.')]
				setting, there = places[above]
			}
			if !setting {
				t.Errorf("%s names %s, which is no setting of a node's file", where, path)
			}
		}
	}
}

// guideNames holds the settings that the guide names, in its paragraph that starts with says, to those of the file in want.
func guideNames(t *testing.T, says string, want map[string]bool) {
	t.Helper()
	_, says, found := strings.Cut(string(readRepoFile(t, "docs", "guides", "node-settings.md")), says)
	says, _, _ = strings.Cut(says, "\n\n")
	var named []string
	for i, said := range strings.Split(says, "`") {
		if i%2 == 1 {
			named = append(named, said)
		}
	}
	if !found || len(named) == 0 {
		t.Fatal("control: the guide has no such paragraph, or it names no setting")
	}
	places := placesOf(reflect.TypeFor[Bootstrap](), "")
	for path := range want {
		if _, there := places[path]; !there || !slices.Contains(named, path) {
			t.Errorf("%s: a setting or a block of Tier A (%t), named in the guide (%t)", path, there,
				slices.Contains(named, path))
		}
		if rule := RuleOf(path); rule.Class == SettingProcedure {
			t.Errorf("%s has a procedure of its own, %s", path, rule.How)
		}
	}
	for _, path := range named {
		if !want[path] {
			t.Errorf("the guide names %s there, and Crewlet doesn't take it for one of them", path)
		}
	}
}

// WHICH CHANGES MAY SHUT EVERYBODY OUT OF A NODE IS IN THE GUIDE, name by name: who gets in, and where, however deep in one
// of those blocks. What isn't is what a node serves to others than its people, who take nothing back.
//
// Mutations: take the sign-in out, or only the block's own name for it; count the address that others are given.
func TestTheGuideNamesWhatMayShutEverybodyOut(t *testing.T) {
	t.Parallel()
	guideNames(t, "**A change of who gets in, or where, may need your word as well.**", entrances)
	for path, want := range map[string]bool{"api.auth": true, "api.auth.oidc.issuer": true, "api.port": true, "api": false,
		"api.public.port": false, "api.artifacts.external_url": false, "operate": false, "node.id": false} {
		if got := Entrance(path); got != want {
			t.Errorf("a change of %s may shut everybody out: %t, want %t", path, got, want)
		}
	}
}

// AN ENTRY OF A LIST THAT HOLDS A CREDENTIAL HAS AN ID, or a list sent back with its credentials masked has
// nothing to say which is which by.
func TestEveryListedCredentialOfANodesFileHasAnID(t *testing.T) {
	t.Parallel()
	lists := 0
	var walk func(t reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		typ = indirect(typ)
		switch typ.Kind() {
		case reflect.Struct:
			for i := range typ.NumField() {
				if f := typ.Field(i); f.IsExported() {
					walk(f.Type, path+"."+f.Name)
				}
			}
		case reflect.Slice:
			item := indirect(typ.Elem())
			if item.Kind() == reflect.Struct && holdsCredential(item, map[reflect.Type]bool{}) {
				lists++
				if at, is := fieldAt(item, "id"); at == nil || is.Kind() != reflect.String {
					t.Errorf("the entries of %s hold a credential and have no id", path)
				}
			}
			walk(item, path+"[]")
		case reflect.Map:
			walk(typ.Elem(), path+"{}")
		}
	}
	walk(reflect.TypeFor[Bootstrap](), "")
	if lists < 2 {
		t.Fatalf("control: %d lists hold a credential, want the tokens and the keyring at least", lists)
	}
}
