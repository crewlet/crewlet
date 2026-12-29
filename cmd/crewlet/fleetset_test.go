package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// A SETTING IS SENT AS IT WAS TYPED: what reads as JSON as that, so that a number is one and null takes the setting out of
// the file, a size as its bytes, and anything else as the words it is, and so is a number for a setting that is a text. The
// node is named once at the terminal and twice in the request. What it makes of the change is printed: each setting that
// moves, only the warnings that the change brings, and what the node does.
//
// Mutations: send words for numbers, or the other way round, or a size for a setting that counts no bytes; send the quotes,
// or null as a word; make a check a change; drop a flag; print a warning that was so before; say of a check, or of no change,
// that the node restarts, or of one that is down; or of a change that somebody has to have it keep that being at work is
// enough.
func TestASettingIsSentAsItWasTyped(t *testing.T) {
	t.Parallel()
	var answer, asked, sent, media string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked, sent, media = r.Method+" "+r.URL.RequestURI(), string(body), r.Header.Get("Content-Type")
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	const moves = `"changed": true, "moves": [{"path": "logging.level", "class": "open", "before": "debug"},
		{"path": "node.labels", "class": "open", "after": {"zone":"eu"}},
		{"path": "node.max_concurrent", "class": "open", "before": 2, "after": 4}], "warnings": [{"path": "store.path", "message": "store.path: it was small before"},
		{"path": "node.max_concurrent", "message": "node.max_concurrent: the machine has two cores", "introduced": true}]`
	const table = "SETTING              WAS          IS\n" +
		"logging.level        debug        its default\n" +
		"node.labels          its default  {\"zone\":\"eu\"}\n" +
		"node.max_concurrent  2            4\n\n"
	const shuts = " The change may keep everybody out, and no other node is known to take requests. So once it is at work with that " +
		"it goes back to what it had, unless somebody who gets in has it keep the change within 10 minutes: " +
		"crewlet fleet set node-b -keep\n"
	const keeps = " It keeps the change once it is at work with it, and otherwise goes back to what it had: " +
		"crewlet fleet settings node-b says which.\n"
	for _, tc := range []struct {
		args        []string
		query, body string
		answer      string
		// says is how what is printed ends, after the table where a setting moves.
		says string
	}{
		{[]string{"node.max_concurrent=4", "node.labels.zone=eu", "logging.level=null", conf}, "",
			`{"settings":{"logging":{"level":null},"node":{"labels":{"zone":"eu"},"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "away": {"node": "node-b", "reason": "restart", "state": "draining", "in_flight": 2}}`,
			"node-b is restarting (2 still running)." + keeps},
		{[]string{"node.max_concurrent=4", "-force", conf}, "&force=true", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "away": {"node": "node-b", "reason": "restart", "state": "draining", "warning": "its start can lose messages"}}`,
			"node-b is restarting." + keeps + "Warning: its start can lose messages.\n"},
		{[]string{conf, "node.max_concurrent=4", "-check"}, "&dry_run=true", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "away": null}`, "node-b would change that and restart.\n"},
		{[]string{conf, "stream.store_max_bytes=1.5GiB", "store.max_db_bytes=2 KiB", "node.id=4GiB", "-check"}, "&dry_run=true",
			`{"settings":{"node":{"id":"4GiB"},"store":{"max_db_bytes":2048},"stream":{"store_max_bytes":1610612736}}}`,
			`{"node": "node-b", ` + moves + `, "away": null}`, "node-b would change that and restart.\n"},
		{[]string{conf, "node.id=2026", "node.managed_by=null", `api.external_url="true"`, "logging.level=true", "-check"}, "&dry_run=true",
			`{"settings":{"api":{"external_url":"true"},"logging":{"level":"true"},"node":{"id":"2026","managed_by":null}}}`,
			`{"node": "node-b", ` + moves + `, "away": null}`, "node-b would change that and restart.\n"},
		{[]string{`node.roles=["data","seats"]`, "logging.level=debug", "node.managed_by=", "api.external_url=https://a.example/?b=c",
			"-now", "-force", conf}, "&force=true&now=true",
			`{"settings":{"api":{"external_url":"https://a.example/?b=c"},"logging":{"level":"debug"},"node":{"managed_by":"","roles":["data","seats"]}}}`,
			`{"node": "node-b", "changed": false, "moves": [], "warnings": [], "away": null}`,
			"node-b has that already, so nothing changes.\n"},
		{[]string{conf, "node.max_concurrent=4", "-check"}, "&dry_run=true", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "needs_keeping": true, "away": null}`,
			"node-b would change that and restart." + shuts},
		{[]string{"node.max_concurrent=4", conf}, "", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "needs_keeping": true, "away": {"node": "node-b", "reason": "restart", "state": "waiting"}}`,
			"node-b is restarting." + shuts},
		// Of a node whose engine is down.
		{[]string{conf, "node.max_concurrent=4", "-check"}, "&dry_run=true", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "tried_by": "start", "away": null}`,
			"node-b would change that and start its engine with it.\n"},
		{[]string{"node.max_concurrent=4", conf}, "", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "tried_by": "start", "away": {"node": "node-b", "reason": "restart", "state": "gone"}}`,
			"node-b is restarting (down now)." + keeps},
		{[]string{conf, "node.max_concurrent=4", "-check"}, "&dry_run=true", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "tried_by": "next_start", "away": null}`,
			"node-b would change that, stay stopped, and try it once it is started.\n"},
		{[]string{"node.max_concurrent=4", conf}, "", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "tried_by": "next_start", "away": {"node": "node-b", "reason": "stop", "state": "stopped"}}`,
			"node-b is stopped, and tries the change once it is started: crewlet fleet start node-b." + keeps},
	} {
		answer = tc.answer
		out, stderr, err := cli(t, append([]string{"fleet", "set", "node-b"}, tc.args...)...)
		if err != nil {
			t.Errorf("%q: %v\n%s", tc.args, err, stderr)
		}
		if asked != "PATCH /fleet/settings/node-b?confirm=node-b"+tc.query || sent != tc.body || !slices.Contains([]string{"application/json", httpjson.MergePatchType}, media) {
			t.Errorf("%q asked %s with %s as %s, want ?confirm=node-b%s with %s", tc.args, asked, sent, media, tc.query, tc.body)
		}
		want := tc.says
		if strings.Contains(tc.answer, `"changed": true`) {
			want = table + "warning: node.max_concurrent: the machine has two cores\n" + tc.says
		}
		if out != want {
			t.Errorf("%q printed\n%s\nwant\n%s", tc.args, out, want)
		}
	}
}

// A COMMAND THAT DOESN'T SAY WHAT TO CHANGE REACHES NO NODE, and says what it wants.
//
// Mutations: send what is left where a setting has no name, or the last where one is given twice; send none of them; ignore
// one that follows the flags; send a size in a unit that nobody here reads.
func TestAChangeThatIsNoneReachesNoNode(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("it asked %s %s", r.Method, r.URL)
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	for says, args := range map[string][]string{
		"name a node and at least one":      {"-config", conf},
		"takes no restart":                  {"stream.replicas=3", conf, "-now"},
		"are for a node that restarts":      {"stream.replicas=3", conf, "-force"},
		"give at least one setting":         {"node-b", conf},
		"before the flags":                  {"node-b", "logging.level=debug", "-now", "node.max_concurrent=4", conf},
		"logging.level is given twice":      {"node-b", "logging.level=debug", "logging.level=warn", conf},
		"node.labels is given twice":        {"node-b", "node.labels={}", "node.labels.zone=eu", conf},
		"node.labels.zone is given twice":   {"node-b", "node.labels.zone=eu", "node.labels.zone.a=b", conf},
		"node is given twice":               {"node-b", "node.max_concurrent=4", "node={}", conf},
		`"node..labels" names no setting`:   {"node-b", "node..labels={}", conf},
		`"" names no setting`:               {"node-b", "=ada", conf},
		`"node.labels." names no setting`:   {"node-b", "node.labels.=ada", conf},
		`max_bytes can't be "16GB": give a`: {"stream.tracker_log_max_bytes=16GB", conf},
		`max_bytes can't be "2gib": give a`: {"node-b", "stream.store_max_bytes=2gib", conf},
		"flag provided but not defined: -":  {"node-b", "node.max_concurrent=4", "-dry-run", conf},
		"name the node: `crewlet fleet":     {"-keep", conf},
		"give no setting beside it":         {"node-b", "node.max_concurrent=4", conf, "-keep"},
		"none of the other flags":           {"node-b", conf, "-keep", "-wait"},
	} {
		if _, stderr, err := cli(t, append([]string{"fleet", "set"}, args...)...); err == nil ||
			!strings.Contains(err.Error()+stderr, says) {
			t.Errorf("fleet set %q = %v, want %q\n%s", args, err, says, stderr)
		}
	}
}

// WHAT HAS TO BE CHANGED BY HAND IS HANDED OVER, to be put in the file, beside why the node doesn't do it. A node that gave
// no answer may be doing it, which a check never is.
//
// Mutations: leave out what to give, or what to take out; print either where there is none; say of a check that nobody
// knows what came of it.
func TestAChangeToMakeByHandIsHandedOver(t *testing.T) {
	t.Parallel()
	const why, unknown = "Ansible writes the file.", "whether node-b changes its settings is unknown"
	for name, tc := range map[string]struct {
		change    *config.HandChange
		silent    bool
		flags     []string
		out, says string
	}{
		"to give": {&config.HandChange{Give: "node:\n  max_concurrent: 4\n"}, false, nil,
			"Have the settings file of node-b hold this:\n\nnode:\n  max_concurrent: 4\n\n", why},
		"to take out": {&config.HandChange{Remove: []string{"node.labels", "logging.level"}}, false, nil,
			"Take out of the settings file of node-b: node.labels and logging.level.\n\n", why},
		"both": {&config.HandChange{Give: "node: {}\n", Remove: []string{"logging.level"}}, false, []string{"-check"},
			"Have the settings file of node-b hold this:\n\nnode: {}\n\nTake out of the settings file of node-b: logging.level.\n\n", why},
		"neither":              {nil, false, nil, "", why},
		"no answer":            {nil, true, nil, "", unknown},
		"no answer to a check": {nil, true, []string{"-check"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.silent {
					panic(http.ErrAbortHandler)
				}
				fields := httpjson.Detail{"detail": why, "hint": "make the change where ansible takes the file from"}
				if tc.change != nil {
					fields["change"] = tc.change
				}
				httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeNodeSettingsManaged, fields)
			})))
			defer server.Close()
			out, stderr, err := cli(t, append([]string{"fleet", "set", "node-b", "node.max_concurrent=4",
				bootstrapForURL(t, server.URL)}, tc.flags...)...)
			if err == nil || out != tc.out || !strings.Contains(err.Error()+stderr, tc.says) ||
				strings.Contains(stderr, unknown) != (tc.says == unknown) {
				t.Errorf("it fails with %v, and prints\n%s\nwant\n%s\n%s", err, out, tc.out, stderr)
			}
		})
	}
}

// follows has a command follow node-b, which the API at url is asked for, through a change that says is of, and is what it
// prints.
func follows(t *testing.T, url, says string) (string, error) {
	t.Helper()
	client, err := nodeClientFor(tokenEnviron(cliFixtureToken), []string{"-api", url}, "test", t.Output(), nil)
	if err != nil {
		t.Fatal(err)
	}
	change := settingsChangedView{Away: &awayNodeView{Node: "node-b", Reason: "restart", State: "draining"}}
	if err = json.Unmarshal([]byte(says), &change); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), drainProbeBudget)
	defer cancel()
	var out strings.Builder
	err = followChange(ctx, client, change, time.Millisecond, &out)
	return out.String(), err
}

// -wait FOLLOWS THE NODE UNTIL IT KNOWS WHAT CAME OF THE CHANGE, which it doesn't as the node is back: only one that it keeps
// is a success, and whatever else came of it is why the command fails. One that waits for somebody who gets in it has the
// node keep, since it just did; one that shut it out it doesn't.
//
// Mutations: end as the node is back; take a change that was put back, or that somebody wrote over, for made; ask a node that
// says nothing of it for good; have it keep one that waits for nobody, or leave one that does; end where the answer to that is
// lost.
func TestWaitingForAChangeEndsAsItIsKeptOrNot(t *testing.T) {
	t.Parallel()
	const trying, waits, kept = `{"state": "trying"}`, `{"state": "trying", "keep_by": "2026-04-01T09:00:00Z"}`, `{"state": "kept"}`
	const stays = "The node got to work with that, and keeps it.\n"
	for name, tc := range map[string]struct {
		says []string
		// keep is the status that the node answers with as it is told to keep the change, 0 where nobody is to ask, and
		// negative where the answer is lost.
		keep       int
		out, fails string
	}{
		"kept":                      {says: []string{`{"state": "untried"}`, trying, "", trying, kept}, out: stays},
		"kept by the command":       {says: []string{trying, waits}, keep: http.StatusOK, out: stays},
		"kept, and the answer lost": {says: []string{waits, kept}, keep: -1, out: stays},
		"shut out":                  {says: []string{waits}, keep: http.StatusUnauthorized, fails: "didn't accept the token"},
		"put back":                  {says: []string{trying, `{"state": "put_back", "why": "no such folder"}`}, fails: "It says why: no such folder"},
		"overwritten":               {says: []string{`{"state": "overwritten"}`}, fails: "it is as they left it"},
		"forgotten":                 {says: []string{trying, "null"}, fails: "node-b says nothing of the change any more"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var answered, told atomic.Int32 // An answer that is cut off orders nothing between two of these.
			server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.RequestURI() {
				case "GET /fleet":
					_, _ = w.Write([]byte(`{"nodes": [{"id": "node-b"}], "away": []}`))
				case "GET /fleet/settings/node-b?defaults=false":
					now := tc.says[min(int(answered.Add(1)), len(tc.says))-1]
					if now == "" {
						panic(http.ErrAbortHandler) // As a node leaves it that goes down.
					}
					_, _ = w.Write([]byte(`{"node": "node-b", "effective": [], "change": ` + now + `}`))
				case "POST /fleet/settings/node-b/keep":
					switch told.Add(1); {
					case tc.keep < 0:
						panic(http.ErrAbortHandler)
					case tc.keep != http.StatusOK:
						httpjson.Fail(w, tc.keep, httpjson.CodeUnauthorized)
					default:
						_, _ = w.Write([]byte(`{"node": "node-b", "change": ` + kept + `}`))
					}
				default:
					t.Errorf("it asks %s %s", r.Method, r.URL)
				}
			})))
			defer server.Close()
			out, err := follows(t, server.URL, `{}`)
			if (err != nil) != (tc.fails != "") || err != nil && !strings.Contains(err.Error(), tc.fails) {
				t.Errorf("it ends with %v, want %q", err, tc.fails)
			}
			if out != "node-b is back.\n"+tc.out {
				t.Errorf("it says %q", out)
			}
			if (told.Load() > 0) != (tc.keep != 0) {
				t.Errorf("it told the node %d times to keep the change", told.Load())
			}
		})
	}
}

// A COMMAND THAT CAN'T BE TOLD WHAT CAME OF THE CHANGE DOESN'T PASS FOR ONE THAT WAS: a node that somebody stopped tries it
// only once it is started, whenever that is; and where the node goes back to settings that fail as well, what it says is why
// those do, so what the change failed at is said beside that.
//
// Mutations: wait for a node that is stopped, or end well; say what the old settings fail at alone.
func TestWaitingForAChangeThatIsNotTriedOrFailsTwice(t *testing.T) {
	t.Parallel()
	stopped := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("it asks %s %s of a node that is stopped", r.Method, r.URL)
			httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeUnauthorized) // Which no command waits past.
			return
		}
		_, _ = w.Write([]byte(`{"node": "node-b", "changed": true, "moves": [], "warnings": [], "tried_by": "next_start",
			"away": {"node": "node-b", "reason": "stop", "state": "stopped", "by": "ada"}}`))
	})))
	defer stopped.Close()
	out, _, err := cli(t, "fleet", "set", "node-b", "node.max_concurrent=4", bootstrapForURL(t, stopped.URL), "-wait")
	if err == nil || !strings.Contains(err.Error(), "crewlet fleet start node-b -wait") || !strings.Contains(out, "node-b is stopped, and tries") {
		t.Errorf("waiting for a node that is stopped ends with %v, and says\n%s", err, out)
	}

	for change, says := range map[string]string{
		`{"state": "put_back", "why": "address already in use"}`: "It says why: address already in use",
		`{"state": "trying"}`: "`crewlet fleet settings node-b` says what came of it",
	} {
		fails := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/fleet" {
				httpjson.FailWithFields(w, http.StatusServiceUnavailable, httpjson.CodeEngineFailed,
					httpjson.Detail{"node": "node-b", "detail": "No such key.", "hint": "Look at its log."})
				return
			}
			_, _ = w.Write([]byte(`{"node": "node-b", "effective": [], "change": ` + change + `}`))
		})))
		defer fails.Close()
		if out, err = follows(t, fails.URL, `{"tried_by": "start"}`); err == nil || !strings.Contains(err.Error(), "No such key.") ||
			!strings.Contains(err.Error(), says) || out != "" {
			t.Errorf("with a change that is %s, following a node whose engine fails ends with %v, and says %q, want %q", change, err, out, says)
		}
	}
}

// WHERE A CHANGE HAS THE NODE LISTEN ON ANOTHER PORT, a command that waits for the node goes on there, and says so. One that
// asks through something in front of the node goes on where it is, and so does one that is answered there. A command that
// goes by the node's own file goes where that says by then, which is how a node is followed that went back. THE CREDENTIAL
// GOES TO NO OTHER PROGRAM that has the port.
//
// Mutations: go on at the old one for good; go to the new one whoever answers there, or with the credential; take an address
// without the old port for the node's own, or a port that is taken away for a new one; read the file once.
func TestACommandFollowsANodeToItsNewPort(t *testing.T) {
	t.Parallel()
	port := func(base string) string { return base[strings.LastIndexByte(base, ':')+1:] }
	var strayed atomic.Int32
	// answers is a node that is at work with a change and is told to keep it, or says that it is another.
	answers := func(node string) string {
		t.Helper()
		var kept atomic.Bool
		server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" && (r.URL.Path == "/health" || node != "node-b") {
				strayed.Add(1)
			}
			change := `{"state": "trying", "keep_by": "2026-04-01T09:00:00Z"}`
			if r.Method == http.MethodPost {
				kept.Store(true)
			}
			if kept.Load() {
				change = `{"state": "kept"}`
			}
			_, _ = w.Write([]byte(`{"node": "` + node + `", "nodes": [{"id": "node-b"}], "away": [], "change": ` + change + `}`))
		})))
		t.Cleanup(server.Close)
		return server.URL
	}
	const moved = `{"moves": [{"path": "node.max_concurrent", "before": 1, "after": 2}, {"path": "api.port", "before": %s, "after": %s}]}`

	gone, now := "http://"+lastingAddr(t), answers("node-b")
	out, err := follows(t, gone, fmt.Sprintf(moved, port(gone), port(now)))
	const kept = "node-b is back.\nThe node got to work with that, and keeps it.\n"
	if want := kept + "It answers at " + now + " now.\n"; err != nil || out != want {
		t.Errorf("following a node to another port ends with %v and says\n%s\nwant\n%s", err, out, want)
	}
	stays := answers("node-b")
	if out, err = follows(t, stays, fmt.Sprintf(moved, port(stays), port(now))); err != nil || out != kept {
		t.Errorf("following a node that answers where it did ends with %v and says\n%s", err, out)
	}
	conf, another := bootstrapForURL(t, gone), answers("node-c")
	client, err := nodeClientFor(tokenEnviron(cliFixtureToken), []string{conf}, "test", t.Output(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []struct{ says, want string }{{gone, gone}, {another, gone}, {now, now}, {gone, now}} {
		text, err := os.ReadFile(bootstrapForURL(t, at.says))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Dir(conf), filepath.Base(conf), string(text))
		on := client.movesOn(t.Context(), "node-b", client.get(t.Context(), "/fleet", nil))
		if client.base != at.want || on != (at.says == now) {
			t.Errorf("a command that goes by a file that names %s by now goes on at %s (%t), want %s", at.says, client.base, on, at.want)
		}
	}
	if strayed.Load() != 0 {
		t.Errorf("the credential went %d times to whoever has that port", strayed.Load())
	}

	for _, tc := range []struct{ base, after, want string }{
		{"http://127.0.0.1:8000", "8001", "http://127.0.0.1:8001"},
		{"http://[::1]:8000", "8001", "http://[::1]:8001"},
		{"https://crewlet.example.com", "8001", ""},
		{"http://127.0.0.1:9000", "8001", ""},
		{"http://127.0.0.1:8000", "null", ""},
	} {
		var says settingsChangedView
		if err := json.Unmarshal(fmt.Appendf(nil, moved, "8000", tc.after), &says); err != nil {
			t.Fatal(err)
		}
		if got := says.movesTo(tc.base); got != tc.want {
			t.Errorf("a node reached at %s that gets the port %s is looked for at %q, want %q", tc.base, tc.after, got, tc.want)
		}
	}
}

// A NODE KEEPS A CHANGE FOR WHOEVER SAYS SO FROM THE TERMINAL, which says which one that is.
//
// Mutations: ask another node, or for something else; say nothing of an answer that is lost.
func TestAChangeIsKeptAtTheTerminal(t *testing.T) {
	t.Parallel()
	var lost atomic.Bool
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); r.Method+" "+r.URL.RequestURI() != "POST /fleet/settings/node%20b/keep" || len(body) > 0 {
			t.Errorf("it asks %s %s with %q", r.Method, r.URL.RequestURI(), body)
		}
		if lost.Load() {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(`{"node": "node b", "change": {"state": "kept", "settings": ["api.auth.oidc", "api.port"]}}`))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	out, stderr, err := cli(t, "fleet", "set", "node b", "-keep", conf)
	if want := "node b keeps its change of api.auth.oidc and api.port.\n"; err != nil || out != want {
		t.Errorf("it ends with %v and says %q, want %q\n%s", err, out, want, stderr)
	}
	lost.Store(true)
	if out, stderr, err = cli(t, "fleet", "set", "node b", "-keep", conf); err == nil || out != "" ||
		!strings.Contains(stderr, "whether node b keeps it is unknown") {
		t.Errorf("where the answer is lost it ends with %v and says %q\n%s", err, out, stderr)
	}
}

// A NODE KEEPS WHAT IT GETS TO WORK WITH AND COMES BACK FROM WHAT IT DOESN'T, changed at the terminal, while the comments and
// everything else in its file stay as somebody wrote them. A check of a change leaves the file alone, and so does one that a
// procedure or a flag of the node stands in the way of, or that the installed program wouldn't start with. The mode that
// somebody has it run in is another's to end.
//
// Mutations: change the file for a check; restart the node for what it has already; answer before the node is at work; check
// the next start with the file as it is; have it start as its command line says.
func TestANodeIsChangedAtTheTerminal(t *testing.T) {
	// Which takes a node that nobody else reaches, and the program alone knows that.
	node := runsNode(t, "-dev-principal", "ada")
	holds := func() string {
		t.Helper()
		text, err := os.ReadFile(node.cfg)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	set := func(args ...string) (string, error) {
		t.Helper()
		return node.told("set", args...)
	}
	was := holds()
	if said, err := set("node.labels.disk=fast", "-check"); err != nil || !strings.HasSuffix(said, "cli-test would change that and restart.\n") {
		t.Errorf("a check = %v, said %q", err, said)
	}
	for refused, setting := range map[string]string{
		"docs/": "store.path=/srv/elsewhere.db",
		"-roles on this node's command line gives it": `node.roles=["data"]`,
		"node.max_concurrent":                         "node.max_concurrent=-1",
		"-dev-principal only works on loopback":       "api.host=0.0.0.0",
	} {
		if said, err := set(setting); err == nil || !strings.Contains(err.Error(), refused) {
			t.Errorf("%s = %v, said %q, want it refused for %q", setting, err, said, refused)
		}
	}
	if now := holds(); now != was {
		t.Fatalf("what was checked or refused leaves the file as\n%s", now)
	}

	said, err := set("node.labels.disk=fast", "-wait")
	if err != nil || !strings.HasSuffix(said, "cli-test is back.\nThe node got to work with that, and keeps it.\n") {
		t.Fatalf("a change = %v, said %q", err, said)
	}
	kept := holds()
	if kept != strings.Replace(was, "  id: cli-test\n", "  id: cli-test\n  labels:\n    disk: fast\n", 1) {
		t.Errorf("the file holds\n%s\nand held\n%s", kept, was)
	}
	if said, err := set("node.labels.disk=fast"); err != nil || said != "cli-test has that already, so nothing changes.\n" {
		t.Errorf("the same again = %v, said %q", err, said)
	}

	if said, err := node.told("restart", "-mode", "maintenance", "-wait"); err != nil || !strings.Contains(said, "cli-test is back.") {
		t.Fatalf("a restart in maintenance = %v, said %q", err, said)
	}
	// Right in itself, and nothing that a start gets past: another program has that port.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)
	if said, err := set("api.port="+port, "-wait"); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("a change it can't run with = %v, said %q", err, said)
	}
	if is, now := theChange(t, node.cfg); is.State != settingsfile.ChangePutBack || now != kept {
		t.Errorf("the change is %+v, and the file holds\n%s", is, now)
	}
	// The start it was told of, the one that failed at the change, and the one after that.
	if asked := strings.Count(node.out.String(), `"msg":"start_mode_asked"`); asked != 3 {
		t.Errorf("%d of its starts were asked to run in maintenance, want the three since somebody asked for it", asked)
	}
	node.ends("was changed at the terminal")
}

// WHAT MAY SHUT EVERYBODY OUT OF THE ONLY NODE STAYS ONCE SOMEBODY WHO GOT IN HAS IT KEPT, and a restart before that goes back:
// at the port that it was moved to it is at work, and waits. A command that waits for it follows it to either port.
//
// Mutations: keep the change once the node is at work; go back from one that was kept; follow it to one of the two alone.
func TestANodeThatIsMovedWaitsForSomebodyWhoGetsIn(t *testing.T) {
	node := runsNode(t)
	was, _ := itsFile(t, node.cfg)
	there := "http://" + lastingAddr(t)
	moves := "api.port=" + there[strings.LastIndexByte(there, ':')+1:]

	if said, err := node.told("set", moves); err != nil || !strings.HasSuffix(said, "crewlet fleet set cli-test -keep\n") {
		t.Fatalf("a change of where it is reached = %v, said %q", err, said)
	}
	eventually(t, "the node to be at work at its new port", node.alive, func() bool {
		said, err := node.told("settings")
		return err == nil && strings.Contains(said, "unless somebody has it keep that")
	})
	if said, err := node.told("restart", "-wait"); err != nil || !strings.HasSuffix(said, "cli-test is back.\n") {
		t.Fatalf("a restart before anybody had it keep that = %v, said %q", err, said)
	}
	if is, now := theChange(t, node.cfg); is.State != settingsfile.ChangePutBack ||
		!strings.Contains(is.Why, "before anybody had it keep that") || now != string(was.Text()) {
		t.Errorf("the change is %+v, and the file holds\n%s", is, now)
	}

	said, err := node.told("set", moves, "-wait")
	if err != nil || !strings.HasSuffix(said, "The node got to work with that, and keeps it.\nIt answers at "+there+" now.\n") {
		t.Fatalf("the change with a command that waits for it = %v, said %q", err, said)
	}
	if said, err = node.told("restart", "-wait"); err != nil {
		t.Errorf("a restart of the node that was moved = %v, said %q", err, said)
	}
	if status, body := asks(t, there+"/health", ""); status != http.StatusOK {
		t.Errorf("after it %s/health answers %d %v", there, status, body)
	}
	if is, _ := theChange(t, node.cfg); is.State != settingsfile.ChangeKept {
		t.Errorf("the change that was kept is %+v", is)
	}
	node.ends("was moved to another port")
}

// A NODE WHOSE ENGINE IS DOWN IS CHANGED AT ITS OWN ADDRESS AS ONE THAT RUNS IS. One that was stopped stays so and tries it all
// once it is started; one whose engine can't run is started with it, which is how a setting that it fails at is put right
// from anywhere. Neither keeps what it doesn't get to work with, and a command that waits says what that was, though the
// engine goes on failing at what it failed at before.
//
// Mutations: take no change there; start a node that was stopped, or leave one that fails to its next try; keep the change;
// tell whoever waits only what the old settings fail at.
func TestANodeThatIsDownIsChangedAtTheTerminal(t *testing.T) {
	node := runsNode(t)
	was, _ := itsFile(t, node.cfg)
	set := func(args ...string) (string, error) {
		t.Helper()
		return node.told("set", args...)
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	// Right in itself, and nothing that a start gets past.
	port := "api.public.port=" + strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)
	const inUse = "address already in use"

	if said, err := node.told("stop", "-force", "-wait"); err != nil {
		t.Fatalf("a node told to stop = %v, said %q", err, said)
	}
	for _, change := range [][]string{{port, "api.public.host=127.0.0.1", "api.public.external_url=https://hooks.example.test"},
		{"node.labels.disk=fast"}} {
		if said, err := set(change...); err != nil ||
			!strings.Contains(said, "cli-test is stopped, and tries the change once it is started: crewlet fleet start cli-test.") {
			t.Fatalf("%q on a stopped node = %v, said %q", change, err, said)
		}
	}
	is, now := theChange(t, node.cfg)
	if is.State != settingsfile.ChangeUntried || len(is.Settings) != 4 || now == string(was.Text()) {
		t.Errorf("the change is %+v, and the file holds\n%s", is, now)
	}
	if said, err := node.told("start", "-wait"); err != nil || !strings.HasSuffix(said, "cli-test is back.\n") {
		t.Fatalf("a start with what it can't run with = %v, said %q", err, said)
	}
	if is, now = theChange(t, node.cfg); is.State != settingsfile.ChangePutBack || !strings.Contains(is.Why, inUse) || now != string(was.Text()) {
		t.Errorf("the change is %+v, and the file holds\n%s", is, now)
	}

	fails := strings.Replace(now, "api:\n", "api:\n  public:\n    host: 127.0.0.1\n    external_url: https://hooks.example.test\n    "+
		strings.Replace(strings.TrimPrefix(port, "api.public."), "=", ": ", 1)+"\n", 1)
	writeFile(t, filepath.Dir(node.cfg), filepath.Base(node.cfg), fails)
	if said, err := node.told("restart", "-wait"); err == nil || !strings.Contains(err.Error(), "engine can't run") {
		t.Fatalf("a restart with what it can't run with = %v, said %q", err, said)
	}
	if said, err := set("node.labels.disk=fast", "-wait"); err == nil || !strings.Contains(err.Error(), "engine can't run") ||
		!strings.Contains(err.Error(), "so the file is as it was before. It says why: ") {
		t.Errorf("a change of something else = %v, said %q", err, said)
	}
	if is, now = theChange(t, node.cfg); is.State != settingsfile.ChangePutBack || !strings.Contains(is.Why, inUse) || now != fails {
		t.Errorf("the change is %+v, and the file holds\n%s", is, now)
	}
	free := lastingAddr(t)
	said, err := set("api.public.port="+free[strings.LastIndexByte(free, ':')+1:], "-wait")
	if err != nil || !strings.HasSuffix(said, "cli-test is back.\nThe node got to work with that, and keeps it.\n") {
		t.Fatalf("what puts it right = %v, said %q", err, said)
	}
	if status, body := asks(t, "http://"+free+"/health", ""); status == 0 {
		t.Errorf("nothing answers at %s (%v), where the node listens by now", free, body)
	}
	node.ends("was put right at the terminal")
}
