package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/engine"
)

// companySettings is the settings of a company as a node serves them at `/config`, with the
// conditions of a change that the command has to meet.
type companySettings struct {
	enabled bool
	// weight is how many bytes the rest of the settings take.
	weight int
	// revision is the one that stands, "" for a node without a company.
	revision string
	// refuse answers a change in the node's place.
	refuse func(w http.ResponseWriter)
	// changes is each change that came, with why.
	changes []string
}

// serve answers `GET` and `PATCH /config` in the shape that internal/api/configapi gives them.
func (c *companySettings) serve(w http.ResponseWriter, r *http.Request) {
	if c.revision == "" {
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNoActiveRevision)
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("ETag", `"`+c.revision+`"`)
		httpjson.Write(w, http.StatusOK, map[string]any{"name": "Acme", "charter": strings.Repeat("x", c.weight),
			"email": map[string]any{"enabled": c.enabled}})
		return
	}
	var patch json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&patch)
	c.changes = append(c.changes, r.Method+" "+r.Header.Get("X-Summary")+" over "+r.Header.Get("If-Match")+": "+string(patch))
	switch {
	case c.refuse != nil:
		c.refuse(w)
	default:
		var change struct {
			Email struct {
				Enabled bool `json:"enabled"`
			} `json:"email"`
		}
		_ = json.Unmarshal(patch, &change)
		c.enabled = change.Email.Enabled
		httpjson.Write(w, http.StatusOK, map[string]any{"revision_id": "rev-2"})
	}
}

// THE SWITCH IS ONE CHANGE OF THE SETTINGS, over the settings that were read and of nothing else in them,
// however large they are. Whoever turns it on, a second time too, reads first what stands in the way, each
// with what to do: what keeps every door shut, which of the DNS is the server's own name alone, then the
// entries that hold back what agents send, once for each kind, then those that nobody can judge yet. None
// of it stops the change, and none is printed beside a server that takes email. Either way they read that
// a file of theirs has to say the same.
//
// Mutation: change the settings without the version that was read, or read no more of them than of any
// answer; say nothing of what is missing, name an advice among it, or say that a door waits for what
// holds back sending alone; keep it from whoever turns on what is on, or say it beside an open door.
func TestEmailIsTurnedOnAndOffInTheSettings(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	n.settings = &companySettings{revision: "rev-1", weight: maxNodeResponseBytes}
	entry := func(test string, answer coord.MailAnswer) engine.EmailEntry {
		return engine.EmailEntry{Entry: mailready.Entry{Test: test, Name: "mx.example.com"}, Answer: answer, Said: "Add the " + test + " entry."}
	}
	n.status = queries.EmailStatus{Off: []engine.EmailOff{{Why: engine.EmailOffSwitch, Said: "Email is off.", Do: "Turn it on."},
		{Why: engine.EmailOffStopped, Said: "Email is stopped.", Do: "Lift the stop."}},
		Entries: []engine.EmailEntry{entry("mx", coord.MailNo), entry("a", coord.MailNo), entry("spf", coord.MailCantTell),
			entry("dkim", coord.MailNo), entry("dkim", coord.MailNo), entry(mailready.TestCAA, coord.MailNo)}, Nodes: []queries.EmailNode{{Node: "node-a"}}}
	out, err := n.run(t, "", "on")
	if err != nil {
		t.Fatal(err)
	}
	const missing = "No server takes email before this is mended:\n" +
		"  Email is stopped. Lift the stop.\n" +
		"  no server that runs now has the role `mail`. Start one that has it, or add `mail` to `node.roles` in the own settings of one that has `data`, and restart it.\n" +
		"  Add the a entry.\n\n" +
		"Nothing that your agents write leaves before these entries are right:\n" +
		"  Add the mx entry.\n" +
		"  Add the dkim entry.\n\n" +
		"Nobody can say yet whether these entries are right, and the servers look again by themselves:\n" +
		"  Add the spf entry.\n\nEmail is on in the company's settings."
	if !strings.HasPrefix(out, missing) || !strings.Contains(out, "`crewlet email status`") || !strings.Contains(out, "`enabled: true`") {
		t.Errorf("turning email on printed\n%s\nwant first\n%s", out, missing)
	}
	want := []string{`PATCH turn agents' email on over "rev-1": {"email":{"enabled":true}}`}
	if !slices.Equal(n.settings.changes, want) {
		t.Errorf("the settings were changed by %q, want %q", n.settings.changes, want)
	}
	// With another name for the way out nobody can tell from the answer which of the two it is about.
	other := entry("a", coord.MailNo)
	other.Name = "out.example.com"
	entries := n.status.Entries
	n.status.Entries = slices.Insert(slices.Clone(entries), 2, other)
	if out, err := n.run(t, "", "on"); err != nil || !strings.Contains(out, "are right:\n  Add the mx entry.\n  Add the a entry.\n") ||
		strings.Count(out, "Add the a entry.") != 1 {
		t.Errorf("with another name for the way out turning it on printed %q (%v), want the a entry beside the others", out, err)
	}
	n.status.Entries = entries
	// Twice is no second change.
	again := strings.Replace(missing, "is on in", "is on already in", 1)
	if out, err := n.run(t, "", "on"); err != nil || !strings.HasPrefix(out, again) || len(n.settings.changes) != 1 {
		t.Errorf("turning on what is on printed %q (%v) after %d changes, want first %q", out, err, len(n.settings.changes), again)
	}
	n.status.Nodes[0].Takes = true
	if out, err := n.run(t, "", "on"); err != nil || !strings.HasPrefix(out, "Email is on already") {
		t.Errorf("beside a server that takes email turning it on printed %q (%v)", out, err)
	}
	// With nothing missing nothing is said to be, and off asks for nothing but itself.
	n.settings.enabled = false
	n.status = queries.EmailStatus{Off: []engine.EmailOff{{Why: engine.EmailOffSwitch, Said: "Email is off."}},
		Nodes: []queries.EmailNode{{Node: "node-a", Server: true}}}
	if out, err := n.run(t, "", "on"); err != nil || !strings.HasPrefix(out, "Email is on in the company's settings.") {
		t.Errorf("turning email on with nothing missing printed %q (%v)", out, err)
	}
	// OFF IS NOT YET STOPPED EVERYWHERE, which somebody has to know for whom something goes wrong.
	if out, err := n.run(t, "", "off"); err != nil || !strings.HasPrefix(out, "Email is off in the company's settings. Each server stops") ||
		!strings.Contains(out, "`crewlet email stop`") || !strings.Contains(out, "`enabled: false`") || n.settings.enabled {
		t.Errorf("turning email off printed %q (%v)", out, err)
	}
	if got, want := n.settings.changes[len(n.settings.changes)-1], `PATCH turn agents' email off over "rev-1": {"email":{"enabled":false}}`; got != want {
		t.Errorf("the last change is %q, want %q", got, want)
	}
}

// WHAT THE SETTINGS REFUSE IS PRINTED WHOLE, each rule on its line, and nothing was changed then. A
// change that somebody else's came before is to be made again, and one without an answer may stand. A
// node without a company has no settings to change.
//
// Mutation: print the first rule alone, or call a lost answer a refusal.
func TestASwitchThatTheSettingsRefuseSaysWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		refuse func(w http.ResponseWriter)
		want   []string
	}{
		{func(w http.ResponseWriter) {
			httpjson.FailWithFields(w, http.StatusUnprocessableEntity, httpjson.CodeValidationError, httpjson.Detail{
				"detail": "all of it in one", "problems": []config.Problem{
					{Path: "email.domain", Message: "email.domain: name the domain"}, {Path: "email.contact", Message: "email.contact: say who\x1b[2J to ask"}}})
		}, []string{"nothing was changed", "\n  email.domain: name the domain\n  email.contact: say who[2J to ask"}},
		{func(w http.ResponseWriter) {
			httpjson.FailWithFields(w, http.StatusPreconditionFailed, httpjson.CodeRevisionAdvanced, httpjson.Detail{"current_revision_id": "rev-9"})
		}, []string{"somebody changed the company's settings", "run it again"}},
		{func(w http.ResponseWriter) {
			httpjson.FailWithFields(w, http.StatusForbidden, httpjson.CodeConfigManaged, httpjson.Detail{"detail": "Another system writes the settings."})
		}, []string{"Another system writes the settings."}},
		{func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, []string{"may be turned or not"}},
	} {
		n := newEmailNode(t) // One for each, since a connection that breaks off orders nothing after it.
		n.settings = &companySettings{revision: "rev-1", refuse: tc.refuse}
		out, err := n.run(t, "", "on")
		if err == nil {
			t.Errorf("a refused change printed %q and no error", out)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("a refused change ended with %q, want in it %q", err, want)
			}
		}
		if strings.Contains(out, "Email is on in") {
			t.Errorf("a refused change printed %q", out)
		}
	}
	n := newEmailNode(t)
	n.settings = &companySettings{}
	if _, err := n.run(t, "", "on"); err == nil || !strings.Contains(err.Error(), "crewlet config import") {
		t.Errorf("without a company turning email on ends with %v, want how to load one", err)
	}
}
