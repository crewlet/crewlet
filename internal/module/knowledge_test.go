package module

import (
	"slices"
	"strings"
	"testing"
)

// holding is testdata/tracker.yaml with a program that searches and reads its pages.
const holding = `
program: {protocol: 1}
jobs:
  knowledge:
    by: program
    pages: "https://{company.workspace}.tracker.example.com/{space}/{id}"
`

// TestLinksToPagesAreOfTheCompanysOwnSite holds the address of a page to the answers it
// names, and what it is shown as to what stands in it.
func TestLinksToPagesAreOfTheCompanysOwnSite(t *testing.T) {
	const site = "https://acme.tracker.example.com"
	acme := func(place string) (any, bool, error) { return "acme", place == "company.workspace", nil }
	for name, c := range map[string]struct{ was, is, address, shown string }{
		"by its space": {"", "", site + "/{space}/{id}", "{space} page {id}"},
		"by itself":    {"/{space}/{id}", "/p/{id}", site + "/p/{id}", "page {id}"},
	} {
		d := mustParse(t, tracking(t, holding, c.was, c.is))
		if d.Jobs.Knowledge == nil {
			t.Fatalf("%s: the file has no job", name)
		}
		if _, forms := d.Jobs.Knowledge.Forms(acme); !slices.Equal(forms, []Form{{Address: c.address, Shown: c.shown}}) {
			t.Errorf("%s they are %+v", name, forms)
		}
		if _, forms := d.Jobs.Knowledge.Forms(func(string) (any, bool, error) { return nil, false, nil }); forms != nil {
			t.Errorf("before the workspace is known they are %+v", forms)
		}
	}
	d := mustParse(t, tracking(t, "\nprogram: {protocol: 1}\njobs:\n  knowledge: {by: program}\n", "", ""))
	if base, forms := d.Jobs.Knowledge.Forms(acme); base != "" || forms != nil {
		t.Errorf("without an address they are %q %+v", base, forms)
	}
}

// TestAWrongWikiIsRefusedWithItsLine names, for each rule about the job and about an event
// that tells of a page, one file that breaks it.
func TestAWrongWikiIsRefusedWithItsLine(t *testing.T) {
	const address = `"https://{company.workspace}.tracker.example.com/{space}/{id}"`
	for name, c := range map[string]struct{ job, was, is, want string }{
		"one that says nothing": {"\njobs:\n  knowledge: {}\n", "", "", `needs "by"`},
		"no program to ask":     {"\njobs:\n  knowledge: {by: program}\n", "", "", "the file has none: add program"},
		"no id":                 {holding, "/{space}/{id}", "/{space}", "needs {id} once, alone between two slashes"},
		"two spaces":            {holding, "/{space}/{id}", "/{space}/{space}/{id}", "needs {space} once, alone between two slashes"},
		"half a part":           {holding, "/{space}/{id}", "/s-{space}/{id}", "needs {space} once, alone between two slashes"},
		"a query":               {holding, "/{space}/{id}", "/{space}?page={id}", "has a query"},
		"anybody's pages":       {holding, address, `"https://tracker.example.com/{space}/{id}"`, "anybody's page would look like one of the company's"},
		"a key of an item's":    {holding, "/{space}/{id}", "/{space}/{key}/{id}", "names {key}, which nothing here fills"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tracking(t, c.job, c.was, c.is))
			if err == nil {
				t.Fatal("it was taken")
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "line ") {
				t.Errorf("the refusal is\n%v\nwant %q with its line", err, c.want)
			}
		})
	}
}

// TestAnEventTellsOfAPageThatIsAnother holds what an event tells of a page to a module that
// keeps the company's, and to the page's id: the engine reads it back by that.
func TestAnEventTellsOfAPageThatIsAnother(t *testing.T) {
	const events, moved = "  events:\n", "    - {when: {type: page.moved}, did: A page was moved, tells: {page: {id: page.id, space: page.space}}}\n"
	told := mustParse(t, tracking(t, holding, events, events+moved)).Webhook.Events[0].Tells.Page
	if told == nil || told.ID.String() != "page.id" || told.Space.String() != "page.space" {
		t.Fatalf("the event tells %+v", told)
	}
	mustParse(t, tracking(t, holding, events, events+strings.Replace(moved, ", space: page.space", "", 1)))
	for name, c := range map[string]struct{ job, event, want string }{
		"of a page without its id":   {holding, strings.Replace(moved, "id: page.id, ", "", 1), `needs "id"`},
		"of a page of another app's": {"", moved, "the module keeps no pages for the company: add jobs.knowledge"},
	} {
		if _, err := Parse(tracking(t, c.job, events, events+c.event)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the refusal is %v, want %q", name, err, c.want)
		}
	}
}

// TestAWikiMayBeLookedAtAsTheAgents holds a file that says how its program looks to a job it
// looks for.
func TestAWikiMayBeLookedAtAsTheAgents(t *testing.T) {
	d := mustParse(t, tracking(t, strings.Replace(holding, "{protocol: 1}", "{protocol: 1, looks_as: agents}", 1), "", ""))
	if !d.Program.AsAgents {
		t.Error("it looks as the company")
	}
}
