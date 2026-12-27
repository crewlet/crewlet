package connection_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const deskPages = `
program: {protocol: 1}
atlas:
  parts:
    queues: {by: program, label: Queues, needs: Read queues, holds: [{kind: service}]}
pages:
  home: {label: Overview, url: "https://desk.example.com/"}
  keys: {label: API, url: "https://desk.example.com/{company.country}/{company.team}/{company.plan.page}"}
  queue:
    label: "{args.queue}"
    url: "https://desk.example.com/q/{args.queue}"
    args: {queue: {from: {setting: tags, atlas: service}}}
  server: {label: Your server, url: "{company.url}/admin"}
`

// A PAGE IS FILLED FROM WHAT THE COMPANY ANSWERED AND WHAT THE CONNECTION HAS: each
// reference resolved, a choice's further value, a kept value, and a value nobody can
// read left out. Mutation: fill a place with the reference's own text.
func TestWhatAConnectionsPagesAreFilledFrom(t *testing.T) {
	t.Parallel()
	on := connection.OnAtlas{atlas.KindService: {"sales", "billing"}, atlas.KindDomain: {"other.example"}}
	regional := strings.NewReplacer("page: api}", "page: desk.example.com}", "page: api-pro}",
		"page: pro.desk.example.com}").Replace(moduletest.Desk) + "pages:\n  home: {label: Overview, url: \"https://{company.plan.page}/\"}\n"
	for name, c := range map[string]struct {
		definition, settings string
		held                 variables
		on                   connection.OnAtlas
		want                 map[string][]string
	}{
		"all of them": {moduletest.Desk + deskPages,
			`{url: "https://Desk.acme.example/base/", plan: pro, country: "${LAND}", tags: [vip, billing, "${GONE}"]}`,
			variables{"LAND": "nl", "MODULE_DESK__TEAM": "Blue team"}, on, map[string][]string{
				"company.country": {"nl"}, "company.team": {"Blue team"}, "company.plan.page": {"api-pro"},
				"company.url": {"Desk.acme.example/base"}, "args.queue": {"billing", "sales", "vip"}}},
		"nothing to read": {moduletest.Desk + deskPages, `{url: "http://desk.internal.example", country: "${LAND}"}`, nil, nil,
			map[string][]string{"company.plan.page": {"api"}}},
		"a region's own host": {regional, "{plan: pro}", nil, nil,
			map[string][]string{"company.plan.page": {"pro.desk.example.com"}}},
	} {
		got := connected(t, c.definition, "integrations: {desk: {settings: "+c.settings+"}}\n").PageValues(c.held.read, c.on)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if !connected(t, moduletest.Desk+deskPages, "").PagesOnAtlas() || connected(t, moduletest.Desk, "").PagesOnAtlas() {
		t.Error("whether a page is one for each of something on the atlas is wrong")
	}
}
