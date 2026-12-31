package deliver_test

import (
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

func doc(t *testing.T, w *module.Webhook, body string, header ...string) module.Doc {
	t.Helper()
	d, err := deliver.Delivery{Body: []byte(body), Header: headers(header...)}.Doc(w.Proof)
	if err != nil {
		t.Fatalf("the delivery cannot be read: %v", err)
	}
	return d
}

// TestAMessageWithTwoMeaningsIsRefused is every body that is not one JSON
// object or list which all readers read alike.
func TestAMessageWithTwoMeaningsIsRefused(t *testing.T) {
	t.Parallel()
	p := tracker(t).Webhook.Proof
	for name, body := range map[string]string{
		"nothing":                 "",
		"no JSON":                 "a=1&b=2",
		"half an object":          `{"a": 1`,
		"a word":                  `"ping"`,
		"null":                    `null`,
		"two objects":             `{"a": 1} {"a": 2}`,
		"a key twice":             `{"user": 1, "user": 2}`,
		"a key twice, written so": `{"user": 1, "\u0075ser": 2}`,
		"a key twice, deep":       `{"a": [{"user": 1, "user": 2}]}`,
	} {
		if _, err := (deliver.Delivery{Body: []byte(body)}).Doc(p); !errors.Is(err, deliver.ErrMalformed) {
			t.Errorf("%s is read: %v", name, err)
		}
	}
	for name, body := range map[string]string{
		"an object": `{"a": 1}`, "a list": `[{"a": 1}, {"a": 2}]`, "a letter cut in two": "{\"a\": \"caf\xc3\"}",
	} {
		if _, err := (deliver.Delivery{Body: []byte(body)}).Doc(p); err != nil {
			t.Errorf("%s is refused: %v", name, err)
		}
	}
}

// TestAKeptDeliveryIsReadAsItCame holds what the event log has of a delivery to all that a
// file may read of one: its body, and the words in its headers and its address.
func TestAKeptDeliveryIsReadAsItCame(t *testing.T) {
	t.Parallel()
	d := deliver.Kept(types.RawWebhook{BodyRaw: []byte(`{"a": 1}`), Headers: map[string]string{"x-event": "merged"},
		Query: map[string]string{"team": "core"}})
	if string(d.Body) != `{"a": 1}` || d.Header.Get("X-Event") != "merged" || d.Query.Get("team") != "core" {
		t.Errorf("it is read as %+v", d)
	}
}

var crew = deliver.Company{
	Agents: []deliver.Agent{
		{Handle: "ana", IDs: []string{"101", "legacy-1"}, Name: "Ana"},
		{Handle: "ben", IDs: []string{"102"}, Name: "ben"},
		{Handle: "cleo", IDs: []string{"123456789012345678"}, Name: "cleo"},
		{Handle: "dan"},
	},
	Setting: func(place string) (string, bool) { return "cleo", place == "company.triage" },
}

func read(t *testing.T, w *module.Webhook, body string) deliver.Reading {
	t.Helper()
	r, ok := deliver.Read(w, doc(t, w, body, "X-Tracker-Delivery", "d-1"))
	if !ok {
		t.Fatalf("no event fits %s", body)
	}
	return r
}

// TestAnEventSaysWhatItsFileSays reads one comment whole.
func TestAnEventSaysWhatItsFileSays(t *testing.T) {
	t.Parallel()
	w := tracker(t).Webhook
	r := read(t, w, `{"type": "comment", "action": "created", "created_at": "2026-12-26T21:00:00+01:00",
		"project": {"key": "ENG"},
		"issue": {"number": 7, "id": 123456789012345678, "title": "", "url": "https://acme.tracker.example.com/7"},
		"comment": {"body": "@ana please look", "user": {"id": 900, "login": "zoe"}}}`)
	got := map[string]string{
		"did": r.Event.Did, "id": r.ID, "at": r.At.Format(time.RFC3339), "by": r.By, "about": r.About,
		"link": r.Link, "text": r.Text, "writer": r.Writer, "with": r.Answer.With,
	}
	want := map[string]string{
		"did": "Somebody commented", "id": "d-1", "at": "2026-12-26T20:00:00Z", "by": "900", "about": "ENG#7",
		"link": "https://acme.tracker.example.com/7", "text": "@ana please look", "writer": "900", "with": "comment",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if args := []deliver.Fact{{Name: "issue", Value: "123456789012345678"}}; !reflect.DeepEqual(r.Answer.Args, args) {
		t.Errorf("the answer's arguments are %v, want %v", r.Answer.Args, args)
	}
	if work := (deliver.WorkItem{ID: "123456789012345678", Key: "ENG-7", Project: "ENG"}); r.Work != work {
		t.Errorf("it is about %+v, want %+v", r.Work, work)
	}
	if r.Comment == nil || *r.Comment != (deliver.Comment{}) {
		t.Errorf("a comment on the whole issue is on %+v", r.Comment)
	}
	for stands, want := range map[string]deliver.Comment{
		`"file": "a.go", "line": 7`: {Part: "a.go:7"}, `"file": "a.go", "on_a_line": true`: {Unnamed: true},
	} {
		on := read(t, w, `{"type": "comment", "action": "created", "comment": {"body": "look", "user": {"id": 900}, `+stands+`}}`)
		if on.Comment == nil || *on.Comment != want {
			t.Errorf("a comment is on %+v, want %+v", on.Comment, want)
		}
	}
	says := tracker(t, `      comment: {part: "{comment.file}:{comment.line}", unnamed: {comment.on_a_line: true}}`, "      comment: true").Webhook
	if on := read(t, says, `{"type": "comment", "action": "created", "comment": {"body": "look", "user": {"id": 900}}}`); on.Comment == nil ||
		*on.Comment != (deliver.Comment{}) {
		t.Errorf("a comment whose file says no more is on %+v", on.Comment)
	}
	if r.Commit != "" {
		t.Errorf("a comment is about the commit %q", r.Commit)
	}
	if failed := read(t, w, `{"type": "build", "build": {"result": "failed", "commit": "4a6357db"}}`); failed.Commit != "4a6357db" {
		t.Errorf("a failed build is of the commit %q, want it as the delivery has it", failed.Commit)
	}
	if opened := read(t, w, `{"type": "issue", "action": "opened", "actor": {"id": 900}, "issue": {"author": {"id": 901}}}`); opened.By != "900" || opened.ByName != "" || opened.Writer != "901" {
		t.Errorf("an issue is opened by %q (%q), and its text is by %q", opened.By, opened.ByName, opened.Writer)
	}
	if named := read(t, w, `{"type": "issue", "action": "opened", "actor": {"id": 900, "name": "Zoe"}}`); named.By != "900" || named.ByName != "Zoe" {
		t.Errorf("an issue is opened by %q, who goes by %q", named.By, named.ByName)
	}
	fetched := tracker(t, "\ncompany:\n", "\nprogram:\n  protocol: 1\n\ncompany:\n", "      did: An issue was opened\n", "      did: An issue was opened\n      fetch: {by: program}\n",
		"{account: actor.id, name: actor.name}", "{account: actor.id, name: fetched.name}").Webhook
	d := doc(t, fetched, `{"type": "issue", "action": "opened", "actor": {"id": 900}}`)
	d.Fetched = map[string]any{"name": "Zoe"}
	if late, ok := deliver.Read(fetched, d); !ok || late.By != "900" || late.ByName != "Zoe" {
		t.Errorf("with the name looked up an issue is opened by %q, who goes by %q", late.By, late.ByName)
	}
}

// WHERE A MESSAGE STANDS DECIDES WHAT IT BELONGS TO: a thread is one conversation, begun by
// the message that it is under, and a direct message's channel is one whole. Messages of two
// threads there are answered in two places, so they are handled apart.
func TestAChatMessageBelongsToItsThread(t *testing.T) {
	t.Parallel()
	threads, err := module.Parse([]byte(moduletest.Lounge))
	if err != nil {
		t.Fatal(err)
	}
	flat, err := module.Parse([]byte(strings.NewReplacer(", thread: thread", "", `, thread: "{args.thread}"`, "",
		"    thread: {by: program}\n", "").Replace(moduletest.Lounge)))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		d                           *module.Definition
		body                        string
		conversation, batch, anchor string
		under                       string
	}{
		"one that stands alone": {threads, `"type": "message", "channel": "C-1", "message": "2.0"`, "C-1:2.0", "C-1:2.0", "2.0", ""},
		"a reply":               {threads, `"type": "message", "channel": "C-1", "message": "2.5", "thread": "2.0"`, "C-1:2.0", "C-1:2.0", "2.0", "2.0"},
		"one under itself":      {threads, `"type": "message", "channel": "C-1", "message": "2.0", "thread": "2.0"`, "C-1:2.0", "C-1:2.0", "2.0", ""},
		"a direct one":          {threads, `"direct": true, "channel": "D-1", "message": "2.0"`, "D-1", "D-1", "2.0", ""},
		"a direct one's reply":  {threads, `"direct": true, "channel": "D-1", "message": "2.5", "thread": "2.0"`, "D-1", "D-1:2.0", "2.0", "2.0"},
		"without threads":       {flat, `"type": "message", "channel": "C-1", "message": "2.0"`, "C-1", "C-1", "C-1", ""},
		"direct, without them":  {flat, `"direct": true, "channel": "D-1", "message": "2.0"`, "D-1", "D-1", "D-1", ""},
	} {
		r := read(t, c.d.Webhook, "{"+c.body+"}")
		if r.Chat == nil {
			t.Errorf("%s: it stands nowhere", name)
			continue
		}
		if got := r.Chat; got.Conversation() != c.conversation || r.About != c.conversation || got.Batch() != c.batch || got.Anchor() != c.anchor || got.Thread != c.under {
			t.Errorf("%s: it is under %q, belongs to %q (%q), is handled with %q and answered under %q; want %q, %q, %q and %q", name,
				got.Thread, got.Conversation(), r.About, got.Batch(), got.Anchor(), c.under, c.conversation, c.batch, c.anchor)
		}
	}
	for name, body := range map[string]string{
		"without a channel": `{"type": "message", "message": "2.0", "thread": "2.0"}`,
		"without its id":    `{"type": "message", "channel": "C-1", "thread": "2.0"}`,
	} {
		if r := read(t, threads.Webhook, body); r.Chat != nil || r.About != "" {
			t.Errorf("%s: it stands at %+v and is about %q", name, r.Chat, r.About)
		}
	}
	if r := read(t, tracker(t).Webhook, `{"type": "comment", "action": "created"}`); r.Chat != nil {
		t.Errorf("a comment stands in the chat, at %+v", r.Chat)
	}
}

// TestADeliverySaysWhenAtAPlaceOfItsOwn holds that each kind of event may say it at
// another place, and that one which says none, a day alone or something else says no instant.
func TestADeliverySaysWhenAtAPlaceOfItsOwn(t *testing.T) {
	t.Parallel()
	w := tracker(t).Webhook
	sent, edited := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC), time.Date(2026, 12, 27, 9, 30, 0, 0, time.UTC)
	for body, want := range map[string]time.Time{
		`"created_at": "2026-12-26T20:00:00Z"`:                                                   sent,
		`"created_at": "2026-12-26T20:00:00Z", "comment": {"edited_at": "2026-12-27T09:30:00Z"}`: edited,
		`"created_at": "2026-12-26T20:00:00Z", "comment": {"edited_at": null}`:                   sent,
		`"comment": {"body": "hello"}`:                                                           {},
		`"comment": {"edited_at": "soon"}`:                                                       {},
		`"created_at": "2026-12-26"`:                                                             {},
	} {
		if got := read(t, w, `{"type": "comment", "action": "created", `+body+`}`).At; !got.Equal(want) {
			t.Errorf("%s happened at %s, want %s", body, got, want)
		}
	}
}

// TestAnItemIsNamedByItsIDOrNotAtAll holds that a turn is never charged to a key,
// which another item may have once this one moves.
func TestAnItemIsNamedByItsIDOrNotAtAll(t *testing.T) {
	t.Parallel()
	w := tracker(t).Webhook
	for name, c := range map[string]struct {
		body string
		want deliver.WorkItem
	}{
		"a key alone":  {`"project": {"key": "ENG"}, "issue": {"number": 7}`, deliver.WorkItem{}},
		"an empty id":  {`"project": {"key": "ENG"}, "issue": {"number": 7, "id": ""}`, deliver.WorkItem{}},
		"an id alone":  {`"issue": {"id": "i-7"}`, deliver.WorkItem{ID: "i-7"}},
		"half the key": {`"issue": {"id": "i-7", "number": 7}`, deliver.WorkItem{ID: "i-7"}},
	} {
		if got := read(t, w, `{"type": "comment", "action": "created", `+c.body+`}`).Work; got != c.want {
			t.Errorf("%s: it is about %+v, want %+v", name, got, c.want)
		}
	}
	if got := read(t, w, `{"type": "audit", "audit": {"id": "a-1"}}`).Work; got != (deliver.WorkItem{}) {
		t.Errorf("an event about no item is about %+v", got)
	}
}

// WHICH PAGE OF THE WIKI IS ANOTHER THAN IT WAS, and which space an event is about, since
// one of the tool skills' own space wakes nobody.
func TestAnEventSaysWhichPageItIsAbout(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Shelf))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		body      string
		id, space string
		told, in  bool
	}{
		"one that was changed":   {`{"type": "page_changed", "page": {"id": "7", "space": "ts"}}`, "7", "ts", true, true},
		"in another space":       {`{"type": "page_changed", "page": {"id": "7", "space": "ENG"}}`, "7", "ENG", true, false},
		"moved to nobody knows":  {`{"type": "page_moved", "page": {"id": "7"}}`, "7", "", true, false},
		"changed, and not which": {`{"type": "page_changed", "page": {"space": "TS"}}`, "", "TS", false, true},
		"a comment on one":       {`{"type": "comment", "page": {"id": "7", "space": "TS"}}`, "", "", false, true},
	} {
		r := read(t, d.Webhook, c.body)
		if id, space, told := r.Page(); id != c.id || space != c.space || told != c.told {
			t.Errorf("%s: the page is %q in %q (%v), want %q in %q (%v)", name, id, space, told, c.id, c.space, c.told)
		}
		if r.In("TS") != c.in || r.In("") {
			t.Errorf("%s: in the space it is %v, want %v, and in none %v", name, r.In("TS"), c.in, r.In(""))
		}
	}
	// An event that wakes nobody for a space says which it is all the same.
	quiet, err := module.Parse([]byte(strings.Replace(moduletest.Shelf, "tells: {page: {id: page.id}}", "tells: {page: {id: page.id, space: page.space}}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if r := read(t, quiet.Webhook, `{"type": "page_moved", "page": {"id": "7", "space": "ts"}}`); !r.In("TS") || r.In("ENG") {
		t.Errorf("a page that moved into the space is in it %v, and in another %v", r.In("TS"), r.In("ENG"))
	}
}

// TestADeliveryThatIsNoEventIsOrdinary holds that what a module has no use
// for is neither an error nor the nearest event.
func TestADeliveryThatIsNoEventIsOrdinary(t *testing.T) {
	t.Parallel()
	w := tracker(t).Webhook
	for _, body := range []string{
		`{}`, `[]`, `{"type": "star"}`, `{"type": "comment", "action": "deleted"}`,
		`{"type": "issue", "action": "opened", "issue": {"state": "closed"}}`,
		`{"type": "issue", "action": "opened", "issue": {"state": "open", "draft": false}}`,
	} {
		if r, ok := deliver.Read(w, doc(t, w, body)); ok {
			t.Errorf("%s is read as %q", body, r.Event.Did)
		}
	}
}

// TestAThingWithHalfItsNameHasNone holds that events are never grouped under a
// name that is another thing's too.
func TestAThingWithHalfItsNameHasNone(t *testing.T) {
	t.Parallel()
	r := read(t, tracker(t).Webhook, `{"type": "comment", "action": "created", "issue": {"number": 7}}`)
	if r.About != "" {
		t.Errorf("an issue of no project is grouped as %q", r.About)
	}
}

// TestWhomAnEventWakes is the rules of `for`, one delivery each.
func TestWhomAnEventWakes(t *testing.T) {
	t.Parallel()
	const (
		comment = `{"type": "comment", "action": "created", `
		issue   = `{"type": "issue", "action": "edited", `
		named   = "You were named"
		tagged  = "The issue is labelled with you"
		given   = "You were assigned"
		orphan  = "Nobody owns it"
	)
	cases := map[string]struct {
		body      string
		followers []deliver.Follower
		want      []deliver.Wake
	}{
		"nobody": {body: comment + `"comment": {"body": "looks good"}}`},
		"two, with a reason each": {
			body: comment + `"comment": {"body": "@ana see this"}, "issue": {"labels": ["bug", "agent:dan"]}}`,
			want: []deliver.Wake{{Handle: "ana", Because: named, Waits: true, Joins: true}, {Handle: "dan", Entry: 1, Because: tagged, Joins: true}},
		},
		"one named twice, for the first reason": {
			body: comment + `"comment": {"body": "@ben"}, "issue": {"labels": ["agent:ben"]}}`,
			want: []deliver.Wake{{Handle: "ben", Because: named, Waits: true, Joins: true}},
		},
		"an edit that names one more": {
			body: comment + `"comment": {"body": "@ana and @ben"}, "was": {"body": "@ana"}}`,
			want: []deliver.Wake{{Handle: "ben", Because: named, Waits: true, Joins: true}},
		},
		"those already there": {
			body:      comment + `"comment": {"body": "@ana"}}`,
			followers: []deliver.Follower{{Handle: "ana", Awaited: true}, {Handle: "ben"}, {Handle: "gone"}},
			want:      []deliver.Wake{{Handle: "ana", Because: named, Waits: true, Joins: true}, {Handle: "ben", Entry: 2}},
		},
		"by an id it had before": {
			body: issue + `"issue": {"assignees": [{"id": "legacy-1"}]}}`,
			want: []deliver.Wake{{Handle: "ana", Because: given, Waits: true, Joins: true}},
		},
		"by an id of eighteen digits, and not its neighbour": {
			body: issue + `"issue": {"assignees": [{"id": 123456789012345679}, {"id": 123456789012345678}]}}`,
			want: []deliver.Wake{{Handle: "cleo", Because: given, Waits: true, Joins: true}},
		},
		"one more assigned": {
			body: issue + `"issue": {"assignees": [{"id": 101}, {"id": 102}]}, "was": {"assignees": [{"id": 101}]}}`,
			want: []deliver.Wake{{Handle: "ben", Because: given, Waits: true, Joins: true}},
		},
		"nobody owns it": {
			body: issue + `"issue": {"assignees": []}}`,
			want: []deliver.Wake{{Handle: "cleo", Entry: 1, Because: orphan, Joins: true}},
		},
		"only strangers own it": {
			body: issue + `"issue": {"assignees": [{"id": 555}]}}`,
			want: []deliver.Wake{{Handle: "cleo", Entry: 1, Because: orphan, Joins: true}},
		},
	}
	w := tracker(t).Webhook
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			company := crew
			company.Followers = c.followers
			if got := read(t, w, c.body).Wakes(company); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// TestALeadIsNamedByWhatTheirUnitHas holds that a project and a page space reach the
// agent whose unit has them, and nobody where a person has them or no unit does.
func TestALeadIsNamedByWhatTheirUnitHas(t *testing.T) {
	t.Parallel()
	const issue = `{"type": "issue", "action": "opened", `
	has := func(leads map[string]string) func(string) string {
		return func(key string) string { return leads[key] }
	}
	company := crew
	company.Setting = nil // nobody chosen for an issue that nobody owns
	company.ProjectLead = has(map[string]string{"ENG": "ben", "OPS": "pat-founder"})
	company.SpaceLead = has(map[string]string{"HANDBOOK": "ana", "ENG": "cleo"})
	for name, c := range map[string]struct {
		body string
		want []deliver.Wake
	}{
		"a project an agent leads": {issue + `"project": {"key": "ENG"}}`,
			[]deliver.Wake{{Handle: "ben", Entry: 2, Because: "It is in your unit's project"}}},
		"one a person leads": {issue + `"project": {"key": "OPS"}}`, nil},
		"one nobody has":     {issue + `"project": {"key": "WEB"}}`, nil},
		"no project":         {issue + `"issue": {"title": "New"}}`, nil},
		"one somebody is on": {issue + `"project": {"key": "ENG"}, "issue": {"assignees": [{"id": 101}]}}`,
			[]deliver.Wake{{Handle: "ana", Because: "You were assigned", Waits: true, Joins: true}}},
		"a page space, and not the project of its name": {`{"type": "page", "page": {"space": {"key": "ENG"}}}`,
			[]deliver.Wake{{Handle: "cleo", Because: "It is in your unit's space"}}},
	} {
		if got := read(t, tracker(t).Webhook, c.body).Wakes(company); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
	if got := read(t, tracker(t).Webhook, issue+`"project": {"key": "ENG"}}`).Wakes(deliver.Company{Agents: crew.Agents}); got != nil {
		t.Errorf("a company that names no leads wakes %+v", got)
	}
}

// TestAPersonWhoIsNamedSparesTheLead holds that an entry for want of anybody names nobody
// where an earlier one names a person of the company, who isn't woken by it either.
func TestAPersonWhoIsNamedSparesTheLead(t *testing.T) {
	t.Parallel()
	const (
		issue   = `{"type": "issue", "action": "edited", "project": {"key": "ENG"}, `
		comment = `{"type": "comment", "action": "created", "comment": {"body": `
	)
	w := tracker(t, "- {followers: true}", "- {followers: true}\n        - {agent: \"{company.triage}\", otherwise: true}").Webhook
	company := crew
	company.People = []string{"u-pat", "u-max"}
	company.Account = strings.ToLower
	company.ProjectLead = func(string) string { return "ben" }
	for name, c := range map[string]struct {
		body  string
		wakes string
	}{
		"has the issue":                    {issue + `"issue": {"assignees": [{"id": "u-pat"}]}}`, ""},
		"has it, in another case":          {issue + `"issue": {"assignees": [{"id": "U-Pat"}]}}`, ""},
		"took it, and is who acted":        {issue + `"actor": {"id": "u-pat"}, "issue": {"assignees": [{"id": "u-pat"}]}}`, ""},
		"has it beside a stranger":         {issue + `"issue": {"assignees": [{"id": "u-zoe"}, {"id": "u-max"}]}}`, ""},
		"has it beside an agent":           {issue + `"issue": {"assignees": [{"id": "u-pat"}, {"id": "101"}]}}`, "ana"},
		"had it before, and is not added":  {issue + `"issue": {"assignees": [{"id": "u-pat"}]}, "was": {"assignees": [{"id": "U-PAT"}]}}`, "cleo"},
		"acted, and nobody has it":         {issue + `"actor": {"id": "u-pat"}, "issue": {"assignees": []}}`, "cleo"},
		"a stranger, whom nobody wrote":    {issue + `"issue": {"assignees": [{"id": "u-zoe"}]}}`, "cleo"},
		"is mentioned":                     {comment + `"@u-Pat please look"}}`, ""},
		"was mentioned before the edit":    {comment + `"@u-pat please look"}, "was": {"body": "@u-pat"}}`, "cleo"},
		"is part of another's name":        {comment + `"@u-pattern please look"}}`, "cleo"},
		"is mentioned as only an agent is": {comment + `"look"}, "issue": {"labels": ["agent:u-pat"]}}`, "cleo"},
	} {
		var woken []string
		for _, wake := range read(t, w, c.body).Wakes(company) {
			woken = append(woken, wake.Handle)
		}
		// Of two entries for want of anybody the first names cleo, so ben is named by none.
		if got := strings.Join(woken, " "); got != c.wakes {
			t.Errorf("a person %s: it wakes %q, want %q", name, got, c.wakes)
		}
	}
	company.Setting = nil // Now the first of the two names nobody, and the second has its turn.
	if got := read(t, w, issue+`"issue": {"assignees": [{"id": "u-pat"}]}}`).Wakes(company); got != nil {
		t.Errorf("the second entry for want of anybody wakes %+v beside a person", got)
	}
	if got := read(t, w, issue+`"issue": {"assignees": []}}`).Wakes(company); len(got) != 1 || got[0].Handle != "ben" {
		t.Errorf("where nobody is named the second entry wakes %+v, want ben", got)
	}
}

// TestAccountsThatDifferInCaseAreOne holds an agent's own act, an assignment and one
// that stood before to the account and not to how the message spells it.
func TestAccountsThatDifferInCaseAreOne(t *testing.T) {
	t.Parallel()
	w := tracker(t).Webhook
	exact := deliver.Company{Agents: []deliver.Agent{{Handle: "ana", IDs: []string{"u-ana"}}, {Handle: "ben", IDs: []string{"u-ben"}}}}
	folded := exact
	folded.Account = strings.ToLower
	acted := read(t, w, `{"type": "comment", "action": "created", "comment": {"body": "hi", "user": {"id": "U-Ana"}}}`)
	assigned := read(t, w, `{"type": "issue", "action": "edited", "issue": {"assignees": [{"id": "U-Ana"}, {"id": "u-Ben"}]},
		"was": {"assignees": [{"id": "U-ANA"}]}}`)
	if got, _ := acted.Actor(folded); got != "ana" {
		t.Errorf("an act of U-Ana is by %q", got)
	}
	if got := assigned.Wakes(folded); len(got) != 1 || got[0].Handle != "ben" {
		t.Errorf("u-Ben, assigned beside U-Ana who was already, wakes %+v", got)
	}
	if got, ok := acted.Actor(exact); ok {
		t.Errorf("where case tells accounts apart, an act of U-Ana is by %q", got)
	}
	if got := assigned.Wakes(exact); got != nil {
		t.Errorf("where case tells accounts apart, U-Ana and u-Ben wake %+v", got)
	}
}

// TestAFollowerWhoOnlySpokeOwesNoAnswer holds that an entry which waits asks
// it only of those somebody waited for before.
func TestAFollowerWhoOnlySpokeOwesNoAnswer(t *testing.T) {
	t.Parallel()
	w := tracker(t, "- {followers: true}", "- {followers: true, waits: true}").Webhook
	company := crew
	company.Followers = []deliver.Follower{{Handle: "ana"}, {Handle: "ben", Awaited: true}}
	r := read(t, w, `{"type": "comment", "action": "created", "comment": {"body": "and now?"}}`)
	if !r.AsksFollowers() {
		t.Fatal("the event does not say that it needs the followers")
	}
	want := []deliver.Wake{{Handle: "ana", Entry: 2}, {Handle: "ben", Entry: 2, Waits: true}}
	if got := r.Wakes(company); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// TestAChosenAgentHasToBeOne holds that a setting nobody filled in, or that
// names one who has left, wakes nobody.
func TestAChosenAgentHasToBeOne(t *testing.T) {
	t.Parallel()
	r := read(t, tracker(t).Webhook, `{"type": "audit", "audit": {"id": "a-1"}}`)
	for name, setting := range map[string]func(string) (string, bool){
		"not filled in": func(string) (string, bool) { return "", false },
		"gone":          func(string) (string, bool) { return "zed", true },
		"no settings":   nil,
	} {
		company := crew
		company.Setting = setting
		if got := r.Wakes(company); len(got) > 0 {
			t.Errorf("%s: wakes %+v", name, got)
		}
	}
	if got := r.Wakes(crew); len(got) != 1 || got[0].Handle != "cleo" {
		t.Errorf("the chosen agent is not woken: %+v", got)
	}
	if by, ok := r.Actor(crew); ok {
		t.Errorf("an event that names nobody is by %q", by)
	}
}

// TestAnAgentsOwnActIsItsOwn holds the actor to every id the account has, or
// an agent would wake itself by its other one.
func TestAnAgentsOwnActIsItsOwn(t *testing.T) {
	t.Parallel()
	w := tracker(t).Webhook
	for id, want := range map[string]string{`101`: "ana", `"legacy-1"`: "ana", `102`: "ben", `900`: "", `""`: "", `null`: ""} {
		r := read(t, w, `{"type": "comment", "action": "created", "comment": {"body": "hi", "user": {"id": `+id+`}}}`)
		if got, ok := r.Actor(crew); got != want || ok != (want != "") {
			t.Errorf("an act of the account %s is by %q, want %q", id, got, want)
		}
	}
}

// TestWhoActedMayStandInTwoPlaces holds a vendor that writes a person's account in one field
// and an app's in another: an agent's own act is its own whichever of the two tells of it.
func TestWhoActedMayStandInTwoPlaces(t *testing.T) {
	t.Parallel()
	w := tracker(t, "by: comment.user.id\n      about: \"{project.key}#{issue.number}\"\n      title: [issue.title",
		"by: [comment.user.id, comment.app]\n      about: \"{project.key}#{issue.number}\"\n      title: [issue.title").Webhook
	for by, want := range map[string]string{
		`"app": 102`:                       "ben",
		`"user": {"id": ""}, "app": 102`:   "ben",
		`"user": {"id": 101}, "app": 102`:  "ana",
		`"user": {"id": 900}, "app": 102`:  "",
		`"user": {"login": "x"}, "app": 9`: "",
	} {
		r := read(t, w, `{"type": "comment", "action": "created", "comment": {"body": "hi", `+by+`}}`)
		if got, ok := r.Actor(crew); got != want || ok != (want != "") {
			t.Errorf("an act of %s is by %q, want %q", by, got, want)
		}
	}
}

// TestAMentionHasEdges is the rule for every app, on the texts that broke
// simpler ones.
func TestAMentionHasEdges(t *testing.T) {
	t.Parallel()
	at, tag, id, word := `as: "@{account}"`, `as: "<@{account}>"`, `as: "<@{id}>"`, `as: "agent:{handle}"`
	labels := `mention: "issue.labels[]", as: "agent:{handle}"`
	cases := []struct {
		as, text string
		want     bool
	}{
		{at, "@ana", true},
		{at, "@ANA, please", true},
		{at, "ask @ana.", true},
		{at, "(@ana)", true},
		{at, "@ana's plan", true},
		{at, "**@ana**", true},
		{at, "@ana_", true},
		{at, "请@ana看", true},
		{at, "@ana님", true},
		{at, "not @anabel, but @ana", true},
		{at, "@anabel", false},
		{at, "@ana-maria", false},
		{at, "@ana.maria", false},
		{at, "@ana_maria", false},
		{at, "@anaïs", false},
		{at, "deploy@ana.example.com", false},
		{at, "docs/@ana", false},
		{at, "ana", false},
		{at, "@", false},
		{at, "", false},
		{tag, "hey<@ana>there", true},
		{tag, "<@anabel>", false},
		{id, "hey<@101>there", true},
		{id, "<@Legacy-1>, please", true},
		{id, "<@1011>", false},
		{id, "<@ana>", false},
		{id, "<@>", false},
		{word, "agent:ana", true},
		{word, "Agent:Ana now", true},
		{word, "subagent:ana", false},
		{word, "sub-agent:ana", false},
		{word, "agent:anabel", false},
	}
	for _, c := range cases {
		w := tracker(t, `mention: comment.body, as: "@{account}"`, "mention: comment.body, "+c.as,
			labels, strings.Replace(labels, "issue.labels[]", "never", 1)).Webhook
		r := read(t, w, `{"type": "comment", "action": "created", "comment": {"body": "`+c.text+`"}}`)
		got := r.Wakes(crew)
		if (len(got) == 1 && got[0].Handle == "ana") != c.want || len(got) > 1 {
			t.Errorf("%s in %q: woke %+v, want ana: %v", c.as, c.text, got, c.want)
		}
	}
}

// TestAHandshakeIsAnsweredAndNothingElse is who gets an answer before a
// delivery is proven, and what a secret that comes in one may replace.
func TestAHandshakeIsAnsweredAndNothingElse(t *testing.T) {
	t.Parallel()
	const was, keeps = "  handshakes: {when: {type: ping}, echo: challenge}\n", "    team: {label: Team}\n"
	signedOnly := tracker(t).Webhook
	open := tracker(t, was, "  handshakes: {when: {type: ping}, echo: 'data[\"the.challenge\"]', unsigned: true}\n").Webhook
	brings := tracker(t, was, "  handshakes: {when: {header.X-Hook-Secret: {present: true}}, echo: header.X-Hook-Secret, header: X-Hook-Secret, unsigned: true, keep: hook}\n",
		keeps, keeps+"    hook: {label: Hook, secret: true}\n").Webhook
	text := tracker(t, was, "  handshakes: {when: {type: ping}, echo: challenge, text: true}\n").Webhook
	named := tracker(t, was, "  handshakes: {when: {type: ping}, echo: challenge, key: answer}\n").Webhook
	none := func(string) bool { return false }
	all := func(string) bool { return true }

	ping := `{"type": "ping", "challenge": "c-1", "data": {"the.challenge": "c-2"}}`
	cases := map[string]struct {
		w      *module.Webhook
		body   string
		proven bool
		held   func(string) bool
		want   deliver.Reply
	}{
		"signed":                        {signedOnly, ping, true, none, deliver.Reply{Value: "c-1", Key: "challenge"}},
		"as the whole body":             {text, ping, true, none, deliver.Reply{Value: "c-1", Text: true}},
		"under a key of its own":        {named, ping, true, none, deliver.Reply{Value: "c-1", Key: "answer"}},
		"not signed":                    {signedOnly, ping, false, none, deliver.Reply{}},
		"unsigned, from anybody":        {open, ping, false, none, deliver.Reply{Value: "c-2", Key: "the.challenge"}},
		"another delivery":              {open, `{"type": "issue", "data": {"the.challenge": "c-2"}}`, false, none, deliver.Reply{}},
		"nothing to send back":          {open, `{"type": "ping"}`, false, none, deliver.Reply{}},
		"more than a challenge":         {open, `{"type": "ping", "data": {"the.challenge": "` + strings.Repeat("x", 1025) + `"}}`, false, none, deliver.Reply{}},
		"a secret, while there is none": {brings, `{}`, false, none, deliver.Reply{Value: "s-1", Header: "X-Hook-Secret", Keep: "hook"}},
		"a secret, where one is held":   {brings, `{}`, false, all, deliver.Reply{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := doc(t, c.w, c.body, "X-Hook-Secret", "s-1")
			got, ok := deliver.Handshake(c.w, d, c.proven, c.held)
			if got != c.want || ok != (c.want != deliver.Reply{}) {
				t.Errorf("got %+v (%v), want %+v", got, ok, c.want)
			}
		})
	}
	asks := tracker(t, was, "  handshakes: {when: {query.mode: subscribe}, echo: query.challenge, unsigned: true}\n").Webhook
	get := deliver.Delivery{Query: url.Values{"mode": {"subscribe"}, "challenge": {"c-3"}}}
	if got, ok := deliver.Handshake(asks, get.Bare(asks.Proof), false, none); !ok || got.Value != "c-3" {
		t.Errorf("a GET that tries the address is answered with %+v (%v)", got, ok)
	}
	if deliver.TriesUnsigned(signedOnly) || !deliver.TriesUnsigned(open) {
		t.Error("a caller is told wrongly whether it may decode before the proof")
	}
}
