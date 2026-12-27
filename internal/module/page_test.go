package module

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
)

// metersPages are pages of every kind, to stand behind testdata/meter.yaml.
const metersPages = `
pages:
  home: {label: Overview, url: "https://{company.region.host}.meter.example.com/"}
  usage: {label: [Reports, Usage], url: "https://app.meter.example.com/{company.org}/usage?region={company.region}"}
  project:
    url: "https://app.meter.example.com/{company.org}/{args.project}"
    label: "{args.project}"
    paths: true
    except: [settings/*/export]
    args: {project: {from: {atlas: service}}}
  server: {label: Your server, url: "{company.own}/admin"}
`

// TestAFileNamesItsVendorsPages holds that each part of a page reaches the engine,
// whichever order the file has them in.
func TestAFileNamesItsVendorsPages(t *testing.T) {
	d := mustParse(t, append(meter(t), metersPages...))
	if len(d.Pages) != 4 {
		t.Fatalf("the pages are %+v", d.Pages)
	}
	home, usage, project := d.Pages[0], d.Pages[1], d.Pages[2]
	if home.Name != "home" || home.Host() != "{company.region.host}.meter.example.com" || home.Paths || home.Arg != nil {
		t.Errorf("the first page is %+v", home)
	}
	if len(usage.Label) != 2 || usage.Label[1].String() != "Usage" ||
		!slices.Equal(usage.Places(), []string{"company.org", "company.region"}) {
		t.Errorf("a page with a query is %+v", usage)
	}
	if project.Arg == nil || project.Arg.Name != "project" || project.Arg.Atlas != atlas.KindService || !project.Paths ||
		!slices.Equal(project.Except, []string{"settings/*/export"}) {
		t.Errorf("a page there is one for each project of is %+v", project)
	}
	var hosts []string
	for _, h := range d.PageHosts() {
		hosts = append(hosts, h.String())
	}
	if want := []string{"{company.region.host}.meter.example.com", "app.meter.example.com", "{company.own}"}; !slices.Equal(hosts, want) {
		t.Errorf("the pages are at %q, want %q", hosts, want)
	}
}

// TestAWrongPageIsRefusedWithItsLine names, for each rule about a page, one file that
// breaks it.
func TestAWrongPageIsRefusedWithItsLine(t *testing.T) {
	const project = `args: {project: {from: {atlas: service}}}`
	for name, c := range map[string]struct {
		was, is, want string
	}{
		"no address":                  {`, url: "https://{company.region.host}.meter.example.com/"`, "", `pages.home needs "url"`},
		"no label":                    {"label: Overview, ", "", `pages.home needs "label"`},
		"another scheme":              {"https://app.meter.example.com/{company.org}/usage", "http://app.meter.example.com/usage", "must begin with https://"},
		"a sign-in in front":          {"https://app.meter.example.com/{company.org}/usage", "https://x@app.meter.example.com/usage", "must begin with https://"},
		"a fragment":                  {"/usage?region={company.region}", "/usage#top", "has a #"},
		"a query without a path":      {"meter.example.com/{company.org}/usage?", "meter.example.com?", "needs a / between the host and the ?"},
		"a host that is none":         {"https://app.meter.example.com/{company.org}/usage", "https://app/{company.org}/usage", "must have a host alone in front"},
		"a host somebody types":       {"https://app.meter.example.com/{company.org}/usage", "https://{company.org}.meter.example.com/usage", "names {company.org}, which is no setting"},
		"a secret in an address":      {"/{company.org}/usage", "/{company.admin_key}/usage", "holds {company.admin_key}, a secret"},
		"a secret in a label":         {"[Reports, Usage]", `[Reports, "{company.session}"]`, "holds {company.session}, a secret"},
		"an agent's own answer":       {"/{company.org}/usage", "/{agent.handle}/usage", "names {agent.handle}"},
		"a place nobody fills":        {"/{company.org}/usage", "/{company.nobody}/usage", "names {company.nobody}, which nothing here fills"},
		"a brace of its own":          {"/{company.org}/usage", "/{{x}}/usage", "a brace that is meant as itself"},
		"a space":                     {"/{company.org}/usage", "/all usage", "only escaped"},
		"an argument of no page":      {project, "", "names {args.project}, which is none of its arguments"},
		"an argument nobody uses":     {"/{company.org}/{args.project}", "/{company.org}/all", "the address does not use it"},
		"two arguments":               {project, `args: {project: {from: {atlas: service}}, other: {from: {atlas: service}}}`, "and 1 is the most"},
		"an argument from nowhere":    {project, `args: {project: {}}`, `needs "from"`},
		"an argument with a shape":    {project, `args: {project: {from: {atlas: service}, optional: true}}`, "is not a key of the format here"},
		"an argument of no part":      {project, `args: {project: {from: {atlas: bucket}}}`, "no part of atlas.parts holds any"},
		"an argument of no setting":   {project, `args: {project: {from: {setting: nobody}}}`, "none of the company's settings"},
		"an argument of a choice":     {project, `args: {project: {from: {setting: region}}}`, "only a text and a list name what a page may be about"},
		"one name for two lists":      {`url: "{company.own}/admin"`, `url: "https://app.meter.example.com/{args.project}", args: {project: {from: {atlas: domain}}}`, "give the two different names"},
		"what no path may follow":     {"    paths: true\n", "", "has except, and no path may follow it"},
		"a path from the root":        {"settings/*/export", "/settings", "parts of a path"},
		"a first page that may lack":  {`meter.example.com/"}`, `meter.example.com/{company.org}"}`, "pages.home is the first"},
		"a first page of a thing":     {"label: Overview", `label: "{company.org}"`, "pages.home is the first"},
		"a page of no name":           {"  usage: {", "  All usage: {", "must be named in small letters"},
		"a label of too many parts":   {"[Reports, Usage]", "[A, B, C, D, E]", "and 4 is the most"},
		"a key nobody knows":          {"    paths: true\n", "    paths: true\n    opens: tab\n", "opens is not a key of the format here"},
		"a host an option can't make": {"{company.region.host}.meter.example.com/", "{company.region.nobody}.meter.example.com/", "{company.region.nobody}"},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Count(metersPages, c.was) != 1 {
				t.Fatalf("%q is not in the pages once", c.was)
			}
			_, err := Parse(append(meter(t), strings.Replace(metersPages, c.was, c.is, 1)...))
			invalid, ok := errors.AsType[*Invalid](err)
			if !ok {
				t.Fatalf("was not refused: %v", err)
			}
			at := slices.IndexFunc(invalid.Problems, func(p Problem) bool { return strings.Contains(p.String(), c.want) })
			if at < 0 {
				t.Fatalf("was refused with other words than %q:\n%v", c.want, err)
			}
			if invalid.Problems[at].Line == 0 {
				t.Errorf("names no line: %s", invalid.Problems[at])
			}
		})
	}
}
