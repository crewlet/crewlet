package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A NODE'S LOG IS PRINTED AS ONE IS READ: the newest line last, each with what it says; where there are more, how many of
// each name, and what to ask for those before. A node with nothing to say is said to have nothing.
//
// Mutations: print them as they came; leave out that there are more, lines or names; say of a log that was dropped that
// nothing was logged.
func TestANodesLogIsPrinted(t *testing.T) {
	t.Parallel()
	var answer string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	local := func(after time.Duration) string { return at.Add(after).Local().Format(time.DateTime) }
	const window = `"node": "node-b", "since": "2026-04-01T09:00:00Z", "until": "2026-04-01T10:00:00Z", `
	const lines = `"lines": [{"at": "2026-04-01T09:59:00.25Z", "level": "error", "component": "seat", "name": "turn_failed", "said": "seat=eng.bob", "error": "no route"},
		{"at": "2026-04-01T09:58:00Z", "level": "info", "component": "engine", "name": "engine_starting", "said": ""}]`
	printed := local(58*time.Minute) + ".000 INFO  engine engine_starting\n" + local(59*time.Minute) + ".250 ERROR seat turn_failed seat=eng.bob error=\"no route\"\n"
	for name, tc := range map[string]struct{ answer, printed string }{
		"all there is": {`{` + window + `"kept_since": "2026-03-31T00:00:00Z", "total": 2, ` + lines + `}`, printed},
		"more": {`{` + window + `"kept_since": "2026-03-31T00:00:00Z", "total": 41, "names": [{"name": "turn_failed", "component": "seat",
			"level": "error", "lines": 40, "last": "2026-04-01T09:59:00Z"}, {"name": "engine_starting", "component": "engine",
			"level": "info", "lines": 1, "last": "2026-04-01T09:58:00Z"}], "names_total": 12, ` + lines + `, "next": "2026-04-01T09:58:00Z"}`,
			printed + "\nThese are the newest 2 of 41 lines from " + local(0) + " to " + local(time.Hour) + ":\n\n" +
				"LINES  LEVEL  NAME                    LAST\n" +
				"40     ERROR  seat turn_failed        " + local(59*time.Minute) + "\n" +
				"1      INFO   engine engine_starting  " + local(58*time.Minute) + "\n" +
				"and 10 more names\n" +
				"\nThose before these: -since 2026-04-01T09:00:00Z -until 2026-04-01T09:58:00Z\n"},
		"older ones are gone": {`{` + window + `"kept_since": "2026-04-01T09:30:00Z", "total": 2, ` + lines + `}`,
			printed + "\nWhat node-b logged before " + local(30*time.Minute) + " isn't kept any more.\n"},
		"none in that hour": {`{` + window + `"kept_since": "2026-03-31T00:00:00Z", "total": 0, "names": [], "lines": []}`,
			"node-b logged no such line from " + local(0) + " to " + local(time.Hour) + ".\n"},
		"none at all": {`{` + window + `"total": 0, "names": [], "lines": []}`, "node-b has logged nothing yet.\n"},
	} {
		answer = tc.answer
		if out, stderr, err := cli(t, "fleet", "log", "node-b", conf); err != nil || out != tc.printed {
			t.Errorf("%s is printed as (%v):\n%s\nwant:\n%s\n%s", name, err, out, tc.printed, stderr)
		}
	}
	answer = `{"node": "node-b", "new": [1]}`
	if out, _, err := cli(t, "fleet", "log", "node-b", conf, "-json"); err != nil || !strings.Contains(out, `"new"`) {
		t.Errorf("a script is given %q (%v)", out, err)
	}
}

// A LOG IS ASKED FOR AS IT WAS TYPED, a time as well as how long ago, and what is no time is refused before any node is
// asked, as a command that names no node is.
//
// Mutations: leave a flag out; send what nobody typed; take "yesterday" for no time at all.
func TestALogIsAskedForAsItWasTyped(t *testing.T) {
	t.Parallel()
	var asked []*url.URL
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL)
		_, _ = w.Write([]byte(`{}`))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	for _, tc := range []struct {
		flags []string
		asks  string
	}{
		{nil, "level=info&limit=100"},
		{[]string{"-level", "error", "-limit", "5", "-words", "eng.alice no route", "-since", "2026-04-01T11:00:00+02:00",
			"-until", "2026-04-01T09:30:00.5Z"},
			"level=error&limit=5&q=eng.alice+no+route&since=2026-04-01T09%3A00%3A00Z&until=2026-04-01T09%3A30%3A00.5Z"},
	} {
		if _, stderr, err := cli(t, append([]string{"fleet", "log", "node b", conf}, tc.flags...)...); err != nil {
			t.Fatalf("%v: %v\n%s", tc.flags, err, stderr)
		}
		if got := asked[len(asked)-1]; got.EscapedPath() != "/fleet/log/node%20b" || got.RawQuery != tc.asks {
			t.Errorf("%v asks %s, want ?%s", tc.flags, got, tc.asks)
		}
	}
	from := time.Now()
	if _, _, err := cli(t, "fleet", "log", "node-b", conf, "-since", "90m"); err != nil {
		t.Fatal(err)
	}
	since, err := time.Parse(time.RFC3339Nano, asked[len(asked)-1].Query().Get("since"))
	if ago := from.Sub(since); err != nil || ago > 90*time.Minute || ago < 89*time.Minute { //fixedwait:measure how long ago the command asked from
		t.Errorf("90 minutes ago is asked as %v (%v), %v before", since, err, ago)
	}
	before := len(asked)
	for _, args := range [][]string{{"-config", conf}, {"node-b", conf, "-since", "yesterday"}, {"node-b", conf, "-until", "9:30"}} {
		if _, _, err := cli(t, append([]string{"fleet", "log"}, args...)...); err == nil || len(asked) != before {
			t.Errorf("%v: %v, after %v", args, err, asked[before:])
		}
	}
}
