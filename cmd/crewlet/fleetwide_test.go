package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT THE WHOLE FLEET HAS ONE VALUE OF IS PRINTED WITH HOW FAR IT HAS COME, for a command that names no node: what each is to
// be, what the streams have, what one waits for, and who asked last. Where the store that keeps them can't be read, nothing is
// printed as if nobody had set any.
//
// WHERE THE COMPANY'S FILES ARE IS SAID ONCE, however many settings that takes, with whatever no store had any more.
//
// Mutations: say of one that all have that it is partly there, or the other way round; print a null; leave out what one waits
// for, or who; print an empty table where nothing could be read; ask for every setting there is; print a size in bytes; say of
// one that no stream has that nobody knows yet, or the other way round; list the settings of a bucket that nobody speaks of, or none
// of them; say what the files wait for with each setting; leave out how many were lost.
func TestWhatTheWholeFleetHasIsPrinted(t *testing.T) {
	t.Parallel()
	var answer, asked string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.RequestURI()
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	const set = `{"settings": [{"path": "stream.event_retention_hours", "class": "fleet", "fleet": {"value": null, "looked": true, "is": %s,
		"streams": %d, "done": %d, "met": true}}, {"path": "stream.replicas", "class": "fleet", "fleet": {"value": 3, "looked": true, "is": %s,
		"streams": 48, "done": %d, "met": %t%s}}], "fleet": %s}`
	const files = `{"settings": [{"path": "store.objects.backend", "fleet": {"value": %s}}, {"path": "store.objects.s3.bucket", "fleet": {"value": %s}}],
		"fleet": {"tag": "0", "by": "", "at": null}, "files": {%s}}`
	const by = `{"tag": "4", "by": "ada", "at": "2026-04-01T09:00:00Z"}`
	const how = "\nThe whole fleet has one value of each, and takes another without a restart: crewlet fleet set <setting>=<value>\n" +
		"What a node has of its own: crewlet fleet settings <node-id>\n"
	changed := "\nada changed these last, at " + at.Local().Format(time.DateTime) + ".\n"
	for _, tc := range []struct{ answer, printed string }{
		{fmt.Sprintf(set, "168", 4, 4, "1", 12, false, `, "waits": "node-c is away, and gets its 36 copies once it is back"`, by),
			"SETTING                       IS TO BE  IS\n" +
				"stream.event_retention_hours  not set   168\n" +
				"stream.replicas               3         1, and 3 in 12 of 48 streams\n" +
				"\nstream.replicas waits: node-c is away, and gets its 36 copies once it is back.\n" + changed + how},
		{fmt.Sprintf(set, "24", 4, 3, "3", 48, true, "", by),
			"SETTING                       IS TO BE  IS\n" +
				"stream.event_retention_hours  not set   24 in 3 of 4 streams, more in the others\n" +
				"stream.replicas               3         3\n" + changed + how},
		{fmt.Sprintf(set, "null", 4, 0, "null", 0, false, "", `{"tag": "0", "by": "", "at": null}`),
			"SETTING                       IS TO BE  IS\n" +
				"stream.event_retention_hours  not set   not known yet\n" +
				"stream.replicas               3         not known yet\n" + how},
		{`{"settings": [{"path": "store.objects.nats_max_bytes", "fleet": {"value": null, "looked": true, "is": null, "streams": 0, "met": true}},
			{"path": "stream.pages_log_max_bytes", "fleet": {"value": null, "looked": false, "is": null, "streams": 0, "met": true}},
			{"path": "stream.tracker_log_max_bytes", "fleet": {"value": 17179869184, "looked": true, "is": 34359738368, "streams": 1, "done": 0}},
			{"path": "stream.usage_log_max_bytes", "fleet": {"value": null, "looked": true, "is": 13743895347, "streams": 1, "done": 1}}],
			"fleet": {"tag": "0", "by": "", "at": null}}`,
			"SETTING                       IS TO BE  IS\n" +
				"store.objects.nats_max_bytes  not set   no stream has it\n" +
				"stream.pages_log_max_bytes    not set   not known yet\n" +
				"stream.tracker_log_max_bytes  16 GiB    32 GiB, and 16 GiB in 0 of 1 streams\n" +
				"stream.usage_log_max_bytes    not set   12.8 GiB\n" + how},
		{fmt.Sprintf(files, `null, "looked": true, "is": "nats", "met": true`, `null, "looked": true, "is": null, "met": true`,
			`"in": "nats", "also": [], "met": true, "count": {"files": 3, "bytes": 3221225472}`),
			"SETTING                IS TO BE  IS\nstore.objects.backend  not set   nats\n" +
				"\nThe company's files are in the fleet's own NATS bucket (OBJ_crewlet_files): 3 files, 3 GiB.\n" + how},
		{fmt.Sprintf(files, `"s3", "looked": true, "is": "nats", "waits": "node-c is away"`, `"acme", "looked": true, "is": null, "waits": "node-c is away"`,
			`"in": "nats", "also": [], "next": "s3:https://s3.example.com/acme/", "count": {"files": 3, "bytes": 3221225472}, "waits": "node-c is away"`),
			"SETTING                  IS TO BE  IS\nstore.objects.backend    s3        nats\nstore.objects.s3.bucket  acme      not set\n" +
				"\nThe company's files stay in the fleet's own NATS bucket (OBJ_crewlet_files) until every node that runs can use an S3 bucket " +
				"(https://s3.example.com/acme/). It waits: node-c is away.\n" + how},
		{fmt.Sprintf(files, `null, "looked": true, "is": "s3", "met": true`, `null, "looked": true, "is": "acme", "met": true`,
			`"in": "s3:/acme/", "also": [], "met": true, "count": {"files": 1, "bytes": 6}, "pass": {"lost": {"count": 3, "first": ["ENG/a", "ENG/b"]}}`),
			"SETTING                  IS TO BE  IS\nstore.objects.backend    not set   s3\nstore.objects.s3.bucket  not set   acme\n" +
				"\nThe company's files are in an S3 bucket (/acme/): 1 file, 6 bytes.\n" +
				"No store had 3 files any more that the company's records name:\n  ENG/a\n  ENG/b\n  and 1 more\n" + how},
		{fmt.Sprintf(files, `null, "looked": true, "is": "s3", "met": true`, `null, "looked": true, "is": "acme", "met": true`,
			`"in": "s3:/acme/", "met": true, "emptying": {"bytes": 5368709120, "from": "2026-04-01T09:00:00Z", "waits": ""}`),
			"SETTING                  IS TO BE  IS\nstore.objects.backend    not set   s3\nstore.objects.s3.bucket  not set   acme\n" +
				"\nThe company's files are in an S3 bucket (/acme/).\n" +
				"What they left in the fleet's own NATS bucket (OBJ_crewlet_files), 5 GiB, is deleted after " + at.Local().Format(time.DateTime) + ".\n" + how},
		{fmt.Sprintf(files, `null, "looked": true, "is": "s3", "met": true`, `null, "looked": true, "is": "acme", "met": true`,
			`"in": "s3:/acme/", "met": true, "emptying": {"bytes": 7, "from": "2026-04-01T09:00:00Z", "waits": "1 upload into it hasn't ended yet"}`),
			"SETTING                  IS TO BE  IS\nstore.objects.backend    not set   s3\nstore.objects.s3.bucket  not set   acme\n" +
				"\nThe company's files are in an S3 bucket (/acme/).\n" +
				"What they left in the fleet's own NATS bucket (OBJ_crewlet_files), 7 bytes, stays there for now: 1 upload into it hasn't ended yet.\n" + how},
		{fmt.Sprintf(files, `"s3", "looked": true, "is": "nats", "waits": ""`, `"acme", "looked": true, "is": null, "waits": ""`,
			`"in": "s3:/acme/", "also": ["s3:/old/", "nats"], "given_up": ["nats"]`),
			"SETTING                  IS TO BE  IS\nstore.objects.backend    s3        nats\nstore.objects.s3.bucket  acme      not set\n" +
				"\nNew files go into an S3 bucket (/acme/), and the older ones are copied there.\n" +
				"They go on without what the fleet's own NATS bucket (OBJ_crewlet_files) doesn't give back, which somebody gave up.\n" + how},
	} {
		answer = tc.answer
		out, stderr, err := cli(t, "fleet", "settings", "-config", conf)
		if err != nil || out != tc.printed {
			t.Errorf("%s is printed as (%v):\n%s\nwant:\n%s\n%s", tc.answer, err, out, tc.printed, stderr)
		}
		if asked != "GET /fleet/settings?class=fleet" {
			t.Errorf("it asked %s", asked)
		}
	}
	out, _, err := cli(t, "fleet", "settings", "-json", "-config", conf)
	var is struct{ Settings []struct{ Path string } }
	if err != nil || json.Unmarshal([]byte(out), &is) != nil || len(is.Settings) != 2 {
		t.Errorf("a script is answered (%v):\n%s", err, out)
	}
	answer = `{"settings": [{"path": "stream.replicas", "fleet": null}], "fleet": null, "fleet_error": "The store doesn't answer."}`
	if out, _, err = cli(t, "fleet", "settings", "-config", conf); err == nil || err.Error() != "The store doesn't answer." || out != "" {
		t.Errorf("where the store can't be read it ends with %v, and prints\n%s", err, out)
	}
	asked = ""
	if _, _, err = cli(t, "fleet", "settings", "-all", "-config", conf); !errors.Is(err, errUnnamedNode) || asked != "" {
		t.Errorf("-all, of no node, ends with %v after %q", err, asked)
	}
}

// A SETTING OF THE WHOLE FLEET IS SENT WITHOUT A NODE, so nothing has to be said twice, and what comes of it is said without a
// word of a restart.
//
// Mutations: name a node, or ask for a confirmation; make a check a change; say of a check that it is so, or that nobody knows
// what became of it; say nothing where the answer is lost; leave out what goes for good by it, or what becomes of the company's
// files; don't wait where asked to.
func TestASettingOfTheWholeFleetIsSent(t *testing.T) {
	t.Parallel()
	var (
		mu                  sync.Mutex // A connection that is cut off orders nothing between its two ends.
		answer, asked, sent string
	)
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet { // What -wait asks besides is another case's.
			body, _ := io.ReadAll(r.Body)
			asked, sent = r.Method+" "+r.URL.RequestURI(), string(body)
		}
		if answer == "" {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	const moves = `{"changed": true, "moves": [{"path": "stream.replicas", "class": "fleet", "after": 3}], "files": "The files stay.", "deletes": "What is older goes.",
		"warnings": [{"path": "stream.replicas", "message": "only two servers run", "introduced": true}]}`
	const table = "SETTING          WAS      IS\nstream.replicas  not set  3\n\nThe files stay.\nWhat is older goes.\n" +
		"warning: stream.replicas: only two servers run\n"
	const unknown = "whether the fleet's settings were changed is unknown: `crewlet fleet settings` says."
	for _, tc := range []struct {
		args                []string
		answer, query, says string
		// fails is what it says where the answer is lost.
		fails string
	}{
		{[]string{"stream.replicas=3", conf}, moves, "",
			table + "The fleet comes to that without a restart: crewlet fleet settings says how far it is.\n", ""},
		{[]string{"stream.replicas=3", "-check", "-config", conf}, moves, "?dry_run=true",
			table + "The whole fleet would have that, and come to it without a restart.\n", ""},
		{[]string{"stream.replicas=3", conf}, `{"changed": false, "moves": [], "warnings": []}`, "",
			"The fleet has that set already, so nothing changes.\n", ""},
		{[]string{"stream.replicas=3", conf, "-wait"}, `{"changed": false, "moves": [], "warnings": [], "settings": [{"path": "stream.replicas",
			"fleet": {"value": 3, "is": 3, "streams": 4, "done": 4, "met": true}}], "fleet": {"tag": "8", "by": "ada", "at": null}}`, "",
			"The fleet has that set already, so nothing changes.\nThe whole fleet has that.\n", ""},
		{[]string{"stream.replicas=3", conf, "-check", "-wait"}, `{"changed": false, "moves": [], "warnings": []}`, "?dry_run=true",
			"The fleet has that set already, so nothing changes.\n", ""},
		{[]string{"stream.replicas=3", conf}, "", "", "", unknown},
		{[]string{"stream.replicas=3", conf, "-check"}, "", "?dry_run=true", "", "reach the node"},
	} {
		mu.Lock()
		answer = tc.answer
		mu.Unlock()
		out, stderr, err := cli(t, append([]string{"fleet", "set"}, tc.args...)...)
		if (err != nil) != (tc.fails != "") || err != nil && !strings.Contains(stderr+err.Error(), tc.fails) ||
			strings.Contains(stderr, unknown) != (tc.fails == unknown) || out != tc.says {
			t.Errorf("%q ends with %v, and prints\n%s\nwant\n%s\n%s", tc.args, err, out, tc.says, stderr)
		}
		mu.Lock()
		if asked != "PATCH /fleet/settings"+tc.query || sent != `{"settings":{"stream":{"replicas":3}}}` {
			t.Errorf("%q asked %s with %s", tc.args, asked, sent)
		}
		mu.Unlock()
	}
}

// -wait SAYS OF THE FILES HOW FAR THEY ARE, IN ONE LINE FOR ALL THE SETTINGS OF THAT, and another once a tenth more of them is
// there: thousands may go by within a second.
//
// Mutations: a line for each of the settings; one for each file; leave out what it waits for; count more than there are; say it is over with one of them.
func TestWaitingForTheFilesSaysHowFarTheyAre(t *testing.T) {
	t.Parallel()
	const next, on = `"in": "nats", "also": [], "next": "s3:/acme/"`, `"in": "s3:/acme/", "also": ["nats"], "count": {"files": 50, "bytes": 1}`
	came := func(held, copied int) string {
		return fmt.Sprintf(`%s, "pass": {"held": {"files": %d}, "copied": {"files": %d}}`, on, held, copied)
	}
	answers := []string{`"in": "nats", "also": [], "waits": "no node has taken this up yet"`, next, next + `, "waits": "node-c is away"`, on, came(0, 0),
		came(5, 1), came(5, 3), came(5, 40), came(60, 1) + `, "waits": "an upload is still going"`, `"in": "s3:/acme/", "also": [], "met": true`}
	want := []string{
		"The company's files are in the fleet's own NATS bucket (OBJ_crewlet_files). It waits: no node has taken this up yet.",
		"The company's files stay in the fleet's own NATS bucket (OBJ_crewlet_files) until every node that runs can use an S3 bucket (/acme/).",
		"The company's files stay in the fleet's own NATS bucket (OBJ_crewlet_files) until every node that runs can use an S3 bucket (/acme/). It waits: node-c is away.",
		"New files go into an S3 bucket (/acme/), and the older ones are copied there.",
		"New files go into an S3 bucket (/acme/), and the older ones are copied there: the engine is through about 0 % of them.",
		"New files go into an S3 bucket (/acme/), and the older ones are copied there: the engine is through about 10 % of them.",
		"New files go into an S3 bucket (/acme/), and the older ones are copied there: the engine is through about 90 % of them.",
		"New files go into an S3 bucket (/acme/), and the older ones are copied there: the engine is through about 100 % of them. It waits: an upload is still going.",
		"The whole fleet has that."}
	synctest.Test(t, func(t *testing.T) {
		looks := 0
		node := inProcess{asEngine(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			files := answers[min(looks, len(answers)-1)]
			met := strings.Contains(files, `"met": true`)
			looks++
			fmt.Fprintf(w, `{"settings": [{"path": "store.objects.backend", "fleet": {"value": "s3", "met": %t}}, {"path": "store.objects.s3.bucket",
				"fleet": {"value": "acme", "met": %t}}], "fleet": {"tag": "2", "by": "ada", "at": "2026-04-01T09:00:00Z"}, "files": {%s}}`, met, met, files)
		}))}
		client := &nodeClient{base: "http://node-a.example", token: cliFixtureToken, http: &http.Client{Transport: node}}
		var change settingsChangedView
		if err := json.Unmarshal([]byte(`{"moves": [{"path": "store.objects.backend", "after": "s3"}, {"path": "store.objects.s3.bucket", "after": "acme"}]}`),
			&change); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := followFleetWide(t.Context(), client, change, followEvery, &out); err != nil {
			t.Errorf("it ends with %v", err)
		}
		if got := strings.Join(want, "\n") + "\n"; out.String() != got {
			t.Errorf("it says\n%s\nwant\n%s", out.String(), got)
		}
	})
}

// -wait FOLLOWS THE FLEET UNTIL IT HAS WHAT WAS ASKED FOR, a line for each step it takes, past a node that restarts meanwhile. It ends
// where somebody asked for something else, which this change never comes to, and once nothing has come nearer for as long as
// the fleet's own alarm waits.
//
// Mutations: end as the change is taken, or where nothing changed though it is on its way still; print each look; end at a
// refusal that passes, or go on past one that doesn't; follow the value that somebody else set, or a setting that nobody asked
// for; count the time from the start, or from the last word on what it waits for, or from how many streams have it alone; never give up;
// wait on for a log to hold less, or go while anything else is on its way.
func TestWaitingForTheWholeFleetEndsAsItHasIt(t *testing.T) {
	t.Parallel()
	const quiet = statelog.FleetSettingAlarmAfter
	// stands is the setting with done of three streams having it, and nothing any nearer since that long after the change.
	stands := func(done int, since time.Duration, waits string) string {
		return fmt.Sprintf(`{"value": 3, "is": 1, "streams": 3, "done": %d, "met": %t, "since": %q, "waits": %q}`, done, done == 3,
			time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC).Add(since).Format(time.RFC3339), waits)
	}
	const asked = `{"moves": [{"path": "stream.replicas", "after": 3}]}`
	for name, tc := range map[string]struct {
		// says is what the fleet has after each of these times: the status it is answered with, or how it stands. asked is
		// what the change was answered with, 3 copies where a case leaves it out.
		says  map[time.Duration]string
		asked string
		// otherMet is when it has the age of its events too, where that was asked for.
		otherMet time.Duration
		out      string
		// fails and took are how it ends.
		fails string
		took  time.Duration
	}{
		"it comes to it": {
			says: map[time.Duration]string{0: stands(0, 0, ""), 10 * time.Second: stands(1, 10*time.Second, ""), 20 * time.Second: "503",
				time.Minute: stands(2, time.Minute, "node-c is away"), 5 * time.Minute: stands(2, time.Minute, "node-d is away"),
				10 * time.Minute: stands(1, time.Minute, "node-d is away"), 50 * time.Minute: stands(3, 50*time.Minute, "")},
			fails: "nothing has come nearer for 30 minutes", took: time.Minute + quiet,
			out: "stream.replicas: 0 of 3 streams have 3.\nstream.replicas: 1 of 3 streams have 3.\n" +
				"stream.replicas: 2 of 3 streams have 3. It waits: node-c is away.\n" +
				"stream.replicas: 2 of 3 streams have 3. It waits: node-d is away.\n" +
				"stream.replicas: 1 of 3 streams have 3. It waits: node-d is away.\n"},
		"it has it": {
			says: map[time.Duration]string{0: stands(0, 0, ""), 20 * time.Minute: stands(2, 20*time.Minute, ""),
				45 * time.Minute: stands(3, 45*time.Minute, "")},
			took: 45 * time.Minute,
			out:  "stream.replicas: 0 of 3 streams have 3.\nstream.replicas: 2 of 3 streams have 3.\nThe whole fleet has that.\n"},
		"a copy takes long": {
			says: map[time.Duration]string{0: stands(0, 0, ""), 25 * time.Minute: stands(0, 24*time.Minute, ""),
				50 * time.Minute: stands(0, 49*time.Minute, ""), 75 * time.Minute: stands(3, 75*time.Minute, "")},
			took: 75 * time.Minute, out: "stream.replicas: 0 of 3 streams have 3.\nThe whole fleet has that.\n"},
		"it had that set before": { // And another setting, which is met.
			says: map[time.Duration]string{0: "null", time.Second: stands(2, 0, ""), time.Minute: stands(3, 0, "")}, asked: `{"moves": []}`,
			took: time.Minute, out: "stream.replicas: 2 of 3 streams have 3.\nThe whole fleet has that.\n"},
		"a log holds more": {
			says: map[time.Duration]string{0: stands(0, 0, ""), time.Minute: `{"value": 3, "is": 1, "streams": 1, "done": 0,
				"waits": "A holds too much", "holds_more": true}`},
			took: time.Minute, fails: "does the rest by itself once there is less in it",
			out: "stream.replicas: 0 of 3 streams have 3.\nstream.replicas isn't 3 yet. It waits: A holds too much.\n"},
		"one holds more, and another is on its way": {
			asked: `{"moves": [{"path": "stream.replicas", "after": 3}, {"path": "stream.event_retention_hours", "after": 24}]}`,
			says: map[time.Duration]string{0: `{"value": 3, "streams": 1, "holds_more": true}`,
				time.Minute: stands(3, time.Minute, "")}, otherMet: time.Minute, took: time.Minute,
			out: "stream.event_retention_hours: 0 of 4 streams have 24.\nstream.replicas isn't 3 yet.\nThe whole fleet has that.\n"},
		"somebody set another": {
			says: map[time.Duration]string{0: stands(0, 0, ""), time.Minute: `{"value": 5, "is": 1, "streams": 3, "done": 0}`},
			took: time.Minute, fails: "somebody has changed stream.replicas since: it is to be 5 now",
			out: "stream.replicas: 0 of 3 streams have 3.\n"},
		"somebody took it back": {
			says:  map[time.Duration]string{0: `{"value": null, "is": 1, "streams": 3, "done": 3, "met": true}`},
			fails: "it is to be what each stream has now"},
		"the store can't be read": {
			says: map[time.Duration]string{0: "null"}, took: quiet, fails: "nothing has come nearer"},
		"it is refused": {
			says: map[time.Duration]string{0: stands(0, 0, ""), time.Minute: "401"}, took: time.Minute, fails: "didn't accept the token",
			out: "stream.replicas: 0 of 3 streams have 3.\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				node := inProcess{asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.RequestURI() != fleetWidePath {
						t.Errorf("it asks %s %s", r.Method, r.URL)
					}
					var now string
					last := time.Duration(-1)
					for after, says := range tc.says {
						if after <= time.Since(began) && after > last {
							now, last = says, after
						}
					}
					switch now {
					case "503":
						httpjson.Fail(w, http.StatusServiceUnavailable, httpjson.CodeUnavailable)
					case "401":
						httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeUnauthorized)
					case "null":
						_, _ = w.Write([]byte(`{"settings": [{"path": "stream.replicas", "fleet": null}], "fleet": null}`))
					default:
						met := tc.asked != "" && time.Since(began) >= tc.otherMet
						_, _ = w.Write([]byte(`{"settings": [{"path": "stream.event_retention_hours", "fleet": {"value": 24, "met": ` +
							strconv.FormatBool(met) + `, "streams": 4}}, {"path": "stream.replicas", "fleet": ` + now + `}],
							"fleet": {"tag": "2", "by": "ada", "at": "2026-04-01T09:00:00Z"}}`))
					}
				}))}
				client := &nodeClient{base: "http://node-a.example", token: cliFixtureToken, http: &http.Client{Transport: node}}
				var change settingsChangedView
				if err := json.Unmarshal([]byte(cmp.Or(tc.asked, asked)), &change); err != nil {
					t.Fatal(err)
				}
				var out strings.Builder
				err := followFleetWide(t.Context(), client, change, followEvery, &out)
				if (err != nil) != (tc.fails != "") || err != nil && !strings.Contains(err.Error(), tc.fails) {
					t.Errorf("it ends with %v, want %q", err, tc.fails)
				}
				if out.String() != tc.out {
					t.Errorf("it says\n%s\nwant\n%s", out.String(), tc.out)
				}
				if took := time.Since(began); took < tc.took || took > tc.took+2*followEvery {
					t.Errorf("it ends after %s, want %s", took, tc.took)
				}
			})
		})
	}
}
