package module

import (
	"slices"
	"strings"
	"testing"
)

// kept is a tracker whose program says which projects there are, on testdata/tracker.yaml.
const kept = `
jobs:
  tracker:
    items: "https://{company.workspace}.tracker.example.com/browse/{key}"
`

// tracking is testdata/tracker.yaml with a job behind it, and with one passage replaced.
func tracking(t *testing.T, job, was, is string) []byte {
	t.Helper()
	file := string(replaced(t, "testdata/tracker.yaml")) + job
	if was != "" {
		if n := strings.Count(file, was); n != 1 {
			t.Fatalf("%q stands in the definition %d times, and a case replaces one place", was, n)
		}
		file = strings.Replace(file, was, is, 1)
	}
	return []byte(file)
}

// TestLinksToWorkAreOfTheCompanysOwnSite holds the address of an item to the answers it
// names: none is drawn before they are there.
func TestLinksToWorkAreOfTheCompanysOwnSite(t *testing.T) {
	d := mustParse(t, tracking(t, kept, "", ""))
	if d.Jobs.Tracker == nil || d.Jobs.Tracker.Projects {
		t.Fatalf("the job is %+v, want one that asks its program nothing", d.Jobs.Tracker)
	}
	base, forms := d.Jobs.Tracker.Forms(func(place string) (any, bool, error) { return "acme", place == "company.workspace", nil })
	if want := []Form{{Address: "https://acme.tracker.example.com/browse/{key}", Shown: "{key}"}}; !slices.Equal(forms, want) ||
		base != "https://acme.tracker.example.com/browse" {
		t.Errorf("under %q they are %+v, want %+v", base, forms, want)
	}
	if _, forms := d.Jobs.Tracker.Forms(func(string) (any, bool, error) { return nil, false, nil }); forms != nil {
		t.Errorf("before the workspace is known they are %+v", forms)
	}
}

// TestAWrongTrackerIsRefusedWithItsLine names, for each rule about the job, one file that
// breaks it.
func TestAWrongTrackerIsRefusedWithItsLine(t *testing.T) {
	const address = `"https://{company.workspace}.tracker.example.com/browse/{key}"`
	for name, c := range map[string]struct{ job, was, is, want string }{
		"one that says nothing": {"\njobs:\n  tracker: {}\n", "", "", "says nothing of the work there"},
		"no program to ask":     {"\njobs:\n  tracker: {by: program}\n", "", "", "the file has none: add program"},
		"by a word":             {"\njobs:\n  tracker: {by: hand}\n", "", "", `is "hand": choose "program"`},
		"looked at as the agents": {strings.Replace(kept, "\njobs:", "\nprogram: {protocol: 1, looks_as: agents}\njobs:", 1),
			", echo: challenge}\n", ", echo: challenge}\n  missed: {by: program, horizon: 72h}\n", "program.looks_as is how it looks at things"},
		"no key":          {kept, "/browse/{key}", "/browse", "needs {key} once, alone between two slashes"},
		"two keys":        {kept, "/browse/{key}", "/{key}/{key}", "needs {key} once, alone between two slashes"},
		"half a part":     {kept, "/browse/{key}", "/browse/i-{key}", "needs {key} once, alone between two slashes"},
		"a query":         {kept, "/browse/{key}", "/browse?item={key}", "has a query"},
		"anybody's items": {kept, address, `"https://tracker.example.com/browse/{key}"`, "is the same for every customer"},
		"another's place": {kept, "/browse/{key}", "/browse/{number}/{key}", "names {number}, which nothing here fills"},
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

// TestATrackerWithoutWorkIsRefused holds the job to an event that says which item it is
// about: without one no turn is charged to the work it was for.
func TestATrackerWithoutWorkIsRefused(t *testing.T) {
	file := string(tracking(t, kept, "", ""))
	var lines []string
	for line := range strings.Lines(file) {
		if !strings.HasPrefix(strings.TrimSpace(line), "work:") {
			lines = append(lines, line)
		}
	}
	quiet := strings.Join(lines, "")
	if quiet == file {
		t.Fatal("the tracker's file has no line that begins with work:, so this holds nothing")
	}
	if _, err := Parse([]byte(quiet)); err == nil || !strings.Contains(err.Error(), "no event says which item it is about") {
		t.Errorf("it says %v", err)
	}
}
