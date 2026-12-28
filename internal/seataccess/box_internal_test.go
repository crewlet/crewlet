package seataccess

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// boxCLI is a vendor's catalogue whose tool is a CLI in the box.
var boxCLI = Catalog{Kind: integration.KindGitHub, Credentials: []string{"TOKEN"}, Lanes: []LaneSpec{{Lane: LaneGitHub}}}

// boxCompany is a company whose QA is on or off at GitHub, as enabled says.
func boxCompany(enabled *bool) *config.Company {
	return &config.Company{Integrations: config.Integrations{GitHub: &config.GitHub{Enabled: true}},
		Roles: []config.Role{{Name: "QA", Handle: "qa", Integrations: config.RoleIntegrations{GitHub: &config.RoleGitHub{Enabled: enabled}}}}}
}

// defaulter is a vendor whose box CLI reads settings, credentials and files the
// engine writes for it.
type defaulter struct {
	cat   Catalog
	vars  map[string]BoxValue
	creds map[string]BoxValue
	files []BoxFile
}

func (d defaulter) Kind() integration.Kind { return d.cat.Kind }
func (d defaulter) Catalog() Catalog       { return d.cat }
func (defaulter) Steps(SeatRef, Lane, Op, Desired, Observed) []Step {
	return nil
}
func (defaulter) Open(context.Context, OpenInput) (Session, error) { return nil, nil }
func (d defaulter) BoxDefaults(*config.Company, *config.Role) BoxSet {
	return BoxSet{Env: d.vars, Credentials: d.creds, Files: d.files}
}

// A VENDOR'S BOX DEFAULTS REACH ONLY A SEAT WITH ITS LANE ON, sorted: its
// credentials first, then its settings. A vendor whose lane the seat does not have on contributes none.
func TestBoxDefaultsReachOnlyASeatWithItsLaneOn(t *testing.T) {
	t.Parallel()
	on, off := true, false
	cli := defaulter{cat: boxCLI, vars: map[string]BoxValue{"CLI_ZONE": BoxRef("fr-par-1"), "CLI_ORG": BoxRef("${ORG_ID}")},
		creds: map[string]BoxValue{"GIT_TOKEN": BoxRef("${GITHUB_APP_TOKEN_QA}")}}
	server := defaulter{cat: Catalog{Kind: robotsKind, Credentials: []string{"APP_KEY"},
		Lanes: []LaneSpec{{Lane: robots}}}, vars: map[string]BoxValue{"NEVER": BoxRef("x")}}
	vendors := []Vendor{cli, server}

	got := boxDefaults(boxCompany(&on), "qa", vendors)
	want := []BoxDefault{
		{Kind: integration.KindGitHub, Env: "GIT_TOKEN", Value: BoxRef("${GITHUB_APP_TOKEN_QA}"), Credential: true},
		{Kind: integration.KindGitHub, Env: "CLI_ORG", Value: BoxRef("${ORG_ID}")},
		{Kind: integration.KindGitHub, Env: "CLI_ZONE", Value: BoxRef("fr-par-1")},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("defaults = %v, want %v", got, want)
	}
	if got := boxDefaults(boxCompany(&off), "qa", vendors); got != nil {
		t.Errorf("a seat with the lane off got %v", got)
	}
	if got := boxDefaults(boxCompany(&on), "sre", vendors); got != nil {
		t.Errorf("a seat the company does not have got %v", got)
	}
	if got := boxDefaults(nil, "qa", vendors); got != nil {
		t.Errorf("no company got %v", got)
	}
}

// A SEAT'S BOX ON THE WIRE lists every variable Crewlet sets there by name,
// settings and credentials alike, while the lane is on, and nothing for a seat
// that is off or a vendor that puts nothing there. Mutation: list an off seat's
// credentials, and this goes red.
func TestABoxListsWhatTheEngineSetsWhileOn(t *testing.T) {
	t.Parallel()
	on, off := true, false
	cli := defaulter{cat: boxCLI, vars: map[string]BoxValue{"CLI_ZONE": BoxRef("fr-par-1"), "CLI_ORG": BoxRef("${ORG_ID}")},
		creds: map[string]BoxValue{"GIT_TOKEN": BoxRef("${GITHUB_APP_TOKEN_QA}")}}
	c := boxCompany(&on)
	got := boxOf(vendorDefaults(c, &c.Roles[0], cli))
	want := []BoxLine{
		{Name: "CLI_ORG", Value: "${ORG_ID}"},
		{Name: "CLI_ZONE", Value: "fr-par-1"},
		{Name: "GIT_TOKEN", Value: "${GITHUB_APP_TOKEN_QA}"},
	}
	if got == nil || !slices.Equal(got.Env, want) {
		t.Fatalf("box = %+v, want %v", got, want)
	}
	offCompany := boxCompany(&off)
	if got := boxOf(vendorDefaults(offCompany, &offCompany.Roles[0], cli)); got != nil {
		t.Errorf("a seat with the lane off: box = %+v, want none", got)
	}
	server := defaulter{cat: Catalog{Kind: robotsKind, Credentials: []string{"APP_KEY"},
		Lanes: []LaneSpec{{Lane: robots}}}}
	if got := boxOf(vendorDefaults(c, &c.Roles[0], server)); got != nil {
		t.Errorf("a vendor that puts nothing in a box has one: %+v", got)
	}
}

// A VENDOR'S FILES ARE THE ENGINE'S LINES ON THE WIRE, by path, each with its
// reference as configured and whether the poll keeps it current, for every
// lane of a seat that has one on: a lane whose credential is issued at use included. A box of files alone still sends its
// variables as a list. Nothing is listed while the seat's lane is off.
func TestABoxListsTheEnginesFilesWhileOn(t *testing.T) {
	t.Parallel()
	on, off := true, false
	company := func(enabled *bool) *config.Company {
		return &config.Company{Roles: []config.Role{{Name: "QA", Handle: "qa",
			Integrations: atRobots(&config.RoleConnection{Enabled: enabled, Level: "a"})}}}
	}
	cli := defaulter{cat: issuedOnly, files: []BoxFile{
		{Path: ".config/crewlet/token", Content: BoxContent("${ROBOTS_ACCESS_TOKEN_QA}"), Rewritten: true},
		{Path: ".config/crewlet/a-setting", Content: BoxContent("${ROBOTS_SITE}")},
	}}
	onCompany := company(&on)
	got := boxOf(vendorDefaults(onCompany, &onCompany.Roles[0], cli))
	want := []BoxFileLine{
		{Path: ".config/crewlet/a-setting", Value: "${ROBOTS_SITE}"},
		{Path: ".config/crewlet/token", Value: "${ROBOTS_ACCESS_TOKEN_QA}", Rewritten: true},
	}
	if got == nil || !slices.Equal(got.Files, want) {
		t.Fatalf("box = %+v, want the files %v", got, want)
	}
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(wire), `"env":[]`) || !strings.Contains(string(wire), `"files":[`) {
		t.Errorf("a box of files alone is sent as %s", wire)
	}
	offCompany := company(&off)
	if got := boxOf(vendorDefaults(offCompany, &offCompany.Roles[0], cli)); got != nil {
		t.Errorf("a seat with the lane off: box = %+v, want none", got)
	}
	defaults := boxDefaults(onCompany, "qa", []Vendor{cli})
	if len(defaults) != 2 || defaults[0].File == nil || defaults[0].File.Path != ".config/crewlet/a-setting" ||
		defaults[0].Kind != robotsKind {
		t.Errorf("defaults = %+v, want the vendor's two files, by path", defaults)
	}
}

// A FILE'S VARIABLE IS ONE OF THE ENGINE'S LINES ON THE WIRE, among its
// settings by name, holding the file's path from the box's home, since the
// launch joins it onto each box's own. A setting of the same name is the line
// instead, as it wins in the box, and a file naming no variable, such as one of
// literal text, adds none.
// Mutation: drop the line, or let it replace the setting, and this goes red.
func TestABoxListsTheVariableNamingAFilesPath(t *testing.T) {
	t.Parallel()
	on := true
	c := &config.Company{Roles: []config.Role{{Name: "QA", Handle: "qa",
		Integrations: atRobots(&config.RoleConnection{Enabled: &on, Level: "a"})}}}
	settings := map[string]BoxValue{"CLI_ZONE": BoxRef("fr-par-1"), "CLI_SHADOWED": BoxRef("a setting")}
	cli := defaulter{cat: issuedOnly, vars: settings, files: []BoxFile{
		{Path: ".config/crewlet/token", Content: BoxContent("${ROBOTS_ACCESS_TOKEN_QA}"), PathEnv: "CLI_TOKEN_FILE", Rewritten: true},
		{Path: ".config/crewlet/other", Content: BoxContent("${ROBOTS_SITE}"), PathEnv: "CLI_SHADOWED"},
		{Path: ".config/crewlet/config", Content: BoxContent("[default]\nregion = fr-par\n")},
	}}
	got := boxOf(vendorDefaults(c, &c.Roles[0], cli))
	want := []BoxLine{
		{Name: "CLI_SHADOWED", Value: "a setting"},
		{Name: "CLI_TOKEN_FILE", Value: "~/.config/crewlet/token"},
		{Name: "CLI_ZONE", Value: "fr-par-1"},
	}
	if got == nil || !slices.Equal(got.Env, want) {
		t.Fatalf("box = %+v, want the lines %v", got, want)
	}
	if len(got.Files) != 3 {
		t.Errorf("files = %+v, want all three of the vendor's", got.Files)
	}
	if len(settings) != 2 {
		t.Errorf("listing the box wrote into the vendor's own settings: %v", settings)
	}
}

// A VENDOR'S BOX DEFAULTS REACH A SEAT WITH ANY OF ITS LANES ON, and
// no seat with every lane off: its settings and its files alike. Mutation: ask
// about the vendor's first lane alone, and the seat on the other goes without.
func TestBoxDefaultsReachASeatWithAnyOfItsVendorsLanesOn(t *testing.T) {
	t.Parallel()
	file := BoxFile{Path: ".config/crewlet/token", Content: BoxContent("${ATLASSIAN_TOKEN_QA}"), Rewritten: true}
	twoLanes := defaulter{cat: Catalog{Kind: integration.KindAtlassian, Credentials: []string{"TOKEN", "EMAIL"},
		Lanes: []LaneSpec{
			{Lane: LaneJira}, {Lane: LaneConfluence},
		}}, vars: map[string]BoxValue{"CLI_SITE": BoxRef("acme")}, files: []BoxFile{file}}
	on, off := true, false
	company := func(jira, confluence *bool) *config.Company {
		return &config.Company{Roles: []config.Role{{Name: "QA", Handle: "qa",
			Integrations: config.RoleIntegrations{
				Jira: &config.RoleJira{Enabled: jira}, Confluence: &config.RoleConfluence{Enabled: confluence},
			}}}}
	}
	for name, c := range map[string]*config.Company{
		"only the second on": company(&off, &on),
		"only the first on":  company(&on, &off),
		"both on":            company(&on, &on),
	} {
		got := boxDefaults(c, "qa", []Vendor{twoLanes})
		if len(got) != 2 || got[0].Env != "CLI_SITE" || got[0].Value != BoxRef("acme") ||
			got[1].File == nil || *got[1].File != file {
			t.Errorf("%s: defaults = %+v, want the setting and the file", name, got)
		}
	}
	if got := boxDefaults(company(&off, &off), "qa", []Vendor{twoLanes}); got != nil {
		t.Errorf("a seat with every lane off got %+v", got)
	}
}
