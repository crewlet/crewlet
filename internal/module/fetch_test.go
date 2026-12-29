package module

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestWhatIsFetchedStandsWhereItMay names one file for each place where nothing that the
// program fetched can be read, and for each event it is asked about to no end.
func TestWhatIsFetchedStandsWhereItMay(t *testing.T) {
	raw, err := os.ReadFile("testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const (
		fetch = "      fetch: {by: program}\n"
		who   = "      by: nobody\n      about: note.id\n"
		tags  = `{mention: tags, as: "agent:{handle}", because: The note is tagged with you}`
	)
	for name, c := range map[string]struct{ old, new, want string }{
		"an event that fetches nothing": {fetch, "", "webhook.events[1].title[0] reads what the program fetched, and nothing is for this event"},
		"which event it is":             {"when: {type: note.added}", "when: {fetched.kind: note}", "asked only once the event is known"},
		"who acted":                     {who, "      by: fetched.writer\n      about: note.id\n", "who acted has to stand in the delivery"},
		"who acted, beside a name":      {who, "      by: {account: fetched.writer, name: note.by}\n      about: note.id\n", "who acted has to stand in the delivery"},
		"what the engine is told": {fetch, fetch + "      tells: {change: {address: fetched.url, state: merged}}\n",
			"takes this from the delivery before anything is fetched"},
		"the id of a delivery":   {"  id: id\n", "  id: fetched.id\n", "webhook.id reads what the program fetched, and only an event has that"},
		"a tool's answer":        {"    args: {month: {about: \"The month, such as 2026-11\"}}\n    by: program\n    writes: false\n", "    get: https://api.meter.example.com/v1/me\n    answer: {used: fetched.used}\n", "only an event has that"},
		"no name":                {"text: fetched.note.text", `text: "fetched."`, "names nothing that was fetched"},
		"another than a program": {fetch, "      fetch: {by: ada}\n", "webhook.events[1].fetch.by"},
		"an event that reads nothing of it": {string(raw[strings.Index(string(raw), "        - {mention: fetched.note.text"):strings.Index(string(raw), "\ntools:")]),
			"        - " + tags + "\n" + who, "webhook.events[1].fetch is read by nothing"},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Count(string(raw), c.old) != 1 {
				t.Fatalf("%q does not stand in the file once", c.old)
			}
			_, err := Parse([]byte(strings.Replace(string(raw), c.old, c.new, 1)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("it is told %v, want %q", err, c.want)
			}
		})
	}
	d, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Webhook.Fetches() || d.Webhook.Events[0].Fetch != "" || !slices.Equal(d.Webhook.Headers, []string{"X-Meter-Region"}) {
		t.Errorf("the webhook fetches %t, for its first event by %q, and reads the headers %q", d.Webhook.Fetches(), d.Webhook.Events[0].Fetch, d.Webhook.Headers)
	}
}

// TestAPathIntoWhatWasFetched reads that and nothing of the message, whose own key of the
// name stays in reach.
func TestAPathIntoWhatWasFetched(t *testing.T) {
	d := Doc{Body: Decode(`{"fetched": {"a": "the message's"}, "body": {"a": 1}}`), Fetched: Decode(`{"a": "fetched", "body": {"b": [{"c": 12345678901234567890}]}, "none": {}}`)}
	for path, want := range map[string]string{
		"fetched.a": "fetched", "fetched.body.b[].c": "12345678901234567890", "body.fetched.a": "the message's", "body.body.a": "1", "fetched.b": "",
	} {
		p, err := ParsePath(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := p.First(d); got != want || p.There(d) != (want != "") {
			t.Errorf("%s is %q, and there: %t", path, got, p.There(d))
		}
		if got, ok := p.First(Doc{Body: d.Body}); strings.HasPrefix(path, "fetched.") && ok {
			t.Errorf("with nothing fetched %s is %q", path, got)
		}
	}
	if p, err := ParsePath("fetched.none"); err != nil || p.There(d) {
		t.Errorf("an empty object is there: %v", err)
	}
}
